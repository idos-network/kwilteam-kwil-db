package pg

import (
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
	t.Run("inconsistent old and new counts", func(t *testing.T) {
		for _, offset := range []int{6, 10} {
			data := make([]byte, 15)
			binary.LittleEndian.PutUint32(data[offset:], 2)
			require.Error(t, new(ChangesetEntry).UnmarshalBinary(data))
		}
	})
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
