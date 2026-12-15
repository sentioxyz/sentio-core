package fuel

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sentioxyz/sentio-core/chain/clientpool"
	"testing"
	"time"

	"github.com/pkg/errors"
	fuelGo "github.com/sentioxyz/fuel-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func Test_IsQueryErrors(t *testing.T) {
	assert.True(t, IsQueryErrors(fuelGo.QueryErrors{
		{
			Message: "error",
		},
	}))
	assert.True(t, IsQueryErrors(fuelGo.QueryErrors{}))
	assert.True(t, IsQueryErrors(fuelGo.QueryErrors(nil)))
	assert.False(t, IsQueryErrors(nil))
	assert.False(t, IsQueryErrors(errors.New("normal")))
}

func Test_isBrokenError(t *testing.T) {
	testcases := []struct {
		name   string
		err    error
		broken bool
	}{
		{"canceled", context.Canceled, false},
		{"wrapped canceled", errors.Wrap(context.Canceled, "send request failed"), false},
		{"deadline exceeded", context.DeadlineExceeded, false},
		{"wrapped deadline exceeded", errors.Wrap(context.DeadlineExceeded, "send request failed"), false},
		{"query errors", fuelGo.QueryErrors{{Message: "error"}}, false},
		{"other", errors.New("connection refused"), true},
	}
	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.broken, isBrokenError(tc.err))
		})
	}
}

// The errors a real call returns when its context ends must be recognized as such, whatever wrapping the
// HTTP stack and the fuel client put around them.
func Test_resultOfEndedContext(t *testing.T) {
	release := make(chan struct{})
	svr := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		<-release
	}))
	defer svr.Close()
	defer close(release)

	notifier := func(string, time.Duration, bool) {}
	calls := map[string]func(ctx context.Context, c *Client) clientpool.Result{
		"getLatest": func(ctx context.Context, c *Client) clientpool.Result {
			_, r := c._getLatest(ctx)
			return r
		},
		"getBlock": func(ctx context.Context, c *Client) clientpool.Result {
			_, r := c._getBlock(ctx, 1, fuelGo.GetBlockOption{})
			return r
		},
		"getBlocks": func(ctx context.Context, c *Client) clientpool.Result {
			_, r := c._getBlocks(ctx, []uint64{1, 2}, fuelGo.GetBlockOption{})
			return r
		},
	}
	for name, call := range calls {
		t.Run(name+" canceled by the caller", func(t *testing.T) {
			timeout := time.Minute
			c := NewClient(ClientConfig{Endpoint: svr.URL, GetLatestTimeout: timeout, GetBlockTimeout: timeout}, notifier)
			ctx, cancel := context.WithCancel(context.Background())
			time.AfterFunc(50*time.Millisecond, cancel)
			r := call(ctx, c)
			require.Error(t, r.Err)
			assert.False(t, r.Broken, "error: %v", r.Err)
			assert.False(t, r.BrokenForTask)
		})
		t.Run(name+" timeout", func(t *testing.T) {
			timeout := 50 * time.Millisecond
			c := NewClient(ClientConfig{Endpoint: svr.URL, GetLatestTimeout: timeout, GetBlockTimeout: timeout}, notifier)
			r := call(context.Background(), c)
			require.Error(t, r.Err)
			assert.False(t, r.Broken, "error: %v", r.Err)
			assert.False(t, r.BrokenForTask)
		})
	}
}
