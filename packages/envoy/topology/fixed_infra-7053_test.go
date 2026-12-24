package topology_test

import (
	"encoding/json"
	"reflect"
	"strings"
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

func TestMailboxFixedSettingsContract(t *testing.T) {
	t.Parallel()
	store := topology.MailboxFixedSettings()
	requireNativeFixedMetadata(t, store)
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
		t.Fatalf("mailbox fixed settings = %+v, want %+v", store.Stream, want)
	}
	wire := topology.WireConfig{StreamConfig: want, AllowAtomicPublish: true}
	if got := store.CreateConfig(); !reflect.DeepEqual(got, wire) {
		t.Fatalf("mailbox create = %+v, want %+v", got, wire)
	}
}

// envoy_transfers keeps one version of each key and no age, takes atomic batch publishes and
// per-message TTLs, as its Source's Decision 88 states, and its create sends both: allow_msg_ttl in
// its rendered bucket stream and allow_atomic beside it.
func TestTransfersFixedSettingsContract(t *testing.T) {
	t.Parallel()
	store := topology.TransfersFixedSettings()
	requireNativeFixedMetadata(t, store)
	bucket := nats.KeyValueConfig{Bucket: "envoy_transfers", History: 1, Storage: nats.FileStorage, Replicas: 3}
	if store.Bucket == nil || !reflect.DeepEqual(*store.Bucket, bucket) {
		t.Fatalf("transfers fixed settings = %+v, want %+v", store.Bucket, bucket)
	}
	if !store.AllowAtomic || !store.AllowMsgTTL || !strings.Contains(store.Source, "Decision 88") {
		t.Fatalf("transfers fixed settings allow atomic %t and message TTLs %t from %q, want both from Decision 88", store.AllowAtomic, store.AllowMsgTTL, store.Source)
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
		AllowMsgTTL:       true,
	}, AllowAtomicPublish: true}
	if got := store.CreateConfig(); !reflect.DeepEqual(got, want) {
		t.Fatalf("transfers create = %+v, want bucket defaults with atomic publication and message TTLs %+v", got, want)
	}
}

func TestNativeFixedSettingsAreIndependentlyMutable(t *testing.T) {
	t.Parallel()
	for _, declaration := range []struct {
		name     string
		newStore func() topology.Store
		edit     func(topology.Store)
	}{
		{"mailbox", topology.MailboxFixedSettings, func(store topology.Store) {
			store.Stream.Name = "CHANGED"
			store.Stream.Subjects[0] = "changed.>"
			store.Stream.RePublish.Source = "changed.>"
			store.Stream.RePublish.Destination = "other.>"
			store.Stream.RePublish.HeadersOnly = true
			store.Stream.MaxBytes = 1 << 20
		}},
		{"transfers", topology.TransfersFixedSettings, func(store topology.Store) {
			store.Bucket.Bucket = "changed"
			store.Bucket.History = 2
			store.Bucket.TTL = time.Minute
			store.Bucket.MaxBytes = 1 << 20
			store.Bucket.MaxValueSize = 1024
		}},
	} {
		t.Run(declaration.name, func(t *testing.T) {
			original := declaration.newStore()
			want, err := json.Marshal(original)
			if err != nil {
				t.Fatal(err)
			}
			changed := declaration.newStore()
			declaration.edit(changed)
			changed.AllowAtomic, changed.AllowMsgTTL, changed.NoRollup = true, true, true
			changed.Owner, changed.Source, changed.Writer, changed.WriteRule = "changed", "changed", "changed", "changed"
			changed.BackedUp = false
			if reflect.DeepEqual(changed, original) {
				t.Fatal("the mutation control changed no settings")
			}
			for _, untouched := range []topology.Store{original, declaration.newStore()} {
				got, err := json.Marshal(untouched)
				if err != nil {
					t.Fatal(err)
				}
				if string(got) != string(want) {
					t.Fatalf("mutating one declaration changed another: got %s, want %s", got, want)
				}
			}
		})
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
		{"single server", topology.DeclaredFor(topology.Inputs{Replicas: 1, SessionMaxAge: time.Hour})},
		{"cluster", topology.DeclaredFor(topology.Inputs{Replicas: 3, SessionMaxAge: 4 * time.Hour})},
	} {
		t.Run(table.name, func(t *testing.T) {
			if len(table.stores) == 0 {
				t.Fatal("the active table is empty")
			}
			for _, store := range table.stores {
				if name := store.Name(); name == "ENVOY_MAILBOXES" || name == "KV_envoy_transfers" {
					t.Errorf("%s became provisionable before its owner supplied capacity", name)
				}
			}
		})
	}
}
