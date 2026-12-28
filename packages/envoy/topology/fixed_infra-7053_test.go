package topology_test

import (
	"encoding/json"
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

// ENVOY_MAILBOXES' row is session mail's alone, and only its max_msg_size waits for an input.
// nats-server refuses an update that turns allow_msg_ttl or deny_purge off again, so a row that sets
// either is wrong for good once a stack has made the stream.
func TestTheMailboxRowKeepsItsFixedSettings(t *testing.T) {
	t.Parallel()
	store := mailboxRow(t)
	if store.Owner != "INFRA-7052" || store.Source == "" || store.Writer == "" || store.WriteRule == "" || !store.BackedUp || !store.Reserved || len(store.Consumers) != 0 {
		t.Fatalf("incomplete mailbox row: %+v", store)
	}
	want := nats.StreamConfig{
		Name:       "ENVOY_MAILBOXES",
		Subjects:   []string{"notifications.envoy.mailbox.session.>", "notifications.envoy.mailbox.hold.barrier"},
		Retention:  nats.LimitsPolicy,
		MaxBytes:   171_662 << 20,
		Discard:    nats.DiscardNew,
		MaxAge:     72 * time.Hour,
		Storage:    nats.FileStorage,
		Replicas:   3,
		Duplicates: 2 * time.Minute,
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
	if owed := store.Owed(); len(owed) != 0 || store.MaxMsgSizeOwed == nil || !store.Unresolved() {
		t.Fatalf("the mailbox row owes %v and the max_msg_size %+v, want its max_msg_size alone owed and the row unresolved", owed, store.MaxMsgSizeOwed)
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

func TestNativeFixedSettingsAreIndependentlyMutable(t *testing.T) {
	t.Parallel()
	for _, declaration := range []struct {
		name     string
		newStore func() topology.Store
		edit     func(topology.Store)
	}{
		{"mailbox", func() topology.Store { return mailboxRow(t) }, func(store topology.Store) {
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
		{"another session age", topology.DeclaredFor(topology.Inputs{SessionMaxAge: time.Hour})},
	} {
		t.Run(table.name, func(t *testing.T) {
			if len(table.stores) == 0 {
				t.Fatal("the active table is empty")
			}
			for _, store := range table.stores {
				if name := store.Name(); name == "KV_envoy_transfers" || name == "KV_envoy_session_consumers" {
					t.Errorf("%s became provisionable before its owner supplied capacity", name)
				}
			}
		})
	}
}
