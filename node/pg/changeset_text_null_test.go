package pg

import (
	"context"
	"strconv"
	"testing"

	"github.com/jackc/pglogrepl"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"
	"github.com/trufnetwork/kwil-db/core/types"
)

func textColumn(value string) *pglogrepl.TupleDataColumn {
	return &pglogrepl.TupleDataColumn{DataType: pglogrepl.TupleDataTypeText, Data: []byte(value)}
}

func nullColumn() *pglogrepl.TupleDataColumn {
	return &pglogrepl.TupleDataColumn{DataType: pglogrepl.TupleDataTypeNull}
}

// Columns are named c0, c1, ... in order.
func captureTuple(t *testing.T, columnType *datatype, columns ...*pglogrepl.TupleDataColumn) (*Relation, []*TupleColumn) {
	t.Helper()

	typeMap := pgtype.NewMap()
	source := &pglogrepl.RelationMessageV2{}
	relation := &Relation{Schema: "ds_x", Table: "notes"}
	for i := range columns {
		source.Columns = append(source.Columns, &pglogrepl.RelationMessageColumn{DataType: columnType.OID(typeMap)})
		relation.Columns = append(relation.Columns, &Column{Name: "c" + strconv.Itoa(i), Type: columnType.KwilType})
	}

	tuple, err := convertPgxTuple(&pglogrepl.TupleData{Columns: columns}, source, OidTypesMap(typeMap))
	require.NoError(t, err)
	return relation, tuple.Columns
}

func sendOverWire(t *testing.T, entry *ChangesetEntry) *ChangesetEntry {
	t.Helper()

	data, err := entry.MarshalBinary()
	require.NoError(t, err)
	received := &ChangesetEntry{}
	require.NoError(t, received.UnmarshalBinary(data))
	return received
}

func requireReplayedInsert(t *testing.T, want []any, columnType *datatype, columns ...*pglogrepl.TupleDataColumn) {
	t.Helper()

	relation, newTuple := captureTuple(t, columnType, columns...)
	captured := &ChangesetEntry{NewTuple: newTuple}

	_, values, err := captured.DecodeTuples(relation)
	require.NoError(t, err)
	require.Equal(t, want, values, "before the wire")

	_, values, err = sendOverWire(t, captured).DecodeTuples(relation)
	require.NoError(t, err)
	require.Equal(t, want, values, "after the wire")
}

func TestChangesetKeepsTextNullApartFromSQLNull(t *testing.T) {
	t.Run("text NULL", func(t *testing.T) {
		requireReplayedInsert(t, []any{"NULL"}, textType, textColumn("NULL"))
	})
	t.Run("SQL NULL and text NULL in one row", func(t *testing.T) {
		requireReplayedInsert(t, []any{nil, "NULL"}, textType, nullColumn(), textColumn("NULL"))
	})
	t.Run("quoted text NULL", func(t *testing.T) {
		requireReplayedInsert(t, []any{`"NULL"`}, textType, textColumn(`"NULL"`))
	})
}

func TestReplayMatchesOldTextNullByValue(t *testing.T) {
	relation, oldTuple := captureTuple(t, textType, textColumn("id-1"), textColumn("NULL"))

	t.Run("update", func(t *testing.T) {
		_, newTuple := captureTuple(t, textType, textColumn("id-1"), textColumn("next"))
		update := sendOverWire(t, &ChangesetEntry{OldTuple: oldTuple, NewTuple: newTuple})

		db := &recordExec{}
		require.NoError(t, update.ApplyChangesetEntry(context.Background(), db, relation))
		require.Equal(t, `UPDATE "ds_x"."notes" SET "c0" = $1, "c1" = $2 WHERE "c0" = $3 AND "c1" = $4`, db.stmt)
		require.Equal(t, []any{"id-1", "next", "id-1", "NULL"}, db.args)
	})

	t.Run("delete", func(t *testing.T) {
		deletion := &ChangesetEntry{OldTuple: oldTuple}

		db := &recordExec{}
		require.NoError(t, deletion.ApplyChangesetEntry(context.Background(), db, relation))
		require.Equal(t, `DELETE FROM "ds_x"."notes" WHERE "c0" = $1 AND "c1" = $2`, db.stmt)
		require.Equal(t, []any{"id-1", "NULL"}, db.args)
	})
}

func TestTextArrayChangesetRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		name  string
		array string
		want  []*string
	}{
		{"NULL element and text NULL", `{NULL,"NULL",a}`, []*string{nil, ptrFor("NULL"), ptrFor("a")}},
		{"quoted and escaped elements", `{"null","","a,b","q\"uote","back\\slash",plain}`,
			toPtrSlice([]string{"null", "", "a,b", `q"uote`, `back\slash`, "plain"})},
		{"one empty string", `{""}`, []*string{ptrFor("")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireReplayedInsert(t, []any{tc.want}, textArrayType, textColumn(tc.array))
		})
	}
}

func TestTextArrayChangesetRejectsUnsupportedArrays(t *testing.T) {
	for name, array := range map[string]string{
		"no braces":              `a,b`,
		"unterminated quote":     `{"a}`,
		"two dimensions":         `{{a},{b}}`,
		"custom lower bound":     `[0:1]={a,b}`,
		"text after the closing": `{a}b}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := textArrayType.SerializeChangeset(array)
			require.Error(t, err)
		})
	}
}

func TestEmptyArrayIsReplayedAsEmptyArray(t *testing.T) {
	const id = "3146857c-8671-4f4e-99bd-fcc621f9d3d1"
	uuid, err := types.ParseUUID(id)
	require.NoError(t, err)
	decimal, err := types.ParseDecimal("1.50")
	require.NoError(t, err)

	for _, tc := range []struct {
		arrayType *datatype
		wantEmpty any
		filled    string
		want      any
	}{
		{textArrayType, []*string{}, `{a,b}`, toPtrSlice([]string{"a", "b"})},
		{intArrayType, []*int64{}, `{1,2}`, toPtrSlice([]int64{1, 2})},
		{int4ArrayType, []*int32{}, `{1,2}`, toPtrSlice([]int32{1, 2})},
		{boolArrayType, []*bool{}, `{t,f}`, toPtrSlice([]bool{true, false})},
		{blobArrayType, []*[]byte{}, `{"\\x61","\\x"}`, toPtrSlice([][]byte{[]byte("a"), {}})},
		{uuidArrayType, []*types.UUID{}, `{` + id + `}`, []*types.UUID{uuid}},
		{decimalArrayType, []*types.Decimal{}, `{1.50}`, []*types.Decimal{decimal}},
	} {
		t.Run(tc.arrayType.KwilType.String(), func(t *testing.T) {
			t.Run("filled", func(t *testing.T) {
				requireReplayedInsert(t, []any{tc.want}, tc.arrayType, textColumn(tc.filled))
			})
			t.Run("empty", func(t *testing.T) {
				requireReplayedInsert(t, []any{tc.wantEmpty}, tc.arrayType, textColumn(`{}`))
			})
		})
	}
}

func TestDecimalChangesetKeepsSmallValues(t *testing.T) {
	for _, text := range []string{"0.0000001000", "0.00000012", "0.0000001", "-0.0000005", "0.000001", "123.456"} {
		t.Run(text, func(t *testing.T) {
			decimal, err := types.ParseDecimal(text)
			require.NoError(t, err)
			requireReplayedInsert(t, []any{decimal}, decimalType, textColumn(text))
		})
	}

	t.Run("array element", func(t *testing.T) {
		decimal, err := types.ParseDecimal("0.0000001")
		require.NoError(t, err)
		requireReplayedInsert(t, []any{[]*types.Decimal{decimal, nil}}, decimalArrayType, textColumn("{0.0000001,NULL}"))
	})
}
