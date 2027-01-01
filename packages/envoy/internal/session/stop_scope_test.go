package session

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type stopScopeRig struct {
	r            *SessionRegistry
	known        *KnownSessions
	clock        *clocktest.Fake
	machine      string
	topics       []string
	capabilities []string
}

const stopScopeSession, stopScopePrincipal, stopScopeTopic = "ses_stop_scope", "person:ada@example.com", "notifications.dispatch.issue.PRIV.PRIV-1.comment.created"
const stopScopeTitle = "a session that follows an issue of PRIV"
const stopScopeLeft = "notifications.dispatch.issue.PRIV.PRIV-2.comment.created"

func newStopScopeRig(t *testing.T) stopScopeRig {
	t.Helper()
	clock := clocktest.New(time.Now())
	return stopScopeRig{r: openBindingRegistry(t, setupNATS(t), WithSessionClock(clock.Now)), known: openKnown(t, clock.Now), clock: clock, machine: "edge-a", topics: []string{stopScopeTopic}}
}

func (s stopScopeRig) registersLive(t *testing.T, admission string, projects ...string) {
	t.Helper()
	entry := SessionEntry{MachineID: s.machine, Title: stopScopeTitle, Capabilities: s.capabilities, Projects: projects, BrokerToken: true, AdmissionToken: admission}
	if _, err := s.r.PutWithin(testwait.Context(t), stopScopeSession, entry, nil); err != nil {
		t.Fatalf("write the live entry of registration %s: %v", admission, err)
	}
}

func (s stopScopeRig) registers(t *testing.T, admission string, projects ...string) {
	t.Helper()
	s.registersLive(t, admission, projects...)
	record := scoped(stopScopeSession, stopScopePrincipal, projects)
	record.Title, record.Topics, record.Capabilities = stopScopeTitle, s.topics, s.capabilities
	if err := register(t, s.known, record); err != nil {
		t.Fatalf("record registration %s: %v", admission, err)
	}
	testwait.Eventually(t, "the copy of registration "+admission+"'s record", func() bool {
		record, held := s.known.Get(stopScopeSession)
		return held && slices.Equal(record.ScopeProjects(), projects)
	})
}

func (s stopScopeRig) unfollows(t *testing.T, left string) {
	t.Helper()
	entry, _, err := s.r.StoredByWriter(testwait.Context(t), stopScopeSession)
	if err != nil {
		t.Errorf("read the live entry for the unsubscribe: %v", err)
	}
	row := func(context.Context) ([]string, bool, error) {
		return slices.DeleteFunc(slices.Clone(s.topics), func(topic string) bool { return topic == left }), true, nil
	}
	if err := s.known.ReconcileTopicsWithin(testwait.Context(t), stopScopeSession, entry, true, row, nil, nil); err != nil {
		t.Errorf("complete the record after the unsubscribe: %v", err)
	}
}

func (s stopScopeRig) requireTitleAndTopic(t *testing.T) {
	t.Helper()
	if record := storedRecord(t, s.known, stopScopeSession); record.Title != stopScopeTitle || !slices.Equal(record.Topics, []string{stopScopeTopic}) {
		t.Errorf("the record is titled %q and holds topics %v, want %q and [%s], as the registration of PRIV asked", record.Title, record.Topics, stopScopeTitle, stopScopeTopic)
	}
}

func (s stopScopeRig) refreshes(t *testing.T) ClaimRegistration {
	t.Helper()
	_, _, registration, err := s.r.PutClearingGap(testwait.Context(t), stopScopeSession, "edge-a", true)
	if err != nil {
		t.Fatalf("refresh the session for the claim: %v", err)
	}
	return registration
}

func (s stopScopeRig) recordsLive(t *testing.T, registration ClaimRegistration, projects ...string) {
	t.Helper()
	if _, err := s.r.ClaimCredentialWithin(testwait.Context(t), stopScopeSession, registration, TokenProjects{Named: projects}, true); err != nil {
		t.Fatalf("write the claim's credential: %v", err)
	}
}

func (s stopScopeRig) claimsLive(t *testing.T, projects ...string) ClaimRegistration {
	t.Helper()
	registration := s.refreshes(t)
	s.recordsLive(t, registration, projects...)
	return registration
}

// renewsAsTheReleaseBefore renews the session's entry as a listener of the release before does: with
// the time of its clock, also where the entry has a later one.
func (s stopScopeRig) renewsAsTheReleaseBefore(t *testing.T) int64 {
	t.Helper()
	at := s.clock.Now().UnixMilli()
	if _, err := s.r.rewriteStoredEntry(testwait.Context(t), stopScopeSession, "renew it", nil, func(entry *SessionEntry) bool {
		entry.UpdatedAt, entry.CredentialAt = at, at
		return true
	}, nil); err != nil {
		t.Fatalf("renew the session's entry: %v", err)
	}
	return at
}

func (s stopScopeRig) claimsKnown(t *testing.T, registration ClaimRegistration, projects ...string) {
	t.Helper()
	s.claimsKnownPausing(t, registration, func() {}, projects...)
}

func (s stopScopeRig) claimsKnownPausing(t *testing.T, registration ClaimRegistration, pause func(), projects ...string) {
	t.Helper()
	paused := false
	live := func(ctx context.Context) (SessionEntry, bool, error) {
		entry, found, err := s.r.StoredByWriter(ctx, stopScopeSession)
		if !paused {
			paused = true
			pause()
		}
		return entry, found, err
	}
	if err := s.known.RecordClaimScopeWithin(testwait.Context(t), stopScopeSession, TokenProjects{Named: projects}, registration, live, nil); err != nil {
		t.Fatalf("write the claim's scope on the known-session record: %v", err)
	}
}

func (s stopScopeRig) stops(t *testing.T) (touch func()) {
	t.Helper()
	return s.stopsPausing(t, func() {})
}

func (s stopScopeRig) requireScope(t *testing.T, want ...string) {
	t.Helper()
	record, found, err := s.known.Read(testwait.Context(t), stopScopeSession)
	if err != nil || !found {
		t.Fatalf("read the known-session record: found %t, %v", found, err)
	}
	if !record.ScopeRecorded() || !slices.Equal(record.ScopeProjects(), want) {
		t.Errorf("the stopped session's record is scoped to %v (recorded %t), want %v: a token not naming %v reads the stopped session by it",
			record.ScopeProjects(), record.ScopeRecorded(), want, want)
	}
}

func TestAClaimsScopeSurvivesACleanStopBetweenItsTwoWrites(t *testing.T) {
	t.Parallel()
	s := newStopScopeRig(t)
	s.registers(t, "admission-a", "PUB")
	claim := s.claimsLive(t, "PRIV")
	touch := s.stops(t)
	s.claimsKnown(t, claim, "PRIV")
	touch()
	s.requireScope(t, "PRIV")
}

// TestAClaimThatEndsAfterAStopLeavesTheLaterClaimsScope: a claim whose token names INFRA and PRIV has
// written its projects on the session's entry, and a later claim whose token names PRIV alone has
// written both. The session stops. The first claim then ends, and the stopped session stays one of
// PRIV, which a token of INFRA alone does not see.
func TestAClaimThatEndsAfterAStopLeavesTheLaterClaimsScope(t *testing.T) {
	t.Parallel()
	s := newStopScopeRig(t)
	s.registers(t, "admission-a", "INFRA", "PRIV")
	first := s.claimsLive(t, "INFRA", "PRIV")
	s.claimsKnown(t, s.claimsLive(t, "PRIV"), "PRIV")
	touch := s.stops(t)
	s.claimsKnown(t, first, "INFRA", "PRIV")
	touch()
	s.requireScope(t, "PRIV")
}

// TestAClaimPausedAfterItsLookAtTheEntryLeavesTheScopeOfWhatCameNext: a claim whose token names INFRA,
// or INFRA and PRIV, has read the session's entry and is about to write its scope on the record, which
// names PRIV alone. What comes next names PRIV alone too, so it finds the record as it would write it.
// The claim then goes on, and the record stays one of PRIV, which a token of INFRA alone does not see,
// with the title and the topics that the session has there.
func TestAClaimPausedAfterItsLookAtTheEntryLeavesTheScopeOfWhatCameNext(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		registered bool
		next       func(t *testing.T, s stopScopeRig)
	}{
		{"a later claim and a stop", false, func(t *testing.T, s stopScopeRig) {
			s.claimsKnown(t, s.claimsLive(t, "PRIV"), "PRIV")
			s.stops(t)
		}},
		{"a later claim that the stop overtakes", false, func(t *testing.T, s stopScopeRig) {
			s.claimsLive(t, "PRIV")
			s.stops(t)
		}},
		{"a later registration", true, func(t *testing.T, s stopScopeRig) { s.registers(t, "admission-b", "PRIV") }},
		{"a later registration that finds its record right and writes none", true, func(t *testing.T, s stopScopeRig) { s.registersLive(t, "admission-b", "PRIV") }},
		{"a later registration, and then one of another machine", true, func(t *testing.T, s stopScopeRig) {
			s.registers(t, "admission-b", "PRIV")
			s.machine = "edge-b"
			s.registers(t, "admission-c", "PRIV")
		}},
	} {
		for _, claimed := range [][]string{{"INFRA"}, {"INFRA", "PRIV"}} {
			t.Run(fmt.Sprintf("%s/a claim of %v", row.name, claimed), func(t *testing.T) {
				t.Parallel()
				s := newStopScopeRig(t)
				s.registers(t, "admission-a", "PRIV")
				if !row.registered {
					s.claimsKnown(t, s.claimsLive(t, "PRIV"), "PRIV")
				}
				paused := s.claimsLive(t, claimed...)
				s.claimsKnownPausing(t, paused, func() { row.next(t, s) }, claimed...)
				s.requireScope(t, "PRIV")
				s.requireTitleAndTopic(t)
			})
		}
	}
}

// TestAClaimsSecondLookLeavesTheRecordOfAnotherPerson: a claim has written its projects on the record
// and is about to look at the entry again. Another person's registration clears the record, before the
// claim's check or after its write, and stores its entry between the claim's two looks. The claim
// writes nothing more. So a cleared record still names the entry that was replaced, and the new one is
// known as the later. The registration then records itself. Where the claim's first write came after
// its clear, that is refused, and the registration has to clear the record again.
func TestAClaimsSecondLookLeavesTheRecordOfAnotherPerson(t *testing.T) {
	t.Parallel()
	const next = "person:grace@example.com"
	for _, row := range []struct {
		name                   string
		clearedFirst, recorded bool
	}{
		{name: "cleared after the claim's write"},
		{name: "cleared before the claim's check", clearedFirst: true},
		{name: "recorded before the claim's second look", recorded: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newStopScopeRig(t)
			ctx := testwait.Context(t)
			s.registers(t, "admission-a", "INFRA")
			credential := func(ctx context.Context) EntryCredential {
				held, err := s.r.ReadCredential(ctx, stopScopeSession)
				if err != nil {
					t.Errorf("read the entry's credential: %v", err)
				}
				return held
			}
			revision := func() uint64 {
				t.Helper()
				stored, err := s.known.watch().KV().ReadFromLeader(ctx, stopScopeSession)
				if err != nil {
					t.Fatalf("read the known-session record's revision: %v", err)
				}
				return stored.Revision
			}
			var admitted Admission
			clears := func() {
				t.Helper()
				var err error
				if admitted, err = s.known.AdmitRegistration(ctx, stopScopeSession, next, nil, func(Admission) (StandingEntry, error) { return credential, nil }); err != nil {
					t.Fatalf("clear the record for the other person: %v", err)
				}
			}
			records := func() {
				t.Helper()
				if err := s.known.RecordRegistrationWithin(ctx, admitted, scoped(stopScopeSession, next, []string{"PUB"}), nil); err != nil {
					t.Errorf("the other person's registration could not record itself: %v", err)
				}
			}
			if row.clearedFirst {
				clears()
			}
			checked, err := s.known.AdmitRegistration(ctx, stopScopeSession, stopScopePrincipal, nil, nil)
			if err != nil {
				t.Fatalf("check whose the claim's record is: %v", err)
			}
			claim := s.claimsLive(t, "INFRA", "PRIV").WithAuthority(checked)
			var left uint64
			looks := 0
			live := func(ctx context.Context) (SessionEntry, bool, error) {
				if looks++; looks == 2 {
					if !row.clearedFirst {
						clears()
					}
					entry := SessionEntry{MachineID: "edge-a", Projects: []string{"PUB"}, BrokerToken: true, AdmissionToken: "admission-b"}
					if _, err := s.r.PutWithin(ctx, stopScopeSession, entry, nil); err != nil {
						return SessionEntry{}, false, err
					}
					if row.recorded {
						records()
					}
					left = revision()
				}
				return s.r.StoredByWriter(ctx, stopScopeSession)
			}
			if err := s.known.RecordClaimScopeWithin(ctx, stopScopeSession, TokenProjects{Named: []string{"INFRA", "PRIV"}}, claim, live, nil); err != nil {
				t.Fatalf("write the claim's scope on the known-session record: %v", err)
			}
			if looks < 2 {
				t.Fatalf("the claim looked at the entry %d times, so nothing came between its write and its second look", looks)
			}
			if now := revision(); now != left {
				t.Errorf("the claim wrote on the other person's record: revision %d, want %d", now, left)
			}
			if !row.recorded {
				_, unnamed, err := s.known.JudgeRegistration(ctx, stopScopeSession, stopScopePrincipal, nil)
				if err != nil {
					t.Fatalf("judge a registration while the other person's runs: %v", err)
				}
				if !unnamed.Precedes(credential(ctx)) {
					t.Error("the cleared record names the other person's entry as the one that was replaced")
				}
			}
			if row.clearedFirst {
				if err := s.known.RecordRegistrationWithin(ctx, admitted, scoped(stopScopeSession, next, []string{"PUB"}), nil); !errors.Is(err, ErrPrincipalUnrecorded) {
					t.Errorf("the other person's registration recorded itself over the claim's write: %v", err)
				}
				clears()
				records()
			}
			if !row.recorded && !row.clearedFirst {
				records()
			}
			s.requireScope(t, "PUB")
		})
	}
}

type losesAnswers struct {
	nats.KeyValue
	lands  []bool
	then   func()
	writes *atomic.Int32
}

func (h losesAnswers) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return losesAnswersJS{KeyValue: inner, loses: h}
}

type losesAnswersJS struct {
	jetstream.KeyValue
	loses losesAnswers
}

func (j losesAnswersJS) Update(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	write := int(j.loses.writes.Add(1))
	if write > len(j.loses.lands) {
		return j.KeyValue.Update(ctx, key, value, last)
	}
	if j.loses.lands[write-1] {
		if stored, err := j.KeyValue.Update(ctx, key, value, last); err != nil {
			return stored, err
		}
	}
	if write == len(j.loses.lands) && j.loses.then != nil {
		j.loses.then()
	}
	return 0, errWriteUnanswered
}

func (s stopScopeRig) losesAnswers(t *testing.T, then func(), lands ...bool) *atomic.Int32 {
	t.Helper()
	writes := new(atomic.Int32)
	useKnownKV(t, s.known, losesAnswers{KeyValue: s.known.watch().KV().Legacy(), lands: lands, then: then, writes: writes})
	return writes
}

func TestAClaimPutsBackOnlyTheTopicsThatItsOwnWriteTookOff(t *testing.T) {
	t.Parallel()
	both := []string{stopScopeTopic, stopScopeLeft}
	unfollows := func(t *testing.T, s stopScopeRig) { s.unfollows(t, stopScopeLeft) }
	unfollowsForPriv := func(t *testing.T, s stopScopeRig) {
		s.unfollows(t, stopScopeLeft)
		s.registersLive(t, "admission-b", "PRIV")
	}
	for _, row := range []struct {
		name          string
		topics        []string
		claimedBefore bool
		claims        []string
		lands         []bool
		then          func(t *testing.T, s stopScopeRig)
		registersAt   int
		newer         string
		want          []string
		scopeOf       string
	}{
		{name: "control: nothing after the claim's write", topics: both, claims: []string{"INFRA", "PRIV"}, registersAt: 1, want: both},
		{name: "the session unfollows after the claim's write", topics: both, claims: []string{"INFRA", "PRIV"}, then: unfollows, registersAt: 1},
		{name: "the answer is lost", topics: both, claims: []string{"INFRA", "PRIV"}, lands: []bool{true}, registersAt: 1, want: both},
		{name: "the answer is lost, and the session unfollows before the next try", topics: both, claims: []string{"INFRA", "PRIV"}, lands: []bool{true}, then: unfollows, registersAt: 1},
		{name: "the answer is lost, the session unfollows, and the registration comes after the next try's look", topics: both, claims: []string{"INFRA", "PRIV"}, lands: []bool{true}, then: unfollows, registersAt: 2},
		{name: "the answer is lost, and the registration comes after the next try's look", topics: both, claims: []string{"INFRA", "PRIV"}, lands: []bool{true}, registersAt: 2, want: both},
		{name: "the answer is lost twice, and both writes are stored", topics: both, claims: []string{"INFRA", "PRIV"}, lands: []bool{true, true}, registersAt: 2, want: both},
		{name: "the answer is lost twice, and the second write is not stored", topics: both, claims: []string{"INFRA", "PRIV"}, lands: []bool{true, false}, registersAt: 2, want: both},
		{name: "the answer is lost twice, the second write is not stored, and the session unfollows", topics: both, claims: []string{"INFRA", "PRIV"}, lands: []bool{true, false}, then: unfollows, registersAt: 2},
		{name: "the answer is lost, so is that of the newer scope, and a later registration stores its entry", topics: both, claims: []string{"INFRA", "PRIV"}, lands: []bool{true, true}, then: func(t *testing.T, s stopScopeRig) {
			s.registersLive(t, "admission-c", "PRIV")
		}, registersAt: 1, want: both, scopeOf: "admission-c"},
		{name: "the claim's write is not stored, and a registration with other capabilities records itself", topics: both, claims: []string{"PRIV"}, lands: []bool{false}, then: func(t *testing.T, s stopScopeRig) {
			s.capabilities = []string{"wake"}
			s.registers(t, "admission-b", "PRIV")
		}, want: both},
		{name: "the claim's write is not stored, and the session unfollows", topics: both, claimedBefore: true, claims: []string{"PRIV"}, lands: []bool{false}, then: unfollowsForPriv, want: []string{stopScopeTopic}},
		{name: "the registration is of another project", topics: both, claims: []string{"INFRA"}, registersAt: 1, newer: "OTHER"},
		{name: "the registration is of another project, and the answer is lost", topics: both, claims: []string{"INFRA"}, lands: []bool{true}, registersAt: 1, newer: "OTHER"},
		{name: "the registration is of another project, and the session unfollows after the claim's write", topics: both, claims: []string{"INFRA"}, then: unfollows, registersAt: 1, newer: "OTHER"},
		{name: "the registration is of another project, the answer is lost, and the session unfollows before the next try", topics: both, claims: []string{"INFRA"}, lands: []bool{true}, then: unfollows, registersAt: 1, newer: "OTHER"},
		{name: "the claim's write is not stored, and the session unfollows its only topic", topics: []string{stopScopeLeft}, claimedBefore: true, claims: []string{"INFRA", "PRIV"}, lands: []bool{false}, then: unfollowsForPriv},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newStopScopeRig(t)
			s.topics = row.topics
			s.registers(t, "admission-a", "PRIV")
			if row.claimedBefore {
				s.claimsKnown(t, s.claimsLive(t, "PRIV"), "PRIV")
			}
			ran := row.then == nil
			then := func() {
				if !ran {
					ran = true
					row.then(t, s)
				}
			}
			claim := s.claimsLive(t, row.claims...)
			var writes *atomic.Int32
			if len(row.lands) > 0 {
				writes = s.losesAnswers(t, then, row.lands...)
			}
			looks, newer := 0, cmp.Or(row.newer, "PRIV")
			live := func(ctx context.Context) (SessionEntry, bool, error) {
				entry, found, err := s.r.StoredByWriter(ctx, stopScopeSession)
				if looks++; looks == row.registersAt {
					s.registersLive(t, "admission-b", newer)
				}
				if looks == 2 && len(row.lands) == 0 {
					then()
				}
				return entry, found, err
			}
			if err := s.known.RecordClaimScopeWithin(testwait.Context(t), stopScopeSession, TokenProjects{Named: row.claims}, claim, live, nil); err != nil {
				t.Fatalf("write the claim's scope on the known-session record: %v", err)
			}
			if !ran || writes != nil && int(writes.Load()) < len(row.lands) {
				t.Fatalf("setup: the other write ran: %t; the unanswered writes: want %d", ran, len(row.lands))
			}
			s.requireScope(t, newer)
			record := storedRecord(t, s.known, stopScopeSession)
			if !slices.Equal(record.Topics, row.want) {
				t.Errorf("the record holds topics %v, want %v", record.Topics, row.want)
			}
			if row.scopeOf != "" && record.Scope.registration != row.scopeOf {
				t.Errorf("the record's scope is that of registration %q, want %q", record.Scope.registration, row.scopeOf)
			}
		})
	}
}

func TestAnExpiryWriteBetweenAClaimsTwoLooksLeavesTheRecordItsTopics(t *testing.T) {
	t.Parallel()
	const stream = "the-stream"
	follow := ExpiryFollow{Topic: stopScopeTopic, AfterSequence: 5}
	for _, row := range []struct {
		name                         string
		loses, expires, expiresFirst bool
	}{
		{name: "control: nothing between the looks"},
		{name: "an expiry write between the looks", expires: true},
		{name: "the answer to the claim's write is lost", loses: true},
		{name: "the answer to the claim's write is lost, and an expiry write follows it", loses: true, expires: true},
		{name: "the answer to the claim's write is lost, and an expiry write comes before the next try", loses: true, expiresFirst: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newStopScopeRig(t)
			s.registers(t, "admission-a", "PRIV")
			update := func(change func(*KnownExpiry)) {
				t.Helper()
				if err := s.known.UpdateExpiry(testwait.Context(t), stopScopeSession, func(record *KnownSession, _ uint64) error {
					next := KnownExpiry{StreamID: stream}
					if record.Expiry != nil {
						next = *record.Expiry
					}
					change(&next)
					record.Expiry = &next
					return nil
				}); err != nil {
					t.Fatalf("write what the expiry walk found: %v", err)
				}
			}
			update(func(expiry *KnownExpiry) { expiry.Follows = []ExpiryFollow{follow} })
			looks, notices := 0, 0
			expires := func() {
				notices = 1
				update(func(expiry *KnownExpiry) { expiry.Notice(ExpiryKey{StreamID: stream, Sequence: 9}) })
			}
			var writes *atomic.Int32
			if row.loses {
				then := func() {}
				if row.expiresFirst {
					then = expires
				}
				writes = s.losesAnswers(t, then, true)
			}
			claim := s.claimsLive(t, "INFRA", "PRIV")
			live := func(ctx context.Context) (SessionEntry, bool, error) {
				entry, found, err := s.r.StoredByWriter(ctx, stopScopeSession)
				looks++
				if looks == 1 {
					s.registersLive(t, "admission-b", "PRIV")
				}
				if looks == 2 && row.expires {
					expires()
				}
				return entry, found, err
			}
			if err := s.known.RecordClaimScopeWithin(testwait.Context(t), stopScopeSession, TokenProjects{Named: []string{"INFRA", "PRIV"}}, claim, live, nil); err != nil {
				t.Fatalf("write the claim's scope on the known-session record: %v", err)
			}
			if row.loses && writes.Load() == 0 {
				t.Fatal("control: no answer to the claim's write was lost")
			}
			if looks != 3 && !row.loses {
				t.Fatalf("the claim looked at the entry %d times, want its write, its second look and that look's write", looks)
			}
			s.requireScope(t, "PRIV")
			s.requireTitleAndTopic(t)
			record := storedRecord(t, s.known, stopScopeSession)
			if record.Expiry == nil || !slices.Contains(record.Expiry.Follows, follow) || len(record.Expiry.Notices) != notices {
				t.Errorf("the record's expiry facts are %+v, want the follow %+v and %d notices", record.Expiry, follow, notices)
			}
		})
	}
}

func (s stopScopeRig) updates(t *testing.T, change func(*KnownSession)) {
	t.Helper()
	if err := s.known.UpdateExpiry(testwait.Context(t), stopScopeSession, func(record *KnownSession, _ uint64) error {
		change(record)
		return nil
	}); err != nil {
		t.Fatalf("write the record between: %v", err)
	}
}

// claimsBesideARegistration records the scope of a claim beside a registration of PRIV alone, which writes its entry before
// the claim's write of the record, and runs between before the claim's second look at the entry.
func (s stopScopeRig) claimsBesideARegistration(t *testing.T, between func()) {
	t.Helper()
	claim, looks := s.claimsLive(t, "INFRA", "PRIV"), 0
	live := func(ctx context.Context) (SessionEntry, bool, error) {
		entry, found, err := s.r.StoredByWriter(ctx, stopScopeSession)
		switch looks++; looks {
		case 1:
			s.registersLive(t, "admission-b", "PRIV")
		case 2:
			between()
		}
		return entry, found, err
	}
	if err := s.known.RecordClaimScopeWithin(testwait.Context(t), stopScopeSession, TokenProjects{Named: []string{"INFRA", "PRIV"}}, claim, live, nil); err != nil {
		t.Fatalf("write the claim's scope on the known-session record: %v", err)
	}
	if looks != 3 {
		t.Fatalf("the claim looked at the entry %d times, want its write, its second look and that look's write", looks)
	}
}

func TestAReturnBetweenAClaimsTwoLooksStaysInTheRecord(t *testing.T) {
	t.Parallel()
	const stream = "the-stream"
	follow := ExpiryFollow{Topic: stopScopeTopic, AfterSequence: 150}
	for _, row := range []struct {
		name    string
		between bool
	}{
		{name: "control: the return is noted before the claim"},
		{name: "the return is noted between the looks", between: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newStopScopeRig(t)
			s.registers(t, "admission-a", "PRIV")
			s.updates(t, func(record *KnownSession) {
				record.Expiry = &KnownExpiry{StreamID: stream, Follows: []ExpiryFollow{follow}}
			})
			returns := func() {
				s.updates(t, func(record *KnownSession) {
					record.Return(7, stream, 50, []string{stopScopeTopic})
					record.Returned.Ready, record.Returned.Told = true, true
				})
			}
			between := func() {}
			if row.between {
				between = returns
			} else {
				returns()
			}
			s.claimsBesideARegistration(t, between)

			s.requireScope(t, "PRIV")
			s.requireTitleAndTopic(t)
			record := storedRecord(t, s.known, stopScopeSession)
			if want := (KnownReturn{Stay: 7, Ready: true, Told: true}); record.Returned == nil || *record.Returned != want {
				t.Errorf("the record's return is %+v, want %+v", record.Returned, want)
			}
			if record.Expiry == nil || slices.Contains(record.Expiry.Follows, follow) {
				t.Errorf("the record's expiry facts are %+v, want no start of the topic after message %d, since the return begins it at 50", record.Expiry, follow.AfterSequence)
			}
		})
	}
}

func TestWhatAnotherWriterChangesBetweenAClaimsTwoLooksStays(t *testing.T) {
	t.Parallel()
	ofTheClaim := []string{"SessionID", "Title", "Capabilities", "Topics", "LastSeen", "Scope"}
	for _, field := range reflect.VisibleFields(reflect.TypeFor[KnownSession]()) {
		if slices.Contains(ofTheClaim, field.Name) {
			continue
		}
		t.Run(field.Name, func(t *testing.T) {
			t.Parallel()
			s := newStopScopeRig(t)
			s.registers(t, "admission-a", "PRIV")
			changed := reflect.New(field.Type).Elem()
			s.claimsBesideARegistration(t, func() {
				s.updates(t, func(record *KnownSession) {
					held := reflect.ValueOf(record).Elem().FieldByIndex(field.Index)
					switch held.Kind() {
					case reflect.String:
						changed.SetString(held.String() + "-changed")
					case reflect.Bool:
						changed.SetBool(!held.Bool())
					case reflect.Pointer:
						changed.Set(reflect.New(field.Type.Elem()))
					default:
						t.Fatalf("give this test another value for %s, which is a %s", field.Name, field.Type)
					}
					held.Set(changed)
				})
			})
			record := storedRecord(t, s.known, stopScopeSession)
			if got := reflect.ValueOf(record).FieldByIndex(field.Index); !reflect.DeepEqual(got.Interface(), changed.Interface()) {
				t.Errorf("after the claim's second look the record's %s is %+v, want %+v, as the other writer left it", field.Name, got, changed)
			}
		})
	}
}

// TestALandedClaimRecordsItsProjectsUnlessALaterOneDid: claims of one session refresh its entry one
// after the other, and those that land record their projects in any order. The entry, the session's
// record and the stopped session name the projects of the latest that landed. A later one that is
// refused has refreshed the entry too, and takes nothing from the ones before it. So it is where the
// entry's time was set back to that of an earlier claim.
func TestALandedClaimRecordsItsProjectsUnlessALaterOneDid(t *testing.T) {
	t.Parallel()
	both, infra, priv := []string{"INFRA", "PRIV"}, []string{"INFRA"}, []string{"PRIV"}
	for _, row := range []struct {
		name    string
		had     []string
		claims  [][]string
		records []int
		setBack bool
		want    []string
	}{
		{name: "a claim with fewer projects before a refused one", had: both, claims: [][]string{priv, nil}, records: []int{0}, want: priv},
		{name: "a claim with more projects before a refused one", had: infra, claims: [][]string{both, nil}, records: []int{0}, want: both},
		{name: "two claims before a refused one", had: both, claims: [][]string{infra, priv, nil}, records: []int{0, 1}, want: priv},
		{name: "two claims before a refused one, the later records first", had: both, claims: [][]string{infra, priv, nil}, records: []int{1, 0}, want: priv},
		{name: "the entry's time is set back to the earlier claim's", had: both, claims: [][]string{infra, priv}, records: []int{1, 0}, setBack: true, want: priv},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newStopScopeRig(t)
			s.registers(t, "admission-a", row.had...)
			var refreshed []ClaimRegistration
			for range row.claims {
				refreshed = append(refreshed, s.refreshes(t))
			}
			for i, claim := range row.records {
				if row.setBack && i == len(row.records)-1 {
					s.clock.Advance(time.UnixMilli(refreshed[claim].UpdatedAt).Sub(time.UnixMilli(s.clock.Now().UnixMilli())))
					if at := s.renewsAsTheReleaseBefore(t); at != refreshed[claim].UpdatedAt {
						t.Fatalf("the renewal stamped the entry %d, want the earlier claim's %d", at, refreshed[claim].UpdatedAt)
					}
				}
				s.recordsLive(t, refreshed[claim], row.claims[claim]...)
				s.claimsKnown(t, refreshed[claim], row.claims[claim]...)
			}
			entry, found, err := s.r.StoredByWriter(testwait.Context(t), stopScopeSession)
			if err != nil || !found || !entry.CredentialRecorded() || !slices.Equal(entry.Projects, row.want) {
				t.Errorf("the entry names %v (recorded %t, found %t, %v), want %v", entry.Projects, entry.CredentialRecorded(), found, err, row.want)
			}
			s.requireScope(t, row.want...)
			s.stops(t)()
			s.requireScope(t, row.want...)
		})
	}
}

// TestTheEarlierOfTwoClaimsInOneMillisecondLeavesTheLatersCredential: two claims refresh the session's
// entry in one millisecond, and the later one records its credential first. The earlier one then
// records none.
func TestTheEarlierOfTwoClaimsInOneMillisecondLeavesTheLatersCredential(t *testing.T) {
	t.Parallel()
	s := newStopScopeRig(t)
	ctx := testwait.Context(t)
	s.registers(t, "admission-a", "INFRA", "PRIV")
	_, _, earlier, err := s.r.PutClearingGap(ctx, stopScopeSession, "edge-a", true)
	if err != nil {
		t.Fatalf("refresh the session for the earlier claim: %v", err)
	}
	later := s.claimsLive(t, "PRIV")
	if claimed, err := s.r.ClaimCredentialWithin(ctx, stopScopeSession, earlier, TokenProjects{Named: []string{"INFRA", "PRIV"}}, true); err != nil || claimed != (ClaimedCredential{LaterClaimAt: later.UpdatedAt}) {
		t.Fatalf("the earlier claim's credential: %+v, %v; want the later one's of %d kept", claimed, err, later.UpdatedAt)
	}
	if entry, found, err := s.r.StoredByWriter(ctx, stopScopeSession); err != nil || !found || !slices.Equal(entry.Projects, []string{"PRIV"}) {
		t.Fatalf("the entry names %v (found %t, %v), want the later claim's PRIV", entry.Projects, found, err)
	}
}

// TestAStopRecordsNoScopeWhereABrokerTokensEntryHasNone: a registration refused for its topics has
// narrowed the projects of the session's entry, and none is left on it after that or after a claim
// of no project. The stopped session's record then names none either, though it named more before.
func TestAStopRecordsNoScopeWhereABrokerTokensEntryHasNone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		kept   []string
		claims bool
	}{
		{"the narrowing left one project and a claim of none followed", []string{"PRIV"}, true},
		{"the narrowing left none", nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newStopScopeRig(t)
			s.registers(t, "admission-a", "INFRA", "PRIV")
			held, err := s.r.ReadCredential(testwait.Context(t), stopScopeSession)
			if err != nil {
				t.Fatalf("read the entry's credential: %v", err)
			}
			if narrowed, err := s.r.NarrowTokenProjectsWithin(testwait.Context(t), stopScopeSession, held, TokenProjects{Named: row.kept}, time.Second, false); err != nil || narrowed.Mark == 0 {
				t.Fatalf("narrow the entry's projects to %v: mark %d, %v", row.kept, narrowed.Mark, err)
			}
			var claim ClaimRegistration
			if row.claims {
				claim = s.claimsLive(t)
			}
			touch := s.stops(t)
			if row.claims {
				s.claimsKnown(t, claim)
			}
			touch()
			record, found, err := s.known.Read(testwait.Context(t), stopScopeSession)
			if err != nil || !found {
				t.Fatalf("read the known-session record: found %t, %v", found, err)
			}
			if record.ScopeRecorded() || len(record.ScopeProjects()) != 0 {
				t.Errorf("the stopped session's record is scoped to %v (recorded %t), want none", record.ScopeProjects(), record.ScopeRecorded())
			}
		})
	}
}

func TestAStopAndAClaimOfAnOlderRegistrationLeaveANewerRegistrationsScope(t *testing.T) {
	t.Parallel()
	s := newStopScopeRig(t)
	s.registers(t, "admission-a", "INFRA")
	claimA := s.claimsLive(t, "PUB")
	touchA := s.stops(t)
	s.registers(t, "admission-b", "PRIV")
	s.stops(t)()
	touchA()
	s.claimsKnown(t, claimA, "PUB")
	s.requireScope(t, "PRIV")
}

func (s stopScopeRig) stopsPausing(t *testing.T, pause func()) (touch func()) {
	t.Helper()
	paused := false
	var stopped SessionEntry
	copyScope := func(ctx context.Context, stopping Stopping) error {
		stopped = stopping.Entry
		if err := s.known.RecordStopScopeWithin(ctx, stopScopeSession, stopping, nil); err != nil {
			return err
		}
		if !paused {
			paused = true
			pause()
		}
		return nil
	}
	outcome, err := s.r.StopWithin(testwait.Context(t), stopScopeSession, DeleteConditions{}, copyScope)
	if err != nil || outcome != EntryDeleted {
		t.Fatalf("stop the session: %s, %v", outcome, err)
	}
	return func() {
		t.Helper()
		if err := s.known.TouchWithin(testwait.Context(t), stopScopeSession, stopped, nil); err != nil {
			t.Fatalf("touch the known-session record: %v", err)
		}
	}
}

func TestAStopDeletesOnlyTheRevisionWhoseScopeItCopied(t *testing.T) {
	t.Parallel()
	s := newStopScopeRig(t)
	s.registers(t, "admission-a", "INFRA")
	var claimB ClaimRegistration
	touch := s.stopsPausing(t, func() {
		s.registers(t, "admission-b", "PUB")
		claimB = s.claimsLive(t, "PRIV")
	})
	s.claimsKnown(t, claimB, "PRIV")
	touch()
	if entry, found, err := s.r.StoredByWriter(testwait.Context(t), stopScopeSession); err != nil {
		t.Fatalf("read the live entry: %v", err)
	} else if found {
		if entry.AdmissionToken != "admission-b" || !slices.Equal(entry.Projects, []string{"PRIV"}) {
			t.Errorf("the live entry left standing is %+v, want registration B's with its claim's PRIV", entry)
		}
		return
	}
	s.requireScope(t, "PRIV")
}

func (s stopScopeRig) stopsPausingBeforeCopy(t *testing.T, pause func()) (touch func()) {
	t.Helper()
	paused := false
	var stopped SessionEntry
	copyScope := func(ctx context.Context, stopping Stopping) error {
		stopped = stopping.Entry
		if !paused {
			paused = true
			pause()
		}
		return s.known.RecordStopScopeWithin(ctx, stopScopeSession, stopping, nil)
	}
	outcome, err := s.r.StopWithin(testwait.Context(t), stopScopeSession, DeleteConditions{}, copyScope)
	if err != nil || outcome != EntryDeleted {
		t.Fatalf("stop the session: %s, %v", outcome, err)
	}
	return func() {
		t.Helper()
		if err := s.known.TouchWithin(testwait.Context(t), stopScopeSession, stopped, nil); err != nil {
			t.Fatalf("touch the known-session record: %v", err)
		}
	}
}

func TestAStopWhoseLiveRevisionMovedBeforeItsCopyWritesNoScope(t *testing.T) {
	t.Parallel()
	t.Run("registration B registers and stops before stop A's copy", func(t *testing.T) {
		t.Parallel()
		s := newStopScopeRig(t)
		s.registers(t, "admission-a", "PUB")
		touch := s.stopsPausingBeforeCopy(t, func() {
			s.registers(t, "admission-b", "PRIV")
			s.stops(t)()
		})
		touch()
		s.requireScope(t, "PRIV")
	})
	t.Run("control: nothing between stop A's read and its copy", func(t *testing.T) {
		t.Parallel()
		s := newStopScopeRig(t)
		s.registers(t, "admission-a", "PUB")
		s.stopsPausingBeforeCopy(t, func() {})()
		if _, found, err := s.r.StoredByWriter(testwait.Context(t), stopScopeSession); err != nil || found {
			t.Fatalf("after the stop the live entry is found %t (%v), want it gone", found, err)
		}
		s.requireScope(t, "PUB")
	})
}

func TestAStopOfALiveRegistrationWhoseRecordNamesAnotherDeletesIt(t *testing.T) {
	t.Parallel()
	s := newStopScopeRig(t)
	ctx := testwait.Context(t)
	s.registers(t, "admission-a", "PUB")
	claimA := s.claimsLive(t, "PUB")
	s.claimsKnown(t, claimA, "PUB")
	entryB := SessionEntry{MachineID: "edge-a", Projects: []string{"PRIV"}, BrokerToken: true, AdmissionToken: "admission-b"}
	if _, err := s.r.PutWithin(ctx, stopScopeSession, entryB, nil); err != nil {
		t.Fatalf("write registration B's live entry: %v", err)
	}
	copyScope := func(ctx context.Context, stopping Stopping) error {
		return s.known.RecordStopScopeWithin(ctx, stopScopeSession, stopping, nil)
	}
	var outcomes []DeleteOutcome
	for range 3 {
		outcome, err := s.r.StopWithin(ctx, stopScopeSession, DeleteConditions{}, copyScope)
		if err != nil {
			t.Fatalf("stop the session: %v", err)
		}
		outcomes = append(outcomes, outcome)
		if outcome == EntryDeleted {
			break
		}
	}
	if len(outcomes) != 1 || outcomes[0] != EntryDeleted {
		t.Fatalf("the stops of B answered %v, want B deleted by the first (the route answers every other outcome of a stop with no condition 503)", outcomes)
	}
	if _, found, err := s.r.StoredByWriter(ctx, stopScopeSession); err != nil || found {
		t.Fatalf("after the stop the live entry is found %t (%v), want it gone", found, err)
	}
	s.requireScope(t, "PRIV")
	record, _, err := s.known.Read(ctx, stopScopeSession)
	if err != nil || record.Scope == nil || record.Scope.Registration() != "admission-b" {
		t.Errorf("the stopped session's record names registration %q (%v), want B's admission-b", record.Scope.Registration(), err)
	}
}

// TestAnEarlierClaimRecordsNothingAfterARenewalOnAClockBehindIt: a claim has refreshed the session's
// entry, and an edge listener whose clock is behind that time renews it. A later claim refreshes the
// entry too and records its projects. The first one records last and leaves them.
func TestAnEarlierClaimRecordsNothingAfterARenewalOnAClockBehindIt(t *testing.T) {
	t.Parallel()
	s := newStopScopeRig(t)
	s.registers(t, "admission-a", "INFRA", "PRIV")
	s.refreshes(t)
	earlier := s.refreshes(t)
	if behind := s.clock.Now().UnixMilli(); behind >= earlier.UpdatedAt-1 {
		t.Fatalf("the clock reads %d, want it at least two behind the claim's %d", behind, earlier.UpdatedAt)
	}
	if at, err := s.r.RenewWithin(testwait.Context(t), stopScopeSession, func(SessionEntry) bool { return true }, nil); err != nil || at != earlier.UpdatedAt {
		t.Errorf("the renewal stamped the entry %d (%v), want the claim's %d kept", at, err, earlier.UpdatedAt)
	}
	s.claimsKnown(t, s.claimsLive(t, "PRIV"), "PRIV")
	s.recordsLive(t, earlier, "INFRA")
	s.claimsKnown(t, earlier, "INFRA")
	entry, found, err := s.r.StoredByWriter(testwait.Context(t), stopScopeSession)
	if err != nil || !found || !slices.Equal(entry.Projects, []string{"PRIV"}) {
		t.Errorf("the entry names %v (found %t, %v), want the later claim's PRIV", entry.Projects, found, err)
	}
	s.requireScope(t, "PRIV")
}

// TestAClaimRecordsItsProjectsAfterARenewalSetTheEntrysTimeBack: a listener of the release before renews
// the entry with a time before that of the last claim that recorded its projects. The next claim is
// still the later one.
func TestAClaimRecordsItsProjectsAfterARenewalSetTheEntrysTimeBack(t *testing.T) {
	t.Parallel()
	s := newStopScopeRig(t)
	s.registers(t, "admission-a", "INFRA", "PRIV")
	s.claimsLive(t, "INFRA")
	recorded := s.claimsLive(t, "INFRA")
	if at := s.renewsAsTheReleaseBefore(t); at >= recorded.UpdatedAt-1 {
		t.Fatalf("the renewal stamped the entry %d, want a time at least two before the claim's %d", at, recorded.UpdatedAt)
	}
	s.claimsKnown(t, s.claimsLive(t, "PRIV"), "PRIV")
	entry, found, err := s.r.StoredByWriter(testwait.Context(t), stopScopeSession)
	if err != nil || !found || !slices.Equal(entry.Projects, []string{"PRIV"}) {
		t.Errorf("the entry names %v (found %t, %v), want the last claim's PRIV", entry.Projects, found, err)
	}
	s.requireScope(t, "PRIV")
}

// TestACredentialThatNamesNoProjectTakesTheScopeAloneOffTheRecord: a session is registered for PRIV,
// and a role claim with a token that names no project ends, or the session stops after one. The record
// is left with no scope, which every token that is held to projects is refused by, and keeps its title
// and its topics.
func TestACredentialThatNamesNoProjectTakesTheScopeAloneOffTheRecord(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		end  func(t *testing.T, s stopScopeRig, claim ClaimRegistration)
	}{
		{"the claim ends", func(t *testing.T, s stopScopeRig, claim ClaimRegistration) { s.claimsKnown(t, claim) }},
		{"the session stops", func(t *testing.T, s stopScopeRig, _ ClaimRegistration) { s.stops(t)() }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newStopScopeRig(t)
			s.registers(t, "admission-a", "PRIV")
			row.end(t, s, s.claimsLive(t))
			if record := storedRecord(t, s.known, stopScopeSession); record.ScopeRecorded() {
				t.Errorf("the record is scoped to %v, want no scope", record.ScopeProjects())
			}
			s.requireTitleAndTopic(t)
		})
	}
}

// TestARegistrationThatClearedTheRecordRecordsItselfAfterAnExpiryWrite: another person's registration
// clears the session's record, and the record's expiry is written before that registration records
// itself. It is recorded, also where it cleared the record a second time for an entry that was stored
// meanwhile.
func TestARegistrationThatClearedTheRecordRecordsItselfAfterAnExpiryWrite(t *testing.T) {
	t.Parallel()
	const next = "person:grace@example.com"
	for _, row := range []struct {
		name          string
		twice, expiry bool
	}{
		{name: "control: cleared once, with nothing between"},
		{name: "cleared once", expiry: true},
		{name: "cleared again for an entry stored meanwhile", twice: true, expiry: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newStopScopeRig(t)
			ctx := testwait.Context(t)
			s.registers(t, "admission-a", "INFRA")
			reads := 0
			standing := func(ctx context.Context) EntryCredential {
				held, err := s.r.ReadCredential(ctx, stopScopeSession)
				if err != nil {
					t.Errorf("read the entry's credential: %v", err)
				}
				if reads++; reads == 1 && row.twice {
					s.registersLive(t, "admission-b", "INFRA")
				}
				return held
			}
			admitted, err := s.known.AdmitRegistration(ctx, stopScopeSession, next, nil, func(Admission) (StandingEntry, error) { return standing, nil })
			if err != nil {
				t.Fatalf("clear the record for the other person: %v", err)
			}
			if row.expiry {
				if err := s.known.UpdateExpiry(ctx, stopScopeSession, func(record *KnownSession, _ uint64) error {
					record.Expiry = &KnownExpiry{StreamID: "stream-a", Owed: []ExpiryCandidate{{StreamID: "stream-a", Sequence: 57}}}
					return nil
				}); err != nil {
					t.Fatalf("write the record's expiry: %v", err)
				}
			}
			if err := s.known.RecordRegistrationWithin(ctx, admitted, scoped(stopScopeSession, next, []string{"PUB"}), nil); err != nil {
				t.Fatalf("the other person's registration could not record itself: %v", err)
			}
			if record := storedRecord(t, s.known, stopScopeSession); record.Principal != next || !slices.Equal(record.ScopeProjects(), []string{"PUB"}) {
				t.Fatalf("the record is of %q for %v, want %q for PUB", record.Principal, record.ScopeProjects(), next)
			}
		})
	}
}
