package https

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"syscall"

	"github.com/pkg/errors"

	"sentioxyz/sentio-core/common/envconf"
)

// allowPrivateUntrustedEndpoints lets clients built with WithUntrustedEndpoint reach non-public addresses.
// It exists for local stacks, where the chain node a processor points at runs on the same host or network.
var allowPrivateUntrustedEndpoints = envconf.LoadBool("SENTIO_UNTRUSTED_ENDPOINT_ALLOW_PRIVATE", false)

// nonPublicPrefixes are the ranges IsPublicAddr rejects on top of what netip.Addr classifies as
// non-global or private.
var nonPublicPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),     // "this network"
	netip.MustParsePrefix("100.64.0.0/10"), // carrier-grade NAT, also used by overlay networks
	netip.MustParsePrefix("192.0.0.0/24"),  // IETF protocol assignments
	netip.MustParsePrefix("198.18.0.0/15"), // benchmarking
	netip.MustParsePrefix("240.0.0.0/4"),   // reserved
	netip.MustParsePrefix("64:ff9b::/96"),  // NAT64, which maps onto IPv4 addresses
	netip.MustParsePrefix("64:ff9b:1::/48"),
}

// IsPublicAddr reports whether addr is a public unicast address: not loopback, link-local, multicast,
// unspecified, private (RFC 1918, RFC 4193) or one of the other ranges that never lead to the internet.
func IsPublicAddr(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() || addr.IsPrivate() {
		return false
	}
	for _, prefix := range nonPublicPrefixes {
		if prefix.Contains(addr) {
			return false
		}
	}
	return true
}

// CheckUntrustedEndpointURL checks the form of an endpoint that comes from a user: an absolute http or
// https URL with a host. Other schemes would make clients such as the go-ethereum rpc package pick
// another transport (websocket, IPC, stdio) that the HTTP client restrictions do not cover.
func CheckUntrustedEndpointURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return errors.Wrapf(err, "invalid endpoint %q", raw)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return errors.Errorf("invalid endpoint %q: only http and https endpoints are supported", raw)
	}
	if u.Hostname() == "" {
		return errors.Errorf("invalid endpoint %q: missing host", raw)
	}
	return nil
}

// WithUntrustedEndpoint hardens the client for endpoints that come from users, such as the custom RPC
// endpoint of a processor, so that they cannot be used to reach services inside the network the client
// runs in:
//
//   - it connects only to public addresses (see IsPublicAddr). The check runs on the address of every
//     connection, after DNS resolution, so neither a DNS answer nor a redirect can point it elsewhere;
//   - it does not follow redirects (the 3xx response is returned as it is) and ignores proxy settings;
//   - it drops the body of a non-2xx response unless the body is a small JSON document, so a server that
//     answers with something else cannot have its content echoed in the errors shown to users.
//
// SENTIO_UNTRUSTED_ENDPOINT_ALLOW_PRIVATE=true lifts the address check, for local stacks.
func WithUntrustedEndpoint() Option {
	return func(c *config) {
		c.untrusted = true
	}
}

func checkDialAddress(_, address string, _ syscall.RawConn) error {
	if allowPrivateUntrustedEndpoints {
		return nil
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return errors.Wrapf(err, "invalid dial address %q", address)
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return errors.Wrapf(err, "invalid dial address %q", address)
	}
	if !IsPublicAddr(addr) {
		return errors.New("connecting to a non-public address is not allowed")
	}
	return nil
}

func refuseRedirect(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

// maxKeptErrorBody is the largest non-2xx response body untrustedErrorBodyFilter keeps.
const maxKeptErrorBody = 4 << 10

// untrustedErrorBodyFilter empties the body of a non-2xx response unless it is a JSON document of at most
// maxKeptErrorBody bytes. JSON-RPC servers report errors that way (and some callers rely on reading them),
// while the plain-text error pages of other services are what could carry their content back to users.
type untrustedErrorBodyFilter struct {
	next http.RoundTripper
}

func (f untrustedErrorBodyFilter) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := f.next.RoundTrip(req)
	if err != nil || (resp.StatusCode >= 200 && resp.StatusCode < 300) {
		return resp, err
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxKeptErrorBody+1))
	_ = resp.Body.Close()
	if len(body) > maxKeptErrorBody || !isJSONDocument(body) {
		body = nil
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	resp.ContentLength = int64(len(body))
	resp.Header.Del("Content-Length")
	return resp, nil
}

func isJSONDocument(body []byte) bool {
	body = bytes.TrimSpace(body)
	return len(body) > 0 && (body[0] == '{' || body[0] == '[') && json.Valid(body)
}
