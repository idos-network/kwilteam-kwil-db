package migrations

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/trufnetwork/kwil-db/node/snapshotter"
)

// The RPC handlers report ErrNoActiveMigration and ErrDataUnavailable as client
// errors and everything else as a node fault, so each case must land on the
// right side.

type listSnapshotter struct {
	snapshots []*snapshotter.Snapshot
}

func (s *listSnapshotter) CreateSnapshot(context.Context, uint64, string, []string, []string, []string) error {
	return nil
}

func (s *listSnapshotter) LoadSnapshotChunk(height uint64, format uint32, chunkIdx uint32) ([]byte, error) {
	return []byte{byte(chunkIdx)}, nil
}

func (s *listSnapshotter) ListSnapshots() []*snapshotter.Snapshot { return s.snapshots }

func TestMigrator_NoActiveMigration(t *testing.T) {
	m := &Migrator{}

	_, err := m.GetChangesetMetadata(1)
	require.ErrorIs(t, err, ErrNoActiveMigration)
	_, err = m.GetChangeset(1, 0)
	require.ErrorIs(t, err, ErrNoActiveMigration)
	_, err = m.GetGenesisSnapshotChunk(0)
	require.ErrorIs(t, err, ErrNoActiveMigration)
}

func TestMigrator_ChangesetAvailability(t *testing.T) {
	dir := t.TempDir()
	m := &Migrator{
		dir:             dir,
		activeMigration: &activeMigration{StartHeight: 10, EndHeight: 20},
		lastChangeset:   12,
	}

	// Height 11 is recorded with two chunks, but only chunk 0 is on disk.
	// Height 12 is recorded, but its metadata file is missing.
	require.NoError(t, ensureChangesetDir(dir, 11))
	require.NoError(t, (&ChangesetMetadata{Height: 11, Chunks: 2, ChunkSizes: []int64{3, 3}}).
		saveAs(formatChangesetMetadataFilename(dir, 11)))
	require.NoError(t, os.WriteFile(formatChangesetFilename(dir, 11, 0), []byte("abc"), 0o644))

	for _, tc := range []struct {
		name   string
		height int64
	}{
		{"before the start of the migration", 9},
		{"after the end of the migration", 21},
		{"not recorded yet", 13},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := m.GetChangesetMetadata(tc.height)
			require.ErrorIs(t, err, ErrDataUnavailable)
			_, err = m.GetChangeset(tc.height, 0)
			require.ErrorIs(t, err, ErrDataUnavailable)
		})
	}

	t.Run("index out of range", func(t *testing.T) {
		for _, idx := range []int64{-1, 2} {
			_, err := m.GetChangeset(11, idx)
			require.ErrorIs(t, err, ErrDataUnavailable, "index %d", idx)
		}
	})

	t.Run("recorded changeset", func(t *testing.T) {
		md, err := m.GetChangesetMetadata(11)
		require.NoError(t, err)
		require.Equal(t, int64(2), md.Chunks)

		bts, err := m.GetChangeset(11, 0)
		require.NoError(t, err)
		require.Equal(t, []byte("abc"), bts)
	})

	t.Run("missing files are node faults", func(t *testing.T) {
		_, err := m.GetChangesetMetadata(12)
		require.Error(t, err)
		require.False(t, errors.Is(err, ErrDataUnavailable), "got %v", err)

		_, err = m.GetChangeset(11, 1)
		require.Error(t, err)
		require.False(t, errors.Is(err, ErrDataUnavailable), "got %v", err)
	})
}

func TestMigrator_GenesisSnapshotChunkAvailability(t *testing.T) {
	snaps := &listSnapshotter{}
	m := &Migrator{
		activeMigration: &activeMigration{StartHeight: 10, EndHeight: 20},
		snapshotter:     snaps,
	}

	_, err := m.GetGenesisSnapshotChunk(0)
	require.ErrorIs(t, err, ErrDataUnavailable, "no snapshot yet")

	snaps.snapshots = []*snapshotter.Snapshot{{Height: 10, ChunkCount: 2}}

	_, err = m.GetGenesisSnapshotChunk(2)
	require.ErrorIs(t, err, ErrDataUnavailable, "chunk index out of range")

	bts, err := m.GetGenesisSnapshotChunk(1)
	require.NoError(t, err)
	require.Equal(t, []byte{1}, bts)
}
