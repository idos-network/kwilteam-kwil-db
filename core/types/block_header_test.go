package types

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestBlockHeader_EncodeDecode(t *testing.T) {
	t.Run("encode and decode header", func(t *testing.T) {
		timestamp := time.Now().UTC().Truncate(time.Millisecond)
		original := &BlockHeader{
			Version:          1,
			ChainID:          testChainID,
			Height:           100,
			NumTxns:          5,
			PrevHash:         Hash{1, 2, 3},
			PrevAppHash:      Hash{4, 5, 6},
			ValidatorSetHash: Hash{7, 8, 9},
			Timestamp:        timestamp,
			MerkleRoot:       Hash{10, 11, 12},
		}

		encoded := EncodeBlockHeader(original)
		decoded, err := DecodeBlockHeader(bytes.NewReader(encoded))
		require.NoError(t, err)

		require.Equal(t, original.Version, decoded.Version)
		require.Equal(t, original.ChainID, decoded.ChainID)
		require.Equal(t, original.Height, decoded.Height)
		require.Equal(t, original.NumTxns, decoded.NumTxns)
		require.Equal(t, original.PrevHash, decoded.PrevHash)
		require.Equal(t, original.PrevAppHash, decoded.PrevAppHash)
		require.Equal(t, original.ValidatorSetHash, decoded.ValidatorSetHash)
		require.Equal(t, original.Timestamp.UTC(), decoded.Timestamp)
		require.Equal(t, original.MerkleRoot, decoded.MerkleRoot)

		if !reflect.DeepEqual(original, decoded) {
			t.Errorf("expected %+v, got %+v", original, decoded)
		}
	})

	t.Run("decode with insufficient data", func(t *testing.T) {
		_, err := DecodeBlockHeader(bytes.NewReader([]byte{1, 2, 3}))
		require.Error(t, err)
	})

	t.Run("decode with empty reader", func(t *testing.T) {
		_, err := DecodeBlockHeader(bytes.NewReader(nil))
		require.Error(t, err)
	})

	t.Run("string representation", func(t *testing.T) {
		timestamp := time.Date(2023, 1, 1, 0, 0, 0, 0, time.UTC)
		header := &BlockHeader{
			Version:          1,
			Height:           100,
			NumTxns:          5,
			PrevHash:         Hash{1, 2, 3},
			PrevAppHash:      Hash{4, 5, 6},
			ValidatorSetHash: Hash{7, 8, 9},
			Timestamp:        timestamp,
			MerkleRoot:       Hash{10, 11, 12},
		}
		str := header.String()
		require.Contains(t, str, "Height: 100")
		require.Contains(t, str, "2023-01-01T00:00:00Z")
	})

	t.Run("write to failed writer", func(t *testing.T) {
		header := &BlockHeader{
			Version:    1,
			Height:     100,
			NumTxns:    5,
			Timestamp:  time.Now(),
			MerkleRoot: Hash{1, 2, 3},
		}
		err := header.writeBlockHeader(&failingWriter{})
		require.Error(t, err)
	})
}

// v0Header is a version 0 header, as stored before IDOS-7.
func v0Header() *BlockHeader {
	return &BlockHeader{
		Version:           0,
		Height:            100,
		NumTxns:           5,
		PrevHash:          Hash{1, 2, 3},
		PrevAppHash:       Hash{4, 5, 6},
		ValidatorSetHash:  Hash{7, 8, 9},
		NetworkParamsHash: Hash{13, 14},
		Timestamp:         time.UnixMilli(1729890593000).UTC(),
		MerkleRoot:        Hash{10, 11, 12},
	}
}

func TestBlockHeaderChainID(t *testing.T) {
	// Version 0 headers encode and hash as before the chain ID was added, so
	// the hashes of stored blocks, and the PrevHash of the first version 1
	// block, don't change.
	t.Run("version 0 hash unchanged", func(t *testing.T) {
		hdr := v0Header()
		require.Equal(t, "a2ed67bb43d895821b14fa86e0aabe766cb9d2f5e98ef88aa0f85be6bfaa2612", hdr.Hash().String())

		decoded, err := DecodeBlockHeader(bytes.NewReader(EncodeBlockHeader(hdr)))
		require.NoError(t, err)
		require.Equal(t, hdr, decoded)

		// A version 0 header has no chain ID in its encoding.
		hdr.ChainID = testChainID
		require.Equal(t, "a2ed67bb43d895821b14fa86e0aabe766cb9d2f5e98ef88aa0f85be6bfaa2612", hdr.Hash().String())
	})

	t.Run("version 1 hash covers the chain ID", func(t *testing.T) {
		a := v0Header()
		a.Version = 1
		a.ChainID = testChainID
		b := *a
		b.ChainID = "other-chain"
		c := *a
		c.ChainID = ""

		require.NotEqual(t, a.Hash(), b.Hash())
		require.NotEqual(t, a.Hash(), c.Hash())
		require.NotEqual(t, c.Hash(), v0Header().Hash())

		for _, hdr := range []*BlockHeader{a, &b, &c} {
			decoded, err := DecodeBlockHeader(bytes.NewReader(EncodeBlockHeader(hdr)))
			require.NoError(t, err)
			require.Equal(t, hdr, decoded)
			require.Equal(t, hdr.Hash(), decoded.Hash())
		}
	})

	t.Run("unknown version", func(t *testing.T) {
		hdr := v0Header()
		hdr.Version = BlockVersion + 1
		_, err := DecodeBlockHeader(bytes.NewReader(EncodeBlockHeader(hdr)))
		require.ErrorContains(t, err, "unknown block header version")
	})

	t.Run("new block", func(t *testing.T) {
		blk := NewBlock(testChainID, 1, Hash{}, Hash{}, Hash{}, Hash{}, time.Now(), nil)
		require.Equal(t, uint16(BlockVersion), blk.Header.Version)
		require.Equal(t, testChainID, blk.Header.ChainID)

		decoded, err := DecodeBlock(EncodeBlock(blk))
		require.NoError(t, err)
		require.Equal(t, testChainID, decoded.Header.ChainID)
		require.Equal(t, blk.Hash(), decoded.Hash())
	})

	t.Run("json", func(t *testing.T) {
		hdr := v0Header()
		hdr.Version = 1
		hdr.ChainID = testChainID
		b, err := json.Marshal(hdr)
		require.NoError(t, err)
		require.Contains(t, string(b), `"chain_id":"`+testChainID+`"`)

		var decoded BlockHeader
		require.NoError(t, json.Unmarshal(b, &decoded))
		require.Equal(t, hdr, &decoded)

		// omitted for version 0 headers
		b, err = json.Marshal(v0Header())
		require.NoError(t, err)
		require.NotContains(t, string(b), "chain_id")
	})
}

type failingWriter struct{}

func (w *failingWriter) Write(p []byte) (n int, err error) {
	return 0, bytes.ErrTooLarge
}
