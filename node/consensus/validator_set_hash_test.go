package consensus

import (
	"encoding/hex"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/trufnetwork/kwil-db/core/crypto"
	ktypes "github.com/trufnetwork/kwil-db/core/types"
	"github.com/trufnetwork/kwil-db/node/types"
)

func testValidator(identifier string, keyType crypto.KeyType, power int64) ktypes.Validator {
	return ktypes.Validator{
		AccountID: ktypes.AccountID{Identifier: []byte(identifier), KeyType: keyType},
		Power:     power,
	}
}

func hashOfValidators(validators ...ktypes.Validator) types.Hash {
	validatorSet := make(map[string]ktypes.Validator, len(validators))
	for _, validator := range validators {
		validatorSet[hex.EncodeToString(validator.Identifier)] = validator
	}
	return (&ConsensusEngine{validatorSet: validatorSet}).validatorSetHash()
}

func TestValidatorSetHashCoversEveryField(t *testing.T) {
	first := testValidator("validator-1", crypto.KeyTypeSecp256k1, 1)
	second := testValidator("validator-2", crypto.KeyTypeSecp256k1, 1)
	original := hashOfValidators(first, second)

	for name, changed := range map[string]ktypes.Validator{
		"identifier": testValidator("validator-3", crypto.KeyTypeSecp256k1, 1),
		"key type":   testValidator("validator-2", crypto.KeyTypeEd25519, 1),
		"power":      testValidator("validator-2", crypto.KeyTypeSecp256k1, 2),
	} {
		t.Run(name, func(t *testing.T) {
			require.NotEqual(t, original, hashOfValidators(first, changed))
		})
	}
}

func TestValidatorSetHashIgnoresInsertionOrder(t *testing.T) {
	first := testValidator("validator-1", crypto.KeyTypeSecp256k1, 1)
	second := testValidator("validator-2", crypto.KeyTypeEd25519, 2)
	third := testValidator("validator-3", crypto.KeyTypeSecp256k1, 3)
	original := hashOfValidators(first, second, third)

	// Go randomizes map iteration, so one comparison could pass by chance.
	for range 50 {
		require.Equal(t, original, hashOfValidators(third, first, second))
	}
}

func TestValidateBlockRejectsOtherValidatorSetOfSameSize(t *testing.T) {
	ce, _, _ := proposalTestEngine(t, time.Now().Add(-time.Second))
	otherEngine, _ := testEngineWithValidators(t, len(ce.validatorSet))

	nextBlock := func(validatorSetHash types.Hash) *ktypes.Block {
		return ktypes.NewBlock(testChainID, 4, ce.state.lc.blkHash, ce.state.lc.appHash, validatorSetHash,
			ce.ConsensusParams().Hash(), time.Now(), nil)
	}

	require.NoError(t, ce.validateBlock(nextBlock(ce.validatorSetHash())))
	require.ErrorContains(t, ce.validateBlock(nextBlock(otherEngine.validatorSetHash())), "validator set hash mismatch")
}
