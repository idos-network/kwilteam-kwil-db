package pg

import (
	"context"
	"encoding/binary"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/trufnetwork/kwil-db/core/types"
)

func TestChangesetCounts(t *testing.T) {
	t.Run("missing tuple column", func(t *testing.T) {
		data := make([]byte, 10)
		binary.BigEndian.PutUint32(data[6:], 1)
		require.Error(t, new(Tuple).UnmarshalBinary(data))
	})
	t.Run("delete ends with zero new columns", func(t *testing.T) {
		entry := ChangesetEntry{OldTuple: []*TupleColumn{{ValueType: NullValue}}}
		data, err := entry.MarshalBinary()
		require.NoError(t, err)
		var decoded ChangesetEntry
		require.NoError(t, decoded.UnmarshalBinary(data))
		require.Len(t, decoded.OldTuple, 1)
		require.Empty(t, decoded.NewTuple)
		for n := range data {
			require.Error(t, new(ChangesetEntry).UnmarshalBinary(data[:n]))
		}
	})
	t.Run("incomplete relation", func(t *testing.T) {
		rel := Relation{Schema: "s", Table: "t", Columns: []*Column{{Name: "c", Type: types.TextType}}}
		data, err := rel.MarshalBinary()
		require.NoError(t, err)
		for n := range 16 {
			require.Error(t, new(Relation).UnmarshalBinary(data[:n]))
		}
		binary.BigEndian.PutUint32(data[12:], 4)
		require.Error(t, new(Relation).UnmarshalBinary(data))
	})
}

func TestRelationColumnNeedsType(t *testing.T) {
	relation := Relation{Schema: "s", Table: "t", Columns: []*Column{{Name: "a", Type: types.TextType}, {Name: "b"}}}
	data, err := relation.MarshalBinary()
	require.NoError(t, err)
	require.Error(t, new(Relation).UnmarshalBinary(data))
}

func TestEntryMatchesColumnCountOfRelation(t *testing.T) {
	value := &TupleColumn{ValueType: SerializedValue, Data: []byte("v")}
	oneValue := []*TupleColumn{value}
	twoValues := []*TupleColumn{value, value}
	oneColumn := &Relation{Schema: "s", Table: "t", Columns: []*Column{{Name: "a", Type: types.TextType}}}
	twoColumns := &Relation{Schema: "s", Table: "t", Columns: []*Column{{Name: "a", Type: types.TextType}, {Name: "b", Type: types.TextType}}}

	t.Run("decode", func(t *testing.T) {
		_, _, err := (&ChangesetEntry{NewTuple: twoValues}).DecodeTuples(oneColumn)
		require.Error(t, err)
	})
	for name, tc := range map[string]struct {
		entry    *ChangesetEntry
		relation *Relation
	}{
		"insert with a missing column": {&ChangesetEntry{NewTuple: oneValue}, twoColumns},
		"update with a missing column": {&ChangesetEntry{OldTuple: oneValue, NewTuple: oneValue}, twoColumns},
		"delete with a missing column": {&ChangesetEntry{OldTuple: oneValue}, twoColumns},
		"delete with a surplus column": {&ChangesetEntry{OldTuple: twoValues}, oneColumn},
	} {
		t.Run(name, func(t *testing.T) {
			db := &recordExec{}
			require.Error(t, tc.entry.ApplyChangesetEntry(context.Background(), db, tc.relation))
			require.Zero(t, db.calls)
		})
	}
}

func FuzzChangesetDecoders(f *testing.F) {
	f.Add([]byte{})
	f.Add(make([]byte, 6))
	f.Add(make([]byte, 14))
	for _, v := range []interface{ MarshalBinary() ([]byte, error) }{
		&Relation{Schema: "s", Table: "t", Columns: []*Column{{Name: "c", Type: types.TextType}}},
		&ChangesetEntry{OldTuple: []*TupleColumn{{ValueType: NullValue}}},
		&Tuple{Columns: []*TupleColumn{{ValueType: NullValue}}},
	} {
		data, err := v.MarshalBinary()
		if err != nil {
			f.Fatal(err)
		}
		f.Add(data)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 4096 {
			t.Skip()
		}
		_ = new(ChangesetEntry).UnmarshalBinary(data)
		_ = new(Relation).UnmarshalBinary(data)
		_ = new(Tuple).UnmarshalBinary(data)
	})
}
