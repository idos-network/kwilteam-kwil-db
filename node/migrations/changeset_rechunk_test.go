package migrations

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/trufnetwork/kwil-db/config"
	"github.com/trufnetwork/kwil-db/core/client"
	clientType "github.com/trufnetwork/kwil-db/core/client/types"
	"github.com/trufnetwork/kwil-db/core/log"
	"github.com/trufnetwork/kwil-db/core/types"
)

const testHeight = 9

var defaultEventSize = config.DefaultGenesisConfig().MaxBlockSize / 3

type chunkEventStore struct {
	mu     sync.Mutex
	data   map[string][]byte
	events []changesetMigration
}

func (s *chunkEventStore) Get(_ context.Context, key []byte) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.data[string(key)], nil
}
func (s *chunkEventStore) Set(_ context.Context, key, value []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data[string(key)] = value
	return nil
}
func (s *chunkEventStore) Delete(_ context.Context, key []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.data[string(key)]; !ok {
		return fmt.Errorf("unexpected delete %q", key)
	}
	delete(s.data, string(key))
	return nil
}
func (s *chunkEventStore) Broadcast(_ context.Context, _ string, data []byte) error {
	var event changesetMigration
	if err := event.UnmarshalBinary(data); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, event)
	return nil
}

type oldChain struct {
	client.RPCClient
	chunks     [][]byte
	chunkSizes []int64
}

func (c *oldChain) Health(context.Context) (*types.Health, error) {
	return &types.Health{Healthy: true}, nil
}
func (c *oldChain) ChangesetMetadata(context.Context, int64) (int64, []int64, error) {
	return int64(len(c.chunks)), c.chunkSizes, nil
}
func (c *oldChain) LoadChangeset(_ context.Context, _, chunkIdx int64) ([]byte, error) {
	return c.chunks[chunkIdx], nil
}

func testChangeset(size int) (changeset []byte, chunks [][]byte, chunkSizes []int64) {
	changeset = make([]byte, size)
	for i := range changeset {
		// The prime makes every chunk different, so a lost, moved or doubled one shows.
		changeset[i] = byte(i % 251)
	}
	for chunk := range slices.Chunk(changeset, MaxChunkSize) {
		chunks = append(chunks, chunk)
		chunkSizes = append(chunkSizes, int64(len(chunk)))
	}
	return changeset, chunks, chunkSizes
}

func newTestListener(t *testing.T, chain *oldChain, eventSize int64) (*migrationListener, *chunkEventStore) {
	oldChainClient, err := client.WrapClient(context.Background(), chain, &clientType.Options{Silence: true})
	require.NoError(t, err)
	store := &chunkEventStore{data: make(map[string][]byte)}
	return &migrationListener{
		config:        &MigrationConfig{StartHeight: testHeight, EndHeight: testHeight},
		client:        oldChainClient,
		currentHeight: testHeight,
		eventStore:    store,
		changesetSize: eventSize,
		logger:        log.DiscardLogger,
	}, store
}

func requireChangesetSentOnce(t *testing.T, store *chunkEventStore, changeset []byte, eventSize int) {
	t.Helper()
	var sent []byte
	for i, event := range store.events {
		require.Equal(t, uint64(testHeight), event.Height)
		require.Equal(t, uint64(i), event.ChunkIdx)
		require.Equal(t, uint64(len(store.events)), event.TotalChunks)
		if i < len(store.events)-1 {
			require.Equal(t, eventSize, len(event.Changeset))
		}
		sent = append(sent, event.Changeset...)
	}
	require.Equal(t, len(changeset), len(sent))
	require.True(t, bytes.Equal(changeset, sent), "sent bytes differ from the changeset")
}

func requireNoStoredChunks(t *testing.T, store *chunkEventStore) {
	t.Helper()
	for key := range store.data {
		require.NotContains(t, key, string(chunkKey))
	}
}

func TestChangesetRechunk(t *testing.T) {
	ctx := context.Background()
	for _, changesetSize := range []int{3_000_000, 2_500_000} {
		for _, eventSize := range []int64{defaultEventSize, 1_000_000, 500_000, 4_194_304} {
			t.Run(fmt.Sprintf("%d bytes in events of %d", changesetSize, eventSize), func(t *testing.T) {
				listener, store := newTestListener(t, &oldChain{}, eventSize)
				changeset, chunks, _ := testChangeset(changesetSize)
				for i, chunk := range chunks {
					require.NoError(t, setChangesetChunk(ctx, store, testHeight, uint64(i), chunk))
				}

				err := listener.addChangesetEvent(ctx, testHeight, int64(len(chunks)), int64(changesetSize))
				require.NoError(t, err)

				requireChangesetSentOnce(t, store, changeset, int(eventSize))
				requireNoStoredChunks(t, store)
				height, err := getLastChangesetBlockHeight(ctx, store)
				require.NoError(t, err)
				require.Equal(t, uint64(testHeight), height)
			})
		}
	}
}

func TestChunkReaderDrainsRemainder(t *testing.T) {
	const (
		chunkIdx     = 0
		storedChunks = 1
		bytesAsked   = 4
	)
	ctx := context.Background()
	store := &chunkEventStore{data: make(map[string][]byte)}
	require.NoError(t, setChangesetChunk(ctx, store, testHeight, chunkIdx, []byte("end")))
	reader := newChunkReader(testHeight, storedChunks)
	for _, want := range []string{"end", "", ""} {
		got, err := reader.Read(ctx, store, bytesAsked)
		require.NoError(t, err)
		require.Equal(t, want, string(got))
	}
}

func TestRetrieveChangesets(t *testing.T) {
	for name, storedChunks := range map[string]int{
		"nothing stored":              0,
		"restart with a stored chunk": 1,
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			changeset, chunks, chunkSizes := testChangeset(3_000_000)
			listener, store := newTestListener(t, &oldChain{chunks: chunks, chunkSizes: chunkSizes}, defaultEventSize)
			for i, chunk := range chunks[:storedChunks] {
				require.NoError(t, setChangesetChunk(ctx, store, testHeight, uint64(i), chunk))
			}

			require.NoError(t, listener.retrieveChangesets(ctx))

			requireChangesetSentOnce(t, store, changeset, int(defaultEventSize))
			requireNoStoredChunks(t, store)
			height, err := getLastStoredHeight(ctx, store)
			require.NoError(t, err)
			require.Equal(t, uint64(testHeight), height)
		})
	}
}

func TestChunkCountMustMatchSizes(t *testing.T) {
	_, chunks, chunkSizes := testChangeset(2_000_000)
	listener, store := newTestListener(t, &oldChain{chunks: chunks, chunkSizes: chunkSizes[:1]}, defaultEventSize)

	require.Error(t, listener.retrieveChangesets(context.Background()))
	require.Empty(t, store.events)
}

func TestMissingStoredChunk(t *testing.T) {
	ctx := context.Background()
	listener, store := newTestListener(t, &oldChain{}, defaultEventSize)
	changeset, chunks, _ := testChangeset(5_000_000)
	const missingChunk = 1
	for i, chunk := range chunks {
		if i != missingChunk {
			require.NoError(t, setChangesetChunk(ctx, store, testHeight, uint64(i), chunk))
		}
	}

	err := listener.addChangesetEvent(ctx, testHeight, int64(len(chunks)), int64(len(changeset)))

	require.ErrorContains(t, err, "height 9")
	require.ErrorContains(t, err, "chunk 1")
	require.Empty(t, store.events)
	require.Len(t, store.data, len(chunks)-1)
	require.NotContains(t, store.data, string(lastChangesetKey))
}

func TestEventLogHasSizeNotData(t *testing.T) {
	const (
		prevHeight  = 0
		totalChunks = 1
		chunkIdx    = 0
		rowData     = "private row"
	)
	listener, _ := newTestListener(t, &oldChain{}, defaultEventSize)
	var logged bytes.Buffer
	listener.logger = log.New(log.WithWriter(&logged))

	require.NoError(t, listener.addEvent(testHeight, prevHeight, totalChunks, chunkIdx, []byte(rowData)))

	require.Contains(t, logged.String(), fmt.Sprintf("size=%d ", len(rowData)))
	require.NotContains(t, logged.String(), rowData)
}
