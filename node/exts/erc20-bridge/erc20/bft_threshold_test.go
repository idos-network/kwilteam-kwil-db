package erc20

import (
	"context"
	"math"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/trufnetwork/kwil-db/common"
	"github.com/trufnetwork/kwil-db/core/crypto"
	"github.com/trufnetwork/kwil-db/core/types"
	"github.com/trufnetwork/kwil-db/node/types/sql"
)

type bftValidators []*types.Validator

func (v bftValidators) GetValidators() []*types.Validator { return v }
func (bftValidators) GetValidatorPower(context.Context, []byte, crypto.KeyType) (int64, error) {
	return 0, nil
}
func (bftValidators) SetValidatorPower(context.Context, sql.Executor, []byte, crypto.KeyType, int64) error {
	return nil
}

func bftApp(powers ...int64) *common.App {
	vals := make(bftValidators, len(powers))
	for i, p := range powers {
		vals[i] = &types.Validator{
			AccountID: types.AccountID{Identifier: []byte{byte(i)}, KeyType: crypto.KeyTypeSecp256k1},
			Power:     p,
		}
	}
	return &common.App{Validators: vals}
}

func TestCalculateBFTThreshold(t *testing.T) {
	// Same results as the former (total*2 + 2) / 3.
	for total := int64(1); total <= 1000; total++ {
		gotTotal, threshold, err := calculateBFTThreshold(bftApp(total))
		require.NoError(t, err)
		require.Equal(t, total, gotTotal)
		require.Equal(t, (total*2+2)/3, threshold, "total %d", total)
	}

	gotTotal, threshold, err := calculateBFTThreshold(bftApp(1, 1, 1, 1))
	require.NoError(t, err)
	require.EqualValues(t, 4, gotTotal)
	require.EqualValues(t, 3, threshold)

	// IDOS-55: total*2 overflowed here and the threshold was negative.
	gotTotal, threshold, err = calculateBFTThreshold(bftApp(math.MaxInt64))
	require.NoError(t, err)
	require.Equal(t, int64(math.MaxInt64), gotTotal)
	require.Equal(t, int64(math.MaxInt64)-int64(math.MaxInt64)/3, threshold)
	require.Positive(t, threshold)

	// And here the sum itself overflowed.
	_, _, err = calculateBFTThreshold(bftApp(math.MaxInt64, 1))
	require.Error(t, err)

	_, _, err = calculateBFTThreshold(bftApp())
	require.Error(t, err)
}
