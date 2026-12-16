package supernode

import (
	"context"
	"encoding/json"
	"fmt"
	"sentioxyz/sentio-core/chain/evm"
	"sentioxyz/sentio-core/common/jsonrpc"
	"sentioxyz/sentio-core/common/log"
	"sentioxyz/sentio-core/common/set"
	"strings"
	"time"

	"github.com/cenkalti/backoff/v4"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/pkg/errors"
)

func NewProxyMiddleware(client *evm.ClientPool) jsonrpc.Middleware {
	return func(next jsonrpc.MethodHandler) jsonrpc.MethodHandler {
		return func(ctx context.Context, method string, params json.RawMessage) (interface{}, error) {
			switch strings.ToLower(method) {
			case "eth_subscribe", "eth_unsubscribe":
				// Subscriptions are stateful and served locally by the subscribe middleware on
				// websocket sessions; a one-shot proxy call upstream can never deliver
				// notifications back, so reject explicitly instead of proxying.
				return nil, jsonrpc.NewJSONError(
					jsonrpc.MethodNotFoundErrorCode,
					fmt.Sprintf("the method %s is not proxied: notifications are not supported here", method),
					nil,
				)
			case "eth_newfilter", "eth_newblockfilter", "eth_newpendingtransactionfilter",
				"eth_getfilterchanges", "eth_getfilterlogs", "eth_uninstallfilter":
				// A filter is state kept by the one chain node that created it, while every call is
				// proxied to whichever node the pool picks: the calls that follow mostly miss it
				// ("filter not found"). And a filter's block range is only scanned when it is read,
				// by a call that carries nothing but its id, so no range limit can be put on it.
				// Callers poll eth_getLogs instead.
				return nil, jsonrpc.NewJSONError(
					jsonrpc.MethodNotFoundErrorCode,
					fmt.Sprintf("the method %s is not supported, use eth_getLogs instead", method),
					nil,
				)
			}
			args, err := jsonrpc.ParseParams(params)
			if err != nil {
				return nil, err
			}
			if strings.ToLower(method) == "eth_call" {
				// auto retry for eth_call
				const retries = 5
				const retryInterval = time.Second
				const timeoutInitial = time.Second * 5
				const timeoutMultiplier = 1.5
				_, logger := log.FromContext(ctx)
				timeout := timeoutInitial
				var result any
				err = backoff.RetryNotify(
					func() (err error) {
						callCtx, cancel := context.WithTimeout(ctx, timeout)
						defer cancel()
						result, err = jsonrpc.ProxyJSONRPCRequest(callCtx, method, args, client.ClientPool)
						timeout = time.Duration(float64(timeout) * timeoutMultiplier)
						var rpcErr rpc.Error
						if errors.As(err, &rpcErr) {
							return backoff.Permanent(err)
						}
						return err // http error || timeout || canceled || no valid client
					},
					backoff.WithContext(backoff.WithMaxRetries(backoff.NewConstantBackOff(retryInterval), retries), ctx),
					func(err error, duration time.Duration) {
						logger.Warnfe(err, "eth_call failed, will retry after %s", duration.String())
					})
				return result, err
			}
			// proxy the request
			return jsonrpc.ProxyJSONRPCRequest(ctx, method, args, client.ClientPool)
		}
	}
}

func NewForcedProxyMiddleware(client *evm.ClientPool, methods []string) jsonrpc.Middleware {
	methodSet := set.New[string](methods...)
	return func(next jsonrpc.MethodHandler) jsonrpc.MethodHandler {
		return func(ctx context.Context, method string, params json.RawMessage) (interface{}, error) {
			if methodSet.Contains(method) {
				args, err := jsonrpc.ParseParams(params)
				if err != nil {
					return nil, err
				}
				return jsonrpc.ProxyJSONRPCRequest(ctx, method, args, client.ClientPool)
			}
			return next(ctx, method, params)
		}
	}
}
