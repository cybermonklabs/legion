package session

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

type stopScopeRig struct {
	r     *SessionRegistry
	known *KnownSessions
}

const stopScopeSession, stopScopePrincipal = "ses_stop_scope", "person:ada@example.com"

func newStopScopeRig(t *testing.T) stopScopeRig {
	t.Helper()
	clock := time.Now()
	now := func() time.Time { return clock }
	return stopScopeRig{r: openBindingRegistry(t, setupNATS(t), WithSessionClock(now)), known: openKnown(t, now)}
}

func (s stopScopeRig) registers(t *testing.T, admission string, projects ...string) {
	t.Helper()
	entry := SessionEntry{MachineID: "edge-a", Projects: projects, BrokerToken: true, AdmissionToken: admission}
	if _, _, err := s.r.PutWithin(testwait.Context(t), stopScopeSession, entry, nil); err != nil {
		t.Fatalf("write the live entry of registration %s: %v", admission, err)
	}
	if err := register(t, s.known, scoped(stopScopeSession, stopScopePrincipal, projects)); err != nil {
		t.Fatalf("record registration %s: %v", admission, err)
	}
	testwait.Eventually(t, "the copy of registration "+admission+"'s record", func() bool {
		record, held := s.known.Get(stopScopeSession)
		return held && slices.Equal(record.ScopeProjects(), projects)
	})
}

func (s stopScopeRig) claimsLive(t *testing.T, projects ...string) ClaimRegistration {
	t.Helper()
	_, _, registration, err := s.r.PutClearingGap(testwait.Context(t), stopScopeSession, "edge-a", true)
	if err != nil {
		t.Fatalf("refresh the session for the claim: %v", err)
	}
	if _, err := s.r.ClaimCredentialWithin(testwait.Context(t), stopScopeSession, registration, TokenProjects{Named: projects}, true); err != nil {
		t.Fatalf("write the claim's credential: %v", err)
	}
	return registration
}

func (s stopScopeRig) claimsKnown(t *testing.T, registration ClaimRegistration, projects ...string) {
	t.Helper()
	live := func(ctx context.Context) (SessionEntry, bool, error) {
		return s.r.StoredByWriter(ctx, stopScopeSession)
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
	s.claimsLive(t, "PRIV")
	if holds, err := s.r.ClaimCredentialWithin(ctx, stopScopeSession, earlier, TokenProjects{Named: []string{"INFRA", "PRIV"}}, true); err != nil || holds {
		t.Fatalf("the earlier claim recorded its credential: %t, %v; want the later one's kept", holds, err)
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
	copyScope := func(ctx context.Context, stopping Stopping) error {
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
		if err := s.known.TouchWithin(testwait.Context(t), stopScopeSession, nil); err != nil {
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
	copyScope := func(ctx context.Context, stopping Stopping) error {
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
		if err := s.known.TouchWithin(testwait.Context(t), stopScopeSession, nil); err != nil {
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
	if _, _, err := s.r.PutWithin(ctx, stopScopeSession, entryB, nil); err != nil {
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
