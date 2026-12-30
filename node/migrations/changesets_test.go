//go:build pglive

package migrations

import (
	"bytes"
	"context"
	"math/big"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/trufnetwork/kwil-db/common"
	"github.com/trufnetwork/kwil-db/config"
	"github.com/trufnetwork/kwil-db/core/crypto"
	"github.com/trufnetwork/kwil-db/core/log"
	"github.com/trufnetwork/kwil-db/core/types"
	"github.com/trufnetwork/kwil-db/node/accounts"
	"github.com/trufnetwork/kwil-db/node/pg"
	dbtest "github.com/trufnetwork/kwil-db/node/pg/test"
	"github.com/trufnetwork/kwil-db/node/types/sql"
)

func TestChangesetMigration(t *testing.T) {
	ctx := context.Background()

	db := dbtest.NewTestDB(t, func(db *pg.DB) {
		db.Close()
	})

	cleanup := func() {
		db.AutoCommit(true)
		db.Execute(ctx, "DROP SCHEMA IF EXISTS ds_test CASCADE;")
		db.Execute(ctx, `DROP SCHEMA IF EXISTS kwild_migrations CASCADE;`)
		db.Execute(ctx, `DROP SCHEMA IF EXISTS kwild_chain CASCADE;`)
		db.Execute(ctx, `DROP SCHEMA IF EXISTS kwild_voting CASCADE;`)
		db.Execute(ctx, `DROP SCHEMA IF EXISTS kwild_engine CASCADE;`)
		db.Execute(ctx, `DROP SCHEMA IF EXISTS kwild_internal CASCADE;`)
		db.AutoCommit(false)
	}
	// attempt to clean up any old failed tests
	t.Cleanup(func() {
		cleanup()
	})

	err := createTestSchema(ctx, db, t)
	require.NoError(t, err)

	bts, err := sampleChangeset(ctx, db, t)
	require.NoError(t, err)

	// Split the changeset into chunks of 100 bytes each
	logger := log.DiscardLogger

	vstore := newValidatorStore(nil)

	migrator, err = SetupMigrator(ctx, db, nil, nil, "migration_test", config.MigrationParams{
		StartHeight: 0,
		EndHeight:   0,
	}, vstore, logger)
	require.NoError(t, err)

	// Create a changeset migration
	height := uint64(1)
	var csMigrations []*changesetMigration
	totalChunks := uint64(len(bts) / 100)
	if len(bts)%100 != 0 {
		totalChunks++
	}

	idx := uint64(0)
	for i := 0; i < len(bts); i += 100 {
		end := i + 100
		if end > len(bts) {
			end = len(bts)
		}
		csMigrations = append(csMigrations, &changesetMigration{
			Height:        height,
			ChunkIdx:      idx,
			TotalChunks:   totalChunks,
			Changeset:     bts[i:end],
			PreviousBlock: 0,
		})
		idx++
	}

	tx, err := db.BeginTx(ctx)
	require.NoError(t, err)
	defer tx.Rollback(ctx)

	var h, ph, total, rcvd int64

	insertInNestedTx := func(chunk *changesetMigration) error {
		nestedTx, err := tx.BeginTx(ctx)
		require.NoError(t, err)
		defer nestedTx.Rollback(ctx)

		if err = chunk.insertChangeset(ctx, nestedTx, testMigrationHeights); err != nil {
			return err
		}
		return nestedTx.Commit(ctx)
	}

	// A refused first chunk leaves no metadata behind that would block the valid ones.
	require.Error(t, insertInNestedTx(&changesetMigration{
		Height: height, ChunkIdx: totalChunks, TotalChunks: totalChunks, Changeset: []byte{1},
	}))
	h, _, _, _, err = getEarliestChangesetMetadata(ctx, tx)
	require.NoError(t, err)
	require.Equal(t, int64(-1), h)

	// Insert the changeset migration into the database
	for idx, cs := range csMigrations {
		nestedTx, err := tx.BeginTx(ctx)
		require.NoError(t, err)

		// check if all changesets are received for this height
		h, ph, total, rcvd, err = getEarliestChangesetMetadata(ctx, tx)
		require.NoError(t, err)

		if idx != 0 {
			require.NoError(t, err)
			require.Equal(t, int64(height), h)
			require.Equal(t, int64(0), ph)
			assert.Equal(t, total, int64(totalChunks))
			assert.NotEqual(t, rcvd, idx, "total chunks should not be equal")
		}

		// insert the changeset chunk
		err = cs.insertChangeset(ctx, nestedTx, testMigrationHeights)
		require.NoError(t, err)

		_, err = getChangeset(ctx, nestedTx, int64(height), int64(idx))
		require.NoError(t, err)
		require.NoError(t, nestedTx.Commit(ctx))
	}

	// Check if all changesets are received
	h, ph, total, rcvd, err = getEarliestChangesetMetadata(ctx, tx)
	require.NoError(t, err)
	assert.Equal(t, int64(1), h)
	assert.Equal(t, int64(0), ph)
	assert.Equal(t, total, rcvd, "total chunks should be equal")

	require.Error(t, insertInNestedTx(&changesetMigration{
		Height: height, ChunkIdx: totalChunks, TotalChunks: totalChunks + 1, Changeset: []byte{1},
	}))
	_, _, _, rcvd, err = getEarliestChangesetMetadata(ctx, tx)
	require.NoError(t, err)
	require.Equal(t, int64(totalChunks), rcvd)
	_, err = getChangeset(ctx, tx, int64(height), int64(totalChunks))
	require.ErrorIs(t, err, ErrChangesetNotFound)

	// Apply the changesets
	app := &common.App{
		DB: db,
		Service: &common.Service{
			Logger: log.DiscardLogger,
		},
		Accounts:   &mockAccounts{},
		Validators: vstore,
		Engine:     nil,
	}
	err = applyChangeset(ctx, app, tx, int64(height), int64(totalChunks))
	require.NoError(t, err)

	// The listener sends an empty end height as one chunk without a body, which is stored as NULL.
	emptyEndHeight := &changesetMigration{Height: height + 1, ChunkIdx: 0, TotalChunks: 1, Changeset: nil, PreviousBlock: height}
	body, err := emptyEndHeight.MarshalBinary()
	require.NoError(t, err)
	var received changesetMigration
	require.NoError(t, received.UnmarshalBinary(body))
	require.NoError(t, insertInNestedTx(&received))
	require.NoError(t, applyChangeset(ctx, app, tx, int64(received.Height), int64(received.TotalChunks)))

	res, err := tx.Execute(ctx, "select * from ds_test.test", pg.QueryModeExec)
	require.NoError(t, err)

	require.Len(t, res.Rows, 2)
	require.Equal(t, int32(1), res.Rows[0][0]) // int column now correctly decodes to int32
	require.Equal(t, "hello", res.Rows[0][1])

	// Test INT4[] array decoding
	arr0, ok := res.Rows[0][2].([]*int32)
	require.True(t, ok, "array_val should decode to []*int32, got %T", res.Rows[0][2])
	require.Len(t, arr0, 3)
	require.Equal(t, int32(1), *arr0[0])
	require.Equal(t, int32(2), *arr0[1])
	require.Equal(t, int32(3), *arr0[2])

	arr1, ok := res.Rows[1][2].([]*int32)
	require.True(t, ok, "array_val should decode to []*int32, got %T", res.Rows[1][2])
	require.Len(t, arr1, 3)
	require.Equal(t, int32(11), *arr1[0])
	require.Equal(t, int32(22), *arr1[1])
	require.Equal(t, int32(33), *arr1[2])
}

func TestReplayWritesNothingWhenASchemaIsRefused(t *testing.T) {
	ctx := context.Background()
	db := dbtest.NewTestDB(t, nil)

	tx, err := db.BeginTx(ctx)
	require.NoError(t, err)
	defer tx.Rollback(ctx)

	for _, statement := range []string{
		"create schema ds_test",
		"create table ds_test.items (label text)",
		"create schema kwild_voting",
		"create table kwild_voting.items (label text)",
		"create schema " + migrationsSchemaName,
	} {
		_, err = tx.Execute(ctx, statement, pg.QueryModeExec)
		require.NoError(t, err)
	}
	registerNamespace(ctx, tx, t, "ds_test")
	require.NoError(t, initializeMigrationSchema(ctx, tx))

	chunk := &changesetMigration{
		Height:      replayHeight,
		TotalChunks: replayTotalChunks,
		Changeset:   insertsInto(t, "ds_test", "kwild_voting"),
	}
	require.NoError(t, chunk.insertChangeset(ctx, tx, testMigrationHeights))

	replayErr := applyChangeset(ctx, nil, tx, replayHeight, replayTotalChunks)
	for _, table := range []string{"ds_test.items", "kwild_voting.items"} {
		res, err := tx.Execute(ctx, "select * from "+table, pg.QueryModeExec)
		require.NoError(t, err)
		assert.Empty(t, res.Rows, table)
	}
	require.EqualError(t, replayErr, refusedSchemaError("kwild_voting"))
}

func registerNamespace(ctx context.Context, tx sql.Executor, t *testing.T, namespace string) {
	for _, statement := range []string{
		"create schema kwild_engine",
		"create table kwild_engine.namespaces (name text not null unique)",
		"insert into kwild_engine.namespaces (name) values ('" + namespace + "')",
	} {
		_, err := tx.Execute(ctx, statement, pg.QueryModeExec)
		require.NoError(t, err)
	}
}

func createTestSchema(ctx context.Context, db sql.TxMaker, t *testing.T) error {
	regularTx, err := db.BeginTx(ctx)
	require.NoError(t, err)
	defer regularTx.Rollback(ctx)

	_, err = regularTx.Execute(ctx, "create schema ds_test", pg.QueryModeExec)
	require.NoError(t, err)

	_, err = regularTx.Execute(ctx, "create table ds_test.test (val int primary key, name text,  array_val int[])", pg.QueryModeExec)
	require.NoError(t, err)

	registerNamespace(ctx, regularTx, t, "ds_test")

	err = regularTx.Commit(ctx)
	require.NoError(t, err)
	return err
}

func sampleChangeset(ctx context.Context, db sql.PreparedTxMaker, t *testing.T) ([]byte, error) {
	tx, err := db.BeginPreparedTx(ctx)
	require.NoError(t, err)
	defer tx.Rollback(ctx)

	_, err = tx.Execute(ctx, "insert into ds_test.test (val, name, array_val) values ($1, $2, $3)", pg.QueryModeExec, int32(1), "hello", []int32{1, 2, 3})
	require.NoError(t, err)

	_, err = tx.Execute(ctx, "insert into ds_test.test (val, name, array_val) values ($1, $2, $3)", pg.QueryModeExec, int32(2), "mellow", []int32{11, 22, 33})
	require.NoError(t, err)

	changes := make(chan any, 1)
	var changesetEntries []*pg.ChangesetEntry
	var relations []*pg.Relation
	done := make(chan struct{})
	var csbts bytes.Buffer

	go func() {
		defer close(done)
		for ce := range changes {
			switch ce := ce.(type) {
			case *pg.ChangesetEntry:
				changesetEntries = append(changesetEntries, ce)
				err := pg.StreamElement(&csbts, ce)
				if err != nil {
					t.Error(err)
					return
				}

			case *pg.Relation:
				relations = append(relations, ce)
				err := pg.StreamElement(&csbts, ce)
				if err != nil {
					t.Error(err)
					return
				}
			}
		}
	}()

	_, err = tx.Precommit(ctx, changes)
	require.NoError(t, err)

	<-done
	require.Len(t, changesetEntries, 2)
	require.Len(t, relations, 1)

	// Rollback the changes
	err = tx.Rollback(ctx)
	require.NoError(t, err)

	return csbts.Bytes(), nil
}

type validatorStore struct {
	valSet []*types.Validator
}

func newValidatorStore(valSet []*types.Validator) *validatorStore {
	return &validatorStore{
		valSet: valSet,
	}
}

func (v *validatorStore) GetValidators() []*types.Validator {
	return v.valSet
}

func (v *validatorStore) GetValidatorPower(ctx context.Context, validator []byte, keyType crypto.KeyType) (int64, error) {
	return 0, nil
}

func (v *validatorStore) SetValidatorPower(ctx context.Context, tx sql.Executor, pubKey []byte, pubKeyType crypto.KeyType, power int64) error {
	return nil
}

type mockAccounts struct{}

func (m *mockAccounts) GetBlockSpends() []*accounts.Spend {
	return nil
}

func (m *mockAccounts) Credit(ctx context.Context, tx sql.Executor, address *types.AccountID, balance *big.Int) error {
	return nil
}

func (m *mockAccounts) Transfer(ctx context.Context, tx sql.TxMaker, from, to *types.AccountID, amt *big.Int) error {
	return nil
}

func (m *mockAccounts) GetAccount(ctx context.Context, tx sql.Executor, account *types.AccountID) (*types.Account, error) {
	return nil, nil
}

func (m *mockAccounts) ApplySpend(ctx context.Context, tx sql.Executor, account *types.AccountID, amount *big.Int, nonce int64) error {
	return nil
}
