package evm

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"sentioxyz/sentio-core/chain/dial"

	"github.com/stretchr/testify/assert"
)

// Test_CheckArchiveNodeRefusesWhatUserEndpointsMustNotReach checks that the endpoint, which a user supplied, is
// dialed like every user-supplied endpoint: only a network url is accepted and a non-public address is not
// connected to.
func Test_CheckArchiveNodeRefusesWhatUserEndpointsMustNotReach(t *testing.T) {
	if !dial.UserSupplied().Restricted() {
		t.Skipf("%s is set", dial.AllowPrivateEnv)
	}
	var called atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called.Add(1)
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":"0x1"}`))
	}))
	defer server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second*30)
	defer cancel()
	for _, endpoint := range []string{
		server.URL,
		"http://10.0.0.1:8545",
		"http://169.254.169.254/latest/meta-data",
		"stdio://",
		"/var/run/node.ipc",
		"",
	} {
		err := CheckArchiveNode(ctx, endpoint)
		assert.Errorf(t, err, "endpoint %q", endpoint)
		assert.Truef(t, dial.IsRejected(err), "endpoint %q: %v", endpoint, err)
	}
	assert.EqualValues(t, 0, called.Load())
}
