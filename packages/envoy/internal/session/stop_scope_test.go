package session

// stop_scope_test.go holds the two clean-stop schedules a broker role claim can meet between its
// write of the live entry's credential and its write of the known-session record's scope, as the
// claim route and the stop route (cmd/listener's roleSetHandler and deleteSessionHandler) make
// them: the stop deletes the live entry and touches the known-session record, and a registration
// writes the live entry and then the record.

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// stopScopeRig is one session's live registry and known-session store, on a clock frozen in one
// millisecond, so only the registrations' admission tokens tell them apart.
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

// registers is a registration of the session with admission token admission and a broker token
// listing projects: its live entry, then its known-session record, as the registration route
// writes them; it waits for the store's copy of the record, which the stop's touch reads.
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

// claimsLive is a broker claim's refresh and its write of the live entry's credential, projects:
// what the claim route does before its known-session record write, which claimsKnown makes.
func (s stopScopeRig) claimsLive(t *testing.T, projects ...string) ClaimRegistration {
	t.Helper()
	_, _, registration, err := s.r.PutClaimRefresh(testwait.Context(t), stopScopeSession, "edge-a", true, nil, nil)
	if err != nil {
		t.Fatalf("refresh the session for the claim: %v", err)
	}
	if err := s.r.ClaimCredentialWithin(testwait.Context(t), stopScopeSession, registration, projects, true); err != nil {
		t.Fatalf("write the claim's credential: %v", err)
	}
	return registration
}

// claimsKnown is the claim's write of the known-session record's scope, projects.
func (s stopScopeRig) claimsKnown(t *testing.T, registration ClaimRegistration, projects ...string) {
	t.Helper()
	live := func(ctx context.Context) (SessionEntry, bool, error) {
		return s.r.StoredByWriter(ctx, stopScopeSession)
	}
	if err := s.known.RecordClaimScopeWithin(testwait.Context(t), stopScopeSession, projects, registration, live, nil); err != nil {
		t.Fatalf("write the claim's scope on the known-session record: %v", err)
	}
}

// stops is the stop route's clean stop of the session up to its touch of the known-session record
// - the fenced stop (StopWithin), which copies the scope of the live revision it deletes onto the
// record and deletes that revision - and answers the touch, which the row makes when the schedule
// says. At 780c8451 the stop deleted the live entry first (DeleteFor) and stamped the deleted
// entry's token on the record at its touch; both rows failed there.
func (s stopScopeRig) stops(t *testing.T) (touch func()) {
	t.Helper()
	return s.stopsPausing(t, func() {})
}

// requireScope fails the test unless the known-session record, as the bucket's leader holds it,
// is scoped to want, recorded.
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

// The review's first schedule: a session registered with PUB; a broker claim naming PRIV lands
// and writes the live entry's credential, and pauses before its known-session record write. A
// clean stop deletes the live entry and pauses before it touches the record. The claim resumes
// and finds no live entry; the stop resumes. The stopped session must be recorded as PRIV, the
// credential its last claim landed with, not PUB.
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

// The review's second schedule: a session registered with INFRA as registration A; a broker claim
// of A naming PUB lands and writes the live entry's credential, and pauses before its
// known-session record write. A clean stop of A deletes A's entry and pauses before it touches
// the record. Registration B, naming PRIV, writes its live entry and its record, and stops
// completely. Stop A resumes, then claim A. The record must stay B's, scoped to PRIV: neither
// stop A nor claim A may write A's generation or A's scope over a newer registration's record.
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

// stopsPausing is a clean stop, as the stop route makes it (StopWithin, which copies the scope of
// the live revision it is about to delete onto the known-session record), that runs pause once,
// between its first copy and its delete, as a stop's request can pause there; it answers the
// touch, as stops does. At 03f623c9 the stop copied the live entry read on its own and then
// deleted whatever revision a separate read found; the third schedule's row failed there.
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

// The review's third schedule: a clean stop of registration A, naming INFRA, copies A's scope onto
// the known-session record and pauses before its delete. Registration B, naming PUB, writes its
// live entry and its record; B's broker claim naming PRIV lands, writes PRIV to the live entry and
// pauses before its known-session record write. The stop resumes and deletes, and B's claim resumes.
// The session must not end recorded as PUB, the scope of a registration whose last claim landed with
// PRIV: either the stop deleted only the revision it copied, so B's entry stands with PRIV, or it
// copied B's PRIV before it deleted B.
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

// stopsPausingBeforeCopy is a clean stop, as the stop route makes it, that runs pause once,
// between its read of the live revision and its copy of that revision's scope; it answers the
// touch, as stops does. At 65567704 the copy wrote the revision it was handed without reading the
// live entry again; the fourth schedule's row failed there.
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

// The review's fourth schedule, the inverse of the third: a clean stop of registration A, naming
// PUB, reads A's live revision and pauses before its copy. Registration B, naming PRIV, registers
// and stops cleanly, which leaves only B's PRIV known-session record. Stop A resumes: its copy must
// not write A's PUB over B's newer record, and its retry finds no live entry, so the session ends
// recorded as PRIV, B's. Control: with nothing between A's read and its copy, the stop records A's
// own PUB and the live entry is gone.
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

// The review's fifth schedule, a liveness one: registration B is admitted at the known-session
// record's revision and pauses before its live put; a broker claim of registration A, still live,
// lands and stamps A's token on the record; B writes its live entry and loses its record's
// compare-and-swap, so it never writes its own record (the registration answers 503). B is now live
// at an exact revision nobody moves while the record names A. A clean stop of B, retried as a client
// retries a 503, must delete B and leave the record holding B's scope and token: B's live revision
// stands, so its scope is the one to copy, whatever registration the record names.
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
