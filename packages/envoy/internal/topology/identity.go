package topology

import (
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

func newStream(store topology.Store) nats.StreamConfig {
	return declaredFor(store, nats.StreamConfig{})
}

func declaredFor(store topology.Store, deployed nats.StreamConfig) nats.StreamConfig {
	config := store.Config()
	config.MaxBytes = cappedBytes(config.MaxBytes, store.MaxBytesCap, deployed.MaxBytes)
	if !store.CarriesStreamID() {
		return config
	}
	config.Metadata = bus.OwnMetadata(config.Metadata, 1)
	for key, value := range deployed.Metadata {
		if key == bus.StreamIDMetadataKey || strings.HasPrefix(key, topology.RecoveryMetadataPrefix) {
			config.Metadata[key] = value
		}
	}
	if config.Metadata[bus.StreamIDMetadataKey] == "" {
		config.Metadata[bus.StreamIDMetadataKey] = id.New()
	}
	return config
}

func cappedBytes(declared, limit, deployed int64) int64 {
	if limit <= 0 || declared <= limit || deployed < 0 {
		return declared
	}
	return min(declared, max(limit, deployed))
}
