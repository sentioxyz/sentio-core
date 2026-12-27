package startup

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"sentioxyz/sentio-core/chain/dial"
	"sentioxyz/sentio-core/common/chx"
	"sentioxyz/sentio-core/common/log"
	"sentioxyz/sentio-core/driver/controller"
	"sentioxyz/sentio-core/driver/controller/config"
	"sentioxyz/sentio-core/driver/subgraph/manifest"
	sentioerror "sentioxyz/sentio-core/service/common/errors"
	"sentioxyz/sentio-core/service/processor/models"

	"github.com/pkg/errors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func Test_errorRecord(t *testing.T) {
	var er sentioerror.ErrorRecord
	pb := er.ToPB()
	log.Infof("pb.createdAt: %s", pb.GetCreatedAt().AsTime().String())
	var ner sentioerror.ErrorRecord
	ner.FromPB(pb)
	log.Infof("er.createdAt: %s", ner.CreatedAt.String())
	assert.True(t, ner.CreatedAt.IsZero())
}

func Test_buildProcessorUrls(t *testing.T) {
	var s standardStartupController

	s.config.ProcessorUrl = "aaa"
	s.processor = &models.Processor{NumWorkers: 1}
	urls, err := s.buildProcessorUrlList()
	assert.NoError(t, err)
	assert.Equal(t, []string{"aaa"}, urls)

	s.config.ProcessorUrl = "aaa"
	s.processor.NumWorkers = 3
	urls, err = s.buildProcessorUrlList()
	assert.NoError(t, err)
	assert.Equal(t, []string{"aaa", "aaa:81", "aaa:82"}, urls)

	s.config.ProcessorUrl = "aaa.bbb:9999"
	s.processor.NumWorkers = 3
	urls, err = s.buildProcessorUrlList()
	assert.NoError(t, err)
	assert.Equal(t, []string{"aaa.bbb:9999", "aaa.bbb:10000", "aaa.bbb:10001"}, urls)
}

func Test_splitSupportedChains(t *testing.T) {
	chainConfigs := map[string]*config.ChainConfig{"1": {}, "25": {}}

	supported, unsupported := splitSupportedChains([]string{"1", "388", "25"}, chainConfigs)
	assert.Equal(t, []string{"1", "25"}, supported)
	assert.Equal(t, []string{"388"}, unsupported)

	supported, unsupported = splitSupportedChains([]string{"388", "3776"}, chainConfigs)
	assert.Empty(t, supported)
	assert.Equal(t, []string{"388", "3776"}, unsupported)

	supported, unsupported = splitSupportedChains([]string{"1"}, chainConfigs)
	assert.Equal(t, []string{"1"}, supported)
	assert.Empty(t, unsupported)
}

func Test_endpointDialer(t *testing.T) {
	if !dial.UserSupplied().Restricted() {
		t.Skipf("%s is set", dial.AllowPrivateEnv)
	}
	path := filepath.Join(t.TempDir(), "chains-config.json")
	require.NoError(t, os.WriteFile(path, []byte(`{
		"1": {"ChainID": "1", "Endpoint": "http://10.0.0.1:8545"},
		"56": {"ChainID": "56", "Endpoint": "http://10.0.0.2:8545"}
	}`), 0o600))
	chainConfigs, err := config.LoadChainsConfig(path, "", []models.NetworkOverride{
		{Chain: "56", Host: "https://example.com/rpc"},
	})
	require.NoError(t, err)

	// an endpoint from the chains config of the platform is trusted, wherever it is
	assert.False(t, endpointDialer("1", chainConfigs["1"]).Restricted())
	// a network override was supplied by the owner of the processor
	assert.Equal(t, "https://example.com/rpc", chainConfigs["56"].Endpoint)
	assert.True(t, endpointDialer("56", chainConfigs["56"]).Restricted())
	// and so was the url a subgraph manifest gives as its network
	customized := config.NewCustomizedChainConfig(manifest.CustomizedChainID, "https://example.com/rpc")
	assert.True(t, endpointDialer(manifest.CustomizedChainID, customized).Restricted())
	// the customized chain never is a chain of the platform
	assert.True(t, endpointDialer(manifest.CustomizedChainID, &config.ChainConfig{}).Restricted())
}

func Test_newClientError(t *testing.T) {
	if !dial.UserSupplied().Restricted() {
		t.Skipf("%s is set", dial.AllowPrivateEnv)
	}
	var extErr *controller.ExternalError

	// a failure of the endpoint stays an error of the driver
	err := newClientError(errors.New("connection refused"), "build evm client failed")
	assert.EqualError(t, err, "build evm client failed: connection refused")
	assert.False(t, errors.As(err, &extErr))

	// an endpoint that is refused for what it is, is a mistake in the configuration of the processor
	for _, endpoint := range []string{"http://127.0.0.1:8545", "stdio://", "/var/run/node.ipc"} {
		_, dialErr := dial.UserSupplied().DialRPC(context.Background(), endpoint)
		require.Errorf(t, dialErr, "endpoint %q", endpoint)
		err = newClientError(dialErr, "build evm client failed")
		require.Truef(t, errors.As(err, &extErr), "endpoint %q: %v", endpoint, err)
		assert.Equal(t, controller.ErrCodeUnexpectedProcessorConfig, extErr.Code())
		assert.True(t, extErr.IsUserError())
		assert.ErrorContains(t, err, "build evm client failed")
	}
}

type fakeClickhouseConnector struct {
	ts, entity *chx.Controller
}

func (f fakeClickhouseConnector) Connect(context.Context, *models.Processor) (*chx.Controller, *chx.Controller, error) {
	return f.ts, f.entity, nil
}

func Test_connectClickhouseTenantProxy(t *testing.T) {
	networkV1 := func(opts ...chx.Option) *chx.Controller {
		ctrl := chx.New(nil, append([]chx.Option{
			chx.WithDatabase("devnet2"),
			chx.WithTableNamePrefix("proc_0."),
			chx.WithLogicDatabase("proc_0"),
			chx.WithLogicTableNamePrefix(""),
		}, opts...)...)
		return &ctrl
	}
	connect := func(pattern models.TablePattern, ts, entity *chx.Controller) (*baseStartupController, error) {
		c := &baseStartupController{processor: &models.Processor{TablePattern: pattern}}
		c.config.ClickhouseConnector = fakeClickhouseConnector{ts: ts, entity: entity}
		return c, c.connectClickhouse(context.Background())
	}

	// network_v1 controllers, which go through HouseGate, are marked.
	ctrl := networkV1()
	c, err := connect(models.TablePatternNetworkV1, ctrl, ctrl)
	assert.NoError(t, err)
	assert.True(t, c.tsController.IsTenantProxy())
	assert.True(t, c.entityController.IsTenantProxy())

	// A HouseGate-fronted ClickHouse reporting a cluster fails the startup.
	ctrl = networkV1(chx.WithCluster("node-a"))
	_, err = connect(models.TablePatternNetworkV1, ctrl, ctrl)
	assert.ErrorContains(t, err, `reports cluster "node-a"`)

	// A missing store stays missing.
	c, err = connect(models.TablePatternNetworkV1, nil, nil)
	assert.NoError(t, err)
	assert.Nil(t, c.tsController)
	assert.Nil(t, c.entityController)

	// Other patterns connect to ClickHouse directly and are left as they are, cluster included.
	direct := chx.New(nil, chx.WithCluster("node-a"), chx.WithTableNamePrefix("proc_"))
	c, err = connect(models.TablePatternPlatformV1, &direct, &direct)
	assert.NoError(t, err)
	assert.False(t, c.tsController.IsTenantProxy())
	assert.Equal(t, "node-a", c.entityController.Cluster())
}
