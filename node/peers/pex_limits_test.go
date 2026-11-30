package peers

import (
	"context"
	"crypto/rand"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	p2pcrypto "github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	ma "github.com/multiformats/go-multiaddr"
	"github.com/stretchr/testify/require"

	"github.com/trufnetwork/kwil-db/config"
)

// fakePeers returns n peers with valid secp256k1 peer IDs and nAddrs
// addresses each, as a malicious PEX response would carry.
func fakePeers(t *testing.T, n, nAddrs int) []PeerInfo {
	t.Helper()
	peers := make([]PeerInfo, n)
	for i := range peers {
		_, pub, err := p2pcrypto.GenerateSecp256k1Key(rand.Reader)
		require.NoError(t, err)
		id, err := peer.IDFromPublicKey(pub)
		require.NoError(t, err)
		addrs := make([]ma.Multiaddr, nAddrs)
		for j := range addrs {
			addrs[j] = ma.StringCast(fmt.Sprintf("/ip4/10.%d.%d.%d/tcp/6600", i/256%256, i%256, j%256))
		}
		peers[i] = PeerInfo{AddrInfo: AddrInfo{ID: id, Addrs: addrs}}
	}
	return peers
}

// TestCrawlMaliciousPEXResponse is the CO48-97 scenario: a peer answers a PEX
// request with 8000 peers (well under the 1 MB read limit) and one more with
// many addresses. The crawling node must keep at most maxPEXPeers of them, with
// at most maxAddrsPerPeer addresses each.
func TestCrawlMaliciousPEXResponse(t *testing.T) {
	hosts, mn := makeTestHosts(t, 2)
	victim, attacker := hosts[0], hosts[1]

	flood := fakePeers(t, 8000, 1)
	flood[0].Addrs = fakePeers(t, 1, 50)[0].Addrs
	attacker.SetStreamHandler(ProtocolIDDiscover, func(s network.Stream) {
		defer s.Close()
		_ = writePeers(s, "", flood)
	})

	pm, err := NewPeerMan(&Config{
		PEX:      true,
		AddrBook: filepath.Join(t.TempDir(), "addrbook.json"),
		Host:     victim,
	})
	require.NoError(t, err)
	defer func() { require.NoError(t, pm.Close()) }()

	linkPeers(t, mn, victim.ID(), attacker.ID())

	got, err := pm.RequestPeers(context.Background(), attacker.ID())
	require.NoError(t, err)
	require.Len(t, got, maxPEXPeers)
	require.Len(t, got[0].Addrs, maxAddrsPerPeer)

	ctx, cancel := context.WithCancel(context.Background())
	pm.crawlPeer(ctx, attacker.ID())
	cancel() // stop the crawls it started to the (unreachable) fake peers

	var stored int
	for _, p := range victim.Peerstore().PeersWithAddrs() {
		if p == victim.ID() || p == attacker.ID() {
			continue
		}
		stored++
		require.LessOrEqual(t, len(victim.Peerstore().Addrs(p)), maxAddrsPerPeer)
	}
	require.Equal(t, maxPEXPeers, stored)
}

func newLimitsTestPeerMan(t *testing.T, cg *WhitelistGater) *PeerMan {
	t.Helper()
	hosts, _ := makeTestHosts(t, 1)
	pm, err := NewPeerMan(&Config{
		PEX:             true,
		AddrBook:        filepath.Join(t.TempDir(), "addrbook.json"),
		Host:            hosts[0],
		ConnGater:       cg,
		BlacklistConfig: config.BlacklistConfig{Enable: true},
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, pm.Close()) })
	return pm
}

func TestAddPeerAddrsPeerstoreCap(t *testing.T) {
	pm := newLimitsTestPeerMan(t, nil)

	room := maxDiscoveredPeers - len(pm.ps.PeersWithAddrs()) // the host itself is in there
	peers := fakePeers(t, room+1, 1)
	for _, p := range peers[:room] {
		require.True(t, pm.addPeerAddrs(peer.AddrInfo(p.AddrInfo)))
	}
	require.Len(t, pm.ps.PeersWithAddrs(), maxDiscoveredPeers)

	// A new discovered peer is skipped once the peerstore is full...
	extra := peer.AddrInfo(peers[room].AddrInfo)
	require.False(t, pm.addPeerAddrs(extra))
	require.Empty(t, pm.ps.Addrs(extra.ID))

	// ...but a known peer can still get a new address,
	known := peer.AddrInfo(peers[0].AddrInfo)
	known.Addrs = []ma.Multiaddr{ma.StringCast("/ip4/192.0.2.1/tcp/6600")}
	require.True(t, pm.addPeerAddrs(known))

	// and peers from the address book or admin commands are not capped.
	require.True(t, pm.addPeer(PeerInfo{AddrInfo: AddrInfo(extra)}, time.Hour))
}

func TestAddPeerAddrsPerPeerAddrCap(t *testing.T) {
	pm := newLimitsTestPeerMan(t, nil)

	p := peer.AddrInfo(fakePeers(t, 1, 50)[0].AddrInfo)
	require.True(t, pm.addPeerAddrs(p))
	require.Len(t, pm.ps.Addrs(p.ID), maxAddrsPerPeer)

	// No room left for more addresses of this peer.
	more := peer.AddrInfo{ID: p.ID, Addrs: []ma.Multiaddr{ma.StringCast("/ip4/192.0.2.1/tcp/6600")}}
	require.False(t, pm.addPeerAddrs(more))
	require.Len(t, pm.ps.Addrs(p.ID), maxAddrsPerPeer)
}

func TestAddPeerAddrsGater(t *testing.T) {
	peers := fakePeers(t, 2, 1)
	allowed, other := peer.AddrInfo(peers[0].AddrInfo), peer.AddrInfo(peers[1].AddrInfo)

	t.Run("private mode stores only whitelisted peers", func(t *testing.T) {
		cg := NewWhitelistGater([]peer.ID{allowed.ID})
		t.Cleanup(func() { cg.Close() })
		pm := newLimitsTestPeerMan(t, cg)

		require.True(t, pm.addPeerAddrs(allowed))
		require.False(t, pm.addPeerAddrs(other))
		require.Empty(t, pm.ps.Addrs(other.ID))
	})

	t.Run("blacklist-only mode stores any peer that is not blacklisted", func(t *testing.T) {
		cg := NewWhitelistGater(nil, WithWhitelistEnforcement(false))
		t.Cleanup(func() { cg.Close() })
		pm := newLimitsTestPeerMan(t, cg)
		cg.SetPeerMan(pm)

		require.True(t, pm.addPeerAddrs(allowed))
		pm.BlacklistPeer(other.ID, "test", 0)
		require.False(t, pm.addPeerAddrs(other))
	})
}

func TestAddPeerAddrsExplicitPeersExempt(t *testing.T) {
	cg := NewWhitelistGater(nil, WithWhitelistEnforcement(false)) // blacklist-only
	t.Cleanup(func() { cg.Close() })
	pm := newLimitsTestPeerMan(t, cg)
	cg.SetPeerMan(pm)

	room := maxDiscoveredPeers - len(pm.ps.PeersWithAddrs())
	peers := fakePeers(t, room+3, 1)
	for _, p := range peers[:room] {
		require.True(t, pm.addPeerAddrs(peer.AddrInfo(p.AddrInfo)))
	}

	ordinary := peer.AddrInfo(peers[room].AddrInfo)
	persistent := peer.AddrInfo(peers[room+1].AddrInfo)
	whitelisted := peer.AddrInfo(peers[room+2].AddrInfo)
	pm.AllowPersistent(persistent.ID)
	pm.Allow(whitelisted.ID)

	require.False(t, pm.addPeerAddrs(ordinary))
	require.True(t, pm.addPeerAddrs(persistent))
	require.True(t, pm.addPeerAddrs(whitelisted))

	// The blacklist still applies to explicit peers.
	blacklisted := peer.AddrInfo(fakePeers(t, 1, 1)[0].AddrInfo)
	pm.Allow(blacklisted.ID)
	pm.BlacklistPeer(blacklisted.ID, "test", 0)
	require.False(t, pm.addPeerAddrs(blacklisted))
}

// Discovery adds peers from several goroutines; the cap must hold anyway.
func TestAddPeerAddrsConcurrentCap(t *testing.T) {
	pm := newLimitsTestPeerMan(t, nil)

	peers := fakePeers(t, maxDiscoveredPeers+200, 1)
	var wg sync.WaitGroup
	for w := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := w; i < len(peers); i += 8 {
				pm.addPeerAddrs(peer.AddrInfo(peers[i].AddrInfo))
			}
		}()
	}
	wg.Wait()
	require.Len(t, pm.ps.PeersWithAddrs(), maxDiscoveredPeers)
}

// Above the connection target, a disconnected peer is reconnected right away
// only if it was added explicitly, so peers trimmed by the connection manager
// don't come straight back.
func TestDisconnectedReconnectAboveTarget(t *testing.T) {
	const chainID = "test-chain"
	hosts, mn := makeTestHosts(t, 4)
	h0 := hosts[0]
	for _, h := range hosts[1:] {
		// Peerman drops peers that don't announce the chain protocol.
		h.SetStreamHandler(ProtocolIDPrefixChainID+chainID, func(s network.Stream) { s.Close() })
	}

	pm, err := NewPeerMan(&Config{
		PEX:               true,
		AddrBook:          filepath.Join(t.TempDir(), "addrbook.json"),
		Host:              h0,
		ChainID:           chainID,
		TargetConnections: 1,
	})
	require.NoError(t, err)
	defer func() { require.NoError(t, pm.Close()) }()
	h0.Network().Notify(pm)

	ordinary, persistent, other := hosts[1].ID(), hosts[2].ID(), hosts[3].ID()
	for _, h := range hosts[1:] {
		pm.addPeer(PeerInfo{AddrInfo: AddrInfo{ID: h.ID(), Addrs: h.Addrs()}}, time.Hour)
		linkPeers(t, mn, h0.ID(), h.ID())
	}
	pm.AllowPersistent(persistent)

	// With `other` still connected the node stays at its target of 1.
	require.NoError(t, h0.Network().ClosePeer(ordinary))
	require.NoError(t, h0.Network().ClosePeer(persistent))

	require.Eventually(t, func() bool {
		return h0.Network().Connectedness(persistent) == network.Connected
	}, 10*time.Second, 100*time.Millisecond, "persistent peer not reconnected")
	require.Equal(t, network.Connected, h0.Network().Connectedness(other))
	require.NotEqual(t, network.Connected, h0.Network().Connectedness(ordinary))
}
