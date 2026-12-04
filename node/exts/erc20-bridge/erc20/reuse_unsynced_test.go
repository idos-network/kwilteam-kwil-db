//go:build kwiltest

package erc20

import (
	"context"
	"strings"
	"testing"

	ethcommon "github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"

	"github.com/trufnetwork/kwil-db/common"
	"github.com/trufnetwork/kwil-db/node/engine/interpreter"
	evmsync "github.com/trufnetwork/kwil-db/node/exts/evm-sync"
	"github.com/trufnetwork/kwil-db/node/exts/evm-sync/chains"
	orderedsync "github.com/trufnetwork/kwil-db/node/exts/ordered-sync"
)

// A USE of an inactive instance that has not synced yet activates it, as it
// does for a synced one. The USE spells the escrow in lowercase, so it also
// checks that another spelling reaches the existing instance (CO48-31).
func TestUseReactivatesUnsyncedInstance(t *testing.T) {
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

	const escrow = "0x9BD843A3ce718FE639e9968860B933b026784687"
	chainInfo, ok := chains.GetChainInfoByID("1")
	require.True(t, ok, "chain 1 should be registered")
	id := uuidForChainAndEscrow(chainInfo.Name.String(), escrow)
	t.Cleanup(func() { _ = evmsync.StatePoller.UnregisterPoll(statePollerUniqueName(id)) })

	// An instance that was disabled before it synced, loaded as OnStart does.
	require.NoError(t, createNewRewardInstance(ctx, app, &userProvidedData{
		ID:                 &id,
		ChainInfo:          &chainInfo,
		EscrowAddress:      ethcommon.HexToAddress(escrow),
		DistributionPeriod: 86400,
	}))
	require.NoError(t, createEpoch(ctx, app, &PendingEpoch{ID: newUUID(), StartHeight: 1, StartTime: 1000}, &id))
	require.NoError(t, setActiveStatus(ctx, app, &id, false))
	instances, err := getStoredRewardInstances(ctx, app)
	require.NoError(t, err)
	for _, inst := range instances {
		getSingleton().instances.Set(*inst.ID, inst)
	}
	info, ok := getSingleton().instances.Get(id)
	require.True(t, ok)
	require.False(t, info.active)
	require.False(t, info.synced)

	engCtx := &common.EngineContext{
		TxContext: &common.TxContext{
			Ctx:          ctx,
			Caller:       defaultCaller,
			BlockContext: &common.BlockContext{Height: 1},
		},
	}
	err = engine.Execute(engCtx, tx, `USE erc20 {
		chain: '`+chainInfo.Name.String()+`',
		escrow: '`+strings.ToLower(escrow)+`',
		distribution_period: '1h'
	} AS reused`, nil, nil)
	require.NoError(t, err)

	var active, synced bool
	var period int64
	err = engine.ExecuteWithoutEngineCtx(ctx, tx, `{kwil_erc20_meta}SELECT active, synced, distribution_period FROM reward_instances WHERE id = $id`,
		map[string]any{"id": id}, func(r *common.Row) error {
			active = r.Values[0].(bool)
			synced = r.Values[1].(bool)
			period = r.Values[2].(int64)
			return nil
		})
	require.NoError(t, err)
	require.True(t, active, "database: instance should be active again")
	require.False(t, synced)
	require.Equal(t, int64(3600), period)

	info, ok = getSingleton().instances.Get(id)
	require.True(t, ok)
	require.True(t, info.active, "cache: instance should be active again")
	require.Equal(t, int64(3600), info.DistributionPeriod)

	// The state poller is registered, so the instance can sync.
	require.NoError(t, evmsync.StatePoller.UnregisterPoll(statePollerUniqueName(id)))
}
