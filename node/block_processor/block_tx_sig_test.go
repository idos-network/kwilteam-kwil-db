package blockprocessor

import (
	"bytes"
	"context"
	"math/big"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/trufnetwork/kwil-db/core/crypto"
	"github.com/trufnetwork/kwil-db/core/crypto/auth"
	ktypes "github.com/trufnetwork/kwil-db/core/types"
	nodetypes "github.com/trufnetwork/kwil-db/node/types"
)

// ethUserTx is an execute tx signed the way kwil-cli signs for a user:
// secp256k1_ep, with the Ethereum address as Sender.
func ethUserTx(t *testing.T, signer auth.Signer, nonce uint64) *ktypes.Transaction {
	t.Helper()
	tx := &ktypes.Transaction{
		Body: &ktypes.TransactionBody{
			Description: "user tx",
			PayloadType: ktypes.PayloadTypeExecute,
			Payload:     []byte(`x`),
			Fee:         big.NewInt(0),
			Nonce:       nonce,
			ChainID:     "test",
		},
		Serialization: ktypes.DefaultSignedMsgSerType,
	}
	require.NoError(t, tx.Sign(signer))
	return tx
}

func genEthUserSigner(t *testing.T) auth.Signer {
	t.Helper()
	key, err := crypto.GeneratePrivateKey(crypto.KeyTypeSecp256k1)
	require.NoError(t, err)
	signer := auth.GetUserSigner(key)
	require.NotNil(t, signer)
	return signer
}

// badSigTxs returns txs that name user as Sender without a valid signature by
// user.
func badSigTxs(t *testing.T, user auth.Signer) (junkSig, otherKeySig, noBody *ktypes.Transaction) {
	t.Helper()

	// 65 bytes that are not a signature by user.
	junkSig = ethUserTx(t, user, 2)
	junkSig.Signature = &auth.Signature{
		Type: auth.EthPersonalSignAuth,
		Data: bytes.Repeat([]byte{0x01}, crypto.Secp256k1SignatureLength),
	}

	// A valid signature by another key over the same tx.
	otherKeySig = ethUserTx(t, genEthUserSigner(t), 3)
	otherKeySig.Sender = user.CompactID()

	// A block tx can be decoded without a body. It must fail, not panic.
	noBody = &ktypes.Transaction{
		Signature:     junkSig.Signature,
		Sender:        user.CompactID(),
		Serialization: ktypes.DefaultSignedMsgSerType,
	}

	return junkSig, otherKeySig, noBody
}

func execTestProcessor(t *testing.T) (*BlockProcessor, *countingTxApp) {
	bp := contextAuthTestProcessor(t)
	app := &countingTxApp{}
	bp.txapp = app
	bp.db = &execTestDB{}
	bp.accounts = execTestAccounts{}
	bp.validators = newValidatorStore(nil)
	bp.migrator = execTestMigrator{}
	return bp, app
}

func executeTestBlock(t *testing.T, bp *BlockProcessor, height int64, txs ...*ktypes.Transaction) *ktypes.BlockExecResult {
	t.Helper()
	blk := ktypes.NewBlock("test", height, ktypes.Hash{}, ktypes.Hash{}, ktypes.Hash{}, ktypes.Hash{}, time.Unix(1_000_000, 0), txs)

	// The proposer is another node: this processor acts as a follower.
	_, leader := genNodeKeyAndSigner(t)
	res, err := bp.ExecuteBlock(context.Background(), &ktypes.BlockExecRequest{
		Height:   height,
		Block:    blk,
		BlockID:  blk.Hash(),
		Proposer: leader.PubKey(),
	}, false)
	require.NoError(t, err)
	require.Len(t, res.TxResults, len(txs))
	return res
}

// A follower must not execute a block tx whose Sender is a user
// (or any user) when the signature does not verify for that Sender. The tx
// fails; the block and the honestly signed tx still run.
func TestExecuteBlockFailsTxWithInvalidSignature(t *testing.T) {
	user := genEthUserSigner(t)
	honest := ethUserTx(t, user, 1)
	junkSig, otherKeySig, noBody := badSigTxs(t, user)

	bp, app := execTestProcessor(t)
	res := executeTestBlock(t, bp, 1, junkSig, otherKeySig, noBody, honest)

	for i, name := range []string{"junk signature", "signature by another key", "no body"} {
		require.Equal(t, uint32(ktypes.CodeInvalidSignature), res.TxResults[i].Code, name)
		require.Contains(t, res.TxResults[i].Log, "failed to verify block tx", name)
	}
	require.Equal(t, uint32(ktypes.CodeOk), res.TxResults[3].Code)
	require.Equal(t, []ktypes.Hash{honest.Hash()}, app.executed, "a tx with an invalid signature must not be executed")
}

// ethUserTxForChain is ethUserTx signed for chainID.
func ethUserTxForChain(t *testing.T, signer auth.Signer, chainID string, nonce uint64) *ktypes.Transaction {
	t.Helper()
	tx := ethUserTx(t, signer, nonce)
	tx.Body.ChainID = chainID
	require.NoError(t, tx.Sign(signer))
	return tx
}

func checkTestTx(bp *BlockProcessor, tx *ktypes.Transaction) error {
	return bp.checkTx(context.Background(), &mockTx{}, nodetypes.NewTx(tx), 1, time.Unix(1_000_000, 0), false)
}

// IDOS-143, IDOS-114: a follower must not execute a block tx validly signed by
// a user for another chain (e.g. replayed from a testnet by the proposer), or
// for no chain, which would be valid on every chain. The tx fails; the block
// and the tx for this chain still run.
func TestExecuteBlockFailsTxForOtherChain(t *testing.T) {
	user := genEthUserSigner(t)
	otherChain := ethUserTxForChain(t, user, "other-chain", 1)
	noChain := ethUserTxForChain(t, user, "", 2)
	thisChain := ethUserTxForChain(t, user, "test", 3)

	bp, app := execTestProcessor(t)
	res := executeTestBlock(t, bp, 1, otherChain, noChain, thisChain)

	require.Equal(t, uint32(ktypes.CodeWrongChain), res.TxResults[0].Code)
	require.Contains(t, res.TxResults[0].Log, "wrong chain ID: other-chain")
	require.Equal(t, uint32(ktypes.CodeWrongChain), res.TxResults[1].Code)
	require.Contains(t, res.TxResults[1].Log, "wrong chain ID: transaction has no chain ID")
	require.Equal(t, uint32(ktypes.CodeOk), res.TxResults[2].Code)
	require.Equal(t, []ktypes.Hash{thisChain.Hash()}, app.executed,
		"a tx for another chain or for no chain must not be executed")
}

// IDOS-114: a signed tx is valid on the chain it names only. Each of two
// chains admits and executes the tx signed for it, and rejects the same
// user's tx signed for the other chain or for no chain.
func TestSignedTxIsNotReplayableAcrossChains(t *testing.T) {
	user := genEthUserSigner(t)
	forA := ethUserTxForChain(t, user, "chain-a", 1)
	forB := ethUserTxForChain(t, user, "chain-b", 1)
	noChain := ethUserTxForChain(t, user, "", 1)

	for _, c := range []struct {
		chainID    string
		own, other *ktypes.Transaction
	}{
		{"chain-a", forA, forB},
		{"chain-b", forB, forA},
	} {
		bp, app := execTestProcessor(t)
		bp.chainCtx.ChainID = c.chainID

		require.NoError(t, checkTestTx(bp, c.own), c.chainID)
		require.ErrorIs(t, checkTestTx(bp, c.other), ktypes.ErrWrongChain, c.chainID)
		require.ErrorIs(t, checkTestTx(bp, noChain), ktypes.ErrWrongChain, c.chainID)

		res := executeTestBlock(t, bp, 1, c.other, noChain, c.own)
		require.Equal(t, uint32(ktypes.CodeWrongChain), res.TxResults[0].Code, c.chainID)
		require.Equal(t, uint32(ktypes.CodeWrongChain), res.TxResults[1].Code, c.chainID)
		require.Equal(t, uint32(ktypes.CodeOk), res.TxResults[2].Code, c.chainID)
		require.Equal(t, []ktypes.Hash{c.own.Hash()}, app.executed, c.chainID)
	}
}
