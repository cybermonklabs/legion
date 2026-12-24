//go:build natslive

package fanouttest

import (
	"reflect"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// configsOf is the stream configuration of each store of stores by its stream's name, each with its
// stream identity checked present and then left out, since every call of declared draws new ones.
func configsOf(t *testing.T, stores []topology.Store) map[string]natsgo.StreamConfig {
	t.Helper()
	out := map[string]natsgo.StreamConfig{}
	for _, s := range stores {
		config := s.Config()
		if s.Stream != nil {
			if config.Metadata[bus.StreamIDMetadataKey] == "" {
				t.Errorf("%s carries no stream identity in its metadata: %v", config.Name, config.Metadata)
			}
			config.Metadata = nil
		}
		out[config.Name] = config
	}
	return out
}

// A positive presence age gives envoy_presence that MaxAge and a duplicate window no longer than
// it: 30 seconds gives both 30 seconds, 3 minutes keeps the two-minute window bucketStream sets,
// and zero changes nothing. The presence row keeps its stream identity and every other setting,
// and every other store is unchanged.
func TestThePresenceAgeShortensItsDuplicateWindow(t *testing.T) {
	t.Parallel()
	presence := "KV_" + native.PresenceBucket
	base := configsOf(t, declared(Options{}))
	for _, row := range []struct {
		age, maxAge, duplicates time.Duration
	}{
		{age: 30 * time.Second, maxAge: 30 * time.Second, duplicates: 30 * time.Second},
		{age: 3 * time.Minute, maxAge: 3 * time.Minute, duplicates: 2 * time.Minute},
		{age: 0, maxAge: 0, duplicates: 2 * time.Minute},
	} {
		got := configsOf(t, declared(Options{PresenceAge: row.age}))
		held := got[presence]
		if held.MaxAge != row.maxAge || held.Duplicates != row.duplicates {
			t.Errorf("a presence age of %v gives %s MaxAge %v and Duplicates %v, want %v and %v", row.age, presence, held.MaxAge, held.Duplicates, row.maxAge, row.duplicates)
		}
		kept := base[presence]
		kept.MaxAge, kept.Duplicates = held.MaxAge, held.Duplicates
		if !reflect.DeepEqual(held, kept) {
			t.Errorf("a presence age of %v changes %s beyond its age and duplicate window: %+v, want %+v", row.age, presence, held, kept)
		}
		for name, config := range got {
			if name != presence && !reflect.DeepEqual(config, base[name]) {
				t.Errorf("a presence age of %v changes %s: %+v, want %+v", row.age, name, config, base[name])
			}
		}
	}
}
