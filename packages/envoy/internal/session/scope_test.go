package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
			switch field.Type() {
			case reflect.TypeFor[*KnownScope]():
				field.Set(reflect.ValueOf(NewKnownScope(record.Principal, TokenProjects{Named: built, Refused: []string{"INFRA"}}).WithCredential(true)))
			case reflect.TypeFor[*pendingRegistrationMove]():
				field.Set(reflect.ValueOf(&pendingRegistrationMove{PriorPrincipal: "service:example", Principal: "person:ada@example.com", SandboxUID: "example-sandbox"}))
			case reflect.TypeFor[*KnownExpiry]():
				field.Set(reflect.ValueOf(&KnownExpiry{StreamID: "stream", Owed: []ExpiryCandidate{{Sequence: 3}}}))
			case reflect.TypeFor[*KnownReturn]():
				field.Set(reflect.ValueOf(&KnownReturn{Stay: 2, Ready: true}))
			default:
				t.Fatalf("KnownSession.%s has unexpected pointer type %s", value.Type().Field(i).Name, field.Type())
			}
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
	for _, principal := range []KnownSession{
		{Principal: "legacy@example.com"},
		{PrincipalRecorded: true},
		{},
	} {
		if got := newKnownRow(principal, kvchunk.Layout{}).session(); !reflect.DeepEqual(got, principal) {
			t.Errorf("a row with principal %q (recorded %t) gives back %q (recorded %t)",
				principal.Principal, principal.PrincipalRecorded, got.Principal, got.PrincipalRecorded)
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
	other.Scope = NewKnownScope(record.Principal, TokenProjects{Named: []string{"PRIV"}})
	if newKnownRow(other, kvchunk.Layout{}).session().Scope == first.session().Scope {
		t.Errorf("control: a row of another scope shares the first scope's copy")
	}
	of := func(projects TokenProjects) *KnownScope { return NewKnownScope("shared-key@example.com", projects) }
	priv := TokenProjects{Named: []string{"PRIV"}}
	for _, pair := range []struct{ held, later *KnownScope }{
		{of(TokenProjects{}), of(TokenProjects{Named: []string{}})},
		{of(TokenProjects{Named: []string{"INFRA", "PRIV"}}), of(TokenProjects{Named: []string{"INFRA\x00PRIV"}})},
		{of(priv), of(TokenProjects{Named: []string{"PRIV"}, Refused: []string{"PRIV"}})},
		{of(priv), of(priv).WithCredential(false)},
		{of(priv).WithCredential(true), of(priv).WithCredential(false)},
	} {
		held := newKnownRow(KnownSession{SessionID: "ses_held", LastSeen: 1, Scope: pair.held}, kvchunk.Layout{})
		later := KnownSession{SessionID: "ses_later", LastSeen: 1, Scope: pair.later}
		want, err := json.Marshal(later)
		if err != nil {
			t.Fatalf("encode the record: %v", err)
		}
		got, err := json.Marshal(newKnownRow(later, kvchunk.Layout{}).session())
		if err != nil {
			t.Fatalf("encode the row's record: %v", err)
		}
		if string(got) != string(want) {
			t.Errorf("a row of projects %#v, made while a row of %#v stands, encodes as %s, want its record's %s", pair.later, pair.held, got, want)
		}
		runtime.KeepAlive(held)
	}
}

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
			now := clocktest.New(time.Date(2026, 12, 21, 5, 0, 0, 0, time.UTC))
			r := openBindingRegistry(t, client, WithSessionClock(now.Now))
			ctx := testwait.Context(t)
			const sessionID = "ses_claim_credential"
			if _, err := r.PutWithin(ctx, sessionID, row.registered, nil); err != nil {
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
			now.Advance(time.Second)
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
				now.Advance(time.Second)
				if _, err := r.ClaimCredentialWithin(ctx, sessionID, registration, TokenProjects{Named: []string{"INFRA"}}, true); err != nil {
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
			if _, err := r.PutWithin(testwait.Context(t), sessionID, entry, nil); err != nil {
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
					r.callThrough(t, &raceOnFirstWrite{KeyValue: r.watcher.KV().Legacy(), before: func() { row.between(t, other, now, sessionID, frozen) }})
				case row.between != nil:
					row.between(t, other, now, sessionID, frozen)
				}
				if claimed, err := r.ClaimCredentialWithin(ctx, sessionID, registration, TokenProjects{Named: row.claims}, row.claimBroker); err != nil || claimed.Recorded != (row.between == nil) {
					t.Fatalf("record the claim's credential: %+v, %v; want recorded %t", claimed, err, row.between == nil)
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

// TestAClaimThatNamesNoProjectIsRecordedOnlyForAService: a claim whose broker token names no project
// leaves the session's entry and its known-session record as ones nothing recorded, whatever they
// named before. A service's claim over its own session leaves that session a service's.
func TestAClaimThatNamesNoProjectIsRecordedOnlyForAService(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	r, known := openBindingRegistry(t, client), openKnown(t, time.Now)
	ctx := testwait.Context(t)
	const principal = "person:ada@example.com"
	for _, row := range []struct {
		name, sessionID string
		registered      SessionEntry
		broker          bool
	}{
		{"a broker claim over a private project's session", "ses_none_private", SessionEntry{MachineID: "listener-a", Projects: []string{"PRIV"}, BrokerToken: true}, true},
		{"a broker claim over a session of no project", "ses_none_broker", SessionEntry{MachineID: "listener-a", Projects: []string{}, BrokerToken: true}, true},
		{"a broker claim over a service's session", "ses_none_service", SessionEntry{MachineID: "listener-a", Projects: []string{}}, true},
		{"a service's claim over its own session", "ses_none_own", SessionEntry{MachineID: "listener-a", Projects: []string{}}, false},
	} {
		if _, err := r.PutWithin(ctx, row.sessionID, row.registered, nil); err != nil {
			t.Fatalf("%s: register: %v", row.name, err)
		}
		if err := register(t, known, scoped(row.sessionID, principal, row.registered.Projects)); err != nil {
			t.Fatalf("%s: record the registration: %v", row.name, err)
		}
		_, _, registration, err := r.PutClearingGap(ctx, row.sessionID, "listener-a", true)
		if err != nil {
			t.Fatalf("%s: refresh: %v", row.name, err)
		}
		if _, err := r.ClaimCredentialWithin(ctx, row.sessionID, registration, TokenProjects{}, row.broker); err != nil {
			t.Fatalf("%s: record the claim's credential: %v", row.name, err)
		}
		stored, found, err := r.StoredByWriter(ctx, row.sessionID)
		if err != nil || !found {
			t.Fatalf("%s: read the entry: found %t, %v", row.name, found, err)
		}
		if len(stored.Projects) != 0 || stored.BrokerToken != row.broker || stored.CredentialRecorded() == row.broker {
			t.Errorf("%s: the entry reads projects %v, broker token %t, recorded %t; want none, %t, recorded %t",
				row.name, stored.Projects, stored.BrokerToken, stored.CredentialRecorded(), row.broker, !row.broker)
		}
		if !row.broker {
			continue
		}
		live := func(ctx context.Context) (SessionEntry, bool, error) { return r.StoredByWriter(ctx, row.sessionID) }
		if err := known.RecordClaimScopeWithin(ctx, row.sessionID, TokenProjects{}, registration, live, nil); err != nil {
			t.Fatalf("%s: record the claim's scope: %v", row.name, err)
		}
		record, found, err := known.Read(ctx, row.sessionID)
		if err != nil || !found {
			t.Fatalf("%s: read the record: found %t, %v", row.name, found, err)
		}
		if record.ScopeRecorded() || len(record.ScopeProjects()) != 0 || record.Principal != principal || !record.PrincipalRecorded {
			t.Errorf("%s: the record reads scope %v, recorded %t, under %q, recorded %t; want no scope under the registration's %q",
				row.name, record.ScopeProjects(), record.ScopeRecorded(), record.Principal, record.PrincipalRecorded, principal)
		}
	}
}

// A refused registration narrows the projects an entry records to those the refused token names,
// takes that token's refused projects among them and the time of its check, and only over the
// credential read before it was judged (NarrowTokenProjectsWithin): an entry of [INFRA PRIV] refused
// for a token naming [INFRA NEW] reads [INFRA], never NEW, with every other field but the
// narrowing's mark as it stood; one refused for a token naming none of its projects reads [] with
// its credential as one nothing recorded, never as a token of no project's, which every token is
// shown; a gap mark or a role claim's refresh landing between the read and the write keeps that
// credential, so the write that lost reads again and narrows; a role claim's credential naming
// [INFRA PRIV QA] landing there keeps [INFRA PRIV QA], as does one that changes the refused projects
// or the time of the check alone, and one naming [INFRA PRIV] again keeps those. A registration
// naming [INFRA PRIV] admitted there, or already while the refused one was judged, keeps
// [INFRA PRIV]. What was kept is answered as replaced (ErrCredentialReplaced), also where the
// refused token names every project of the newer entry, and where the first read found no entry.
// Each row runs on a clock that moves between the writes and on one frozen in a single millisecond,
// where only the admitted registration's admission token tells it from the one the refusal read.
// The narrowing marks the entry where the session receives fewer projects after it, so also where
// Dispatch refused the token one of them. Controls: a registration admitted after the narrowing
// writes [INFRA PRIV] as every registration does, and a token naming every project of the entry
// writes nothing.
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
			if _, err := r.PutWithin(testwait.Context(t), sessionID, entry, nil); err != nil {
				t.Fatalf("register %s: %v", sessionID, err)
			}
		}
	}
	named := func(projects ...string) TokenProjects { return TokenProjects{Named: projects} }
	both := []string{"INFRA", "PRIV"}
	claim := func(projects *TokenProjects, broker bool) step {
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
			if _, err := r.ClaimCredentialWithin(testwait.Context(t), sessionID, registration, *projects, broker); err != nil {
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
		name                    string
		token                   TokenProjects
		judging, between, after step
		want                    TokenProjects
		admission               string
		recorded, kept          bool
		gap                     string
		narrows, replaced       bool
	}{
		{"a narrower token", named("INFRA", "NEW"), nil, nil, nil, named("INFRA"), "admission-a", true, true, "", true, false},
		{"a token naming none of the entry's projects", named("NEW"), nil, nil, nil, named(), "admission-a", false, true, "", true, false},
		{"a token Dispatch refused one of the entry's projects", TokenProjects{Named: both, Refused: []string{"PRIV"}, CheckedAt: 7}, nil, nil, nil, TokenProjects{Named: both, Refused: []string{"PRIV"}, CheckedAt: 7}, "admission-a", true, true, "", true, false},
		{"a narrower token Dispatch refused a project the entry does not name", TokenProjects{Named: []string{"INFRA", "NEW"}, Refused: []string{"NEW"}, CheckedAt: 7}, nil, nil, nil, TokenProjects{Named: []string{"INFRA"}, CheckedAt: 7}, "admission-a", true, true, "", true, false},
		{"a token of the entry's projects checked at another time", TokenProjects{Named: both, CheckedAt: 7}, nil, nil, nil, TokenProjects{Named: both, CheckedAt: 7}, "admission-a", true, true, "", false, false},
		{"a gap mark between the read and the write", named("INFRA"), nil, mark, nil, named("INFRA"), "admission-a", true, true, gap, true, false},
		{"a role claim's refresh between the read and the write", named("INFRA"), nil, claim(nil, true), nil, named("INFRA"), "admission-a", true, false, "", true, false},
		{"a role claim's credential between the read and the write", named("INFRA"), nil, claim(new(named("INFRA", "PRIV", "QA")), true), nil, named("INFRA", "PRIV", "QA"), "admission-a", true, false, "", false, true},
		{"a role claim's credential of the same projects between the read and the write", named("INFRA"), nil, claim(new(named(both...)), true), nil, named(both...), "admission-a", true, false, "", false, true},
		{"a role claim's credential that changes the refused projects alone between the read and the write", named("INFRA"), nil, claim(&TokenProjects{Named: both, Refused: []string{"PRIV"}}, true), nil, TokenProjects{Named: both, Refused: []string{"PRIV"}}, "admission-a", true, false, "", false, true},
		{"a role claim's credential that changes the time of the check alone between the read and the write", named("INFRA"), nil, claim(&TokenProjects{Named: both, CheckedAt: 9}, true), nil, TokenProjects{Named: both, CheckedAt: 9}, "admission-a", true, false, "", false, true},
		{"a service role claim's credential of the same projects between the read and the write", named("INFRA"), nil, claim(new(named(both...)), false), nil, named(both...), "admission-a", true, false, "", false, true},
		{"a registration admitted between the read and the write", named("INFRA"), nil, register("admission-b"), nil, named(both...), "admission-b", true, false, "", false, true},
		{"a registration admitted while the refused one is judged", named("INFRA"), register("admission-b"), nil, nil, named(both...), "admission-b", true, false, "", false, true},
		{"a registration admitted while one whose token names every project is judged", named(both...), register("admission-b"), nil, nil, named(both...), "admission-b", true, false, "", false, true},
		{"control: a registration admitted after the narrowing", named("INFRA"), nil, nil, register("admission-b"), named(both...), "admission-b", true, false, "", true, false},
		{"control: a token naming every project of the entry", named("INFRA", "NEW", "PRIV"), nil, nil, nil, named(both...), "admission-a", true, true, "", false, false},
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
				claim(new(named(both...)), true)(t, r, now, sessionID, frozen)
				read, found, err := other.StoredByWriter(ctx, sessionID)
				if err != nil || !found {
					t.Fatalf("read %s: found %t, %v", sessionID, found, err)
				}
				held, err := r.ReadCredential(ctx, sessionID)
				if err != nil {
					t.Fatalf("read %s's credential: %v", sessionID, err)
				}
				if row.judging != nil {
					row.judging(t, other, now, sessionID, frozen)
				}
				if row.between != nil {
					r.callThrough(t, &raceOnFirstWrite{KeyValue: r.watcher.KV().Legacy(), before: func() { row.between(t, other, now, sessionID, frozen) }})
				}
				wrote, err := r.NarrowTokenProjectsWithin(ctx, sessionID, held, row.token, time.Second, false)
				narrows := wrote.Mark != 0
				if errors.Is(err, ErrCredentialReplaced) != row.replaced || err != nil && !row.replaced {
					t.Fatalf("narrow %s's credential: %v; want it replaced: %t", sessionID, err, row.replaced)
				}
				if narrows != row.narrows {
					t.Errorf("the narrowing marked the entry: %t (projects %v), want %t", narrows, wrote.Projects, row.narrows)
				}
				if row.after != nil {
					row.after(t, other, now, sessionID, frozen)
				}
				stored, found, err := other.StoredByWriter(ctx, sessionID)
				if err != nil || !found {
					t.Fatalf("read %s: found %t, %v", sessionID, found, err)
				}
				shorter := len(stored.Projects) < len(both)
				if narrows && row.after == nil && (shorter && !slices.Equal(wrote.Projects, stored.Projects) || !shorter && wrote.Projects != nil) {
					t.Errorf("the narrowing answers that it left %v of the entry's projects, and the entry names %v of %v", wrote.Projects, stored.Projects, both)
				}
				if _, revision, found := r.CachedWithRevision(sessionID); narrows && row.after == nil && (!found || wrote.Revision != revision) {
					t.Errorf("the narrowing answers revision %d, and the entry stands at %d (found %t)", wrote.Revision, revision, found)
				}
				if !stored.TokenProjects().Same(row.want) || stored.ProjectsCheckedAt != row.want.CheckedAt || stored.AdmissionToken != row.admission || stored.CredentialRecorded() != row.recorded || stored.RepositoryGap != row.gap {
					t.Errorf("the entry reads projects %+v under admission %q, recorded %t, gap mark %q; want %+v under %q, recorded %t, gap mark %q",
						stored.TokenProjects(), stored.AdmissionToken, stored.CredentialRecorded(), stored.RepositoryGap, row.want, row.admission, row.recorded, row.gap)
				}
				if row.kept && (stored.MachineID != read.MachineID || stored.Delivery != read.Delivery || stored.Epoch != read.Epoch ||
					stored.ConsumerStart != read.ConsumerStart || stored.UpdatedAt != read.UpdatedAt || stored.BrokerToken != read.BrokerToken) {
					t.Errorf("the narrowing rewrote %+v as %+v, want its projects alone narrowed", read, stored)
				}
			})
		}
	}
}

// TestAnEntryReadsAsNarrowedUntilTheRegistrationThatNarrowedItIsStored: a registration narrows a
// session's projects, and the entry reads so for every listener. Every other write leaves it so: a
// renewal, a role claim's refresh and its credential, a gap mark, an unchanged rewrite, and the full
// write of another registration. It ends with the registration's own full write, or once the time
// that the registration may take has passed. Where two registrations that narrowed it overlap, it
// ends once the time of both has passed.
func TestAnEntryReadsAsNarrowedUntilTheRegistrationThatNarrowedItIsStored(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	now := clocktest.New(time.Date(2026, 12, 28, 6, 0, 0, 0, time.UTC))
	r, other := openBindingRegistry(t, client, WithSessionClock(now.Now)), openBindingRegistry(t, client, WithSessionClock(now.Now))
	ctx := testwait.Context(t)
	const sessionID, lasts = "ses_narrowed_until", 4 * time.Second
	both, kept := []string{"INFRA", "OSS"}, []string{"OSS"}
	marks := map[string]int64{}
	entry := func(mark string, projects ...string) SessionEntry {
		return SessionEntry{MachineID: "edge-a", Projects: projects, BrokerToken: true, NarrowedUntil: marks[mark]}
	}
	register := func(mark string) func() error {
		return func() error {
			_, err := r.PutWithin(ctx, sessionID, entry(mark, both...), nil)
			return err
		}
	}
	narrow := func(mark string, admissionToo bool) func() error {
		return func() error {
			held, err := r.ReadCredential(ctx, sessionID)
			if err != nil {
				return err
			}
			narrowed, err := r.NarrowTokenProjectsWithin(ctx, sessionID, held, TokenProjects{Named: kept}, lasts, admissionToo)
			marks[mark] = narrowed.Mark
			return err
		}
	}
	pass := func(d time.Duration) func() error {
		return func() error { now.Advance(d); return nil }
	}
	for _, step := range []struct {
		name     string
		write    func() error
		projects []string
		narrowed bool
	}{
		{"a registration", register(""), both, false},
		{"a narrowing", narrow("alone", false), kept, true},
		{"its registration's full write", register("alone"), both, false},
		{"the first narrowing", narrow("first", false), kept, true},
		{"a renewal", func() error {
			_, err := other.RenewWithin(ctx, sessionID, func(SessionEntry) bool { return true }, nil)
			return err
		}, kept, true},
		{"a gap mark", func() error { return other.SetRepositoryGap(ctx, sessionID, "owed", nil) }, kept, true},
		{"the gap mark's end", func() error { return other.ClearRepositoryGap(ctx, sessionID, "owed", nil) }, kept, true},
		{"an unchanged rewrite", func() error { _, _, err := other.RewriteUnchanged(ctx, sessionID, nil); return err }, kept, true},
		{"an unchanged registration", func() error {
			held, revision, found := other.CachedWithRevision(sessionID)
			if !found {
				return errors.New("the registry's own copy holds no entry")
			}
			_, _, lost, err := other.PutAt(ctx, sessionID, held, revision, nil)
			if err == nil && lost {
				return errors.New("the write lost at the revision that the copy holds")
			}
			return err
		}, kept, true},
		{"a role claim", func() error {
			_, _, registration, err := other.PutClearingGap(ctx, sessionID, "edge-b", true)
			if err != nil {
				return err
			}
			_, err = other.ClaimCredentialWithin(ctx, sessionID, registration, TokenProjects{Named: both}, true)
			return err
		}, both, true},
		{"another registration's narrowing", narrow("second", false), kept, true},
		{"the other registration's full write", register("second"), both, true},
		{"the first registration's full write", register("first"), both, true},
		{"a full write of a registration that narrowed nothing", register(""), both, true},
		{"the time that the two may take, and the claim's move of the mark", pass(lasts + 2*time.Millisecond), both, false},
		{"a narrowing whose registration is never stored", narrow("third", false), kept, true},
		{"almost all the time that its registration may take", pass(lasts - time.Millisecond), kept, true},
		{"the rest of it", pass(time.Millisecond), kept, false},
		{"a narrowing of a listener's admission alone", narrow("fourth", true), kept, true},
		{"its registration's full write, which sets a told resume point back", func() error {
			_, err := r.PutSettingTold(ctx, sessionID, entry("fourth", both...), nil, nil)
			return err
		}, both, false},
	} {
		if err := step.write(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		stored, found, err := other.StoredByWriter(ctx, sessionID)
		if err != nil || !found {
			t.Fatalf("read the entry after %s: found %t, %v", step.name, found, err)
		}
		if narrowed := other.Narrowing(stored); narrowed != step.narrowed || !slices.Equal(stored.Projects, step.projects) {
			t.Errorf("after %s the entry names %v, narrowed %t; want %v, %t", step.name, stored.Projects, narrowed, step.projects, step.narrowed)
		}
	}
	const absent = "ses_narrowed_absent"
	if _, err := r.PutWithin(ctx, absent, entry("fourth", both...), nil); err != nil {
		t.Fatalf("register %s: %v", absent, err)
	}
	if stored, err := r.Get(absent); err != nil || stored.NarrowedUntil != 0 {
		t.Errorf("a registration over no entry carries the mark %d, %v; want none", stored.NarrowedUntil, err)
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
		if _, err := r.PutWithin(ctx, row.sessionID, row.entry, nil); err != nil {
			t.Fatalf("%s: register: %v", row.name, err)
		}
		held, err := r.ReadCredential(ctx, row.sessionID)
		if err != nil {
			t.Fatalf("%s: read the credential: %v", row.name, err)
		}
		narrowed, err := r.NarrowTokenProjectsWithin(ctx, row.sessionID, held, TokenProjects{Named: []string{"INFRA"}, CheckedAt: 7}, time.Second, false)
		narrows := narrowed.Mark != 0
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

// The first registration of a session, stored after a refused one read that there is none, keeps its
// credential. Control: where none is stored, there is nothing to narrow and nothing replaced.
func TestARefusedRegistrationThatReadNoEntryNarrowsNone(t *testing.T) {
	t.Parallel()
	r := openBindingRegistry(t, setupNATS(t))
	ctx := testwait.Context(t)
	const sessionID = "ses_first_registration"
	held, err := r.ReadCredential(ctx, sessionID)
	if err != nil || !held.StoredAt.IsZero() {
		t.Fatalf("read the credential of a session with no entry: stored at %v, %v", held.StoredAt, err)
	}
	if narrowed, err := r.NarrowTokenProjectsWithin(ctx, sessionID, held, TokenProjects{Named: []string{"INFRA"}}, time.Second, false); narrowed.Mark != 0 || err != nil {
		t.Fatalf("control: the narrowing of no entry left the mark %d, %v", narrowed.Mark, err)
	}
	if _, err := r.PutWithin(ctx, sessionID, SessionEntry{MachineID: "listener-a", Projects: []string{"INFRA", "PRIV"}, BrokerToken: true, AdmissionToken: "admission-a"}, nil); err != nil {
		t.Fatalf("register: %v", err)
	}
	if narrowed, err := r.NarrowTokenProjectsWithin(ctx, sessionID, held, TokenProjects{Named: []string{"INFRA"}}, time.Second, false); narrowed.Mark != 0 || !errors.Is(err, ErrCredentialReplaced) {
		t.Fatalf("the narrowing left the mark %d, %v; want the first registration's credential kept and answered as replaced", narrowed.Mark, err)
	}
	stored, err := r.ReadCredential(ctx, sessionID)
	if err != nil || stored.StoredAt.IsZero() || !slices.Equal(stored.entry.TokenProjects().Named, []string{"INFRA", "PRIV"}) {
		t.Fatalf("the entry records %v, stored at %v, %v; want both projects", stored.entry.TokenProjects().Named, stored.StoredAt, err)
	}
}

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
	if _, err := r.PutWithin(ctx, sessionID, SessionEntry{MachineID: "edge-a", Projects: []string{}}, nil); err != nil {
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
	if _, err := r.RenewWithin(ctx, sessionID, func(SessionEntry) bool { return true }, nil); err != nil {
		t.Fatalf("renew %s: %v", sessionID, err)
	}
	if renewed := read("after the edge's renewal"); !renewed.CredentialRecorded() || renewed.UpdatedAt == registered.UpdatedAt {
		t.Errorf("the renewal left credential_at %d beside updated_at %d (before it %d), want the mark moved with the time", renewed.CredentialAt, renewed.UpdatedAt, registered.UpdatedAt)
	}
	for _, step := range []struct {
		name     string
		write    func() error
		recorded bool
	}{
		{"a registration written without a credential", func() error {
			_, err := r.PutWithin(ctx, sessionID, SessionEntry{MachineID: "edge-a", Projects: []string{}}.WithoutCredential(), nil)
			return err
		}, false},
		{"its renewal", func() error {
			_, err := r.RenewWithin(ctx, sessionID, func(SessionEntry) bool { return true }, nil)
			return err
		}, false},
		{"control: the next registration", func() error {
			_, err := r.PutWithin(ctx, sessionID, SessionEntry{MachineID: "edge-a", Projects: []string{}}, nil)
			return err
		}, true},
	} {
		now.Advance(time.Second)
		if err := step.write(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if got := read("after " + step.name).CredentialRecorded(); got != step.recorded {
			t.Errorf("%s: credential recorded %t, want %t", step.name, got, step.recorded)
		}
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

func scopedRecord(principal string, projects []string, lastSeen int64) KnownSession {
	return KnownSession{Principal: principal, PrincipalRecorded: true, Scope: NewKnownScope(principal, TokenProjects{Named: projects}), LastSeen: lastSeen}
}

func scoped(sessionID, principal string, projects []string) KnownSession {
	return KnownSession{SessionID: sessionID, Principal: principal, Scope: NewKnownScope(principal, TokenProjects{Named: projects})}
}

func storedProjects(t *testing.T, known *KnownSessions, sessionID string) []string {
	t.Helper()
	return storedRecord(t, known, sessionID).ScopeProjects()
}

func TestAKnownRecordKeepsTheKindOfItsLastCredential(t *testing.T) {
	t.Parallel()
	const principal = "ada@example.com"
	projects := TokenProjects{Named: []string{"PRIV"}}
	unmarked := func() *KnownScope { return NewKnownScope(principal, projects) }
	for _, row := range []struct {
		name              string
		registered        *KnownScope
		claim, stop       *bool
		broker, marked    bool
		holdsWithoutToken bool
	}{
		{"a registration without a token", unmarked().WithCredential(false), nil, nil, false, true, true},
		{"a registration with a token", unmarked().WithCredential(true), nil, nil, true, true, false},
		{"a record of an earlier build", unmarked(), nil, nil, false, false, true},
		{"a claim with a token for the same projects", unmarked().WithCredential(false), new(true), nil, true, true, false},
		{"a claim with a token over a record of an earlier build", unmarked(), new(true), nil, true, true, false},
		{"a stop of an entry without a token", unmarked().WithCredential(true), nil, new(false), false, true, true},
		{"a stop of an entry without a token after a claim with one", unmarked().WithCredential(false), new(true), new(false), false, true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			clock := time.Now()
			known := openKnown(t, func() time.Time { return clock })
			const sessionID, admissionToken = "ses_kind_of_credential", "admission-a"
			registers := func() {
				if err := register(t, known, KnownSession{SessionID: sessionID, Principal: principal, Scope: row.registered}); err != nil {
					t.Fatalf("record the registration: %v", err)
				}
			}
			registers()
			entry := SessionEntry{AdmissionToken: admissionToken, Projects: projects.Named, UpdatedAt: 7, CredentialAt: 7, ClaimedAt: 7}
			if row.claim != nil {
				claim := ClaimRegistration{AdmissionToken: admissionToken, UpdatedAt: 7}
				live := func(context.Context) (SessionEntry, bool, error) { return entry, true, nil }
				if err := known.RecordClaimScopeWithin(testwait.Context(t), sessionID, projects, claim, live, nil); err != nil {
					t.Fatalf("record the claim: %v", err)
				}
			}
			if row.stop != nil {
				entry.BrokerToken = *row.stop
				if err := known.RecordStopScopeWithin(testwait.Context(t), sessionID, standing(entry, true), nil); err != nil {
					t.Fatalf("record the stop: %v", err)
				}
			}
			stored, found, err := known.Read(testwait.Context(t), sessionID)
			if err != nil || !found {
				t.Fatalf("read the record: found %t, %v", found, err)
			}
			if broker, marked := stored.ScopeCredential(); broker != row.broker || marked != row.marked || !slices.Equal(stored.ScopeProjects(), projects.Named) {
				t.Errorf("the record reads broker token %t (recorded %t) for %v, want %t (%t) for %v", broker, marked, stored.ScopeProjects(), row.broker, row.marked, projects.Named)
			}
			admission, err := known.AdmitRegistration(testwait.Context(t), sessionID, principal, nil, nil)
			if err != nil {
				t.Fatalf("admit the next registration: %v", err)
			}
			if holds := admission.Holds(projects, false, ""); holds != row.holdsWithoutToken {
				t.Errorf("the record stands for a registration without a token: %t, want %t", holds, row.holdsWithoutToken)
			}
		})
	}
}

func TestAKnownRecordStandsOnlyWhereTheLeaderHoldsTheRegistrationsProjects(t *testing.T) {
	t.Parallel()
	const principal = "named:INFRA:ada@example.com"
	clock := time.Now()
	now := func() time.Time { return clock }
	for _, row := range []struct {
		name        string
		leader      []string
		brokerToken bool
		stands      bool
	}{
		{"case: a refused write while the leader holds the principal with another token's projects", []string{"INFRA"}, true, false},
		{"case: a refused write while the leader holds the registration's projects without its token", []string{"INFRA", "PRIV"}, false, false},
		{"control: a refused write while the leader holds the registration's projects", []string{"INFRA", "PRIV"}, true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			known := openKnown(t, now)
			const sessionID = "ses_scope_refused_write"
			first := scoped(sessionID, principal, row.leader)
			first.Scope.WithCredential(row.brokerToken)
			if err := register(t, known, first); err != nil {
				t.Fatalf("record the first registration: %v", err)
			}
			admission, err := known.AdmitRegistration(testwait.Context(t), sessionID, principal, nil, nil)
			if err != nil {
				t.Fatalf("admit the registration: %v", err)
			}
			useKnownKV(t, known, writesRefused{known.watch().KV().Legacy()})
			registration := scoped(sessionID, principal, []string{"INFRA", "PRIV"})
			registration.Scope.WithCredential(true)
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
	if err := known.ReconcileTopicsWithin(testwait.Context(t), registered, SessionEntry{}, false, func(context.Context) ([]string, bool, error) {
		return []string{"notifications.team.changed"}, true, nil
	}, nil, nil); err != nil {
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
	admission, err := known.AdmitRegistration(testwait.Context(t), cleared, other, nil, nil)
	if err != nil {
		t.Fatalf("admit a registration as another principal: %v", err)
	}
	if received := admission.Received(); !slices.Equal(received, []string{"INFRA"}) {
		t.Errorf("the admission that cleared the record answers the projects %v, want INFRA, which the record named before", received)
	}
	if recorded(cleared, "the cleared record") {
		t.Errorf("a record whose principal an admission cleared reads its scope recorded")
	}
}

// TestAnEntryStoredAgainIsOfNoLaterRegistration: a record that names no principal names the entry
// the session had as the record was cleared. That entry is of an earlier registration, also where a
// role claim or a gap mark stored it again since, and another entry stored since is of a later one.
// A record that names no entry, because there was none or because a listener of an earlier build
// cleared it, is judged by the time alone.
func TestAnEntryStoredAgainIsOfNoLaterRegistration(t *testing.T) {
	t.Parallel()
	cleared := time.Now()
	before, after := cleared.Add(-time.Millisecond), cleared.Add(time.Millisecond)
	for _, row := range []struct {
		name         string
		named, token string
		stored       time.Time
		later        bool
	}{
		{"the entry it names, stored again", "admission-a", "admission-a", after, false},
		{"another entry, stored since", "admission-a", "admission-b", after, true},
		{"an entry with no token, stored since", "admission-a", "", after, true},
		{"another entry, and the record written again since", "admission-a", "admission-b", before, true},
		{"no entry named, and one stored since", "", "admission-b", after, true},
		{"no entry named, and one with no token stored since", "", "", after, true},
		{"no entry named, and one stored before", "", "admission-b", before, false},
	} {
		if later := (UnnamedRecord{Since: cleared, replaces: row.named}).Precedes(EntryCredential{found: true, StoredAt: row.stored, entry: SessionEntry{AdmissionToken: row.token}}); later != row.later {
			t.Errorf("%s: the entry is judged a later registration's: %t, want %t", row.name, later, row.later)
		}
	}
	if (UnnamedRecord{Since: cleared, replaces: "admission-a"}).Precedes(EntryCredential{}) {
		t.Errorf("a session with no entry is judged to have a later registration's")
	}
	if (UnnamedRecord{}).Precedes(EntryCredential{found: true, StoredAt: after, entry: SessionEntry{AdmissionToken: "admission-b"}}) {
		t.Errorf("control: a record that names a principal is judged cleared before an entry")
	}
}

// TestAClearedRecordNamesTheEntryThatStoodAtItsClear: a registration of another principal clears the
// session's record, which then names the entry the session had at that moment. An unchanged
// registration that stores the entry with a token of its own between the read and the clear moves no
// revision of the record, and the cleared record names its entry all the same, but not the entry of a
// registration that was admitted from the cleared record, nor the token that a role claim left there.
// The registration records itself over the record that its last clear left.
func TestAClearedRecordNamesTheEntryThatStoodAtItsClear(t *testing.T) {
	t.Parallel()
	const person, other, sessionID = "person:ada@example.com", "person:eve@example.com", "ses_clear_names_entry"
	stored := func(token string, at time.Duration) EntryCredential {
		return EntryCredential{found: true, StoredAt: time.Now().Add(at), entry: SessionEntry{AdmissionToken: token}}
	}
	first, second := stored("admission-a", -time.Minute), stored("admission-b", -time.Second)
	later, none := stored("admission-b", time.Hour), EntryCredential{}
	for _, row := range []struct {
		name  string
		reads []EntryCredential
		want  string
	}{
		{"the entry stands", []EntryCredential{first, first}, "admission-a"},
		{"an unchanged registration stores the entry before the clear", []EntryCredential{first, second, second}, "admission-b"},
		{"a registration admitted since the clear stores its entry", []EntryCredential{first, later}, "admission-a"},
		{"the session has no entry", []EntryCredential{none, none}, ""},
		{"the entry is gone after the clear", []EntryCredential{first, none}, "admission-a"},
		{"an entry is stored before the clear where there was none", []EntryCredential{none, second, second}, "admission-b"},
		{"a registration admitted since the clear stores the first entry", []EntryCredential{none, later}, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			known := openKnown(t, time.Now)
			ctx := testwait.Context(t)
			if err := register(t, known, scoped(sessionID, person, []string{"INFRA", "PRIV"})); err != nil {
				t.Fatalf("record the session's registration: %v", err)
			}
			live := func(context.Context) (SessionEntry, bool, error) {
				return SessionEntry{AdmissionToken: "admission-of-the-claim"}, true, nil
			}
			if err := known.RecordClaimScopeWithin(ctx, sessionID, TokenProjects{Named: []string{"INFRA"}}, ClaimRegistration{AdmissionToken: "admission-of-the-claim"}, live, nil); err != nil {
				t.Fatalf("record a role claim's scope: %v", err)
			}
			if record, _, err := known.Read(ctx, sessionID); err != nil || record.Scope == nil || record.Scope.registration != "admission-of-the-claim" {
				t.Fatalf("the record's scope is %+v (%v) before the clear, want the claim's", record.Scope, err)
			}
			reads := 0
			admission, err := known.AdmitRegistration(ctx, sessionID, other, nil, func(Admission) (StandingEntry, error) {
				return func(context.Context) EntryCredential {
					reads++
					return row.reads[min(reads, len(row.reads))-1]
				}, nil
			})
			if err != nil {
				t.Fatalf("admit another person's registration: %v", err)
			}
			if reads != len(row.reads) {
				t.Errorf("the admission read the entry %d times, want %d", reads, len(row.reads))
			}
			_, unnamed, err := known.JudgeRegistration(ctx, sessionID, person, nil)
			if err != nil || unnamed.Since.IsZero() || unnamed.replaces != row.want {
				t.Errorf("the cleared record of %v names entry %q (%v), want %q", unnamed.Since, unnamed.replaces, err, row.want)
			}
			if err := known.RecordRegistrationWithin(ctx, admission, scoped(sessionID, other, []string{"INFRA"}), nil); err != nil {
				t.Errorf("record the admitted registration: %v", err)
			}
			if _, after, err := known.JudgeRegistration(ctx, sessionID, other, nil); err != nil || !after.Since.IsZero() {
				t.Errorf("the recorded registration is judged unnamed since %v (%v)", after.Since, err)
			}
		})
	}
}

// TestListenersOfTwoBuildsLeaveNoMoreThanTheEarlierOne: while listeners of the build before this one
// run beside this build's, one of them can clear a session's record and the other can judge it. The
// earlier build names no entry in the record it clears, and judges every record by the time alone.
// No pair takes an entry for a later registration's where two listeners of the earlier build would
// not, and only two of this build tell an entry that was merely stored again.
func TestListenersOfTwoBuildsLeaveNoMoreThanTheEarlierOne(t *testing.T) {
	t.Parallel()
	const person, other, sessionID = "person:ada@example.com", "person:eve@example.com", "ses_clear_two_builds"
	for _, row := range []struct {
		clears, judges string
		storedAgain    bool
	}{
		{"this build", "this build", false},
		{"this build", "the earlier one", true},
		{"the earlier one", "this build", true},
		{"the earlier one", "the earlier one", true},
	} {
		t.Run(row.clears+" clears, "+row.judges+" judges", func(t *testing.T) {
			t.Parallel()
			known := openKnown(t, time.Now)
			ctx := testwait.Context(t)
			if err := register(t, known, scoped(sessionID, person, []string{"INFRA", "PRIV"})); err != nil {
				t.Fatalf("record the session's registration: %v", err)
			}
			var standing StandingEntry
			if row.clears == "this build" {
				standing = func(context.Context) EntryCredential {
					return EntryCredential{found: true, entry: SessionEntry{AdmissionToken: "admission-a"}}
				}
			}
			if _, err := known.AdmitRegistration(ctx, sessionID, other, nil, func(Admission) (StandingEntry, error) { return standing, nil }); err != nil {
				t.Fatalf("admit another person's registration: %v", err)
			}
			_, unnamed, err := known.JudgeRegistration(ctx, sessionID, person, nil)
			if err != nil || unnamed.Since.IsZero() {
				t.Fatalf("the cleared record is judged %+v (%v), want one that names no principal", unnamed, err)
			}
			if row.judges == "the earlier one" {
				unnamed = UnnamedRecord{Since: unnamed.Since}
			}
			before, after := unnamed.Since.Add(-time.Millisecond), unnamed.Since.Add(time.Millisecond)
			for _, entry := range []struct {
				name   string
				stored EntryCredential
				later  bool
			}{
				{"the entry stored again", EntryCredential{found: true, StoredAt: after, entry: SessionEntry{AdmissionToken: "admission-a"}}, row.storedAgain},
				{"a later registration's entry", EntryCredential{found: true, StoredAt: after, entry: SessionEntry{AdmissionToken: "admission-b"}}, true},
				{"the entry as it stood", EntryCredential{found: true, StoredAt: before, entry: SessionEntry{AdmissionToken: "admission-a"}}, false},
			} {
				if later := unnamed.Precedes(entry.stored); later != entry.later {
					t.Errorf("%s is judged a later registration's: %t, want %t", entry.name, later, entry.later)
				}
			}
		})
	}
}

// TestAClaimRecordsNoScopeOnAClearedRecord: a role claim that landed under the entry which a cleared
// record names records its scope while that entry stands, and none once it is gone. The record still
// reads as one that names no principal and has no scope recorded, to this build and to one that knows
// the entry's token only from a claim or a stop.
func TestAClaimRecordsNoScopeOnAClearedRecord(t *testing.T) {
	t.Parallel()
	const person, other, sessionID = "person:ada@example.com", "person:eve@example.com", "ses_clear_claimed"
	claim := ClaimRegistration{AdmissionToken: "admission-a", UpdatedAt: 7}
	for _, entryStands := range []bool{true, false} {
		t.Run(fmt.Sprintf("the entry stands: %t", entryStands), func(t *testing.T) {
			t.Parallel()
			known := openKnown(t, time.Now)
			ctx := testwait.Context(t)
			if err := register(t, known, scoped(sessionID, person, []string{"INFRA"})); err != nil {
				t.Fatalf("record the session's registration: %v", err)
			}
			if _, err := known.AdmitRegistration(ctx, sessionID, other, nil, func(Admission) (StandingEntry, error) {
				return func(context.Context) EntryCredential {
					return EntryCredential{found: true, entry: SessionEntry{AdmissionToken: claim.AdmissionToken}}
				}, nil
			}); err != nil {
				t.Fatalf("admit another person's registration: %v", err)
			}
			live := func(context.Context) (SessionEntry, bool, error) {
				return SessionEntry{AdmissionToken: claim.AdmissionToken, UpdatedAt: claim.UpdatedAt, ClaimedAt: claim.UpdatedAt}, entryStands, nil
			}
			if err := known.RecordClaimScopeWithin(ctx, sessionID, TokenProjects{Named: []string{"PRIV"}}, claim, live, nil); err != nil {
				t.Fatalf("record the claim's scope: %v", err)
			}
			want := []string{"INFRA"}
			if entryStands {
				want = []string{"PRIV"}
			}
			if got := storedProjects(t, known, sessionID); !slices.Equal(got, want) {
				t.Fatalf("after the claim the record holds the projects %v, want %v", got, want)
			}
			if record, found, err := known.Read(ctx, sessionID); err != nil || !found || record.PrincipalRecorded || record.ScopeRecorded() {
				t.Errorf("the record reads principal recorded %t, scope recorded %t (found %t, %v), want neither", record.PrincipalRecorded, record.ScopeRecorded(), found, err)
			}
			if _, unnamed, err := known.JudgeRegistration(ctx, sessionID, person, nil); err != nil || unnamed.replaces != claim.AdmissionToken {
				t.Errorf("the record names entry %q after the claim (%v), want %q", unnamed.replaces, err, claim.AdmissionToken)
			}
		})
	}
}

func TestAKnownScopeIsRecordedOnlyByTheWriteThatStampedIt(t *testing.T) {
	t.Parallel()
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
	registered := scoped(sessionID, person, []string{"PUB"})
	registered.Topics = []string{"notifications.team.changed", "notifications.team.left"}
	if err := register(t, known, registered); err != nil {
		t.Fatalf("record the registration: %v", err)
	}
	requireScope("control: the registration", read("the registration's record"), []string{"PUB"})
	clock.Advance(time.Second)
	if err := known.ReconcileTopicsWithin(testwait.Context(t), sessionID, registrationNaming("PUB"), true, func(context.Context) ([]string, bool, error) {
		return []string{"notifications.team.changed"}, true, nil
	}, nil, nil); err != nil {
		t.Fatalf("record the interest change: %v", err)
	}
	requireScope("an interest change", read("the interest change's record"), []string{"PUB"})
	clock.Advance(time.Second)
	claim := ClaimRegistration{AdmissionToken: "admission-a", UpdatedAt: 1000}
	holds := func(context.Context) (SessionEntry, bool, error) {
		return SessionEntry{AdmissionToken: claim.AdmissionToken, UpdatedAt: claim.UpdatedAt, ClaimedAt: claim.UpdatedAt}, true, nil
	}
	if err := known.RecordClaimScopeWithin(testwait.Context(t), sessionID, TokenProjects{Named: []string{"PRIV"}}, claim, holds, nil); err != nil {
		t.Fatalf("record the broker claim's scope: %v", err)
	}
	claimed := read("the claim's record")
	requireScope("a broker claim", claimed, []string{"PRIV"})
	if claimed.Principal != person || !claimed.PrincipalRecorded {
		t.Errorf("the claim's write left principal %q (recorded %t), want the registration's %q", claimed.Principal, claimed.PrincipalRecorded, person)
	}
	clock.Advance(time.Second)
	if err := known.TouchWithin(testwait.Context(t), sessionID, registrationNaming("PRIV"), nil); err != nil {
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

func TestAClaimsScopeIsWrittenToTheLeadersRecordOfItsRegistration(t *testing.T) {
	t.Parallel()
	clock := time.Now()
	const principal, sessionID = "person:ada@example.com", "ses_claim_scope"
	claim := ClaimRegistration{AdmissionToken: "admission-a", UpdatedAt: 1000}
	entryOf := func(admission string) SessionEntry {
		return SessionEntry{AdmissionToken: admission, UpdatedAt: claim.UpdatedAt, ClaimedAt: claim.UpdatedAt}
	}
	live := func(entry SessionEntry, found bool) func(context.Context) (SessionEntry, bool, error) {
		return func(context.Context) (SessionEntry, bool, error) { return entry, found, nil }
	}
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
	stopped := func(t *testing.T, known *KnownSessions) {
		t.Helper()
		if err := register(t, known, scoped(sessionID, principal, []string{"PUB"})); err != nil {
			t.Fatalf("record the registration: %v", err)
		}
		stopping := SessionEntry{AdmissionToken: claim.AdmissionToken, Projects: []string{"PUB"}, BrokerToken: true}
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
		{"a clean stop of the claim's registration before the claim wrote on its entry", func(t *testing.T, known *KnownSessions) func(context.Context) (SessionEntry, bool, error) {
			stopped(t, known)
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
			if err := known.RecordClaimScopeWithin(testwait.Context(t), sessionID, TokenProjects{Named: []string{"PRIV"}}, claim, liveRead, nil); err != nil {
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
			if err := known.TouchWithin(testwait.Context(t), sessionID, row.entry, nil); err != nil {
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

func TestAStopWhoseCopyFailsDeletesNothing(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	r := openBindingRegistry(t, client)
	known := openKnown(t, time.Now)
	ctx := testwait.Context(t)
	const sessionID = "ses_stop_copy_fails"
	if _, err := r.PutWithin(ctx, sessionID, SessionEntry{MachineID: "edge-a", Projects: []string{"PRIV"}, BrokerToken: true}, nil); err != nil {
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

func standing(entry SessionEntry, record bool) Stopping {
	return Stopping{Entry: entry, Record: record, stands: func(context.Context) (bool, error) { return true, nil }}
}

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

func TestRowsOfOneScopeShareItAcrossAGarbageCollection(t *testing.T) {
	t.Parallel()
	for name, record := range map[string]KnownSession{
		"a row with no key": {Principal: "collected"},
		"a row with a key":  {Principal: "collected with a key", KeyThumbprint: "thumbprint"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			record.Scope = NewKnownScope(record.Principal, TokenProjects{Named: []string{"INFRA"}})
			first := newKnownRow(record, kvchunk.Layout{})
			runtime.GC()
			second := newKnownRow(record, kvchunk.Layout{})
			if first.session().Scope != second.session().Scope {
				t.Errorf("a row made after a garbage collection holds a second copy of the scope that a live row holds")
			}
			runtime.KeepAlive(first)
		})
	}
}

func TestAClaimsKnownScopeStaysWithTheAuthorityItChecked(t *testing.T) {
	t.Parallel()
	const sessionID, principal, key = "ses_claim_authority", "person:ada@example.com", "ada-key"
	for _, row := range []struct {
		name, principal, key string
		racing, writes       bool
	}{
		{"another principal before the scope write", "person:grace@example.com", "grace-key", false, false},
		{"another principal during the scope write", "person:grace@example.com", "grace-key", true, false},
		{"the same principal with another key", principal, "ada-new-key", false, false},
		{"another principal keeping the same key", "person:grace@example.com", key, false, false},
		{"the same authority with another token's scope", principal, key, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			now := time.Now()
			known := openKnown(t, func() time.Time { return now })
			ctx := testwait.Context(t)
			record := scoped(sessionID, principal, []string{"PUB"})
			record.KeyThumbprint = key
			if err := register(t, known, record); err != nil {
				t.Fatal(err)
			}
			authority, err := known.AdmitRegistration(ctx, sessionID, principal, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			claim := (ClaimRegistration{AdmissionToken: "admission-a", UpdatedAt: 1000}).WithAuthority(authority)
			replace := func() {
				t.Helper()
				replacement := scoped(sessionID, row.principal, []string{"OPEN"})
				replacement.KeyThumbprint = row.key
				if err := register(t, known, replacement); err != nil {
					t.Fatal(err)
				}
			}
			if row.racing {
				useKnownKV(t, known, &raceOnFirstWrite{KeyValue: known.watch().KV().Legacy(), before: replace})
			} else {
				replace()
			}
			live := func(context.Context) (SessionEntry, bool, error) {
				return SessionEntry{AdmissionToken: claim.AdmissionToken, UpdatedAt: claim.UpdatedAt, ClaimedAt: claim.UpdatedAt}, true, nil
			}
			if err := known.RecordClaimScopeWithin(ctx, sessionID, TokenProjects{Named: []string{"PRIV"}}, claim, live, nil); err != nil {
				t.Fatal(err)
			}
			stored, found, err := known.Read(ctx, sessionID)
			if err != nil || !found {
				t.Fatalf("read the claim's record: found %t, %v", found, err)
			}
			want := []string{"OPEN"}
			if row.writes {
				want = []string{"PRIV"}
			}
			if stored.Principal != row.principal || stored.KeyThumbprint != row.key || !stored.ScopeRecorded() || !slices.Equal(stored.ScopeProjects(), want) {
				t.Errorf("the claim left principal %q, key %q, projects %v (recorded %t); want %q, %q, %v recorded",
					stored.Principal, stored.KeyThumbprint, stored.ScopeProjects(), stored.ScopeRecorded(), row.principal, row.key, want)
			}
		})
	}
}

func TestTouchWithinDoesNotReadAnUnopenedStoreClock(t *testing.T) {
	t.Parallel()
	var known KnownSessions
	if err := known.TouchWithin(testwait.Context(t), "ses_unavailable_touch", registrationNaming(), nil); err != nil {
		t.Fatalf("touch a session before its known store opens: %v", err)
	}
}

func TestARefreshedClaimsAdmissionKeepsItsRegistrationAuthority(t *testing.T) {
	t.Parallel()
	const sessionID, principal, key = "ses_claim_bound_admission", "person:ada@example.com", "ada-key"
	known := openKnown(t, time.Now)
	record := scoped(sessionID, principal, []string{"PUB"})
	record.KeyThumbprint = key
	if err := register(t, known, record); err != nil {
		t.Fatal(err)
	}
	authority, err := known.AdmitRegistration(testwait.Context(t), sessionID, principal, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	token := NewAdmissionToken(principal, key)
	for _, row := range []struct {
		name, token, principal, key string
		settled                     bool
	}{
		{"the registration the known record names", token, "person:grace@example.com", "grace-key", true},
		{"the caller's registration before its known write", NewAdmissionToken("person:grace@example.com", "grace-key"), "person:grace@example.com", "grace-key", true},
		{"the same principal on another key", token, principal, "ada-new-key", true},
		{"the same key under another principal", NewAdmissionToken("person:grace@example.com", key), principal, key, true},
		{"a different principal and key before its known write", NewAdmissionToken("person:grace@example.com", "grace-key"), principal, key, false},
		{"an older random token", "0123456789abcdef0123456789abcdef", principal, key, true},
		{"an older empty token", "", principal, key, true},
		{"an incomplete binding", "a1:incomplete", principal, key, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			claim := ClaimRegistration{AdmissionToken: row.token}
			if settled := claim.AuthoritySettled(authority, row.principal, row.key); settled != row.settled {
				t.Errorf("the refreshed admission is settled %t; want %t", settled, row.settled)
			}
		})
	}
}

func TestALegacyAdmissionTokenStaysUnboundThroughAClaim(t *testing.T) {
	t.Parallel()
	for _, token := range []string{"", "0123456789abcdef0123456789abcdef"} {
		t.Run("token="+token, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			registry := openBindingRegistry(t, setupNATS(t))
			const sessionID = "ses_legacy_admission"
			entry := SessionEntry{MachineID: "edge-a", AdmissionToken: token, BrokerToken: true, Projects: []string{"PUB"}}
			if _, err := registry.PutWithin(ctx, sessionID, entry, nil); err != nil {
				t.Fatal(err)
			}
			prior, own, claim, err := registry.PutClearingGap(ctx, sessionID, "edge-b", true)
			if err != nil || !own || prior.AdmissionToken != token || claim.AdmissionToken != token {
				t.Fatalf("refresh the old registration: prior %+v, own %t, claim %+v, %v", prior, own, claim, err)
			}
			if !claim.AuthoritySettled(Admission{}, "person:ada@example.com", "ada-key") {
				t.Fatal("the persisted legacy token was treated as an identity binding")
			}
			if _, err := registry.ClaimCredentialWithin(ctx, sessionID, claim, TokenProjects{Named: []string{"OPEN"}}, true); err != nil {
				t.Fatal(err)
			}
			stored, found, err := registry.StoredByWriter(ctx, sessionID)
			if err != nil || !found || stored.AdmissionToken != token || !slices.Equal(stored.Projects, []string{"OPEN"}) {
				t.Errorf("the legacy claim left %+v, found %t, %v; want the old token and OPEN", stored, found, err)
			}
		})
	}
}
