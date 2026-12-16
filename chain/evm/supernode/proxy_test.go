package supernode

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/ethereum/go-ethereum/rpc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"sentioxyz/sentio-core/common/jsonrpc"
)

// The filter methods are stateful on one chain node and cannot be served by proxying each call to
// whichever node the pool picks, so they are answered here as not supported.
func Test_proxyMiddleware_rejectsFilterMethods(t *testing.T) {
	// a nil pool: the rejection must come before anything is proxied
	handler := NewProxyMiddleware(nil)(func(context.Context, string, json.RawMessage) (any, error) {
		t.Fatal("reached the next middleware")
		return nil, nil
	})
	for _, method := range []string{
		"eth_newFilter",
		"eth_newBlockFilter",
		"eth_newPendingTransactionFilter",
		"eth_getFilterChanges",
		"eth_getFilterLogs",
		"eth_uninstallFilter",
		"ETH_NEWFILTER",
	} {
		_, err := handler(context.Background(), method, json.RawMessage(`[]`))
		var rpcErr rpc.Error
		require.ErrorAs(t, err, &rpcErr, method)
		assert.Equal(t, jsonrpc.MethodNotFoundErrorCode, rpcErr.ErrorCode(), method)
		assert.Contains(t, rpcErr.Error(), "the method "+method+" is not supported", method)
	}
}
