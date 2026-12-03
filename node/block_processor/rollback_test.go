package blockprocessor

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/trufnetwork/kwil-db/common"
	ktypes "github.com/trufnetwork/kwil-db/core/types"
	"github.com/trufnetwork/kwil-db/node/types/sql"
)

// lifecycleTxApp counts the block lifecycle calls. Finalize fails with
// finalizeErr, if set.
type lifecycleTxApp struct {
	mockTxApp
	begins, rollbacks, commits int
	finalizeErr                error
}

func (a *lifecycleTxApp) Begin(context.Context, int64) error { a.begins++; return nil }
func (a *lifecycleTxApp) Rollback()                          { a.rollbacks++ }
func (a *lifecycleTxApp) Commit() error                      { a.commits++; return nil }

func (a *lifecycleTxApp) Finalize(context.Context, sql.DB, *common.BlockContext) (aJ, eJ []*ktypes.AccountID, err error) {
	return nil, nil, a.finalizeErr
}

// paramsReadDB is an execTestDB whose read transactions return the stored
// network parameters.
type paramsReadDB struct {
	execTestDB
	params *ktypes.NetworkParameters
}

func (d *paramsReadDB) BeginReadTx(context.Context) (sql.OuterReadTx, error) {
	return paramsReadTx{&mockTx{}, d.params}, nil
}

type paramsReadTx struct {
	*mockTx
	params *ktypes.NetworkParameters
}

func (tx paramsReadTx) Execute(context.Context, string, ...any) (*sql.ResultSet, error) {
	bts, err := tx.params.MarshalBinary()
	if err != nil {
		return nil, err
	}
	return &sql.ResultSet{Rows: [][]any{{bts}}}, nil
}

func rollbackTestProcessor(t *testing.T, app *lifecycleTxApp) *BlockProcessor {
	bp := contextAuthTestProcessor(t)
	bp.txapp = app
	bp.db = &paramsReadDB{params: bp.chainCtx.NetworkParameters.Clone()}
	bp.accounts = execTestAccounts{}
	bp.validators = newValidatorStore(nil)
	bp.migrator = execTestMigrator{}
	return bp
}

func execBlockWithNewLeader(t *testing.T, bp *BlockProcessor) error {
	t.Helper()
	blk := ktypes.NewBlock("test", 1, ktypes.Hash{}, ktypes.Hash{}, ktypes.Hash{}, ktypes.Hash{}, time.Unix(1_000_000, 0), nil)
	_, newLeader := genNodeKeyAndSigner(t)
	blk.Header.NewLeader = newLeader.PubKey()

	_, proposer := genNodeKeyAndSigner(t)
	_, err := bp.ExecuteBlock(context.Background(), &ktypes.BlockExecRequest{
		Height:   1,
		Block:    blk,
		BlockID:  blk.Hash(),
		Proposer: proposer.PubKey(),
	}, false)
	return err
}

// IDOS-84, IDOSAPPS-533: when ExecuteBlock fails after the consensus
// transaction began, the TxApp state (accounts, validators, engine snapshot)
// and the pending parameter updates are rolled back with the SQL changes.
func TestExecuteBlockFailureRollsBackBlockState(t *testing.T) {
	app := &lifecycleTxApp{finalizeErr: errors.New("finalize failed")}
	bp := rollbackTestProcessor(t, app)

	err := execBlockWithNewLeader(t, bp)
	require.ErrorContains(t, err, "finalize failed")

	require.Equal(t, 1, app.begins)
	require.Equal(t, 1, app.rollbacks, "a failed block must roll back the TxApp state")
	require.Empty(t, bp.chainCtx.NetworkUpdates, "a failed block must drop its parameter updates")
	require.Nil(t, bp.consensusTx)
}

func TestExecuteBlockSuccessKeepsBlockState(t *testing.T) {
	app := &lifecycleTxApp{}
	bp := rollbackTestProcessor(t, app)

	require.NoError(t, execBlockWithNewLeader(t, bp))

	require.Equal(t, 1, app.begins)
	require.Equal(t, 0, app.rollbacks)
	require.Contains(t, bp.chainCtx.NetworkUpdates, ktypes.ParamNameLeader)

	// A discarded proposal: Rollback restores the TxApp state too.
	require.NoError(t, bp.Rollback(context.Background(), 0, ktypes.Hash{}))
	require.Equal(t, 1, app.rollbacks)
	require.Empty(t, bp.chainCtx.NetworkUpdates)
}
