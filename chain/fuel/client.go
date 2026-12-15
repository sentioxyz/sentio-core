package fuel

import (
	"context"
	"net/http"
	"net/url"
	"reflect"
	"sentioxyz/sentio-core/chain/clientpool"
	"sentioxyz/sentio-core/common/envconf"
	"sentioxyz/sentio-core/common/https"
	"sentioxyz/sentio-core/common/log"
	"sentioxyz/sentio-core/common/utils"
	"strings"
	"time"

	"github.com/pkg/errors"
	fuelGo "github.com/sentioxyz/fuel-go"
	"github.com/sentioxyz/fuel-go/types"
)

type ClientConfig struct {
	Endpoint            string            `json:"endpoint" yaml:"endpoint"`
	AdditionalEndpoints map[string]string `json:"additional_endpoints" yaml:"additional_endpoints"`
	KeepWatch           time.Duration     `json:"keep_watch" yaml:"keep_watch"`
	GetLatestTimeout    time.Duration     `json:"get_latest_timeout" yaml:"get_latest_timeout"`
	GetBlockTimeout     time.Duration     `json:"get_block_timeout" yaml:"get_block_timeout"`
}

func (c ClientConfig) Trim() ClientConfig {
	return ClientConfig{
		Endpoint:            strings.TrimSpace(c.Endpoint),
		AdditionalEndpoints: utils.MapMapNoError(c.AdditionalEndpoints, strings.TrimSpace),
		KeepWatch:           utils.Select(c.KeepWatch == 0, time.Second, c.KeepWatch),
		GetLatestTimeout:    utils.Select(c.GetLatestTimeout == 0, time.Second*3, c.GetLatestTimeout),
		GetBlockTimeout:     utils.Select(c.GetBlockTimeout == 0, time.Second*3, c.GetBlockTimeout),
	}
}

func (c ClientConfig) GetName() string {
	return c.Endpoint
}

func (c ClientConfig) Equal(a ClientConfig) bool {
	return reflect.DeepEqual(c, a)
}

var debugFuelClient = envconf.LoadBool("SENTIO_DEBUG_FUEL_CLIENT", false)

type Client struct {
	name       string
	config     ClientConfig
	httpClient *http.Client
	client     *fuelGo.Client

	notifier clientpool.UsedNotifier
}

var httpClient = https.NewClient(https.WithTimeout(time.Minute))

func NewClient(config ClientConfig, notifier clientpool.UsedNotifier) *Client {
	opts := []fuelGo.Options{fuelGo.WithHTTPClient(httpClient)}
	if debugFuelClient {
		_, logger := log.FromContext(context.Background(), "endpoint", config.Endpoint)
		opts = append(opts, fuelGo.WithLogger(logger))
	}
	return &Client{
		name:       clientpool.BuildPublicName(config.Endpoint),
		config:     config,
		httpClient: httpClient,
		client:     fuelGo.NewClient(config.Endpoint, opts...),
		notifier:   notifier,
	}
}

func (c *Client) Init(ctx context.Context) (clientpool.Block, error) {
	var latest clientpool.Block
	r := c.use(ctx, "init.getLatest", func(ctx context.Context) (r clientpool.Result) {
		latest, r = c._getLatest(ctx)
		return r
	})
	return latest, r.Err
}

func (c *Client) SubscribeLatest(ctx context.Context, ch chan<- clientpool.Block) {
	clientpool.Subscribe(
		ctx,
		time.Minute*5,
		make(chan clientpool.Block),
		c.config.KeepWatch,
		func(ctx context.Context) (clientpool.Block, error) {
			var latest clientpool.Block
			r := c.use(ctx, "subscribe.getLatest", func(ctx context.Context) (r clientpool.Result) {
				latest, r = c._getLatest(ctx)
				return r
			})
			return latest, r.Err
		},
		nil,
		ch,
	)
}

func IsQueryErrors(err error) bool {
	var queryErrors fuelGo.QueryErrors
	return errors.As(err, &queryErrors)
}

// isBrokenError reports whether err says the endpoint itself is unhealthy. A query error is the node
// answering, and a canceled or timed-out call says nothing about the endpoint: the caller gave up, or this
// one request was too heavy for its deadline. Banning the endpoint for either takes it away from every
// other caller, and the pool would go on to ban each remaining endpoint with the same dead context.
func isBrokenError(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	return !IsQueryErrors(err)
}

func (c *Client) _getLatest(ctx context.Context) (clientpool.Block, clientpool.Result) {
	callCtx, cancel := context.WithTimeout(ctx, c.config.GetLatestTimeout)
	defer cancel()
	latest, err := c.client.GetLatestBlockHeader(callCtx)
	if err != nil {
		return clientpool.Block{}, clientpool.Result{Err: err, Broken: isBrokenError(err)}
	}
	return clientpool.Block{
		Number:    uint64(latest.Height),
		Hash:      latest.Id.String(),
		Timestamp: latest.Time.Time,
	}, clientpool.Result{}
}

func (c *Client) _checkBlock(bn uint64, block *types.Block) error {
	if block == nil {
		return errors.Errorf("block %d not found", bn)
	}
	for j, txn := range block.Transactions {
		if txn.Status == nil {
			return errors.Errorf("transaction %d/%s in block %d miss status", j, txn.Id.String(), block.Height)
		}
	}
	return nil
}

func (c *Client) _getBlock(
	ctx context.Context,
	bn uint64,
	opt fuelGo.GetBlockOption,
) (*types.Block, clientpool.Result) {
	callCtx, cancel := context.WithTimeout(ctx, c.config.GetBlockTimeout)
	defer cancel()
	height := types.U32(bn)
	req := types.QueryBlockParams{Height: &height}
	blk, err := c.client.GetBlock(callCtx, req, opt)
	if err != nil {
		return nil, clientpool.Result{Err: err, Broken: isBrokenError(err)}
	}
	if err = c._checkBlock(bn, blk); err != nil {
		return nil, clientpool.Result{Err: err, BrokenForTask: true}
	}
	return blk, clientpool.Result{}
}

func (c *Client) _getBlocks(
	ctx context.Context,
	bns []uint64,
	opt fuelGo.GetBlockOption,
) ([]*types.Block, clientpool.Result) {
	callCtx, cancel := context.WithTimeout(ctx, c.config.GetBlockTimeout)
	defer cancel()
	req := utils.MapSliceNoError(bns, func(bn uint64) types.QueryBlockParams {
		height := types.U32(bn)
		return types.QueryBlockParams{Height: &height}
	})
	blocks, err := c.client.GetBlocks(callCtx, req, opt)
	if err != nil {
		return nil, clientpool.Result{Err: err, Broken: isBrokenError(err)}
	}
	for i, block := range blocks {
		if err = c._checkBlock(bns[i], block); err != nil {
			return nil, clientpool.Result{Err: err, BrokenForTask: true}
		}
	}
	return blocks, clientpool.Result{}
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

func (c *Client) GetBlock(
	ctx context.Context,
	src string,
	bn uint64,
	opt fuelGo.GetBlockOption,
) (*types.Block, clientpool.Result) {
	var block *types.Block
	r := c.use(ctx, src+".getBlock", func(ctx context.Context) (r clientpool.Result) {
		block, r = c._getBlock(ctx, bn, opt)
		return r
	})
	return block, r
}

func (c *Client) GetBlocks(
	ctx context.Context,
	src string,
	bns []uint64,
	opt fuelGo.GetBlockOption,
) ([]*types.Block, clientpool.Result) {
	var blocks []*types.Block
	r := c.use(ctx, src+".getBlocks", func(ctx context.Context) (r clientpool.Result) {
		blocks, r = c._getBlocks(ctx, bns, opt)
		return r
	})
	return blocks, r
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
		var has bool
		if endpoint, has = c.config.AdditionalEndpoints[svr]; !has {
			return clientpool.Result{
				BrokenForTask: true,
				Err:           errors.Errorf("svr %q not supported", svr),
			}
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
