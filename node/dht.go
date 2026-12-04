package node

import (
	"context"

	dht "github.com/libp2p/go-libp2p-kad-dht"
	"github.com/libp2p/go-libp2p/core/discovery"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/peer"
	drouting "github.com/libp2p/go-libp2p/p2p/discovery/routing"
	"github.com/libp2p/go-libp2p/p2p/discovery/util"
	"github.com/multiformats/go-multiaddr"
)

const (
	// maxDHTAddrsPerPeer is the most addresses kept for a peer from a DHT
	// lookup answer or provider record, as PEX keeps for a peer.
	maxDHTAddrsPerPeer = 8
	// maxSnapshotProviders is the most snapshot providers one discovery round
	// uses. State sync stores the addresses of each and asks it for its
	// catalog. It's the default of libp2p's RoutingDiscovery, set here so the
	// bound doesn't depend on that default.
	maxSnapshotProviders = 100
)

// This file has some building blocks for DHT that can be used for both content
// routing and peer discovery.
//
// One tentative approach for snapshots is:
//  1. discover snapshot providers (peer discover)
//  2. retrieve their snapshot catalogs (ProtocolIDSnapshotCatalog), which describe their provided snapshots (height, hash, chunk count)
//  3. aggregate the catalogs and pick the best snapshot
//  4. begin retrieving the chunks (ProtocolIDSnapshotChunk)
//
// Higher level logic will be needed for the aggregation, and fallback to
// next-best snapshots in the event that restore of the current best fails.

// makeDHT creates and bootstraps the DHT. If isKnown is not nil, lookups query
// only the peers for which it returns true. A remote node's lookup answer can
// list any number of peers at any addresses. The DHT stores the addresses of
// every peer it queries in the shared peerstore and dials them.
func makeDHT(ctx context.Context, h host.Host, peers []peer.AddrInfo, mode dht.ModeOpt, pex bool,
	isKnown func(peer.ID) bool) (*dht.IpfsDHT, error) {
	// Create a DHT
	opts := []dht.Option{
		dht.BootstrapPeers(peers...),
		dht.Mode(mode),
		dht.AddressFilter(func(addrs []multiaddr.Multiaddr) []multiaddr.Multiaddr {
			return addrs[:min(len(addrs), maxDHTAddrsPerPeer)]
		}),
	}
	if isKnown != nil {
		opts = append(opts, dht.QueryFilter(func(_ any, ai peer.AddrInfo) bool {
			return isKnown(ai.ID)
		}))
	}
	if !pex {
		opts = append(opts, dht.DisableAutoRefresh()) // just use connected peers
	}
	kadDHT, err := dht.New(ctx, h, opts...)
	if err != nil {
		return nil, err
	}

	// Bootstrap DHT
	err = kadDHT.Bootstrap(ctx)
	if err != nil {
		kadDHT.Close()
		return nil, err
	}

	return kadDHT, nil
}

func makeDiscovery(kad *dht.IpfsDHT) discovery.Discovery { //nolint
	return drouting.NewRoutingDiscovery(kad)
}

func advertise(ctx context.Context, namespace string, a discovery.Advertiser) {
	util.Advertise(ctx, a, namespace)
}

func discoverProviders(ctx context.Context, namespace string, d discovery.Discoverer) ([]peer.AddrInfo, error) {
	peerChan, err := d.FindPeers(ctx, namespace, discovery.Limit(maxSnapshotProviders))
	if err != nil {
		return nil, err
	}
	var peers []peer.AddrInfo
	for p := range peerChan {
		// The DHT caps only the copy it stores. A provider record from a remote
		// answer comes through with every address it lists, and state sync
		// stores these permanently.
		p.Addrs = p.Addrs[:min(len(p.Addrs), maxDHTAddrsPerPeer)]
		peers = append(peers, p)
	}
	return peers, nil
}
