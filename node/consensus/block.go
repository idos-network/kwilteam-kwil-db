package consensus

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	ktypes "github.com/trufnetwork/kwil-db/core/types"
	"github.com/trufnetwork/kwil-db/node/types"
)

func (ce *ConsensusEngine) validateBlock(blk *ktypes.Block) error {
	// Validate if this is the correct block proposal to be processed.
	if blk.Header.Version != ktypes.BlockVersion {
		return fmt.Errorf("block version mismatch, expected %d, got %d", ktypes.BlockVersion, blk.Header.Version)
	}

	// The leader's signature and the votes cover the chain ID through the block
	// hash, so a block of another chain could carry valid ones if that chain
	// shares validator keys and state with this one (IDOS-7).
	if blk.Header.ChainID != ce.chainID {
		return fmt.Errorf("block is for chain %q, not %q", blk.Header.ChainID, ce.chainID)
	}

	if ce.state.lc.height+1 != blk.Header.Height {
		return fmt.Errorf("block proposal for height %d does not follow %d", blk.Header.Height, ce.state.lc.height)
	}

	if ce.state.lc.blkHash != blk.Header.PrevHash {
		return fmt.Errorf("prevBlockHash mismatch, expected %v, got %v", blk.Header.PrevHash, ce.state.lc.blkHash)
	}

	if blk.Header.PrevAppHash != ce.state.lc.appHash {
		return fmt.Errorf("apphash mismatch, expected %v, got %v", ce.state.lc.appHash, blk.Header.PrevAppHash)
	}

	if blk.Header.NumTxns != uint32(len(blk.Txns)) {
		return fmt.Errorf("transaction count mismatch, expected %d, got %d", blk.Header.NumTxns, len(blk.Txns))
	}

	// A transaction serialized with empty body bytes decodes with a nil Body
	// (see Transaction.deserialize), and DecodeBlock accepts it. Reject such
	// blocks before anything below reads txn.Body. Honest leaders never
	// include them, since CheckTx and PrepareProposal drop body-less
	// transactions.
	for i, txn := range blk.Txns {
		if txn == nil || txn.Body == nil {
			return fmt.Errorf("transaction %d in block has no body", i)
		}
	}

	// Verify the merkle root of the block transactions
	merkleRoot := blk.CalcMerkleRoot() // NOTE: this expects CalcMerkleRoot to use tx.HashCache() to prepare the Transaction's internal hash cache
	if merkleRoot != blk.Header.MerkleRoot {
		return fmt.Errorf("merkleroot mismatch, expected %v, got %v", merkleRoot, blk.Header.MerkleRoot)
	}

	// Verify the current validator set for the block
	valSetHash := ce.validatorSetHash()
	if valSetHash != blk.Header.ValidatorSetHash {
		return fmt.Errorf("validator set hash mismatch, expected %s, got %s", valSetHash.String(), blk.Header.ValidatorSetHash.String())
	}

	// network params hash
	if blk.Header.NetworkParamsHash != ce.blockProcessor.ConsensusParams().Hash() {
		return fmt.Errorf("network params hash mismatch, expected %s, got %s", ce.blockProcessor.ConsensusParams().Hash().String(), blk.Header.NetworkParamsHash.String())
	}

	// Ensure that if any leader update is present, it is valid
	if blk.Header.NewLeader != nil {
		candidate := hex.EncodeToString(blk.Header.NewLeader.Bytes())
		if _, ok := ce.validatorSet[candidate]; !ok {
			return fmt.Errorf("leader update candidate %s is not a validator", candidate)
		}
	}

	maxBlockSize := ce.ConsensusParams().MaxBlockSize
	if blockTxnsSize := blk.TxnsSize(); blockTxnsSize > maxBlockSize {
		return fmt.Errorf("block size %d exceeds max block size %d", blockTxnsSize, maxBlockSize)
	}

	// Ensure that the number of event and resolution IDs within validator vote transactions votes
	// per transaction does not exceed the max consensus limit.
	maxVotesPerTx := ce.ConsensusParams().MaxVotesPerTx
	for _, txn := range blk.Txns {
		if txn.Body.PayloadType == ktypes.PayloadTypeValidatorVoteBodies {
			// unmarshal the payload
			vote := &ktypes.ValidatorVoteBodies{}
			err := vote.UnmarshalBinary(txn.Body.Payload)
			if err != nil {
				return fmt.Errorf("failed to unmarshal validator vote body: %v", err)
			}

			if int64(len(vote.Events)) > maxVotesPerTx {
				return fmt.Errorf("max votes exceeded in tx of type %s : %d > %d", txn.Body.PayloadType, len(vote.Events), maxVotesPerTx)
			}

		} else if txn.Body.PayloadType == ktypes.PayloadTypeValidatorVoteIDs {
			// unmarshal the payload
			vote := &ktypes.ValidatorVoteIDs{}
			err := vote.UnmarshalBinary(txn.Body.Payload)
			if err != nil {
				return fmt.Errorf("failed to unmarshal validator vote id: %v", err)
			}

			if int64(len(vote.ResolutionIDs)) > maxVotesPerTx {
				return fmt.Errorf("max votes exceeded in tx of type %s : %d > %d", txn.Body.PayloadType, len(vote.ResolutionIDs), maxVotesPerTx)
			}
		}
	}

	return nil
}

// maxProposalClockDrift is how far ahead of the local clock a block proposal's
// timestamp may be. Resolution expiry and new expirations follow the block
// timestamp, so an unbounded leader clock could expire pending resolutions.
const maxProposalClockDrift = time.Minute

// errProposalAhead marks a proposal whose timestamp is too far ahead of the
// local clock. That can be clock skew rather than an invalid block, so the
// follower skips it instead of sending an invalid-block Nack, which counts
// toward the leader's halt threshold. The leader rebroadcasts the proposal,
// and it is accepted once the local clock is within maxProposalClockDrift.
var errProposalAhead = errors.New("block proposal timestamp is ahead of local time")

// checkProposalNotAhead returns errProposalAhead if a live block proposal's
// timestamp is more than maxProposalClockDrift ahead of now. It depends on the
// local clock, so it is only for voting on proposals, never for committed
// blocks during sync or replay.
func checkProposalNotAhead(stamp, now time.Time) error {
	if limit := now.Add(maxProposalClockDrift); stamp.After(limit) {
		return fmt.Errorf("%w: %s is more than %s ahead of %s", errProposalAhead,
			stamp.Format(time.RFC3339Nano), maxProposalClockDrift, now.Format(time.RFC3339Nano))
	}
	return nil
}

// validateProposalTimestamp checks that a live block proposal's timestamp is
// after the previous block's, when known. An honest leader never breaks this
// (see proposalTimestamp), so a failure is an invalid block. It is not part of
// validateBlock, which also serves committed blocks during sync and replay.
func validateProposalTimestamp(stamp, prevStamp time.Time) error {
	if !prevStamp.IsZero() && !stamp.After(prevStamp) {
		return fmt.Errorf("block timestamp %s is not after the previous block timestamp %s",
			stamp.Format(time.RFC3339Nano), prevStamp.Format(time.RFC3339Nano))
	}
	return nil
}

// proposalTimestamp is the timestamp for a new block proposal: the current
// time, or 1ms after the previous block if the local clock is not past it.
// Headers carry milliseconds, so 1ms is the smallest increment.
func proposalTimestamp(now, prevStamp time.Time) time.Time {
	stamp := now.Truncate(time.Millisecond).UTC()
	if !prevStamp.IsZero() && !stamp.After(prevStamp) {
		stamp = prevStamp.Add(time.Millisecond).UTC()
	}
	return stamp
}

// lastBlock returns the height, hash, and timestamp of the last committed
// block. This is safe for concurrent access, and access from external callers
// such via QueueTx.
func (ce *ConsensusEngine) lastBlock() (int64, types.Hash, time.Time) {
	ce.stateInfo.mtx.RLock()
	defer ce.stateInfo.mtx.RUnlock()

	var timestamp time.Time
	var hash types.Hash
	if lc := ce.stateInfo.lastCommit; lc.blk != nil {
		timestamp = lc.blk.Header.Timestamp
		hash = lc.blkHash
	}

	return ce.stateInfo.height, hash, timestamp
}

// QueueTx attempts to add a transaction to the mempool.
// It is an error if the transaction is already in the mempool.
// It is an error if the transaction fails CheckTx.
// This method holds the mempool lock for the duration of the call.
func (ce *ConsensusEngine) QueueTx(ctx context.Context, tx *types.Tx) (err error) {
	// Reject before Store. A missing signature panics in CheckTx, and the
	// RPC recoverer would otherwise leave the transaction in the mempool.
	if tx == nil || tx.Transaction == nil || tx.Signature == nil {
		return errors.New("transaction signature is required")
	}

	height, _, timestamp := ce.lastBlock()

	// contention on mempoolMtx is high, between here and commit().
	// We do not want to delay commit() under any circumstances... so...

	// commit can claim priority any time, while QueueTx must sit in a queue
	// unless commit is not already running.

	ce.mempoolMtx.Lock()
	defer ce.mempoolMtx.Unlock()

	err = ce.mempool.Store(tx)
	if err != nil {
		return err
	}

	const recheck = false
	err = checkTxAdmission(func() error {
		return ce.blockProcessor.CheckTx(ctx, tx, height, timestamp, recheck)
	})
	if err != nil {
		ce.mempool.Remove(tx.Hash())
		return err
	}

	// if the node is a leader, see if mempool has enough txs to fill the block
	// and send a trigger to the CE if it's in the waiting state to start the new round.
	if ce.role.Load() == types.RoleLeader {
		ce.stateInfo.mtx.RLock()
		// we do not defer r.Unlock because we dont want to hold a read
		// lock through the cs.mempoolReadyChan <- struct{}{} call
		if ce.stateInfo.status != Committed {
			ce.stateInfo.mtx.RUnlock() // unlock before returning
			// send the mempoolReady trigger only during the
			// newRound and waiting for blkProposal Timeout to elapse.
			return nil
		}
		ce.stateInfo.mtx.RUnlock() // unlock before waiting on other goroutines

		sz, _ := ce.mempool.Size()
		if int64(sz) >= ce.ConsensusParams().MaxBlockSize {
			full := ce.mempoolReady.Swap(true)
			if !full {
				ce.log.Debug("Mempool has enough txs to fill the block, sending trigger to the CE", "txsSize", sz)
				// only signal leader's CE once when the mempool has enough txs to fill the block
				ce.mempoolReadyChan <- struct{}{}
			}
		}
	}

	return nil
}

// checkTxAdmission runs mempool validation and removes nothing itself.
// A panic during validation becomes an error so the caller can drop the tx
// that was stored before CheckTx.
func checkTxAdmission(check func() error) (err error) {
	defer func() {
		if rec := recover(); rec != nil {
			err = fmt.Errorf("transaction validation failed: %v", rec)
		}
	}()
	return check()
}

// lastBlockInternal is like lastBlock but but uses ce.state.lc instead of
// ce.stateInfo.lastCommit. This does NOT lock the ce.state.mtx.
func (ce *ConsensusEngine) lastBlockInternal() (int64, time.Time) {
	var timestamp time.Time
	// var hash types.Hash
	if lc := ce.state.lc; lc.blk != nil {
		timestamp = lc.blk.Header.Timestamp
		// hash = lc.blkHash
	}

	return ce.state.lc.height, timestamp
}

// BroadcastTx checks the transaction with the mempool and if the verification
// is successful, broadcasts it to the network. The TxResult will be nil unless
// sync is set to 1, in which case the BroadcastTx returns only after it is
// successfully executed in a committed block. This method is effectively
// [QueueTx] followed, by P2P broadcast of the transaction, followed by
// optionally waiting for the transaction to be mined.
func (ce *ConsensusEngine) BroadcastTx(ctx context.Context, tx *types.Tx, sync uint8) (types.Hash, *ktypes.TxResult, error) {
	if tx == nil {
		return types.Hash{}, nil, errors.New("transaction signature is required")
	}
	txHash := tx.Hash()

	// With sync 1, subscribe before the tx enters the mempool. Once QueueTx
	// stores it, a leader can put it in a block and commit, and commit only
	// notifies existing subscribers. Subscribing after QueueTx could miss the
	// result and report a committed tx as a timeout (IDOS-19).
	var subChan <-chan ktypes.TxResult
	if sync == 1 {
		ch, err := ce.SubscribeTx(txHash)
		if err != nil {
			return types.Hash{}, nil, err
		}
		defer ce.UnsubscribeTx(txHash) // Unsubscribe tx if BroadcastTx returns
		subChan = ch
	}

	// check and store the transaction in the mempool
	if err := ce.QueueTx(ctx, tx); err != nil {
		return types.Hash{}, nil, err
	}

	// Announce the transaction to the network only if not previously announced
	if ce.txAnnouncer != nil {
		// We can't use parent context 'cause it's canceled in the caller, which
		// could be the RPC request. handler.  This shouldn't be CE's problem...
		ce.txAnnouncer(context.Background(), txHash)
	}

	// If sync is set to 1, wait for the transaction to be committed in a block.
	if sync == 1 { // Blocking code
		select {
		case txRes := <-subChan:
			return txHash, &txRes, nil
		case <-ctx.Done():
			return types.Hash{}, nil, ctx.Err()
		case <-time.After(ce.broadcastTxTimeout):
			return types.Hash{}, nil, ktypes.ErrTxTimeout
		}
	}

	return txHash, nil, nil
}

func (ce *ConsensusEngine) ConsensusParams() *ktypes.NetworkParameters {
	return ce.blockProcessor.ConsensusParams()
}

// executeBlock uses the block processor to execute the block and stores the
// results in the state field.
func (ce *ConsensusEngine) executeBlock(ctx context.Context, blkProp *blockProposal, syncing bool) error {
	t0 := time.Now()
	defer func() {
		ce.stateInfo.mtx.Lock()
		ce.stateInfo.status = Executed
		ce.stateInfo.mtx.Unlock()
	}()

	req := &ktypes.BlockExecRequest{
		Block:    blkProp.blk,
		Height:   blkProp.height,
		BlockID:  blkProp.blkHash,
		Proposer: ce.leader,
	}

	now := time.Now()
	results, err := ce.blockProcessor.ExecuteBlock(ctx, req, syncing)
	if err != nil {
		return err
	}

	ce.state.tExecuted = time.Now()
	mets.RecordExecuted(ctx, ce.state.tExecuted.Sub(t0), blkProp.blk.Header.Height, int64(blkProp.blk.Header.NumTxns))

	ce.state.blockRes = &blockResult{
		ack:       true,
		appHash:   results.AppHash,
		txResults: results.TxResults,
		// vote is set in processBlockProposal
		paramUpdates: results.ParamUpdates,
		valUpdates:   results.ValidatorUpdates,
	}

	// reset the catchup timer as we have successfully processed a new block proposal
	ce.catchupTicker.Reset(ce.catchupTimeout)

	if !syncing { // ignore these logs during syncing
		ce.log.Debug("Executed block", "height", blkProp.height, "blockID", blkProp.blkHash, "appHash", results.AppHash.String(), "numTxs", blkProp.blk.Header.NumTxns, "duration", time.Since(now))
	}
	return nil
}

// Commit method commits the block to the blockstore and postgres database.
// It also updates the txIndexer and mempool with the transactions in the block.
func (ce *ConsensusEngine) commit(ctx context.Context, syncing bool) (err error) {
	ce.mempoolMtx.PriorityLock()
	defer ce.mempoolMtx.Unlock()

	if ce.state.blockRes == nil {
		return errors.New("no block results to commit")
	}

	blkProp := ce.state.blkProp
	height, appHash := ce.state.blkProp.height, ce.state.blockRes.appHash

	var clearIntent bool
	if ce.commitLog != nil {
		if err := ce.commitLog.Record(height, blkProp.blkHash); err != nil {
			return err
		}
		defer func() {
			if !clearIntent {
				return
			}
			if clearErr := ce.commitLog.Clear(); clearErr != nil {
				ce.log.Warn("Failed to clear commit intent", "error", clearErr)
			}
		}()
	}

	if err = ce.blockStore.Store(blkProp.blk, ce.state.commitInfo); err != nil {
		return err
	}

	if err = ce.blockStore.StoreResults(blkProp.blkHash, ce.state.blockRes.txResults); err != nil {
		return err
	}

	if err = ce.blockStore.Sync(); err != nil {
		return err
	}

	invokeCommitHook("after-blockstore")

	req := &ktypes.CommitRequest{
		Height:  height,
		AppHash: appHash,
		// To indicate if the node is syncing, used by the blockprocessor to decide if it should create snapshots.
		Syncing: ce.inSync.Load(),
	}
	if err = ce.blockProcessor.Commit(ctx, req); err != nil { // clears the mempool cache
		return err
	}
	invokeCommitHook("after-postgres")
	clearIntent = true

	// remove transactions from the mempool
	for idx, txn := range blkProp.blk.Txns {
		txHash := txn.HashCache()
		ce.mempool.Remove(txHash)

		ce.notifyTxSubscriber(txHash, ce.state.blockRes.txResults[idx])
	}

	mets.RecordCommit(ctx, time.Since(ce.state.tExecuted), height) // keep this before nextState()

	maxBlockSize := ce.ConsensusParams().MaxBlockSize
	// update the max block size in the mempool
	// This can result in the eviction of previously accepted transactions
	// to be rejected if the are larger than the new max block size.
	ce.mempool.CapMaxTxSize(maxBlockSize)

	// recheck the transactions in the mempool against the block just
	// committed; ce.state.lc still holds the previous one until nextState().
	ce.blockProcessor.RecheckTxs(ctx, height, blkProp.blk.Header.Timestamp)

	// should there be smaller limit to accommodate for the block serialization?
	sz, _ := ce.mempool.Size()
	if int64(sz) >= maxBlockSize {
		// mempool has enough txs to fill the block
		ce.mempoolReady.Store(true)
	}

	if !syncing {
		// With the state hashes, so that after an apphash mismatch the halted node's dump can
		// be compared with the other nodes' lines for the same height.
		ce.log.Info("Committed Block", append([]any{"height", height, "hash", blkProp.blkHash.String(),
			"appHash", appHash.String(), "numTxs", blkProp.blk.Header.NumTxns}, ce.stateHashFields()...)...)
	}

	// update and reset the state fields
	ce.nextState()

	// update the role of the node based on the final validator set at the end of the commit.
	ce.updateValidatorSetAndRole()

	// reset the catchup timer as we have successfully processed a new block proposal
	ce.catchupTicker.Reset(ce.catchupTimeout)

	return ctx.Err()
}

// nextState sets the lastCommit in state.lc from the current block proposal
// execution and commit results, resets the other state fields such as block
// proposal, block result, etc., and updates the status (stateInfo) to reflect
// the block that was just committed.
func (ce *ConsensusEngine) nextState() {
	ce.state.lc = &lastCommit{
		height:     ce.state.blkProp.height,
		blkHash:    ce.state.blkProp.blkHash,
		appHash:    ce.state.blockRes.appHash,
		blk:        ce.state.blkProp.blk,
		commitInfo: ce.state.commitInfo,
	}

	ce.resetState()
}

func (ce *ConsensusEngine) rollbackState(ctx context.Context) error {
	// Revert back any state changes occurred due to the current block
	if err := ce.blockProcessor.Rollback(ctx, ce.state.lc.height, ce.state.lc.appHash); err != nil {
		return err
	}

	ce.resetState()
	ce.stateInfo.hasBlock.Store(ce.state.lc.height)

	return nil
}

func (ce *ConsensusEngine) resetState() {
	ce.state.blkProp = nil
	ce.state.blockRes = nil
	ce.state.votes = make(map[string]*ktypes.VoteInfo)
	ce.state.commitInfo = nil
	if ce.state.leaderUpdate != nil {
		ce.state.leaderUpdate = nil
		ce.storeLeaderUpdates(nil) // clear the leader update once applied.
	}

	// update the stateInfo
	ce.stateInfo.mtx.Lock()
	ce.stateInfo.status = Committed
	ce.stateInfo.blkProp = nil
	ce.stateInfo.height = ce.state.lc.height
	ce.stateInfo.lastCommit = *ce.state.lc
	ce.stateInfo.mtx.Unlock()

	ce.stateInfo.hasBlock.Store(ce.state.lc.height)

	ce.cancelFnMtx.Lock()
	ce.blkExecCancelFn = nil
	ce.longRunningTxs = make([]ktypes.Hash, 0)
	ce.cancelFnMtx.Unlock()
}

// stateHashFields returns the component hashes of the last executed block (first 8 bytes of
// each) as log key-value pairs. On an apphash mismatch, comparing them across nodes shows which
// part of the state diverged.
func (ce *ConsensusEngine) stateHashFields() []any {
	if ce.blockProcessor == nil { // some unit tests build the engine without one
		return nil
	}
	sh := ce.blockProcessor.StateHashes()
	if sh == nil {
		return nil
	}
	return []any{"prevAppHash", sh.PrevApp[:8], "changesets", sh.Changeset[:8],
		"validatorset", sh.ValUpdates[:8], "accounts", sh.Accounts[:8],
		"txResults", sh.TxResults[:8], "params", sh.ParamUpdates[:8]}
}
