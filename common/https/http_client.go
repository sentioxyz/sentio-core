package https

import (
	"net"
	"net/http"
	"time"

	"sentioxyz/sentio-core/common/envconf"
	"sentioxyz/sentio-core/common/monitoring"
)

var DefaultClient *http.Client

var (
	defaultMaxIdleConnsPerHost uint64
	defaultMaxIdleConns        uint64
	defaultTimeout             time.Duration
)

func init() {
	defaultMaxIdleConnsPerHost = envconf.LoadUInt64("MAX_IDLE_CONNS_PER_HOST", 2000)
	defaultMaxIdleConns = envconf.LoadUInt64("MAX_IDLE_CONNS", 2000)
	defaultTimeout = envconf.LoadDuration("DEFAULT_HTTP_TIMEOUT", time.Minute*10)
	DefaultClient = NewClient()
}

type config struct {
	maxIdleConnsPerHost int
	maxIdleConns        int
	timeout             time.Duration
	untrusted           bool
}

type Option func(*config)

func NewClient(opts ...Option) *http.Client {
	c := config{
		maxIdleConnsPerHost: int(defaultMaxIdleConnsPerHost),
		maxIdleConns:        int(defaultMaxIdleConns),
		timeout:             defaultTimeout,
	}
	for _, opt := range opts {
		opt(&c)
	}
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          c.maxIdleConns,
		MaxIdleConnsPerHost:   c.maxIdleConnsPerHost,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	client := &http.Client{Timeout: c.timeout}
	var roundTripper http.RoundTripper = transport
	if c.untrusted {
		dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second, Control: checkDialAddress}
		transport.DialContext = dialer.DialContext
		transport.Proxy = nil
		client.CheckRedirect = refuseRedirect
		roundTripper = untrustedErrorBodyFilter{next: transport}
	}
	client.Transport = monitoring.NewWrappedTraceRoundTripper(roundTripper)
	return client
}

// NewClientOrDefault returns DefaultClient when no option is given, and a new client built with the
// options otherwise.
func NewClientOrDefault(opts ...Option) *http.Client {
	if len(opts) == 0 {
		return DefaultClient
	}
	return NewClient(opts...)
}

func WithMaxIdleConns(maxIdleConns int) Option {
	return func(c *config) {
		c.maxIdleConns = maxIdleConns
	}
}

func WithMaxIdleConnsPerHost(maxIdleConnsPerHost int) Option {
	return func(c *config) {
		c.maxIdleConnsPerHost = maxIdleConnsPerHost
	}
}

func WithTimeout(timeout time.Duration) Option {
	return func(c *config) {
		c.timeout = timeout
	}
}
