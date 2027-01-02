package topology

import (
	"maps"

	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/topology"
)

func createConfig(store topology.Store) topology.WireConfig {
	config := store.CreateConfig()
	config.MaxBytes = cappedBytes(config.MaxBytes, store.MaxBytesCap, 0)
	config.Metadata = withFreshIdentity(config.Metadata)
	return config
}

func withFreshIdentity(metadata map[string]string) map[string]string {
	given := maps.Clone(metadata)
	if given == nil {
		given = map[string]string{}
	}
	given[topology.StreamIDMetadataKey] = id.New()
	return given
}

func cappedBytes(declared, limit, deployed int64) int64 {
	if limit <= 0 || declared <= limit || deployed < 0 {
		return declared
	}
	return min(declared, max(limit, deployed))
}
