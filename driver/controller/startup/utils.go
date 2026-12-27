package startup

import (
	"sentioxyz/sentio-core/chain/dial"
	"sentioxyz/sentio-core/common/sparsify"
	"sentioxyz/sentio-core/common/utils"
	"sentioxyz/sentio-core/driver/controller"
	"sentioxyz/sentio-core/driver/controller/config"
	"sentioxyz/sentio-core/driver/subgraph/manifest"

	"github.com/pkg/errors"
)

// endpointDialer picks how the driver connects to the endpoint of a chain. An endpoint supplied by the owner of
// the processor - a network override, or the URL a subgraph manifest gives as its network - must not be able to
// make the driver connect to private or cluster-internal addresses. An endpoint from the platform's own chains
// config is trusted, and usually is such an address.
func endpointDialer(chainID string, chainConfig *config.ChainConfig) *dial.Dialer {
	if chainConfig.IsCustomizedEndpoint || chainID == manifest.CustomizedChainID {
		return dial.UserSupplied()
	}
	return dial.Trusted()
}

// newClientError is the error to report when building the data client of a chain failed. An endpoint that was
// refused for what it is (see dial.IsRejected) is a mistake in the configuration of the processor, for its
// owner to fix. Everything else stays an error of the driver.
func newClientError(err error, message string) error {
	rejected := dial.IsRejected(err)
	err = errors.Wrap(err, message)
	if rejected {
		return controller.NewExternalError(controller.ErrCodeUnexpectedProcessorConfig, err)
	}
	return err
}

// splitSupportedChains partitions chainIDs, keeping their order, into the ones that have a chain config and the
// ones that do not.
func splitSupportedChains(
	chainIDs []string,
	chainConfigs map[string]*config.ChainConfig,
) (supported, unsupported []string) {
	for _, chainID := range chainIDs {
		if _, has := chainConfigs[chainID]; has {
			supported = append(supported, chainID)
		} else {
			unsupported = append(unsupported, chainID)
		}
	}
	return supported, unsupported
}

func cacheSnapshot[T any](cache map[uint64]map[uint64]T, getSize func(T) int) any {
	if len(cache) == 0 {
		return nil
	}
	type segment struct {
		Start      uint64
		End        uint64
		BlockCount int
		DataCount  int
	}
	ss := make([]segment, 0, len(cache))
	for _, bn := range utils.GetOrderedMapKeys(cache) {
		s := segment{Start: bn, End: bn, BlockCount: 1}
		for _, d := range cache[bn] {
			s.DataCount += getSize(d)
		}
		ss = append(ss, s)
	}
	remove := sparsify.Remove(ss, func(s segment) uint64 {
		return s.Start
	})
	merge := func(ss []segment) (r segment) {
		r = ss[0]
		for i := 1; i < len(ss); i++ {
			r.Start = min(ss[i].Start, r.Start)
			r.End = max(ss[i].End, r.End)
			r.BlockCount += ss[i].BlockCount
			r.DataCount += ss[i].DataCount
		}
		return r
	}
	var result []segment
	var s int
	for p := 1; p < len(ss); p++ {
		if !remove[p] {
			result = append(result, merge(ss[s:p]))
			s = p
		}
	}
	return append(result, merge(ss[s:]))
}
