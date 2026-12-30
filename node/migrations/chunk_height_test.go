package migrations

import (
	"context"
	"math"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/trufnetwork/kwil-db/common"
	"github.com/trufnetwork/kwil-db/config"
	"github.com/trufnetwork/kwil-db/core/log"
	"github.com/trufnetwork/kwil-db/core/types"
	"github.com/trufnetwork/kwil-db/extensions/resolutions"
	"github.com/trufnetwork/kwil-db/node/types/sql"
)

const (
	genesisStart = 5
	genesisEnd   = 100

	firstHeightAboveInt64 = uint64(math.MaxInt64) + 1
)

type storedChangeset struct {
	totalChunks    int64
	chunksReceived int64
	prevHeight     int64
	chunks         map[int64][]byte
}

// receivingChain stands in for the kwild_migrations tables in Postgres, so the tests run in the plain unit-test pass.
type receivingChain struct {
	genesis     *config.GenesisConfig
	block       *common.BlockContext
	lastApplied *int64
	applied     []int64
	changesets  map[int64]*storedChangeset
}

func newReceivingChain(startHeight, endHeight int64) *receivingChain {
	return &receivingChain{
		genesis: &config.GenesisConfig{Migration: config.MigrationParams{StartHeight: startHeight, EndHeight: endHeight}},
		block: &common.BlockContext{ChainContext: &common.ChainContext{
			NetworkParameters: &types.NetworkParameters{MigrationStatus: types.GenesisMigration},
			MigrationParams:   &common.MigrationContext{StartHeight: startHeight, EndHeight: endHeight},
		}},
		changesets: map[int64]*storedChangeset{},
	}
}

func newReceivingChainAt(lastApplied int64) *receivingChain {
	chain := newReceivingChain(genesisStart, genesisEnd)
	chain.lastApplied = &lastApplied
	return chain
}

func (chain *receivingChain) BeginTx(context.Context) (sql.Tx, error) { return chain, nil }
func (chain *receivingChain) Commit(context.Context) error            { return nil }
func (chain *receivingChain) Rollback(context.Context) error          { return nil }
func (chain *receivingChain) Execute(_ context.Context, stmt string, args ...any) (*sql.ResultSet, error) {
	switch stmt {
	case getLastChangesetSQL:
		if chain.lastApplied == nil {
			return &sql.ResultSet{}, nil
		}
		return &sql.ResultSet{Rows: [][]any{{*chain.lastApplied}}}, nil
	case upsertLastChangesetSQL:
		height := args[1].(int64)
		chain.lastApplied = &height
		chain.applied = append(chain.applied, height)
	case insertChangesetMetadataSQL:
		height := args[0].(int64)
		if _, found := chain.changesets[height]; !found {
			chain.changesets[height] = &storedChangeset{
				totalChunks: args[1].(int64), prevHeight: args[3].(int64), chunks: map[int64][]byte{},
			}
		}
	case changesetExistsSQL:
		if _, found := chain.changesets[args[0].(int64)].chunks[args[1].(int64)]; found {
			return &sql.ResultSet{Rows: [][]any{{int32(1)}}}, nil
		}
		return &sql.ResultSet{}, nil
	case insertChangesetSQL:
		chain.changesets[args[0].(int64)].chunks[args[1].(int64)] = args[2].([]byte)
	case updateChangesetMetadataSQL:
		chain.changesets[args[0].(int64)].chunksReceived++
	case getEarliestChangesetMetadataSQL:
		if len(chain.changesets) == 0 {
			return &sql.ResultSet{}, nil
		}
		heights := make([]int64, 0, len(chain.changesets))
		for height := range chain.changesets {
			heights = append(heights, height)
		}
		lowest := slices.Min(heights)
		row := chain.changesets[lowest]
		return &sql.ResultSet{Rows: [][]any{{lowest, row.totalChunks, row.chunksReceived, row.prevHeight}}}, nil
	case getChangesetsSQL:
		return &sql.ResultSet{Rows: [][]any{{chain.changesets[args[0].(int64)].chunks[args[1].(int64)]}}}, nil
	case getNamespacesSQL:
		return &sql.ResultSet{}, nil
	case deleteChangesetMetadataSQL:
		delete(chain.changesets, args[0].(int64))
	}
	return &sql.ResultSet{Status: sql.CommandTag{RowsAffected: 1}}, nil
}

func (chain *receivingChain) app() *common.App {
	return &common.App{DB: chain, Service: &common.Service{Logger: log.DiscardLogger, GenesisConfig: chain.genesis}}
}

func (chain *receivingChain) resolve(t *testing.T, chunk *changesetMigration) error {
	body, err := chunk.MarshalBinary()
	require.NoError(t, err)
	return changesetMigrationResolution.ResolveFunc(
		context.Background(), chain.app(), &resolutions.Resolution{Body: body}, chain.block)
}

func (chain *receivingChain) endBlock(t *testing.T) {
	require.NoError(t, applyChangesets(context.Background(), chain.app(), chain.block))
}

func onlyChunk(height, previousHeight uint64) *changesetMigration {
	return &changesetMigration{Height: height, PreviousBlock: previousHeight, TotalChunks: 1}
}

func TestChunkOutsideTheMigrationHeightsIsRefused(t *testing.T) {
	for _, testCase := range []struct {
		name      string
		height    uint64
		wantError string
	}{
		{name: "below the start", height: 4, wantError: "chunk height 4 is outside the migration heights 5 to 100"},
		{name: "above the end", height: 101, wantError: "chunk height 101 is outside the migration heights 5 to 100"},
		{name: "first above int64", height: firstHeightAboveInt64, wantError: "chunk height 9223372036854775808 is outside the migration heights 5 to 100"},
		{name: "largest uint64", height: math.MaxUint64, wantError: "chunk height 18446744073709551615 is outside the migration heights 5 to 100"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			chain := newReceivingChain(genesisStart, genesisEnd)
			require.EqualError(t, chain.resolve(t, onlyChunk(testCase.height, 0)), testCase.wantError)
			require.Empty(t, chain.changesets)
		})
	}
}

func TestNegativeMigrationHeightsRefuseEveryChunk(t *testing.T) {
	for _, testCase := range []struct {
		name       string
		start, end int64
		height     uint64
		wantError  string
	}{
		{name: "start", start: -5, end: 100, height: 7, wantError: "chunk height 7 is outside the migration heights -5 to 100"},
		{name: "end", start: 5, end: -1, height: 7, wantError: "chunk height 7 is outside the migration heights 5 to -1"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			chain := newReceivingChain(testCase.start, testCase.end)
			require.EqualError(t, chain.resolve(t, onlyChunk(testCase.height, 0)), testCase.wantError)
			require.Empty(t, chain.changesets)
		})
	}
}

func TestAppliedHeightIsRefusedAndTheReplayGoesOn(t *testing.T) {
	for _, testCase := range []struct {
		name      string
		chunk     *changesetMigration
		wantError string
	}{
		{name: "applied before", chunk: onlyChunk(7, 6), wantError: "chunk height 7 is not above the last applied height 10"},
		{name: "last applied", chunk: onlyChunk(10, 9), wantError: "chunk height 10 is not above the last applied height 10"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			chain := newReceivingChainAt(10)
			require.EqualError(t, chain.resolve(t, testCase.chunk), testCase.wantError)
			require.Empty(t, chain.changesets)

			require.NoError(t, chain.resolve(t, onlyChunk(11, 10)))
			chain.endBlock(t)
			require.Equal(t, []int64{11}, chain.applied)
		})
	}
}

func TestStartHeightIsNotAppliedTwice(t *testing.T) {
	chain := newReceivingChainAt(10)
	require.EqualError(t, chain.resolve(t, onlyChunk(genesisStart, 0)), "chunk height 5 is not above the last applied height 10")
	chain.endBlock(t)
	require.Empty(t, chain.applied)
	require.Equal(t, int64(10), *chain.lastApplied)
}

func TestChunkNotAboveItsPreviousHeightIsRefused(t *testing.T) {
	for _, testCase := range []struct {
		name           string
		previousHeight uint64
		wantError      string
	}{
		{name: "equal", previousHeight: 11, wantError: "chunk height 11 is not above its previous height 11"},
		{name: "first above int64", previousHeight: firstHeightAboveInt64, wantError: "chunk height 11 is not above its previous height 9223372036854775808"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			chain := newReceivingChainAt(10)
			require.EqualError(t, chain.resolve(t, onlyChunk(11, testCase.previousHeight)), testCase.wantError)
			require.Empty(t, chain.changesets)
		})
	}
}

func TestChunkWithoutMigrationHeightsInTheGenesisIsRefused(t *testing.T) {
	for _, testCase := range []struct {
		name    string
		genesis *config.GenesisConfig
	}{
		{name: "no genesis config", genesis: nil},
		{name: "no heights", genesis: &config.GenesisConfig{}},
		{name: "no start height", genesis: &config.GenesisConfig{Migration: config.MigrationParams{EndHeight: genesisEnd}}},
		{name: "no end height", genesis: &config.GenesisConfig{Migration: config.MigrationParams{StartHeight: genesisStart}}},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			chain := newReceivingChain(genesisStart, genesisEnd)
			chain.genesis = testCase.genesis
			require.EqualError(t, chain.resolve(t, onlyChunk(7, 0)),
				"the genesis sets no migration heights, refusing the chunk at height 7")
			require.Empty(t, chain.changesets)
		})
	}
}

func TestPreviousHeightBelowTheLastAppliedIsRefused(t *testing.T) {
	chain := newReceivingChainAt(10)
	require.EqualError(t, chain.resolve(t, onlyChunk(12, 7)),
		"chunk at height 12 has the previous height 7, which is below the last applied height 10")
	require.Empty(t, chain.changesets)

	require.NoError(t, chain.resolve(t, onlyChunk(11, 10)))
	require.NoError(t, chain.resolve(t, onlyChunk(12, 11)))
	chain.endBlock(t)
	require.Equal(t, []int64{11, 12}, chain.applied)
}

func TestLastChunkIsStoredWhenTheBlockContextHasNoMigration(t *testing.T) {
	chain := newReceivingChainAt(10)
	chain.block.ChainContext.MigrationParams = nil
	require.NoError(t, chain.resolve(t, onlyChunk(genesisEnd, 10)))
	require.Contains(t, chain.changesets, int64(genesisEnd))
}

func TestValidMigrationFinishes(t *testing.T) {
	for _, testCase := range []struct {
		name        string
		chunks      []*changesetMigration
		wantApplied []int64
	}{
		{
			name: "from the start height",
			chunks: []*changesetMigration{
				onlyChunk(genesisStart, 0),
				{Height: 8, PreviousBlock: genesisStart, ChunkIdx: 0, TotalChunks: 2},
				{Height: 8, PreviousBlock: genesisStart, ChunkIdx: 1, TotalChunks: 2},
				onlyChunk(genesisEnd, 8),
			},
			wantApplied: []int64{genesisStart, 8, genesisEnd},
		},
		{
			name:        "first changeset above the start height",
			chunks:      []*changesetMigration{onlyChunk(7, 0), onlyChunk(genesisEnd, 7)},
			wantApplied: []int64{7, genesisEnd},
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			chain := newReceivingChain(genesisStart, genesisEnd)
			for _, chunk := range testCase.chunks {
				require.NoError(t, chain.resolve(t, chunk))
				chain.endBlock(t)
			}
			require.Equal(t, testCase.wantApplied, chain.applied)
			require.Nil(t, chain.block.ChainContext.MigrationParams)
			require.Equal(t, types.NoActiveMigration, chain.block.ChainContext.NetworkParameters.MigrationStatus)
		})
	}
}
