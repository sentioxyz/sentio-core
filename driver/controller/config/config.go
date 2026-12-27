package config

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"sentioxyz/sentio-core/common/jsonutils"
	"sentioxyz/sentio-core/common/log"
	"sentioxyz/sentio-core/service/processor/models"
)

// ChainConfig is the per-chain configuration consumed by the streaming
// (driver v3/v4) controller. This is distinct from processor.ChainConfig,
// which is the shape the TypeScript SDK reads from the chains-config.json
// handed to processor-runner.
type ChainConfig struct {
	ChainID  string
	Endpoint string
	// DisableTrace states that the chain has no trace source, so trace handlers can never run.
	// Absent means traces work, which is what every chain that predates this field expects.
	DisableTrace             bool
	StartBlockOverride       int64
	ProcessingDelayBlocks    uint64
	KeepSuiEventTypePackage  bool
	SkipStartBlockValidation bool
	// IsCustomizedEndpoint states that Endpoint was supplied by the owner of the processor instead of coming
	// from the platform's own chains config. Such an endpoint is not trusted: the driver must connect to it
	// with dial.UserSupplied, so that it cannot be used to reach private or cluster-internal addresses.
	IsCustomizedEndpoint bool
}

// PatchChainsConfigEnv is the env var that, when set, carries a JSON patch
// applied on top of the chains config file before it is parsed.
const PatchChainsConfigEnv = "CHAIN_CONFIG_JSON_PATCH"

func LoadChainsConfig(
	path string,
	patchEnv string,
	networkOverrides []models.NetworkOverride,
) (map[string]*ChainConfig, error) {
	var file []byte
	var err error
	if file, err = os.ReadFile(path); err != nil {
		return nil, err
	}
	if patch := strings.TrimSpace(os.Getenv(patchEnv)); patchEnv != "" && patch != "" {
		file, err = jsonutils.Patch(file, []byte(patch), func(path string, or, pa any) {
			log.Infof("patch chains config %s %v => %v", path, or, pa)
		})
		if err != nil {
			return nil, fmt.Errorf("patch chain config from env %s failed: %w", patchEnv, err)
		}
	}
	var chainsConfig map[string]*ChainConfig
	if err = json.Unmarshal(file, &chainsConfig); err != nil {
		return nil, err
	}
	for _, no := range networkOverrides {
		chainsConfig[no.Chain] = &ChainConfig{ChainID: no.Chain, Endpoint: no.Host, IsCustomizedEndpoint: true}
		log.Infof("will use customized host %q in chain %s", no.Host, no.Chain)
	}
	return chainsConfig, nil
}

// NewCustomizedChainConfig builds the config of a chain that is only known by an endpoint the owner of the
// processor supplied, such as the URL a subgraph manifest gives as its network.
func NewCustomizedChainConfig(chainID, endpoint string) *ChainConfig {
	return &ChainConfig{
		ChainID:              chainID,
		Endpoint:             endpoint,
		IsCustomizedEndpoint: true,
	}
}
