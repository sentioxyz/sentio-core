package manifest

import (
	"testing"

	"sentioxyz/sentio-core/chain/dial"

	"github.com/stretchr/testify/assert"
)

func Test_GetChainID(t *testing.T) {
	chainID, endpoint, err := GetChainID("mainnet", true)
	assert.NoError(t, err)
	assert.Equal(t, "1", chainID)
	assert.Equal(t, "", endpoint)

	// a url is a customized chain, with the url as its endpoint
	chainID, endpoint, err = GetChainID("https://example.com/rpc", false)
	assert.NoError(t, err)
	assert.Equal(t, CustomizedChainID, chainID)
	assert.Equal(t, "https://example.com/rpc", endpoint)

	_, _, err = GetChainID("not-a-network", true)
	assert.Error(t, err)
	assert.NotErrorIs(t, err, ErrInvalidCustomizedEndpoint)
}

// Test_GetChainIDRefusesNonPublicEndpoint checks that the url a manifest gives as its network, which is an
// endpoint supplied by a user, is not accepted when it is a non-public address.
func Test_GetChainIDRefusesNonPublicEndpoint(t *testing.T) {
	if !dial.UserSupplied().Restricted() {
		t.Skipf("%s is set", dial.AllowPrivateEnv)
	}
	for _, network := range []string{
		"http://127.0.0.1:8545",
		"http://10.0.0.1:8545",
		"https://192.168.1.1/rpc",
		"http://169.254.169.254/latest/meta-data",
		"http://[::1]:8545",
	} {
		_, _, err := GetChainID(network, true)
		assert.ErrorIsf(t, err, ErrInvalidCustomizedEndpoint, "network %q", network)
	}
}
