package supernode

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/core/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"sentioxyz/sentio-core/common/jsonrpc"
	rg "sentioxyz/sentio-core/common/range"
)

// logsSpyStorage counts the log queries that reach the storage.
type logsSpyStorage struct {
	Storage
	calls *int
}

func (s logsSpyStorage) QueryLogs(ctx context.Context, where string, limit int, args ...any) ([]types.Log, error) {
	*s.calls++
	return nil, nil
}

func (s logsSpyStorage) QueryLogsBlockSQL(where string) string { return where }

func Test_standardMiddleware_proxyOnly(t *testing.T) {
	var storageCalls int
	h := jsonrpc.NewHandler("test", false, false, nil, nil, "")
	h.RegisterMiddleware(
		NewStandardMiddleware(
			137,
			newFakeSlotCache(100, 105),
			fakeRangeStore{r: rg.NewRange(0, 99)},
			logsSpyStorage{calls: &storageCalls},
		),
		// stands in for the proxy middleware behind the standard one
		func(next jsonrpc.MethodHandler) jsonrpc.MethodHandler {
			return func(ctx context.Context, method string, params json.RawMessage) (any, error) {
				return "proxied", nil
			}
		},
	)
	// marker is "" for none, "header" for the former "Proxy-Only: 1" header, or "label"/"label:false" for
	// the jsonrpc.ProxyOnlyLabel source label
	callWithError := func(method, params, marker string) (any, string) {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(
			`{"jsonrpc":"2.0","id":1,"method":"`+method+`","params":`+params+`}`))
		req.Header.Set("Content-Type", "application/json")
		switch marker {
		case "":
		case "label":
			req.Header.Set(jsonrpc.RequestSourceHeader, `{"Labels":{"`+jsonrpc.ProxyOnlyLabel+`":true}}`)
		case "label:false":
			req.Header.Set(jsonrpc.RequestSourceHeader, `{"Labels":{"`+jsonrpc.ProxyOnlyLabel+`":false}}`)
		case "header":
			req.Header.Set("Proxy-Only", "1")
		default:
			t.Fatalf("unknown marker %q", marker)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var resp struct {
			Result any
			Error  *struct{ Message string }
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		if resp.Error != nil {
			return resp.Result, resp.Error.Message
		}
		return resp.Result, ""
	}
	call := func(method, params, header string) any {
		result, errMsg := callWithError(method, params, header)
		require.Empty(t, errMsg)
		return result
	}

	// a storage-backed standard method: below the latest slot cache it reads the storage, unless the
	// request carries the proxy-only source label, which hands it to the next middleware instead
	const getLogsParams = `[{"fromBlock":"0x62","toBlock":"0x63"}]`
	assert.NotEqual(t, "proxied", call("eth_getLogs", getLogsParams, ""))
	assert.NotEqual(t, "proxied", call("eth_getLogs", getLogsParams, "label:false"))
	// the former Proxy-Only header no longer marks it
	assert.NotEqual(t, "proxied", call("eth_getLogs", getLogsParams, "header"))
	assert.Equal(t, 3, storageCalls)
	assert.Equal(t, "proxied", call("eth_getLogs", getLogsParams, "label"))
	assert.Equal(t, 3, storageCalls)

	// methods that need no storage, or have no chain node equivalent, are served here regardless
	assert.Equal(t, "0x89", call("eth_chainId", "[]", "label"))
	assert.Equal(t, "0x69", call("eth_blockNumber", "[]", "label"))
	latest := call("eth_getLatestBlockNumber", "[0]", "label")
	require.IsType(t, map[string]any{}, latest)
	assert.EqualValues(t, 105, latest.(map[string]any)["latest_block_number"])

	// a Proxy-Only range query still gets the head check: a range beyond the latest slot (105) is
	// rejected here instead of reaching chain nodes that have not seen those blocks yet
	for _, method := range []string{"eth_getLogs", "trace_filter"} {
		assert.Equal(t, "proxied", call(method, `[{"fromBlock":"0x64","toBlock":"0x69"}]`, "label"), method)
		_, errMsg := callWithError(method, `[{"fromBlock":"0x64","toBlock":"0x6a"}]`, "label")
		assert.Contains(t, errMsg, "block 106 is beyond the latest block 105", method)
		// tag bounds are resolved by the node itself
		assert.Equal(t, "proxied", call(method, `[{"fromBlock":"0x64","toBlock":"latest"}]`, "label"), method)
		assert.Equal(t, "proxied", call(method, `[{"fromBlock":"0x64"}]`, "label"), method)
	}
	// a by-hash query has no range to check
	assert.Equal(t, "proxied", call("eth_getLogs",
		`[{"blockHash":"0x0000000000000000000000000000000000000000000000000000000000000001"}]`, "label"))
	// single-block methods keep the node's null-for-future-block answer
	assert.Equal(t, "proxied", call("eth_getBlockByNumber", `["0x6a",false]`, "label"))
	assert.Equal(t, 3, storageCalls)
}

// A request source carrying jsonrpc.MaxRangeSpanLabel gets its range queries held to that span, whether
// they are served from the storage or, being Proxy-Only as well, handed on to the chain nodes.
func Test_standardMiddleware_maxRangeSpan(t *testing.T) {
	var storageCalls int
	var forwarded string // the params the chain nodes would get
	h := jsonrpc.NewHandler("test", false, false, nil, nil, "")
	h.RegisterMiddleware(
		NewStandardMiddleware(
			137,
			newFakeSlotCache(100, 105),
			fakeRangeStore{r: rg.NewRange(0, 99)},
			logsSpyStorage{calls: &storageCalls},
		),
		func(next jsonrpc.MethodHandler) jsonrpc.MethodHandler {
			return func(ctx context.Context, method string, params json.RawMessage) (any, error) {
				forwarded = string(params)
				return "proxied", nil
			}
		},
	)
	call := func(method, params, labels string) (any, string) {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(
			`{"jsonrpc":"2.0","id":1,"method":"`+method+`","params":`+params+`}`))
		req.Header.Set("Content-Type", "application/json")
		if labels != "" {
			req.Header.Set(jsonrpc.RequestSourceHeader, `{"Labels":{`+labels+`}}`)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var resp struct {
			Result any
			Error  *struct{ Message string }
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		if resp.Error != nil {
			return resp.Result, resp.Error.Message
		}
		return resp.Result, ""
	}
	const span3 = `"max_range_span":3`
	const proxyOnlySpan3 = `"proxy_only":true,` + span3

	for _, method := range []string{"eth_getLogs", "trace_filter"} {
		for _, tc := range []struct {
			params, labels, wantErr string
		}{
			// handed on to the chain nodes
			{`[{"fromBlock":"0x60","toBlock":"0x63"}]`, proxyOnlySpan3, ""},
			{`[{"fromBlock":"0x60","toBlock":"0x64"}]`, proxyOnlySpan3, "block span 4 of range [96, 100] exceeds the limit 3"},
			{`[{"fromBlock":"0x10","toBlock":"0x63"}]`, `"proxy_only":true`, ""},
			// a tag bound counts as the latest slot (105), "earliest" as block 0
			{`[{"fromBlock":"0x67","toBlock":"latest"}]`, proxyOnlySpan3, ""},
			{`[{"fromBlock":"0x67"}]`, proxyOnlySpan3, ""},
			{`[{"fromBlock":"0x64","toBlock":"latest"}]`, proxyOnlySpan3, "exceeds the limit 3"},
			{`[{"fromBlock":"0x64"}]`, proxyOnlySpan3, "exceeds the limit 3"},
			{`[{"fromBlock":"earliest","toBlock":"0x63"}]`, proxyOnlySpan3, "exceeds the limit 3"},
			{`[{}]`, proxyOnlySpan3, ""},
			// a tag only the node could resolve is rejected, as the range cannot be checked here
			{`[{"fromBlock":"finalized","toBlock":"latest"}]`, proxyOnlySpan3, `block tag "finalized" is not supported`},
			{`[{"fromBlock":"0x60","toBlock":"safe"}]`, proxyOnlySpan3, `block tag "safe" is not supported`},
			{`[{"fromBlock":"pending"}]`, proxyOnlySpan3, `block tag "pending" is not supported`},
			{`[{"fromBlock":"finalized","toBlock":"latest"}]`, `"proxy_only":true`, ""},
			// a span of 0 only admits a single block
			{`[{"fromBlock":"0x63","toBlock":"0x63"}]`, `"proxy_only":true,"max_range_span":0`, ""},
			{`[{"fromBlock":"0x62","toBlock":"0x63"}]`, `"proxy_only":true,"max_range_span":0`, "exceeds the limit 0"},
			// the head check comes first
			{`[{"fromBlock":"0x60","toBlock":"0x6a"}]`, proxyOnlySpan3, "block 106 is beyond the latest block 105"},
			// nothing goes on unresolved: a range that starts beyond the latest slot or is reversed against
			// it could be a valid, wider one at a node whose head is further on
			{`[{"fromBlock":"0x6a","toBlock":"latest"}]`, proxyOnlySpan3, "block 106 is beyond the latest block 105"},
			{`[{"fromBlock":"0x6a"}]`, proxyOnlySpan3, "block 106 is beyond the latest block 105"},
			{`[{"fromBlock":"0x6a","toBlock":"latest"}]`, `"proxy_only":true,"max_range_span":0`, "block 106 is beyond the latest block 105"},
			{`[{"fromBlock":"0x63","toBlock":"0x60"}]`, proxyOnlySpan3, "toBlock 96 cannot be less than fromBlock 99"},
			{`[{"fromBlock":"latest","toBlock":"0x60"}]`, proxyOnlySpan3, "toBlock 96 cannot be less than fromBlock 105"},
			// without the label such ranges are still the node's to judge
			{`[{"fromBlock":"0x6a","toBlock":"latest"}]`, `"proxy_only":true`, ""},
			{`[{"fromBlock":"0x63","toBlock":"0x60"}]`, `"proxy_only":true`, ""},
		} {
			result, errMsg := call(method, tc.params, tc.labels)
			if tc.wantErr == "" {
				assert.Empty(t, errMsg, "%s %s", method, tc.params)
				assert.Equal(t, "proxied", result, "%s %s", method, tc.params)
			} else {
				assert.Contains(t, errMsg, tc.wantErr, "%s %s", method, tc.params)
			}
		}
	}
	_, errMsg := call("eth_getLogs",
		`[{"blockHash":"0x0000000000000000000000000000000000000000000000000000000000000001"}]`, proxyOnlySpan3)
	assert.Empty(t, errMsg)
	assert.Zero(t, storageCalls)

	// what is handed on is the range that was checked, as block numbers: a node whose head is beyond
	// the latest slot (105) must not run a wider one. The rest of the filter is kept.
	for _, tc := range []struct{ params, want string }{
		{`[{"fromBlock":"0x67","toBlock":"latest","address":"0xdead"}]`, `[{"address":"0xdead","fromBlock":"0x67","toBlock":"0x69"}]`},
		{`[{"fromBlock":"0x67","topics":[null]}]`, `[{"fromBlock":"0x67","toBlock":"0x69","topics":[null]}]`},
		{`[{}]`, `[{"fromBlock":"0x69","toBlock":"0x69"}]`},
		{`[{"FROMBLOCK":"0x67","ToBlock":"latest"}]`, `[{"fromBlock":"0x67","toBlock":"0x69"}]`},
		{`[{"fromBlock":"0x60","toBlock":"0x63"}]`, `[{"fromBlock":"0x60","toBlock":"0x63"}]`},
	} {
		_, errMsg = call("eth_getLogs", tc.params, proxyOnlySpan3)
		assert.Empty(t, errMsg, tc.params)
		assert.JSONEq(t, tc.want, forwarded, tc.params)
	}
	_, errMsg = call("eth_getLogs", `[{"fromBlock":"earliest","toBlock":"0x2"}]`, proxyOnlySpan3)
	assert.Empty(t, errMsg)
	assert.JSONEq(t, `[{"fromBlock":"0x0","toBlock":"0x2"}]`, forwarded)
	// without the label the params go on untouched, tags included
	_, errMsg = call("eth_getLogs", `[{"fromBlock":"0x67","toBlock":"latest"}]`, `"proxy_only":true`)
	assert.Empty(t, errMsg)
	assert.Equal(t, `[{"fromBlock":"0x67","toBlock":"latest"}]`, forwarded)

	// served from the storage
	_, errMsg = call("eth_getLogs", `[{"fromBlock":"0x60","toBlock":"0x63"}]`, span3)
	assert.Empty(t, errMsg)
	assert.Equal(t, 1, storageCalls)
	_, errMsg = call("eth_getLogs", `[{"fromBlock":"0x5c","toBlock":"0x63"}]`, span3)
	assert.Contains(t, errMsg, "block span 7 of range [92, 99] exceeds the limit 3")
	_, errMsg = call("eth_getLogs", `[{"fromBlock":"0x5c","toBlock":"0x63"}]`, "")
	assert.Empty(t, errMsg)
	assert.Equal(t, 2, storageCalls)
	// a span of 0 only admits a single block, it does not lift the cap
	_, errMsg = call("eth_getLogs", `[{"fromBlock":"0x63","toBlock":"0x63"}]`, `"max_range_span":0`)
	assert.Empty(t, errMsg)
	_, errMsg = call("eth_getLogs", `[{"fromBlock":"0x62","toBlock":"0x63"}]`, `"max_range_span":0`)
	assert.Contains(t, errMsg, "block span 1 of range [98, 99] exceeds the limit 0")
	assert.Equal(t, 3, storageCalls)
	// a tag other than latest falls through to the chain nodes unless the source caps the span
	result, errMsg := call("eth_getLogs", `[{"fromBlock":"0x0","toBlock":"finalized"}]`, "")
	assert.Empty(t, errMsg)
	assert.Equal(t, "proxied", result)
	_, errMsg = call("eth_getLogs", `[{"fromBlock":"0x0","toBlock":"finalized"}]`, span3)
	assert.Contains(t, errMsg, `block tag "finalized" is not supported`)
	// a single-block query with such a tag still does
	result, errMsg = call("eth_getBlockByNumber", `["finalized",false]`, span3)
	assert.Empty(t, errMsg)
	assert.Equal(t, "proxied", result)
	assert.Equal(t, 3, storageCalls)
}

func Test_tightenRangeSpan(t *testing.T) {
	src := func(v any) jsonrpc.RequestSource {
		return jsonrpc.RequestSource{Labels: map[string]any{jsonrpc.MaxRangeSpanLabel: v}}
	}
	assert.Equal(t, rangeSpanCap{span: 10000, capped: true}, tightenRangeSpan(jsonrpc.RequestSource{}, 10000))
	assert.Equal(t, rangeSpanCap{}, tightenRangeSpan(jsonrpc.RequestSource{}, 0))
	// the label tightens the cap, and caps a query that has none
	assert.Equal(t, rangeSpanCap{span: 100, capped: true, fromSource: true}, tightenRangeSpan(src(float64(100)), 10000))
	assert.Equal(t, rangeSpanCap{span: 100, capped: true, fromSource: true}, tightenRangeSpan(src(float64(100)), 0))
	// down to 0, which is a cap and not the lack of one
	assert.Equal(t, rangeSpanCap{span: 0, capped: true, fromSource: true}, tightenRangeSpan(src(float64(0)), 10000))
	assert.Equal(t, rangeSpanCap{span: 0, capped: true, fromSource: true}, tightenRangeSpan(src(float64(0)), 0))
	// but never widens it
	assert.Equal(t, rangeSpanCap{span: 10000, capped: true, fromSource: true}, tightenRangeSpan(src(float64(1e9)), 10000))
	// anything but a non-negative integer is ignored
	for _, v := range []any{true, "100", float64(-1), 1.5} {
		assert.Equal(t, rangeSpanCap{span: 10000, capped: true}, tightenRangeSpan(src(v), 10000), "%v", v)
	}
}
