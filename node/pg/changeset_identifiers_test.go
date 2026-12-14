package pg

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/trufnetwork/kwil-db/core/types"
)

func TestChangesetIdentifiers(t *testing.T) {
	rel := Relation{Schema: `My"Schema`, Table: "Order", Columns: []*Column{
		{Name: `a"b`, Type: types.TextType}, {Name: "select", Type: types.TextType},
	}}
	data, err := rel.MarshalBinary()
	require.NoError(t, err)
	var decoded Relation
	require.NoError(t, decoded.UnmarshalBinary(data))

	old := []*TupleColumn{{ValueType: SerializedValue, Data: []byte("before")}, {ValueType: NullValue}}
	next := []*TupleColumn{{ValueType: SerializedValue, Data: []byte("after")}, {ValueType: NullValue}}
	for _, tc := range []struct {
		entry ChangesetEntry
		sql   string
		args  []any
	}{
		{ChangesetEntry{NewTuple: next}, `INSERT INTO "My""Schema"."Order" ("a""b", "select") VALUES ($1, $2) ON CONFLICT DO NOTHING`, []any{"after", nil}},
		{ChangesetEntry{OldTuple: old, NewTuple: next}, `UPDATE "My""Schema"."Order" SET "a""b" = $1, "select" = $2 WHERE "a""b" = $3 AND "select" IS NULL`, []any{"after", nil, "before"}},
		{ChangesetEntry{OldTuple: old}, `DELETE FROM "My""Schema"."Order" WHERE "a""b" = $1 AND "select" IS NULL`, []any{"before"}},
	} {
		t.Run(tc.entry.Kind(), func(t *testing.T) {
			db := new(recordExec)
			require.NoError(t, tc.entry.ApplyChangesetEntry(context.Background(), db, &decoded))
			require.Equal(t, 1, db.calls)
			require.Equal(t, tc.sql, db.stmt)
			require.Equal(t, tc.args, db.args)
		})
	}
}

func TestChangesetInvalidIdentifiers(t *testing.T) {
	for _, rel := range []Relation{
		{Schema: "s\x00", Table: "t"},
		{Schema: "s", Table: ""},
		{Schema: "s", Table: "t", Columns: []*Column{{Name: "\xff", Type: types.TextType}}},
		{Schema: "s", Table: strings.Repeat("x", 64)},
	} {
		data, err := rel.MarshalBinary()
		require.NoError(t, err)
		require.Error(t, new(Relation).UnmarshalBinary(data))
	}
	// An absent schema is representable on the wire, but cannot select a replay target.
	db := new(recordExec)
	entry := ChangesetEntry{NewTuple: []*TupleColumn{{ValueType: NullValue}}}
	require.Error(t, entry.ApplyChangesetEntry(context.Background(), db, &Relation{Table: "t", Columns: []*Column{{Name: "x", Type: types.TextType}}}))
	require.Zero(t, db.calls)
}
