package usersvc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/trufnetwork/kwil-db/common"
	"github.com/trufnetwork/kwil-db/core/log"
	jsonrpc "github.com/trufnetwork/kwil-db/core/rpc/json"
	userjson "github.com/trufnetwork/kwil-db/core/rpc/json/user"
	"github.com/trufnetwork/kwil-db/core/types"
	"github.com/trufnetwork/kwil-db/node/migrations"
	"github.com/trufnetwork/kwil-db/node/types/sql"
)

// Requests a client can send to any node must not come back as -32603: the
// server maps that code to HTTP 500, which monitoring counts as a server fault.

func TestChangesetMethods_NoActiveMigration(t *testing.T) {
	svc := &Service{
		log:      log.DiscardLogger,
		migrator: &migrations.Migrator{}, // no migration planned or running
	}
	ctx := context.Background()

	t.Run("changeset_metadata", func(t *testing.T) {
		_, rpcErr := svc.LoadChangesetMetadata(ctx, &userjson.ChangesetMetadataRequest{Height: 1})
		require.NotNil(t, rpcErr)
		require.Equal(t, jsonrpc.ErrorInvalidParams, rpcErr.Code, "got %v", rpcErr)
	})

	t.Run("changeset", func(t *testing.T) {
		_, rpcErr := svc.LoadChangeset(ctx, &userjson.ChangesetRequest{Height: 1, Index: 0})
		require.NotNil(t, rpcErr)
		require.Equal(t, jsonrpc.ErrorInvalidParams, rpcErr.Code, "got %v", rpcErr)
	})

	t.Run("migration_genesis_chunk", func(t *testing.T) {
		_, rpcErr := svc.MigrationGenesisChunk(ctx, &userjson.MigrationSnapshotChunkRequest{ChunkIndex: 0})
		require.NotNil(t, rpcErr)
		require.Equal(t, jsonrpc.ErrorInvalidParams, rpcErr.Code, "got %v", rpcErr)
	})
}

// errMigrator returns err from every method.
type errMigrator struct{ err error }

func (m errMigrator) GetChangesetMetadata(int64) (*migrations.ChangesetMetadata, error) {
	return nil, m.err
}

func (m errMigrator) GetChangeset(int64, int64) ([]byte, error) { return nil, m.err }

func (m errMigrator) GetGenesisSnapshotChunk(uint32) ([]byte, error) { return nil, m.err }

func TestChangesetMethods_MigratorErrors(t *testing.T) {
	ctx := context.Background()
	unavailable := fmt.Errorf("%w: requested changeset height 7 has not been recorded by the node yet",
		migrations.ErrDataUnavailable)
	readFailure := fmt.Errorf("metadata file not found %w", &fs.PathError{
		Op: "open", Path: "/srv/kwild/migrations/changesets/block-7/metadata.json", Err: fs.ErrPermission,
	})

	calls := map[string]func(*Service) *jsonrpc.Error{
		"changeset_metadata": func(svc *Service) *jsonrpc.Error {
			_, rpcErr := svc.LoadChangesetMetadata(ctx, &userjson.ChangesetMetadataRequest{Height: 7})
			return rpcErr
		},
		"changeset": func(svc *Service) *jsonrpc.Error {
			_, rpcErr := svc.LoadChangeset(ctx, &userjson.ChangesetRequest{Height: 7, Index: 0})
			return rpcErr
		},
		"migration_genesis_chunk": func(svc *Service) *jsonrpc.Error {
			_, rpcErr := svc.MigrationGenesisChunk(ctx, &userjson.MigrationSnapshotChunkRequest{ChunkIndex: 3})
			return rpcErr
		},
	}

	for name, call := range calls {
		t.Run(name+"/unavailable is a client error", func(t *testing.T) {
			rpcErr := call(&Service{log: log.DiscardLogger, migrator: errMigrator{unavailable}})
			require.NotNil(t, rpcErr)
			require.Equal(t, jsonrpc.ErrorInvalidParams, rpcErr.Code)
			require.Equal(t, unavailable.Error(), rpcErr.Message)
		})

		t.Run(name+"/read failure is internal and logged", func(t *testing.T) {
			var logs bytes.Buffer
			rpcErr := call(&Service{log: log.New(log.WithWriter(&logs)), migrator: errMigrator{readFailure}})
			require.NotNil(t, rpcErr)
			require.Equal(t, jsonrpc.ErrorInternal, rpcErr.Code)
			require.NotContains(t, rpcErr.Message, "/srv/kwild", "the client must not see node paths")
			require.Contains(t, logs.String(), "/srv/kwild/migrations/changesets/block-7/metadata.json")
		})
	}
}

func TestAuthenticatedQuery_UnknownAuthType(t *testing.T) {
	svc := &Service{
		log:           log.DiscardLogger,
		readTxTimeout: defaultReadTxTimeout,
	}

	_, rpcErr := svc.AuthenticatedQuery(context.Background(), &userjson.AuthenticatedQueryRequest{
		Body:          &types.RawStatement{Statement: "SELECT 1"},
		SignatureData: []byte{1},
		Sender:        []byte{1},
		Challenge:     make([]byte, 32),
		AuthType:      "no-such-auth-type",
	})

	require.NotNil(t, rpcErr)
	require.Equal(t, jsonrpc.ErrorIdentInvalid, rpcErr.Code, "got %v", rpcErr)
}

// recordingEngine records the engine contexts it is given and fails every
// Execute with err.
type recordingEngine struct {
	err  error
	ctxs []*common.EngineContext
}

func (e *recordingEngine) Call(*common.EngineContext, sql.DB, string, string, []any, func(*common.Row) error) (*common.CallResult, error) {
	return nil, errors.New("not used")
}

func (e *recordingEngine) Execute(ctx *common.EngineContext, _ sql.DB, _ string, _ map[string]any, _ func(*common.Row) error) error {
	e.ctxs = append(e.ctxs, ctx)
	return e.err
}

func (e *recordingEngine) IsOwner(string) bool { return false }

func TestGetWithdrawalProof_ReadsWithOverrideAuthz(t *testing.T) {
	engine := &recordingEngine{err: errors.New("pq: connection reset by 10.0.4.107")}
	svc := &Service{
		log:           log.DiscardLogger,
		engine:        engine,
		db:            stubReadDB{},
		readTxTimeout: defaultReadTxTimeout,
	}

	_, rpcErr := svc.GetWithdrawalProof(context.Background(), &userjson.WithdrawalProofRequest{
		EpochID:   types.NewUUIDV5([]byte("epoch")).String(),
		Recipient: "0x742d35Cc6634C0532925a3b844Bc9e7595f0bEb4",
	})

	require.Len(t, engine.ctxs, 1)
	require.True(t, engine.ctxs[0].OverrideAuthz, "fixed reads of kwil_erc20_meta must not depend on the default role")

	// A real failure stays internal, without the engine's text.
	require.NotNil(t, rpcErr)
	require.Equal(t, jsonrpc.ErrorInternal, rpcErr.Code)
	require.Equal(t, "failed to query epoch", rpcErr.Message)
}

func TestEnrichListenerSyncStatusEscrow_ReadsWithOverrideAuthz(t *testing.T) {
	engine := &recordingEngine{}
	svc := &Service{log: log.DiscardLogger, engine: engine, db: stubReadDB{}}

	entries := []userjson.ListenerStatusEntry{
		{Topic: erc20TransferListenerPrefix + types.NewUUIDV5([]byte("instance")).String()},
	}
	require.NoError(t, svc.enrichListenerSyncStatusEscrow(context.Background(), entries))

	require.Len(t, engine.ctxs, 1)
	require.True(t, engine.ctxs[0].OverrideAuthz, "fixed reads of kwil_erc20_meta must not depend on the default role")
}
