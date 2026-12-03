package pg

import (
	"encoding/hex"
	"testing"

	"github.com/jackc/pglogrepl"
	"github.com/stretchr/testify/assert"
)

func textTuple(vals ...string) *pglogrepl.TupleData {
	td := &pglogrepl.TupleData{ColumnNum: uint16(len(vals))}
	for _, v := range vals {
		td.Columns = append(td.Columns, &pglogrepl.TupleDataColumn{
			DataType: pglogrepl.TupleDataTypeText,
			Length:   uint32(len(v)),
			Data:     []byte(v),
		})
	}
	return td
}

func relMsg(namespace, name string) *pglogrepl.RelationMessageV2 {
	return &pglogrepl.RelationMessageV2{RelationMessage: pglogrepl.RelationMessage{
		Namespace:    namespace,
		RelationName: name,
	}}
}

// The encodings feed the commit hash and so the app hash. These are the exact
// bytes for each message type; a change here is a consensus change.
func TestEncodeMsgFormat(t *testing.T) {
	tuple := textTuple("x", "ty")
	tupleHex := "0002" + "74" + "00000001" + "78" + "74" + "00000002" + "7479"
	relHex := "00000006" + hex.EncodeToString([]byte("ds_a.t"))

	mixed := &pglogrepl.TupleData{ColumnNum: 3, Columns: []*pglogrepl.TupleDataColumn{
		{DataType: pglogrepl.TupleDataTypeText, Length: 2, Data: []byte("ab")},
		{DataType: pglogrepl.TupleDataTypeNull},
		{DataType: pglogrepl.TupleDataTypeToast},
	}}

	rels := map[uint32]*pglogrepl.RelationMessageV2{
		1: relMsg("ds_a", "b"),
		2: relMsg("ds_a", "c"),
	}

	tests := []struct {
		name string
		got  []byte
		want string
	}{
		{"tuple", encodeTupleData(tuple), tupleHex},
		{"nil tuple", encodeTupleData(nil), "00"},
		{"null and toast columns", encodeTupleData(mixed), "0003" + "74" + "00000002" + "6162" + "6e" + "75"},
		{"insert", encodeInsertMsg("ds_a.t", &pglogrepl.InsertMessage{Tuple: tuple}),
			"49" + relHex + tupleHex},
		{"update", encodeUpdateMsg("ds_a.t", &pglogrepl.UpdateMessage{
			OldTupleType: pglogrepl.UpdateMessageTupleTypeOld, OldTuple: tuple, NewTuple: tuple}),
			"55" + relHex + "4f" + tupleHex + tupleHex},
		{"update without old tuple", encodeUpdateMsg("ds_a.t", &pglogrepl.UpdateMessage{NewTuple: tuple}),
			"55" + relHex + "00" + "00" + tupleHex},
		{"delete", encodeDeleteMsg("ds_a.t", &pglogrepl.DeleteMessage{
			OldTupleType: pglogrepl.DeleteMessageTupleTypeOld, OldTuple: tuple}),
			"44" + relHex + "4f" + tupleHex},
		{"truncate skips other relations", encodeTruncateMsg(rels, &pglogrepl.TruncateMessage{
			Option: 1, RelationIDs: []uint32{1, 9, 2}}),
			"54" + "01" + "00000006" + hex.EncodeToString([]byte("ds_a.b")) +
				"00000006" + hex.EncodeToString([]byte("ds_a.c"))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, hex.EncodeToString(tt.got))
		})
	}
}

// Each pair encoded to the same bytes before the length prefixes and message
// types were added (IDOS-29).
func TestEncodeMsgNoCollisions(t *testing.T) {
	t.Run("value boundary moves across a 't'", func(t *testing.T) {
		assert.NotEqual(t, encodeTupleData(textTuple("x", "ty")), encodeTupleData(textTuple("xt", "y")))
		assert.NotEqual(t, encodeTupleData(textTuple("", "tx")), encodeTupleData(textTuple("t", "x")))
	})

	t.Run("insert into tO vs delete from t", func(t *testing.T) {
		row := textTuple("a")
		ins := encodeInsertMsg("ds_a.tO", &pglogrepl.InsertMessage{Tuple: row})
		del := encodeDeleteMsg("ds_a.t", &pglogrepl.DeleteMessage{
			OldTupleType: pglogrepl.DeleteMessageTupleTypeOld, OldTuple: row})
		assert.NotEqual(t, ins, del)
	})

	t.Run("truncated relation names", func(t *testing.T) {
		two := map[uint32]*pglogrepl.RelationMessageV2{1: relMsg("ds_a", "b"), 2: relMsg("ds_a", "c")}
		one := map[uint32]*pglogrepl.RelationMessageV2{1: relMsg("ds_a", "bds_a.c")} // quoted name
		assert.NotEqual(t,
			encodeTruncateMsg(two, &pglogrepl.TruncateMessage{RelationIDs: []uint32{1, 2}}),
			encodeTruncateMsg(one, &pglogrepl.TruncateMessage{RelationIDs: []uint32{1}}))
	})
}
