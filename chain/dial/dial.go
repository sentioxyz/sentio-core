// Package dial connects to chain endpoints, with the network policy that fits whoever supplied the endpoint.
//
// An endpoint from the platform's own configuration is trusted: it may be anywhere, and usually is a private or
// cluster-internal address. An endpoint supplied by a user is not trusted: it must not be able to make the
// platform connect to private or cluster-internal addresses, so it has to be a network URL and connections to
// it, including the ones made while following a redirect, only go to public internet addresses.
package dial

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"sentioxyz/sentio-core/common/envconf"
	"sentioxyz/sentio-core/common/https"
	"sentioxyz/sentio-core/common/monitoring"
	"sentioxyz/sentio-core/common/safehttp"

	"github.com/ethereum/go-ethereum/rpc"
	"github.com/gorilla/websocket"
)

// AllowPrivateEnv is the environment variable that lifts the restriction on user-supplied endpoints, so that
// they are connected to like trusted ones. It is for deployments where such an endpoint legitimately is a
// private address: self-hosted installations, local development against a local node, integration tests.
const AllowPrivateEnv = "SENTIO_ALLOW_PRIVATE_CUSTOMIZED_ENDPOINT"

var allowPrivate = envconf.LoadBool(AllowPrivateEnv, false)

// userSchemes are the URL schemes a user-supplied endpoint may use. Anything else is refused, in particular
// what a JSON-RPC client would not take for a network address at all: it dials a URL without a scheme as the
// path of a local socket and "stdio" as the standard streams of the process.
var userSchemes = []string{"http", "https", "ws", "wss"}

// restrictedMaxIdleConns is the size of the idle connection pool for user-supplied endpoints, the same as the
// default of the HTTP client used for trusted endpoints.
const restrictedMaxIdleConns = 2000

// Dialer connects to chain endpoints. Use Trusted or UserSupplied to get one.
type Dialer struct {
	restricted bool
	// rpcOptions are the options a JSON-RPC client is dialed with.
	rpcOptions []rpc.ClientOption
	// transport is what the HTTP clients of a restricted dialer send their requests with.
	transport http.RoundTripper
}

var (
	trusted    = &Dialer{rpcOptions: []rpc.ClientOption{rpc.WithHTTPClient(https.DefaultClient)}}
	restricted = newRestricted()
)

func newRestricted() *Dialer {
	httpTransport := safehttp.NewTransport()
	httpTransport.MaxIdleConns = restrictedMaxIdleConns
	httpTransport.MaxIdleConnsPerHost = restrictedMaxIdleConns
	// traced like the requests of the HTTP client used for trusted endpoints
	transport := monitoring.NewWrappedTraceRoundTripper(httpTransport)
	httpClient := &http.Client{Transport: transport, Timeout: https.DefaultClient.Timeout}
	wsDialer := websocket.Dialer{
		// No proxy for the same reason the HTTP transport has none: the address judged when connecting has
		// to be the address of the endpoint.
		Proxy:            nil,
		NetDialContext:   safehttp.DialContext,
		HandshakeTimeout: 45 * time.Second,
		ReadBufferSize:   1024,
		WriteBufferSize:  1024,
		WriteBufferPool:  new(sync.Pool),
	}
	return &Dialer{
		restricted: true,
		rpcOptions: []rpc.ClientOption{rpc.WithHTTPClient(httpClient), rpc.WithWebsocketDialer(wsDialer)},
		transport:  transport,
	}
}

// Trusted returns the dialer for endpoints from the platform's own configuration. It connects anywhere.
func Trusted() *Dialer {
	return trusted
}

// UserSupplied returns the dialer for endpoints supplied by a user. It only accepts http(s) and ws(s) URLs and
// only connects to public internet addresses, unless AllowPrivateEnv is set, in which case it is Trusted.
func UserSupplied() *Dialer {
	return userSupplied(allowPrivate)
}

func userSupplied(allowPrivate bool) *Dialer {
	if allowPrivate {
		return trusted
	}
	return restricted
}

// Restricted reports whether the dialer only connects to public internet addresses.
func (d *Dialer) Restricted() bool {
	return d.restricted
}

// Check validates endpoint before anything connects to it. A restricted dialer wants a URL with one of the
// network schemes it supports and a host that is not a literal non-public address; an unrestricted one accepts
// everything. A non-nil error satisfies IsRejected.
//
// Passing the check does not mean the endpoint can be connected to: what a host name resolves to is only
// judged when connecting.
func (d *Dialer) Check(endpoint string) error {
	if !d.restricted {
		return nil
	}
	return safehttp.CheckURL(endpoint, userSchemes...)
}

// DialRPC checks endpoint and creates a JSON-RPC client for it that connects the way this dialer does.
func (d *Dialer) DialRPC(ctx context.Context, endpoint string) (*rpc.Client, error) {
	if err := d.Check(endpoint); err != nil {
		return nil, err
	}
	return rpc.DialOptions(ctx, endpoint, d.rpcOptions...)
}

// NewHTTPClient returns an HTTP client with the given timeout that connects the way this dialer does, for
// endpoints that are not talked to with a JSON-RPC client.
func (d *Dialer) NewHTTPClient(timeout time.Duration) *http.Client {
	if !d.restricted {
		return https.NewClient(https.WithTimeout(timeout))
	}
	return &http.Client{Transport: d.transport, Timeout: timeout}
}

// IsRejected reports whether err says that an endpoint was refused by a restricted dialer, either by Check or
// when connecting to it. Such a failure is not transient and is not a failure of the endpoint: only supplying
// another endpoint fixes it.
func IsRejected(err error) bool {
	return errors.Is(err, safehttp.ErrBlockedAddress) || errors.Is(err, safehttp.ErrInvalidURL)
}
