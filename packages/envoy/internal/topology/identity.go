package topology

import (
	"errors"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/topology"
)

var errNoCreationTime = errors.New("the answer holds no creation time to derive the store's identity from")

// NewStream returns the configuration of one create of store. For a store that carries an identity
// (topology.Store.CarriesStreamID) it holds a new random one, under bus.StreamIDMetadataKey, on each
// call.
func NewStream(store topology.Store) nats.StreamConfig {
	config := store.Config()
	if store.CarriesStreamID() {
		config.Metadata = bus.OwnMetadata(config.Metadata, 1)
		config.Metadata[bus.StreamIDMetadataKey] = id.New()
	}
	return config
}

func declaredFor(store topology.Store, deployed nats.StreamConfig, created time.Time) (nats.StreamConfig, error) {
	config := store.Config()
	if !store.CarriesStreamID() {
		return config, nil
	}
	config.Metadata = bus.OwnMetadata(config.Metadata, 1)
	for key, value := range deployed.Metadata {
		if key == bus.StreamIDMetadataKey || strings.HasPrefix(key, topology.RecoveryMetadataPrefix) {
			config.Metadata[key] = value
		}
	}
	if config.Metadata[bus.StreamIDMetadataKey] == "" {
		if created.IsZero() {
			return nats.StreamConfig{}, errNoCreationTime
		}
		config.Metadata[bus.StreamIDMetadataKey] = id.Keyed(config.Name + "\x00" + created.UTC().Format(time.RFC3339Nano))
	}
	return config, nil
}
