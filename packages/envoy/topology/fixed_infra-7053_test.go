package topology_test

import (
	"encoding/json"
	"reflect"
	"slices"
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

// ENVOY_MAILBOXES' row keeps the native fixed settings, captures session mail, its fences and its
// barrier alone, denies no purge and is reserved. It takes 4,000,000 messages, and the bytes of that
// many copies at twice the 4,000 B of their mean, so that the count is reached first; each limit is
// at least twice the 500,000 unread copies of ten times today's load, an estimate that the row owes
// to fan-out's deciding run. The breaks it catches are a count limit left out, a byte limit that
// fills before the count, an input above half of either, and an estimate that names no one who owes
// the measured count.
func TestTheMailboxRowKeepsItsFixedSettings(t *testing.T) {
	t.Parallel()
	store := mailboxRow(t)
	if store.Owner != "INFRA-7052" || store.Source == "" || store.Writer == "" || store.WriteRule == "" || !store.BackedUp || !store.Reserved || len(store.Consumers) != 0 {
		t.Fatalf("incomplete mailbox row: %+v", store)
	}
	want := nats.StreamConfig{
		Name:        "ENVOY_MAILBOXES",
		Subjects:    []string{"notifications.envoy.mailbox.session.>", "notifications.envoy.mailbox.fence.>", "notifications.envoy.mailbox.hold.barrier"},
		Retention:   nats.LimitsPolicy,
		MaxMsgs:     4_000_000,
		MaxBytes:    30_518 << 20,
		Discard:     nats.DiscardNew,
		Storage:     nats.FileStorage,
		Replicas:    3,
		Duplicates:  72 * time.Hour,
		AllowMsgTTL: true,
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
	if copies, bytes := int64(4_000_000), store.Stream.MaxBytes; bytes < 2*4_000*copies || bytes-1<<20 >= 2*4_000*copies {
		t.Errorf("the mailbox row's byte limit is %d, want twice 4,000,000 copies of 4,000 B, %d, rounded up to a MiB", bytes, 2*4_000*copies)
	}
	unread := slices.IndexFunc(store.Sizing.Terms, func(term topology.Term) bool { return strings.HasPrefix(term.What, "unread session copies ") })
	if unread < 0 || store.Sizing.Terms[unread].Count.Value != "500000" || store.Sizing.Terms[unread].Size.Value != "4000" {
		t.Errorf("the mailbox row's input is %+v, want a term of 500,000 unread copies of 4,000 B", store.Sizing.Terms)
	}
	if owedBy := store.OwedBy(); !slices.Equal(owedBy, []string{"INFRA-8633"}) || !store.Unresolved() {
		t.Errorf("the mailbox row owes its input to %v and reads resolved (%t), want it owed to INFRA-8633 and unresolved", owedBy, !store.Unresolved())
	}
}

// ENVOY_ROLE_MAILBOXES' row has role mail's own settings, no age, message TTL, republish or denied
// delete or purge, and is reserved. Its byte limit holds twice the 2.75 million copies of 72 hours
// at ten times today's sends at about 2.3 KB each, the stand-in until INFRA-8535 gives the mean
// size, which the row names as owed, and it is unresolved while its max_msg_size is owed. The
// breaks it catches are a purge the role service needs denied, a copy that expires unread, a limit
// sized from today's sends, and a stand-in size that names no one who owes the measured one.
func TestTheRoleMailboxRowHoldsTenTimesTheRoleSendsOf72Hours(t *testing.T) {
	t.Parallel()
	store := rowNamed(t, topology.RoleMailboxStream)
	if store.Owner != "INFRA-7052" || store.Source == "" || store.Writer == "" || store.WriteRule == "" || !store.BackedUp || !store.Reserved || len(store.Consumers) != 0 {
		t.Fatalf("incomplete role mailbox row: %+v", store)
	}
	limit := store.Stream.MaxBytes
	want := topology.WireConfig{StreamConfig: nats.StreamConfig{
		Name:      "ENVOY_ROLE_MAILBOXES",
		Subjects:  []string{"notifications.envoy.mailbox.role.>"},
		Retention: nats.LimitsPolicy,
		MaxBytes:  limit,
		Discard:   nats.DiscardNew,
		Storage:   nats.FileStorage,
		Replicas:  3,
		Metadata:  map[string]string{topology.VersionMetadataKey: topology.Version, topology.InputsMetadataKey: topology.InputsDigest(topology.DefaultInputs())},
	}}
	if got := store.CreateConfig(); !reflect.DeepEqual(got, want) {
		t.Fatalf("role mailbox create = %+v, want %+v", got, want)
	}
	if least := int64(2 * 2_750_000 * 2_300); limit < least {
		t.Errorf("the role mailbox row's byte limit is %d, below twice 2.75 million copies of 2,300 B, %d", limit, least)
	}
	if owedBy := store.OwedBy(); !slices.Equal(owedBy, []string{"INFRA-8535"}) || !store.Unresolved() {
		t.Errorf("the role mailbox row owes its input to %v and reads resolved (%t), want it owed to INFRA-8535 and unresolved", owedBy, !store.Unresolved())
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
