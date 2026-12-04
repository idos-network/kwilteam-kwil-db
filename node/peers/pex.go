package peers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/protocol"
)

const (
	ProtocolIDDiscover protocol.ID = "/kwil/discovery/1.0.0" // the PEX protocol that all peers support, and is the only real protocol that crawlers support other than the dummy ProtocolIDCrawler
	ProtocolIDCrawler  protocol.ID = "/kwil/crawler/1.0.0"   // dummy to identify a crawler that should not stay connected

	ProtocolIDPrefixChainID protocol.ID = "/kwil/chain/1.0.0/"
)

// Limits on what PEX accepts from a remote peer. A peer list is untrusted
// input: without these, one response of under 1 MB could put thousands of
// attacker-chosen peer IDs and addresses in the peerstore (CO48-97).
const (
	// maxPEXPeers is the most peers a PEX response may carry. A node sends at
	// most this many of its connected peers, and a receiver ignores the rest.
	maxPEXPeers = 200
	// maxAddrsPerPeer is the most addresses kept for one discovered peer.
	maxAddrsPerPeer = 8
	// maxDiscoveredPeers is the number of admitted peers with addresses above
	// which no new discovered peer is added, and the number of discovered
	// peers loaded from the address book. Persistent and whitelisted peers are
	// added regardless. Peers that the DHT put in the peerstore don't count
	// (CO48-97b).
	maxDiscoveredPeers = 1000
)

// DiscoveryStreamHandler sends a list of peer addresses on the stream. This
// implements the receiving side of ProtocolIDDiscover.
func (pm *PeerMan) DiscoveryStreamHandler(s network.Stream) {
	defer s.Close()

	pid := s.Conn().RemotePeer()
	if pm.seedMode { // in seed mode hang up after serving the peer list
		defer func() {
			pm.log.Debugf("Hanging up after serving peers to %v", pid)
			pm.h.Network().ClosePeer(pid)
		}()
	}

	peers := pm.ConnectedPeers()
	// peers = slices.DeleteFunc(peers, func(p PeerInfo) bool {
	// 	return p.ID == pid
	// })
	if len(peers) > maxPEXPeers { // send a random subset that receivers accept
		rng.Shuffle(len(peers), func(i, j int) {
			peers[i], peers[j] = peers[j], peers[i]
		})
		peers = peers[:maxPEXPeers]
	}

	s.SetWriteDeadline(time.Now().Add(4 * time.Second))
	if err := writePeers(s, pm.chainID, peers); err != nil {
		pm.log.Warn("failed to send peer list to peer", "error", err)
		return
	}

	pm.log.Debug("sent peer list to remote peer", "num_peers", len(peers),
		"to_peer", pid)
}

type peersMsg struct {
	ChainID string     `json:"chain_id"`
	Peers   []PeerInfo `json:"peers"`
}

func writePeers(s io.WriteCloser, chainID string, peers []PeerInfo) error {
	resp := peersMsg{
		ChainID: chainID,
		Peers:   peers,
	}
	encoder := json.NewEncoder(s)
	if err := encoder.Encode(resp); err != nil {
		return fmt.Errorf("failed to encode peers: %w", err)
	}
	return nil
}

// RequestPeers initiates the ProtocolIDDiscover stream.
func (pm *PeerMan) RequestPeers(ctx context.Context, peerID peer.ID) ([]PeerInfo, error) {
	if peerID == pm.h.ID() {
		return nil, nil
	}

	pm.log.Debug("Requesting peers", "from", peerID.String())

	stream, err := pm.h.NewStream(ctx, peerID, ProtocolIDDiscover)
	if err != nil {
		return nil, fmt.Errorf("failed to open stream: %w", CompressDialError(err))
	}
	defer stream.Close()

	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(5 * time.Second)
	}

	stream.SetDeadline(deadline)

	chainID, peers, err := recvPeersProto(stream)
	if err != nil {
		return nil, err
	}

	if chainID != pm.chainID {
		return nil, fmt.Errorf("peer %v is on chain %v, expected %v", peerID, chainID, pm.chainID)
	}

	if len(peers) > maxPEXPeers {
		pm.log.Warnf("Peer %v sent %d peers, using the first %d", peerIDStringer(peerID), len(peers), maxPEXPeers)
		peers = peers[:maxPEXPeers]
	}

	// Ensure that each received peer ID is an "identity" multihash that encodes
	// a supported public key.
	var okPeers []PeerInfo
	var invalid int
	for _, peer := range peers {
		pk, _ := pubKeyFromPeerID(peer.ID)
		if pk == nil {
			invalid++
			continue
		}
		if len(peer.Addrs) > maxAddrsPerPeer {
			peer.Addrs = peer.Addrs[:maxAddrsPerPeer]
		}
		okPeers = append(okPeers, peer)
	}
	if invalid > 0 {
		pm.log.Warnf("Peer %v sent %d invalid peer IDs", peerIDStringer(peerID), invalid)
	}

	return okPeers, nil
}

// recvPeersProto reads a list of peer addresses from the stream.
// This implements the initiating side of ProtocolIDDiscover.
func recvPeersProto(stream io.Reader) (string, []PeerInfo, error) {
	stream = io.LimitReader(stream, 1_000_000)
	var resp peersMsg
	decoder := json.NewDecoder(stream)
	if err := decoder.Decode(&resp); err != nil {
		return "", nil, fmt.Errorf("failed to read and decode peers: %w", err)
	}
	return resp.ChainID, resp.Peers, nil
}
