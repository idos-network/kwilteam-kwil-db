package consensus

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/trufnetwork/kwil-db/core/crypto"
	"github.com/trufnetwork/kwil-db/core/log"
	ktypes "github.com/trufnetwork/kwil-db/core/types"
	"github.com/trufnetwork/kwil-db/node/types"
)

// The commit info of a block comes from the peer that announced or served the
// block. Only its votes are signed (block ID and app hash), so a peer can send
// any app hash, votes, param or validator updates with a real block. These
// tests check that such a commit info neither halts the node nor makes it roll
// back, and that block sync and catch-up fetch the block again instead of
// stopping.

// forgedParamUpdates are valid param updates that the block did not produce.
var forgedParamUpdates = ktypes.ParamUpdates{ktypes.ParamNameMaxBlockSize: int64(1)}

// forgedValidatorUpdates are validator updates that the block did not produce.
var forgedValidatorUpdates = []*ktypes.Validator{{
	AccountID: ktypes.AccountID{Identifier: types.HexBytes{1, 2, 3}, KeyType: crypto.KeyTypeSecp256k1},
	Power:     100,
}}

// forgedCommitInfos are commit infos for blk that a peer can make up.
func forgedCommitInfos(t *testing.T, f *lockFixture, blk *ktypes.Block) map[string]*ktypes.CommitInfo {
	t.Helper()
	otherAppHash := f.certificate(t, blk, 0, 2, 3)
	otherAppHash.AppHash = types.Hash{1} // the votes signed the zero app hash
	return map[string]*ktypes.CommitInfo{
		"no votes":       {AppHash: types.Hash{1}},
		"other app hash": otherAppHash,
		"minority":       f.certificate(t, blk, 2),
	}
}

func requireNoHalt(t *testing.T, ce *ConsensusEngine) {
	t.Helper()
	select {
	case reason := <-ce.haltChan:
		t.Fatalf("node halted: %s", reason)
	default:
	}
}

// requireCommitted checks that blk is the last committed block and that the
// commit info stored with it has the node's own (empty) param and validator
// updates.
func requireCommitted(t *testing.T, ce *ConsensusEngine, blk *ktypes.Block) {
	t.Helper()
	require.Equal(t, blk.Header.Height, ce.lastCommitHeight())
	require.Equal(t, blk.Hash(), ce.state.lc.blkHash)
	_, ci, err := ce.blockStore.Get(blk.Hash())
	require.NoError(t, err)
	require.Empty(t, ci.ParamUpdates)
	require.Empty(t, ci.ValidatorUpdates)
}

// A validator that executed the proposal gets a block announcement for it
// with a made-up commit info. It must neither halt nor roll back, and must
// still commit the block on the real commit info.
func TestBlockAnnouncementWithForgedCommitInfo(t *testing.T) {
	ctx := context.Background()
	f := newLockFixture(t)
	blk := f.block(t, 0, f.prev, time.Now())

	for name, ci := range forgedCommitInfos(t, f, blk) {
		t.Run(name, func(t *testing.T) {
			ce, bp, acks := f.engine(t, 1)
			require.NoError(t, ce.processBlockProposal(ctx, proposalOf(blk)))
			requireAck(t, acks, blk)

			err := ce.commitBlock(ctx, blk, ci, blk.Hash(), func() {})
			require.ErrorIs(t, err, errInvalidBlock)
			requireNoHalt(t, ce)
			require.Equal(t, f.prev.Header.Height, ce.lastCommitHeight())
			require.Equal(t, f.prev.Header.Height, ce.stateInfo.hasBlock.Load())

			// Another block for this height with a made-up certificate must not
			// make the validator drop the block it executed.
			other := f.block(t, 0, f.prev, time.Now().Add(time.Second))
			err = ce.commitBlock(ctx, other, &ktypes.CommitInfo{}, other.Hash(), func() {})
			require.ErrorIs(t, err, errInvalidBlock)
			require.Zero(t, bp.rollbacks.Load())
			require.Equal(t, blk.Hash(), ce.state.blkProp.blkHash)

			require.NoError(t, ce.commitBlock(ctx, blk, f.certificate(t, blk, 0, 2, 3), blk.Hash(), func() {}))
			requireNoHalt(t, ce)
			requireCommitted(t, ce, blk)
		})
	}
}

// Param and validator updates are not signed. With a matching app hash,
// different updates in the commit info come from the peer: the node commits
// the block and stores its own updates, on every commit path.
func TestForgedUpdatesDoNotHalt(t *testing.T) {
	ctx := context.Background()
	f := newLockFixture(t)
	blk := f.block(t, 0, f.prev, time.Now())
	ci := f.certificate(t, blk, 0, 2, 3)
	ci.ParamUpdates = forgedParamUpdates
	ci.ValidatorUpdates = forgedValidatorUpdates
	require.NoError(t, ktypes.ValidateUpdates(ci.ParamUpdates))

	t.Run("announcement after executing the proposal", func(t *testing.T) {
		ce, _, acks := f.engine(t, 1)
		require.NoError(t, ce.processBlockProposal(ctx, proposalOf(blk)))
		requireAck(t, acks, blk)

		require.NoError(t, ce.commitBlock(ctx, blk, ci, blk.Hash(), func() {}))
		requireNoHalt(t, ce)
		requireCommitted(t, ce, blk)
	})

	t.Run("block sync", func(t *testing.T) {
		ce, _, _ := f.engine(t, 1)
		require.NoError(t, ce.processAndCommit(ctx, blk, ci, blk.Hash(), true))
		requireNoHalt(t, ce)
		requireCommitted(t, ce, blk)
	})

	t.Run("catch-up", func(t *testing.T) {
		ce, _, acks := f.engine(t, 1)
		require.NoError(t, ce.processBlockProposal(ctx, proposalOf(blk)))
		requireAck(t, acks, blk)
		ce.blkRequester = func(context.Context, int64) (types.Hash, []byte, *ktypes.CommitInfo, int64, error) {
			return blk.Hash(), ktypes.EncodeBlock(blk), ci, blk.Header.Height, nil
		}

		require.NoError(t, ce.processCurrentBlock(ctx))
		requireNoHalt(t, ce)
		requireCommitted(t, ce, blk)
	})
}

// servedBlock is one response of a block requester.
type servedBlock struct {
	blk *ktypes.Block
	ci  *ktypes.CommitInfo
}

// sequenceRequester serves resps in order for the next height, and then
// ErrBlkNotFound. It counts the requests.
func sequenceRequester(resps []servedBlock, calls *atomic.Int32) BlkRequester {
	return func(_ context.Context, height int64) (types.Hash, []byte, *ktypes.CommitInfo, int64, error) {
		n := int(calls.Add(1)) - 1
		if n >= len(resps) || resps[n].blk.Header.Height != height {
			return types.Hash{}, nil, nil, 0, types.ErrBlkNotFound
		}
		r := resps[n]
		return r.blk.Hash(), ktypes.EncodeBlock(r.blk), r.ci, r.blk.Header.Height, nil
	}
}

// Block sync gets a made-up commit info from one peer and then the real one.
// It must fetch the block again and commit it instead of stopping the node.
func TestBlockSyncRetriesForgedCommitInfo(t *testing.T) {
	ctx := context.Background()
	f := newLockFixture(t)
	blk := f.block(t, 0, f.prev, time.Now())
	honest := servedBlock{blk, f.certificate(t, blk, 0, 2, 3)}

	for name, ci := range forgedCommitInfos(t, f, blk) {
		forged := servedBlock{blk, ci}

		t.Run(name+"/syncBlockWithRetry", func(t *testing.T) {
			ce, _, _ := f.engine(t, 1)
			var calls atomic.Int32
			ce.blkRequester = sequenceRequester([]servedBlock{forged, honest}, &calls)

			require.NoError(t, ce.syncBlockWithRetry(ctx, blk.Header.Height))
			require.Equal(t, int32(2), calls.Load())
			requireNoHalt(t, ce)
			requireCommitted(t, ce, blk)
		})

		t.Run(name+"/replayBlockFromNetwork", func(t *testing.T) {
			ce, _, _ := f.engine(t, 1)
			var calls atomic.Int32
			ce.blkRequester = sequenceRequester([]servedBlock{forged, honest}, &calls)

			require.NoError(t, ce.replayBlockFromNetwork(ctx))
			require.Equal(t, int32(3), calls.Load()) // forged, honest, not found at the next height
			requireNoHalt(t, ce)
			requireCommitted(t, ce, blk)
		})
	}
}

// The validator catch-up (processCurrentBlock) fetches the block the
// validator executed. A made-up commit info must not halt it, and a made-up
// certificate for another block must not make it roll back. It fetches the
// block again and commits it.
func TestCatchupWithForgedCommitInfo(t *testing.T) {
	ctx := context.Background()
	f := newLockFixture(t)
	blk := f.block(t, 0, f.prev, time.Now())
	honest := servedBlock{blk, f.certificate(t, blk, 0, 2, 3)}
	other := f.block(t, 0, f.prev, time.Now().Add(time.Second))

	forged := map[string]servedBlock{
		"other block, no votes": {other, &ktypes.CommitInfo{}},
	}
	for name, ci := range forgedCommitInfos(t, f, blk) {
		forged[name] = servedBlock{blk, ci}
	}

	for name, resp := range forged {
		t.Run(name, func(t *testing.T) {
			ce, bp, acks := f.engine(t, 1)
			require.NoError(t, ce.processBlockProposal(ctx, proposalOf(blk)))
			requireAck(t, acks, blk)
			var calls atomic.Int32
			ce.blkRequester = sequenceRequester([]servedBlock{resp, honest}, &calls)

			require.NoError(t, ce.processCurrentBlock(ctx))
			require.Equal(t, int32(2), calls.Load())
			require.Zero(t, bp.rollbacks.Load())
			requireNoHalt(t, ce)
			requireCommitted(t, ce, blk)
		})
	}
}

// A node that keeps getting blocks that don't verify still stops after
// getBlockReties attempts, as before, so a real divergence is not hidden.
func TestRetryInvalidBlockGivesUp(t *testing.T) {
	ce := &ConsensusEngine{log: log.DiscardLogger}
	retrier := newBlkBackoff()
	for range getBlockReties {
		retrier.Duration() // count an attempt without waiting
	}
	err := ce.retryInvalidBlock(context.Background(), retrier, 4, errInvalidBlock)
	require.ErrorIs(t, err, errInvalidBlock)
}
