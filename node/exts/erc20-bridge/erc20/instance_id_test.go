package erc20

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/trufnetwork/kwil-db/core/types"
)

func TestUUIDForChainAndEscrow(t *testing.T) {
	const (
		chain    = "hoodi"
		checksum = "0x9BD843A3ce718FE639e9968860B933b026784687"
	)
	want := uuidForChainAndEscrow(chain, checksum)

	t.Run("checksummed address keeps the id it had before normalization", func(t *testing.T) {
		require.Equal(t, types.NewUUIDV5WithNamespace(rewardExtUUIDNamespace, []byte(chain+checksum)), want)
		require.Equal(t, "dcc26399-2cfb-500f-81ff-2ab215b9d9d4", want.String())
	})

	t.Run("every spelling of one address gets the same id", func(t *testing.T) {
		for _, escrow := range []string{
			strings.ToLower(checksum),
			"0x" + strings.ToUpper(checksum[2:]),
			"0X" + checksum[2:],
			checksum[2:],
			strings.ToLower(checksum[2:]),
		} {
			require.Equal(t, want, uuidForChainAndEscrow(chain, escrow), escrow)
		}
	})

	t.Run("different chain or address gets a different id", func(t *testing.T) {
		require.NotEqual(t, want, uuidForChainAndEscrow("sepolia", checksum))
		require.NotEqual(t, want, uuidForChainAndEscrow(chain, "0x878d6aaeb6e746033f50b8dc268d54b4631554e7"))
	})

	t.Run("invalid address is hashed as given", func(t *testing.T) {
		for _, escrow := range []string{"", "0x", "not-an-address", checksum + "00", checksum[:40]} {
			require.Equal(t, types.NewUUIDV5WithNamespace(rewardExtUUIDNamespace, []byte(chain+escrow)),
				uuidForChainAndEscrow(chain, escrow), escrow)
		}
	})
}
