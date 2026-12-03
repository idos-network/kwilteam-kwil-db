package txapp

import (
	"context"
	"math"
	"math/big"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/trufnetwork/kwil-db/common"
	"github.com/trufnetwork/kwil-db/core/crypto"
	"github.com/trufnetwork/kwil-db/core/log"
	"github.com/trufnetwork/kwil-db/core/types"
	"github.com/trufnetwork/kwil-db/extensions/resolutions"
	"github.com/trufnetwork/kwil-db/node/types/sql"
	"github.com/trufnetwork/kwil-db/node/voting"
)

// IDOS-55: a validator set whose total power overflows int64 made the
// resolution threshold negative, so one vote confirmed any resolution. Block
// execution now fails instead of looking for confirmed resolutions.
func TestProcessVotesRejectsOverflowingTotalPower(t *testing.T) {
	origThreshold := getResolutionsByThresholdAndType
	t.Cleanup(func() { getResolutionsByThresholdAndType = origThreshold })

	var gotTotal []int64
	getResolutionsByThresholdAndType = func(_ context.Context, _ sql.TxMaker, _ *big.Rat, _ string, totalPower int64) ([]*resolutions.Resolution, error) {
		gotTotal = append(gotTotal, totalPower)
		return nil, nil
	}

	val := func(id byte, power int64) *types.Validator {
		return &types.Validator{
			AccountID: types.AccountID{Identifier: []byte{id}, KeyType: crypto.KeyTypeEd25519},
			Power:     power,
		}
	}
	app := &TxApp{
		Validators: &mockValidator{validators: []*types.Validator{
			val(1, math.MaxInt64/2+1), val(2, math.MaxInt64/2+1),
		}},
		service:  &common.Service{Logger: log.DiscardLogger},
		resTypes: []string{expiryGuardType},
	}

	_, err := app.processVotes(context.Background(), &mockDb{}, &common.BlockContext{
		ChainContext: &common.ChainContext{NetworkParameters: &types.NetworkParameters{}},
	})
	require.ErrorContains(t, err, "total validator power")
	require.Empty(t, gotTotal, "no resolution is looked up with a wrapped total")
}

func TestValidatorJoinPowerLimit(t *testing.T) {
	txCtx := &common.TxContext{
		BlockContext: &common.BlockContext{
			ChainContext: &common.ChainContext{NetworkParameters: &types.NetworkParameters{}},
		},
	}
	joinTx := func(power uint64) *types.Transaction {
		payload, err := (&types.ValidatorJoin{Power: power}).MarshalBinary()
		require.NoError(t, err)
		return &types.Transaction{Body: &types.TransactionBody{Payload: payload}}
	}

	for _, power := range []uint64{uint64(voting.MaxTotalPower) + 1, math.MaxInt64, math.MaxInt64 + 1, math.MaxUint64} {
		code, err := (&validatorJoinRoute{}).PreTx(txCtx, nil, joinTx(power))
		require.Error(t, err, "power %d", power)
		require.Equal(t, types.CodeInvalidAmount, code, "power %d", power)
	}

	for _, power := range []uint64{1, uint64(voting.MaxTotalPower)} {
		route := &validatorJoinRoute{}
		code, err := route.PreTx(txCtx, nil, joinTx(power))
		require.NoError(t, err, "power %d", power)
		require.Equal(t, types.CodeOk, code)
		require.Equal(t, power, route.power)
	}
}
