//go:build pglive

package pg

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestChangesetReplayQuotedNames(t *testing.T) {
	const (
		schema = `"ds_My""Schema"`
		table  = schema + `."order"`
	)
	ctx := context.Background()

	db, err := NewDB(ctx, cfg)
	require.NoError(t, err)
	defer db.Close()

	executeCommitted := func(statement string) {
		db.AutoCommit(true)
		defer db.AutoCommit(false)
		_, err := db.Execute(ctx, statement, QueryModeExec)
		require.NoError(t, err)
	}
	executeCommitted(`DROP SCHEMA IF EXISTS ` + schema + ` CASCADE`)
	executeCommitted(`CREATE SCHEMA ` + schema)
	defer executeCommitted(`DROP SCHEMA ` + schema + ` CASCADE`)
	executeCommitted(`CREATE TABLE ` + table + ` ("Title" text, "select" text)`)

	for _, step := range []struct {
		name      string
		statement string
		wantRows  [][]any
	}{
		{"insert", `INSERT INTO ` + table + ` VALUES ('before', NULL)`, [][]any{{"before", nil}}},
		{"update", `UPDATE ` + table + ` SET "Title" = 'after', "select" = 'chosen'`, [][]any{{"after", "chosen"}}},
		{"delete", `DELETE FROM ` + table, [][]any{}},
	} {
		entry, relation := captureAndRollBack(t, db, step.statement)
		data, err := relation.MarshalBinary()
		require.NoError(t, err, step.name)
		var received Relation
		require.NoError(t, received.UnmarshalBinary(data), step.name)
		replayAndCommit(t, db, entry, &received)

		result, err := db.Query(ctx, `SELECT "Title", "select" FROM `+table)
		require.NoError(t, err, step.name)
		require.Equal(t, step.wantRows, result.Rows, step.name)
	}
}
