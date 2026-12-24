package topology_test

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

// Check and Apply preserve independently planted recovery metadata for two stream identities,
// including through an update of another declared setting. This proves reconciliation, not the
// creation or read-back of recovery records by a restore command.
func TestCheckAndApplyKeepRecoveryChains(t *testing.T) {
	t.Parallel()
	h := startSourceHub(t)
	if _, err := h.apply(t, h.admin); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{testnats.SourceOrigin, testnats.SourceDestination} {
		for restore := 1; restore <= 2; restore++ {
			id := fmt.Sprintf("%s-restored-%d", name, restore)
			info := h.info(t, name)
			config := info.UpdateConfig(info.Config)
			config.Metadata = maps.Clone(config.Metadata)
			if config.Metadata == nil {
				config.Metadata = map[string]string{}
			}
			config.Metadata[topology.StreamIDMetadataKey] = id
			config.Metadata[reconcile.RecoveryMetadataPrefix+id] = fmt.Sprintf(
				`{ "fixture" : %d, "opaque" : ["keep", {"value":"verbatim"}] }`, restore)
			config.Description = "a setting Apply restores to the declaration"
			expected := maps.Clone(config.Metadata)
			if err := streamset.StreamAPI(testwait.Context(t), h.admin, "UPDATE", name, config, nil); err != nil {
				t.Fatal(err)
			}
			for _, difference := range h.check(t, h.admin) {
				if strings.HasPrefix(difference.Field, "metadata.") {
					t.Fatalf("Check treated a runtime recovery record as drift: %s", difference.String())
				}
			}
			changes, err := h.apply(t, h.admin)
			if err != nil || !slices.ContainsFunc(changes, func(c reconcile.Change) bool {
				return c.Stream == name && c.Field == "description"
			}) {
				t.Fatalf("Apply did not repair the declared setting: changes %v, error %v", changes, err)
			}
			if got := h.info(t, name).Config.Metadata; !maps.Equal(expected, got) {
				t.Fatalf("Apply changed %s's recovery chain: before %v, after %v", name, expected, got)
			}
			if differences := h.check(t, h.admin); len(differences) != 0 {
				t.Fatalf("Check after Apply: %v", differences)
			}
		}
	}
}

// The recovery exemption belongs only to nonempty stream-identity suffixes. An unrelated custom
// key, even one resembling the prefix or containing a newline, stays an escaped difference and
// Apply refuses it without deleting its value.
func TestRecoveryMetadataDoesNotHideUndeclaredKeys(t *testing.T) {
	t.Parallel()
	h := startSourceHub(t)
	if _, err := h.apply(t, h.admin); err != nil {
		t.Fatal(err)
	}
	info := h.info(t, testnats.SourceOrigin)
	config := info.UpdateConfig(info.Config)
	config.Metadata = maps.Clone(config.Metadata)
	if config.Metadata == nil {
		config.Metadata = map[string]string{}
	}
	for _, key := range []string{reconcile.RecoveryMetadataPrefix, "envoy_recovery_other", "custom\nkey"} {
		config.Metadata[key] = "keep this value"
	}
	if err := streamset.StreamAPI(testwait.Context(t), h.admin, "UPDATE", testnats.SourceOrigin, config, nil); err != nil {
		t.Fatal(err)
	}
	differences := h.check(t, h.admin)
	for _, key := range []string{reconcile.RecoveryMetadataPrefix, "envoy_recovery_other", "custom\nkey"} {
		if !slices.ContainsFunc(differences, func(d reconcile.Difference) bool {
			return d.Stream == testnats.SourceOrigin && d.Field == "metadata."+key
		}) {
			t.Fatalf("Check hid undeclared metadata %q: %v", key, differences)
		}
	}
	if !strings.Contains(fmt.Sprint(differences), `metadata."custom\nkey"`) {
		t.Fatalf("Check did not escape the metadata key: %v", differences)
	}
	if _, err := h.apply(t, h.admin); err == nil {
		t.Fatal("Apply accepted undeclared metadata")
	}
	if got := h.info(t, testnats.SourceOrigin).Config.Metadata; !maps.Equal(config.Metadata, got) {
		t.Fatalf("Apply discarded unknown metadata: before %v, after %v", config.Metadata, got)
	}
}

func TestRecoveryMetadataIsNotExemptOnConsumers(t *testing.T) {
	t.Parallel()
	h := startSourceHub(t)
	const durable = "metadata_reader"
	h.rows[1].Consumers = []topology.Consumer{{Config: nats.ConsumerConfig{
		Durable: durable, AckPolicy: nats.AckExplicitPolicy, AckWait: 30 * time.Second,
	}}}
	if _, err := h.apply(t, h.admin); err != nil {
		t.Fatal(err)
	}
	before, err := h.js.ConsumerInfo(testnats.SourceDestination, durable)
	if err != nil {
		t.Fatal(err)
	}
	config := before.Config
	config.Metadata = maps.Clone(config.Metadata)
	if config.Metadata == nil {
		config.Metadata = map[string]string{}
	}
	key := reconcile.RecoveryMetadataPrefix + "consumer-record"
	const value = `{ "opaque" : ["consumer", {"keep":"verbatim"}] }`
	config.Metadata[key] = value
	config.AckWait = time.Minute
	if _, err := h.js.UpdateConsumer(testnats.SourceDestination, &config); err != nil {
		t.Fatal(err)
	}
	if differences := h.check(t, h.admin); !slices.ContainsFunc(differences, func(d reconcile.Difference) bool {
		return d.Stream == testnats.SourceDestination && d.Consumer == durable && d.Field == "metadata."+key
	}) {
		t.Fatalf("Check exempted a consumer's recovery-looking key: %v", differences)
	}
	changes, err := h.apply(t, h.admin)
	if err == nil || !strings.Contains(err.Error(), "metadata."+key) {
		t.Fatalf("Apply did not refuse the consumer metadata: changes %v, error %v", changes, err)
	}
	if !slices.ContainsFunc(changes, func(c reconcile.Change) bool {
		return c.Stream == testnats.SourceDestination && c.Consumer == durable && c.Field == "ack_wait"
	}) {
		t.Fatalf("Apply did not repair the permitted consumer setting: %v", changes)
	}
	after, err := h.js.ConsumerInfo(testnats.SourceDestination, durable)
	if err != nil {
		t.Fatal(err)
	}
	if !before.Created.Equal(after.Created) || after.Config.Metadata[key] != value || after.Config.AckWait != 30*time.Second {
		t.Fatalf("Apply recreated the consumer, discarded its unknown value or failed its permitted update: %+v", after)
	}
}
