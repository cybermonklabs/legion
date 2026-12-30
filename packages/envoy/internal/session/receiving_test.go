package session

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestARewriteKeepsAReceivingCredentialOnlyForItsOwnRegistration(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		rewritten map[string]string
		known     bool
	}{
		{name: "another registration time", rewritten: map[string]string{"updated_at": `1`, "credential_at": `1`}},
		{name: "the same millisecond under another admission token", rewritten: map[string]string{"admission_token": `"second"`}},
		{name: "narrower projects under the same millisecond and token", rewritten: map[string]string{"projects": `[]`}},
		{name: "the same millisecond under the same admission token (control)", rewritten: map[string]string{"admission_token": `"first"`}, known: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client := setupNATS(t)
			now := clocktest.New(time.Now())
			registry := openBindingRegistry(t, client, WithSessionClock(now.Now))
			credential := listenerwire.SessionCredential{Person: "alice@example.com", Projects: []string{"PRIV"}, Broker: true, HeldTo: "PRIV"}
			entry := SessionEntry{MachineID: "listener-a", AdmissionToken: "first", Projects: credential.Projects, BrokerToken: true,
				Receiving: &ReceivingCredential{Credential: credential, Settled: true}}
			if _, _, err := registry.PutWithin(testwait.Context(t), "receiving-stamp", entry, nil); err != nil {
				t.Fatal(err)
			}
			stored, found, err := registry.StoredByWriter(testwait.Context(t), "receiving-stamp")
			if err != nil || !found {
				t.Fatalf("read receiving registration: found=%t err=%v", found, err)
			}
			if got, known := stored.ReceivingCredential(); !known || !got.Equal(credential) {
				t.Fatalf("registration lost its credential: %+v known=%t", got, known)
			}
			data, err := json.Marshal(stored)
			if err != nil {
				t.Fatal(err)
			}
			var members map[string]json.RawMessage
			if err := json.Unmarshal(data, &members); err != nil {
				t.Fatal(err)
			}
			for name, value := range row.rewritten {
				members[name] = json.RawMessage(value)
			}
			if data, err = json.Marshal(members); err != nil {
				t.Fatal(err)
			}
			kv, err := client.JS().KeyValue(bus.SessionBucket)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := kv.Put("receiving-stamp", data); err != nil {
				t.Fatal(err)
			}
			requireCredential := func(when string) {
				t.Helper()
				rewritten, found, err := registry.StoredByWriter(testwait.Context(t), "receiving-stamp")
				if err != nil || !found {
					t.Fatalf("read the registration %s: found=%t err=%v", when, found, err)
				}
				if got, known := rewritten.ReceivingCredential(); known != row.known || known && !got.Equal(credential) {
					t.Fatalf("a rewrite with %s has the credential %+v, known=%t %s; want known=%t", row.name, got, known, when, row.known)
				}
				if held := rewritten.Receiving != nil; held != row.known {
					t.Errorf("a rewrite with %s holds a credential=%t %s, want %t", row.name, held, when, row.known)
				}
			}
			requireCredential("after the rewrite")
			now.Advance(time.Second)
			if _, _, _, err := registry.PutClearingGap(testwait.Context(t), "receiving-stamp", "listener-a", true); err != nil {
				t.Fatal(err)
			}
			requireCredential("after the next write that keeps the registration")
		})
	}
}

func TestAStaleClaimCompletionCannotReplaceANewerReceivingCredential(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	registry := openBindingRegistry(t, client)
	ctx := testwait.Context(t)
	first := ReceivingCredential{Credential: listenerwire.SessionCredential{Person: "alice@example.com", Projects: []string{"PRIV"}, Broker: true}, Settled: true}
	second := ReceivingCredential{Credential: listenerwire.SessionCredential{Person: "bob@example.com", Projects: []string{"PUB"}, Broker: true}, Settled: true}
	if _, _, err := registry.PutWithin(ctx, "receiving-claim", SessionEntry{MachineID: "listener-a", AdmissionToken: "first", Projects: first.Credential.Projects, Receiving: &first}, nil); err != nil {
		t.Fatal(err)
	}
	_, _, registration, err := registry.PutClearingGap(ctx, "receiving-claim", "listener-a", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := registry.PutWithin(ctx, "receiving-claim", SessionEntry{MachineID: "listener-a", AdmissionToken: "second", Projects: second.Credential.Projects, Receiving: &second}, nil); err != nil {
		t.Fatal(err)
	}
	if err := registry.ClaimCredentialWithin(ctx, "receiving-claim", registration, TokenProjects{Named: first.Credential.Projects}, true, first); err != nil {
		t.Fatal(err)
	}
	stored, found, err := registry.StoredByWriter(ctx, "receiving-claim")
	if err != nil || !found {
		t.Fatalf("read current registration: found=%t err=%v", found, err)
	}
	if got, known := stored.ReceivingCredential(); !known || !got.Equal(second.Credential) {
		t.Fatalf("stale completion replaced the receiving credential: %+v known=%t", got, known)
	}
}

func TestReceivingReportSettlementDoesNotCancelCredentialNarrowing(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	registry := openBindingRegistry(t, client)
	other := openBindingRegistry(t, client)
	ctx := testwait.Context(t)
	credential := listenerwire.SessionCredential{Person: "alice@example.com", Projects: []string{"INFRA", "PRIV"}, Broker: true}
	entry := SessionEntry{MachineID: "listener-a", AdmissionToken: "same-registration", Projects: credential.Projects, BrokerToken: true,
		Receiving: &ReceivingCredential{Credential: credential}}
	if _, _, err := registry.PutWithin(ctx, "settlement-narrowing", entry, nil); err != nil {
		t.Fatal(err)
	}
	held, err := registry.ReadCredential(ctx, "settlement-narrowing")
	if err != nil {
		t.Fatal(err)
	}
	registry.callThrough(t, &raceOnFirstWrite{KeyValue: registry.watcher.KV().Legacy(), before: func() {
		stored, found, err := other.StoredByWriter(ctx, "settlement-narrowing")
		if err != nil || !found {
			t.Fatalf("read the registration to settle: found=%t err=%v", found, err)
		}
		registration := claimRegistrationOf(stored)
		if err := other.ClaimCredentialWithin(ctx, "settlement-narrowing", registration, TokenProjects{Named: credential.Projects}, true,
			ReceivingCredential{Credential: credential, Settled: true}); err != nil {
			t.Fatal(err)
		}
	}})
	_, narrowed, err := registry.NarrowCredentialWithin(ctx, "settlement-narrowing", held, []string{"INFRA"})
	if err != nil || !narrowed {
		t.Fatalf("narrow after settlement: narrowed=%t err=%v", narrowed, err)
	}
	stored, found, err := other.StoredByWriter(ctx, "settlement-narrowing")
	if err != nil || !found || len(stored.Projects) != 1 || stored.Projects[0] != "INFRA" ||
		stored.Receiving == nil || len(stored.Receiving.Credential.Projects) != 1 || stored.Receiving.Credential.Projects[0] != "INFRA" {
		t.Fatalf("settlement left the refused credential unnarrowed: %+v found=%t err=%v", stored, found, err)
	}
}

// TestANarrowingLeavesTheReceivingCredentialUnreported: a narrowing takes the projects from the
// receiving credential too, and the use that Dispatch was told of is that of the wider credential, so
// the narrower one stands as not reported. Controls: a narrowing that takes nothing keeps the report,
// and one of a credential that another person's claim replaced since the read writes nothing.
func TestANarrowingLeavesTheReceivingCredentialUnreported(t *testing.T) {
	t.Parallel()
	both := []string{"INFRA", "PRIV"}
	person := func(name string, projects ...string) *ReceivingCredential {
		return &ReceivingCredential{Credential: listenerwire.SessionCredential{Person: name, Projects: projects, Broker: true}}
	}
	for _, row := range []struct {
		name     string
		named    []string
		claimed  *ReceivingCredential
		want     *ReceivingCredential
		settled  bool
		replaced bool
	}{
		{name: "a project fewer", named: []string{"INFRA"}, want: person("alice", "INFRA")},
		{name: "none of its projects", named: []string{"NEW"}},
		{name: "control: every project", named: both, want: person("alice", both...), settled: true},
		{name: "control: another person's claim since the read", named: []string{"INFRA"}, claimed: person("bob", both...), want: person("bob", both...), replaced: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			registry := openBindingRegistry(t, setupNATS(t))
			ctx := testwait.Context(t)
			const sessionID = "narrowed-receiving"
			reported := person("alice", both...)
			reported.Settled = true
			if _, _, err := registry.PutWithin(ctx, sessionID, SessionEntry{MachineID: "listener-a", AdmissionToken: "first", Projects: both, BrokerToken: true, Receiving: reported}, nil); err != nil {
				t.Fatal(err)
			}
			held, err := registry.ReadCredential(ctx, sessionID)
			if err != nil {
				t.Fatal(err)
			}
			if row.claimed != nil {
				stored, _, err := registry.StoredByWriter(ctx, sessionID)
				if err != nil {
					t.Fatal(err)
				}
				if err := registry.ClaimCredentialWithin(ctx, sessionID, claimRegistrationOf(stored), TokenProjects{Named: both}, true, *row.claimed); err != nil {
					t.Fatal(err)
				}
			}

			if _, _, err := registry.NarrowCredentialWithin(ctx, sessionID, held, row.named); errors.Is(err, ErrCredentialReplaced) != row.replaced || err != nil && !row.replaced {
				t.Fatalf("narrow to %v: %v; want the credential replaced: %t", row.named, err, row.replaced)
			}

			stored, found, err := registry.StoredByWriter(ctx, sessionID)
			if err != nil || !found {
				t.Fatalf("read the narrowed registration: found=%t err=%v", found, err)
			}
			credential, known := stored.ReceivingCredential()
			if row.want == nil {
				if known || stored.Receiving != nil || stored.CredentialRecorded() {
					t.Fatalf("a narrowing to no project left the credential %+v, recorded %t; want none", stored.Receiving, stored.CredentialRecorded())
				}
				return
			}
			if !known || !credential.Equal(row.want.Credential) || stored.Receiving.Settled != row.settled {
				t.Fatalf("the entry receives under %+v, known %t; want %+v, reported %t", stored.Receiving, known, row.want.Credential, row.settled)
			}
		})
	}
}
