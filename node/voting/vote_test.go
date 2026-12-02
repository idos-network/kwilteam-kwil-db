//go:build pglive

package voting

import (
	"context"
	"fmt"
	"math/big"
	"testing"
	"time"

	"github.com/trufnetwork/kwil-db/core/crypto"
	"github.com/trufnetwork/kwil-db/core/types"
	"github.com/trufnetwork/kwil-db/extensions/resolutions"
	"github.com/trufnetwork/kwil-db/node/pg"
	dbtest "github.com/trufnetwork/kwil-db/node/pg/test"
	"github.com/trufnetwork/kwil-db/node/types/sql"
	"github.com/trufnetwork/kwil-db/node/versioning"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testType = "test"

func init() {
	err := resolutions.RegisterResolution(testType, resolutions.ModAdd, resolutions.ResolutionConfig{})
	if err != nil {
		panic(err)
	}
}

func TestMain(m *testing.M) {
	// pg.UseLogger(log.NewStdOut(log.InfoLevel))
	m.Run()
}

func Test_Voting(t *testing.T) {
	type validator struct {
		power   int64
		keyType crypto.KeyType
	}
	type testcase struct {
		name       string
		validators map[string]validator // starting power for any validators
		fn         func(t *testing.T, db sql.DB, v *VoteStore)
	}

	tests := []testcase{
		{
			name: "successful creating and voting",
			validators: map[string]validator{
				"a": {100, crypto.KeyTypeEd25519},
				"b": {100, crypto.KeyTypeSecp256k1},
			},

			fn: func(t *testing.T, db sql.DB, v *VoteStore) {
				ctx := context.Background()

				now := time.Now()
				expiration := now.Unix()
				err := CreateResolution(ctx, db, dummyEvent, expiration, []byte("a"), crypto.KeyTypeEd25519)
				require.Error(t, err)

				// Can't approve non-existent resolutions
				err = ApproveResolution(ctx, db, testEvent.ID(), []byte("a"), crypto.KeyTypeEd25519)
				require.Error(t, err)

				err = CreateResolution(ctx, db, testEvent, expiration, []byte("a"), crypto.KeyTypeEd25519)
				require.NoError(t, err)

				// duplicate creation should fail
				err = CreateResolution(ctx, db, testEvent, expiration, []byte("a"), crypto.KeyTypeEd25519)
				require.Error(t, err)

				// voter doesn't exist (non existent pubkey)
				err = ApproveResolution(ctx, db, testEvent.ID(), []byte("a"), crypto.KeyTypeSecp256k1)
				require.Error(t, err)

				// voter doesn't exist (invalid key type)
				err = ApproveResolution(ctx, db, testEvent.ID(), []byte("c"), crypto.KeyTypeEd25519)
				require.Error(t, err)

				err = ApproveResolution(ctx, db, testEvent.ID(), []byte("a"), crypto.KeyTypeEd25519)
				require.NoError(t, err)

				err = ApproveResolution(ctx, db, testEvent.ID(), []byte("b"), crypto.KeyTypeSecp256k1)
				require.NoError(t, err)

				events, err := GetResolutionsByThresholdAndType(ctx, db, testConfirmationThreshold, testType, 200)
				require.NoError(t, err)

				require.Len(t, events, 1)

				require.Equal(t, testEvent.Body, events[0].Body)
				require.Equal(t, testEvent.Type, events[0].Type)
				require.Equal(t, testEvent.ID(), events[0].ID)
				require.Equal(t, int64(200), events[0].ApprovedPower)
			},
		},
		{
			name: "validator management",
			fn: func(t *testing.T, db sql.DB, v *VoteStore) {
				// I add power here because this is part of the domain of validator management
				// if test setup changes, this test will still be valid
				ctx := context.Background()
				err := v.SetValidatorPower(ctx, db, []byte("a"), crypto.KeyTypeEd25519, 100)
				require.NoError(t, err)

				err = v.SetValidatorPower(ctx, db, []byte("b"), crypto.KeyTypeEd25519, 100)
				require.NoError(t, err)

				voters := v.GetValidators()
				// Before commit
				require.Len(t, voters, 0)

				err = v.Commit()
				require.NoError(t, err)

				// After commit
				voters = v.GetValidators()
				require.Len(t, voters, 2)

				// Ensure that the voter type is set to 1 / ed25519
				for _, voter := range voters {
					require.Equal(t, crypto.KeyTypeEd25519, voter.KeyType)
				}

				voterAPower, err := v.GetValidatorPower(ctx, []byte("a"), crypto.KeyTypeEd25519)
				require.NoError(t, err)

				require.Equal(t, int64(100), voterAPower)
			},
		},
		{
			name: "deletion and processed",
			validators: map[string]validator{
				"a": {100, crypto.KeyTypeEd25519},
			},
			fn: func(t *testing.T, db sql.DB, v *VoteStore) {
				ctx := context.Background()

				err := CreateResolution(ctx, db, testEvent, 10, []byte("a"), crypto.KeyTypeEd25519)
				require.NoError(t, err)

				// verify that the resolution exists
				exists, err := ResolutionExists(ctx, db, testEvent.ID())
				require.NoError(t, err)
				require.True(t, exists)

				err = DeleteResolutions(ctx, db, testEvent.ID())
				require.NoError(t, err)

				// verify that the resolution no longer exists
				exists, err = ResolutionExists(ctx, db, testEvent.ID())
				require.NoError(t, err)
				require.False(t, exists)

				processed, err := IsProcessed(ctx, db, testEvent.ID())
				require.NoError(t, err)

				require.False(t, processed)

				err = MarkProcessed(ctx, db, testEvent.ID())
				require.NoError(t, err)

				processed, err = IsProcessed(ctx, db, testEvent.ID())
				require.NoError(t, err)

				// Resolution creation should fail if the resolution is already processed
				err = CreateResolution(ctx, db, testEvent, 10, []byte("a"), crypto.KeyTypeEd25519)
				require.Error(t, err)

				require.True(t, processed)
			},
		},
		{
			name: "reading resolution info",
			validators: map[string]validator{
				"a": {100, crypto.KeyTypeEd25519},
				"b": {100, crypto.KeyTypeSecp256k1},
			},
			fn: func(t *testing.T, db sql.DB, v *VoteStore) {
				ctx := context.Background()

				// Voters can't approve non-existent resolutions
				err := ApproveResolution(ctx, db, testEvent.ID(), []byte("a"), crypto.KeyTypeEd25519)
				require.Error(t, err)

				err = CreateResolution(ctx, db, testEvent, 10, []byte("a"), crypto.KeyTypeEd25519)
				require.NoError(t, err)

				// verify that the resolution exists
				exists, err := ResolutionExists(ctx, db, testEvent.ID())
				require.NoError(t, err)
				require.True(t, exists)

				err = ApproveResolution(ctx, db, testEvent.ID(), []byte("a"), crypto.KeyTypeEd25519)
				require.NoError(t, err)

				err = ApproveResolution(ctx, db, testEvent.ID(), []byte("b"), crypto.KeyTypeSecp256k1)
				require.NoError(t, err)

				info, err := GetResolutionInfo(ctx, db, testEvent.ID())
				require.NoError(t, err)

				infoSlice, err := GetResolutionsByType(ctx, db, testType)
				require.NoError(t, err)
				require.Len(t, infoSlice, 1)

				require.EqualValues(t, testEvent.ID(), infoSlice[0].ID)

				info2Slice, err := GetResolutionIDsByTypeAndProposer(ctx, db, testType, []byte("a"), crypto.KeyTypeEd25519)
				require.NoError(t, err)
				require.Len(t, info2Slice, 1)

				require.Equal(t, infoSlice[0].ID, info2Slice[0])

				require.Equal(t, testEvent.Body, info.Body)
				require.Equal(t, testEvent.Type, info.Type)
				require.Equal(t, testEvent.ID(), info.ID)
				require.Equal(t, int64(200), info.ApprovedPower)

				hasValidator1Info := false
				hasValidator2Info := false

				for _, voter := range info.Voters {
					if string(voter.Identifier) == "a" && voter.Power == 100 {
						hasValidator1Info = true
					}

					if string(voter.Identifier) == "b" && voter.Power == 100 {
						hasValidator2Info = true
					}
				}
				if !hasValidator1Info || !hasValidator2Info {
					t.Errorf("expected to find both validators in the voters list")
				}
			},
		},
		{
			name: "test expiration",
			validators: map[string]validator{
				"a": {100, crypto.KeyTypeEd25519},
			},
			fn: func(t *testing.T, db sql.DB, v *VoteStore) {
				ctx := context.Background()

				expiration := time.Now().Unix()
				err := CreateResolution(ctx, db, testEvent, expiration, []byte("a"), crypto.KeyTypeEd25519)
				require.NoError(t, err)

				expired, err := GetExpired(ctx, db, expiration-5)
				require.NoError(t, err)
				require.Equal(t, 0, len(expired))

				expired, err = GetExpired(ctx, db, expiration+5)
				require.NoError(t, err)
				require.Equal(t, 1, len(expired))

				resolutionInfo, err := GetResolutionInfo(ctx, db, testEvent.ID())
				require.NoError(t, err)

				require.EqualValues(t, resolutionInfo, expired[0])
				require.Equal(t, resolutionInfo.Proposer.Power, int64(100))
				require.Equal(t, resolutionInfo.Proposer.KeyType, crypto.KeyTypeEd25519)
				require.Equal(t, []byte(resolutionInfo.Proposer.Identifier[:]), []byte("a"))

			},
		},
		{
			name: "many resolutions test",
			validators: map[string]validator{
				"a": {100, crypto.KeyTypeEd25519},
			},
			fn: func(t *testing.T, db sql.DB, v *VoteStore) {
				ctx := context.Background()

				events := make([]*types.VotableEvent, 3)
				ids := make([]*types.UUID, 3)
				for i := range 3 {
					events[i] = &types.VotableEvent{
						Body: []byte("test" + fmt.Sprint(i)),
						Type: testType,
					}

					ids[i] = events[i].ID()
				}

				// we will create and approve 1,
				// create 2,
				// and only approve 3

				err := CreateResolution(ctx, db, events[0], 10, []byte("a"), crypto.KeyTypeEd25519)
				require.NoError(t, err)
				err = ApproveResolution(ctx, db, events[0].ID(), []byte("a"), crypto.KeyTypeEd25519)
				require.NoError(t, err)

				err = CreateResolution(ctx, db, events[1], 10, []byte("a"), crypto.KeyTypeEd25519)
				require.NoError(t, err)

				err = ApproveResolution(ctx, db, events[2].ID(), []byte("a"), crypto.KeyTypeEd25519)
				require.Error(t, err)

				// check that none are processed
				notProcessed, err := FilterNotProcessed(ctx, db, ids)
				require.NoError(t, err)
				assert.Equal(t, len(notProcessed), 3)

				// delete and process all
				err = DeleteResolutions(ctx, db, ids...)
				require.NoError(t, err)
				err = MarkProcessed(ctx, db, ids...)
				require.NoError(t, err)

				// check that they are all processed
				notProcessed, err = FilterNotProcessed(ctx, db, ids)
				require.NoError(t, err)

				assert.Equal(t, len(notProcessed), 0)
			},
		},
		{
			name: "no resolutions",
			validators: map[string]validator{
				"a": {100, crypto.KeyTypeEd25519},
			},
			fn: func(t *testing.T, db sql.DB, v *VoteStore) {
				ctx := context.Background()

				processed, err := FilterNotProcessed(ctx, db, []*types.UUID{types.NewUUIDV5([]byte("ss"))})
				require.NoError(t, err)

				require.Equal(t, len(processed), 1)

			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()

			db := dbtest.NewTestDB(t, nil)

			dbTx, err := db.BeginTx(ctx)
			require.NoError(t, err)
			defer dbTx.Rollback(ctx) // always rollback to ensure cleanup

			v, err := InitializeVoteStore(ctx, dbTx)
			require.NoError(t, err)

			for addr, val := range tt.validators {
				err = v.SetValidatorPower(ctx, dbTx, []byte(addr), val.keyType, val.power)
				require.NoError(t, err)
			}

			tt.fn(t, dbTx, v)
		})
	}
}

func TestDropRetiredXrplAccessGrant(t *testing.T) {
	ctx := context.Background()
	db := dbtest.NewTestDB(t, nil)

	tx, err := db.BeginTx(ctx)
	require.NoError(t, err)
	defer tx.Rollback(ctx)

	err = versioning.Upgrade(ctx, tx, votingSchemaName, map[int64]versioning.UpgradeFunc{
		0: initVotingTables,
		1: dropHeight,
		2: dropExtraVoteIDColumn,
	}, 2)
	require.NoError(t, err)
	err = versioning.Upgrade(ctx, tx, schemaName, map[int64]versioning.UpgradeFunc{
		0: initEventsTables,
		1: upgradeV0ToV1,
	}, 1)
	require.NoError(t, err)

	typeID := types.NewUUIDV5([]byte(retiredXrplAccessGrantType))
	_, err = tx.Execute(ctx, createResolutionType, typeID[:], retiredXrplAccessGrantType)
	require.NoError(t, err)
	keepID := types.NewUUIDV5([]byte(testType))
	_, err = tx.Execute(ctx, createResolutionType, keepID[:], testType)
	require.NoError(t, err)

	resID := types.NewUUIDV5([]byte("pending-xrpl-ag"))
	_, err = tx.Execute(ctx, `INSERT INTO `+votingSchemaName+`.resolutions (id, body, type, expiration) VALUES ($1, $2, $3, $4)`,
		resID[:], []byte("ag"), typeID[:], int64(1))
	require.NoError(t, err)
	voterName := encodePubKey([]byte("voter-key"), crypto.KeyTypeEd25519)
	voterID := types.NewUUIDV5(voterName)
	_, err = tx.Execute(ctx, `INSERT INTO `+votingSchemaName+`.voters (id, name, power) VALUES ($1, $2, $3)`,
		voterID[:], voterName, int64(1))
	require.NoError(t, err)
	_, err = tx.Execute(ctx, `INSERT INTO `+votingSchemaName+`.votes (resolution_id, voter_id) VALUES ($1, $2)`,
		resID[:], voterID[:])
	require.NoError(t, err)
	_, err = tx.Execute(ctx, `INSERT INTO `+votingSchemaName+`.processed (id) VALUES ($1)`, resID[:])
	require.NoError(t, err)
	_, err = tx.Execute(ctx, insertEventIdempotent, resID[:], []byte("ag"), retiredXrplAccessGrantType)
	require.NoError(t, err)
	keepEventID := types.NewUUIDV5([]byte("keep-event"))
	_, err = tx.Execute(ctx, insertEventIdempotent, keepEventID[:], []byte("other"), testType)
	require.NoError(t, err)

	_, err = InitializeVoteStore(ctx, tx)
	require.NoError(t, err)
	_, err = initializeEventStore(ctx, txDB{tx})
	require.NoError(t, err)

	gone, err := tx.Execute(ctx, `SELECT name FROM `+votingSchemaName+`.resolution_types WHERE name = $1`, retiredXrplAccessGrantType)
	require.NoError(t, err)
	require.Empty(t, gone.Rows)
	kept, err := tx.Execute(ctx, `SELECT name FROM `+votingSchemaName+`.resolution_types WHERE name = $1`, testType)
	require.NoError(t, err)
	require.Len(t, kept.Rows, 1)
	pending, err := tx.Execute(ctx, `SELECT id FROM `+votingSchemaName+`.resolutions WHERE id = $1`, resID[:])
	require.NoError(t, err)
	require.Empty(t, pending.Rows)
	votes, err := tx.Execute(ctx, `SELECT resolution_id FROM `+votingSchemaName+`.votes WHERE resolution_id = $1`, resID[:])
	require.NoError(t, err)
	require.Empty(t, votes.Rows)
	processed, err := tx.Execute(ctx, `SELECT id FROM `+votingSchemaName+`.processed WHERE id = $1`, resID[:])
	require.NoError(t, err)
	require.Len(t, processed.Rows, 1)
	events, err := tx.Execute(ctx, `SELECT id FROM `+schemaName+`.events WHERE event_type = $1`, retiredXrplAccessGrantType)
	require.NoError(t, err)
	require.Empty(t, events.Rows)
	keptEvents, err := tx.Execute(ctx, `SELECT id FROM `+schemaName+`.events WHERE event_type = $1`, testType)
	require.NoError(t, err)
	require.Len(t, keptEvents.Rows, 1)
	ver, err := tx.Execute(ctx, `SELECT version FROM `+schemaName+`._kwil_version WHERE name = 'version'`)
	require.NoError(t, err)
	require.Len(t, ver.Rows, 1)
	got, ok := sql.Int64(ver.Rows[0][0])
	require.True(t, ok)
	require.Equal(t, int64(eventStoreVersion), got)
}

// TestVoteStoreWritesAreHashed checks that, with the vote store's schema in
// HashOnlySchemas as app/node opens the DB, each kind of vote store write
// changes the commit ID of the block transaction, the same way on every run,
// and stays out of the changeset (IDOS-25).
func TestVoteStoreWritesAreHashed(t *testing.T) {
	ctx := context.Background()
	db := dbtest.NewTestDBWithCfg(t, &pg.DBConfig{
		PoolConfig: pg.PoolConfig{
			ConnConfig: pg.ConnConfig{
				Host:   "127.0.0.1",
				Port:   "5432",
				User:   "kwild",
				Pass:   "kwild",
				DBName: "kwil_test_db",
			},
			MaxConns: 11,
		},
		SchemaFilter:    func(string) bool { return false },
		HashOnlySchemas: []string{SchemaName},
	}, nil)

	dropSchema := func() {
		tx, err := db.BeginTx(ctx)
		require.NoError(t, err)
		defer tx.Rollback(ctx)
		_, err = tx.Execute(ctx, `DROP SCHEMA IF EXISTS `+SchemaName+` CASCADE`)
		require.NoError(t, err)
		require.NoError(t, tx.Commit(ctx))
	}
	t.Cleanup(dropSchema)

	// block runs fn in a prepared transaction, like a block, commits it, and
	// returns its commit ID.
	block := func(fn func(tx sql.DB) error) []byte {
		tx, err := db.BeginPreparedTx(ctx)
		require.NoError(t, err)
		defer tx.Rollback(ctx)
		require.NoError(t, fn(tx))

		changes := make(chan any, 1)
		var written []any
		done := make(chan struct{})
		go func() {
			defer close(done)
			for c := range changes {
				written = append(written, c)
			}
		}()
		id, err := tx.Precommit(ctx, changes)
		require.NoError(t, err)
		<-done
		require.Empty(t, written, "vote store changes are in the changeset")
		require.NoError(t, tx.Commit(ctx))
		return id
	}

	emptyID := block(func(sql.DB) error { return nil })

	// run applies the same blocks to a new vote store, with power as the
	// first voter's starting power, and returns their commit IDs.
	run := func(power int64) [][]byte {
		dropSchema()
		vs, err := InitializeVoteStore(ctx, db)
		require.NoError(t, err)

		steps := []func(tx sql.DB) error{
			func(tx sql.DB) error { // voters: insert
				if err := vs.SetValidatorPower(ctx, tx, []byte("a"), crypto.KeyTypeEd25519, power); err != nil {
					return err
				}
				return vs.SetValidatorPower(ctx, tx, []byte("b"), crypto.KeyTypeSecp256k1, 100)
			},
			func(tx sql.DB) error { // resolutions: insert
				return CreateResolution(ctx, tx, testEvent, 1000, []byte("a"), crypto.KeyTypeEd25519)
			},
			func(tx sql.DB) error { // votes: insert
				return ApproveResolution(ctx, tx, testEvent.ID(), []byte("b"), crypto.KeyTypeSecp256k1)
			},
			func(tx sql.DB) error { // resolutions and votes: delete; processed: insert
				if err := DeleteResolutions(ctx, tx, testEvent.ID()); err != nil {
					return err
				}
				return MarkProcessed(ctx, tx, testEvent.ID())
			},
			func(tx sql.DB) error { // voters: update
				return vs.SetValidatorPower(ctx, tx, []byte("a"), crypto.KeyTypeEd25519, 50)
			},
			func(tx sql.DB) error { // voters: delete
				return vs.SetValidatorPower(ctx, tx, []byte("b"), crypto.KeyTypeSecp256k1, 0)
			},
		}

		var ids [][]byte
		for i, step := range steps {
			id := block(step)
			require.NotEqual(t, emptyID, id, "step %d: the writes are missing from the commit ID", i)
			require.NoError(t, vs.Commit())
			ids = append(ids, id)
		}
		return ids
	}

	ids := run(100)
	require.Equal(t, ids, run(100), "the same vote store writes hashed differently")

	// A node that writes one different value gets a different commit ID.
	require.NotEqual(t, ids[0], run(101)[0], "a different voter power hashed the same")
}

// txDB lets initializeEventStore run its upgrade inside the test transaction.
// BeginReadTx is not used during initialization.
type txDB struct{ sql.Tx }

func (txDB) BeginReadTx(context.Context) (sql.OuterReadTx, error) {
	return nil, fmt.Errorf("read-only tx is not used by initializeEventStore")
}

var testEvent = &types.VotableEvent{
	Body: []byte("test"),
	Type: testType,
}

var dummyEvent = &types.VotableEvent{
	Body: []byte("test"),
	Type: "blah",
}
var testConfirmationThreshold = big.NewRat(2, 3)
