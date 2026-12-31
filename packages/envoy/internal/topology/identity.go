package topology

import (
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/topology"
)

// NewStream returns the configuration of one create of store. For a store that carries an identity
// (topology.Store.CarriesStreamID) it holds a new random one, under bus.StreamIDMetadataKey, on each
// call.
func NewStream(store topology.Store) nats.StreamConfig {
	return declaredFor(store, nats.StreamConfig{})
}

func declaredFor(store topology.Store, deployed nats.StreamConfig) nats.StreamConfig {
	config := store.Config()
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
