package sol

import (
	"context"
	"net/http"
	"net/url"
	"reflect"
	"sentioxyz/sentio-core/chain/clientpool"
	"sentioxyz/sentio-core/common/envconf"
	"sentioxyz/sentio-core/common/https"
	"sentioxyz/sentio-core/common/utils"
	"time"

	"github.com/gagliardetto/solana-go"
	"github.com/gagliardetto/solana-go/rpc"
	"github.com/gagliardetto/solana-go/rpc/jsonrpc"
	"github.com/pkg/errors"
)

type ClientConfig struct {
	clientpool.JSONRPCConfig `yaml:",inline"`
}

func (c ClientConfig) Trim() ClientConfig {
	methodTimeout := utils.CopyMap(c.MethodTimeout)
	utils.PutIfNotExist(methodTimeout, "getSlot", time.Second*3)
	utils.PutIfNotExist(methodTimeout, "getBlock", time.Second*10)
	utils.PutIfNotExist(methodTimeout, "getLatestBlockhash", time.Second*3)
	utils.PutIfNotExist(methodTimeout, "getBlockTime", time.Second*3)
	return ClientConfig{
		JSONRPCConfig: c.JSONRPCConfig.Trim(methodTimeout),
	}
}

func (c ClientConfig) GetName() string {
	return c.Endpoint
}

func (c ClientConfig) Equal(a ClientConfig) bool {
	return reflect.DeepEqual(c, a)
}

type Client struct {
	name       string
	config     ClientConfig
	httpClient *http.Client
	client     *rpc.Client

	notifier clientpool.UsedNotifier
}

// httpTimeout bounds every request this package sends, whatever method_timeout says: a per-method
// timeout longer than this is cut short here. getBlock on a block full of large transactions can
// take a node more than a minute to serialize as jsonParsed, so the ceiling is overridable.
var httpTimeout = envconf.LoadDuration("SENTIO_SOL_HTTP_TIMEOUT", 2*time.Minute, envconf.WithMinDuration(time.Second))

var httpClient = https.NewClient(https.WithTimeout(httpTimeout))

func NewClient(config ClientConfig, notifier clientpool.UsedNotifier) *Client {
	client := rpc.NewWithCustomRPCClient(
		jsonrpc.NewClientWithOpts(
			config.Endpoint,
			&jsonrpc.RPCClientOpts{HTTPClient: httpClient},
		),
	)
	return &Client{
		name:       clientpool.BuildPublicName(config.Endpoint),
		config:     config,
		httpClient: httpClient,
		client:     client,
		notifier:   notifier,
	}
}

func (c *Client) Init(ctx context.Context) (clientpool.Block, error) {
	latest, r := c.getLatest(ctx, "init")
	return latest, r.Err
}

func (c *Client) SubscribeLatest(ctx context.Context, ch chan<- clientpool.Block) {
	clientpool.Subscribe(
		ctx,
		time.Minute*5,
		make(chan clientpool.Block),
		c.config.KeepWatch,
		func(ctx context.Context) (clientpool.Block, error) {
			latest, r := c.getLatest(ctx, "subscribe")
			return latest, r.Err
		},
		nil,
		ch,
	)
}

var getLatestFinalizedSlotParam = rpc.M{
	"commitment": rpc.CommitmentFinalized,
}

func (c *Client) getLatest(ctx context.Context, src string) (clientpool.Block, clientpool.Result) {
	// getSlot(finalized) + getBlock may got error:
	// {
	//   "code": -32004,
	//   "message": "Block not available for slot 418612051"
	// }
	// the latest slot got by getSlot(finalized) may be valid after several seconds.
	//
	// so here use getLatestBlockhash + getBlockTime instead.

	src += ".getLatest"

	// first get latest block, without block time
	var latest *rpc.GetLatestBlockhashResult
	r := c.callContext(ctx, &latest, src, "getLatestBlockhash", getLatestFinalizedSlotParam)
	if r.Err != nil {
		return clientpool.Block{}, r
	}
	if latest == nil {
		return clientpool.Block{}, clientpool.Result{
			Err: errors.Errorf("getLatestBlockhash got nil"),
		}
	}

	// then get the block time
	var blockTime *solana.UnixTimeSeconds
	r = c.callContext(ctx, &blockTime, src, "getBlockTime", latest.Context.Slot)
	if r.Err != nil {
		return clientpool.Block{}, r
	}
	if blockTime == nil {
		return clientpool.Block{}, clientpool.Result{
			Err: errors.Errorf("getBlockTime got nil for block %d", latest.Context.Slot),
		}
	}

	return clientpool.Block{
		Number:    latest.Context.Slot,
		Hash:      latest.Value.Blockhash.String(),
		Timestamp: blockTime.Time(),
	}, clientpool.Result{}
}

func (c *Client) use(
	ctx context.Context,
	key string,
	fn func(ctx context.Context) clientpool.Result,
) clientpool.Result {
	startAt := time.Now()
	r := fn(ctx)
	c.notifier(key, time.Since(startAt), r.Err != nil)
	return r
}

func isBrokenError(err error) bool {
	if err == nil {
		return false
	}
	// A canceled or timed-out call says nothing about the endpoint's health: the caller gave up, or this
	// one request was too heavy for its deadline. Banning the endpoint for it takes every other caller
	// down with it, and the pool would go on to ban each remaining endpoint with the same dead context.
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var httpErr *jsonrpc.HTTPError
	if errors.As(err, &httpErr) {
		return httpErr.Code != http.StatusBadRequest && httpErr.Code != http.StatusNotFound
	}
	var rpcErr *jsonrpc.RPCError
	if errors.As(err, &rpcErr) {
		return false
	}
	return true
}

func isInvalidMethodError(err error) bool {
	if err == nil {
		return false
	}
	var rpcErr *jsonrpc.RPCError
	if errors.As(err, &rpcErr) {
		return rpcErr.Code == -32601
	}
	return false
}

type jsonError struct {
	*jsonrpc.RPCError
}

func (e *jsonError) Error() string {
	return e.RPCError.Message
}

func (e *jsonError) ErrorCode() int {
	return e.RPCError.Code
}

func (e *jsonError) ErrorData() any {
	return e.RPCError.Data
}

func buildResult(method string, err error) clientpool.Result {
	r := clientpool.Result{
		Err:    err,
		Broken: isBrokenError(err),
	}
	// gagliardetto's *jsonrpc.RPCError carries Code/Message/Data fields but does not
	// implement the ErrorCode()/ErrorData() methods (rpc.Error / rpc.DataError).
	// When this Result.Err is later handled by jsonrpc.Handler (which builds the
	// response via JSONErrorResponse using errors.As), those missing methods mean the
	// upstream Solana error code (e.g. -32601 method not found) and data are dropped and
	// the response falls back to the default -32000. Wrap it in a local jsonError that
	// implements those methods so the original code and data propagate to the client.
	var rpcErr *jsonrpc.RPCError
	if errors.As(err, &rpcErr) {
		r.Err = &jsonError{RPCError: rpcErr}
	}
	if isInvalidMethodError(err) {
		r.BrokenForTask = true
		r.AddTags = []string{clientpool.MethodNotSupportedTag(method)}
	}
	return r
}

func (c *Client) CallContext(
	ctx context.Context,
	result any,
	src string,
	method string,
	args ...any,
) clientpool.Result {
	if r := clientpool.CheckMethod(method, c.config.MethodBlackList, c.config.MethodWhiteList); r.Err != nil {
		return r
	}
	return c.callContext(ctx, result, src, method, args...)
}

func (c *Client) callContext(
	ctx context.Context,
	result any,
	src string,
	method string,
	args ...any,
) clientpool.Result {
	if timeout, has := c.config.MethodTimeout[method]; has && timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	return c.use(ctx, src+"."+method, func(ctx context.Context) (r clientpool.Result) {
		return buildResult(method, c.client.RPCCallForInto(ctx, result, method, args)).
			WithAuthorityVeto(method, c.config.MethodAuthority)
	})
}

func (c *Client) UseHTTPClient(
	ctx context.Context,
	svr string,
	src string,
	url *url.URL,
	fn func(ctx context.Context, endpoint string, cli *http.Client) clientpool.Result,
) clientpool.Result {
	endpoint := c.config.Endpoint
	if svr != "" {
		return clientpool.Result{
			BrokenForTask: true,
			Err:           errors.Errorf("svr %q not supported", svr),
		}
	}
	return c.use(ctx, src+".UseHTTPClient", func(ctx context.Context) (r clientpool.Result) {
		return fn(ctx, endpoint, c.httpClient)
	})
}

func (c *Client) GetName() string {
	return c.name
}

func (c *Client) Snapshot() any {
	return nil
}

type ClientPool struct {
	*clientpool.ClientPool[ClientConfig, *Client]
}

func NewClientPool(
	name string,
	notifier clientpool.Notifier[ClientConfig],
	confModifiers ...clientpool.ConfigModifier[ClientConfig],
) *ClientPool {
	return &ClientPool{
		ClientPool: clientpool.NewClientPool(
			name,
			func(config ClientConfig, notifier clientpool.UsedNotifier) (*Client, error) {
				return NewClient(config, notifier), nil
			},
			notifier,
			append(confModifiers, ClientConfig.Trim)...,
		),
	}
}
