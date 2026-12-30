package migrations

import (
	"bytes"
	"context"
	"math"
	"math/big"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/trufnetwork/kwil-db/core/crypto"
	"github.com/trufnetwork/kwil-db/core/types"
	"github.com/trufnetwork/kwil-db/node/accounts"
	"github.com/trufnetwork/kwil-db/node/pg"
)

const (
	invalidCountError      = "invalid block spends count"
	spendCountOffset       = 2 // after the uint16 version
	blockSpendsHeaderSize  = spendCountOffset + 4
	hostileSpendCount      = 1 << 24
	maxAllocatedForRefusal = 1 << 20
)

// encodedSpends is a raw BlockSpends element, so a test can claim a count that MarshalBinary never writes.
type encodedSpends []byte

func (encodedSpends) Prefix() byte                     { return pg.BlockSpendsType }
func (e encodedSpends) MarshalBinary() ([]byte, error) { return e, nil }

func spendsClaiming(count uint32) encodedSpends {
	data := make(encodedSpends, blockSpendsHeaderSize)
	types.SerializationByteOrder.PutUint32(data[spendCountOffset:], count)
	return data
}

func sampleSpends() []*accounts.Spend {
	return []*accounts.Spend{
		{Account: &types.AccountID{Identifier: []byte{1, 2, 3}, KeyType: crypto.KeyTypeSecp256k1}, Amount: big.NewInt(100), Nonce: 1},
		{Account: &types.AccountID{Identifier: []byte{4, 5}, KeyType: crypto.KeyTypeEd25519}, Amount: new(big.Int).Lsh(big.NewInt(1), 100), Nonce: 7},
		{Account: &types.AccountID{Identifier: []byte{6}, KeyType: crypto.KeyTypeSecp256k1}, Amount: big.NewInt(0), Nonce: math.MaxUint64},
	}
}

func allocatedBytes(run func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	run()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

func TestBlockSpendsCountIsCheckedBeforeAllocation(t *testing.T) {
	t.Run("large count", func(t *testing.T) {
		data := spendsClaiming(hostileSpendCount)
		var err error
		allocated := allocatedBytes(func() { err = new(BlockSpends).UnmarshalBinary(data) })
		require.Less(t, allocated, uint64(maxAllocatedForRefusal))
		require.EqualError(t, err, invalidCountError)
	})
	t.Run("maximum count", func(t *testing.T) {
		require.EqualError(t, new(BlockSpends).UnmarshalBinary(spendsClaiming(math.MaxUint32)), invalidCountError)
	})
}

func TestBlockSpendsRoundTrip(t *testing.T) {
	for _, count := range []int{0, 1, 3} {
		spends := sampleSpends()[:count]
		data, err := BlockSpends{Spends: spends}.MarshalBinary()
		require.NoError(t, err)

		var decoded BlockSpends
		require.NoError(t, decoded.UnmarshalBinary(data))
		require.Len(t, decoded.Spends, count)
		for i, want := range spends {
			got := decoded.Spends[i]
			require.Equal(t, want.Account, got.Account)
			require.Equal(t, want.Amount.String(), got.Amount.String())
			require.Equal(t, want.Nonce, got.Nonce)
		}
	}
}

func TestBlockSpendsCountBoundary(t *testing.T) {
	const present = 2
	data, err := BlockSpends{Spends: sampleSpends()[:present]}.MarshalBinary()
	require.NoError(t, err)
	largestAccepted := uint32((len(data) - blockSpendsHeaderSize) / spendLengthPrefixSize)

	for _, testCase := range []struct {
		name      string
		count     uint32
		wantError string
	}{
		{"one more than present", present + 1, "EOF"},
		{"largest the data could hold", largestAccepted, "EOF"},
		{"one more than the data could hold", largestAccepted + 1, invalidCountError},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			types.SerializationByteOrder.PutUint32(data[spendCountOffset:], testCase.count)
			require.EqualError(t, new(BlockSpends).UnmarshalBinary(data), testCase.wantError)
		})
	}
}

func TestChangesetWithInvalidBlockSpendsCount(t *testing.T) {
	var chunk bytes.Buffer
	require.NoError(t, pg.StreamElement(&chunk, spendsClaiming(hostileSpendCount)))
	tx := &relationTx{chunk: chunk.Bytes()}
	const height, totalChunks = 1, 1

	var err error
	allocated := allocatedBytes(func() { err = applyChangeset(context.Background(), nil, tx, height, totalChunks) })

	require.Less(t, allocated, uint64(maxAllocatedForRefusal))
	require.EqualError(t, err, invalidCountError)
	require.Empty(t, tx.writes)
	require.Zero(t, tx.commits)
	require.True(t, tx.rolledBack)
}
