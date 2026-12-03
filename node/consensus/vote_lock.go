package consensus

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"github.com/trufnetwork/kwil-db/core/crypto"
	ktypes "github.com/trufnetwork/kwil-db/core/types"
	"github.com/trufnetwork/kwil-db/node/types"
)

// errVoteLocked is returned when the node already voted for a different block
// at the same height.
var errVoteLocked = errors.New("already voted for a different block at this height")

// voteLock is the block this node voted for at the next height: the block it
// signed an Ack for as a validator, or the block it proposed as the leader. The
// node never signs an Ack for a different block at that height (IDOS-125).
//
// Without it, a validator dropped the block it had voted for whenever the
// leader sent a different proposal with a later timestamp at the same height,
// and voted again. A leader that equivocates could then collect Acks for two
// blocks and build a commit certificate for each.
//
// The record is written and synced to disk before the Ack is sent, so a restart
// does not forget it. It binds one height on one parent block, so a record from
// another chain history does not apply. The parent of a network's first block
// is the zero hash on every network, so `kwild setup reset --all` deletes the
// record with the chain data. It is released by:
//   - committing that height: the record no longer applies, and the next
//     vote replaces it;
//   - a leader replacement this node applies at that height (the operator ran
//     `kwild validators replace-leader`), for a block the replaced leader
//     proposed. This release is in memory only (see releaseProposer);
//   - an operator deleting the file while the node is stopped;
//   - reading a record for a block of another header version: this node
//     rejects such a block, so it can't be committed here (IDOS-7).
//
// A Reset message from the leader does not release it, since the leader alone
// could then undo every vote.
//
// The leader records its proposal, with the block, before broadcasting it, and
// after a restart proposes the same block again. A new block at that height
// would be refused by the validators that voted for the first one.
type voteLock struct {
	mtx  sync.Mutex
	path string // no file if empty

	cur *voteLockRecord // nil: no vote recorded

	// refused is the last conflicting proposal that was logged. The leader
	// rebroadcasts its proposal every second, so each one is logged once.
	refused types.Hash
}

type voteLockRecord struct {
	// BlockVersion is the header version of the block. Records written before
	// header version 1 have none, so 0.
	BlockVersion uint16     `json:"block_version"`
	Height       int64      `json:"height"`
	PrevHash     types.Hash `json:"prev_hash"`
	BlockHash    types.Hash `json:"block_hash"`
	// Proposer is the public key of the leader that proposed the block.
	Proposer types.HexBytes `json:"proposer"`
	// Block is the encoded block if this node proposed it, else empty.
	Block []byte `json:"block,omitempty"`
}

// loadVoteLock reads the vote recorded at path. An empty path keeps the record
// in memory only.
func loadVoteLock(path string) (*voteLock, error) {
	vl := &voteLock{path: path}
	if path == "" {
		return vl, nil
	}

	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return vl, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read vote lock: %w", err)
	}

	rec := new(voteLockRecord)
	if err := json.Unmarshal(data, rec); err != nil {
		return nil, fmt.Errorf("decode vote lock %s: %w", path, err)
	}
	// After an upgrade that changes the block version, a vote cast before it
	// is for a block that no node accepts any more. It must not keep this node
	// from voting for the block the leader proposes instead. The next vote
	// overwrites the file.
	if rec.BlockVersion != ktypes.BlockVersion {
		return vl, nil
	}
	vl.cur = rec
	return vl, nil
}

// conflict returns the block this node voted for at height on parent prevHash,
// if that block is not blkHash.
func (vl *voteLock) conflict(height int64, prevHash, blkHash types.Hash) (types.Hash, bool) {
	vl.mtx.Lock()
	defer vl.mtx.Unlock()
	return vl.conflictLocked(height, prevHash, blkHash)
}

func (vl *voteLock) conflictLocked(height int64, prevHash, blkHash types.Hash) (types.Hash, bool) {
	c := vl.cur
	if c == nil || c.Height != height || c.PrevHash != prevHash || c.BlockHash == blkHash {
		return types.Hash{}, false
	}
	return c.BlockHash, true
}

// firstRefusal reports whether blkHash is not the last refused proposal, and
// makes it the last one.
func (vl *voteLock) firstRefusal(blkHash types.Hash) bool {
	vl.mtx.Lock()
	defer vl.mtx.Unlock()
	if vl.refused == blkHash {
		return false
	}
	vl.refused = blkHash
	return true
}

// vote records that this node votes for blkHash, proposed by proposer, at
// height on parent prevHash. It returns errVoteLocked, and records nothing, if
// the node already voted for a different block there.
func (vl *voteLock) vote(height int64, prevHash, blkHash types.Hash, proposer crypto.PublicKey) error {
	vl.mtx.Lock()
	defer vl.mtx.Unlock()

	if locked, ok := vl.conflictLocked(height, prevHash, blkHash); ok {
		return fmt.Errorf("%w: voted for %s at height %d", errVoteLocked, locked, height)
	}
	if c := vl.cur; c != nil && c.Height == height && c.PrevHash == prevHash && c.BlockHash == blkHash {
		return nil // already recorded, maybe with the block
	}
	return vl.storeLocked(&voteLockRecord{
		BlockVersion: ktypes.BlockVersion, // validateBlock accepts no other
		Height:       height,
		PrevHash:     prevHash,
		BlockHash:    blkHash,
		Proposer:     proposer.Bytes(),
	})
}

// propose records the leader's own proposal, with the block, replacing any
// earlier record. The leader decides what it proposes; the earlier record at
// this height is its own proposal that it discarded on a Reset, or one that
// failed validation after a restart.
func (vl *voteLock) propose(blk *ktypes.Block, self crypto.PublicKey) error {
	vl.mtx.Lock()
	defer vl.mtx.Unlock()

	hash := blk.Hash()
	if c := vl.cur; c != nil && c.BlockHash == hash && len(c.Block) > 0 {
		return nil
	}
	return vl.storeLocked(&voteLockRecord{
		BlockVersion: blk.Header.Version,
		Height:       blk.Header.Height,
		PrevHash:     blk.Header.PrevHash,
		BlockHash:    hash,
		Proposer:     self.Bytes(),
		Block:        ktypes.EncodeBlock(blk),
	})
}

// proposal returns the block this node proposed at height on parent prevHash,
// or nil if it recorded no proposal there.
func (vl *voteLock) proposal(height int64, prevHash types.Hash) (*ktypes.Block, error) {
	vl.mtx.Lock()
	defer vl.mtx.Unlock()

	c := vl.cur
	if c == nil || len(c.Block) == 0 || c.Height != height || c.PrevHash != prevHash {
		return nil, nil
	}
	blk, err := ktypes.DecodeBlock(c.Block)
	if err != nil {
		return nil, fmt.Errorf("decode recorded proposal: %w", err)
	}
	if hash := blk.Hash(); hash != c.BlockHash {
		return nil, fmt.Errorf("recorded proposal hash %s does not match %s", hash, c.BlockHash)
	}
	return blk, nil
}

// release forgets the vote at height, if there is one.
func (vl *voteLock) release(height int64) error {
	vl.mtx.Lock()
	defer vl.mtx.Unlock()

	if vl.cur == nil || vl.cur.Height != height {
		return nil
	}
	return vl.releaseLocked()
}

// releaseProposer forgets the vote at height if it is for a block that
// proposer proposed. A vote this node gave the new leader after the
// replacement stays, also when the replacement is applied again on restart.
//
// The record is forgotten in memory only, and stays on disk until the next
// vote replaces it. After a restart it binds again unless the replacement is
// applied again: the leader update file does not always last until the height
// is committed (a rollback or a later update removes it), and the node then
// follows the replaced leader again.
func (vl *voteLock) releaseProposer(height int64, proposer crypto.PublicKey) {
	vl.mtx.Lock()
	defer vl.mtx.Unlock()

	if vl.cur == nil || vl.cur.Height != height || !bytes.Equal(vl.cur.Proposer, proposer.Bytes()) {
		return
	}
	vl.cur = nil
	vl.refused = types.Hash{}
}

// releaseLocked forgets the record. It is forgotten in memory even if removing
// the file fails: the file then only refuses more after a restart, where the
// same release applies again or the next record overwrites it.
func (vl *voteLock) releaseLocked() error {
	vl.cur = nil
	vl.refused = types.Hash{}
	if vl.path == "" {
		return nil
	}
	if err := os.Remove(vl.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove vote lock: %w", err)
	}
	return syncDir(filepath.Dir(vl.path))
}

func (vl *voteLock) storeLocked(rec *voteLockRecord) error {
	if vl.path != "" {
		data, err := json.Marshal(rec)
		if err != nil {
			return fmt.Errorf("marshal vote lock: %w", err)
		}
		if err := writeFileSynced(vl.path, data); err != nil {
			return fmt.Errorf("write vote lock: %w", err)
		}
	}
	vl.cur = rec
	vl.refused = types.Hash{}
	return nil
}
