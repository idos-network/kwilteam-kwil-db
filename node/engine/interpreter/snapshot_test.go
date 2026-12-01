//go:build pglive

package interpreter

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/trufnetwork/kwil-db/common"
	"github.com/trufnetwork/kwil-db/core/types"
	"github.com/trufnetwork/kwil-db/extensions/precompiles"
	"github.com/trufnetwork/kwil-db/node/engine"
	"github.com/trufnetwork/kwil-db/node/pg"
	"github.com/trufnetwork/kwil-db/node/types/sql"
)

// IDOSAPPS-533: an EXECUTE with several argument sets makes one call per set
// in one savepoint. Each call rolls back only its own in-memory changes, so
// when a later call fails and the savepoint rolls back, the changes of the
// earlier calls stay in memory. Snapshot/restore around the savepoint fixes
// that.
func Test_SnapshotRestoresAcrossCalls(t *testing.T) {
	ctx := context.Background()

	db, err := pg.NewDB(ctx, &pg.DBConfig{
		PoolConfig: pg.PoolConfig{
			ConnConfig: pg.ConnConfig{
				Host:   "127.0.0.1",
				Port:   "5432",
				User:   "kwild",
				Pass:   "kwild", // would be ignored if pg_hba.conf set with trust
				DBName: "kwil_test_db",
			},
			MaxConns: 11,
		},
	})
	require.NoError(t, err)
	defer db.Close()

	require.NoError(t, registerSnapshotCounter())
	snapshotCounterCache.counter = 0
	cache := snapshotCounterCache

	tx, err := db.BeginTx(ctx)
	require.NoError(t, err)
	defer tx.Rollback(ctx) // always rollback to avoid cleanup

	interp, err := NewInterpreter(ctx, tx, &common.Service{}, nil, nil, nil)
	require.NoError(t, err)

	err = interp.ExecuteWithoutEngineCtx(ctx, tx, `
	USE snapshot_counter AS sc;
	CREATE ACTION lock($amount int) public {
		sc.lock($amount);
	};`, nil, nil)
	require.NoError(t, err)

	call := func(db sql.DB, amount int64) error {
		res, err := interp.Call(newInvalidEngineCtx(ctx), db, "", "lock", []any{amount}, nil)
		if err != nil {
			return err
		}
		return res.Error
	}

	// The EXECUTE route with argument sets [[1], [-1]].
	tx2, err := tx.BeginTx(ctx)
	require.NoError(t, err)
	restore := interp.Snapshot()
	require.NoError(t, call(tx2, 1))
	require.Error(t, call(tx2, -1))
	require.Equal(t, int64(1), cache.counter, "the failing call keeps the earlier call's change")
	require.NoError(t, tx2.Rollback(ctx))
	restore()
	require.Equal(t, int64(0), cache.counter)

	// Schema changes after the snapshot go as well.
	tx3, err := tx.BeginTx(ctx)
	require.NoError(t, err)
	restore = interp.Snapshot()
	err = interp.ExecuteWithoutEngineCtx(ctx, tx3, `CREATE TABLE after_snapshot (id INT PRIMARY KEY);`, nil, nil)
	require.NoError(t, err)
	_, ok := interp.i.namespaces[engine.DefaultNamespace].tables["after_snapshot"]
	require.True(t, ok)
	require.NoError(t, tx3.Rollback(ctx))
	restore()
	_, ok = interp.i.namespaces[engine.DefaultNamespace].tables["after_snapshot"]
	require.False(t, ok)

	// restore runs only once: a second call doesn't undo later changes.
	restore = interp.Snapshot()
	restore()
	require.NoError(t, call(tx, 2))
	restore()
	require.Equal(t, int64(2), cache.counter, "a second restore must be a no-op")
}

// Like the ERC-20 bridge's ownedBalance: an extension cache that lock()
// raises. Precompiles are registered process-wide, so register it once
// (go test -count=N runs the test again in the same process).
var (
	snapshotCounterCache = &transactionalCache{}
	snapshotCounterOnce  sync.Once
	snapshotCounterErr   error
)

func registerSnapshotCounter() error {
	snapshotCounterOnce.Do(func() {
		snapshotCounterErr = precompiles.RegisterPrecompile("snapshot_counter", precompiles.Precompile{
			Cache: snapshotCounterCache,
			Methods: []precompiles.Method{
				{
					Name:            "lock",
					AccessModifiers: []precompiles.Modifier{precompiles.PUBLIC},
					Parameters: []precompiles.PrecompileValue{
						{Name: "amount", Type: types.IntType},
					},
					Handler: func(ctx *common.EngineContext, app *common.App, inputs []any, resultFn func([]any) error) error {
						amount := inputs[0].(int64)
						if amount < 0 {
							return errors.New("negative amount")
						}
						snapshotCounterCache.counter += amount
						return nil
					},
				},
			},
		})
	})
	return snapshotCounterErr
}
