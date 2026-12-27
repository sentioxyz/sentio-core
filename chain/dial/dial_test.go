package dial

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"sentioxyz/sentio-core/common/safehttp"

	"github.com/ethereum/go-ethereum/rpc"
	"github.com/pkg/errors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type echoService struct {
	called atomic.Int32
}

func (s *echoService) Echo(text string) string {
	s.called.Add(1)
	return text
}

// newEchoServer starts a JSON-RPC server on a loopback address that serves test_echo over http and websocket.
func newEchoServer(t *testing.T) (httpURL, wsURL string, service *echoService) {
	service = &echoService{}
	server := rpc.NewServer()
	require.NoError(t, server.RegisterName("test", service))
	mux := http.NewServeMux()
	mux.Handle("/", server)
	mux.Handle("/ws", server.WebsocketHandler([]string{"*"}))
	httpServer := httptest.NewServer(mux)
	t.Cleanup(func() {
		httpServer.Close()
		server.Stop()
	})
	return httpServer.URL, "ws" + strings.TrimPrefix(httpServer.URL, "http") + "/ws", service
}

func callEcho(cli *rpc.Client) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second*5)
	defer cancel()
	var result string
	err := cli.CallContext(ctx, &result, "test_echo", "hello")
	return result, err
}

func Test_userSupplied(t *testing.T) {
	assert.False(t, Trusted().Restricted())

	// restricted unless explicitly lifted
	assert.True(t, userSupplied(false).Restricted())
	assert.Same(t, Trusted(), userSupplied(true))
	assert.Same(t, userSupplied(allowPrivate), UserSupplied())
}

func Test_check(t *testing.T) {
	for _, endpoint := range []string{
		"http://example.com",
		"https://example.com:8545/path?key=value",
		"ws://example.com/ws",
		"wss://example.com",
		"https://8.8.8.8",
	} {
		assert.NoErrorf(t, restricted.Check(endpoint), "endpoint %q", endpoint)
		assert.NoErrorf(t, trusted.Check(endpoint), "endpoint %q", endpoint)
	}

	// neither a network url nor a public address: fine for a trusted endpoint, refused for a user-supplied one
	for _, endpoint := range []string{
		"",
		"/var/run/node.ipc",
		"node.ipc",
		"stdio://",
		"stdio:",
		"file:///etc/hosts",
		"unix:///var/run/node.sock",
		"example.com:8545",
		"http://",
		"http://127.0.0.1:8545",
		"https://10.0.0.1",
		"ws://192.168.1.1:8546",
		"wss://[::1]:8546",
		"http://169.254.169.254/latest/meta-data",
	} {
		err := restricted.Check(endpoint)
		assert.Errorf(t, err, "endpoint %q", endpoint)
		assert.Truef(t, IsRejected(err), "endpoint %q: %v", endpoint, err)
		assert.NoErrorf(t, trusted.Check(endpoint), "endpoint %q", endpoint)
	}
}

func Test_isRejected(t *testing.T) {
	assert.False(t, IsRejected(nil))
	assert.False(t, IsRejected(errors.New("connection refused")))
	assert.False(t, IsRejected(context.DeadlineExceeded))
	assert.True(t, IsRejected(safehttp.ErrBlockedAddress))
	assert.True(t, IsRejected(safehttp.ErrInvalidURL))
	assert.True(t, IsRejected(errors.Wrapf(safehttp.ErrBlockedAddress, "dial to %s failed", "somewhere")))
}

func Test_dialRPCRefusesWhatIsNotANetworkURL(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second*5)
	defer cancel()
	// a JSON-RPC client would take these for the standard streams of the process and for the path of a local
	// socket
	for _, endpoint := range []string{"stdio://", "stdio:", "", "/var/run/node.ipc", "node.ipc"} {
		cli, err := restricted.DialRPC(ctx, endpoint)
		assert.Nilf(t, cli, "endpoint %q", endpoint)
		assert.ErrorIsf(t, err, safehttp.ErrInvalidURL, "endpoint %q", endpoint)
	}
}

func Test_dialRPCOverHTTP(t *testing.T) {
	httpURL, _, service := newEchoServer(t)
	ctx := context.Background()

	// a trusted endpoint may be at a loopback address
	cli, err := trusted.DialRPC(ctx, httpURL)
	require.NoError(t, err)
	defer cli.Close()
	result, err := callEcho(cli)
	require.NoError(t, err)
	assert.Equal(t, "hello", result)
	assert.EqualValues(t, 1, service.called.Load())

	// a user-supplied one is refused for its address already
	_, err = restricted.DialRPC(ctx, httpURL)
	assert.ErrorIs(t, err, safehttp.ErrBlockedAddress)

	// and connecting to it is refused whatever the check of the url says
	cli, err = rpc.DialOptions(ctx, httpURL, restricted.rpcOptions...)
	require.NoError(t, err)
	defer cli.Close()
	_, err = callEcho(cli)
	require.Error(t, err)
	assert.ErrorIs(t, err, safehttp.ErrBlockedAddress)
	assert.True(t, IsRejected(err))
	assert.EqualValues(t, 1, service.called.Load())
}

func Test_dialRPCOverWebsocket(t *testing.T) {
	_, wsURL, service := newEchoServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second*5)
	defer cancel()

	// a trusted endpoint may be at a loopback address
	cli, err := trusted.DialRPC(ctx, wsURL)
	require.NoError(t, err)
	defer cli.Close()
	result, err := callEcho(cli)
	require.NoError(t, err)
	assert.Equal(t, "hello", result)
	assert.EqualValues(t, 1, service.called.Load())

	// a user-supplied one is refused for its address already
	_, err = restricted.DialRPC(ctx, wsURL)
	assert.ErrorIs(t, err, safehttp.ErrBlockedAddress)

	// and connecting to it is refused whatever the check of the url says
	_, err = rpc.DialOptions(ctx, wsURL, restricted.rpcOptions...)
	require.Error(t, err)
	assert.ErrorIs(t, err, safehttp.ErrBlockedAddress)
	assert.True(t, IsRejected(err))
	assert.EqualValues(t, 1, service.called.Load())
}

func Test_newHTTPClient(t *testing.T) {
	var called atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called.Add(1)
	}))
	defer server.Close()

	cli := trusted.NewHTTPClient(time.Second * 5)
	assert.Equal(t, time.Second*5, cli.Timeout)
	resp, err := cli.Get(server.URL)
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.EqualValues(t, 1, called.Load())

	cli = restricted.NewHTTPClient(time.Second * 5)
	assert.Equal(t, time.Second*5, cli.Timeout)
	_, err = cli.Get(server.URL)
	require.Error(t, err)
	assert.ErrorIs(t, err, safehttp.ErrBlockedAddress)
	assert.EqualValues(t, 1, called.Load())
}
