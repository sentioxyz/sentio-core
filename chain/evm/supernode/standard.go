package supernode

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/pkg/errors"
	"sentioxyz/sentio-core/chain/chain"
	"sentioxyz/sentio-core/chain/evm"
	"sentioxyz/sentio-core/common/envconf"
	"sentioxyz/sentio-core/common/jsonrpc"
	rg "sentioxyz/sentio-core/common/range"
	"sentioxyz/sentio-core/common/set"
	"sentioxyz/sentio-core/common/utils"
	"strings"
)

// A request marked by the proxy in front of the super node with the jsonrpc.ProxyOnlyLabel source label
// must not be served from the storage, which is shared with internal callers: for the standard Ethereum
// methods in proxyOnlyMethods, the ones that read the storage, the standard middleware hands it to the
// next middleware, which proxies it to the chain node. The rest are served here as usual: eth_chainId and
// eth_blockNumber need no storage, and the Sentio-specific methods have no chain node equivalent.

var proxyOnlyMethods = set.New(
	"eth_getBlockByNumber",
	"eth_getBlockByHash",
	"eth_getBlockReceipts",
	"eth_getLogs",
	"trace_filter",
)

func isProxyOnlyRequest(ctx context.Context, method string) bool {
	if !proxyOnlyMethods.Contains(method) {
		return false
	}
	ctxData := jsonrpc.GetCtxData(ctx)
	if ctxData == nil {
		return false
	}
	return ctxData.ReqSrc.BoolLabel(jsonrpc.ProxyOnlyLabel)
}

// checkProxyOnlyRange gives a Proxy-Only range query the checks queryWithCache gives every other one,
// since Proxy-Only only means "do not read the storage".
//
// The head check: a range reaching beyond the latest slot reaches beyond the chain nodes as well, and
// a Bor/geth node answers it with -32000 "invalid block range params", which the client pool takes for
// missing data: every node is then blacklisted for the call, which goes on to the lower priority
// external endpoints and keeps the pool downgraded.
//
// The span check, when the request source carries jsonrpc.MaxRangeSpanLabel: the nodes would scan the
// whole range otherwise. The range has to be known here for that, so "latest" (or a bound left out)
// is taken as the latest slot, "earliest" as block 0, and any other tag is rejected. The params
// returned are then the ones to hand on: they carry the range that was checked as explicit block
// numbers, so a node whose head is further on cannot run a wider one.
//
// A range that is reversed, or starts beyond the latest slot, is rejected here too.
//
// Without that label, by-hash queries, tag bounds and params the node should judge itself pass through
// unchecked and unchanged.
func (s *standardService) checkProxyOnlyRange(
	ctx context.Context,
	method string,
	params json.RawMessage,
) (json.RawMessage, error) {
	if method != "eth_getLogs" && method != "trace_filter" || s.slotCache == nil {
		return params, nil
	}
	var args []struct {
		BlockHash *common.Hash     `json:"blockHash"`
		FromBlock *rpc.BlockNumber `json:"fromBlock"`
		ToBlock   *rpc.BlockNumber `json:"toBlock"`
	}
	if json.Unmarshal(params, &args) != nil || len(args) == 0 || args[0].BlockHash != nil {
		return params, nil
	}
	spanCap := sourceRangeSpanCap(ctx, 0)
	toIsNumber := args[0].ToBlock != nil && *args[0].ToBlock >= 0
	if !toIsNumber && !spanCap.capped {
		return params, nil
	}
	r, err := s.slotCache.GetRange(ctx)
	if err != nil {
		return nil, err
	}
	if r.End == nil {
		return params, nil
	}
	if toIsNumber && uint64(*args[0].ToBlock) > *r.End {
		return nil, beyondLatestBlockError(uint64(*args[0].ToBlock), *r.End)
	}
	if !spanCap.capped {
		return params, nil
	}
	resolve := func(bound *rpc.BlockNumber) (uint64, error) {
		switch {
		case bound == nil || *bound == rpc.LatestBlockNumber:
			return *r.End, nil
		case *bound >= 0:
			return uint64(*bound), nil
		case *bound == rpc.EarliestBlockNumber:
			return 0, nil
		default:
			return 0, unsupportedTagError(*bound)
		}
	}
	from, err := resolve(args[0].FromBlock)
	if err != nil {
		return nil, err
	}
	to, err := resolve(args[0].ToBlock)
	if err != nil {
		return nil, err
	}
	// Nothing may go on unresolved: a range starting beyond the latest slot, or reversed against it,
	// could be a valid and wider one at a node whose head is further on.
	if from > *r.End {
		return nil, beyondLatestBlockError(from, *r.End)
	}
	if err := chain.CheckQuerySpan(from, to, spanCap.span); err != nil {
		return nil, err
	}
	return withBlockRange(params, from, to)
}

// withBlockRange returns the params of an eth_getLogs / trace_filter call with the bounds of its
// filter set to the given block numbers, everything else left as it is.
func withBlockRange(params json.RawMessage, from, to uint64) (json.RawMessage, error) {
	var list []json.RawMessage
	if err := json.Unmarshal(params, &list); err != nil || len(list) == 0 {
		return nil, errors.Errorf("invalid params")
	}
	var filter map[string]json.RawMessage
	if err := json.Unmarshal(list[0], &filter); err != nil || filter == nil {
		return nil, errors.Errorf("invalid params")
	}
	// the node matches the member names whatever their case, as the decoding above did
	for key := range filter {
		if strings.EqualFold(key, "fromBlock") || strings.EqualFold(key, "toBlock") {
			delete(filter, key)
		}
	}
	filter["fromBlock"] = json.RawMessage(`"` + hexutil.EncodeUint64(from) + `"`)
	filter["toBlock"] = json.RawMessage(`"` + hexutil.EncodeUint64(to) + `"`)
	var err error
	if list[0], err = json.Marshal(filter); err != nil {
		return nil, err
	}
	return json.Marshal(list)
}

type standardService struct {
	slotCache  chain.LatestSlotCache[*evm.Slot]
	rangeStore chain.RangeStore
	store      Storage
}

func NewStandardMiddleware(
	chainID uint64,
	slotCache chain.LatestSlotCache[*evm.Slot],
	rangeStore chain.RangeStore,
	store Storage,
) jsonrpc.Middleware {
	s := standardService{
		slotCache:  slotCache,
		rangeStore: rangeStore,
		store:      store,
	}
	return func(next jsonrpc.MethodHandler) jsonrpc.MethodHandler {
		return func(ctx context.Context, method string, params json.RawMessage) (result any, err error) {
			if isProxyOnlyRequest(ctx, method) {
				checked, err := s.checkProxyOnlyRange(ctx, method, params)
				if err != nil {
					return nil, err
				}
				return next(ctx, method, checked)
			}
			switch method {
			case "eth_chainId":
				result, err = fmt.Sprintf("0x%x", chainID), nil
			case "eth_getLatestBlockNumber":
				result, err = jsonrpc.CallMethod(s.GetLatestBlockNumber, ctx, params)
			case "eth_blockNumber":
				result, err = jsonrpc.CallMethod(s.BlockNumber, ctx, params)
			case "eth_getBlockHeaderByNumber":
				result, err = jsonrpc.CallMethod(s.GetBlockHeaderByNumber, ctx, params)
			case "eth_getBlockByNumber":
				result, err = jsonrpc.CallMethod(s.GetBlockByNumber, ctx, params)
			case "eth_getBlockByHash":
				result, err = jsonrpc.CallMethod(s.GetBlockByHash, ctx, params)
			case "eth_getBlockReceipts":
				result, err = jsonrpc.CallMethod(s.GetBlockReceipts, ctx, params)
			case "eth_getBlocksPacked":
				result, err = jsonrpc.CallMethod(s.GetBlocksPacked, ctx, params)
			case "eth_getLogs":
				result, err = jsonrpc.CallMethod(s.GetLogs, ctx, params)
			case "eth_getLogsEx":
				result, err = jsonrpc.CallMethod(s.GetLogsEx, ctx, params)
			case "eth_getLogsPacked":
				result, err = jsonrpc.CallMethod(s.GetLogsPacked, ctx, params)
			case "trace_filter":
				result, err = jsonrpc.CallMethod(s.TraceFilter, ctx, params)
			case "trace_filterEx":
				result, err = jsonrpc.CallMethod(s.TraceFilterEx, ctx, params)
			case "trace_filterPacked":
				result, err = jsonrpc.CallMethod(s.TraceFilterPacked, ctx, params)
			default:
				return next(ctx, method, params)
			}
			if err == nil || !errors.Is(err, jsonrpc.CallNextMiddleware) {
				return result, err
			}
			return next(ctx, method, params)
		}
	}
}

func (s *standardService) GetLatestBlockNumber(
	ctx context.Context,
	latestBlockNumberOver uint64,
) (evm.GetLatestBlockNumberResponse, error) {
	jsonrpc.GetCtxData(ctx).NotSlowRequest = true
	resp := evm.GetLatestBlockNumberResponse{APIVersion: evm.APIVersion}
	latest, err := s.slotCache.Wait(ctx, latestBlockNumberOver)
	if err != nil {
		return resp, err
	}
	resp.LatestBlockNumber = latest
	return resp, nil
}

func (s *standardService) BlockNumber(ctx context.Context) (hexutil.Uint64, error) {
	r, err := s.slotCache.GetRange(ctx)
	if err != nil {
		return 0, err
	}
	return (hexutil.Uint64)(*r.End), nil
}

func (s *standardService) GetBlockHeaderByNumber(
	ctx context.Context,
	blockNumber rpc.BlockNumber,
) (*evm.ExtendedHeader, error) {
	headers, err := queryWithCache(ctx, s.slotCache, nil, &blockNumber, nil, nil, 0, 0,
		func(st *evm.Slot) ([]evm.ExtendedHeader, error) {
			return []evm.ExtendedHeader{*st.Header}, nil
		},
		ignoreStoreLimit(chain.CheckRange(s.rangeStore, func(ctx context.Context, r rg.Range) ([]evm.ExtendedHeader, error) {
			return s.store.QueryBlocks(ctx, fmt.Sprintf("block_number = %d", r.Start))
		})),
		nil, // will not be used because hash always nil
	)
	if err != nil {
		return nil, err
	}
	if len(headers) == 0 {
		return nil, nil
	}
	return &headers[0], nil
}

func (s *standardService) GetBlockByNumber(
	ctx context.Context,
	blockNumber rpc.BlockNumber,
	withFullTransactions bool,
) (*evm.RPCGetBlockResponse, error) {
	responses, err := queryWithCache(ctx, s.slotCache, nil, &blockNumber, nil, nil, 0, 0,
		func(st *evm.Slot) ([]evm.RPCGetBlockResponse, error) {
			return []evm.RPCGetBlockResponse{evm.NewRPCGetBlockResponse(st, withFullTransactions)}, nil
		},
		ignoreStoreLimit(chain.CheckRange(s.rangeStore, func(
			ctx context.Context, r rg.Range,
		) ([]evm.RPCGetBlockResponse, error) {
			headers, err := s.store.QueryBlocks(ctx, fmt.Sprintf("block_number = %d", r.Start))
			if err != nil {
				return nil, err
			}
			if len(headers) == 0 {
				return nil, nil
			}
			if !withFullTransactions {
				txs, getTxErr := s.store.QueryBlockTxHashes(ctx, r.Start)
				if getTxErr != nil {
					return nil, getTxErr
				}
				return []evm.RPCGetBlockResponse{{
					ExtendedHeader: &headers[0],
					TxHashes:       utils.MapSliceNoError(txs, common.HexToHash),
				}}, nil
			} else {
				txs, getTxErr := s.store.QueryTxs(ctx, fmt.Sprintf("block_number = %d", r.Start))
				if getTxErr != nil {
					return nil, getTxErr
				}
				return []evm.RPCGetBlockResponse{{
					ExtendedHeader: &headers[0],
					Transactions: utils.MapSliceNoError(txs, func(tx evm.ExtendedTransaction) evm.RPCTransaction {
						return tx.RPCTransaction
					}),
				}}, nil
			}
		})),
		nil, // will not be used because hash always nil
	)
	if err != nil {
		return nil, err
	}
	if len(responses) == 0 {
		return nil, nil
	}
	return &responses[0], nil
}

func (s *standardService) GetBlockByHash(
	ctx context.Context,
	hash common.Hash,
	withFullTransactions bool,
) (*evm.RPCGetBlockResponse, error) {
	responses, err := queryWithCache(ctx, s.slotCache, &hash, nil, nil, nil, 0, 0,
		func(st *evm.Slot) ([]evm.RPCGetBlockResponse, error) {
			return []evm.RPCGetBlockResponse{evm.NewRPCGetBlockResponse(st, withFullTransactions)}, nil
		},
		nil, // will not be used because only supported hash
		jsonrpc.CallNextMiddleware,
	)
	if err != nil {
		return nil, err
	}
	if len(responses) == 0 {
		return nil, nil
	}
	return &responses[0], nil
}

func (s *standardService) GetBlockReceipts(
	ctx context.Context,
	numOrHash rpc.BlockNumberOrHash,
) ([]evm.ExtendedReceipt, error) {
	return queryWithCache(ctx, s.slotCache, numOrHash.BlockHash, numOrHash.BlockNumber, nil, nil, 0, 0,
		func(st *evm.Slot) ([]evm.ExtendedReceipt, error) {
			return st.Receipts, nil
		},
		ignoreStoreLimit(chain.CheckRange(s.rangeStore, func(ctx context.Context, r rg.Range) ([]evm.ExtendedReceipt, error) {
			where := fmt.Sprintf("block_number = %d", r.Start)
			logs, queryLogErr := s.store.QueryLogs(ctx, where, 0)
			if queryLogErr != nil {
				return nil, queryLogErr
			}
			logsMap := make(map[uint64][]*types.Log)
			for i := range logs {
				logsMap[uint64(logs[i].TxIndex)] = append(logsMap[uint64(logs[i].TxIndex)], &logs[i])
			}
			txs, queryTxErr := s.store.QueryTxs(ctx, where)
			if queryTxErr != nil {
				return nil, queryTxErr
			}
			var receipts []evm.ExtendedReceipt
			for i := range txs {
				if receipt := txs[i].ExtendedReceipt; receipt != nil {
					receipt.SetLogs(logsMap[uint64(receipt.TransactionIndex)])
					receipts = append(receipts, *receipt)
				}
			}
			return receipts, nil
		})),
		jsonrpc.CallNextMiddleware,
	)
}

func (s *standardService) queryPackedBlockAppendPart(
	ctx context.Context,
	blockNumbers set.Set[uint64],
	blockWhere string,
	needTransaction bool,
	needReceipt bool,
	needReceiptLogs bool,
) (headers []evm.ExtendedHeader, txs []evm.ExtendedTransaction, fullLogs []types.Log, err error) {
	headers, err = s.store.QueryBlocks(ctx, blockWhere)
	if err != nil {
		return
	}
	if blockNumbers != nil {
		headers = utils.FilterArr(headers, func(header evm.ExtendedHeader) bool {
			return blockNumbers.Contains(header.Number.Uint64())
		})
	}
	if len(headers) == 0 {
		return
	}
	if !needTransaction {
		return
	}
	txs, err = s.store.QueryTxs(ctx, blockWhere)
	if err != nil {
		return
	}
	if !needReceipt {
		for i := range txs {
			txs[i].ExtendedReceipt = nil
		}
		return
	}
	if !needReceiptLogs {
		return
	}
	fullLogs, err = s.store.QueryLogs(ctx, blockWhere, 0)
	return
}

// maxQueryRangeSize caps the block span of a single range query. It applies to the requested
// range itself (see queryWithCache) — a caller-visible contract, independent of how much of the
// range the latest-slot cache happens to cover.
var maxQueryRangeSize = envconf.LoadUInt64("EVM_SUPER_NODE_MAX_QUERY_SIZE", 10000)

// maxLogs / maxTraces cap how many records a multi-block eth_getLogs / trace_filter query may
// return in TOTAL; an over-cap query fails with chain.NewTooManyResultsError so the caller shrinks
// the range and retries (single-block queries are exempt: they cannot be shrunk further). The
// values sit at 2x the per-query record target (~2000) of the corresponding driver fetcher, so
// normal queries never get close to the cap. The packed variants are deliberately uncapped: they
// are the bulk-fetch path of the previous driver generation, whose clients adapt their batch size
// but do not all shrink on an over-cap error.
const (
	maxLogs   = 4000
	maxTraces = 4000
)

func (s *standardService) GetBlocksPacked(
	ctx context.Context,
	fromBlock rpc.BlockNumber,
	toBlock rpc.BlockNumber,
	needTransaction bool,
	needReceipt bool,
	needReceiptLogs bool,
	needTraces bool,
) ([]*evm.PackedBlock, error) {
	return queryWithCache(ctx, s.slotCache, nil, nil, &fromBlock, &toBlock, maxQueryRangeSize, 0,
		func(st *evm.Slot) ([]*evm.PackedBlock, error) {
			block := evm.PackedBlock{BlockHeader: st.Header}
			if needTransaction {
				block.RelevantTransactions = st.Block.Transactions
			}
			if needReceipt {
				block.RelevantTransactionReceipts = st.Receipts
			}
			if needReceiptLogs {
				for _, receipt := range block.RelevantTransactionReceipts {
					for _, rl := range receipt.Logs {
						block.Logs = append(block.Logs, *rl)
					}
				}
			}
			if needTraces {
				block.Traces = st.Traces
			}
			return []*evm.PackedBlock{&block}, nil
		},
		ignoreStoreLimit(chain.CheckRange(s.rangeStore, func(ctx context.Context, r rg.Range) ([]*evm.PackedBlock, error) {
			where := fmt.Sprintf("block_number >= %d AND block_number <= %d", r.Start, *r.End)
			headers, txs, fullLogs, err := s.queryPackedBlockAppendPart(
				ctx, nil, where, needTransaction, needReceipt, needReceiptLogs)
			if err != nil {
				return nil, err
			}
			var traces []evm.ParityTrace
			if needTraces {
				traces, err = s.store.QueryTraces(ctx, where, 0)
				if err != nil {
					return nil, err
				}
			}
			return buildPackedBlocks(headers, txs, fullLogs, fullLogs, traces)
		})),
		nil, // will not be used because hash always nil
	)
}

func (s *standardService) filterLogSQL(args *evm.EthGetLogsArgs) []string {
	var wheres []string
	if len(args.Addresses) > 0 {
		origin := utils.MapSliceNoError(args.Addresses, common.Address.Hex)
		lower := utils.MapSliceNoError(origin, strings.ToLower)
		addresses := set.SmartNew[string](origin, lower).DumpValues()
		wheres = append(wheres, fmt.Sprintf("address IN ('%s')", strings.Join(addresses, "','")))
	}
	for i, items := range args.Topics {
		if len(items) == 0 {
			continue
		}
		arg := make([]string, len(items))
		for j, v := range items {
			arg[j] = strings.ToLower(v.Hex())
		}
		// type of topics is Array(String), and Array indices are 1-based in clickhouse, so need to use i+1 here
		wheres = append(wheres, fmt.Sprintf("topics[%d] IN ('%s')", i+1, strings.Join(arg, "','")))
	}
	return wheres
}

func (s *standardService) GetLogs(ctx context.Context, args *evm.EthGetLogsArgs) ([]types.Log, error) {
	checker := args.Checker()
	logs, err := queryWithCache(ctx, s.slotCache, args.BlockHash, nil, args.FromBlock, args.ToBlock,
		maxQueryRangeSize, maxLogs,
		func(st *evm.Slot) ([]types.Log, error) {
			return utils.FilterArr(st.Logs, checker), nil
		},
		func(ctx context.Context, r rg.Range, limit int) ([]types.Log, error) {
			return chain.CheckRange(s.rangeStore, func(ctx context.Context, r rg.Range) ([]types.Log, error) {
				blockWheres := fmt.Sprintf("block_number >= %d AND block_number <= %d", r.Start, *r.End)
				where := strings.Join(append(s.filterLogSQL(args), blockWheres), " AND ")
				logs, err := s.store.QueryLogs(ctx, where, limit)
				if err != nil {
					return nil, err
				}
				// topics filtering condition is not strict enough, need post-filtering
				return utils.FilterArr(logs, checker), nil
			})(ctx, r)
		},
		jsonrpc.CallNextMiddleware,
	)
	if logs == nil && err == nil {
		logs = make([]types.Log, 0)
	}
	return logs, err
}

// GetLogsEx implements eth_getLogsEx: the same logs eth_getLogs would return plus the chain
// identity (hash link + timestamps) of every block in the range, so the caller can verify which
// fork the result — INCLUDING an empty result — came from. It reuses queryWithCache with a
// per-block ELEM; the record cap therefore cannot ride on the ELEM count and is applied on the
// reassembled logs by assembleEx.
func (s *standardService) GetLogsEx(
	ctx context.Context,
	args *evm.EthGetLogsArgs,
) (resp evm.EthGetLogsExResponse, err error) {
	if args.BlockHash != nil {
		// eth_getLogsEx always returns the block identities, so the by-hash form adds nothing —
		// and serving it would force a cache miss to fall through to upstream nodes that cannot
		// answer Ex at all
		return resp, errors.Errorf("eth_getLogsEx does not support the blockHash filter, query by block range instead")
	}
	checker := args.Checker()
	elems, err := queryWithCache(ctx, s.slotCache, nil, nil, args.FromBlock, args.ToBlock,
		maxQueryRangeSize, maxLogs,
		func(st *evm.Slot) ([]exBlock[types.Log], error) {
			return exBlockFromSlot(st, utils.FilterArr(st.Logs, checker)), nil
		},
		func(ctx context.Context, r rg.Range, limit int) ([]exBlock[types.Log], error) {
			return chain.CheckRange(s.rangeStore, func(ctx context.Context, r rg.Range) ([]exBlock[types.Log], error) {
				blockWheres := fmt.Sprintf("block_number >= %d AND block_number <= %d", r.Start, *r.End)
				where := strings.Join(append(s.filterLogSQL(args), blockWheres), " AND ")
				logs, queryErr := s.store.QueryLogs(ctx, where, limit)
				if queryErr != nil {
					return nil, queryErr
				}
				links, queryErr := s.store.QueryBlockLinks(ctx, r.Start, *r.End)
				if queryErr != nil {
					return nil, queryErr
				}
				if err := checkStoreLinks(links, r); err != nil {
					return nil, err
				}
				// topics filtering condition is not strict enough, need post-filtering
				logs = utils.FilterArr(logs, checker)
				return exBlocksFromStore(links, logs, func(lg types.Log) uint64 { return lg.BlockNumber }), nil
			})(ctx, r)
		},
		nil, // will not be used because hash always nil
		withSizeOf(exBlockSize[types.Log]),
		withoutTagFallthrough[exBlock[types.Log]](),
	)
	if err != nil {
		return resp, err
	}
	resp.BlockHashLinkPart, resp.Logs, err = assembleEx(elems)
	return resp, err
}

func (s *standardService) GetLogsPacked(
	ctx context.Context,
	args *evm.EthGetLogsArgs,
	needTransaction bool,
	needReceipt bool,
	needReceiptLogs bool,
) ([]*evm.PackedBlock, error) {
	checker := args.Checker()
	return queryWithCache(ctx, s.slotCache, args.BlockHash, nil, args.FromBlock, args.ToBlock, maxQueryRangeSize, 0,
		func(st *evm.Slot) ([]*evm.PackedBlock, error) {
			logs := utils.FilterArr(st.Logs, checker)
			if len(logs) == 0 {
				return nil, nil
			}
			blk := evm.MakePackedBlock(st, logs, nil, needTransaction, needReceipt, needReceiptLogs)
			return []*evm.PackedBlock{blk}, nil
		},
		ignoreStoreLimit(chain.CheckRange(s.rangeStore, func(ctx context.Context, r rg.Range) ([]*evm.PackedBlock, error) {
			blockWhere := fmt.Sprintf("block_number >= %d AND block_number <= %d", r.Start, *r.End)
			where := strings.Join(append(s.filterLogSQL(args), blockWhere), " AND ")
			logs, err := s.store.QueryLogs(ctx, where, 0)
			if err != nil {
				return nil, err
			}
			logs = utils.FilterArr(logs, checker) // sql condition is not strict enough, need post-filtering
			if len(logs) == 0 {
				return nil, nil
			}

			blockNumbers := set.New[uint64]()
			for _, log := range logs {
				blockNumbers.Add(log.BlockNumber)
			}
			if blockNumbers.Size() > 1000 {
				blockWhere = fmt.Sprintf("%s AND block_number GLOBAL IN (%s)", blockWhere, s.store.QueryLogsBlockSQL(where))
			} else {
				blockWhere = fmt.Sprintf("%s AND block_number IN (%s)",
					blockWhere, strings.Join(utils.MapSliceNoError(blockNumbers.DumpValues(), utils.UIntFormatter(10)), ","))
			}

			headers, txs, fullLogs, apErr := s.queryPackedBlockAppendPart(
				ctx, blockNumbers, blockWhere, needTransaction, needReceipt, needReceiptLogs)
			if apErr != nil {
				return nil, apErr
			}
			return buildPackedBlocks(headers, txs, logs, fullLogs, nil)
		})),
		ErrCacheMissing,
	)
}

func (s *standardService) filterTraceSQL(args *evm.TraceFilterArgs) []string {
	var wheres []string
	if len(args.FromAddress) > 0 {
		addresses := utils.MapSliceNoError(args.FromAddress, func(addr common.Address) string {
			return strings.ToLower(addr.Hex())
		})
		wheres = append(wheres, fmt.Sprintf("lower(from_address) in ('%s')", strings.Join(addresses, "','")))
	}
	if len(args.ToAddress) > 0 {
		addresses := utils.MapSliceNoError(args.ToAddress, func(addr string) string {
			return strings.ToLower(addr)
		})
		wheres = append(wheres, fmt.Sprintf("lower(to_address) in ('%s')", strings.Join(addresses, "','")))
	}
	return wheres
}

func (s *standardService) TraceFilter(ctx context.Context, args *evm.TraceFilterArgs) ([]evm.ParityTrace, error) {
	checker := args.Checker()
	return queryWithCache(ctx, s.slotCache, nil, nil, args.FromBlock, args.ToBlock,
		maxQueryRangeSize, maxTraces,
		func(st *evm.Slot) ([]evm.ParityTrace, error) {
			if !st.HaveTrace {
				return nil, errors.Errorf("trace invalid in block %d", st.GetNumber())
			}
			return utils.FilterArr(st.Traces, checker), nil
		},
		func(ctx context.Context, r rg.Range, limit int) ([]evm.ParityTrace, error) {
			return chain.CheckRange(s.rangeStore, func(ctx context.Context, r rg.Range) ([]evm.ParityTrace, error) {
				blockWheres := fmt.Sprintf("block_number >= %d AND block_number <= %d", r.Start, *r.End)
				where := strings.Join(append(s.filterTraceSQL(args), blockWheres), " AND ")
				traces, err := s.store.QueryTraces(ctx, where, limit)
				if err != nil {
					return nil, err
				}
				return utils.FilterArr(traces, checker), nil
			})(ctx, r)
		},
		nil, // will not be used because hash always nil
	)
}

// TraceFilterEx implements trace_filterEx, the trace_filter counterpart of GetLogsEx.
func (s *standardService) TraceFilterEx(
	ctx context.Context,
	args *evm.TraceFilterArgs,
) (resp evm.TraceFilterExResponse, err error) {
	checker := args.Checker()
	elems, err := queryWithCache(ctx, s.slotCache, nil, nil, args.FromBlock, args.ToBlock,
		maxQueryRangeSize, maxTraces,
		func(st *evm.Slot) ([]exBlock[evm.ParityTrace], error) {
			if !st.HaveTrace {
				return nil, errors.Errorf("trace invalid in block %d", st.GetNumber())
			}
			return exBlockFromSlot(st, utils.FilterArr(st.Traces, checker)), nil
		},
		func(ctx context.Context, r rg.Range, limit int) ([]exBlock[evm.ParityTrace], error) {
			return chain.CheckRange(s.rangeStore, func(ctx context.Context, r rg.Range) ([]exBlock[evm.ParityTrace], error) {
				blockWheres := fmt.Sprintf("block_number >= %d AND block_number <= %d", r.Start, *r.End)
				where := strings.Join(append(s.filterTraceSQL(args), blockWheres), " AND ")
				traces, queryErr := s.store.QueryTraces(ctx, where, limit)
				if queryErr != nil {
					return nil, queryErr
				}
				links, queryErr := s.store.QueryBlockLinks(ctx, r.Start, *r.End)
				if queryErr != nil {
					return nil, queryErr
				}
				if err := checkStoreLinks(links, r); err != nil {
					return nil, err
				}
				traces = utils.FilterArr(traces, checker)
				return exBlocksFromStore(links, traces, func(trace evm.ParityTrace) uint64 { return trace.BlockNumber }), nil
			})(ctx, r)
		},
		nil, // will not be used because hash always nil
		withSizeOf(exBlockSize[evm.ParityTrace]),
		withoutTagFallthrough[exBlock[evm.ParityTrace]](),
	)
	if err != nil {
		return resp, err
	}
	resp.BlockHashLinkPart, resp.Traces, err = assembleEx(elems)
	return resp, err
}

func (s *standardService) TraceFilterPacked(
	ctx context.Context,
	args *evm.TraceFilterArgs,
	needTransaction bool,
	needReceipt bool,
	needReceiptLogs bool,
) ([]*evm.PackedBlock, error) {
	checker := args.Checker()
	return queryWithCache(ctx, s.slotCache, nil, nil, args.FromBlock, args.ToBlock, maxQueryRangeSize, 0,
		func(st *evm.Slot) ([]*evm.PackedBlock, error) {
			if !st.HaveTrace {
				return nil, errors.Errorf("trace invalid in block %d", st.GetNumber())
			}
			traces := utils.FilterArr(st.Traces, checker)
			if len(traces) == 0 {
				return nil, nil
			}
			blk := evm.MakePackedBlock(st, nil, traces, needTransaction, needReceipt, needReceiptLogs)
			return []*evm.PackedBlock{blk}, nil
		},
		ignoreStoreLimit(chain.CheckRange(s.rangeStore, func(ctx context.Context, r rg.Range) ([]*evm.PackedBlock, error) {
			blockWhere := fmt.Sprintf("block_number >= %d AND block_number <= %d", r.Start, *r.End)
			where := strings.Join(append(s.filterTraceSQL(args), blockWhere), " AND ")
			traces, err := s.store.QueryTraces(ctx, where, 0)
			if err != nil {
				return nil, err
			}
			traces = utils.FilterArr(traces, checker) // sql condition is not strict enough, need post-filtering
			if len(traces) == 0 {
				return nil, nil
			}

			blockNumbers := set.New[uint64]()
			for _, trace := range traces {
				blockNumbers.Add(trace.BlockNumber)
			}
			if blockNumbers.Size() > 1000 {
				blockWhere = fmt.Sprintf("%s AND block_number GLOBAL IN (%s)", blockWhere, s.store.QueryTracesBlockSQL(where))
			} else {
				blockWhere = fmt.Sprintf("%s AND block_number IN (%s)",
					blockWhere, strings.Join(utils.MapSliceNoError(blockNumbers.DumpValues(), utils.UIntFormatter(10)), ","))
			}

			headers, txs, fullLogs, apErr := s.queryPackedBlockAppendPart(
				ctx, blockNumbers, blockWhere, needTransaction, needReceipt, needReceiptLogs)
			if apErr != nil {
				return nil, apErr
			}
			return buildPackedBlocks(headers, txs, nil, fullLogs, traces)
		})),
		nil, // will not be used because hash always nil
	)
}
