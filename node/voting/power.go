package voting

// idOS (IDOS-55): limits on validator power. Upstream kwil-db relied on
// CometBFT, which capped the total power of the validator set at
// MaxInt64 / 8 (MaxTotalVotingPower), and had no limit of its own after it
// dropped CometBFT. Approved join requests could then take the total above
// MaxInt64. The sum wrapped to a negative number, so did the resolution
// threshold computed from it, and a single vote confirmed any resolution.

import (
	"errors"
	"fmt"
	"math"

	"github.com/trufnetwork/kwil-db/core/types"
)

// MaxTotalPower is the largest total power that SetValidatorPower lets the
// validator set reach. It is CometBFT's limit. The margin below MaxInt64 keeps
// arithmetic on the total, such as 2 × total, within int64.
const MaxTotalPower int64 = math.MaxInt64 / 8

// TotalPower returns the total power of validators. It returns an error
// instead of a total that doesn't fit in an int64, or if a power is negative.
func TotalPower(validators []*types.Validator) (int64, error) {
	var total int64
	for _, v := range validators {
		if v.Power < 0 {
			return 0, fmt.Errorf("validator %x has negative power %d", v.Identifier, v.Power)
		}
		if v.Power > math.MaxInt64-total {
			return 0, errors.New("total validator power overflows int64")
		}
		total += v.Power
	}
	return total, nil
}

// checkPowerIncrease returns an error if setting the validator with the
// encoded key (see encodePubKey) to power would take the total power of the
// set, counting the updates already made in this block, above MaxTotalPower.
// Setting a power at or below the validator's current one is always allowed,
// so that a set already above the limit can still be reduced. The caller must
// hold v.mtx.
func (v *VoteStore) checkPowerIncrease(key string, power int64) error {
	// Every other power, saturated at MaxTotalPower+1. Powers aren't negative,
	// so the result doesn't depend on the order of the map iteration.
	var others, current int64
	add := func(p int64) {
		if p > MaxTotalPower-others {
			others = MaxTotalPower + 1
			return
		}
		others += p
	}

	for _, val := range v.validatorSet {
		k := string(encodePubKey(val.Identifier, val.KeyType))
		if _, updated := v.valUpdates[k]; updated {
			continue // counted with the updates below
		}
		if k == key {
			current = val.Power
			continue
		}
		add(val.Power)
	}
	for k, val := range v.valUpdates {
		if k == key {
			current = val.Power
			continue
		}
		add(val.Power)
	}

	if power <= current {
		return nil
	}
	if power > MaxTotalPower-others {
		return fmt.Errorf("validator power %d would take the total validator power above the maximum of %d", power, MaxTotalPower)
	}
	return nil
}
