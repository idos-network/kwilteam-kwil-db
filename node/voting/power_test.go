package voting

import (
	"context"
	"math"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/trufnetwork/kwil-db/core/crypto"
	"github.com/trufnetwork/kwil-db/core/types"
	"github.com/trufnetwork/kwil-db/node/types/sql"
)

func powerVal(id byte, power int64) *types.Validator {
	return &types.Validator{
		AccountID: types.AccountID{Identifier: []byte{id}, KeyType: crypto.KeyTypeEd25519},
		Power:     power,
	}
}

func TestTotalPower(t *testing.T) {
	total, err := TotalPower(nil)
	require.NoError(t, err)
	require.Zero(t, total)

	total, err = TotalPower([]*types.Validator{powerVal(1, 1), powerVal(2, 2), powerVal(3, 3)})
	require.NoError(t, err)
	require.EqualValues(t, 6, total)

	total, err = TotalPower([]*types.Validator{powerVal(1, math.MaxInt64-1), powerVal(2, 1)})
	require.NoError(t, err)
	require.EqualValues(t, int64(math.MaxInt64), total)

	// IDOS-55: the unchecked sum wrapped to a negative total here.
	_, err = TotalPower([]*types.Validator{powerVal(1, math.MaxInt64), powerVal(2, 1)})
	require.Error(t, err)
	_, err = TotalPower([]*types.Validator{powerVal(1, math.MaxInt64/2+1), powerVal(2, math.MaxInt64/2+1)})
	require.Error(t, err)

	_, err = TotalPower([]*types.Validator{powerVal(1, 5), powerVal(2, -1)})
	require.Error(t, err)
}

// countingExecutor is an sql.Executor that only counts statements.
type countingExecutor struct{ n int }

func (e *countingExecutor) Execute(context.Context, string, ...any) (*sql.ResultSet, error) {
	e.n++
	return &sql.ResultSet{}, nil
}

func newPowerTestStore(committed ...*types.Validator) *VoteStore {
	v := &VoteStore{valUpdates: make(map[string]*types.Validator)}
	for _, val := range committed {
		v.ForTestingAddValidator(val.Identifier, val.KeyType, val.Power)
	}
	return v
}

func setPower(v *VoteStore, db sql.Executor, val *types.Validator) error {
	return v.SetValidatorPower(context.Background(), db, val.Identifier, val.KeyType, val.Power)
}

func TestSetValidatorPowerTotalLimit(t *testing.T) {
	t.Run("a single power above the limit", func(t *testing.T) {
		v := newPowerTestStore()
		db := &countingExecutor{}
		require.Error(t, setPower(v, db, powerVal(1, MaxTotalPower+1)))
		require.Zero(t, db.n, "nothing is written")
		require.Empty(t, v.ValidatorUpdates())

		require.NoError(t, setPower(v, db, powerVal(1, MaxTotalPower)))
		require.Equal(t, 1, db.n)
	})

	t.Run("the committed set and updates in this block count", func(t *testing.T) {
		v := newPowerTestStore(powerVal(1, MaxTotalPower-10))
		db := &countingExecutor{}
		require.NoError(t, setPower(v, db, powerVal(2, 10)))
		require.Error(t, setPower(v, db, powerVal(3, 1)), "validator 2 from this block counts")
		require.Equal(t, 1, db.n)

		// Lowering validator 1 in this block makes room.
		require.NoError(t, setPower(v, db, powerVal(1, MaxTotalPower-11)))
		require.NoError(t, setPower(v, db, powerVal(3, 1)))
		require.NoError(t, v.Commit())

		total, err := TotalPower(v.GetValidators())
		require.NoError(t, err)
		require.Equal(t, MaxTotalPower, total)
	})

	t.Run("raising a validator counts its new power, not both", func(t *testing.T) {
		v := newPowerTestStore(powerVal(1, MaxTotalPower/2), powerVal(2, MaxTotalPower/2))
		db := &countingExecutor{}
		require.NoError(t, setPower(v, db, powerVal(1, MaxTotalPower-MaxTotalPower/2)))
		require.Error(t, setPower(v, db, powerVal(1, MaxTotalPower-MaxTotalPower/2+1)))
	})

	t.Run("a set above the limit can be reduced but not raised", func(t *testing.T) {
		// Reachable only before the limit existed.
		v := newPowerTestStore(powerVal(1, math.MaxInt64), powerVal(2, math.MaxInt64))
		db := &countingExecutor{}
		require.Error(t, setPower(v, db, powerVal(3, 1)))
		require.NoError(t, setPower(v, db, powerVal(1, math.MaxInt64)), "unchanged")
		require.NoError(t, setPower(v, db, powerVal(1, 5)))
		require.NoError(t, setPower(v, db, powerVal(2, 0)))
		require.NoError(t, setPower(v, db, powerVal(3, 1)))
		require.NoError(t, v.Commit())

		total, err := TotalPower(v.GetValidators())
		require.NoError(t, err)
		require.EqualValues(t, 6, total)
	})

	t.Run("IDOS-55: two approved joins can no longer wrap the total", func(t *testing.T) {
		v := newPowerTestStore(powerVal(1, 1), powerVal(2, 1), powerVal(3, 1))
		db := &countingExecutor{}
		require.NoError(t, setPower(v, db, powerVal(4, MaxTotalPower-3)))
		require.Error(t, setPower(v, db, powerVal(5, math.MaxInt64)))
		require.NoError(t, v.Commit())

		total, err := TotalPower(v.GetValidators())
		require.NoError(t, err)
		require.Equal(t, MaxTotalPower, total)
	})
}
