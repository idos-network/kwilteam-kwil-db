package consensus

import (
	"context"
	"math/big"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/trufnetwork/kwil-db/core/crypto"
	"github.com/trufnetwork/kwil-db/core/crypto/auth"
	"github.com/trufnetwork/kwil-db/core/log"
	ktypes "github.com/trufnetwork/kwil-db/core/types"
	"github.com/trufnetwork/kwil-db/node/mempool"
	"github.com/trufnetwork/kwil-db/node/types"
)

// broadcastTestEngine returns a validator engine that admits any tx, and its
// mempool, for BroadcastTx tests. A miss fails fast on the short broadcast
// timeout.
func broadcastTestEngine() (*ConsensusEngine, *mempool.Mempool) {
	mp := mempool.New(1<<20, 1<<16)
	ce := &ConsensusEngine{
		log:                log.DiscardLogger,
		mempool:            mp,
		blockProcessor:     stubBlockProcessor{},
		txSubscribers:      make(map[ktypes.Hash]chan ktypes.TxResult),
		broadcastTxTimeout: 500 * time.Millisecond,
	}
	ce.role.Store(types.RoleValidator)
	return ce, mp
}

func broadcastTestTx() *types.Tx {
	return types.NewTx(&ktypes.Transaction{
		Body: &ktypes.TransactionBody{
			PayloadType: "test",
			Payload:     []byte("test payload"),
			Fee:         big.NewInt(1000),
			Nonce:       1,
		},
		Signature: &auth.Signature{Data: []byte("fake signature"), Type: "secp256k1"},
		Sender:    []byte("test sender"),
	})
}

// A leader can commit a tx as soon as QueueTx stores it. BroadcastTx with
// sync 1 must still return its result, not a timeout (IDOS-19).
func TestBroadcastTxSyncGetsResultCommittedRightAfterQueue(t *testing.T) {
	ce, mp := broadcastTestEngine()
	want := ktypes.TxResult{Code: uint32(ktypes.CodeOk), Log: "committed"}
	// The announcer runs right after QueueTx: commit the tx there.
	ce.txAnnouncer = func(_ context.Context, txHash ktypes.Hash) {
		mp.Remove(txHash)
		ce.notifyTxSubscriber(txHash, want)
	}

	tx := broadcastTestTx()
	hash, res, err := ce.BroadcastTx(context.Background(), tx, 1)
	require.NoError(t, err)
	require.Equal(t, tx.Hash(), hash)
	require.Equal(t, &want, res)
	require.Empty(t, ce.txSubscribers)
}

// A tx the mempool rejects leaves no subscriber, so a later broadcast of it
// can still wait for its commit.
func TestBroadcastTxSyncUnsubscribesRejectedTx(t *testing.T) {
	ce, mp := broadcastTestEngine()
	tx := broadcastTestTx()
	require.NoError(t, mp.Store(tx))

	_, res, err := ce.BroadcastTx(context.Background(), tx, 1)
	require.ErrorIs(t, err, ktypes.ErrTxAlreadyExists)
	require.Nil(t, res)
	require.Empty(t, ce.txSubscribers)
}

// A block that repeats a tx must not block commit while the broadcast waiting
// for it can't read yet (it may be in QueueTx, waiting for mempoolMtx). The
// first result is kept.
func TestNotifyTxSubscriberDoesNotBlock(t *testing.T) {
	ce, _ := broadcastTestEngine()
	tx := broadcastTestTx()
	ch, err := ce.SubscribeTx(tx.Hash())
	require.NoError(t, err)

	first := ktypes.TxResult{Code: uint32(ktypes.CodeOk), Log: "first"}
	done := make(chan struct{})
	go func() {
		ce.notifyTxSubscriber(tx.Hash(), first)
		ce.notifyTxSubscriber(tx.Hash(), ktypes.TxResult{Log: "second"})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("notifyTxSubscriber blocked on a full subscriber channel")
	}
	require.Equal(t, first, <-ch)
	require.Empty(t, ch)
}

// A second sync broadcast of a tx that is already waiting for its commit gets
// the error of a tx already in the mempool and keeps the first subscription.
func TestBroadcastTxSyncDuplicateWaiter(t *testing.T) {
	ce, mp := broadcastTestEngine()
	tx := broadcastTestTx()
	_, err := ce.SubscribeTx(tx.Hash())
	require.NoError(t, err)

	_, res, err := ce.BroadcastTx(context.Background(), tx, 1)
	require.ErrorIs(t, err, ktypes.ErrTxAlreadyExists)
	require.Nil(t, res)
	require.False(t, mp.Have(tx.Hash()))
	require.Contains(t, ce.txSubscribers, tx.Hash())
}

func TestValidateProposalTimestamp(t *testing.T) {
	prev := time.UnixMilli(1_700_000_000_000).UTC()

	require.NoError(t, validateProposalTimestamp(prev.Add(time.Millisecond), prev))
	require.NoError(t, validateProposalTimestamp(prev.Add(6*time.Hour), prev))
	require.NoError(t, validateProposalTimestamp(prev, time.Time{}), "no previous block")
	require.Error(t, validateProposalTimestamp(prev, prev), "equal to previous")
	require.Error(t, validateProposalTimestamp(prev.Add(-time.Millisecond), prev), "before previous")
}

func TestCheckProposalNotAhead(t *testing.T) {
	now := time.UnixMilli(1_700_000_000_000).UTC()

	require.NoError(t, checkProposalNotAhead(now, now))
	require.NoError(t, checkProposalNotAhead(now.Add(-time.Hour), now))
	require.NoError(t, checkProposalNotAhead(now.Add(maxProposalClockDrift), now), "at drift limit")
	require.ErrorIs(t, checkProposalNotAhead(now.Add(maxProposalClockDrift+time.Millisecond), now), errProposalAhead)
	require.ErrorIs(t, checkProposalNotAhead(now.Add(6*time.Hour), now), errProposalAhead)
}

func TestProposalTimestamp(t *testing.T) {
	now := time.UnixMilli(1_700_000_000_000).Add(123 * time.Microsecond)

	// Local clock past the previous block: use it, truncated to milliseconds.
	stamp := proposalTimestamp(now, now.Add(-time.Second))
	require.Equal(t, now.Truncate(time.Millisecond).UTC(), stamp)

	// No previous block.
	require.Equal(t, now.Truncate(time.Millisecond).UTC(), proposalTimestamp(now, time.Time{}))

	// Local clock behind or equal to the previous block: step 1ms past it so
	// followers still see an increasing timestamp.
	prev := now.Truncate(time.Millisecond).Add(2 * time.Second)
	stamp = proposalTimestamp(now, prev)
	require.Equal(t, prev.Add(time.Millisecond).UTC(), stamp)
	require.NoError(t, validateProposalTimestamp(stamp, prev))

	stamp = proposalTimestamp(prev, prev)
	require.Equal(t, prev.Add(time.Millisecond).UTC(), stamp)
}

// proposalTestEngine returns a validator engine whose last commit is at
// height 3 with timestamp prevStamp, the leader key, and the acks it sends.
func proposalTestEngine(t *testing.T, prevStamp time.Time) (*ConsensusEngine, crypto.PrivateKey, chan *types.AckRes) {
	t.Helper()
	ce, _ := testEngineWithValidators(t, 2)
	leaderKey, leaderPub, err := crypto.GenerateSecp256k1Key(nil)
	require.NoError(t, err)
	valKey, _, err := crypto.GenerateSecp256k1Key(nil)
	require.NoError(t, err)

	ce.leader = leaderPub
	ce.privKey = valKey
	ce.role.Store(types.RoleValidator)
	ce.blockProcessor = stubBlockProcessor{}
	acks := make(chan *types.AckRes, 1)
	ce.ackBroadcaster = func(msg *types.AckRes) error {
		acks <- msg
		return nil
	}

	prev := ktypes.NewBlock(testChainID, 3, ktypes.Hash{}, ktypes.Hash{}, ce.validatorSetHash(), ce.ConsensusParams().Hash(), prevStamp, nil)
	ce.state.lc = &lastCommit{height: 3, blkHash: prev.Hash(), blk: prev}
	return ce, leaderKey, acks
}

func signedProposal(t *testing.T, ce *ConsensusEngine, key crypto.PrivateKey, stamp time.Time) *blockProposal {
	t.Helper()
	blk := ktypes.NewBlock(testChainID, 4, ce.state.lc.blkHash, ce.state.lc.appHash, ce.validatorSetHash(), ce.ConsensusParams().Hash(), stamp, nil)
	require.NoError(t, blk.Sign(key))
	return &blockProposal{height: 4, blkHash: blk.Hash(), blk: blk, done: func() {}}
}

// A proposal too far ahead of the local clock may be clock skew. It must not
// be Nacked as invalid, since enough of those halt the leader, and it must not
// be stored, so the leader's rebroadcast is checked again.
func TestProcessBlockProposalSkipsFutureTimestamp(t *testing.T) {
	ce, leaderKey, acks := proposalTestEngine(t, time.Now().Add(-time.Second))
	prop := signedProposal(t, ce, leaderKey, time.Now().Add(maxProposalClockDrift+time.Hour))

	require.NoError(t, ce.processBlockProposal(context.Background(), prop))
	require.Nil(t, ce.state.blkProp)
	require.Never(t, func() bool { return len(acks) > 0 }, 200*time.Millisecond, 10*time.Millisecond)
}

type rollbackCountingProcessor struct {
	stubBlockProcessor
	rollbacks atomic.Int32
}

func (p *rollbackCountingProcessor) Rollback(context.Context, int64, ktypes.Hash) error {
	p.rollbacks.Add(1)
	return nil
}

// A future-dated proposal must be skipped before it can replace the active
// proposal, or the rollback would discard work that is never redone.
func TestProcessBlockProposalFutureTimestampKeepsActiveProposal(t *testing.T) {
	ce, leaderKey, acks := proposalTestEngine(t, time.Now().Add(-time.Second))
	bp := &rollbackCountingProcessor{}
	ce.blockProcessor = bp

	active := signedProposal(t, ce, leaderKey, time.Now())
	res := &blockResult{}
	ce.state.blkProp, ce.state.blockRes = active, res

	future := signedProposal(t, ce, leaderKey, time.Now().Add(maxProposalClockDrift+time.Hour))
	require.NoError(t, ce.processBlockProposal(context.Background(), future))

	require.Same(t, active, ce.state.blkProp)
	require.Same(t, res, ce.state.blockRes)
	require.Zero(t, bp.rollbacks.Load())
	require.Never(t, func() bool { return len(acks) > 0 }, 200*time.Millisecond, 10*time.Millisecond)
}

// A timestamp not after the previous block's is never produced by an honest
// leader, so it stays an invalid-block Nack.
func TestProcessBlockProposalNacksTimestampNotAfterPrevious(t *testing.T) {
	prevStamp := time.Now().Add(-time.Second).Truncate(time.Millisecond)
	ce, leaderKey, acks := proposalTestEngine(t, prevStamp)
	prop := signedProposal(t, ce, leaderKey, prevStamp)

	err := ce.processBlockProposal(context.Background(), prop)
	require.ErrorContains(t, err, "not after the previous block timestamp")
	require.Nil(t, ce.state.blkProp)

	select {
	case ack := <-acks:
		require.False(t, ack.ACK)
		require.Equal(t, types.NackStatusInvalidBlock, *ack.NackStatus)
	case <-time.After(2 * time.Second):
		t.Fatal("expected an invalid-block Nack")
	}
}

// bodylessParamsProcessor allows non-empty blocks, so validateBlock gets past
// the block size check that the zero-valued stub params would trip.
type bodylessParamsProcessor struct{ stubBlockProcessor }

var bodylessTestParams = &ktypes.NetworkParameters{MaxBlockSize: 1 << 20, MaxVotesPerTx: 100}

func (bodylessParamsProcessor) ConsensusParams() *ktypes.NetworkParameters {
	return bodylessTestParams
}

// bodylessTxBlock returns the next block (height 4) for ce with one
// transaction whose body bytes are empty, decoded the way a peer's block is.
// It is otherwise valid: correct merkle root, prev hashes and param hashes.
func bodylessTxBlock(t *testing.T, ce *ConsensusEngine) (*ktypes.Block, []byte) {
	t.Helper()
	tx := &ktypes.Transaction{Serialization: ktypes.SignedMsgDirect}
	blk := ktypes.NewBlock(testChainID, 4, ce.state.lc.blkHash, ce.state.lc.appHash, ce.validatorSetHash(),
		ce.ConsensusParams().Hash(), time.Now(), []*ktypes.Transaction{tx})
	raw := blk.Bytes()
	decoded, err := ktypes.DecodeBlock(raw)
	require.NoError(t, err, "DecodeBlock accepts a body-less transaction")
	require.Nil(t, decoded.Txns[0].Body)
	return decoded, raw
}

func bodylessTestEngine(t *testing.T) (*ConsensusEngine, crypto.PrivateKey, chan *types.AckRes) {
	t.Helper()
	ce, leaderKey, acks := proposalTestEngine(t, time.Now().Add(-time.Second))
	ce.blockProcessor = bodylessParamsProcessor{}
	return ce, leaderKey, acks
}

// A body-less transaction must fail validation.
func TestValidateBlockRejectsBodylessTx(t *testing.T) {
	ce, _, _ := bodylessTestEngine(t)
	blk, _ := bodylessTxBlock(t, ce)

	err := ce.validateBlock(blk)
	require.ErrorContains(t, err, "transaction 0 in block has no body")
}

// A leader-signed proposal with a body-less transaction gets an invalid-block
// Nack.
func TestProcessBlockProposalNacksBodylessTx(t *testing.T) {
	ce, leaderKey, acks := bodylessTestEngine(t)
	blk, _ := bodylessTxBlock(t, ce)
	require.NoError(t, blk.Sign(leaderKey))
	prop := &blockProposal{height: 4, blkHash: blk.Hash(), blk: blk, done: func() {}}

	err := ce.processBlockProposal(context.Background(), prop)
	require.ErrorContains(t, err, "has no body")
	require.Nil(t, ce.state.blkProp)

	select {
	case ack := <-acks:
		require.False(t, ack.ACK)
		require.Equal(t, types.NackStatusInvalidBlock, *ack.NackStatus)
	case <-time.After(2 * time.Second):
		t.Fatal("expected an invalid-block Nack")
	}
}

// A block announcement (commitBlock) with a body-less transaction must return
// an error and leave the hasBlock guard at the last committed height, so the
// next block for that height is not dropped as a "duplicate block
// announcement". The commit info has no votes, so commitBlock rejects it
// before it looks at the block.
func TestBlockAnnouncementRejectsBodylessTx(t *testing.T) {
	ce, _, _ := bodylessTestEngine(t)
	blk, _ := bodylessTxBlock(t, ce)
	ci := &ktypes.CommitInfo{AppHash: types.Hash{1}} // no votes

	ce.role.Store(types.RoleSentry)
	ce.stateInfo.hasBlock.Store(ce.state.lc.height)
	err := ce.commitBlock(context.Background(), blk, ci, blk.Hash(), func() {})
	require.ErrorIs(t, err, errInvalidBlock)
	require.Equal(t, ce.state.lc.height, ce.stateInfo.hasBlock.Load())
}

// Block sync (applyBlock) decodes the raw block from a peer and must return
// an error and leave the hasBlock guard unchanged. The error is errInvalidBlock,
// so the sync loops fetch the block again instead of stopping the node.
func TestBlockSyncRejectsBodylessTx(t *testing.T) {
	ce, _, _ := bodylessTestEngine(t)
	blk, raw := bodylessTxBlock(t, ce)
	ci := &ktypes.CommitInfo{AppHash: types.Hash{1}} // no votes

	ce.role.Store(types.RoleValidator)
	ce.stateInfo.hasBlock.Store(ce.state.lc.height)
	err := ce.applyBlock(context.Background(), raw, ci, blk.Hash())
	require.ErrorContains(t, err, "has no body")
	require.ErrorIs(t, err, errInvalidBlock)
	require.Equal(t, ce.state.lc.height, ce.stateInfo.hasBlock.Load())
}
