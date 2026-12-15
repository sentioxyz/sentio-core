package sol

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gagliardetto/solana-go/rpc/jsonrpc"
	"github.com/pkg/errors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIsBrokenError(t *testing.T) {
	testcases := []struct {
		name   string
		err    error
		broken bool
	}{
		{"nil", nil, false},
		{"canceled", context.Canceled, false},
		{"wrapped canceled", errors.Wrap(context.Canceled, "rpc call getBlock()"), false},
		{"deadline exceeded", context.DeadlineExceeded, false},
		{"wrapped deadline exceeded", errors.Wrap(context.DeadlineExceeded, "rpc call getBlock()"), false},
		{"rpc error", &jsonrpc.RPCError{Code: -32004, Message: "Block not available for slot 1"}, false},
		{"http 400", &jsonrpc.HTTPError{Code: http.StatusBadRequest}, false},
		{"http 404", &jsonrpc.HTTPError{Code: http.StatusNotFound}, false},
		{"http 429", &jsonrpc.HTTPError{Code: http.StatusTooManyRequests}, true},
		{"http 503", &jsonrpc.HTTPError{Code: http.StatusServiceUnavailable}, true},
		{"other", errors.New("connection refused"), true},
	}
	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.broken, isBrokenError(tc.err))
		})
	}
}

// The errors a real call returns when its context ends must be recognized as such, whatever wrapping the
// HTTP stack and the RPC client put around them.
func TestBuildResultOfEndedContext(t *testing.T) {
	release := make(chan struct{})
	svr := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		<-release
	}))
	defer svr.Close()
	defer close(release)
	cli := jsonrpc.NewClient(svr.URL)

	call := func(ctx context.Context) error {
		var result any
		return cli.CallForInto(ctx, &result, "getBlock", []any{1})
	}

	t.Run("canceled by the caller", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(50*time.Millisecond, cancel)
		err := call(ctx)
		require.Error(t, err)
		r := buildResult("getBlock", err)
		assert.False(t, r.Broken, "error: %v", err)
		assert.False(t, r.BrokenForTask)
	})

	t.Run("method timeout", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		err := call(ctx)
		require.Error(t, err)
		r := buildResult("getBlock", err)
		assert.False(t, r.Broken, "error: %v", err)
		assert.False(t, r.BrokenForTask)
	})
}
