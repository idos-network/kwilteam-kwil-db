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

// relationTx stands in for Postgres, so the test runs in the plain unit-test pass.
type relationTx struct {
	chunk         []byte
	namespaces    []string
	namespacesErr error
	writes        []string
	commits       int
	rolledBack    bool
}

func (tx *relationTx) BeginTx(context.Context) (sql.Tx, error) { return tx, nil }
func (tx *relationTx) Commit(context.Context) error            { tx.commits++; return nil }
func (tx *relationTx) Rollback(context.Context) error          { tx.rolledBack = tx.commits == 0; return nil }
func (tx *relationTx) Execute(_ context.Context, stmt string, _ ...any) (*sql.ResultSet, error) {
	switch stmt {
	case getChangesetsSQL:
		return &sql.ResultSet{Rows: [][]any{{tx.chunk}}}, nil
	case getNamespacesSQL:
		if tx.namespacesErr != nil {
			return nil, tx.namespacesErr
		}
		rows := make([][]any, len(tx.namespaces))
		for i, namespace := range tx.namespaces {
			rows[i] = []any{namespace}
		}
		return &sql.ResultSet{Rows: rows}, nil
	}
	tx.writes = append(tx.writes, stmt)
	return &sql.ResultSet{}, nil
}

func TestChangesetRelationIndex(t *testing.T) {
	for _, testCase := range []struct {
		name        string
		hasRelation bool
		index       uint32
		wantError   string
	}{
		{name: "no relation", hasRelation: false, index: 0, wantError: "invalid relation index 0 for 0 relations at height 1"},
		{name: "one past end", hasRelation: true, index: 1, wantError: "invalid relation index 1 for 1 relations at height 1"},
		{name: "maximum index", hasRelation: true, index: math.MaxUint32, wantError: "invalid relation index 4294967295 for 1 relations at height 1"},
		{name: "last valid index", hasRelation: true, index: 0},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			var buf bytes.Buffer
			if testCase.hasRelation {
				require.NoError(t, pg.StreamElement(&buf, &pg.Relation{
					Schema: "sample", Table: "items", Columns: []*pg.Column{{Name: "label", Type: types.TextType}},
				}))
			}
			require.NoError(t, pg.StreamElement(&buf, &pg.ChangesetEntry{
				RelationIdx: testCase.index, NewTuple: []*pg.TupleColumn{{ValueType: pg.NullValue}},
			}))
			tx := &relationTx{chunk: buf.Bytes(), namespaces: []string{"sample"}}
			const height, totalChunks = 1, 1
			err := applyChangeset(context.Background(), nil, tx, height, totalChunks)
			if testCase.wantError == "" {
				require.NoError(t, err)
				require.Len(t, tx.writes, 1)
				require.Contains(t, tx.writes[0], "INSERT INTO ")
				require.Equal(t, 1, tx.commits)
				return
			}
			require.EqualError(t, err, testCase.wantError)
			require.Empty(t, tx.writes)
			require.Zero(t, tx.commits)
			require.True(t, tx.rolledBack)
		})
	}
}
