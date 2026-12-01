package node

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/libp2p/go-libp2p/core/host"
	mock "github.com/libp2p/go-libp2p/p2p/net/mock"
	"github.com/stretchr/testify/require"

	"github.com/trufnetwork/kwil-db/core/log"
	ktypes "github.com/trufnetwork/kwil-db/core/types"
)

// TestGetBlkHeightRejectsForgedBody checks that block sync by height only
// accepts a response whose block body hashes to the hash in the response, so a
// peer can't pair a real block hash and commit info with another body.
func TestGetBlkHeightRejectsForgedBody(t *testing.T) {
	ctx := context.Background()
	const height = 10

	goodBlk, _ := createTestBlock(height, 2)
	ci := &ktypes.CommitInfo{AppHash: fakeAppHash(height)}
	good := &anchorBS{hash: goodBlk.Hash(), blk: goodBlk, ci: ci}

	// Other transactions under a consistent header (merkle root, tx count):
	// passes block validation, but its hash isn't the claimed one.
	forgedBlk, _ := createTestBlock(height, 1)
	forged := &anchorBS{hash: goodBlk.Hash(), blk: forgedBlk, ci: ci}

	// The real header with other transactions.
	tamperedBlk, _ := createTestBlock(height, 2)
	tamperedBlk.Txns[0] = newTx(99, "mallory", "forged")
	tampered := &anchorBS{hash: tamperedBlk.Hash(), blk: tamperedBlk, ci: ci}

	// A block for another height under that block's real hash.
	otherBlk, _ := createTestBlock(height+1, 2)
	otherHeight := &anchorBS{hash: otherBlk.Hash(), blk: otherBlk, ci: ci}

	// setup starts one serving peer per block store and returns the host of a
	// node connected to all of them.
	setup := func(t *testing.T, stores ...blockStore) host.Host {
		mn := mock.New()
		t.Cleanup(func() { mn.Close() })
		dir := t.TempDir()
		for i, bs := range stores {
			_, _, _, ss, _, err := newTestStatesyncer(ctx, t, mn, filepath.Join(dir, "peer", string(rune('a'+i))), testSSConfig(false, nil))
			require.NoError(t, err)
			ss.blockStore = bs
		}
		hMe, _, _, _, _, err := newTestStatesyncer(ctx, t, mn, filepath.Join(dir, "me"), testSSConfig(false, nil))
		require.NoError(t, err)
		require.NoError(t, mn.LinkAll())
		require.NoError(t, mn.ConnectAllButSelf())
		return hMe
	}

	t.Run("skips forged peers", func(t *testing.T) {
		hMe := setup(t, forged, tampered, otherHeight, good)
		for range 5 { // peer order is random
			hash, rawBlk, gotCI, _, err := getBlkHeight(ctx, height, hMe, log.DiscardLogger, nil)
			require.NoError(t, err)
			require.Equal(t, goodBlk.Hash(), hash)
			blk, err := ktypes.DecodeBlock(rawBlk)
			require.NoError(t, err)
			require.Equal(t, goodBlk.Hash(), blk.Hash())
			require.Equal(t, ci.AppHash, gotCI.AppHash)
		}
	})

	t.Run("only forged peers", func(t *testing.T) {
		hMe := setup(t, forged, tampered, otherHeight)
		_, _, _, _, err := getBlkHeight(ctx, height, hMe, log.DiscardLogger, nil)
		require.ErrorContains(t, err, "all peers failed")
	})
}
