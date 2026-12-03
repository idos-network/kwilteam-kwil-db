package consensus

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	ktypes "github.com/trufnetwork/kwil-db/core/types"
	"github.com/trufnetwork/kwil-db/node/types"
)

// otherChainBlock is the next block of f on another chain that has the same
// validator keys and state, signed by the leader key, and a certificate for it
// from keys[signers] signed for that chain.
func otherChainBlock(t *testing.T, f *lockFixture, signers ...int) (*ktypes.Block, *ktypes.CommitInfo) {
	t.Helper()
	const otherChain = "other-chain"
	blk := ktypes.NewBlock(otherChain, f.prev.Header.Height+1, f.prev.Hash(), types.Hash{}, f.valHash, f.params.Hash(),
		time.Now().Truncate(time.Millisecond).UTC(), nil)
	require.NoError(t, blk.Sign(f.keys[0]))

	ci := &ktypes.CommitInfo{}
	for _, i := range signers {
		sig, err := ktypes.SignVote(otherChain, blk.Hash(), true, &ci.AppHash, f.keys[i])
		require.NoError(t, err)
		ci.Votes = append(ci.Votes, &ktypes.VoteInfo{AckStatus: ktypes.AckAgree, Signature: *sig})
	}
	return blk, ci
}

// A block of another chain is rejected even when the same keys signed it and
// its certificate there, and neither the proposal nor the commit path takes it
// (IDOS-7).
func TestRejectBlockOfAnotherChain(t *testing.T) {
	ctx := context.Background()
	f := newLockFixture(t)

	blk, ci := otherChainBlock(t, f, 0, 2, 3)

	ce, _, acks := f.engine(t, 1)
	require.ErrorContains(t, ce.validateBlock(blk), `block is for chain "other-chain"`)
	require.ErrorContains(t, ce.verifyVotes(ci, blk.Hash()), "invalid voteInfo signature")

	// As a proposal: the leader's signature is valid, but the block is not.
	require.True(t, f.accept(ce, blk))
	require.ErrorContains(t, ce.processBlockProposal(ctx, proposalOf(blk)), "block is for chain")
	select {
	case ack := <-acks:
		require.False(t, ack.ACK, "a block of another chain must be Nacked")
		require.Equal(t, types.NackStatusInvalidBlock, *ack.NackStatus)
	case <-time.After(5 * time.Second):
		t.Fatal("expected a Nack")
	}

	// As a committed block with its certificate, as a sentry or in block sync.
	ce, _, _ = f.engine(t, 1)
	require.Error(t, ce.processAndCommit(ctx, blk, ci, blk.Hash(), true))
	require.Equal(t, int64(3), ce.lastCommitHeight())

	// A block of this chain from the same keys is committed.
	own := f.block(t, 0, f.prev, time.Now())
	require.NoError(t, ce.processAndCommit(ctx, own, f.certificate(t, own, 0, 2, 3), own.Hash(), true))
	require.Equal(t, int64(4), ce.lastCommitHeight())
}

// A version 0 block, as created before the chain ID was added to the header,
// is rejected. Validators running the new version make no such blocks.
func TestRejectBlockVersion0(t *testing.T) {
	f := newLockFixture(t)
	ce, _, _ := f.engine(t, 1)

	blk := f.block(t, 0, f.prev, time.Now())
	blk.Header.Version = 0
	blk.Header.ChainID = ""
	require.ErrorContains(t, ce.validateBlock(blk), "block version mismatch")
}

// A vote recorded before the upgrade to block version 1 is for a block that
// no upgraded node accepts. It doesn't stop the validator from voting for the
// block the leader proposes after the upgrade, which a record for this version
// would (IDOS-7).
func TestVoteLockDropsOldBlockVersion(t *testing.T) {
	ctx := context.Background()
	f := newLockFixture(t)

	writeRecord := func(version *uint16) {
		rec := map[string]any{
			"height":     f.prev.Header.Height + 1,
			"prev_hash":  f.prev.Hash(),
			"block_hash": types.Hash{7},
			"proposer":   types.HexBytes(f.keys[0].Public().Bytes()),
		}
		if version != nil {
			rec["block_version"] = *version
		}
		data, err := json.Marshal(rec)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(f.lockPath, data, 0o644))
	}

	current := uint16(ktypes.BlockVersion)
	writeRecord(&current)
	vl, err := loadVoteLock(f.lockPath)
	require.NoError(t, err)
	_, locked := vl.conflict(f.prev.Header.Height+1, f.prev.Hash(), types.Hash{8})
	require.True(t, locked, "a record for this block version binds")

	writeRecord(nil) // written by a version without block_version
	ce, _, acks := f.engine(t, 1)
	blk := f.block(t, 0, f.prev, time.Now())
	require.True(t, f.accept(ce, blk))
	require.NoError(t, ce.processBlockProposal(ctx, proposalOf(blk)))
	requireAck(t, acks, blk)

	// The new vote replaced the old record on disk.
	vl, err = loadVoteLock(f.lockPath)
	require.NoError(t, err)
	require.NotNil(t, vl.cur)
	require.Equal(t, blk.Hash(), vl.cur.BlockHash)
	require.Equal(t, uint16(ktypes.BlockVersion), vl.cur.BlockVersion)
}
