package topology_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/topology"
)

func requireNativeFixedMetadata(t *testing.T, store topology.Store) {
	t.Helper()
	if kinds(store) != 1 || store.Owner != "INFRA-7053" || store.Source == "" || store.Writer == "" || store.WriteRule == "" || !store.BackedUp {
		t.Fatalf("incomplete fixed declaration: %+v", store)
	}
	if store.Measured != nil || store.Sizing != nil || len(store.Consumers) != 0 {
		t.Fatalf("fixed settings declare sizing or consumers: %+v", store)
	}
}

func mailboxRow(t *testing.T) topology.Store {
	t.Helper()
	for _, store := range topology.Declared() {
		if store.Name() == topology.MailboxStream {
			return store
		}
	}
	t.Fatalf("the table holds no row %s", topology.MailboxStream)
	return topology.Store{}
}

// ENVOY_MAILBOXES' row keeps the native fixed settings, is reserved, takes atomic batch publishes,
// and declares no byte limit while a count of fan-out's part of its input is owed.
func TestTheMailboxRowKeepsItsFixedSettings(t *testing.T) {
	t.Parallel()
	store := mailboxRow(t)
	if store.Owner != "INFRA-7052" || store.Source == "" || store.Writer == "" || store.WriteRule == "" || !store.BackedUp || !store.Reserved || len(store.Consumers) != 0 {
		t.Fatalf("incomplete mailbox row: %+v", store)
	}
	want := nats.StreamConfig{
		Name:        "ENVOY_MAILBOXES",
		Subjects:    []string{"notifications.envoy.mailbox.>"},
		Retention:   nats.LimitsPolicy,
		Discard:     nats.DiscardNew,
		Storage:     nats.FileStorage,
		Replicas:    3,
		Duplicates:  72 * time.Hour,
		AllowMsgTTL: true,
		DenyPurge:   true,
		RePublish: &nats.RePublish{
			Source:      "notifications.envoy.mailbox.session.>",
			Destination: "envoy.live.session.>",
		},
	}
	if store.Stream == nil || !reflect.DeepEqual(*store.Stream, want) {
		t.Fatalf("mailbox row settings = %+v, want %+v", store.Stream, want)
	}
	want.Metadata = map[string]string{topology.VersionMetadataKey: topology.Version, topology.InputsMetadataKey: topology.InputsDigest(topology.DefaultInputs())}
	wire := topology.WireConfig{StreamConfig: want, AllowAtomicPublish: true}
	if got := store.CreateConfig(); !reflect.DeepEqual(got, wire) {
		t.Fatalf("mailbox create = %+v, want %+v", got, wire)
	}
	if !store.Unresolved() || len(store.Owed()) == 0 || store.Sizing == nil {
		t.Fatalf("the mailbox row reads resolved (%t) owing %v, want it unresolved while fan-out's counts are owed", !store.Unresolved(), store.Owed())
	}
}

func TestTransfersFixedSettingsContract(t *testing.T) {
	t.Parallel()
	store := topology.TransfersFixedSettings()
	requireNativeFixedMetadata(t, store)
	bucket := nats.KeyValueConfig{Bucket: "envoy_transfers", History: 1, Storage: nats.FileStorage, Replicas: 3}
	if store.Bucket == nil || !reflect.DeepEqual(*store.Bucket, bucket) {
		t.Fatalf("transfers fixed settings = %+v, want %+v", store.Bucket, bucket)
	}
	want := topology.WireConfig{StreamConfig: nats.StreamConfig{
		Name:              "KV_envoy_transfers",
		Subjects:          []string{"$KV.envoy_transfers.>"},
		Retention:         nats.LimitsPolicy,
		Discard:           nats.DiscardNew,
		Storage:           nats.FileStorage,
		Replicas:          3,
		MaxMsgsPerSubject: 1,
		MaxBytes:          -1,
		MaxMsgSize:        -1,
		MaxMsgs:           -1,
		MaxConsumers:      -1,
		Duplicates:        2 * time.Minute,
		AllowRollup:       true,
		AllowDirect:       true,
		DenyDelete:        true,
	}}
	if got := store.CreateConfig(); !reflect.DeepEqual(got, want) {
		t.Fatalf("transfers create = %+v, want bucket defaults %+v", got, want)
	}
}

func TestNativeFixedSettingsStayOutsideDeclaredTable(t *testing.T) {
	t.Parallel()
	for _, table := range []struct {
		name   string
		stores []topology.Store
	}{
		{"default", topology.Declared()},
		{"unset inputs", topology.DeclaredFor(topology.Inputs{})},
		{"another session age", topology.DeclaredFor(topology.Inputs{SessionMaxAge: time.Hour})},
	} {
		t.Run(table.name, func(t *testing.T) {
			if len(table.stores) == 0 {
				t.Fatal("the active table is empty")
			}
			for _, store := range table.stores {
				if name := store.Name(); name == "KV_envoy_transfers" || name == "KV_envoy_session_consumers" || name == "KV_envoy_session_marks" {
					t.Errorf("%s became provisionable before its owner supplied capacity", name)
				}
			}
		})
	}
}
