// Package safehttp provides an HTTP client for URLs supplied by a user. A server-side request to such a URL must
// not be able to reach loopback, private or cluster-internal services, whatever the URL says, whatever its host
// resolves to and wherever the server answering it redirects to.
//
// The restriction is enforced when a connection is made (see Control), not by inspecting the URL: a host name
// can resolve to anything and can resolve differently the next time it is looked up.
package safehttp

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"syscall"
	"time"
)

var (
	// ErrBlockedAddress is returned, wrapped, when a connection to an address that is not a public internet
	// address is refused.
	ErrBlockedAddress = errors.New("address is not a public internet address")

	// ErrInvalidURL is returned, wrapped, by CheckURL.
	ErrInvalidURL = errors.New("invalid url")
)

// nonPublicPrefixes are the ranges that netip.Addr.IsGlobalUnicast accepts and netip.Addr.IsPrivate does not
// cover, but that still do not lead to a host on the public internet, or lead to an IPv4 host through an
// address that hides which one.
var nonPublicPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),       // "this network"
	netip.MustParsePrefix("100.64.0.0/10"),   // shared address space (carrier-grade NAT)
	netip.MustParsePrefix("192.0.0.0/24"),    // IETF protocol assignments
	netip.MustParsePrefix("192.0.2.0/24"),    // documentation (TEST-NET-1)
	netip.MustParsePrefix("198.18.0.0/15"),   // benchmarking
	netip.MustParsePrefix("198.51.100.0/24"), // documentation (TEST-NET-2)
	netip.MustParsePrefix("203.0.113.0/24"),  // documentation (TEST-NET-3)
	netip.MustParsePrefix("240.0.0.0/4"),     // reserved, includes the broadcast address
	netip.MustParsePrefix("::/96"),           // IPv4-compatible IPv6 (deprecated)
	netip.MustParsePrefix("64:ff9b::/96"),    // NAT64
	netip.MustParsePrefix("64:ff9b:1::/48"),  // local-use NAT64
	netip.MustParsePrefix("100::/64"),        // discard-only
	netip.MustParsePrefix("2001::/32"),       // Teredo
	netip.MustParsePrefix("2001:db8::/32"),   // documentation
	netip.MustParsePrefix("2002::/16"),       // 6to4
	netip.MustParsePrefix("fec0::/10"),       // site-local (deprecated)
}

// IsPublicAddr reports whether addr is an address of a host on the public internet. Loopback, link-local,
// private, unique-local, multicast, unspecified and the other special-purpose ranges are not.
func IsPublicAddr(addr netip.Addr) bool {
	// An IPv4-mapped IPv6 address is judged as the IPv4 address it stands for.
	addr = addr.Unmap().WithZone("")
	if !addr.IsValid() || !addr.IsGlobalUnicast() || addr.IsPrivate() {
		return false
	}
	for _, prefix := range nonPublicPrefixes {
		if prefix.Contains(addr) {
			return false
		}
	}
	return true
}

// Control is a net.Dialer.Control function that refuses every connection whose destination is not a public
// internet address, with an error wrapping ErrBlockedAddress.
//
// The dialer calls it after the host name was resolved and right before connecting, with the literal address
// about to be connected to, and does so for every connection. So it also covers the target of a redirect and a
// host name that resolves to a different address than when it was first looked at. This is what DialContext,
// NewTransport and NewClient rely on.
func Control(network, address string, _ syscall.RawConn) error {
	if !strings.HasPrefix(network, "tcp") {
		return fmt.Errorf("%w: network %s is not allowed", ErrBlockedAddress, network)
	}
	addrPort, err := netip.ParseAddrPort(address)
	if err != nil || !IsPublicAddr(addrPort.Addr()) {
		return ErrBlockedAddress
	}
	return nil
}

type (
	controlFunc     = func(network, address string, c syscall.RawConn) error
	dialContextFunc = func(ctx context.Context, network, address string) (net.Conn, error)
)

var dialContext = newDialContext(Control)

// DialContext connects to address like net.Dialer.DialContext does, but only if that is a public internet
// address or a host name that resolves to one. Otherwise the error wraps ErrBlockedAddress.
func DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	return dialContext(ctx, network, address)
}

func newDialContext(control controlFunc) dialContextFunc {
	dialer := &net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
		Control:   control,
	}
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dialer.DialContext(ctx, network, address)
		if errors.Is(err, ErrBlockedAddress) {
			// The error of the dialer names the address the host resolved to. That is a non-public address
			// here, and it is not disclosed to whoever supplied the host.
			return nil, fmt.Errorf("connecting to %s refused: %w", address, ErrBlockedAddress)
		}
		return conn, err
	}
}

// NewTransport returns an HTTP transport that only connects to public internet addresses. The caller may adjust
// the connection pool and timeout settings of the result, but must leave DialContext and Proxy alone.
func NewTransport() *http.Transport {
	return newTransport(Control)
}

func newTransport(control controlFunc) *http.Transport {
	return &http.Transport{
		// No proxy, not even the one from the environment: through a proxy the dialer connects to the proxy
		// and would judge the address of the proxy instead of the address of the destination.
		Proxy:                 nil,
		DialContext:           newDialContext(control),
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
}

// NewClient returns an HTTP client that only connects to public internet addresses. Redirects are followed,
// every hop being subject to the same restriction. A timeout of zero means no timeout.
func NewClient(timeout time.Duration) *http.Client {
	return &http.Client{Transport: NewTransport(), Timeout: timeout}
}

// CheckURL validates a URL supplied by a user before anything connects to it: its scheme must be one of
// allowedSchemes and it must name a host. An error wraps ErrInvalidURL, or ErrBlockedAddress if the host is a
// literal address that is not public.
//
// This makes sure the URL selects a network transport at all, which matters for a client that would otherwise
// take it for something else (the path of a local socket, say), and rejects the obvious cases early with a
// clear message. It is not what keeps a connection away from non-public addresses: only Control does that.
func CheckURL(rawURL string, allowedSchemes ...string) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidURL, err)
	}
	if u.Scheme == "" {
		return fmt.Errorf("%w %q: no scheme, use one of: %s", ErrInvalidURL, rawURL, strings.Join(allowedSchemes, ", "))
	}
	if !slices.Contains(allowedSchemes, strings.ToLower(u.Scheme)) {
		return fmt.Errorf("%w %q: scheme %q is not supported, use one of: %s",
			ErrInvalidURL, rawURL, u.Scheme, strings.Join(allowedSchemes, ", "))
	}
	host := u.Hostname()
	if host == "" {
		return fmt.Errorf("%w %q: no host", ErrInvalidURL, rawURL)
	}
	if addr, parseErr := netip.ParseAddr(host); parseErr == nil && !IsPublicAddr(addr) {
		return fmt.Errorf("%w: %s", ErrBlockedAddress, addr)
	}
	return nil
}
