package migrations

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/trufnetwork/kwil-db/core/types"
	"github.com/trufnetwork/kwil-db/node/pg"
)

const (
	replayHeight      = 7
	replayTotalChunks = 1
)

// insertsInto returns a changeset that inserts one row into the table "items" of each schema.
func insertsInto(t *testing.T, schemas ...string) []byte {
	var changeset bytes.Buffer
	for i, schema := range schemas {
		require.NoError(t, pg.StreamElement(&changeset, &pg.Relation{
			Schema: schema, Table: "items", Columns: []*pg.Column{{Name: "label", Type: types.TextType}},
		}))
		require.NoError(t, pg.StreamElement(&changeset, &pg.ChangesetEntry{
			RelationIdx: uint32(i), NewTuple: []*pg.TupleColumn{{ValueType: pg.NullValue}},
		}))
	}
	return changeset.Bytes()
}

func refusedSchemaError(schema string) string {
	return fmt.Sprintf("changeset at height %d names schema %q, which is not a namespace a migration copies", replayHeight, schema)
}

func TestReplayRefusesSchemasThatAreNoNamespace(t *testing.T) {
	for _, schema := range []string{
		"kwild_engine", "kwild_voting", "kwild_accts", "kwild_events", "kwild_internal", "kwild_chain", "kwild_migrations",
		"pg_catalog", "information_schema", "public", "info",
		"unknown", "Main",
	} {
		t.Run(schema, func(t *testing.T) {
			tx := &relationTx{chunk: insertsInto(t, schema), namespaces: []string{"main", "info", "notes"}}
			err := applyChangeset(context.Background(), nil, tx, replayHeight, replayTotalChunks)
			require.EqualError(t, err, refusedSchemaError(schema))
			require.Empty(t, tx.writes)
			require.Zero(t, tx.commits)
			require.True(t, tx.rolledBack)
		})
	}
}

func TestReplayUndoesInsertsBeforeARefusedSchema(t *testing.T) {
	tx := &relationTx{chunk: insertsInto(t, "main", "kwild_voting"), namespaces: []string{"main", "info"}}
	err := applyChangeset(context.Background(), nil, tx, replayHeight, replayTotalChunks)
	require.EqualError(t, err, refusedSchemaError("kwild_voting"))
	require.Len(t, tx.writes, 1)
	require.Zero(t, tx.commits)
	require.True(t, tx.rolledBack)
}

func TestReplayAppliesNamespaces(t *testing.T) {
	namespaces := []string{"main", "notes", "kwil_erc20_meta", "kwild_custom"}
	for _, namespace := range namespaces {
		t.Run(namespace, func(t *testing.T) {
			tx := &relationTx{chunk: insertsInto(t, namespace), namespaces: append([]string{"info"}, namespaces...)}
			require.NoError(t, applyChangeset(context.Background(), nil, tx, replayHeight, replayTotalChunks))
			require.Len(t, tx.writes, 1)
			require.Contains(t, tx.writes[0], "INSERT INTO ")
			require.Equal(t, 1, tx.commits)
		})
	}
}

func TestReplayStopsWhenNamespacesCannotBeRead(t *testing.T) {
	readFailure := errors.New("connection lost")
	tx := &relationTx{chunk: insertsInto(t, "main"), namespacesErr: readFailure}
	err := applyChangeset(context.Background(), nil, tx, replayHeight, replayTotalChunks)
	require.ErrorIs(t, err, readFailure)
	require.Empty(t, tx.writes)
	require.Zero(t, tx.commits)
	require.True(t, tx.rolledBack)
}
