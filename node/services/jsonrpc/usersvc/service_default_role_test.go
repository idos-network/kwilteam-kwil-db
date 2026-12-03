//go:build kwiltest

package usersvc

import (
	"context"
	"encoding/binary"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/stretchr/testify/require"

	"github.com/trufnetwork/kwil-db/common"
	"github.com/trufnetwork/kwil-db/core/log"
	jsonrpc "github.com/trufnetwork/kwil-db/core/rpc/json"
	userjson "github.com/trufnetwork/kwil-db/core/rpc/json/user"
	"github.com/trufnetwork/kwil-db/core/types"
	"github.com/trufnetwork/kwil-db/node/engine/interpreter"
	evmsync "github.com/trufnetwork/kwil-db/node/exts/evm-sync"
	"github.com/trufnetwork/kwil-db/node/exts/evm-sync/chains"
	"github.com/trufnetwork/kwil-db/node/pg"
	"github.com/trufnetwork/kwil-db/node/types/sql"
)

// A network may revoke SELECT on kwil_erc20_meta from the default role to close
// ad-hoc reads (user.query) of bridge tables. The RPC handlers below read those
// tables with fixed server-side SQL and must keep working.

// revokeDefaultSelectOnERC20Meta revokes SELECT on kwil_erc20_meta from the
// default role through the given engine and restores it when the test ends.
func revokeDefaultSelectOnERC20Meta(t *testing.T, ctx context.Context, app *common.App, db *pg.DB) {
	t.Helper()

	err := app.Engine.ExecuteWithoutEngineCtx(ctx, app.DB,
		"REVOKE IF GRANTED SELECT ON kwil_erc20_meta FROM default", nil, nil)
	require.NoError(t, err)

	// The grant goes through the same engine: a second interpreter would
	// initialize the erc20 extension singleton again.
	t.Cleanup(func() {
		tx, end := beginSetupTx(t, ctx, db)
		defer end.rollbackIfOpen()

		err := app.Engine.ExecuteWithoutEngineCtx(ctx, tx,
			"GRANT IF NOT GRANTED SELECT ON kwil_erc20_meta TO default", nil, nil)
		require.NoError(t, err)
		end.commit()
	})
}

// setupTxEnd ends a setup transaction on the shared test database exactly
// once. Both Commit and Rollback release the database's single writer, and a
// rollback after a commit would act on whatever writer transaction is open by
// then.
type setupTxEnd struct {
	t     *testing.T
	ctx   context.Context
	tx    sql.Tx
	ended bool
}

// beginSetupTx begins a writer transaction for test setup. Defer
// rollbackIfOpen right away: if setup stops before commit, the writer is freed
// for cleanupTestData and for the tests after this one.
func beginSetupTx(t *testing.T, ctx context.Context, db *pg.DB) (sql.Tx, *setupTxEnd) {
	t.Helper()
	tx, err := db.BeginTx(ctx)
	require.NoError(t, err)
	return tx, &setupTxEnd{t: t, ctx: ctx, tx: tx}
}

func (e *setupTxEnd) rollbackIfOpen() {
	if !e.ended {
		e.ended = true
		_ = e.tx.Rollback(e.ctx)
	}
}

// commit commits the transaction. Commit releases the writer even when it
// fails, so the transaction counts as ended either way.
func (e *setupTxEnd) commit() {
	e.t.Helper()
	e.ended = true
	require.NoError(e.t, e.tx.Commit(e.ctx))
}

func TestGetWithdrawalProof_DefaultRoleWithoutSelect(t *testing.T) {
	initSchemaOnce(t)
	setupTest(t)

	ctx := context.Background()
	db := getTestDB(t)
	defer cleanupTestData(t, db)

	tx, end := beginSetupTx(t, ctx, db)
	defer end.rollbackIfOpen()

	engine, err := interpreter.NewInterpreter(ctx, tx, &common.Service{Logger: log.New()}, nil, nil, nil)
	require.NoError(t, err)

	app := &common.App{DB: tx, Engine: engine, Service: &common.Service{Logger: log.New()}}

	epochID, recipients, amounts, _, _ := setupTestEpochData(t, ctx, app, "default-role-no-select")
	revokeDefaultSelectOnERC20Meta(t, ctx, app, db)
	end.commit()

	svc := setupTestService(t, db, engine)

	t.Run("confirmed epoch returns the proof", func(t *testing.T) {
		resp, jsonErr := svc.GetWithdrawalProof(ctx, &userjson.WithdrawalProofRequest{
			EpochID:   epochID.String(),
			Recipient: recipients[0].Hex(),
		})
		require.Nil(t, jsonErr, "got JSON-RPC error %v", jsonErr)
		require.Equal(t, amounts[0].String(), resp.Amount)
		require.Equal(t, "ready", resp.Status)
		require.Len(t, resp.ValidatorSignatures, 3)
	})

	t.Run("unknown epoch is a client error", func(t *testing.T) {
		_, jsonErr := svc.GetWithdrawalProof(ctx, &userjson.WithdrawalProofRequest{
			EpochID:   types.NewUUIDV5([]byte("no-such-epoch")).String(),
			Recipient: recipients[0].Hex(),
		})
		require.NotNil(t, jsonErr)
		require.Equal(t, jsonrpc.ErrorInvalidParams, jsonErr.Code, "got %v", jsonErr)
	})

	t.Run("ad-hoc query of the same table stays closed", func(t *testing.T) {
		_, jsonErr := svc.Query(ctx, &userjson.QueryRequest{
			Query: "{kwil_erc20_meta}SELECT id FROM epochs",
		})
		require.NotNil(t, jsonErr)
		require.Contains(t, jsonErr.Message, "does not have privilege SELECT")
	})
}

func TestListenerSyncStatus_EscrowAddress_DefaultRoleWithoutSelect(t *testing.T) {
	initSchemaOnce(t)
	setupTest(t)

	ctx := context.Background()
	db := getTestDB(t)
	defer cleanupTestData(t, db)

	tx, end := beginSetupTx(t, ctx, db)
	defer end.rollbackIfOpen()

	engine, err := interpreter.NewInterpreter(ctx, tx, &common.Service{Logger: log.New()}, nil, nil, nil)
	require.NoError(t, err)

	app := &common.App{DB: tx, Engine: engine, Service: &common.Service{Logger: log.New()}}

	const suffix = "listener-escrow-no-select"
	setupTestEpochData(t, ctx, app, suffix)
	instanceID := types.NewUUIDV5([]byte("test-instance-" + suffix)) // as in setupTestEpochData
	revokeDefaultSelectOnERC20Meta(t, ctx, app, db)
	end.commit()

	topic := erc20TransferListenerPrefix + instanceID.String()
	err = evmsync.EventSyncer.RegisterNewListener(evmsync.EVMEventListenerConfig{
		UniqueName: topic,
		Chain:      chains.Sepolia,
		GetLogs: func(context.Context, *ethclient.Client, uint64, uint64, log.Logger) ([]*evmsync.EthLog, error) {
			return nil, nil
		},
	})
	require.NoError(t, err)
	defer func() { _ = evmsync.EventSyncer.UnregisterListener(topic) }()

	block := make([]byte, 8)
	binary.LittleEndian.PutUint64(block, 42)
	kv := &mockEventKVReader{getFunc: func(_ context.Context, key []byte) ([]byte, error) {
		if string(key) == "lh"+topic {
			return block, nil
		}
		return nil, nil
	}}

	svc := setupTestService(t, db, engine)
	svc.eventStore = &mockListenerSyncStore{kv: kv}

	resp, jsonErr := svc.ListenerSyncStatus(ctx, &userjson.ListenerSyncStatusRequest{})
	require.Nil(t, jsonErr)

	var found *userjson.ListenerStatusEntry
	for i := range resp.Listeners {
		if resp.Listeners[i].Topic == topic {
			found = &resp.Listeners[i]
		}
	}
	require.NotNil(t, found)
	require.Equal(t, "0x2d4f435867066737ba1617ef024e073413909ad2", strings.ToLower(found.EscrowAddress),
		"escrow_address must be filled from kwil_erc20_meta.reward_instances")
}
