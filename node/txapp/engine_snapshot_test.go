package txapp

import (
	"context"
	"errors"
	"math/big"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/trufnetwork/kwil-db/common"
	"github.com/trufnetwork/kwil-db/core/crypto"
	"github.com/trufnetwork/kwil-db/core/log"
	"github.com/trufnetwork/kwil-db/core/types"
	"github.com/trufnetwork/kwil-db/extensions/resolutions"
	"github.com/trufnetwork/kwil-db/node/types/sql"
)

// counterEngine is an engine whose in-memory state is one counter, like the
// ERC-20 bridge's ownedBalance. A call adds its argument; a call with a
// negative argument fails and, like the interpreter, leaves no change of its
// own. Snapshot and restore are counted.
type counterEngine struct {
	state     int64
	snapshots int
	restores  int
}

var _ snapshotEngine = (*counterEngine)(nil)

func (e *counterEngine) Snapshot() func() {
	e.snapshots++
	saved := e.state
	restored := false
	return func() {
		if restored {
			return
		}
		restored = true
		e.restores++
		e.state = saved
	}
}

func (e *counterEngine) Call(_ *common.EngineContext, _ sql.DB, _, _ string, args []any, _ func(*common.Row) error) (*common.CallResult, error) {
	var n int64
	switch v := args[0].(type) {
	case int64:
		n = v
	case *int64:
		n = *v
	default:
		return nil, errors.New("unexpected argument type")
	}
	if n < 0 {
		return nil, errors.New("negative amount")
	}
	e.state += n
	return &common.CallResult{}, nil
}

func (e *counterEngine) CallWithoutEngineCtx(ctx context.Context, db sql.DB, namespace, action string, args []any, resultFn func(*common.Row) error) (*common.CallResult, error) {
	return e.Call(nil, db, namespace, action, args, resultFn)
}

func (e *counterEngine) Execute(*common.EngineContext, sql.DB, string, map[string]any, func(*common.Row) error) error {
	return nil
}

func (e *counterEngine) ExecuteWithoutEngineCtx(context.Context, sql.DB, string, map[string]any, func(*common.Row) error) error {
	return nil
}

func snapshotTestApp(eng *counterEngine) *TxApp {
	return &TxApp{
		Engine:     eng,
		Accounts:   &mockAccount{},
		Validators: &mockValidator{getVoterFn: func() (int64, error) { return 1, nil }},
		service:    &common.Service{Logger: log.DiscardLogger},
		mempool:    &mempool{accounts: map[string]*types.Account{}},
		snapshots:  eng,
	}
}

func snapshotTestTxCtx() *common.TxContext {
	return &common.TxContext{
		Ctx: context.Background(),
		BlockContext: &common.BlockContext{
			ChainContext: &common.ChainContext{
				NetworkParameters: &types.NetworkParameters{DisabledGasCosts: true},
			},
		},
	}
}

// executeTx is an EXECUTE transaction that calls an action once per
// argument set, each with one int argument.
func executeTx(t *testing.T, amounts ...int64) *types.Transaction {
	t.Helper()
	args := make([][]*types.EncodedValue, len(amounts))
	for i, n := range amounts {
		ev, err := types.EncodeValue(n)
		require.NoError(t, err)
		args[i] = []*types.EncodedValue{ev}
	}
	tx, err := types.CreateTransaction(&types.ActionExecution{
		Namespace: "idos_token_bridge",
		Action:    "lock",
		Arguments: args,
	}, "chainid", 1)
	require.NoError(t, err)
	tx.Body.Fee = big.NewInt(0)
	require.NoError(t, tx.Sign(signer1))
	return tx
}

// commitFailTx is a savepoint whose Commit fails.
type commitFailTx struct{ mockTx }

func (*commitFailTx) Commit(context.Context) error { return errors.New("commit failed") }

// outerTx is the transaction of the spend; its savepoint (tx2) is nested.
type outerTx struct {
	mockTx
	nested sql.Tx
}

func (o *outerTx) BeginTx(context.Context) (sql.Tx, error) { return o.nested, nil }

type outerDb struct{ mockDb }

func (o *outerDb) BeginTx(context.Context) (sql.Tx, error) {
	return &outerTx{mockTx: mockTx{&mockDb{}}, nested: &commitFailTx{mockTx{&mockDb{}}}}, nil
}

// IDOSAPPS-533: in an EXECUTE with several argument sets, the first call
// succeeds and the second fails. The savepoint of the transaction rolls back,
// so the engine must drop the first call's in-memory change as well.
func TestExecuteRestoresEngineWhenTxFails(t *testing.T) {
	eng := &counterEngine{}
	app := snapshotTestApp(eng)
	route := &baseRoute{Route: &executeActionRoute{}}

	res := route.Execute(snapshotTestTxCtx(), app, &mockDb{}, executeTx(t, 1, -1))
	require.Error(t, res.Error)
	require.NotEqual(t, types.CodeOk, res.ResponseCode)
	require.Equal(t, int64(0), eng.state, "the first call's change must not stay in memory")
	require.Equal(t, 1, eng.restores)
}

func TestExecuteKeepsEngineWhenTxCommits(t *testing.T) {
	eng := &counterEngine{}
	app := snapshotTestApp(eng)
	route := &baseRoute{Route: &executeActionRoute{}}

	res := route.Execute(snapshotTestTxCtx(), app, &mockDb{}, executeTx(t, 1, 2))
	require.NoError(t, res.Error)
	require.Equal(t, types.CodeOk, res.ResponseCode)
	require.Equal(t, int64(3), eng.state)
	require.Equal(t, 0, eng.restores)
}

func TestExecuteRestoresEngineWhenSavepointCommitFails(t *testing.T) {
	eng := &counterEngine{}
	app := snapshotTestApp(eng)
	route := &baseRoute{Route: &executeActionRoute{}}

	res := route.Execute(snapshotTestTxCtx(), app, &outerDb{}, executeTx(t, 1, 2))
	require.ErrorContains(t, res.Error, "commit failed")
	require.Equal(t, int64(0), eng.state)
	require.Equal(t, 1, eng.restores)
}

// failingOuterTx is the transaction of the spend, whose Commit fails after
// its savepoint (tx2) committed.
type failingOuterTx struct{ mockTx }

func (*failingOuterTx) Commit(context.Context) error { return errors.New("outer commit failed") }

func (*failingOuterTx) BeginTx(context.Context) (sql.Tx, error) {
	return &mockTx{&mockDb{}}, nil
}

type failingOuterDb struct{ mockDb }

func (*failingOuterDb) BeginTx(context.Context) (sql.Tx, error) {
	return &failingOuterTx{mockTx{&mockDb{}}}, nil
}

// When the outer transaction fails to commit, tx2 is lost with it, so the
// engine must be restored even though tx2 committed. The route only logs that
// error, so the result is still CodeOk.
func TestExecuteRestoresEngineWhenOuterCommitFails(t *testing.T) {
	eng := &counterEngine{}
	app := snapshotTestApp(eng)
	route := &baseRoute{Route: &executeActionRoute{}}

	res := route.Execute(snapshotTestTxCtx(), app, &failingOuterDb{}, executeTx(t, 1, 2))
	require.NoError(t, res.Error)
	require.Equal(t, int64(0), eng.state)
	require.Equal(t, 1, eng.restores)
}

// callThenPanicRoute changes the engine and then panics inside the savepoint.
type callThenPanicRoute struct{}

func (callThenPanicRoute) Name() string { return "call-then-panic" }

func (callThenPanicRoute) Price(context.Context, *common.App, *types.Transaction) (*big.Int, error) {
	return big.NewInt(0), nil
}

func (callThenPanicRoute) PreTx(*common.TxContext, *common.Service, *types.Transaction) (types.TxCode, error) {
	return types.CodeOk, nil
}

func (callThenPanicRoute) InTx(ctx *common.TxContext, app *common.App, _ *types.Transaction) (types.TxCode, string, error) {
	if _, err := app.Engine.Call(makeEngineCtx(ctx), app.DB, "", "", []any{int64(5)}, nil); err != nil {
		return types.CodeUnknownError, "", err
	}
	panic("boom")
}

func TestExecuteRestoresEngineOnPanic(t *testing.T) {
	eng := &counterEngine{}
	app := snapshotTestApp(eng)
	route := &baseRoute{Route: callThenPanicRoute{}}

	res := route.Execute(snapshotTestTxCtx(), app, &mockDb{}, executeTx(t, 1))
	require.ErrorContains(t, res.Error, "panic executing transaction")
	require.Equal(t, int64(0), eng.state)
	require.Equal(t, 1, eng.restores)
}

const engineSnapshotResolutionType = "engine_snapshot_guard"

func init() {
	// Body[0] is added to the engine; a resolution whose Body[1] is 1 then fails.
	err := resolutions.RegisterResolution(engineSnapshotResolutionType, resolutions.ModAdd, resolutions.ResolutionConfig{
		ConfirmationThreshold: big.NewRat(1, 2),
		RefundThreshold:       big.NewRat(1, 2),
		ResolveFunc: func(ctx context.Context, app *common.App, resolution *resolutions.Resolution, _ *common.BlockContext) error {
			if _, err := app.Engine.CallWithoutEngineCtx(ctx, app.DB, "", "", []any{int64(resolution.Body[0])}, nil); err != nil {
				return err
			}
			if resolution.Body[1] == 1 {
				return errors.New("resolution failed")
			}
			return nil
		},
	})
	if err != nil {
		panic(err)
	}
}

// IDOS-71: a resolution that fails after changing the engine rolls back its
// savepoint; the engine change must go as well. Resolutions that succeed keep
// theirs.
func TestProcessVotesRestoresEngineWhenResolutionFails(t *testing.T) {
	blockTime := int64(1_700_000_000)
	proposer := &types.Validator{
		AccountID: types.AccountID{Identifier: []byte{0xab}, KeyType: crypto.KeyTypeEd25519},
		Power:     1,
	}
	resolution := func(id byte, add byte, fail byte) *resolutions.Resolution {
		return &resolutions.Resolution{
			ID:            testUUID(id),
			Body:          []byte{add, fail},
			Type:          engineSnapshotResolutionType,
			Expiration:    time.Unix(blockTime+1, 0),
			ApprovedPower: 1,
			Voters:        []*types.Validator{proposer},
			Proposer:      proposer,
		}
	}
	ok := resolution(1, 1, 0)
	failing := resolution(2, 10, 1)

	origThreshold := getResolutionsByThresholdAndType
	origExpired := getExpired
	origDelete := deleteResolutions
	origMark := markProcessed
	origEvents := deleteEvents
	origPower := requiredPower
	t.Cleanup(func() {
		getResolutionsByThresholdAndType = origThreshold
		getExpired = origExpired
		deleteResolutions = origDelete
		markProcessed = origMark
		deleteEvents = origEvents
		requiredPower = origPower
	})
	getResolutionsByThresholdAndType = func(context.Context, sql.TxMaker, *big.Rat, string, int64) ([]*resolutions.Resolution, error) {
		return []*resolutions.Resolution{ok, failing}, nil
	}
	getExpired = func(context.Context, sql.Executor, int64) ([]*resolutions.Resolution, error) { return nil, nil }
	deleteResolutions = func(context.Context, sql.Executor, ...*types.UUID) error { return nil }
	markProcessed = func(context.Context, sql.Executor, ...*types.UUID) error { return nil }
	deleteEvents = func(context.Context, sql.DB, ...*types.UUID) error { return nil }
	requiredPower = func(context.Context, sql.Executor, *big.Rat, int64) int64 { return 1 }

	eng := &counterEngine{}
	app := snapshotTestApp(eng)
	app.resTypes = []string{engineSnapshotResolutionType}

	_, err := app.processVotes(context.Background(), &mockDb{}, &common.BlockContext{
		Timestamp:    blockTime,
		ChainContext: &common.ChainContext{NetworkParameters: &types.NetworkParameters{}},
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), eng.state, "only the resolution that succeeded keeps its change")
	require.Equal(t, 2, eng.snapshots)
	require.Equal(t, 1, eng.restores)
}

// A block's engine changes are restored by Rollback (discarded proposal,
// failed execution) and kept by Commit.
func TestBlockRollbackRestoresEngine(t *testing.T) {
	ctx := context.Background()
	eng := &counterEngine{}
	app := snapshotTestApp(eng)

	require.NoError(t, app.Begin(ctx, 1))
	eng.state = 5
	app.Rollback()
	require.Equal(t, int64(0), eng.state)

	// A second Rollback (rollbackState after a failed ExecuteBlock) is a no-op.
	eng.state = 7
	app.Rollback()
	require.Equal(t, int64(7), eng.state)
	require.Equal(t, 1, eng.restores)

	// Committed changes stay, and a Rollback after Commit restores nothing.
	require.NoError(t, app.Begin(ctx, 2))
	eng.state = 9
	require.NoError(t, app.Commit())
	app.Rollback()
	require.Equal(t, int64(9), eng.state)
	require.Equal(t, 1, eng.restores)

	// Begin while a block is pending keeps the older snapshot: the state
	// before the first block that wasn't committed or rolled back.
	require.NoError(t, app.Begin(ctx, 3))
	eng.state = 11
	require.NoError(t, app.Begin(ctx, 3))
	eng.state = 12
	app.Rollback()
	require.Equal(t, int64(9), eng.state)
}

// An engine without snapshots still works; nothing is restored.
func TestNoSnapshotEngine(t *testing.T) {
	app := &TxApp{service: &common.Service{Logger: log.DiscardLogger}}
	restore := app.engineSnapshot()
	restore()
}
