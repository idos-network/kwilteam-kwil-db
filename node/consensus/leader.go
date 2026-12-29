package consensus

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	ktypes "github.com/trufnetwork/kwil-db/core/types"
	"github.com/trufnetwork/kwil-db/node/types"
)

// The Leader is responsible for proposing blocks and managing the consensus process:
// 1. Prepare Phase:
//   - Create a block proposal
//   - Broadcast the block proposal
//   - Process the block and generate the appHash
//   - Wait for votes from validators
//   - Enter the commit phase if the majority of validators approve the block
//
// 2. Commit Phase:
//   - Commit the block and initiate the next prepare phase
//   - This phase includes committing the block to the block store, clearing the mempool,
//     updating the chain state, creating snapshots, committing the pg db state, etc.
//
// The Leader can also issue ResetState messages using "kwild block reset <reset-block-height> <longrunning-tx-list>"
// When a leader receives a ResetState request, it will broadcast the ResetState message to the network to
// halt the current block execution if the current block height equals reset-block-height + 1. The leader will stop processing
// the current block, revert any state changes made, and remove the problematic transactions from the mempool before
// reproposing the block. Validators that already voted for the cancelled block refuse the new one (see voteLock).

// Leader Election through the `replace-leader` command:
// If the leader goes offline, the network can elect the new leader using the `kwild validators replace-leader` command.
// The new leader candidate and the majority of the validators must issue the command to replace the leader.
// The new leader candidate must be online and issue the replace command for it to start proposing blocks.
// In the scenarios where the leader is online, and few of the validators agreed to replace the leader, any of the
// three below scenarios can happen:
// 1. If the majority of the validators agree to replace the leader, the new leader candidate will start proposing blocks.
//    The previous leader and the validators that did not agree to replace the leader will accept the new leader once
//    they see a new block with majority of the votes from the validator set.
// 2. If the majority of the validators do not agree to replace the leader, the previous leader candidate will continue
//    to produce blocks. The validators that agreed to replace the leader will accept the blocks from the previous leader
//    if the block is signed by the majority of the validators. They should redo the leader election process
//    at later heights and must ensure that they have majority of the validators to replace the leader successfully.
// 3. If both previous leader and new leader candidate doesn't have majority of validators, then both the nodes will be
//    proposing the blocks, but none would get majority of the votes required to commit the block. So the network will halt
//    until one of these nodes gets majority of the validators to commit the block.

func (ce *ConsensusEngine) newBlockRound(ctx context.Context) {
	ce.log.Info("Starting a new consensus round", "height", ce.lastCommitHeight()+1)

	// Leader can optimize this idle timeout of proposeTimeout duration to propose a block
	// if there are enough transactions available in the mempool to fill the block.
	// One problem with this might be is that if the validators are slow,
	// leader might end up more time waiting for the acks and flood the network with rebroadcasts.
	// but probably better than leader doing nothing???

	if ce.mempoolReady.Load() { // set by recheckTxs after commit or by the QueueTx method
		// mempool has enough transactions to fill the block, trigger the next round
		ce.log.Debug("Mempool is ready with enough transactions to fill the block, initiating block proposal without waiting for the proposeTimeout")
		ce.newBlockProposal <- struct{}{}
		return
	}

	ticker := time.NewTicker(ce.proposeTimeout)
	now := time.Now()

	// if EmptyBlockTimeout = 0, leader doesn't propose empty blocks.
	// Behavior is similar to automine feature where the blocks are produced
	// the moment transactions are available once the proposeTimeout is elapsed.
	// if EmptyBlockTimeout is not 0, leader will propose an empty block
	// if no transactions or events are available for emptyBlockTimeout duration.
	allowEmptyBlocks := ce.emptyBlockTimeout != 0

	for {
		select {
		case <-ctx.Done():
			ce.log.Info("Context cancelled, stopping the new block round")
			return
		case <-ce.mempoolReadyChan:
			// mempool has enough txs to fill the block, trigger the next round
			ce.newBlockProposal <- struct{}{}
			return
		case <-ticker.C:
			// check for the availability of transactions in the mempool or
			// if the leader has any new events to broadcast a voteID transaction
			if ce.mempool.TxsAvailable() || ce.blockProcessor.HasEvents() {
				ce.newBlockProposal <- struct{}{}
				return
			}

			// If the emptyBlockTimeout duration has elapsed, produce an empty block if
			// empty blocks are allowed
			if allowEmptyBlocks && time.Since(now) >= ce.emptyBlockTimeout {
				ce.newBlockProposal <- struct{}{}
				return
			}

			ticker.Reset(200 * time.Millisecond)
		}

		// no transactions available, wait till the next tick to recheck the mempool
	}
}

// proposeBlock used by the leader to propose a new block to the network.
// Any non-nil error should be considered fatal to the node.
func (ce *ConsensusEngine) proposeBlock(ctx context.Context) error {
	ce.state.mtx.Lock()
	defer ce.state.mtx.Unlock()

	blkProp := ce.recordedProposal()
	if blkProp == nil {
		var err error
		blkProp, err = ce.createBlockProposal(ctx)
		if err != nil {
			return fmt.Errorf("error creating block proposal: %w", err)
		}

		ce.log.Debug("Created block proposal", "height", blkProp.height, "hash", blkProp.blkHash)
	}

	// Validate the block proposal before announcing it to the network
	if err := ce.validateBlock(blkProp.blk); err != nil {
		return fmt.Errorf("block proposal failed internal validation: %w", err)
	}

	// Record the proposal on disk before broadcasting it. After a restart the
	// node proposes this block again, not a new one that the validators which
	// voted for this one would refuse (IDOS-125).
	if err := ce.voteLock.propose(blkProp.blk, ce.pubKey); err != nil {
		return fmt.Errorf("error recording the block proposal: %w", err)
	}
	ce.state.blkProp = blkProp

	// Broadcast the block proposal to the network
	go ce.proposalBroadcaster(ctx, blkProp.blk, ce.pubKey.Bytes())

	// update the stateInfo
	ce.stateInfo.mtx.Lock()
	ce.stateInfo.status = Proposed
	ce.stateInfo.blkProp = blkProp
	ce.stateInfo.mtx.Unlock()

	// execCtx is applicable only for the duration of the block execution
	// This is used to give leader the ability to cancel the block execution.
	execCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Set the cancel function for the block execution
	var reset bool
	ce.cancelFnMtx.Lock()
	ce.blkExecCancelFn = func() {
		reset = true
		cancel()
	}
	ce.cancelFnMtx.Unlock()

	// Execute the block and generate the appHash
	if err := ce.executeBlock(execCtx, blkProp, false); err != nil {
		// check if the error is due to context cancellation
		if errors.Is(err, context.Canceled) && reset { // NOTE: if not reset, then it's parent ctx cancellation i.e. a normal shutdown
			ce.log.Warn("Block execution cancelled by the leader", "height", blkProp.height, "hash", blkProp.blkHash)
			ce.cancelFnMtx.Lock()
			// trigger a reset state message to the network
			go ce.rstStateBroadcaster(ce.state.lc.height, ce.longRunningTxs)

			// Remove the long running transactions from the mempool
			ce.log.Info("Removing long running transactions from the mempool as per leader's request", "txIDs", ce.longRunningTxs)
			for _, txID := range ce.longRunningTxs {
				ce.mempool.Remove(txID)
			}
			ce.numResets++
			ce.cancelFnMtx.Unlock()

			if err := ce.rollbackState(ctx); err != nil {
				return fmt.Errorf("error resetting the state: %w", err)
			}

			// Forget the proposal, or it would be proposed again with the
			// transactions just removed. Validators that already voted for it
			// refuse the new block at this height.
			if err := ce.voteLock.release(blkProp.height); err != nil {
				return fmt.Errorf("error releasing the recorded block proposal: %w", err)
			}

			// Recheck the transactions in the mempool
			ce.mempoolMtx.PriorityLock()
			lh, t := ce.lastBlockInternal()
			ce.blockProcessor.RecheckTxs(ctx, lh, t)
			ce.mempoolMtx.Unlock()

			// signal ce to start a new round
			// ce.newRound <- struct{}{}
			// repropse a new block
			ce.newBlockProposal <- struct{}{}
			return nil
		}

		return fmt.Errorf("error executing the block: %w", err)
	}

	// Add its own vote to the votes map
	sig, err := ktypes.SignVote(ce.chainID, blkProp.blkHash, true, &ce.state.blockRes.appHash, ce.privKey)
	if err != nil {
		return fmt.Errorf("error signing the vote: %w", err)
	}

	ce.state.votes[string(ce.pubKey.Bytes())] = &ktypes.VoteInfo{
		AppHash:   &ce.state.blockRes.appHash,
		AckStatus: ktypes.AckAgree,
		Signature: *sig,
	}

	// reset the mempool ready flag once the block is proposed
	ce.mempoolReady.Store(false)

	// We may be ready to commit if we're the only validator.
	ce.processVotes(ctx)

	if len(ce.validatorSet) > 1 { // or can check if the proposal is committed: ce.blkProp == nil
		ce.log.Debug("Waiting for votes from the validators", "height", blkProp.height, "hash", blkProp.blkHash)
	}

	return nil
}

// recordedProposal returns the block this node proposed at the next height
// before a restart, if it is still valid, so that it is proposed again.
func (ce *ConsensusEngine) recordedProposal() *blockProposal {
	height := ce.state.lc.height + 1
	blk, err := ce.voteLock.proposal(height, ce.state.lc.blkHash)
	if err == nil && blk != nil {
		var signed bool
		if signed, err = blk.VerifySignature(ce.pubKey); err == nil && !signed {
			err = errors.New("not signed by this node")
		}
		if err == nil {
			err = ce.validateBlock(blk)
		}
	}
	if err != nil {
		ce.log.Error("Discarding the recorded block proposal", "height", height, "error", err)
		return nil
	}
	if blk == nil {
		return nil
	}

	hash := blk.Hash()
	ce.log.Info("Proposing the recorded block proposal again", "height", height, "hash", hash)
	return &blockProposal{height: height, blkHash: hash, blk: blk}
}

// Create Proposal creates a new block proposal for the leader
// by reaping the transactions from the mempool. This also adds the
// proposer transactions such as ValidatorVoteBodies.
// This method orders the transactions in the nonce order and also
// does basic gas and balance checks and enforces the block size limits.
func (ce *ConsensusEngine) createBlockProposal(ctx context.Context) (*blockProposal, error) {
	ce.mempoolMtx.PriorityLock()
	defer ce.mempoolMtx.Unlock()

	totalTxSizeLimit := ce.ConsensusParams().MaxBlockSize
	txns := ce.mempool.PeekN(maxNumTxnsInBlock, int(totalTxSizeLimit))

	// Stamp first: PrepareProposal drops txs whose auth is invalid at this time.
	_, prevStamp := ce.lastBlockInternal()
	stamp := proposalTimestamp(time.Now(), prevStamp)

	finalTxs, invalidTxs, err := ce.blockProcessor.PrepareProposal(ctx, txns, stamp)
	if err != nil {
		return nil, fmt.Errorf("failed to prepare proposal: %w", err)
	}

	// remove invalid transactions from the mempool
	for _, tx := range invalidTxs {
		txid := tx.Hash()
		ce.mempool.Remove(txid)
	}

	valSetHash := ce.validatorSetHash()
	paramsHash := ce.blockProcessor.ConsensusParams().Hash()
	blk := ktypes.NewBlock(ce.chainID, ce.state.lc.height+1, ce.state.lc.blkHash, ce.state.lc.appHash, valSetHash, paramsHash, stamp, finalTxs)

	// add the leader updates to the block header if any
	if ce.state.leaderUpdate != nil {
		// blk.Header.OfflineLeaderUpdate = &ktypes.OfflineLeaderUpdate{
		// 	Candidate: ce.state.leaderUpdate.Candidate,
		// }
		blk.Header.NewLeader = ce.state.leaderUpdate.Candidate
	}

	// Sign the block
	if err := blk.Sign(ce.privKey); err != nil {
		return nil, err
	}

	return &blockProposal{
		height:  blk.Header.Height,
		blkHash: blk.Header.Hash(),
		blk:     blk,
	}, nil
}

// addVote registers the vote received from the validator if it is for the current block.
// This method will only error in scenarios where the vote is applied incorrectly to the leader's state.
// If the peers have sent an invalid vote, the leader will ignore the vote.
func (ce *ConsensusEngine) addVote(ctx context.Context, voteMsg *vote, sender string) error {
	// ce.log.Debugln("Adding vote", vote, sender)
	ce.state.mtx.Lock()
	defer ce.state.mtx.Unlock()

	if ce.state.blkProp == nil {
		ce.log.Debug("Error adding vote: not processing any block proposal at the moment")
		return nil
	}

	// check if the vote is for the current height
	vote := voteMsg.msg
	if ce.state.blkProp.height != vote.Height {
		ce.log.Debug("Error adding vote: Vote received for a different block height, ignore it", "height", vote.Height)
		return nil
	}

	// check if the vote is for the current block and from a validator
	if ce.state.blkProp.blkHash != vote.BlkHash {
		ce.log.Warn("Error adding vote: Vote received for a different block", "height", vote.Height, "blkHash", vote.BlkHash)
		return nil
	}

	// Check if the vote is from a validator
	if _, ok := ce.validatorSet[sender]; !ok {
		return fmt.Errorf("vote received from an unknown validator %s", sender)
	}

	if vote.ACK && vote.AppHash == nil {
		return errors.New("missing appHash in the vote")
	}

	if vote.Signature == nil {
		return errors.New("missing signature in the vote")
	}

	signer := hex.EncodeToString(vote.Signature.PubKey)
	if signer != sender {
		return fmt.Errorf("vote signer %s does not match sender %s", signer, sender)
	}
	if ce.validatorSet[sender].KeyType != vote.Signature.PubKeyType {
		return fmt.Errorf("vote key type %s does not match validator %s", vote.Signature.PubKeyType, ce.validatorSet[sender].KeyType)
	}

	// check if the vote is a Nack vote and the leader is out of sync
	proof, ok := vote.OutOfSync()
	if ok {
		// verify the proof
		if proof.Header == nil {
			ce.log.Warnf("Invalid vote from peer %s: missing block header in the out-of-sync proof", sender)
			return nil // ignore, not a leader failure
		}
		// The signature covers the chain ID through the hash, but this node's
		// key may also sign on another chain (IDOS-7).
		if proof.Header.ChainID != ce.chainID {
			ce.log.Warn("ignoring out-of-sync proof for another chain", "chainID", proof.Header.ChainID, "from", sender)
			return nil // ignore, not a leader failure
		}
		hash := proof.Header.Hash()
		valid, err := ce.pubKey.Verify(hash[:], proof.Signature)
		if err != nil {
			ce.log.Warnf("Error verifying the out-of-sync proof: %w", err)
			return nil // ignore, not a leader failure
		}
		if !valid {
			ce.log.Warn("Invalid vote: out-of-sync proof verification failed")
			return nil // ignore, not a leader failure
		}
		// A leader signature only shows this node proposed that header. The
		// in-progress proposal, and any older header, are already known here.
		if proof.Header.Height <= ce.state.blkProp.height {
			ce.log.Warn("ignoring out-of-sync proof that is not ahead of the current proposal",
				"proofHeight", proof.Header.Height, "proposalHeight", ce.state.blkProp.height, "from", sender)
			return nil
		}
		if ce.state.lc == nil {
			ce.log.Warn("ignoring out-of-sync proof: no last commit", "from", sender)
			return nil
		}

		propHeight := ce.state.blkProp.height
		propHash := ce.state.blkProp.blkHash
		startHeight := ce.state.lc.height + 1
		endHeight := proof.Header.Height
		ce.log.Warn("received out-of-sync proof; confirming the next block exists before resetting",
			"from", propHeight, "to", endHeight, "sender", sender)
		ce.beginOutOfSyncCatchup(ctx, propHeight, propHash, startHeight, endHeight)

		return nil
	}

	if _, ok := ce.state.votes[sender]; !ok {
		// verify the vote signature, before accepting the vote from the validator if ack is true
		var ackStatus ktypes.AckStatus
		var appHash *types.Hash

		if vote.ACK {
			ackStatus = ktypes.AckAgree
			if *vote.AppHash != ce.state.blockRes.appHash {
				ackStatus = ktypes.AckForked
				appHash = vote.AppHash
			}
		}

		voteInfo := &ktypes.VoteInfo{
			Signature: *vote.Signature,
			AckStatus: ackStatus,
			AppHash:   appHash,
		}

		seen := make(map[string]struct{}, len(ce.state.votes)+1)
		for _, existing := range ce.state.votes {
			if existing == nil {
				continue
			}
			seen[voteSignerID(&existing.Signature)] = struct{}{}
		}
		if err := ce.validateVote(voteInfo, vote.BlkHash, ce.state.blockRes.appHash, seen, true); err != nil {
			ce.log.Errorf("Error verifying the vote signature: %v", err)
			return fmt.Errorf("error verifying the vote signature: %w", err)
		}

		if voteInfo.AckStatus == ktypes.AckAgree {
			ce.log.Debug("Adding vote", "height", vote.Height, "blkHash", vote.BlkHash, "appHash", vote.AppHash, "sender", sender)
		} else if voteInfo.AckStatus == ktypes.AckForked {
			ce.log.Warn("Adding vote with apphash mismatch", "height", vote.Height, "blkHash", vote.BlkHash, "appHash", vote.AppHash, "sender", sender)
		} else {
			ce.log.Warn("Adding nack vote", "height", vote.Height, "blkHash", vote.BlkHash, "sender", sender)
		}

		ce.state.votes[sender] = voteInfo
	}

	ce.processVotes(ctx)
	return nil
}

// beginOutOfSyncCatchup starts one catch-up for this proposal, or raises the
// height an in-flight catch-up will sync through. Caller holds ce.state.mtx.
func (ce *ConsensusEngine) beginOutOfSyncCatchup(ctx context.Context, propHeight int64, propHash types.Hash, startHeight, endHeight int64) {
	if ce.state.catchupOn && ce.state.catchupProp == propHeight && ce.state.catchupHash == propHash {
		if endHeight > ce.state.catchupEnd {
			ce.state.catchupEnd = endHeight
		}
		return
	}

	ce.state.catchupGen++
	ce.state.catchupOn = true
	ce.state.catchupProp = propHeight
	ce.state.catchupHash = propHash
	ce.state.catchupStart = startHeight
	ce.state.catchupEnd = endHeight
	go ce.catchUpFromOutOfSync(ctx, ce.state.catchupGen)
}

// catchUpFromOutOfSync resets the in-progress proposal only after peers can
// serve the next block. A leader-signed header that no peer can serve must not
// abort the round or halt the node. The sync target is the greatest end height
// recorded for this run, including proofs that arrive while the next block is
// being fetched.
func (ce *ConsensusEngine) catchUpFromOutOfSync(ctx context.Context, gen uint64) {
	ce.state.mtx.Lock()
	if ce.state.catchupGen != gen {
		ce.state.mtx.Unlock()
		return
	}
	startHeight := ce.state.catchupStart
	propHeight := ce.state.catchupProp
	propHash := ce.state.catchupHash
	ce.state.mtx.Unlock()

	if _, _, _, err := ce.getBlockWithRetry(ctx, startHeight); err != nil {
		ce.log.Warn("ignoring out-of-sync proof: next block is not available", "height", startHeight, "err", err)
		ce.endOutOfSyncCatchup(gen)
		return
	}

	ce.state.mtx.Lock()
	if ce.state.catchupGen != gen || ce.state.blkProp == nil || ce.state.blkProp.height != propHeight || ce.state.blkProp.blkHash != propHash {
		if ce.state.catchupGen == gen {
			ce.state.catchupOn = false
		}
		ce.state.mtx.Unlock()
		ce.log.Info("out-of-sync catchup skipped: proposal already finished", "height", propHeight)
		return
	}
	endHeight := ce.state.catchupEnd
	if err := ce.rollbackState(ctx); err != nil {
		if ce.state.catchupGen == gen {
			ce.state.catchupOn = false
		}
		ce.state.mtx.Unlock()
		ce.log.Errorf("error resetting the state: %v", err)
		return
	}
	ce.state.mtx.Unlock()

	synced := startHeight - 1
	for synced < endHeight {
		ce.log.Info("out-of-sync catchup", "from", synced+1, "to", endHeight)
		if err := ce.syncBlocksUntilHeight(ctx, synced+1, endHeight); err != nil {
			if errors.Is(err, types.ErrBlkNotFound) || errors.Is(err, types.ErrNotFound) {
				ce.log.Warn("out-of-sync catchup stopped: block not available", "err", err)
			} else {
				ce.sendHalt(fmt.Sprintf("Error syncing blocks: %v", err))
				ce.endOutOfSyncCatchup(gen)
				return
			}
			break
		}
		synced = endHeight
		ce.state.mtx.Lock()
		if ce.state.catchupGen == gen && ce.state.catchupEnd > endHeight {
			endHeight = ce.state.catchupEnd
		}
		ce.state.mtx.Unlock()
	}

	ce.endOutOfSyncCatchup(gen)
	if ce.role.Load() == types.RoleLeader {
		ce.newRound <- struct{}{}
	}
}

func (ce *ConsensusEngine) endOutOfSyncCatchup(gen uint64) {
	ce.state.mtx.Lock()
	defer ce.state.mtx.Unlock()
	if ce.state.catchupGen == gen {
		ce.state.catchupOn = false
	}
}

// ProcessVotes processes the votes received from the validators.
// Depending on the votes, leader will trigger one of the following:
// 1. Commit the block
// 2. Re-announce the block proposal
// 3. Halt the network (should there be a message to halt the network?)
func (ce *ConsensusEngine) processVotes(ctx context.Context) {
	ce.log.Debug("Processing votes", "height", ce.state.lc.height+1)

	blkProp, blkRes := ce.state.blkProp, ce.state.blockRes
	if blkProp == nil || blkRes == nil {
		// Moved onto the next round or leader still processing the current block
		return
	}

	// Count distinct valid votes. A repeated signer must not move quorum or the halt threshold.
	seen := make(map[string]struct{}, len(ce.state.votes))
	votes := make([]*ktypes.VoteInfo, 0, len(ce.state.votes))
	var acks, nacks int
	for _, vote := range ce.state.votes {
		// Signatures were checked in addVote. Re-check membership, key type, and duplicates only.
		if err := ce.validateVote(vote, blkProp.blkHash, blkRes.appHash, seen, false); err != nil {
			ce.log.Warn("ignoring vote that cannot be included in the commit proof", "error", err)
			continue
		}
		votes = append(votes, vote)
		if vote.AckStatus == ktypes.AckAgree {
			acks++
		} else {
			nacks++
		}
	}

	if ce.hasEnoughNacks(nacks) {
		ce.log.Error("AppState updates: ", ce.stateHashFields()...)
		haltReason := fmt.Sprintf("at least half the validators have rejected the block, preventing network progress. Halting the network: %d acks, %d nacks", acks, nacks)
		ce.sendHalt(haltReason)
		return
	}

	if !ce.hasMajority(acks) {
		// No majority yet, wait for more votes
		return
	}

	ce.log.Info("Majority of the validators have accepted the block, proceeding to commit the block",
		"height", blkProp.blk.Header.Height, "hash", blkProp.blkHash, "acks", acks, "nacks", nacks)

	slices.SortFunc(votes, func(a, b *ktypes.VoteInfo) int {
		if diff := bytes.Compare(a.Signature.PubKey, b.Signature.PubKey); diff != 0 {
			return diff
		}
		return cmp.Compare(a.Signature.PubKeyType, b.Signature.PubKeyType)
	})

	// NOTE: Something to keep in mind, if there is any leader change due to some
	// offline update process, the leader update is included in the block header,
	// but as this affects the network params eventually, the same leader update is
	// included in the param updates as well. We can either keep it that way or remove
	// it from the param updates (also update the hash)

	// Set the commit info for the accepted block
	ce.state.commitInfo = &ktypes.CommitInfo{
		AppHash:          blkRes.appHash,
		Votes:            votes,
		ParamUpdates:     blkRes.paramUpdates,
		ValidatorUpdates: blkRes.valUpdates,
	}

	// Commit the block and broadcast the blockAnn message
	if err := ce.commit(ctx, false); err != nil {
		ce.sendHalt(fmt.Sprintf("Error committing block %v: %v", blkProp.blkHash, err))
		return
	}

	ce.log.Debugln("Announce committed block", blkProp.blk.Header.Height, blkProp.blkHash, blkRes.paramUpdates)

	// Broadcast the blockAnn message
	go ce.blkAnnouncer(ctx, blkProp.blk, ce.state.lc.commitInfo)

	// signal ce to start a new round if the node is still the leader
	if ce.role.Load() == types.RoleLeader {
		ce.newRound <- struct{}{}
	}
}

func (ce *ConsensusEngine) validatorSetHash() types.Hash {
	hasher := ktypes.NewHasher()

	for _, key := range slices.Sorted(maps.Keys(ce.validatorSet)) {
		validator := ce.validatorSet[key]
		// AccountID.Bytes returns nil for an unregistered key type, which would drop the validator from the hash.
		ktypes.WriteBytes(hasher, validator.Identifier)
		ktypes.WriteString(hasher, string(validator.KeyType))
		binary.Write(hasher, ktypes.SerializationByteOrder, validator.Power)
	}

	return hasher.Sum(nil)
}

// CancelBlockExecution is used by the leader to manually cancel the block execution
// if it is taking too long to execute. This method takes the height of the block to
// be cancelled and the list of long transaction IDs to be evicted from the mempool.
// One concern is: what if the block finishes execution and the leader tries to cancel it,
// and the resolutions update some internal state that cannot be reverted?
func (ce *ConsensusEngine) CancelBlockExecution(height int64, txIDs []types.Hash) error {
	ce.log.Info("Block execution cancel request received", "height", height)
	// Ensure we are cancelling the block execution for the current block
	ce.stateInfo.mtx.RLock()
	defer ce.stateInfo.mtx.RUnlock()

	// Check if the height is the same as the current block height
	if height != ce.stateInfo.height+1 {
		ce.log.Warn("Cannot cancel block execution, block height does not match", "height", height, "current", ce.stateInfo.height+1)
		return fmt.Errorf("cannot cancel block execution for block height %d, currently executing %d", height, ce.stateInfo.height+1)
	}

	// Check if a block is proposed
	if ce.stateInfo.blkProp == nil {
		ce.log.Warn("Cannot cancel block execution, no block is proposed yet", "height", height)
		return fmt.Errorf("cannot cancel block execution, no block is proposed yet")
	}

	// Cannot cancel if the block is already finished executing or committed
	if ce.stateInfo.status != Proposed {
		ce.log.Warn("Cannot cancel block execution, block is already executed or committed", "height", height)
		return fmt.Errorf("cannot cancel block execution, block is already executed or committed")
	}

	// Cancel the block execution
	ce.cancelFnMtx.Lock()
	defer ce.cancelFnMtx.Unlock()

	ce.longRunningTxs = slices.Clone(txIDs)

	if ce.blkExecCancelFn != nil {
		ce.log.Info("Cancelling block execution", "height", height, "txIDs", txIDs)
		ce.blkExecCancelFn()
	} else {
		ce.log.Error("Block execution cancel function not set")
		return errors.New("block execution cancel function not set")
	}

	return nil
}
