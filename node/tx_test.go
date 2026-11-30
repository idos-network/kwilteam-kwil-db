package node

import (
	"os"
	"sync"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/network"

	"github.com/trufnetwork/kwil-db/config"
	"github.com/trufnetwork/kwil-db/core/log"
	ktypes "github.com/trufnetwork/kwil-db/core/types"
	"github.com/trufnetwork/kwil-db/node/mempool"
	"github.com/trufnetwork/kwil-db/node/store/memstore"
)

// stallStream is a network.Stream whose Read and Write block like a peer that
// never sends or never reads, until the deadline set on them has passed. With
// no deadline they block until the stream is closed.
type stallStream struct {
	network.Stream // nil; only the methods below are used

	req []byte // returned by Read before it starts to stall

	mtx           sync.Mutex
	readDeadline  time.Time
	writeDeadline time.Time
	closed        chan struct{}
	closeOnce     sync.Once
}

func newStallStream(req []byte) *stallStream {
	return &stallStream{req: req, closed: make(chan struct{})}
}

func (s *stallStream) block(deadline func() time.Time) error {
	for {
		select {
		case <-s.closed:
			return network.ErrReset
		case <-time.After(10 * time.Millisecond):
		}
		s.mtx.Lock()
		d := deadline()
		s.mtx.Unlock()
		if !d.IsZero() && time.Now().After(d) {
			return os.ErrDeadlineExceeded
		}
	}
}

func (s *stallStream) Read(b []byte) (int, error) {
	s.mtx.Lock()
	if len(s.req) > 0 {
		n := copy(b, s.req)
		s.req = s.req[n:]
		s.mtx.Unlock()
		return n, nil
	}
	s.mtx.Unlock()
	return 0, s.block(func() time.Time { return s.readDeadline })
}

func (s *stallStream) Write([]byte) (int, error) {
	return 0, s.block(func() time.Time { return s.writeDeadline })
}

func (s *stallStream) SetDeadline(t time.Time) error {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	s.readDeadline, s.writeDeadline = t, t
	return nil
}

func (s *stallStream) SetReadDeadline(t time.Time) error {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	s.readDeadline = t
	return nil
}

func (s *stallStream) SetWriteDeadline(t time.Time) error {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	s.writeDeadline = t
	return nil
}

func (s *stallStream) Close() error {
	s.closeOnce.Do(func() { close(s.closed) })
	return nil
}

func (s *stallStream) Reset() error { return s.Close() }

// txGetStreamHandler must give up on a peer that never sends the request or
// never reads the response, instead of holding the stream and its goroutine.
func TestTxGetStreamHandlerStalledPeer(t *testing.T) {
	origRW := reqRWTimeout
	reqRWTimeout = 100 * time.Millisecond
	t.Cleanup(func() { reqRWTimeout = origRW })

	n := &Node{
		log: log.DiscardLogger,
		mp:  mempool.New(1<<20, 1<<20),
		bki: memstore.NewMemBS(),
		blockSyncCfg: &config.BlockSyncConfig{
			TxGetTimeout: ktypes.Duration(100 * time.Millisecond),
		},
	}

	hash := ktypes.Hash{1}

	tests := []struct {
		name string
		req  []byte
	}{
		{"never sends request", nil},
		{"sends partial request", hash[:5]},
		{"never reads response", hash[:]}, // unknown hash: handler writes noData
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newStallStream(tt.req)
			t.Cleanup(func() { s.Close() })

			done := make(chan struct{})
			go func() {
				n.txGetStreamHandler(s)
				close(done)
			}()

			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("txGetStreamHandler is still blocked on a stalled peer")
			}
		})
	}
}
