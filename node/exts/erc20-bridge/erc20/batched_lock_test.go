//go:build kwiltest

package erc20

import (
	"context"
	"testing"

	ethcommon "github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"

	"github.com/trufnetwork/kwil-db/common"
	"github.com/trufnetwork/kwil-db/core/types"
	"github.com/trufnetwork/kwil-db/node/engine/interpreter"
	"github.com/trufnetwork/kwil-db/node/exts/evm-sync/chains"
	orderedsync "github.com/trufnetwork/kwil-db/node/exts/ordered-sync"
	"github.com/trufnetwork/kwil-db/node/types/sql"
)

// IDOSAPPS-533: an EXECUTE of lock with argument sets [[1], [-1]]. The first
// call raises ownedBalance in memory, the second fails, and the savepoint of
// the transaction rolls back. A snapshot of the engine taken before the
// savepoint (as the EXECUTE route now does) must bring ownedBalance back to the
// balance in the database.
func TestBatchedLockFailureKeepsOwnedBalanceInSync(t *testing.T) {
	ctx := context.Background()
	db, err := newTestDB()
	require.NoError(t, err)
	defer db.Close()

	tx, err := db.BeginTx(ctx)
	require.NoError(t, err)
	defer tx.Rollback(ctx)

	orderedsync.ForTestingReset()
	defer orderedsync.ForTestingReset()
	ForTestingResetSingleton()
	defer ForTestingResetSingleton()

	app := setup(t, tx)
	engine := app.Engine.(*interpreter.ThreadSafeInterpreter)

	id := newUUID()
	chainInfo, ok := chains.GetChainInfoByID("1")
	require.True(t, ok, "chain 1 should be registered")
	require.NoError(t, createNewRewardInstance(ctx, app, &userProvidedData{
		ID:                 id,
		ChainInfo:          &chainInfo,
		EscrowAddress:      ethcommon.HexToAddress("0x00000000000000000000000000000000000000cc"),
		DistributionPeriod: 3600,
	}))
	require.NoError(t, setRewardSynced(ctx, app, id, 1, &syncedRewardData{
		Erc20Address:  ethcommon.HexToAddress("0x00000000000000000000000000000000000000bb"),
		Erc20Decimals: 18,
	}))
	require.NoError(t, createEpoch(ctx, app, &PendingEpoch{ID: newUUID(), StartHeight: 1, StartTime: 1000}, id))
	// Load the instance as OnStart does, active and synced.
	instances, err := getStoredRewardInstances(ctx, app)
	require.NoError(t, err)
	for _, inst := range instances {
		if *inst.ID != *id {
			continue
		}
		inst.active = true
		inst.synced = true
		if inst.ownedBalance == nil {
			inst.ownedBalance = types.MustParseDecimalExplicit("0", 78, 0)
		}
		getSingleton().instances.Set(*id, inst)
	}

	user := ethcommon.HexToAddress("0x1111111111111111111111111111111111111111")
	require.NoError(t, creditBalance(ctx, app, id, user, types.MustParseDecimalExplicit("100", 78, 0)))

	engCtx := &common.EngineContext{
		TxContext: &common.TxContext{
			Ctx:          ctx,
			Caller:       user.Hex(),
			BlockContext: &common.BlockContext{Height: 1},
		},
		OverrideAuthz: true,
	}
	lock := func(db sql.DB, amount string) error {
		res, err := engine.Call(engCtx, db, RewardMetaExtensionName, "lock", []any{id, types.MustParseDecimalExplicit(amount, 78, 0)}, nil)
		if err != nil {
			return err
		}
		return res.Error
	}
	ownedBalance := func() string {
		info, ok := getSingleton().instances.Get(*id)
		require.True(t, ok)
		return info.ownedBalance.String()
	}
	dbBalance := func() string {
		var bal string
		err := engine.ExecuteWithoutEngineCtx(ctx, tx, `{kwil_erc20_meta}SELECT balance FROM reward_instances WHERE id = $id`,
			map[string]any{"id": id}, func(r *common.Row) error {
				bal = r.Values[0].(*types.Decimal).String()
				return nil
			})
		require.NoError(t, err)
		return bal
	}

	tx2, err := tx.BeginTx(ctx)
	require.NoError(t, err)
	restore := engine.Snapshot()
	require.NoError(t, lock(tx2, "1"))
	require.Error(t, lock(tx2, "-1"))
	require.NoError(t, tx2.Rollback(ctx))

	require.Equal(t, "0", dbBalance())
	require.Equal(t, "1", ownedBalance(), "without the restore, memory stays above the database")
	restore()
	require.Equal(t, "0", ownedBalance())

	// A savepoint that commits keeps the change in both.
	tx3, err := tx.BeginTx(ctx)
	require.NoError(t, err)
	require.NoError(t, lock(tx3, "2"))
	require.NoError(t, tx3.Commit(ctx))
	require.Equal(t, "2", dbBalance())
	require.Equal(t, "2", ownedBalance())
}
