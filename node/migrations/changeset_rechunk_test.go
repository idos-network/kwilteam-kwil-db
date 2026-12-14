package migrations

import (
	"bytes"
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/trufnetwork/kwil-db/core/log"
)

type chunkEventStore struct {
	data   map[string][]byte
	events []changesetMigration
}

func (s *chunkEventStore) Get(_ context.Context, key []byte) ([]byte, error) {
	return s.data[string(key)], nil
}
func (s *chunkEventStore) Set(_ context.Context, key, value []byte) error {
	s.data[string(key)] = value
	return nil
}
func (s *chunkEventStore) Delete(_ context.Context, key []byte) error {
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
	s.events = append(s.events, event)
	return nil
}

func TestChangesetRechunk(t *testing.T) {
	const mib = 1 << 20
	ctx := context.Background()
	for _, size := range []int{2 * mib, mib, mib / 2, 4 * mib} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			store := &chunkEventStore{data: make(map[string][]byte)}
			listener := migrationListener{config: &MigrationConfig{EndHeight: 10}, eventStore: store, changesetSize: int64(size), logger: log.DiscardLogger}
			var input, output bytes.Buffer
			for i := range 3 {
				chunk := bytes.Repeat([]byte{byte(i + 1)}, mib)
				input.Write(chunk)
				require.NoError(t, setChangesetChunk(ctx, store, 9, uint64(i), chunk))
			}
			require.NoError(t, listener.addChangesetEvent(ctx, 9, 3, int64(input.Len())))
			require.Len(t, store.events, (input.Len()+size-1)/size)
			for i, e := range store.events {
				require.Equal(t, uint64(9), e.Height)
				require.Equal(t, uint64(i), e.ChunkIdx)
				require.Equal(t, uint64(len(store.events)), e.TotalChunks)
				require.Len(t, e.Changeset, min(size, input.Len()-output.Len()))
				output.Write(e.Changeset)
			}
			require.True(t, bytes.Equal(input.Bytes(), output.Bytes()), "reassembled bytes differ")
			require.Len(t, store.data, 1)
			height, err := getLastChangesetBlockHeight(ctx, store)
			require.NoError(t, err)
			require.Equal(t, uint64(9), height)
		})
	}
}

func TestChunkReaderDrainsRemainder(t *testing.T) {
	ctx := context.Background()
	store := &chunkEventStore{data: make(map[string][]byte)}
	require.NoError(t, setChangesetChunk(ctx, store, 9, 0, []byte("end")))
	r := newChunkReader(9, 1)
	for _, want := range []string{"end", "", ""} {
		got, err := r.Read(ctx, store, 4)
		require.NoError(t, err)
		require.Equal(t, want, string(got))
	}
}
