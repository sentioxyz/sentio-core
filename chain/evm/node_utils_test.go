package evm

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckArchiveNodeRejectsUntrustedEndpoints(t *testing.T) {
	var reached bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":"0x1"}`))
	}))
	defer server.Close()

	for _, endpoint := range []string{
		"ws://127.0.0.1:1",
		"/var/run/node.sock",
		"stdio",
		server.URL, // a loopback address
	} {
		err := CheckArchiveNode(context.Background(), endpoint)
		require.Error(t, err, endpoint)
	}
	assert.False(t, reached)
}
