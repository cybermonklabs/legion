package session

// scope_test.go holds what the session stores record of the credential a session registered on:
// the entry's broker-token mark and projects (SessionEntry.CredentialAt, CredentialRecorded), which
// a role claim's refresh with a broker token writes as its own token's, and the known-session
// record's projects (KnownSession.Scope, ScopeRecorded), which a registration's write stands on
// only where the bucket's leader holds them, and which the store's rows hold behind one shared
// pointer (knownRow).

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A store row gives back every field of the record it was made from, its scope and the layout of a
// record stored in chunks among them: each field of KnownSession is set here by reflection, so a
// field KnownSession gains and the row drops fails the row. Rows stored whole with one scope share
// its one copy, which neither a caller's later change to the projects it built the scope from nor
// a change to the list a reader is answered reaches. Control: a row of another scope holds another
// copy.
func TestAKnownRowKeepsEveryFieldOfItsRecord(t *testing.T) {
	t.Parallel()
	var record KnownSession
	built := []string{"INFRA"}
	value := reflect.ValueOf(&record).Elem()
	for i := range value.NumField() {
		field := value.Field(i)
		switch field.Kind() {
		case reflect.String:
			field.SetString(value.Type().Field(i).Name)
		case reflect.Slice:
			field.Set(reflect.ValueOf([]string{value.Type().Field(i).Name}))
		case reflect.Int64:
			field.SetInt(int64(1000 + i))
		case reflect.Bool:
			field.SetBool(true)
		case reflect.Pointer:
			field.Set(reflect.ValueOf(NewKnownScope(record.Principal, built)))
		default:
			t.Fatalf("KnownSession.%s is a %s, which this test sets no value of", value.Type().Field(i).Name, field.Kind())
		}
	}
	layout := kvchunk.Layout{Generation: "g1", Chunks: 2, Bytes: 10, SHA256: "sum"}
	for name, stored := range map[string]kvchunk.Layout{"stored whole": {}, "stored in chunks": layout} {
		row := newKnownRow(record, stored)
		if got := row.session(); !reflect.DeepEqual(got, record) {
			t.Errorf("a row %s gives back %+v (scope %+v), want %+v (scope %+v)", name, got, got.Scope, record, record.Scope)
		}
		if row.stored() != stored {
			t.Errorf("a row %s holds layout %+v, want %+v", name, row.stored(), stored)
		}
	}
	first, second := newKnownRow(record, kvchunk.Layout{}), newKnownRow(record, kvchunk.Layout{})
	if first.session().Scope != second.session().Scope {
		t.Errorf("two rows of one scope hold two copies of it")
	}
	built[0] = "CHANGED"
	first.session().Scope.Projects()[0] = "CHANGED"
	first.session().ScopeProjects()[0] = "CHANGED"
	if got := second.session().ScopeProjects(); !slices.Equal(got, []string{"INFRA"}) {
		t.Errorf("a caller's change reached the scope rows share: %v", got)
	}
	other := record
	other.Scope = NewKnownScope(record.Principal, []string{"PRIV"})
	if newKnownRow(other, kvchunk.Layout{}).session().Scope == first.session().Scope {
		t.Errorf("control: a row of another scope shares the first scope's copy")
	}
}

// A role claim's refresh keeps the session's own credential, recorded as it was, whatever the
// claim's credential: the claim may yet be refused, and a refused claim changes no credential. A
// claim that landed then records its credential (ClaimCredentialWithin, which cmd/listener's
// roleSetHandler calls for a broker token's claim and over a cleared entry): a session a service
// credential registered that claims with a broker token naming INFRA reads as that token's from
// then on. Control: the client instance id the registration carried is kept throughout.
func TestAClaimsRefreshKeepsTheCredentialAndALandedClaimRecordsItsOwn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name               string
		registered         SessionEntry
		landed             bool
		wantProjects       []string
		wantBrokerToken    bool
		wantAfterRefresh   []string
		brokerAfterRefresh bool
	}{
		{"a service registration whose broker claim lands", SessionEntry{MachineID: "edge-a", Projects: []string{}, ClientInstanceID: "instance-kept"},
			true, []string{"INFRA"}, true, []string{}, false},
		{"a broker registration whose broker claim is refused", SessionEntry{MachineID: "edge-a", Projects: []string{"PRIV"}, BrokerToken: true, ClientInstanceID: "instance-kept"},
			false, []string{"PRIV"}, true, []string{"PRIV"}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client := setupNATS(t)
			r := openBindingRegistry(t, client)
			ctx := testwait.Context(t)
			const sessionID = "ses_claim_credential"
			if _, _, err := r.PutWithin(ctx, sessionID, row.registered, nil); err != nil {
				t.Fatalf("register %s: %v", sessionID, err)
			}
			read := func(what string) SessionEntry {
				t.Helper()
				stored, found, err := r.StoredByWriter(ctx, sessionID)
				if err != nil || !found {
					t.Fatalf("read %s %s: found %t, %v", sessionID, what, found, err)
				}
				return stored
			}
			_, own, registration, err := r.PutClearingGap(ctx, sessionID, "edge-a", true)
			if err != nil || !own {
				t.Fatalf("refresh %s for its claim: own %t, %v", sessionID, own, err)
			}
			refreshed := read("after the refresh")
			if !slices.Equal(refreshed.Projects, row.wantAfterRefresh) || refreshed.BrokerToken != row.brokerAfterRefresh || !refreshed.CredentialRecorded() {
				t.Errorf("the refresh left projects %v, broker token %t, credential recorded %t; want the registration's %v, %t, recorded",
					refreshed.Projects, refreshed.BrokerToken, refreshed.CredentialRecorded(), row.wantAfterRefresh, row.brokerAfterRefresh)
			}
			if row.landed {
				if err := r.ClaimCredentialWithin(ctx, sessionID, registration, []string{"INFRA"}, true); err != nil {
					t.Fatalf("record the landed claim's credential: %v", err)
				}
			}
			stored := read("after the claim")
			if !slices.Equal(stored.Projects, row.wantProjects) || stored.BrokerToken != row.wantBrokerToken || !stored.CredentialRecorded() {
				t.Errorf("the claim left projects %v, broker token %t, credential recorded %t (credential_at %d, updated_at %d); want %v, %t, recorded",
					stored.Projects, stored.BrokerToken, stored.CredentialRecorded(), stored.CredentialAt, stored.UpdatedAt, row.wantProjects, row.wantBrokerToken)
			}
			if stored.ClientInstanceID != "instance-kept" {
				t.Errorf("control: the claim left client instance %q, want the registration's instance-kept", stored.ClientInstanceID)
			}
		})
	}
}

// A claim's credential is written only over the registration its refresh left, never over a newer
// one: a service claim whose refresh cleared a missing entry, overtaken by a broker registration
// naming PRIV, leaves that registration's [PRIV] standing rather than marking it a service's; a
// broad broker claim naming [INFRA PRIV], overtaken by a narrower registration naming [INFRA],
// leaves [INFRA]; and a write that loses to a registration landing between its read and its write
// reads again and writes nothing over it. Each row runs on a clock that moves between the writes
// and on one frozen in a single millisecond, where only the newer registration's admission token
// tells it from the claim's. Control: with nothing between the refresh and the claim, the claim's
// credential is written.
func TestAClaimsCredentialIsWrittenOnlyOverTheRegistrationItsRefreshLeft(t *testing.T) {
	t.Parallel()
	type step func(t *testing.T, r *SessionRegistry, now *clocktest.Fake, sessionID string, frozen bool)
	register := func(admission string, projects []string, brokerToken bool) step {
		return func(t *testing.T, r *SessionRegistry, now *clocktest.Fake, sessionID string, frozen bool) {
			t.Helper()
			if !frozen {
				now.Advance(time.Second)
			}
			entry := SessionEntry{MachineID: "edge-a", Projects: projects, BrokerToken: brokerToken, AdmissionToken: admission}
			if _, _, err := r.PutWithin(testwait.Context(t), sessionID, entry, nil); err != nil {
				t.Fatalf("register %s: %v", sessionID, err)
			}
		}
	}
	for _, row := range []struct {
		name        string
		registered  step
		between     step
		racing      bool
		claims      []string
		claimBroker bool
		want        []string
		wantBroker  bool
	}{
		{"a service claim over a missing entry, then a broker registration", nil, register("admission-b", []string{"PRIV"}, true), false, []string{}, false, []string{"PRIV"}, true},
		{"a broad broker claim, then a narrower registration", register("admission-a", []string{"INFRA", "PRIV"}, true), register("admission-b", []string{"INFRA"}, true), false, []string{"INFRA", "PRIV"}, true, []string{"INFRA"}, true},
		{"a broker registration landing between the claim's read and its write", register("admission-a", []string{}, false), register("admission-b", []string{"PRIV"}, true), true, []string{"INFRA"}, true, []string{"PRIV"}, true},
		{"control: nothing between the refresh and the claim", register("admission-a", []string{}, false), nil, false, []string{"INFRA"}, true, []string{"INFRA"}, true},
	} {
		for _, frozen := range []bool{false, true} {
			clockName := "a moving clock"
			if frozen {
				clockName = "a frozen clock"
			}
			t.Run(row.name+", "+clockName, func(t *testing.T) {
				t.Parallel()
				client := setupNATS(t)
				now := clocktest.New(time.Date(2026, 12, 21, 6, 0, 0, 0, time.UTC))
				r := openBindingRegistry(t, client, WithSessionClock(now.Now))
				other := openBindingRegistry(t, client, WithSessionClock(now.Now))
				ctx := testwait.Context(t)
				const sessionID = "ses_claim_fence"
				if row.registered != nil {
					row.registered(t, r, now, sessionID, frozen)
				}
				if !frozen {
					now.Advance(time.Second)
				}
				_, _, registration, err := r.PutClearingGap(ctx, sessionID, "edge-a", true)
				if err != nil {
					t.Fatalf("refresh %s for its claim: %v", sessionID, err)
				}
				switch {
				case row.racing:
					useKV(t, r, &raceOnFirstWrite{KeyValue: r.watcher.KV().Legacy(), before: func() { row.between(t, other, now, sessionID, frozen) }})
				case row.between != nil:
					row.between(t, other, now, sessionID, frozen)
				}
				if err := r.ClaimCredentialWithin(ctx, sessionID, registration, row.claims, row.claimBroker); err != nil {
					t.Fatalf("record the claim's credential: %v", err)
				}
				stored, found, err := other.StoredByWriter(ctx, sessionID)
				if err != nil || !found {
					t.Fatalf("read %s: found %t, %v", sessionID, found, err)
				}
				if !slices.Equal(stored.Projects, row.want) || stored.BrokerToken != row.wantBroker || !stored.CredentialRecorded() {
					t.Errorf("the entry reads projects %v, broker token %t, recorded %t (updated_at %d, registration %+v); want %v, %t, recorded",
						stored.Projects, stored.BrokerToken, stored.CredentialRecorded(), stored.UpdatedAt, registration, row.want, row.wantBroker)
				}
			})
		}
	}
}

// A refused registration narrows the projects an entry records to those the refused token names,
// and only over the credential its first read found (NarrowCredentialWithin): an entry of
// [INFRA PRIV] refused for a token naming [INFRA NEW] reads [INFRA], never NEW, with every other
// field as it stood; one refused for a token naming none of its projects reads [] with its
// credential as one nothing recorded, never as a token of no project's, which every token is shown;
// a gap mark or a role claim's refresh landing between the read and the write keeps that
// credential, so the write that lost reads again and narrows; a role claim's credential naming
// [INFRA PRIV QA] landing there keeps [INFRA PRIV QA], and a registration naming [INFRA PRIV]
// admitted there keeps [INFRA PRIV]. Each row runs on a clock that moves between the writes and on
// one frozen in a single millisecond, where only the admitted registration's admission token tells
// it from the one the refusal read. Controls: a registration admitted after the narrowing writes
// [INFRA PRIV] as every registration does, and a token naming every project of the entry writes
// nothing.
func TestARefusedRegistrationNarrowsOnlyTheCredentialItRead(t *testing.T) {
	t.Parallel()
	type step func(t *testing.T, r *SessionRegistry, now *clocktest.Fake, sessionID string, frozen bool)
	register := func(admission string) step {
		return func(t *testing.T, r *SessionRegistry, now *clocktest.Fake, sessionID string, frozen bool) {
			t.Helper()
			if !frozen {
				now.Advance(time.Second)
			}
			entry := SessionEntry{MachineID: "listener-a", Projects: []string{"INFRA", "PRIV"}, BrokerToken: true, AdmissionToken: admission,
				Delivery: DeliveryConsumer, Epoch: "epoch-1", ConsumerStart: 7}
			if _, _, err := r.PutWithin(testwait.Context(t), sessionID, entry, nil); err != nil {
				t.Fatalf("register %s: %v", sessionID, err)
			}
		}
	}
	// claim refreshes the entry for a role claim (PutClearingGap) and, where projects is set, records
	// the credential of a claim that landed with a token listing them, a broker token's where broker.
	claim := func(projects []string, broker bool) step {
		return func(t *testing.T, r *SessionRegistry, now *clocktest.Fake, sessionID string, frozen bool) {
			t.Helper()
			if !frozen {
				now.Advance(time.Second)
			}
			_, _, registration, err := r.PutClearingGap(testwait.Context(t), sessionID, "listener-a", false)
			if err != nil {
				t.Fatalf("refresh %s for a claim: %v", sessionID, err)
			}
			if projects == nil {
				return
			}
			if err := r.ClaimCredentialWithin(testwait.Context(t), sessionID, registration, projects, broker); err != nil {
				t.Fatalf("record the claim's credential on %s: %v", sessionID, err)
			}
		}
	}
	const gap = "a-gap-mark"
	mark := func(t *testing.T, r *SessionRegistry, _ *clocktest.Fake, sessionID string, _ bool) {
		t.Helper()
		if err := r.SetRepositoryGap(testwait.Context(t), sessionID, gap, nil); err != nil {
			t.Fatalf("mark %s's repository gap: %v", sessionID, err)
		}
	}
	for _, row := range []struct {
		name string
		// token is the refused registration's projects; between lands between the narrowing's
		// first read and its write, and after once the narrowing returned.
		token          []string
		between, after step
		want           []string
		admission      string
		// recorded is whether the entry's credential reads as recorded; kept, whether every field
		// but the projects and the credential's mark stands as the refusal read it; gap, the gap
		// mark the entry carries; narrows, whether the narrowing answers that it wrote.
		recorded, kept bool
		gap            string
		narrows        bool
	}{
		{"a narrower token", []string{"INFRA", "NEW"}, nil, nil, []string{"INFRA"}, "admission-a", true, true, "", true},
		{"a token naming none of the entry's projects", []string{"NEW"}, nil, nil, []string{}, "admission-a", false, true, "", true},
		{"a gap mark between the read and the write", []string{"INFRA"}, mark, nil, []string{"INFRA"}, "admission-a", true, true, gap, true},
		{"a role claim's refresh between the read and the write", []string{"INFRA"}, claim(nil, true), nil, []string{"INFRA"}, "admission-a", true, false, "", true},
		{"a role claim's credential between the read and the write", []string{"INFRA"}, claim([]string{"INFRA", "PRIV", "QA"}, true), nil, []string{"INFRA", "PRIV", "QA"}, "admission-a", true, false, "", false},
		{"a service role claim's credential of the same projects between the read and the write", []string{"INFRA"}, claim([]string{"INFRA", "PRIV"}, false), nil, []string{"INFRA", "PRIV"}, "admission-a", true, false, "", false},
		{"a registration admitted between the read and the write", []string{"INFRA"}, register("admission-b"), nil, []string{"INFRA", "PRIV"}, "admission-b", true, false, "", false},
		{"control: a registration admitted after the narrowing", []string{"INFRA"}, nil, register("admission-b"), []string{"INFRA", "PRIV"}, "admission-b", true, false, "", true},
		{"control: a token naming every project of the entry", []string{"INFRA", "NEW", "PRIV"}, nil, nil, []string{"INFRA", "PRIV"}, "admission-a", true, true, "", false},
	} {
		for _, frozen := range []bool{false, true} {
			clockName := "a moving clock"
			if frozen {
				clockName = "a frozen clock"
			}
			t.Run(row.name+", "+clockName, func(t *testing.T) {
				t.Parallel()
				client := setupNATS(t)
				now := clocktest.New(time.Date(2026, 12, 23, 6, 0, 0, 0, time.UTC))
				r := openBindingRegistry(t, client, WithSessionClock(now.Now))
				other := openBindingRegistry(t, client, WithSessionClock(now.Now))
				ctx := testwait.Context(t)
				const sessionID = "ses_refusal_fence"
				register("admission-a")(t, r, now, sessionID, frozen)
				read, found, err := other.StoredByWriter(ctx, sessionID)
				if err != nil || !found {
					t.Fatalf("read %s: found %t, %v", sessionID, found, err)
				}
				if row.between != nil {
					useKV(t, r, &raceOnFirstWrite{KeyValue: r.watcher.KV().Legacy(), before: func() { row.between(t, other, now, sessionID, frozen) }})
				}
				wrote, narrows, err := r.NarrowCredentialWithin(ctx, sessionID, row.token)
				if err != nil {
					t.Fatalf("narrow %s's credential: %v", sessionID, err)
				}
				if narrows != row.narrows {
					t.Errorf("the narrowing answers that it wrote: %t (%v), want %t", narrows, wrote, row.narrows)
				}
				if row.after != nil {
					row.after(t, other, now, sessionID, frozen)
				}
				stored, found, err := other.StoredByWriter(ctx, sessionID)
				if err != nil || !found {
					t.Fatalf("read %s: found %t, %v", sessionID, found, err)
				}
				if narrows && row.after == nil && !slices.Equal(wrote, stored.Projects) {
					t.Errorf("the narrowing answers that it wrote %v, and the entry reads %v", wrote, stored.Projects)
				}
				if !slices.Equal(stored.Projects, row.want) || stored.AdmissionToken != row.admission || stored.CredentialRecorded() != row.recorded || stored.RepositoryGap != row.gap {
					t.Errorf("the entry reads projects %v under admission %q, recorded %t, gap mark %q; want %v under %q, recorded %t, gap mark %q",
						stored.Projects, stored.AdmissionToken, stored.CredentialRecorded(), stored.RepositoryGap, row.want, row.admission, row.recorded, row.gap)
				}
				if row.kept && (stored.MachineID != read.MachineID || stored.Delivery != read.Delivery || stored.Epoch != read.Epoch ||
					stored.ConsumerStart != read.ConsumerStart || stored.UpdatedAt != read.UpdatedAt || stored.BrokerToken != read.BrokerToken) {
					t.Errorf("the narrowing rewrote %+v as %+v, want its projects alone narrowed", read, stored)
				}
			})
		}
	}
}

// A refused registration narrows nothing of an entry a service credential wrote: it records no
// project to narrow, so its credential stays recorded as a service's, which every token is shown
// and the relay hands every frame. Control: the same narrowing of a broker token's entry writes.
func TestARefusedRegistrationNarrowsNoServiceEntry(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	r := openBindingRegistry(t, client)
	ctx := testwait.Context(t)
	for _, row := range []struct {
		name, sessionID string
		entry           SessionEntry
		narrows         bool
	}{
		{"a service's entry", "ses_service_refused", SessionEntry{MachineID: "listener-a", Projects: []string{}}, false},
		{"control: a broker token's entry", "ses_broker_refused", SessionEntry{MachineID: "listener-a", Projects: []string{"PRIV"}, BrokerToken: true}, true},
	} {
		if _, _, err := r.PutWithin(ctx, row.sessionID, row.entry, nil); err != nil {
			t.Fatalf("%s: register: %v", row.name, err)
		}
		_, narrows, err := r.NarrowCredentialWithin(ctx, row.sessionID, []string{"INFRA"})
		if err != nil {
			t.Fatalf("%s: narrow: %v", row.name, err)
		}
		stored, found, err := r.StoredByWriter(ctx, row.sessionID)
		if err != nil || !found {
			t.Fatalf("%s: read: found %t, %v", row.name, found, err)
		}
		if narrows != row.narrows || stored.CredentialRecorded() == row.narrows || len(stored.Projects) != 0 {
			t.Errorf("%s: the narrowing wrote %t and the entry reads projects %v, recorded %t; want written %t, no project, recorded %t",
				row.name, narrows, stored.Projects, stored.CredentialRecorded(), row.narrows, !row.narrows)
		}
	}
}

// An entry's credential is recorded only while the write that stamped its registration time
// recorded it: a registration of this build is, and so is the edge's renewal of it, which moves the
// mark with the time; a write of an earlier build, which stamps the time and carries credential_at
// over among the keys it does not know, leaves it behind, and so does an entry an earlier build
// wrote with no mark at all. Control: the same record with its mark at its time reads recorded.
func TestAnEntrysCredentialIsRecordedOnlyByTheWriteThatStampedIt(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	now := clocktest.New(time.Date(2026, 12, 21, 3, 0, 0, 0, time.UTC))
	r := openBindingRegistry(t, client, WithSessionClock(now.Now))
	ctx := testwait.Context(t)
	kv, err := client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open %s: %v", bus.SessionBucket, err)
	}
	const sessionID = "ses_credential_stamp"
	if _, _, err := r.PutWithin(ctx, sessionID, SessionEntry{MachineID: "edge-a", Projects: []string{}}, nil); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	read := func(what string) SessionEntry {
		t.Helper()
		stored, found, err := r.StoredByWriter(ctx, sessionID)
		if err != nil || !found {
			t.Fatalf("read %s %s: found %t, %v", sessionID, what, found, err)
		}
		return stored
	}
	registered := read("after its registration")
	if !registered.CredentialRecorded() {
		t.Fatalf("a registration of this build left credential_at %d beside updated_at %d, want it recorded", registered.CredentialAt, registered.UpdatedAt)
	}
	now.Advance(time.Second)
	if err := r.RenewWithin(ctx, sessionID, func(SessionEntry) bool { return true }, nil); err != nil {
		t.Fatalf("renew %s: %v", sessionID, err)
	}
	if renewed := read("after the edge's renewal"); !renewed.CredentialRecorded() || renewed.UpdatedAt == registered.UpdatedAt {
		t.Errorf("the renewal left credential_at %d beside updated_at %d (before it %d), want the mark moved with the time", renewed.CredentialAt, renewed.UpdatedAt, registered.UpdatedAt)
	}
	put := func(fields map[string]any) {
		t.Helper()
		value, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := kv.Put(sessionID, value); err != nil {
			t.Fatalf("write %s as another build does: %v", sessionID, err)
		}
	}
	for _, row := range []struct {
		name     string
		fields   map[string]any
		recorded bool
	}{
		{"an earlier build's heartbeat over this build's entry", map[string]any{"session_id": sessionID, "machine_id": "edge-a", "projects": []string{}, "updated_at": 2_000, "credential_at": 1_000}, false},
		{"an earlier build's entry with no mark", map[string]any{"session_id": sessionID, "machine_id": "edge-a", "projects": []string{}, "updated_at": 2_000}, false},
		{"control: this build's entry", map[string]any{"session_id": sessionID, "machine_id": "edge-a", "projects": []string{}, "updated_at": 2_000, "credential_at": 2_000}, true},
	} {
		put(row.fields)
		if got := read(row.name).CredentialRecorded(); got != row.recorded {
			t.Errorf("%s: credential recorded %t, want %t", row.name, got, row.recorded)
		}
	}
}

// scopedCopy writes bucket as sessionID's record to known's bucket past the store, as another
// listener's write does, and holds known's copy of the record at held behind a fence above that
// write, as a copy whose watcher has not applied it holds it. It answers the revision the bucket
// stored the record at.
func scopedCopy(t *testing.T, known *KnownSessions, sessionID string, bucket, held KnownSession) uint64 {
	t.Helper()
	bucket.SessionID, held.SessionID = sessionID, sessionID
	value, err := json.Marshal(bucket)
	if err != nil {
		t.Fatal(err)
	}
	watcher := known.watch()
	revision, err := watcher.KV().Put(sessionID, value)
	if err != nil {
		t.Fatalf("put %s's record: %v", sessionID, err)
	}
	_, epoch := watcher.Handle()
	known.mu.Lock()
	known.records.Put(watcher, epoch, sessionID, newKnownRow(held, kvchunk.Layout{}), revision+1000)
	known.mu.Unlock()
	return revision
}

// scopedRecord is a known-session record as a registration of this build as principal writes it,
// its token's projects recorded under that principal.
func scopedRecord(principal string, projects []string, lastSeen int64) KnownSession {
	return KnownSession{Principal: principal, PrincipalRecorded: true, Scope: NewKnownScope(principal, projects), LastSeen: lastSeen}
}

// scoped is a registration's record of sessionID as principal, its token listing projects, as the
// registration route passes it to RecordRegistrationWithin.
func scoped(sessionID, principal string, projects []string) KnownSession {
	return KnownSession{SessionID: sessionID, Principal: principal, Scope: NewKnownScope(principal, projects)}
}

// storedProjects is the projects the bucket itself holds on sessionID's record, read past the
// store's copy.
func storedProjects(t *testing.T, known *KnownSessions, sessionID string) []string {
	t.Helper()
	entry, err := known.watch().KV().Get(sessionID)
	if err != nil {
		t.Fatalf("read %s's record from the bucket: %v", sessionID, err)
	}
	var record KnownSession
	if err := json.Unmarshal(entry.Value(), &record); err != nil {
		t.Fatalf("decode %s's record %s: %v", sessionID, entry.Value(), err)
	}
	return record.ScopeProjects()
}

// A registration's known-session record stands, when its write failed or another write raced it,
// only where the record the bucket's leader holds names the registration's principal and its
// token's projects: the leader holding the principal with another token's projects is
// ErrPrincipalUnrecorded, the route's retryable 503, for a refused write and for a resent one a
// write since its admission overtook. A registration whose copy holds the record unchanged writes
// it where the record its admission read holds other projects. Each control is the same write where
// the leader holds the registration's own projects: ErrRecordStands, and a skip that writes nothing.
func TestAKnownRecordStandsOnlyWhereTheLeaderHoldsTheRegistrationsProjects(t *testing.T) {
	t.Parallel()
	const principal = "named:INFRA:ada@example.com"
	clock := time.Now()
	now := func() time.Time { return clock }
	for _, row := range []struct {
		name   string
		leader []string
		stands bool
	}{
		{"case: a refused write while the leader holds the principal with another token's projects", []string{"INFRA"}, false},
		{"control: a refused write while the leader holds the registration's projects", []string{"INFRA", "PRIV"}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			known := openKnown(t, now)
			const sessionID = "ses_scope_refused_write"
			if err := register(t, known, scoped(sessionID, principal, row.leader)); err != nil {
				t.Fatalf("record the first registration: %v", err)
			}
			admission, err := known.AdmitRegistration(testwait.Context(t), sessionID, principal, nil, nil)
			if err != nil {
				t.Fatalf("admit the registration: %v", err)
			}
			useKnownKV(t, known, writesRefused{known.watch().KV().Legacy()})
			registration := scoped(sessionID, principal, []string{"INFRA", "PRIV"})
			registration.Topics = []string{"notifications.team.second"}
			err = known.RecordRegistrationWithin(testwait.Context(t), admission, registration, nil)
			if got := errors.Is(err, ErrRecordStands); got != row.stands {
				t.Errorf("the failed registration's error %v is ErrRecordStands: %t; want %t", err, got, row.stands)
			}
			if got := errors.Is(err, ErrPrincipalUnrecorded); got == row.stands {
				t.Errorf("the failed registration's error %v is ErrPrincipalUnrecorded: %t; want %t", err, got, !row.stands)
			}
		})
	}
	for _, row := range []struct {
		name    string
		between []string
		stands  bool
	}{
		{"case: a resent write another write of the principal with other projects overtook", []string{"INFRA"}, false},
		{"control: a resent write another write of the principal with its projects overtook", []string{"INFRA", "PRIV"}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			known := openKnown(t, now)
			const sessionID = "ses_scope_resent_write"
			if err := register(t, known, scoped(sessionID, principal, []string{"INFRA"})); err != nil {
				t.Fatalf("record the first registration: %v", err)
			}
			admission, err := known.AdmitRegistration(testwait.Context(t), sessionID, principal, nil, nil)
			if err != nil {
				t.Fatalf("admit the registration: %v", err)
			}
			scopedCopy(t, known, sessionID, scopedRecord(principal, row.between, clock.UnixMilli()), scopedRecord(principal, row.between, clock.UnixMilli()))
			err = known.RecordRegistrationAgainWithin(testwait.Context(t), testwait.Context(t), admission, scoped(sessionID, principal, []string{"INFRA", "PRIV"}), nil)
			if !errors.Is(err, ErrRecordWrittenSince) {
				t.Fatalf("the resent registration answered %v over a record written since its admission; the row needs ErrRecordWrittenSince", err)
			}
			if got := errors.Is(err, ErrRecordStands); got != row.stands {
				t.Errorf("the resent registration's error %v is ErrRecordStands: %t; want %t", err, got, row.stands)
			}
		})
	}
	for _, row := range []struct {
		name    string
		leader  []string
		written bool
	}{
		{"case: a registration the copy holds unchanged whose admission read other projects", []string{"INFRA"}, true},
		{"control: a registration the copy and the leader hold unchanged", []string{"INFRA", "PRIV"}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			known := openKnown(t, now)
			const sessionID = "ses_scope_skip"
			projects := []string{"INFRA", "PRIV"}
			revision := scopedCopy(t, known, sessionID, scopedRecord(principal, row.leader, clock.UnixMilli()), scopedRecord(principal, projects, clock.UnixMilli()))
			if err := register(t, known, scoped(sessionID, principal, projects)); err != nil {
				t.Fatalf("record the registration: %v", err)
			}
			entry, err := known.watch().KV().Get(sessionID)
			if err != nil {
				t.Fatalf("read %s's record: %v", sessionID, err)
			}
			if written := entry.Revision() != revision; written != row.written {
				t.Errorf("the registration wrote the record: %t (revision %d, before it %d); want %t", written, entry.Revision(), revision, row.written)
			}
			if got := storedProjects(t, known, sessionID); !slices.Equal(got, projects) {
				t.Errorf("the bucket's record holds projects %v after the registration, want its token's %v", got, projects)
			}
		})
	}
}

// A known-session record's projects are the scope of the session's last registration only while
// the principal they were recorded under is the record's, recorded: a registration of this build
// records both, and an interest change keeps them; a registration of an earlier build as another
// principal, which keeps the scope keys among those it does not know, and an admission that clears
// the principal for another, each leave the scope unrecorded, never the earlier registration's.
func TestAKnownRecordsScopeStandsOnlyUnderThePrincipalItWasRecordedUnder(t *testing.T) {
	t.Parallel()
	clock := time.Now()
	known := openKnown(t, func() time.Time { return clock })
	const person, other = "person:ada@example.com", "named:PRIV:ada@example.com"
	recorded := func(sessionID, what string) bool {
		t.Helper()
		var record KnownSession
		testwait.Eventually(t, what, func() bool {
			stored, found, err := known.Read(testwait.Context(t), sessionID)
			record = stored
			return err == nil && found
		})
		return record.ScopeRecorded()
	}
	const registered = "ses_scope_registered"
	if err := register(t, known, scoped(registered, person, []string{"INFRA"})); err != nil {
		t.Fatalf("record the registration: %v", err)
	}
	if !recorded(registered, "the registration's record") {
		t.Errorf("control: a registration of this build left its scope unrecorded")
	}
	if err := known.RecordWithin(testwait.Context(t), KnownSession{SessionID: registered, Topics: []string{"notifications.team.changed"}}, nil); err != nil {
		t.Fatalf("record the interest change: %v", err)
	}
	if !recorded(registered, "the interest change's record") || !slices.Equal(storedProjects(t, known, registered), []string{"INFRA"}) {
		t.Errorf("control: an interest change dropped the scope the registration recorded")
	}
	const earlier = "ses_scope_earlier_build"
	value, err := json.Marshal(map[string]any{"session_id": earlier, "last_seen": clock.UnixMilli(), "principal": other, "principal_recorded": true,
		"scope": map[string]any{"projects": []string{"INFRA"}, "principal": person}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := known.watch().KV().Put(earlier, value); err != nil {
		t.Fatalf("write an earlier build's registration: %v", err)
	}
	if recorded(earlier, "the earlier build's record") {
		t.Errorf("a record whose principal an earlier build's registration replaced reads its scope recorded, the earlier registration's")
	}
	const cleared = "ses_scope_cleared"
	if err := register(t, known, scoped(cleared, person, []string{"INFRA"})); err != nil {
		t.Fatalf("record the registration: %v", err)
	}
	if _, err := known.AdmitRegistration(testwait.Context(t), cleared, other, nil, nil); err != nil {
		t.Fatalf("admit a registration as another principal: %v", err)
	}
	if recorded(cleared, "the cleared record") {
		t.Errorf("a record whose principal an admission cleared reads its scope recorded")
	}
}

// A known-session record's scope is recorded only by the write that stamped it with its own
// last_seen. Each write of this build stamps the scope it keeps - an interest change and a clean
// stop - so it stays recorded, and a broker token's role claim that landed records its projects
// under the session's principal (RecordClaimScopeWithin), which a clean stop after it keeps: a
// session that claimed its way from PUB to PRIV is not judged by PUB once it stops. A write of an
// earlier build that registers the session again as the same person moves last_seen and carries
// the scope's key over with its old stamp, and the record then reads as one whose scope nobody
// recorded, never as PRIV's. Control: the registration's own record reads recorded.
func TestAKnownScopeIsRecordedOnlyByTheWriteThatStampedIt(t *testing.T) {
	t.Parallel()
	// The store's sweep reads the clock from its own goroutine, so the test moves a fake that
	// guards its time, never a variable the sweep reads unguarded.
	clock := clocktest.New(time.Now())
	known := openKnown(t, clock.Now)
	const person, sessionID = "person:ada@example.com", "ses_scope_stamp"
	read := func(what string) KnownSession {
		t.Helper()
		var record KnownSession
		testwait.Eventually(t, what, func() bool {
			stored, found, err := known.Read(testwait.Context(t), sessionID)
			record = stored
			return err == nil && found && stored.LastSeen == clock.Now().UnixMilli()
		})
		return record
	}
	requireScope := func(what string, record KnownSession, want []string) {
		t.Helper()
		if !record.ScopeRecorded() || !slices.Equal(record.ScopeProjects(), want) {
			t.Errorf("%s: the record's scope reads recorded %t with projects %v, want recorded %v", what, record.ScopeRecorded(), record.ScopeProjects(), want)
		}
	}
	if err := register(t, known, scoped(sessionID, person, []string{"PUB"})); err != nil {
		t.Fatalf("record the registration: %v", err)
	}
	requireScope("control: the registration", read("the registration's record"), []string{"PUB"})
	clock.Advance(time.Second)
	if err := known.RecordWithin(testwait.Context(t), KnownSession{SessionID: sessionID, Topics: []string{"notifications.team.changed"}}, nil); err != nil {
		t.Fatalf("record the interest change: %v", err)
	}
	requireScope("an interest change", read("the interest change's record"), []string{"PUB"})
	clock.Advance(time.Second)
	claim := ClaimRegistration{AdmissionToken: "admission-a", UpdatedAt: 1000}
	holds := func(context.Context) (SessionEntry, bool, error) {
		return SessionEntry{AdmissionToken: claim.AdmissionToken, UpdatedAt: claim.UpdatedAt}, true, nil
	}
	if err := known.RecordClaimScopeWithin(testwait.Context(t), sessionID, []string{"PRIV"}, claim, holds, nil); err != nil {
		t.Fatalf("record the broker claim's scope: %v", err)
	}
	claimed := read("the claim's record")
	requireScope("a broker claim", claimed, []string{"PRIV"})
	if claimed.Principal != person || !claimed.PrincipalRecorded {
		t.Errorf("the claim's write left principal %q (recorded %t), want the registration's %q", claimed.Principal, claimed.PrincipalRecorded, person)
	}
	clock.Advance(time.Second)
	if err := known.TouchWithin(testwait.Context(t), sessionID, nil); err != nil {
		t.Fatalf("touch the record for a clean stop: %v", err)
	}
	requireScope("a clean stop after the claim", read("the stop's record"), []string{"PRIV"})
	entry, err := known.watch().KV().Get(sessionID)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(entry.Value(), &fields); err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Second)
	fields["last_seen"] = clock.Now().UnixMilli()
	value, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := known.watch().KV().Put(sessionID, value); err != nil {
		t.Fatalf("write an earlier build's registration: %v", err)
	}
	if rewritten := read("the earlier build's record"); rewritten.ScopeRecorded() {
		t.Errorf("a record an earlier build rewrote reads its scope recorded with projects %v", rewritten.ScopeProjects())
	}
}

// A broker claim's scope is written to the record the bucket's leader holds, never decided on this
// listener's copy, and only while the claim's registration stands. Each attempt reads the record
// first and the live entry after it, so a registration B that lands while the claim writes is never
// written over: B landing between the claim's read of the live entry and its read of the record,
// the order a check before the read would miss, and B landing between the record's read and its
// write, each leave B's INFRA. A session that stopped cleanly after the claim landed, its live
// entry gone, takes the claim's scope only where its stop recorded the claim's registration on the
// record. The registrations share one millisecond, so only their admission tokens tell them apart.
// Controls: a copy that holds no record or a stale PRIV over the leader's PUB each still get PRIV
// written; a newer registration that stopped, a stop that recorded no registration, and a claim
// whose registration was replaced before it began each leave PUB.
func TestAClaimsScopeIsWrittenToTheLeadersRecordOfItsRegistration(t *testing.T) {
	t.Parallel()
	clock := time.Now()
	const principal, sessionID = "person:ada@example.com", "ses_claim_scope"
	claim := ClaimRegistration{AdmissionToken: "admission-a", UpdatedAt: 1000}
	entryOf := func(admission string) SessionEntry {
		return SessionEntry{AdmissionToken: admission, UpdatedAt: claim.UpdatedAt}
	}
	live := func(entry SessionEntry, found bool) func(context.Context) (SessionEntry, bool, error) {
		return func(context.Context) (SessionEntry, bool, error) { return entry, found, nil }
	}
	// newer writes registration B's record, scoped to INFRA, past the store, as B's registration
	// on another listener does.
	newer := func(t *testing.T, known *KnownSessions) {
		t.Helper()
		value, err := json.Marshal(scopedRecord(principal, []string{"INFRA"}, clock.Add(time.Second).UnixMilli()))
		if err == nil {
			_, err = known.watch().KV().Put(sessionID, value)
		}
		if err != nil {
			t.Errorf("write registration B's record: %v", err)
		}
	}
	// stopped records sessionID's registration as scoped to PUB, and then the stop's copy of a
	// live entry whose admission token is admission and whose credential is PUB onto the record,
	// as the stop route makes it before it deletes that entry (RecordStopScopeWithin); an empty
	// admission is a stop that copied nothing.
	stopped := func(t *testing.T, known *KnownSessions, admission string) {
		t.Helper()
		if err := register(t, known, scoped(sessionID, principal, []string{"PUB"})); err != nil {
			t.Fatalf("record the registration: %v", err)
		}
		if admission == "" {
			return
		}
		stopping := SessionEntry{AdmissionToken: admission, Projects: []string{"PUB"}, BrokerToken: true}
		if err := known.RecordStopScopeWithin(testwait.Context(t), sessionID, standing(stopping, true), nil); err != nil {
			t.Fatalf("copy the stopping registration's scope: %v", err)
		}
	}
	for _, row := range []struct {
		name  string
		set   func(t *testing.T, known *KnownSessions) func(context.Context) (SessionEntry, bool, error)
		want  []string
		lands bool
	}{
		{"a copy that holds no record while the leader holds PUB", func(t *testing.T, known *KnownSessions) func(context.Context) (SessionEntry, bool, error) {
			scopedCopy(t, known, sessionID, scopedRecord(principal, []string{"PUB"}, clock.UnixMilli()), scopedRecord(principal, []string{"PUB"}, clock.UnixMilli()))
			known.mu.Lock()
			known.records.Remove(sessionID)
			known.mu.Unlock()
			if _, held := known.cached(sessionID); held {
				t.Fatal("the copy still holds the record; the row needs it to hold none")
			}
			return live(entryOf(claim.AdmissionToken), true)
		}, []string{"PRIV"}, true},
		{"a copy holding PRIV while the leader holds PUB", func(t *testing.T, known *KnownSessions) func(context.Context) (SessionEntry, bool, error) {
			scopedCopy(t, known, sessionID, scopedRecord(principal, []string{"PUB"}, clock.UnixMilli()), scopedRecord(principal, []string{"PRIV"}, clock.UnixMilli()))
			return live(entryOf(claim.AdmissionToken), true)
		}, []string{"PRIV"}, true},
		{"registration B landing between the claim's live read and its record read", func(t *testing.T, known *KnownSessions) func(context.Context) (SessionEntry, bool, error) {
			scopedCopy(t, known, sessionID, scopedRecord(principal, []string{"PUB"}, clock.UnixMilli()), scopedRecord(principal, []string{"PUB"}, clock.UnixMilli()))
			var reads atomic.Int32
			return func(context.Context) (SessionEntry, bool, error) {
				if reads.Add(1) == 1 {
					// The read answers the claim's registration; B's entry and record land as it returns.
					newer(t, known)
					return entryOf(claim.AdmissionToken), true, nil
				}
				return entryOf("admission-b"), true, nil
			}
		}, []string{"INFRA"}, false},
		{"registration B landing between the claim's record read and its write", func(t *testing.T, known *KnownSessions) func(context.Context) (SessionEntry, bool, error) {
			scopedCopy(t, known, sessionID, scopedRecord(principal, []string{"PUB"}, clock.UnixMilli()), scopedRecord(principal, []string{"PUB"}, clock.UnixMilli()))
			var replaced atomic.Bool
			useKnownKV(t, known, &raceOnFirstWrite{KeyValue: known.watch().KV().Legacy(), before: func() {
				newer(t, known)
				replaced.Store(true)
			}})
			return func(context.Context) (SessionEntry, bool, error) {
				if replaced.Load() {
					return entryOf("admission-b"), true, nil
				}
				return entryOf(claim.AdmissionToken), true, nil
			}
		}, []string{"INFRA"}, false},
		{"a clean stop of the claim's registration before the claim's record write", func(t *testing.T, known *KnownSessions) func(context.Context) (SessionEntry, bool, error) {
			stopped(t, known, claim.AdmissionToken)
			return live(SessionEntry{}, false)
		}, []string{"PRIV"}, true},
		{"control: a clean stop of a newer registration", func(t *testing.T, known *KnownSessions) func(context.Context) (SessionEntry, bool, error) {
			stopped(t, known, "admission-b")
			return live(SessionEntry{}, false)
		}, []string{"PUB"}, false},
		{"control: a clean stop that recorded no registration", func(t *testing.T, known *KnownSessions) func(context.Context) (SessionEntry, bool, error) {
			stopped(t, known, "")
			return live(SessionEntry{}, false)
		}, []string{"PUB"}, false},
		{"control: a claim whose registration was replaced before it began", func(t *testing.T, known *KnownSessions) func(context.Context) (SessionEntry, bool, error) {
			scopedCopy(t, known, sessionID, scopedRecord(principal, []string{"PUB"}, clock.UnixMilli()), scopedRecord(principal, []string{"PUB"}, clock.UnixMilli()))
			return live(entryOf("admission-b"), true)
		}, []string{"PUB"}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			known := openKnown(t, func() time.Time { return clock })
			liveRead := row.set(t, known)
			if err := known.RecordClaimScopeWithin(testwait.Context(t), sessionID, []string{"PRIV"}, claim, liveRead, nil); err != nil {
				t.Fatalf("record the claim's scope: %v", err)
			}
			entry, err := known.watch().KV().Get(sessionID)
			if err != nil {
				t.Fatalf("read %s's record: %v", sessionID, err)
			}
			var record KnownSession
			if err := json.Unmarshal(entry.Value(), &record); err != nil {
				t.Fatalf("decode %s: %v", entry.Value(), err)
			}
			if !record.ScopeRecorded() || !slices.Equal(record.ScopeProjects(), row.want) {
				t.Errorf("the leader's record reads scope %v (recorded %t), want %v recorded", record.ScopeProjects(), record.ScopeRecorded(), row.want)
			}
			if lands := slices.Equal(record.ScopeProjects(), []string{"PRIV"}); lands != row.lands {
				t.Errorf("the claim's scope landed: %t, want %t", lands, row.lands)
			}
		})
	}
}

// The stop's copy of the live entry onto the known-session record (RecordStopScopeWithin) writes
// the live entry's projects as the record's scope, under the record's principal, with the live
// entry's admission token, and keeps every other field. A live entry whose credential nothing
// recorded - an earlier build's entry naming no project - and no live entry at all write nothing,
// and a recorded service registration's empty credential is copied as no project. Control: the
// touch after the delete keeps the copied scope and its token.
func TestAStopCopiesTheLiveEntrysScopeOntoTheKnownRecord(t *testing.T) {
	t.Parallel()
	clock := time.Now()
	const principal = "person:ada@example.com"
	for _, row := range []struct {
		name      string
		entry     SessionEntry
		found     bool
		want      []string
		wantToken string
	}{
		{"a broker registration's entry", SessionEntry{AdmissionToken: "admission-a", Projects: []string{"PRIV"}, BrokerToken: true, UpdatedAt: 7, CredentialAt: 7}, true, []string{"PRIV"}, "admission-a"},
		{"a recorded service registration's entry", SessionEntry{AdmissionToken: "admission-a", Projects: []string{}, UpdatedAt: 7, CredentialAt: 7}, true, []string{}, "admission-a"},
		{"control: an entry whose credential nothing recorded", SessionEntry{AdmissionToken: "admission-a", UpdatedAt: 7}, true, []string{"PUB"}, ""},
		{"control: no live entry", SessionEntry{}, false, []string{"PUB"}, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			known := openKnown(t, func() time.Time { return clock })
			const sessionID = "ses_stop_copy"
			if err := register(t, known, scoped(sessionID, principal, []string{"PUB"})); err != nil {
				t.Fatalf("record the registration: %v", err)
			}
			testwait.Eventually(t, "the copy of the registration's record", func() bool {
				_, held := known.Get(sessionID)
				return held
			})
			if err := known.RecordStopScopeWithin(testwait.Context(t), sessionID, standing(row.entry, row.found), nil); err != nil {
				t.Fatalf("copy the live entry's scope: %v", err)
			}
			if err := known.TouchWithin(testwait.Context(t), sessionID, nil); err != nil {
				t.Fatalf("touch the record for the clean stop: %v", err)
			}
			stored, found, err := known.Read(testwait.Context(t), sessionID)
			if err != nil || !found || stored.Scope == nil {
				t.Fatalf("read the record: %+v, found %t, %v", stored, found, err)
			}
			if !stored.ScopeRecorded() || !slices.Equal(stored.ScopeProjects(), row.want) || stored.Scope.Registration() != row.wantToken || stored.Principal != principal {
				t.Errorf("after the stop the record reads scope %v (recorded %t) for registration %q under %q; want %v recorded for %q under %q",
					stored.ScopeProjects(), stored.ScopeRecorded(), stored.Scope.Registration(), stored.Principal, row.want, row.wantToken, principal)
			}
		})
	}
}

// A stop whose copy of the live scope fails deletes nothing: StopWithin answers EntryUnanswered
// and the copy's error, which the stop route answers as its retryable failure, and the live entry
// stands. A copy over a known-session record this build cannot decode writes nothing and is no
// failure, since every reader reads that record as none, so the stop goes on. Control: a copy that
// answers lets the stop delete the entry.
func TestAStopWhoseCopyFailsDeletesNothing(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	r := openBindingRegistry(t, client)
	known := openKnown(t, time.Now)
	ctx := testwait.Context(t)
	const sessionID = "ses_stop_copy_fails"
	if _, _, err := r.PutWithin(ctx, sessionID, SessionEntry{MachineID: "edge-a", Projects: []string{"PRIV"}, BrokerToken: true}, nil); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	failed := errors.New("the known-session bucket did not answer")
	outcome, err := r.StopWithin(ctx, sessionID, DeleteConditions{}, func(context.Context, Stopping) error { return failed })
	if outcome != EntryUnanswered || !errors.Is(err, failed) {
		t.Errorf("the stop whose copy failed answered %s, %v; want EntryUnanswered and the copy's failure", outcome, err)
	}
	if _, found, err := r.StoredByWriter(ctx, sessionID); err != nil || !found {
		t.Fatalf("after the failed copy the live entry is found %t (%v), want it standing", found, err)
	}
	if _, err := known.watch().KV().Put(sessionID, []byte("not a known-session record")); err != nil {
		t.Fatalf("write a malformed known-session record: %v", err)
	}
	copyScope := func(ctx context.Context, stopping Stopping) error {
		return known.RecordStopScopeWithin(ctx, sessionID, stopping, nil)
	}
	if outcome, err := r.StopWithin(ctx, sessionID, DeleteConditions{}, copyScope); outcome != EntryDeleted || err != nil {
		t.Errorf("the stop over a malformed known-session record answered %s, %v; want the entry deleted", outcome, err)
	}
	if entry, err := known.watch().KV().Get(sessionID); err != nil || string(entry.Value()) != "not a known-session record" {
		t.Errorf("the malformed known-session record after the stop is %v (%v), want it left as it was", entry, err)
	}
	if _, found, err := r.StoredByWriter(ctx, sessionID); err != nil || found {
		t.Errorf("control: after the stop the live entry is found %t (%v), want it gone", found, err)
	}
}

// standing is the revision a stop is about to delete, entry, decoding as the registration where
// record is set, which the session bucket's leader still holds: a stop's copy under test made with
// no live bucket behind it.
func standing(entry SessionEntry, record bool) Stopping {
	return Stopping{Entry: entry, Record: record, stands: func(context.Context) (bool, error) { return true, nil }}
}

// The stop's copy writes nothing when the revision it is handed no longer stands, and answers
// ErrStopRevisionMoved, so the stop reads the live entry again. While that revision stands its
// scope is copied whatever registration the record names: one naming registration B, whose own
// record write lost, is written with A's scope and token. Controls: the registration's own record,
// which names none, and a record naming A are written too.
func TestAStopsCopyWritesOnlyWhileItsRevisionStands(t *testing.T) {
	t.Parallel()
	clock := time.Now()
	const principal = "person:ada@example.com"
	stoppingA := SessionEntry{AdmissionToken: "admission-a", Projects: []string{"PUB"}, BrokerToken: true, UpdatedAt: 7, CredentialAt: 7}
	moved := Stopping{Entry: stoppingA, Record: true, stands: func(context.Context) (bool, error) { return false, nil }}
	for _, row := range []struct {
		name     string
		recorded string
		stopping Stopping
		moved    bool
		want     []string
	}{
		{"a record naming registration B", "admission-b", standing(stoppingA, true), false, []string{"PUB"}},
		{"a live revision that no longer stands", "", moved, true, []string{"PRIV"}},
		{"control: the registration's own record", "", standing(stoppingA, true), false, []string{"PUB"}},
		{"control: a record naming registration A", "admission-a", standing(stoppingA, true), false, []string{"PUB"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			known := openKnown(t, func() time.Time { return clock })
			const sessionID = "ses_stop_copy_other"
			if err := register(t, known, scoped(sessionID, principal, []string{"PRIV"})); err != nil {
				t.Fatalf("record the registration: %v", err)
			}
			if row.recorded != "" {
				recorded := SessionEntry{AdmissionToken: row.recorded, Projects: []string{"PRIV"}, BrokerToken: true, UpdatedAt: 7, CredentialAt: 7}
				if err := known.RecordStopScopeWithin(testwait.Context(t), sessionID, standing(recorded, true), nil); err != nil {
					t.Fatalf("record registration %s on the record: %v", row.recorded, err)
				}
			}
			err := known.RecordStopScopeWithin(testwait.Context(t), sessionID, row.stopping, nil)
			if got := errors.Is(err, ErrStopRevisionMoved); got != row.moved || (!row.moved && err != nil) {
				t.Errorf("the copy answered %v, want ErrStopRevisionMoved: %t", err, row.moved)
			}
			stored, _, readErr := known.Read(testwait.Context(t), sessionID)
			if readErr != nil || !slices.Equal(stored.ScopeProjects(), row.want) {
				t.Errorf("after the copy the record reads scope %v (%v), want %v", stored.ScopeProjects(), readErr, row.want)
			}
		})
	}
}
