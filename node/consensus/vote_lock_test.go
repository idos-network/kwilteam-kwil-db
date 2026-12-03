package consensus

import (
	"context"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/trufnetwork/kwil-db/core/crypto"
	"github.com/trufnetwork/kwil-db/core/log"
	ktypes "github.com/trufnetwork/kwil-db/core/types"
	"github.com/trufnetwork/kwil-db/node/mempool"
	"github.com/trufnetwork/kwil-db/node/store"
	"github.com/trufnetwork/kwil-db/node/types"
)

func TestVoteLockFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vote-lock.json")
	parent, b1, b2 := types.Hash{1}, types.Hash{2}, types.Hash{3}
	_, leader, err := crypto.GenerateSecp256k1Key(nil)
	require.NoError(t, err)

	vl, err := loadVoteLock(path)
	require.NoError(t, err)
	_, locked := vl.conflict(4, parent, b2)
	require.False(t, locked, "no vote yet")

	require.NoError(t, vl.vote(4, parent, b1, leader))
	require.NoError(t, vl.vote(4, parent, b1, leader), "voting again for the same block")
	require.ErrorIs(t, vl.vote(4, parent, b2, leader), errVoteLocked)

	// The record survives a restart.
	vl, err = loadVoteLock(path)
	require.NoError(t, err)
	voted, locked := vl.conflict(4, parent, b2)
	require.True(t, locked)
	require.Equal(t, b1, voted)
	require.ErrorIs(t, vl.vote(4, parent, b2, leader), errVoteLocked)

	// It binds one height on one parent only.
	_, locked = vl.conflict(4, types.Hash{9}, b2)
	require.False(t, locked, "other chain history")
	_, locked = vl.conflict(5, parent, b2)
	require.False(t, locked, "other height")

	// A vote at the next height replaces it.
	require.NoError(t, vl.vote(5, b1, b2, leader))
	_, locked = vl.conflict(4, parent, b2)
	require.False(t, locked)

	require.NoError(t, vl.release(4), "no vote at that height")
	_, err = os.Stat(path)
	require.NoError(t, err)
	require.NoError(t, vl.release(5))
	_, err = os.Stat(path)
	require.ErrorIs(t, err, fs.ErrNotExist)

	vl, err = loadVoteLock(path)
	require.NoError(t, err)
	require.Nil(t, vl.cur)

	require.NoError(t, os.WriteFile(path, []byte("{"), 0o644))
	_, err = loadVoteLock(path)
	require.Error(t, err, "a damaged record must stop the node, not be ignored")
}

// A release is not lost if removing the file fails: the vote no longer binds
// this run, and the release applies again after a restart.
func TestVoteLockReleaseWhenRemoveFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vote-lock.json")
	parent, b1, b2 := types.Hash{1}, types.Hash{2}, types.Hash{3}
	_, leader, err := crypto.GenerateSecp256k1Key(nil)
	require.NoError(t, err)

	vl, err := loadVoteLock(path)
	require.NoError(t, err)
	require.NoError(t, vl.vote(4, parent, b1, leader))

	// A nonempty directory in place of the file cannot be removed.
	require.NoError(t, os.Remove(path))
	require.NoError(t, os.MkdirAll(filepath.Join(path, "x"), 0o755))
	require.Error(t, vl.release(4))

	_, locked := vl.conflict(4, parent, b2)
	require.False(t, locked)
	require.Nil(t, vl.cur)
}

func TestVoteLockFirstRefusal(t *testing.T) {
	vl := &voteLock{}
	require.True(t, vl.firstRefusal(types.Hash{1}))
	require.False(t, vl.firstRefusal(types.Hash{1}))
	require.True(t, vl.firstRefusal(types.Hash{2}))
	require.True(t, vl.firstRefusal(types.Hash{1}))
}

// A leader that equivocates sends a validator two blocks for one height, the
// second stamped later. The validator must sign an Ack for the first only, also
// after a restart. It must still commit the second block on a certificate from
// the other validators, delivered before that block's proposal reaches it, and
// vote freely at the next height (IDOS-125).
func TestValidatorVotesForOneBlockPerHeight(t *testing.T) {
	ctx := context.Background()
	f := newLockFixture(t)
	ce, bp, acks := f.engine(t, 1)

	b1 := f.block(t, 0, f.prev, time.Now().Add(-2*time.Second))
	b2 := f.block(t, 0, f.prev, time.Now().Add(-time.Second))

	require.NoError(t, ce.processBlockProposal(ctx, proposalOf(b1)))
	requireAck(t, acks, b1)

	require.False(t, f.accept(ce, b2), "must not download a block it cannot vote for")
	require.NoError(t, ce.processBlockProposal(ctx, proposalOf(b2)))
	require.Equal(t, b1.Hash(), ce.state.blkProp.blkHash, "the voted block is kept")
	require.Zero(t, bp.rollbacks.Load())
	requireNoAck(t, acks)

	// Restart before height 4 is committed.
	ce, bp, acks = f.engine(t, 1)
	require.False(t, f.accept(ce, b2))
	require.NoError(t, ce.processBlockProposal(ctx, proposalOf(b2)))
	requireNoAck(t, acks)

	require.True(t, f.accept(ce, b1))
	require.NoError(t, ce.processBlockProposal(ctx, proposalOf(b1)))
	requireAck(t, acks, b1)

	// The other validators commit b2. Following their certificate signs nothing.
	ci := f.certificate(t, b2, 0, 2, 3)
	require.NoError(t, ce.commitBlock(ctx, b2, ci, b2.Hash(), func() {}))
	require.Equal(t, int64(4), ce.lastCommitHeight())
	require.Equal(t, b2.Hash(), ce.state.lc.blkHash)
	require.Equal(t, int32(1), bp.rollbacks.Load())

	b3 := f.block(t, 0, b2, time.Now())
	require.NoError(t, ce.processBlockProposal(ctx, proposalOf(b3)))
	requireAck(t, acks, b3)
}

// A validator that has not voted yet (it is still executing) may still switch
// to a later proposal, as when the leader restarts or resets.
func TestValidatorSwitchesProposalBeforeVoting(t *testing.T) {
	f := newLockFixture(t)
	ce, _, _ := f.engine(t, 1)

	b1 := f.block(t, 0, f.prev, time.Now().Add(-2*time.Second))
	b2 := f.block(t, 0, f.prev, time.Now().Add(-time.Second))

	ce.stateInfo.status = Proposed
	ce.stateInfo.blkProp = proposalOf(b1)
	require.True(t, f.accept(ce, b2))
}

// The operator replaced the leader at the height the validator voted on: the
// vote for the old leader's block no longer binds it, and the new leader's
// block replaces it even if it is stamped earlier.
func TestLeaderReplacementReleasesVoteLock(t *testing.T) {
	ctx := context.Background()
	f := newLockFixture(t)
	ce, _, acks := f.engine(t, 1)

	b1 := f.block(t, 0, f.prev, time.Now().Add(-time.Second))
	require.NoError(t, ce.processBlockProposal(ctx, proposalOf(b1)))
	requireAck(t, acks, b1)

	newLeader := f.keys[2].Public()
	ce.leaderUpdates = &leaderUpdate{Candidate: newLeader, Height: 4}
	ce.applyLeaderUpdates()
	require.True(t, ce.leader.Equals(newLeader))

	b2 := f.block(t, 2, f.prev, time.Now().Add(-2*time.Second))
	require.True(t, f.accept(ce, b2))
	require.NoError(t, ce.processBlockProposal(ctx, proposalOf(b2)))
	requireAck(t, acks, b2)
}

// The release on a leader replacement does not outlive a restart. If the
// replacement is not applied again after it (a rollback or a later update
// removed the leader update file before the height was committed), the node
// follows the replaced leader again, and the vote binds again: the replaced
// leader cannot get a second block at that height signed.
func TestVoteBindsAgainWhenReplacementIsLost(t *testing.T) {
	ctx := context.Background()
	f := newLockFixture(t)
	ce, _, acks := f.engine(t, 1)

	x := f.block(t, 0, f.prev, time.Now().Add(-2*time.Second))
	require.NoError(t, ce.processBlockProposal(ctx, proposalOf(x)))
	requireAck(t, acks, x)

	ce.leaderUpdates = &leaderUpdate{Candidate: f.keys[2].Public(), Height: 4}
	ce.applyLeaderUpdates()
	_, locked := ce.voteLock.conflict(4, f.prev.Hash(), types.Hash{1})
	require.False(t, locked, "released while the replacement applies")

	ce, _, acks = f.engine(t, 1) // restart without the leader update
	y := f.block(t, 0, f.prev, time.Now().Add(-time.Second))
	require.False(t, f.accept(ce, y))
	require.NoError(t, ce.processBlockProposal(ctx, proposalOf(y)))
	requireNoAck(t, acks)
}

// A proposal from the replaced leader that is processed after the replacement
// applied, for example because it was queued before, gets no vote. Otherwise
// the vote would bind this node with the new leader as its proposer, and the
// new leader's block would be refused.
func TestValidatorIgnoresReplacedLeaderProposal(t *testing.T) {
	ctx := context.Background()
	f := newLockFixture(t)
	ce, _, acks := f.engine(t, 1)

	newLeader := f.keys[2].Public()
	ce.leaderUpdates = &leaderUpdate{Candidate: newLeader, Height: 4}
	ce.applyLeaderUpdates()

	b1 := f.block(t, 0, f.prev, time.Now().Add(-time.Second))
	require.NoError(t, ce.processBlockProposal(ctx, proposalOf(b1)))
	requireNoAck(t, acks)
	require.Nil(t, ce.state.blkProp)
	require.Nil(t, ce.voteLock.cur)

	b2 := f.block(t, 2, f.prev, time.Now().Add(-2*time.Second))
	require.True(t, f.accept(ce, b2))
	require.NoError(t, ce.processBlockProposal(ctx, proposalOf(b2)))
	requireAck(t, acks, b2)
}

// If the vote cannot be recorded, the validator sends no Ack and rolls the
// block back, so the leader's rebroadcast executes it again and the vote is
// retried.
func TestValidatorRetriesVoteAfterRecordFails(t *testing.T) {
	ctx := context.Background()
	f := newLockFixture(t)
	ce, bp, acks := f.engine(t, 1)

	// A regular file where the directory should be makes the write fail.
	notDir := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(notDir, nil, 0o644))
	ce.voteLock.path = filepath.Join(notDir, "vote-lock.json")

	b1 := f.block(t, 0, f.prev, time.Now().Add(-time.Second))
	require.Error(t, ce.processBlockProposal(ctx, proposalOf(b1)))
	requireNoAck(t, acks)
	require.Equal(t, int32(1), bp.rollbacks.Load())
	require.Nil(t, ce.state.blkProp)
	require.Nil(t, ce.voteLock.cur)

	ce.voteLock.path = f.lockPath
	require.True(t, f.accept(ce, b1))
	require.NoError(t, ce.processBlockProposal(ctx, proposalOf(b1)))
	requireAck(t, acks, b1)
}

// A vote for the new leader's block stays when the leader replacement is
// applied again after a restart (the old leader is back in the params until a
// block at that height is committed).
func TestLeaderReplacementKeepsVoteForNewLeader(t *testing.T) {
	ctx := context.Background()
	f := newLockFixture(t)
	ce, _, acks := f.engine(t, 1)

	newLeader := f.keys[2].Public()
	ce.leaderUpdates = &leaderUpdate{Candidate: newLeader, Height: 4}
	ce.applyLeaderUpdates()
	b1 := f.block(t, 2, f.prev, time.Now().Add(-2*time.Second))
	require.NoError(t, ce.processBlockProposal(ctx, proposalOf(b1)))
	requireAck(t, acks, b1)

	ce, _, acks = f.engine(t, 1)
	ce.leaderUpdates = &leaderUpdate{Candidate: newLeader, Height: 4}
	ce.applyLeaderUpdates()
	require.True(t, ce.leader.Equals(newLeader))

	b2 := f.block(t, 2, f.prev, time.Now().Add(-time.Second))
	require.False(t, f.accept(ce, b2))
	require.NoError(t, ce.processBlockProposal(ctx, proposalOf(b2)))
	requireNoAck(t, acks)
}

// After a restart the leader proposes the block it proposed before, not a new
// one that the validators which voted for the first would refuse.
func TestLeaderProposesRecordedBlockAfterRestart(t *testing.T) {
	ctx := context.Background()
	f := newLockFixture(t)
	ce, _, _ := f.engine(t, 0)
	props := captureProposals(ce)

	require.NoError(t, ce.proposeBlock(ctx))
	first := recvProposal(t, props)
	_, err := os.Stat(f.lockPath)
	require.NoError(t, err)

	time.Sleep(5 * time.Millisecond) // a new block would get a later timestamp
	ce, _, _ = f.engine(t, 0)
	props = captureProposals(ce)
	require.NoError(t, ce.proposeBlock(ctx))
	require.Equal(t, first.Hash(), recvProposal(t, props).Hash())
}

// A Reset by the leader's operator drops the recorded proposal, so the next
// proposal is a new block without the removed transactions.
func TestLeaderResetDropsRecordedProposal(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel) // unblocks the worker if the test fails before the reset
	f := newLockFixture(t)
	ce, bp, _ := f.engine(t, 0)
	props := captureProposals(ce)
	bp.started = make(chan struct{}, 1)
	bp.hold = make(chan struct{})

	errc := make(chan error, 1)
	go func() { errc <- ce.proposeBlock(ctx) }()
	select {
	case <-bp.started:
	case <-time.After(5 * time.Second):
		t.Fatal("block execution did not start")
	}
	first := recvProposal(t, props)

	require.NoError(t, ce.CancelBlockExecution(4, nil))
	select {
	case err := <-errc:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("proposeBlock did not return after the reset")
	}
	require.Len(t, ce.newBlockProposal, 1)
	<-ce.newBlockProposal

	blk, err := ce.voteLock.proposal(4, f.prev.Hash())
	require.NoError(t, err)
	require.Nil(t, blk)
	_, err = os.Stat(f.lockPath)
	require.ErrorIs(t, err, fs.ErrNotExist)

	bp.hold = nil
	time.Sleep(5 * time.Millisecond)
	require.NoError(t, ce.proposeBlock(ctx))
	require.NotEqual(t, first.Hash(), recvProposal(t, props).Hash())
}

// lockFixture is a four-validator network at height 3 whose leader is keys[0].
// Its engines execute blocks with a stub processor and commit them to a real
// block store, so no postgres is needed. They share one vote lock file.
type lockFixture struct {
	keys     []crypto.PrivateKey
	vals     []*ktypes.Validator
	params   *ktypes.NetworkParameters
	valHash  types.Hash
	lockPath string
	prev     *ktypes.Block
}

func newLockFixture(t *testing.T) *lockFixture {
	t.Helper()
	f := &lockFixture{lockPath: filepath.Join(t.TempDir(), "vote-lock.json")}
	valSet := make(map[string]ktypes.Validator)
	for range 4 {
		priv, pub, err := crypto.GenerateSecp256k1Key(nil)
		require.NoError(t, err)
		f.keys = append(f.keys, priv)
		v := &ktypes.Validator{
			AccountID: ktypes.AccountID{Identifier: pub.Bytes(), KeyType: pub.Type()},
			Power:     1,
		}
		f.vals = append(f.vals, v)
		valSet[hex.EncodeToString(pub.Bytes())] = *v
	}
	f.params = &ktypes.NetworkParameters{
		Leader:        ktypes.PublicKey{PublicKey: f.keys[0].Public()},
		MaxBlockSize:  1 << 20,
		MaxVotesPerTx: 100,
	}
	f.valHash = (&ConsensusEngine{validatorSet: valSet}).validatorSetHash()
	f.prev = ktypes.NewBlock(testChainID, 3, types.Hash{}, types.Hash{}, f.valHash, f.params.Hash(), time.Now().Add(-time.Minute), nil)
	return f
}

// engine returns a fresh engine for keys[self], as after a restart: last
// commit f.prev, nothing in progress, the vote lock read from the file.
func (f *lockFixture) engine(t *testing.T, self int) (*ConsensusEngine, *lockTestProcessor, chan *types.AckRes) {
	t.Helper()
	bp := &lockTestProcessor{params: f.params, vals: f.vals}
	vl, err := loadVoteLock(f.lockPath)
	require.NoError(t, err)
	bs, err := store.NewBlockStore(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { bs.Close() })
	ticker := time.NewTicker(time.Hour)
	t.Cleanup(ticker.Stop)

	acks := make(chan *types.AckRes, 8)
	ce := &ConsensusEngine{
		chainID:          testChainID,
		log:              log.DiscardLogger,
		privKey:          f.keys[self],
		pubKey:           f.keys[self].Public(),
		leader:           f.keys[0].Public(),
		blockProcessor:   bp,
		blockStore:       bs,
		mempool:          mempool.New(1<<20, 1<<20),
		voteLock:         vl,
		state:            state{votes: make(map[string]*ktypes.VoteInfo), lc: &lastCommit{}},
		newRound:         make(chan struct{}, 1),
		newBlockProposal: make(chan struct{}, 1),
		haltChan:         make(chan string, 1),
		txSubscribers:    make(map[ktypes.Hash]chan ktypes.TxResult),
		catchupTicker:    ticker,
		catchupTimeout:   time.Hour,
		ackBroadcaster: func(msg *types.AckRes) error {
			acks <- msg
			return nil
		},
		proposalBroadcaster: func(context.Context, *ktypes.Block, []byte) {},
		rstStateBroadcaster: func(int64, []ktypes.Hash) error { return nil },
	}
	ce.updateValidatorSetAndRole()
	ce.setLastCommitInfo(3, nil, f.prev, nil)
	return ce, bp, acks
}

// block returns the block after parent proposed and signed by keys[proposer].
func (f *lockFixture) block(t *testing.T, proposer int, parent *ktypes.Block, stamp time.Time) *ktypes.Block {
	t.Helper()
	blk := ktypes.NewBlock(testChainID, parent.Header.Height+1, parent.Hash(), types.Hash{}, f.valHash, f.params.Hash(), stamp.Truncate(time.Millisecond).UTC(), nil)
	require.NoError(t, blk.Sign(f.keys[proposer]))
	return blk
}

// accept is AcceptProposal for blk as the p2p layer calls it.
func (f *lockFixture) accept(ce *ConsensusEngine, blk *ktypes.Block) bool {
	return ce.AcceptProposal(blk.Header.Height, blk.Hash(), blk.Header.PrevHash, blk.Signature, blk.Header.Timestamp.UnixMilli())
}

// certificate returns commit info for blk with Acks from keys[signers].
func (f *lockFixture) certificate(t *testing.T, blk *ktypes.Block, signers ...int) *ktypes.CommitInfo {
	t.Helper()
	ci := &ktypes.CommitInfo{}
	for _, i := range signers {
		sig, err := ktypes.SignVote(testChainID, blk.Hash(), true, &ci.AppHash, f.keys[i])
		require.NoError(t, err)
		ci.Votes = append(ci.Votes, &ktypes.VoteInfo{AckStatus: ktypes.AckAgree, Signature: *sig})
	}
	return ci
}

func proposalOf(blk *ktypes.Block) *blockProposal {
	return &blockProposal{height: blk.Header.Height, blkHash: blk.Hash(), blk: blk, done: func() {}}
}

func requireAck(t *testing.T, acks chan *types.AckRes, blk *ktypes.Block) {
	t.Helper()
	select {
	case ack := <-acks:
		require.True(t, ack.ACK)
		require.Equal(t, blk.Hash(), ack.BlkHash)
		require.Equal(t, blk.Header.Height, ack.Height)
	case <-time.After(5 * time.Second):
		t.Fatalf("expected an Ack for block %s", blk.Hash())
	}
}

func requireNoAck(t *testing.T, acks chan *types.AckRes) {
	t.Helper()
	require.Never(t, func() bool { return len(acks) > 0 }, 200*time.Millisecond, 10*time.Millisecond)
}

func captureProposals(ce *ConsensusEngine) chan *ktypes.Block {
	props := make(chan *ktypes.Block, 4)
	ce.proposalBroadcaster = func(_ context.Context, blk *ktypes.Block, _ []byte) { props <- blk }
	return props
}

func recvProposal(t *testing.T, props chan *ktypes.Block) *ktypes.Block {
	t.Helper()
	select {
	case blk := <-props:
		return blk
	case <-time.After(5 * time.Second):
		t.Fatal("expected a block proposal")
		return nil
	}
}

// lockTestProcessor executes blocks with no transactions and returns the
// fixture's network parameters and validators. If hold is set, ExecuteBlock
// waits for it or for cancellation.
type lockTestProcessor struct {
	rollbackCountingProcessor
	params  *ktypes.NetworkParameters
	vals    []*ktypes.Validator
	started chan struct{}
	hold    chan struct{}
}

func (p *lockTestProcessor) ConsensusParams() *ktypes.NetworkParameters { return p.params }
func (p *lockTestProcessor) GetValidators() []*ktypes.Validator         { return p.vals }

func (p *lockTestProcessor) ExecuteBlock(ctx context.Context, _ *ktypes.BlockExecRequest, _ bool) (*ktypes.BlockExecResult, error) {
	if p.started != nil {
		p.started <- struct{}{}
	}
	if p.hold != nil {
		select {
		case <-p.hold:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return &ktypes.BlockExecResult{}, nil
}
