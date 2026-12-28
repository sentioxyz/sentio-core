package models

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"sentioxyz/sentio-core/service/processor/protos"
)

func TestCheckNetworkOverrides(t *testing.T) {
	assert.NoError(t, CheckNetworkOverrides(nil))
	assert.NoError(t, CheckNetworkOverrides([]*protos.NetworkOverride{
		{Chain: "1", Host: "https://eth.example.com"},
		{Chain: "10", Host: ""}, // ignored, like BuildNetworkOverrides does
	}))
	for _, host := range []string{"ws://eth.example.com", "eth.example.com", "/var/run/node.sock"} {
		err := CheckNetworkOverrides([]*protos.NetworkOverride{{Chain: "1", Host: host}})
		assert.Error(t, err, host)
	}
}
