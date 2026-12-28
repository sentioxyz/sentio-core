package https

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIsPublicAddr(t *testing.T) {
	for addr, public := range map[string]bool{
		"8.8.8.8":                true,
		"1.1.1.1":                true,
		"2606:4700:4700::1111":   true,
		"127.0.0.1":              false,
		"10.1.2.3":               false,
		"172.16.0.1":             false,
		"192.168.1.1":            false,
		"169.254.169.254":        false,
		"100.64.0.1":             false,
		"0.0.0.0":                false,
		"0.1.2.3":                false,
		"198.18.0.1":             false,
		"240.0.0.1":              false,
		"255.255.255.255":        false,
		"224.0.0.1":              false,
		"::":                     false,
		"::1":                    false,
		"fe80::1":                false,
		"fd00::1":                false,
		"::ffff:10.0.0.1":        false,
		"::ffff:8.8.8.8":         true,
		"64:ff9b::a00:1":         false,
		"64:ff9b:1::a00:1":       false,
		"2001:4860:4860::8888":   true,
		"ff02::1":                false,
		"fe80::1%eth0":           false,
		"2606:4700:4700::1001%0": true,
	} {
		assert.Equal(t, public, IsPublicAddr(netip.MustParseAddr(addr)), addr)
	}
}

func TestCheckUntrustedEndpointURL(t *testing.T) {
	for raw, ok := range map[string]bool{
		"https://eth.example.com":             true,
		"http://eth.example.com:8545/rpc?k=v": true,
		"ws://eth.example.com":                false,
		"wss://eth.example.com":               false,
		"stdio":                               false,
		"/var/run/node.sock":                  false,
		"eth.example.com":                     false,
		"file:///etc/passwd":                  false,
		"http://":                             false,
		"http:///path":                        false,
		"://bad":                              false,
	} {
		err := CheckUntrustedEndpointURL(raw)
		assert.Equal(t, ok, err == nil, "%s: %v", raw, err)
	}
}

func TestUntrustedClientRefusesNonPublicAddress(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer server.Close()

	// the trusted client reaches the loopback server
	resp, err := NewClient().Get(server.URL)
	require.NoError(t, err)
	_ = resp.Body.Close()

	// the untrusted one refuses to connect
	_, err = NewClient(WithUntrustedEndpoint()).Get(server.URL)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "non-public address")
}

func TestUntrustedClientRefusesRedirect(t *testing.T) {
	var followed bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		followed = true
	}))
	defer target.Close()
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer redirector.Close()

	client := newUntrustedClientAllowingLoopback(t)
	resp, err := client.Post(redirector.URL, "application/json", nil)
	require.NoError(t, err)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusFound, resp.StatusCode)
	assert.False(t, followed)
}

func TestUntrustedClientFiltersErrorBody(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"2xx kept", http.StatusOK, "plain text", "plain text"},
		{"json-rpc error kept", http.StatusBadRequest, `{"jsonrpc":"2.0","id":1,"error":{"code":-32000}}`,
			`{"jsonrpc":"2.0","id":1,"error":{"code":-32000}}`},
		{"json array kept", http.StatusTooManyRequests, `[{"jsonrpc":"2.0"}]`, `[{"jsonrpc":"2.0"}]`},
		{"plain text dropped", http.StatusInternalServerError, "Code: 395. DB::Exception: secret", ""},
		{"html dropped", http.StatusBadGateway, "<html>internal</html>", ""},
		{"broken json dropped", http.StatusBadRequest, `{"jsonrpc":`, ""},
		{"large json dropped", http.StatusBadRequest, `{"a":"` + string(make([]byte, maxKeptErrorBody)) + `"}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			resp, err := newUntrustedClientAllowingLoopback(t).Get(server.URL)
			require.NoError(t, err)
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			assert.Equal(t, tc.status, resp.StatusCode)
			assert.Equal(t, tc.want, string(body))
		})
	}
}

// newUntrustedClientAllowingLoopback builds an untrusted client and lifts its address check for the test,
// so that the loopback test servers can exercise the rest of its behavior.
func newUntrustedClientAllowingLoopback(t *testing.T) *http.Client {
	t.Helper()
	allowPrivateUntrustedEndpoints = true
	t.Cleanup(func() { allowPrivateUntrustedEndpoints = false })
	return NewClient(WithUntrustedEndpoint())
}
