package jsonrpc

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pkg/errors"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"sentioxyz/sentio-core/common/log"
	"sentioxyz/sentio-core/common/queue"
	"sentioxyz/sentio-core/common/timewin"
	"sentioxyz/sentio-core/common/utils"
)

type SourceGetter interface {
	GetByIP(ip string) (string, map[string]any)
}

type Handler struct {
	name string

	debug          bool
	websocketSvr   *WebsocketService
	catcherManager *catcherManager

	// used to get driver name from pod ip
	sourceGetter SourceGetter

	// used to build rid
	requestCounter atomic.Uint64
	// used to do statistics
	statUsed metric.Int64Histogram

	stat          *timewin.TimeWindowsManager[*statWindow]
	slowQueries   queue.Circular[slowRequest]
	bigQueries    queue.Circular[bigRequest]
	failedQueries queue.Circular[failedRequest]

	// tracks in-flight requests so Snapshot can report what is being processed
	consumers *consumerManager

	middleware MiddlewareChain
}

func NewHandler(
	name string,
	printAccess bool,
	acceptWebsocket bool,
	sourceGetter SourceGetter,
	statUsed metric.Int64Histogram,
	catchSecret string,
) *Handler {
	h := &Handler{
		name:          name,
		debug:         printAccess,
		sourceGetter:  sourceGetter,
		statUsed:      statUsed,
		stat:          timewin.NewTimeWindowsManager[*statWindow](time.Minute),
		slowQueries:   queue.NewSafeCircular[slowRequest](100),
		bigQueries:    queue.NewSafeCircular[bigRequest](100),
		failedQueries: queue.NewSafeCircular[failedRequest](100),
		consumers:     newConsumerManager(),
	}
	if acceptWebsocket {
		h.websocketSvr = newWebsocketService(h, time.Second*20, time.Minute, time.Second*20)
		h.catcherManager = newCatcherManager(catchSecret)
		h.RegisterMiddleware(h.catcherManager.newMiddleware())
	}
	return h
}

type RequestSource struct {
	RemoteHost string
	Name       string
	Labels     map[string]any
}

// BoolLabel reports whether the label key is set to true.
func (s RequestSource) BoolLabel(key string) bool {
	v, _ := s.Labels[key].(bool)
	return v
}

// UintLabel returns the label key as a non-negative integer. ok is false when the label is unset or is
// not one. A label from RequestSourceHeader arrives as a JSON number, hence the float64 case.
func (s RequestSource) UintLabel(key string) (value uint64, ok bool) {
	switch v := s.Labels[key].(type) {
	case float64:
		if v >= 0 && v == math.Trunc(v) && v < 1<<63 {
			return uint64(v), true
		}
	case int:
		if v >= 0 {
			return uint64(v), true
		}
	case int64:
		if v >= 0 {
			return uint64(v), true
		}
	case uint64:
		return v, true
	}
	return 0, false
}

func (s RequestSource) Summary() string {
	return s.Name
}

type ctxDataKeyType struct{}

var ctxDataKey ctxDataKeyType

type CtxData struct {
	ReqID            uint64
	ReqSubID         uint64
	RawReq           *http.Request
	RawReqBody       []byte
	WebsocketSession *WebsocketSession
	ReqSrc           RequestSource

	// Method maybe HTTPRequestMethod and with empty Params and ReqUserID,
	// mean this is a simple http request, need to use RespWriter to write the response
	Method    string
	Params    json.RawMessage
	ReqUserID json.RawMessage

	RespHeaders    http.Header
	RespWriter     http.ResponseWriter
	StatLabels     []attribute.KeyValue
	NotSlowRequest bool
}

func GetCtxData(ctx context.Context) *CtxData {
	raw := ctx.Value(ctxDataKey)
	if data, is := raw.(*CtxData); is {
		return data
	}
	return nil
}

func setCtxData(ctx context.Context, data *CtxData) context.Context {
	return context.WithValue(ctx, ctxDataKey, data)
}

var upgrader = websocket.Upgrader{
	ReadBufferSize:  1024,
	WriteBufferSize: 1024,
	CheckOrigin: func(r *http.Request) bool {
		return true
	},
	Error: func(w http.ResponseWriter, r *http.Request, status int, reason error) {
		// do nothing when upgrade failed
	},
}

func (s *Handler) newEncoder(r *http.Request) Encoder {
	accept := r.Header.Get("Accept")
	if accept != "" && strings.Contains(accept, "application/msgpack") {
		return MsgpackEncoder{}
	} else {
		return JsonEncoder{}
	}
}

func (s *Handler) callMethod(ctx context.Context, ctxData *CtxData, encoder Encoder) (any, error) {
	startAt := time.Now()
	cid := s.consumers.come(ctxData)
	defer s.consumers.leave(cid)
	result, err := s.middleware.CallMethod(setCtxData(ctx, ctxData), ctxData.Method, ctxData.Params)
	var ret any
	var retLen int
	var encodeErr error
	var encodeUsed time.Duration
	// A failed call with a nil result must keep ret nil so the error response carries no result member: encoding
	// it would give the non-nil raw message `null`, which JsonrpcMessage.MarshalJSON keeps, and JSON-RPC 2.0 forbids
	// a response carrying both result and error (strict clients reject it).
	if encoder != nil && (err == nil || !utils.IsNil(result)) {
		encodeStartAt := time.Now()
		ret, retLen, encodeErr = encoder.Marshal(result)
		encodeUsed = time.Since(encodeStartAt)
	} else {
		ret = result
	}
	used := time.Since(startAt)
	if encodeErr != nil && err == nil {
		err = encodeErr
	}

	attributes := []attribute.KeyValue{
		attribute.String("name", s.name),
		attribute.String("method", ctxData.Method),
		attribute.Bool("succeed", err == nil),
		attribute.Bool("proxy", false),
		attribute.Bool("cached", false),
		attribute.String("endpoint", ""),
	}
	opt := metric.WithAttributeSet(attribute.NewSet(utils.MergeArr(attributes, ctxData.StatLabels)...))
	if s.statUsed != nil {
		s.statUsed.Record(context.Background(), used.Milliseconds(), opt)
	}
	s.stat.Append(newStatWindow(ctxData.Method, ctxData.ReqSrc, used))

	rs := requestSample{
		RequestID:    ctxData.ReqID,
		RequestSubID: ctxData.ReqSubID,
		Source:       ctxData.ReqSrc,
		RequestTime:  startAt,
		RequestBody:  ctxData.RawReqBody,
		Used:         used,
	}
	if used > slowQueryUsed && !ctxData.NotSlowRequest {
		s.slowQueries.Push(slowRequest{requestSample: rs})
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		s.failedQueries.Push(failedRequest{
			requestSample: rs,
			Error:         err.Error(),
		})
	}
	if retLen > bigQueryResponseSize || encodeUsed > bigQueryResponseEncodeUsed {
		s.bigQueries.Push(bigRequest{
			requestSample:      rs,
			ResponseSize:       retLen,
			ResponseEncodeUsed: encodeUsed,
		})
	}

	if s.catcherManager != nil {
		s.catcherManager.catch(catchResult{
			ReqID:       ctxData.ReqID,
			ReqSubID:    ctxData.ReqSubID,
			ReqSrc:      ctxData.ReqSrc,
			StartAt:     startAt,
			Used:        used,
			Method:      ctxData.Method,
			Params:      ctxData.Params,
			ReqUserID:   ctxData.ReqUserID,
			RespHeaders: ctxData.RespHeaders,
			Result:      ret,
			Error:       err,
		})
	}

	return ret, err
}

const HTTPRequestMethod = "methodHTTP"

// RequestSourceHeader is set by upstream proxies to identify the request source.
// Its value is a JSON-encoded RequestSource (Name + Labels fields only).
const RequestSourceHeader = "X-Sentio-Source"

// Labels an upstream proxy may set in RequestSourceHeader to control how the request is served: to true,
// unless said otherwise. A source recognized by its IP keeps its own labels, so they only apply to
// sources from the header.
const (
	// NeverDowngradeLabel: only serve the request with the pool's top-priority endpoints. The proxy passes
	// clientpool.NeverDowngrade, so the request neither waits for nor triggers a priority downgrade.
	NeverDowngradeLabel = "never_downgrade"
	// ProxyOnlyLabel: never serve the request from the storage, always proxy it to the chain nodes.
	ProxyOnlyLabel = "proxy_only"
	// NativeStateOnlyLabel: only serve a state query at a block whose state the chain nodes hold natively.
	// It matters for a chain whose nodes answer the older blocks by other, far more expensive means; such a
	// chain declares where its native range starts, and a query below it is rejected instead of proxied.
	NativeStateOnlyLabel = "native_state_only"
	// MaxRangeSpanLabel: a number, the largest block span (to - from) a range query of the request may
	// cover. It can only tighten the span the super node allows anyway, never widen it.
	MaxRangeSpanLabel = "max_range_span"
)

func (s *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	remoteHost, _, _ := strings.Cut(r.RemoteAddr, ":")
	src := RequestSource{RemoteHost: remoteHost}
	if s.sourceGetter != nil {
		src.Name, src.Labels = s.sourceGetter.GetByIP(remoteHost)
	}
	if src.Name == "" {
		if raw := r.Header.Get(RequestSourceHeader); raw != "" {
			if err := json.Unmarshal([]byte(raw), &src); err == nil {
				src.RemoteHost = remoteHost
			}
		}
	}
	rid := s.requestCounter.Add(1)
	ctx, logger := log.FromContextWithTrace(r.Context(), "svr", s.name, "rid", rid, "src", src)

	// print error log if panic
	defer func() {
		if panicErr := recover(); panicErr != nil {
			logger.Errorf("caught panic: %v", panicErr)
			panic(panicErr)
		}
	}()

	// handle websocket upgrade requests before anything else: a websocket
	// upgrade is never a jsonrpc/http request and carries no body, so classify
	// it up front before reading the request body.
	if websocket.IsWebSocketUpgrade(r) {
		if s.websocketSvr == nil {
			// this handler is configured to not accept websocket connections,
			// reject the upgrade explicitly.
			logger.Debugf("reject websocket connection: not accepted")
			http.Error(w, "websocket connections are not supported", http.StatusBadRequest)
			return
		}
		conn, upgradeErr := upgrader.Upgrade(w, r, nil)
		if upgradeErr != nil {
			// upgrader.Error is a no-op, so write the failure response ourselves
			// instead of letting the request return a bare 200.
			logger.Debugfe(upgradeErr, "websocket upgrade failed")
			http.Error(w, "websocket upgrade failed", http.StatusBadRequest)
			return
		}
		if s.debug {
			logger.Debugw("[ACCESS] websocket connection")
			for hk, hv := range r.Header {
				logger.Debugf("Header[%s]: %v", hk, hv)
			}
		}
		logger.Debugf("accept websocket connection")
		defer func() {
			_ = conn.Close()
		}()
		s.websocketSvr.handleConnection(ctx, rid, src, conn)
		return
	}

	// check body length
	if r.ContentLength > MaxRequestContentLength {
		err := fmt.Errorf("content length too large (%d>%d)", r.ContentLength, MaxRequestContentLength)
		logger.Debugfe(err, "request failed")
		http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
		return
	}

	// get raw request body
	rawBody, err := io.ReadAll(io.LimitReader(r.Body, MaxRequestContentLength))
	if err != nil {
		err = fmt.Errorf("read request body failed: %w", err)
		logger.Debugfe(err, "request failed")
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	// determine whether this is a jsonrpc request
	isJSONRPCRequest := true
	var rawMsg json.RawMessage
	var messages []*JsonrpcMessage
	var isBatch bool
	if _, err = ValidateRPCRequest(r); err == nil {
		err = json.Unmarshal(rawBody, &rawMsg)
	}
	if err != nil {
		isJSONRPCRequest = false
	}

	if isJSONRPCRequest {
		messages, isBatch, err = ParseRPCMessage(ctx, rawMsg)
		if err != nil {
			isJSONRPCRequest = false
		} else {
			for _, msg := range messages {
				if msg.Method == "" {
					logger.Debugf("message miss method")
					isJSONRPCRequest = false
					break
				}
			}
		}
	}

	if !isJSONRPCRequest {
		// not a jsonrpc request, and not a websocket connection
		if s.debug {
			logger.Debugw("[ACCESS] non-jsonrpc request", "url", r.URL.String(), "reqBody", string(rawBody))
			for hk, hv := range r.Header {
				logger.Debugf("Header[%s]: %v", hk, hv)
			}
		}
		startTime := time.Now()
		ctxData := &CtxData{
			ReqID:      rid,
			RawReq:     r,
			RawReqBody: rawBody,
			RespWriter: w,
			ReqSrc:     src,
			Method:     HTTPRequestMethod,
		}
		// method for non-jsonrpc request should use ctxData.RespWriter to write response
		_, err = s.callMethod(ctx, ctxData, nil)
		used := time.Since(startTime)
		logger = logger.With("used", used.String())
		if err != nil {
			logger.Warnfe(err, "calling non-jsonrpc method failed")
		} else {
			logger.Debug("calling non-jsonrpc method succeed")
		}

		return
	}

	// this is a jsonrpc request
	if s.debug {
		logger.Debugw("[ACCESS] jsonrpc request", "body", utils.MustJSONMarshal(rawMsg))
		for hk, hv := range r.Header {
			logger.Debugf("ReqHeader[%s]: %v", hk, hv)
		}
	}
	logger.Debugf("Received %d requests", len(messages))
	// call methods and got the response
	encoder := s.newEncoder(r)
	responses := make([]*JsonrpcMessage, len(messages))
	respHeaders := make([]http.Header, len(messages))
	var wg sync.WaitGroup
	wg.Add(len(messages))
	for i, msg := range messages {
		go func(i int, msg *JsonrpcMessage) {
			defer wg.Done()

			if msg == nil {
				// Message is JSON 'null'. Replace with zero value so it
				// will be treated like any other invalid message.
				msg = new(JsonrpcMessage)
			}

			callCtx, msgLogger := log.FromContext(ctx, "srid", i, "method", msg.Method, "params", string(msg.Params))
			msgLogger.Debugf("calling jsonrpc method")

			span := trace.SpanFromContext(ctx)
			span.SetName(msg.Method)

			// call method
			startTime := time.Now()
			ctxData := &CtxData{
				ReqID:      rid,
				ReqSubID:   uint64(i),
				RawReq:     r,
				RawReqBody: rawBody,
				ReqSrc:     src,
				Method:     msg.Method,
				Params:     msg.Params,
				ReqUserID:  msg.ID,
			}

			defer func() {
				if panicErr := recover(); panicErr != nil {
					msgLogger.Errorf("caught panic: %v", panicErr)
					responses[i] = JSONErrorResponse(messages[i], nil, errors.Errorf("caught panic: %v", panicErr))
				}
			}()

			res, callErr := s.callMethod(callCtx, ctxData, encoder)

			// print log
			used := time.Since(startTime)
			if callErr != nil {
				msgLogger.With("used", used.String(), "result", res).Warne(callErr, "calling jsonrpc method failed")
			} else {
				msgLogger.Debugw("calling jsonrpc method succeed", "used", used.String(), "result", res)
			}

			// record response
			respHeaders[i] = ctxData.RespHeaders
			if callErr != nil {
				responses[i] = JSONErrorResponse(messages[i], res, callErr)
			} else {
				responses[i] = JSONResponse(messages[i], res)
			}
		}(i, msg)
	}
	wg.Wait()
	// write response header
	for _, headers := range respHeaders {
		for key, values := range headers {
			for _, value := range values {
				w.Header().Add(key, value)
			}
		}
	}

	// write response
	if len(messages) > 0 {
		w.Header().Set("Content-Type", encoder.ContentType())
		if isBatch {
			err = encoder.Encode(w, responses)
		} else {
			err = encoder.Encode(w, responses[0])
		}
		if err != nil {
			logger.Errore(err)
		}
	}

	if s.debug {
		for i, headers := range respHeaders {
			for hk, hv := range headers {
				logger.Debugf("RespHeader[%d][%s]: %v", i, hk, hv)
			}
		}
		logger.Debugw("[ACCESS] jsonrpc response", "body", utils.MustJSONMarshal(responses))
	}
}

func (s *Handler) RegisterMiddleware(m ...Middleware) {
	s.middleware = append(s.middleware, m...)
}

func (s *Handler) Snapshot() any {
	sn := map[string]any{
		"name":           s.name,
		"debug":          s.debug,
		"requestCounter": s.requestCounter.Load(),
		"statistics":     s.stat.Snapshot(),
		"bigQueries": map[string]any{
			"query": utils.MapSliceNoError(s.bigQueries.Dump(true), bigRequest.Snapshot),
			"total": s.bigQueries.Total(),
			"config": map[string]any{
				"responseSize": bigQueryResponseSize,
				"encodeUsed":   bigQueryResponseEncodeUsed.String(),
			},
		},
		"slowQueries": map[string]any{
			"query": utils.MapSliceNoError(s.slowQueries.Dump(true), slowRequest.Snapshot),
			"total": s.slowQueries.Total(),
			"config": map[string]any{
				"slowQueryUsed": slowQueryUsed.String(),
			},
		},
		"failedQueries": map[string]any{
			"query": utils.MapSliceNoError(s.failedQueries.Dump(true), failedRequest.Snapshot),
			"total": s.failedQueries.Total(),
		},
		"consumers": s.consumers.Snapshot(),
	}
	if s.websocketSvr != nil {
		sn["websocket"] = s.websocketSvr.Snapshot()
	}
	if s.catcherManager != nil {
		sn["catcherManager"] = s.catcherManager.Snapshot()
	}
	return sn
}
