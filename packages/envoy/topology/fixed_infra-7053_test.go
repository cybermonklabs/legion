package topology_test

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/topology"
)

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

// ENVOY_MAILBOXES' row holds session mail alone, is reserved, and its create
// sends none of the settings that nats-server cannot take back: no per-message TTL and no denied
// purge.
func TestTheMailboxRowKeepsItsFixedSettings(t *testing.T) {
	t.Parallel()
	store := mailboxRow(t)
	if store.Source == "" || store.Writer == "" || store.WriteRule == "" || !store.BackedUp || !store.Reserved || !reflect.DeepEqual(store.Consumers, []topology.Consumer{topology.CatchupOldMail()}) {
		t.Fatalf("incomplete mailbox row: %+v", store)
	}
	want := nats.StreamConfig{
		Name:       "ENVOY_MAILBOXES",
		Subjects:   []string{"notifications.envoy.mailbox.session.>"},
		Retention:  nats.LimitsPolicy,
		MaxBytes:   20_000_000_000,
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
	wire := topology.WireConfig{StreamConfig: want}
	if got := store.CreateConfig(); !reflect.DeepEqual(got, wire) {
		t.Fatalf("mailbox create = %+v, want %+v", got, wire)
	}
}

// KV_envoy_transfers' row holds one record for each session that moves, at most 96 KiB beside the
// header block of its conditional write and the line that its import adds, within 1 GiB.
func TestTheTransfersRowKeepsItsFixedSettings(t *testing.T) {
	t.Parallel()
	store := rowNamed(t, "KV_envoy_transfers")
	if store.Source == "" || store.Writer == "" || store.WriteRule == "" || !store.BackedUp || len(store.Consumers) != 0 || len(store.Owed()) != 0 {
		t.Fatalf("incomplete transfers row: %+v", store)
	}
	header := len("NATS/1.0\r\nNats-Expected-Last-Subject-Sequence: \r\n\r\n") + 20 + topology.RequestInfoHeaderMaxBytes
	want := topology.WireConfig{StreamConfig: nats.StreamConfig{
		Name:              "KV_envoy_transfers",
		Subjects:          []string{"$KV.envoy_transfers.>"},
		Retention:         nats.LimitsPolicy,
		Discard:           nats.DiscardNew,
		Storage:           nats.FileStorage,
		Replicas:          3,
		MaxMsgsPerSubject: 1,
		MaxBytes:          1 << 30,
		MaxMsgSize:        int32(96<<10 + header),
		MaxMsgs:           -1,
		MaxConsumers:      -1,
		Duplicates:        2 * time.Minute,
		AllowRollup:       true,
		AllowDirect:       true,
		DenyDelete:        true,
		Metadata:          map[string]string{topology.VersionMetadataKey: topology.Version, topology.InputsMetadataKey: topology.InputsDigest(topology.DefaultInputs())},
	}}
	if got := store.CreateConfig(); !reflect.DeepEqual(got, want) {
		t.Fatalf("transfers create = %+v, want %+v", got, want)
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
		{"transfers", func() topology.Store { return rowNamed(t, "KV_envoy_transfers") }, func(store topology.Store) {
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
				if name := store.Name(); name == "KV_envoy_session_consumers" {
					t.Errorf("%s became provisionable while a number of its byte limit is not known", name)
				}
			}
		})
	}
}
