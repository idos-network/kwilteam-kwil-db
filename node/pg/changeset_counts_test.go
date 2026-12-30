package pg

import (
	"context"
	"encoding/binary"
	"runtime"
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
		data := encodedDelete(t)
		var decoded ChangesetEntry
		require.NoError(t, decoded.UnmarshalBinary(data))
		require.Len(t, decoded.OldTuple, 1)
		require.Empty(t, decoded.NewTuple)
		require.Equal(t, CSEntryKindDelete, decoded.Kind())
	})
	t.Run("incomplete entry", func(t *testing.T) {
		require.Error(t, new(ChangesetEntry).UnmarshalBinary(make([]byte, 6)))
		data := encodedDelete(t)
		for n := range data {
			require.Error(t, new(ChangesetEntry).UnmarshalBinary(data[:n]), "first %d bytes", n)
		}
	})
	t.Run("incomplete relation", func(t *testing.T) {
		require.Error(t, new(Relation).UnmarshalBinary(make([]byte, 6)))
		require.Error(t, new(Relation).UnmarshalBinary(make([]byte, 10)))
		data := encodedRelation(t)
		for n := range data {
			require.Error(t, new(Relation).UnmarshalBinary(data[:n]), "first %d bytes", n)
		}
	})
	t.Run("relation with fewer columns than it claims", func(t *testing.T) {
		data := encodedRelation(t)
		const columnCountOffset = 12 // version, "s" and "t" with their lengths
		binary.BigEndian.PutUint32(data[columnCountOffset:], 4)
		require.Error(t, new(Relation).UnmarshalBinary(data))
	})
}

func encodedDelete(t *testing.T) []byte {
	t.Helper()

	data, err := ChangesetEntry{OldTuple: []*TupleColumn{{ValueType: NullValue}}}.MarshalBinary()
	require.NoError(t, err)
	return data
}

func encodedRelation(t *testing.T) []byte {
	t.Helper()

	relation := Relation{Schema: "s", Table: "t", Columns: []*Column{{Name: "c", Type: types.TextType}}}
	data, err := relation.MarshalBinary()
	require.NoError(t, err)
	return data
}

func TestChangesetCountsAreCheckedBeforeAllocation(t *testing.T) {
	const claimed = 1 << 24
	const maxAllocated = 1 << 20

	for _, tc := range []struct {
		name        string
		size        int
		countOffset int
		byteOrder   binary.ByteOrder
		decode      func([]byte) error
	}{
		{"old columns of an entry", 14, 6, binary.LittleEndian, new(ChangesetEntry).UnmarshalBinary},
		{"new columns of an entry", 15, 10, binary.LittleEndian, new(ChangesetEntry).UnmarshalBinary},
		{"columns of a relation", 14, 10, binary.BigEndian, new(Relation).UnmarshalBinary},
		{"columns of a tuple", 10, 6, binary.BigEndian, new(Tuple).UnmarshalBinary},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := make([]byte, tc.size)
			tc.byteOrder.PutUint32(data[tc.countOffset:], claimed)

			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			err := tc.decode(data)
			runtime.ReadMemStats(&after)

			require.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(maxAllocated))
			require.Error(t, err)
		})
	}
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
	f.Add(make([]byte, 10))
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
