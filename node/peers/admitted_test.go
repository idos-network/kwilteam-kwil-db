package peers

import (
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/connmgr"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/peerstore"
	p2pconnmgr "github.com/libp2p/go-libp2p/p2p/net/connmgr"
	"github.com/libp2p/go-libp2p/p2p/protocol/identify"
	ma "github.com/multiformats/go-multiaddr"
	"github.com/stretchr/testify/require"

	"github.com/trufnetwork/kwil-db/config"
)

// TestForeignPeerstoreEntriesIgnored is the CO48-97b scenario: the DHT stores
// the peers of a remote lookup answer in the shared peerstore, past the PEX
// limits. PeerMan must not save them to the address book, offer them for
// dialing, or count them against maxDiscoveredPeers.
func TestForeignPeerstoreEntriesIgnored(t *testing.T) {
	pm := newLimitsTestPeerMan(t, nil)

	foreign := fakePeers(t, 2*maxDiscoveredPeers, 1)
	for _, p := range foreign {
		pm.ps.AddAddrs(p.ID, p.Addrs, peerstore.TempAddrTTL) // as the DHT does
	}

	_, _, disconnected := pm.KnownPeers()
	require.Empty(t, disconnected)

	require.NoError(t, pm.savePeers())
	saved, err := loadPeers(pm.addrBook)
	require.NoError(t, err)
	require.Empty(t, saved)

	// PEX listing a peer at the addresses the DHT stored admits it.
	listed := peer.AddrInfo(foreign[0].AddrInfo)
	require.False(t, pm.addPeerAddrs(listed)) // no new address
	_, _, disconnected = pm.KnownPeers()
	require.Len(t, disconnected, 1)
	require.Equal(t, listed.ID, disconnected[0].ID)

	// The foreign entries don't use up the room for discovered peers.
	room := maxDiscoveredPeers - pm.numAdmittedWithAddrs()
	require.Equal(t, maxDiscoveredPeers-1, room)
	for _, p := range fakePeers(t, room, 1) {
		require.True(t, pm.addPeerAddrs(peer.AddrInfo(p.AddrInfo)))
	}
	require.Equal(t, maxDiscoveredPeers, pm.numAdmittedWithAddrs())

	// Once full, a peer the DHT stored is still new to PEX: it can't get in
	// by being listed with one more address.
	sneaky := peer.AddrInfo{ID: foreign[1].ID, Addrs: []ma.Multiaddr{ma.StringCast("/ip4/192.0.2.1/tcp/6600")}}
	require.False(t, pm.addPeerAddrs(sneaky))
	require.Len(t, pm.ps.Addrs(sneaky.ID), 1) // only the DHT's address
	require.False(t, pm.isAdmitted(sneaky.ID))
}

// An address book written before the fix can hold every peer the DHT stored.
// It's loaded with the PEX limits.
func TestLoadAddrBookLimits(t *testing.T) {
	fakes := fakePeers(t, maxDiscoveredPeers+50, 2*maxAddrsPerPeer)
	book := make([]PersistentPeerInfo, len(fakes))
	for i, p := range fakes {
		nodeID, err := nodeIDFromPeerID(p.ID)
		require.NoError(t, err)
		book[i] = PersistentPeerInfo{NodeID: nodeID, Addrs: p.Addrs}
	}
	last := len(book) - 1
	book[last].Blacklisted = &BlacklistEntry{PeerID: fakes[last].ID, Reason: "test", Timestamp: time.Now(), Permanent: true}

	addrBook := filepath.Join(t.TempDir(), "addrbook.json")
	require.NoError(t, persistPeers(book, addrBook))

	hosts, _ := makeTestHosts(t, 1)
	pm, err := NewPeerMan(&Config{
		PEX:             true,
		AddrBook:        addrBook,
		Host:            hosts[0],
		BlacklistConfig: config.BlacklistConfig{Enable: true},
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, pm.Close()) })

	for _, p := range fakes[:maxDiscoveredPeers] {
		require.Len(t, pm.ps.Addrs(p.ID), maxAddrsPerPeer)
	}
	for _, p := range fakes[maxDiscoveredPeers:last] {
		require.Empty(t, pm.ps.Addrs(p.ID))
	}

	// A blacklisted entry past the limit is kept, so its blacklist is saved
	// again.
	blacklisted, _ := pm.IsBlacklisted(fakes[last].ID)
	require.True(t, blacklisted)
	require.Len(t, pm.ps.Addrs(fakes[last].ID), maxAddrsPerPeer)
	require.NoError(t, pm.savePeers())
	saved, err := loadPeers(addrBook)
	require.NoError(t, err)
	require.Len(t, saved, maxDiscoveredPeers+1)
	require.True(t, slices.ContainsFunc(saved, func(p PersistentPeerInfo) bool { return p.Blacklisted != nil }))
}

// A connected peer can store any number of its own addresses (identify, DHT
// provider records). The address book keeps as many as PEX does.
func TestSavePeersLimitsAddrs(t *testing.T) {
	pm := newLimitsTestPeerMan(t, nil)

	p := fakePeers(t, 1, 3*maxAddrsPerPeer)[0]
	pm.admit(p.ID)
	pm.ps.AddAddrs(p.ID, p.Addrs, time.Hour)

	require.NoError(t, pm.savePeers())
	saved, err := loadPeers(pm.addrBook)
	require.NoError(t, err)
	require.Len(t, saved, 1)
	require.Len(t, saved[0].Addrs, maxAddrsPerPeer)
}

// connMgrHost gives a mocknet host a real connection manager.
type connMgrHost struct {
	host.Host
	cm connmgr.ConnManager
}

func (h connMgrHost) ConnManager() connmgr.ConnManager { return h.cm }

func (h connMgrHost) IDService() identify.IDService { return h.Host.(idService).IDService() }

// Validators and bootnodes are added with Allow. The connection manager must
// not trim their connections.
func TestAllowProtectsFromTrimming(t *testing.T) {
	hosts, _ := makeTestHosts(t, 1)
	cm, err := p2pconnmgr.NewConnManager(1, 2)
	require.NoError(t, err)
	t.Cleanup(func() { cm.Close() })

	pm, err := NewPeerMan(&Config{
		PEX:      true,
		AddrBook: filepath.Join(t.TempDir(), "addrbook.json"),
		Host:     connMgrHost{Host: hosts[0], cm: cm},
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, pm.Close()) })

	p := fakePeers(t, 1, 1)[0].ID
	pm.Allow(p)
	require.True(t, cm.IsProtected(p, allowedPeerTag))
	require.True(t, pm.isAdmitted(p))

	pm.AllowPersistent(p)
	pm.Disallow(p)
	require.False(t, cm.IsProtected(p, ""))
}
