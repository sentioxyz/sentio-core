package cache

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/gob"
	"io"
	"testing"
	"time"

	"sentioxyz/sentio-core/common/gonanoid"
	"sentioxyz/sentio-core/common/rpccache/compression"
	"sentioxyz/sentio-core/service/common/protos"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/suite"
)

type MockRequest struct {
	Data int
	id   string
	ttl  time.Duration
}

func NewMockRequest(n int) *MockRequest {
	return &MockRequest{
		Data: n,
		id:   gonanoid.Must(4),
		ttl:  time.Minute * 5,
	}
}

func NewMockRequestWithTTL(n int, ttl time.Duration) *MockRequest {
	return &MockRequest{
		Data: n,
		id:   gonanoid.Must(4),
		ttl:  ttl,
	}
}

func (r *MockRequest) Key() Key {
	return Key{
		Prefix:   "mock",
		UniqueID: r.id,
	}
}

func (r *MockRequest) TTL() time.Duration {
	return r.ttl
}

func (r *MockRequest) RefreshInterval() time.Duration {
	return time.Minute * 1
}

func (r *MockRequest) Clone() Request {
	return &MockRequest{
		Data: r.Data,
		id:   r.id,
		ttl:  r.ttl,
	}
}

type MockResponse struct {
	Data         int
	ComputeStats *protos.ComputeStats
}

func (r *MockResponse) GetComputeStats() *protos.ComputeStats {
	return r.ComputeStats
}

type Suite struct {
	suite.Suite
	cache       RpcCache[*MockRequest, *MockResponse]
	redisServer *miniredis.Miniredis
	redisClient *redis.Client
}

func Test_Suite(t *testing.T) {
	suite.Run(t, &Suite{})
}

func (s *Suite) SetupSuite() {
	s.redisServer = miniredis.RunT(s.T())
	s.redisClient = redis.NewClient(&redis.Options{
		Addr: s.redisServer.Addr(),
	})
}

func (s *Suite) TearDownSuite() {
	s.redisServer.Close()
	Shutdown()
}

func (s *Suite) Test_SetCache() {
	request := NewMockRequest(1)
	c := NewRpcCache[*MockRequest, *MockResponse](s.redisClient)
	loader := func(ctx context.Context, req *MockRequest, argv ...any) (*MockResponse, error) {
		d := &MockResponse{
			Data: req.Data,
		}
		return d, nil
	}

	response, err := c.Query(context.Background(), request, loader)
	s.NoError(err)
	s.Equal(1, response.Data)

	request.Data = 2
	response, err = c.Query(context.Background(), request, loader)
	s.NoError(err)
	s.Equal(1, response.Data)
}

func (s *Suite) Test_DelCache() {
	request := NewMockRequest(2)
	c := NewRpcCache[*MockRequest, *MockResponse](s.redisClient)
	loader := func(ctx context.Context, req *MockRequest, argv ...any) (*MockResponse, error) {
		d := &MockResponse{
			Data: req.Data,
		}
		return d, nil
	}

	response, err := c.Query(context.Background(), request, loader)
	s.NoError(err)
	s.Equal(2, response.Data)

	err = c.Delete(context.Background(), request)
	s.NoError(err)

	request.Data = 3
	response, err = c.Query(context.Background(), request, loader)
	s.NoError(err)
	s.Equal(3, response.Data)
}

func (s *Suite) Test_CacheExpire() {
	request := NewMockRequestWithTTL(2, time.Second*3)
	c := NewRpcCache[*MockRequest, *MockResponse](s.redisClient)
	loader := func(ctx context.Context, req *MockRequest, argv ...any) (*MockResponse, error) {
		d := &MockResponse{
			Data: req.Data,
		}
		return d, nil
	}

	response, err := c.Query(context.Background(), request, loader)
	s.NoError(err)
	s.Equal(2, response.Data)

	request.Data = 3
	response, err = c.Query(context.Background(), request, loader)
	s.NoError(err)
	s.Equal(2, response.Data)

	s.redisServer.FastForward(time.Second * 5)

	response, err = c.Query(context.Background(), request, loader)
	s.NoError(err)
	s.Equal(3, response.Data)
}

func (s *Suite) Test_RefreshCacheBackground() {
	request := NewMockRequest(4)
	c := NewRpcCache[*MockRequest, *MockResponse](s.redisClient)
	loader := func(ctx context.Context, req *MockRequest, argv ...any) (*MockResponse, error) {
		d := &MockResponse{
			Data: req.Data,
		}
		return d, nil
	}

	response, err := c.Query(context.Background(), request, loader, WithRefreshBackground())
	s.NoError(err)
	s.Equal(4, response.Data)

	request.Data = 5
	response, err = c.Query(context.Background(), request, loader, WithRefreshBackground())
	s.NoError(err)
	s.Equal(4, response.Data)

	// wait background goroutine to refresh cache
	time.Sleep(time.Second * 3)

	response, err = c.Query(context.Background(), request, loader, WithRefreshBackground())
	s.NoError(err)
	s.Equal(5, response.Data)

	request.Data = 6
	response, err = c.Query(context.Background(), request, loader, WithRefreshBackground())
	s.NoError(err)
	s.Equal(5, response.Data)
}

func (s *Suite) Test_BypassCache() {
	request := NewMockRequest(6)
	c := NewRpcCache[*MockRequest, *MockResponse](s.redisClient)
	loader := func(ctx context.Context, req *MockRequest, argv ...any) (*MockResponse, error) {
		d := &MockResponse{
			Data: req.Data,
		}
		return d, nil
	}

	response, err := c.Query(context.Background(), request, loader)
	s.NoError(err)
	s.Equal(6, response.Data)

	request.Data = 7
	response, err = c.Query(context.Background(), request, loader, WithNoCache())
	s.NoError(err)
	s.Equal(7, response.Data)

	response, err = c.Query(context.Background(), request, loader)
	s.NoError(err)
	s.Equal(7, response.Data)
}

// MockOneofResponse carries its result behind an interface, the way a generated
// message carries a oneof: gob can only decode it while the concrete type is
// registered.
type MockOneofResponse struct {
	Result       any
	ComputeStats *protos.ComputeStats
}

func (r *MockOneofResponse) GetComputeStats() *protos.ComputeStats {
	return r.ComputeStats
}

type mockOneofResult struct {
	Data int
}

const (
	mockOneofResultName        = "rpccache_test.mockOneofResult"
	mockOneofResultRetiredName = "rpccache_test.goneOneofResult"
)

// retireGobName rewrites a compressed gob stream so that a value registered as
// from reads as registered under to, a name of the same length that this process
// never registered. That is what a cached value looks like once the type it was
// written with is no longer registered.
func (s *Suite) retireGobName(encoded, from, to string) string {
	s.Require().Equal(len(from), len(to))
	reader, err := gzip.NewReader(bytes.NewBufferString(encoded))
	s.Require().NoError(err)
	stream, err := io.ReadAll(reader)
	s.Require().NoError(err)
	s.Require().Equal(1, bytes.Count(stream, []byte(from)))

	var buf bytes.Buffer
	writer := gzip.NewWriter(&buf)
	_, err = writer.Write(bytes.Replace(stream, []byte(from), []byte(to), 1))
	s.Require().NoError(err)
	s.Require().NoError(writer.Close())
	return buf.String()
}

// A cached value can outlive the gob registration of a type inside it, when a
// release stops registering a response type that older releases cached. Reading
// such a value must be a cache miss that reloads, never an error for the caller.
func (s *Suite) Test_UnregisteredTypeIsCacheMiss() {
	gob.RegisterName(mockOneofResultName, &mockOneofResult{})
	c := NewRpcCache[*MockRequest, *MockOneofResponse](s.redisClient)
	loaded := 0
	loader := func(ctx context.Context, req *MockRequest, argv ...any) (*MockOneofResponse, error) {
		loaded++
		return &MockOneofResponse{Result: &mockOneofResult{Data: req.Data}}, nil
	}

	request := NewMockRequest(8)
	response, err := c.Query(context.Background(), request, loader)
	s.Require().NoError(err)
	s.Equal(&mockOneofResult{Data: 8}, response.Result)
	s.Equal(1, loaded)

	// Replace the cached value with one whose result type is not registered.
	stale := &MockOneofResponse{Result: &mockOneofResult{Data: 9}}
	body, err := compression.Encode(&stale)
	s.Require().NoError(err)
	body = s.retireGobName(body, mockOneofResultName, mockOneofResultRetiredName)
	_, err = compression.Decode[*MockOneofResponse](body)
	s.Require().ErrorContains(err, "name not registered for interface")
	data, err := (&cachedResponse[*MockOneofResponse]{Body: body, Timestamp: time.Now().UnixMilli()}).Marshal()
	s.Require().NoError(err)
	s.Require().NoError(s.redisClient.Set(context.Background(), request.Key().String(), data, time.Minute).Err())

	// Get reports a miss rather than the undecodable value.
	_, ok := c.Get(context.Background(), request, loader)
	s.False(ok)

	// Query reloads, and the reloaded value replaces the undecodable one.
	request.Data = 10
	response, err = c.Query(context.Background(), request, loader)
	s.Require().NoError(err)
	s.Equal(&mockOneofResult{Data: 10}, response.Result)
	s.Equal(2, loaded)

	request.Data = 11
	response, err = c.Query(context.Background(), request, loader)
	s.Require().NoError(err)
	s.Equal(&mockOneofResult{Data: 10}, response.Result)
	s.Equal(2, loaded)
}
