package node

import (
	"context"
	"crypto/rand"
	"fmt"
	"testing"
	"time"

	dht "github.com/libp2p/go-libp2p-kad-dht"
	"github.com/libp2p/go-libp2p-kad-dht/amino"
	pb "github.com/libp2p/go-libp2p-kad-dht/pb"
	p2pcrypto "github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	mock "github.com/libp2p/go-libp2p/p2p/net/mock"
	"github.com/libp2p/go-msgio/pbio"
	ma "github.com/multiformats/go-multiaddr"
	"github.com/stretchr/testify/require"

	"github.com/trufnetwork/kwil-db/core/crypto"
)

func fakeAddrInfos(t *testing.T, n, nAddrs int) []peer.AddrInfo {
	t.Helper()
	infos := make([]peer.AddrInfo, n)
	for i := range infos {
		_, pub, err := p2pcrypto.GenerateEd25519Key(rand.Reader)
		require.NoError(t, err)
		id, err := peer.IDFromPublicKey(pub)
		require.NoError(t, err)
		addrs := make([]ma.Multiaddr, nAddrs)
		for j := range addrs {
			addrs[j] = ma.StringCast(fmt.Sprintf("/ip4/10.%d.%d.%d/tcp/6600", i/256%256, i%256, j%256))
		}
		infos[i] = peer.AddrInfo{ID: id, Addrs: addrs}
	}
	return infos
}

// floodDHT makes h answer every DHT request the way a malicious node would:
// with all of flood as closer peers, and as providers of any key.
func floodDHT(h host.Host, flood []peer.AddrInfo) {
	h.SetStreamHandler(amino.ProtocolID, func(s network.Stream) {
		defer s.Close()
		r := pbio.NewDelimitedReader(s, network.MessageSizeMax)
		w := pbio.NewDelimitedWriter(s)
		for {
			var req pb.Message
			if err := r.ReadMsg(&req); err != nil {
				return
			}
			resp := pb.NewMessage(req.GetType(), req.GetKey(), 0)
			resp.CloserPeers = pb.RawPeerInfosToPBPeers(flood)
			if req.GetType() == pb.Message_GET_PROVIDERS {
				resp.ProviderPeers = pb.RawPeerInfosToPBPeers(flood)
			}
			if err := w.WriteMsg(resp); err != nil {
				return
			}
		}
	})
}

// newFloodedDHT returns a DHT on a new host that is connected to a host
// answering every request with flood, and has it in its routing table.
func newFloodedDHT(t *testing.T, flood []peer.AddrInfo, isKnown func(attacker, p peer.ID) bool) (host.Host, *dht.IpfsDHT) {
	t.Helper()
	mn := mock.New()
	t.Cleanup(func() { mn.Close() })
	_, victim := newTestHost(t, mn, crypto.KeyTypeSecp256k1)
	_, attacker := newTestHost(t, mn, crypto.KeyTypeSecp256k1)
	floodDHT(attacker, flood)

	var known func(peer.ID) bool
	if isKnown != nil {
		known = func(p peer.ID) bool { return isKnown(attacker.ID(), p) }
	}
	kad, err := makeDHT(context.Background(), victim, nil, dht.ModeServer, true, known)
	require.NoError(t, err)
	t.Cleanup(func() { kad.Close() })

	require.NoError(t, mn.LinkAll())
	_, err = mn.ConnectPeers(victim.ID(), attacker.ID())
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		return kad.RoutingTable().Find(attacker.ID()) != ""
	}, 10*time.Second, 50*time.Millisecond, "attacker not in the routing table")
	return victim, kad
}

// storedFlood returns how many flood peers have addresses in h's peerstore,
// and checks that none has more than maxDHTAddrsPerPeer.
func storedFlood(t *testing.T, h host.Host, flood []peer.AddrInfo) int {
	t.Helper()
	var stored int
	for _, p := range flood {
		addrs := h.Peerstore().Addrs(p.ID)
		require.LessOrEqual(t, len(addrs), maxDHTAddrsPerPeer)
		if len(addrs) > 0 {
			stored++
		}
	}
	return stored
}

// In TestDHTLookupStoresOnlyKnownPeers a connected node answers DHT lookups
// with thousands of peers at attacker-chosen addresses. The DHT must not store
// or query them unless PeerMan knows them.
func TestDHTLookupStoresOnlyKnownPeers(t *testing.T) {
	flood := fakeAddrInfos(t, 2000, 3*maxDHTAddrsPerPeer)

	t.Run("without a filter the answer lands in the peerstore", func(t *testing.T) {
		victim, kad := newFloodedDHT(t, flood, nil)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = kad.GetClosestPeers(ctx, "lookup key")
		require.NotZero(t, storedFlood(t, victim, flood))
	})

	t.Run("known peers only", func(t *testing.T) {
		victim, kad := newFloodedDHT(t, flood, func(attacker, p peer.ID) bool { return p == attacker })
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = kad.GetClosestPeers(ctx, "lookup key")
		require.Zero(t, storedFlood(t, victim, flood))
	})
}

// Provider answers bypass the query filter. State sync uses at most
// maxSnapshotProviders of them, with at most maxDHTAddrsPerPeer addresses
// each, since it stores them permanently.
func TestDiscoverProvidersLimit(t *testing.T) {
	flood := fakeAddrInfos(t, 3*maxSnapshotProviders, 3*maxDHTAddrsPerPeer)
	victim, kad := newFloodedDHT(t, flood, func(attacker, p peer.ID) bool { return p == attacker })

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	providers, err := discoverProviders(ctx, snapshotCatalogNS, makeDiscovery(kad))
	require.NoError(t, err)
	require.Len(t, providers, maxSnapshotProviders)
	for _, p := range providers {
		require.Len(t, p.Addrs, maxDHTAddrsPerPeer)
	}

	// The DHT also stores the providers in the peerstore, for a short time and
	// with capped addresses. Peer management doesn't admit them.
	require.NotZero(t, storedFlood(t, victim, flood))
}
