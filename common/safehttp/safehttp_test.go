package safehttp

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func Test_IsPublicAddr(t *testing.T) {
	testcases := []struct {
		addr   string
		public bool
	}{
		// public
		{"1.1.1.1", true},
		{"8.8.8.8", true},
		{"100.63.255.255", true},
		{"100.128.0.0", true},
		{"172.15.255.255", true},
		{"172.32.0.0", true},
		{"192.0.1.1", true},
		{"198.17.255.255", true},
		{"198.20.0.0", true},
		{"223.255.255.255", true},
		{"2606:4700:4700::1111", true},
		{"2001:4860:4860::8888", true},
		{"::ffff:8.8.8.8", true},

		// unspecified, loopback, link-local, multicast, broadcast
		{"0.0.0.0", false},
		{"127.0.0.1", false},
		{"127.255.255.254", false},
		{"169.254.169.254", false},
		{"224.0.0.1", false},
		{"239.255.255.255", false},
		{"255.255.255.255", false},
		{"::", false},
		{"::1", false},
		{"fe80::1", false},
		{"fe80::1%eth0", false},
		{"ff02::1", false},

		// private and unique-local
		{"10.0.0.1", false},
		{"10.255.255.255", false},
		{"172.16.0.1", false},
		{"172.31.255.255", false},
		{"192.168.1.1", false},
		{"fc00::1", false},
		{"fd12:3456:789a::1", false},

		// other special-purpose ranges
		{"0.1.2.3", false},
		{"100.64.0.1", false},
		{"100.127.255.255", false},
		{"192.0.0.1", false},
		{"192.0.2.1", false},
		{"198.18.0.1", false},
		{"198.19.255.255", false},
		{"198.51.100.1", false},
		{"203.0.113.1", false},
		{"240.0.0.1", false},
		{"::7f00:1", false},
		{"::808:808", false},
		{"64:ff9b::a00:1", false},
		{"64:ff9b::808:808", false},
		{"64:ff9b:1::1", false},
		{"100::1", false},
		{"2001::1", false},
		{"2001:db8::1", false},
		{"2002:a00:1::1", false},
		{"fec0::1", false},

		// IPv4-mapped IPv6 is judged as the IPv4 address
		{"::ffff:127.0.0.1", false},
		{"::ffff:10.0.0.1", false},
		{"::ffff:169.254.169.254", false},
		{"::ffff:100.64.0.1", false},
	}
	for _, tc := range testcases {
		assert.Equalf(t, tc.public, IsPublicAddr(netip.MustParseAddr(tc.addr)), "addr %s", tc.addr)
	}
	assert.False(t, IsPublicAddr(netip.Addr{}))
}

func Test_Control(t *testing.T) {
	assert.NoError(t, Control("tcp4", "8.8.8.8:443", nil))
	assert.NoError(t, Control("tcp6", "[2606:4700:4700::1111]:443", nil))

	assert.ErrorIs(t, Control("tcp4", "127.0.0.1:80", nil), ErrBlockedAddress)
	assert.ErrorIs(t, Control("tcp4", "10.1.2.3:8545", nil), ErrBlockedAddress)
	assert.ErrorIs(t, Control("tcp4", "169.254.169.254:80", nil), ErrBlockedAddress)
	assert.ErrorIs(t, Control("tcp6", "[::1]:80", nil), ErrBlockedAddress)
	assert.ErrorIs(t, Control("tcp6", "[fe80::1%eth0]:80", nil), ErrBlockedAddress)
	assert.ErrorIs(t, Control("tcp6", "[::ffff:10.0.0.1]:80", nil), ErrBlockedAddress)
	// not an address at all, or not a network that leads to a remote host
	assert.ErrorIs(t, Control("tcp4", "localhost:80", nil), ErrBlockedAddress)
	assert.ErrorIs(t, Control("unix", "/var/run/some.sock", nil), ErrBlockedAddress)
	assert.ErrorIs(t, Control("udp4", "8.8.8.8:53", nil), ErrBlockedAddress)
}

func Test_clientRefusesLoopback(t *testing.T) {
	var called atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called.Add(1)
	}))
	defer server.Close()

	// the test server is reachable at all
	resp, err := server.Client().Get(server.URL)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.EqualValues(t, 1, called.Load())

	// but not for the restricted client
	_, err = NewClient(time.Second * 5).Get(server.URL)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrBlockedAddress)
	assert.EqualValues(t, 1, called.Load())
}

func Test_clientRefusesRedirectToNonPublicAddress(t *testing.T) {
	var targetCalled atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetCalled.Add(1)
	}))
	defer target.Close()

	var entryCalled atomic.Int32
	var redirect atomic.Bool
	redirect.Store(true)
	entry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		entryCalled.Add(1)
		if redirect.Load() {
			http.Redirect(w, r, target.URL, http.StatusFound)
		}
	}))
	defer entry.Close()

	// Stands in for a public server that answers with a redirect to a non-public address: the first hop is let
	// through although it is a loopback address, everything else is judged as usual.
	entryAddr := entry.Listener.Addr().String()
	control := func(network, address string, c syscall.RawConn) error {
		if address == entryAddr {
			return nil
		}
		return Control(network, address, c)
	}
	cli := &http.Client{Transport: newTransport(control), Timeout: time.Second * 5}

	_, err := cli.Get(entry.URL)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrBlockedAddress)
	assert.EqualValues(t, 1, entryCalled.Load())
	assert.EqualValues(t, 0, targetCalled.Load())

	// without the redirect the same client does get an answer from the first hop
	redirect.Store(false)
	resp, err := cli.Get(entry.URL)
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.EqualValues(t, 2, entryCalled.Load())
}

func Test_clientRefusesHostNameResolvingToNonPublicAddress(t *testing.T) {
	if _, err := net.LookupHost("localhost"); err != nil {
		t.Skipf("localhost does not resolve here: %v", err)
	}
	var called atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called.Add(1)
	}))
	defer server.Close()

	// nothing is wrong with the url itself, it is what the host name resolves to that gets refused
	serverURL := strings.Replace(server.URL, "127.0.0.1", "localhost", 1)
	require.Contains(t, serverURL, "localhost")
	require.NoError(t, CheckURL(serverURL, "http"))

	_, err := NewClient(time.Second * 5).Get(serverURL)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrBlockedAddress)
	// the address the host name resolved to is not disclosed
	assert.NotContains(t, err.Error(), "127.0.0.1")
	assert.NotContains(t, err.Error(), "::1")
	assert.EqualValues(t, 0, called.Load())
}

func Test_DialContext(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer listener.Close()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second*5)
	defer cancel()
	_, err = DialContext(ctx, "tcp", listener.Addr().String())
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrBlockedAddress)
}

func Test_transportHasNoProxy(t *testing.T) {
	assert.Nil(t, NewTransport().Proxy)
	assert.NotNil(t, NewTransport().DialContext)
}

func Test_CheckURL(t *testing.T) {
	schemes := []string{"http", "https"}

	assert.NoError(t, CheckURL("http://example.com", schemes...))
	assert.NoError(t, CheckURL("https://example.com:8545/path?key=value", schemes...))
	assert.NoError(t, CheckURL("HTTPS://example.com", schemes...))
	assert.NoError(t, CheckURL("https://user:password@example.com", schemes...))
	assert.NoError(t, CheckURL("https://8.8.8.8", schemes...))
	assert.NoError(t, CheckURL("https://[2606:4700:4700::1111]:443", schemes...))
	// a host name is not resolved here, connecting to it is what gets refused
	assert.NoError(t, CheckURL("http://localhost:8545", schemes...))
	assert.NoError(t, CheckURL("wss://example.com", "http", "https", "ws", "wss"))

	for _, rawURL := range []string{
		"",
		"example.com",
		"example.com:8545",
		"/var/run/node.ipc",
		"./node.ipc",
		"node.ipc",
		"stdio://",
		"stdio:",
		"file:///etc/hosts",
		"unix:///var/run/node.sock",
		"ftp://example.com",
		"gopher://example.com",
		"ws://example.com",
		"wss://example.com",
		"//example.com",
		"http://",
		"http:///path",
		"https://:8545",
		"http://exa mple.com",
		"http://[::1",
		"://example.com",
	} {
		assert.ErrorIsf(t, CheckURL(rawURL, schemes...), ErrInvalidURL, "url %q", rawURL)
	}

	for _, rawURL := range []string{
		"http://127.0.0.1",
		"http://127.0.0.1:8545",
		"http://10.0.0.1:8545/path",
		"http://169.254.169.254/latest/meta-data",
		"http://192.168.1.1",
		"http://0.0.0.0:80",
		"http://[::1]:8545",
		"http://[fd00::1]",
		"http://[::ffff:10.0.0.1]",
		"https://user:password@10.0.0.1",
	} {
		assert.ErrorIsf(t, CheckURL(rawURL, schemes...), ErrBlockedAddress, "url %q", rawURL)
	}
}
