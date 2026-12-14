package migrations

import (
	"bytes"
	"context"
	"math"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/trufnetwork/kwil-db/core/types"
	"github.com/trufnetwork/kwil-db/node/pg"
	"github.com/trufnetwork/kwil-db/node/types/sql"
)

// Single-chunk transaction fixture. The real stream reader and entry application
// run unchanged, including the deferred rollback after a successful commit.
type relationTx struct {
	chunk      []byte
	writes     []string
	commits    int
	rolledBack bool
}

func (tx *relationTx) BeginTx(context.Context) (sql.Tx, error) { return tx, nil }
func (tx *relationTx) Commit(context.Context) error            { tx.commits++; return nil }
func (tx *relationTx) Rollback(context.Context) error          { tx.rolledBack = tx.commits == 0; return nil }
func (tx *relationTx) Execute(_ context.Context, stmt string, _ ...any) (*sql.ResultSet, error) {
	if stmt == getChangesetsSQL {
		return &sql.ResultSet{Rows: [][]any{{tx.chunk}}}, nil
	}
	tx.writes = append(tx.writes, stmt)
	return &sql.ResultSet{}, nil
}

func TestChangesetRelationIndex(t *testing.T) {
	for _, tt := range []struct {
		name        string
		hasRelation bool
		index       uint32
		valid       bool
	}{
		{"no relation", false, 0, false},
		{"one past end", true, 1, false},
		{"maximum index", true, math.MaxUint32, false},
		{"last valid index", true, 0, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			if tt.hasRelation {
				require.NoError(t, pg.StreamElement(&buf, &pg.Relation{
					Schema: "sample", Table: "items", Columns: []*pg.Column{{Name: "label", Type: types.TextType}},
				}))
			}
			require.NoError(t, pg.StreamElement(&buf, &pg.ChangesetEntry{
				RelationIdx: tt.index, NewTuple: []*pg.TupleColumn{{ValueType: pg.NullValue}},
			}))
			tx := &relationTx{chunk: buf.Bytes()}
			err := applyChangeset(context.Background(), nil, tx, 1, 1)
			if tt.valid {
				require.NoError(t, err)
				require.Equal(t, []string{"INSERT INTO sample.items (label) VALUES ($1) ON CONFLICT DO NOTHING"}, tx.writes)
				require.Equal(t, 1, tx.commits)
				return
			}
			require.ErrorContains(t, err, "invalid relation index")
			require.Empty(t, tx.writes)
			require.Zero(t, tx.commits)
			require.True(t, tx.rolledBack)
		})
	}
}
