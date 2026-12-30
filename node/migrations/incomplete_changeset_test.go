package migrations

import (
	"bytes"
	"context"
	"math"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/trufnetwork/kwil-db/config"
	"github.com/trufnetwork/kwil-db/core/types"
	"github.com/trufnetwork/kwil-db/node/pg"
	"github.com/trufnetwork/kwil-db/node/types/sql"
)

const replayedNamespace = "sample"

var testMigrationHeights = config.MigrationParams{StartHeight: 1, EndHeight: 10}

// chunkTx stands in for Postgres, so the test runs in the plain unit-test pass.
type chunkTx struct {
	chunks      map[int64][]byte
	storedTotal int64
	statements  []string // all but the reads of chunks, namespaces and the last applied height
	commits     int
	rolledBack  bool
}

func (tx *chunkTx) BeginTx(context.Context) (sql.Tx, error) { return tx, nil }
func (tx *chunkTx) Commit(context.Context) error            { tx.commits++; return nil }
func (tx *chunkTx) Rollback(context.Context) error          { tx.rolledBack = tx.commits == 0; return nil }
func (tx *chunkTx) Execute(_ context.Context, stmt string, args ...any) (*sql.ResultSet, error) {
	switch stmt {
	case getChangesetsSQL:
		chunk, found := tx.chunks[args[1].(int64)]
		if !found {
			return &sql.ResultSet{}, nil
		}
		return &sql.ResultSet{Rows: [][]any{{chunk}}}, nil
	case getNamespacesSQL:
		return &sql.ResultSet{Rows: [][]any{{replayedNamespace}}}, nil
	case getLastChangesetSQL:
		return &sql.ResultSet{}, nil
	}

	tx.statements = append(tx.statements, stmt)
	if stmt == updateChangesetMetadataSQL && len(args) > 1 && args[1] != tx.storedTotal {
		return &sql.ResultSet{}, nil
	}
	return &sql.ResultSet{Status: sql.CommandTag{RowsAffected: 1}}, nil
}

func oneRowChangeset(t *testing.T) []byte {
	var buf bytes.Buffer
	require.NoError(t, pg.StreamElement(&buf, &pg.Relation{
		Schema: replayedNamespace, Table: "items", Columns: []*pg.Column{{Name: "label", Type: types.TextType}},
	}))
	require.NoError(t, pg.StreamElement(&buf, &pg.ChangesetEntry{
		NewTuple: []*pg.TupleColumn{{ValueType: pg.NullValue}},
	}))
	return buf.Bytes()
}

func TestApplyChangesetMissingChunk(t *testing.T) {
	changeset := oneRowChangeset(t)
	for _, testCase := range []struct {
		name      string
		chunks    map[int64][]byte
		wantError string
	}{
		{name: "first", chunks: map[int64][]byte{1: changeset}, wantError: "chunk 0 of 2 at height 1: changeset not found"},
		{name: "second", chunks: map[int64][]byte{0: changeset}, wantError: "chunk 1 of 2 at height 1: changeset not found"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			tx := &chunkTx{chunks: testCase.chunks}
			const height, totalChunks = 1, 2
			err := applyChangeset(context.Background(), nil, tx, height, totalChunks)
			require.ErrorIs(t, err, ErrChangesetNotFound)
			require.EqualError(t, err, testCase.wantError)
			require.Zero(t, tx.commits)
			require.True(t, tx.rolledBack)
		})
	}
}

func TestApplyChangesetLeftoverBytes(t *testing.T) {
	for _, testCase := range []struct {
		name      string
		leftover  []byte
		wantError string
	}{
		{name: "one", leftover: make([]byte, 1), wantError: "1 leftover bytes after the last changeset element at height 1"},
		{name: "two", leftover: make([]byte, 2), wantError: "2 leftover bytes after the last changeset element at height 1"},
		{name: "three", leftover: make([]byte, 3), wantError: "3 leftover bytes after the last changeset element at height 1"},
		{name: "four", leftover: make([]byte, 4), wantError: "4 leftover bytes after the last changeset element at height 1"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			tx := &chunkTx{chunks: map[int64][]byte{0: append(oneRowChangeset(t), testCase.leftover...)}}
			const height, totalChunks = 1, 1
			err := applyChangeset(context.Background(), nil, tx, height, totalChunks)
			require.EqualError(t, err, testCase.wantError)
			require.Zero(t, tx.commits)
			require.True(t, tx.rolledBack)
		})
	}
}

func TestApplyCompleteChangeset(t *testing.T) {
	changeset := oneRowChangeset(t)
	const insideFirstElement = 10

	t.Run("element split over two chunks", func(t *testing.T) {
		tx := &chunkTx{chunks: map[int64][]byte{0: changeset[:insideFirstElement], 1: changeset[insideFirstElement:]}}
		const height, totalChunks = 1, 2
		require.NoError(t, applyChangeset(context.Background(), nil, tx, height, totalChunks))
		require.Len(t, tx.statements, 1)
		require.Contains(t, tx.statements[0], "INSERT INTO ")
		require.Equal(t, 1, tx.commits)
	})

	t.Run("one chunk of zero bytes", func(t *testing.T) {
		tx := &chunkTx{chunks: map[int64][]byte{0: {}}}
		const height, totalChunks = 1, 1
		require.NoError(t, applyChangeset(context.Background(), nil, tx, height, totalChunks))
		require.Empty(t, tx.statements)
		require.Equal(t, 1, tx.commits)
	})
}

func TestInsertChangesetRefusesOutOfRangeChunk(t *testing.T) {
	for _, testCase := range []struct {
		name        string
		chunkIdx    uint64
		totalChunks uint64
		wantError   string
	}{
		{name: "index equal to total", chunkIdx: 2, totalChunks: 2, wantError: "invalid chunk index 2 for 2 chunks at height 1"},
		{name: "index above total", chunkIdx: 5, totalChunks: 2, wantError: "invalid chunk index 5 for 2 chunks at height 1"},
		{name: "index negative as int64", chunkIdx: 1 << 63, totalChunks: 2, wantError: "invalid chunk index 9223372036854775808 for 2 chunks at height 1"},
		{name: "no chunks", chunkIdx: 0, totalChunks: 0, wantError: "invalid chunk index 0 for 0 chunks at height 1"},
		{name: "total above column maximum", chunkIdx: 0, totalChunks: math.MaxInt32 + 1, wantError: "invalid total of 2147483648 chunks at height 1"},
		{name: "total negative as int64", chunkIdx: 0, totalChunks: math.MaxUint64, wantError: "invalid total of 18446744073709551615 chunks at height 1"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			tx := &chunkTx{storedTotal: int64(testCase.totalChunks)}
			chunk := &changesetMigration{Height: 1, ChunkIdx: testCase.chunkIdx, TotalChunks: testCase.totalChunks}
			require.EqualError(t, chunk.insertChangeset(context.Background(), tx, testMigrationHeights), testCase.wantError)
			require.Empty(t, tx.statements)
			require.Zero(t, tx.commits)
		})
	}
}

func TestInsertChangesetRefusesAnotherTotal(t *testing.T) {
	tx := &chunkTx{storedTotal: 2}
	chunk := &changesetMigration{Height: 1, ChunkIdx: 2, TotalChunks: 3}
	require.EqualError(t, chunk.insertChangeset(context.Background(), tx, testMigrationHeights),
		"chunk 2 declares 3 chunks at height 1, which differs from the stored total")
	require.Zero(t, tx.commits)
	require.True(t, tx.rolledBack)
}

func TestInsertValidChunk(t *testing.T) {
	tx := &chunkTx{storedTotal: 2}
	chunk := &changesetMigration{Height: 1, ChunkIdx: 1, TotalChunks: 2}
	require.NoError(t, chunk.insertChangeset(context.Background(), tx, testMigrationHeights))
	require.Contains(t, tx.statements, insertChangesetSQL)
	require.Contains(t, tx.statements, updateChangesetMetadataSQL)
	require.Equal(t, 1, tx.commits)
}
