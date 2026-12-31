package session

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

const testerJoinTitle = "a session that follows two topics"

var testerJoinTopics = []string{"notifications.team.one", "notifications.team.two"}

func (s stopScopeRig) testerRegisters(t *testing.T, admission string, projects ...string) {
	t.Helper()
	s.testerRegistersOn(t, "edge-a", admission, projects...)
}

func (s stopScopeRig) testerRegistersOn(t *testing.T, machine, admission string, projects ...string) {
	t.Helper()
	entry := SessionEntry{MachineID: machine, Title: testerJoinTitle, Projects: projects, BrokerToken: true, AdmissionToken: admission}
	if _, _, err := s.r.PutWithin(testwait.Context(t), stopScopeSession, entry, nil); err != nil {
		t.Fatalf("write the live entry of registration %s: %v", admission, err)
	}
	record := scoped(stopScopeSession, stopScopePrincipal, projects)
	record.Title, record.Topics = testerJoinTitle, slices.Clone(testerJoinTopics)
	if err := register(t, s.known, record); err != nil {
		t.Fatalf("record registration %s: %v", admission, err)
	}
	testwait.Eventually(t, "the copy of registration "+admission+"'s record", func() bool {
		held, found := s.known.Get(stopScopeSession)
		return found && slices.Equal(held.ScopeProjects(), projects) && slices.Equal(held.Topics, testerJoinTopics)
	})
}

func (s stopScopeRig) testerRequireFields(t *testing.T, scope bool) {
	t.Helper()
	record, found, err := s.known.Read(testwait.Context(t), stopScopeSession)
	if err != nil || !found {
		t.Fatalf("read the known-session record: found %t, %v", found, err)
	}
	if record.Title != testerJoinTitle || !slices.Equal(record.Topics, testerJoinTopics) || record.ScopeRecorded() != scope {
		t.Errorf("the record is titled %q, follows %v and has a scope recorded: %t; want %q, %v and %t", record.Title, record.Topics, record.ScopeRecorded(), testerJoinTitle, testerJoinTopics, scope)
	}
}

func TestTesterAClaimThatEndsLateLeavesTheRecordItsTopics(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		claimed bool
		next    func(t *testing.T, s stopScopeRig)
	}{
		{"a later claim and a stop", true, func(t *testing.T, s stopScopeRig) {
			s.claimsKnown(t, s.claimsLive(t, "PRIV"), "PRIV")
			s.stops(t)
		}},
		{"a later claim that the stop overtakes", true, func(t *testing.T, s stopScopeRig) {
			s.claimsLive(t, "PRIV")
			s.stops(t)
		}},
		{"a later registration", false, func(t *testing.T, s stopScopeRig) { s.testerRegisters(t, "admission-b", "PRIV") }},
		{"a later registration of another machine", false, func(t *testing.T, s stopScopeRig) {
			s.testerRegisters(t, "admission-b", "PRIV")
			s.testerRegistersOn(t, "edge-b", "admission-c", "PRIV")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newStopScopeRig(t)
			s.testerRegisters(t, "admission-a", "PRIV")
			if row.claimed {
				s.claimsKnown(t, s.claimsLive(t, "PRIV"), "PRIV")
			}
			paused := s.claimsLive(t, "INFRA")
			s.claimsKnownPausing(t, paused, func() { row.next(t, s) }, "INFRA")
			s.requireScope(t, "PRIV")
			s.testerRequireFields(t, true)
		})
	}
}

func TestTesterACredentialWithNoProjectTakesTheScopeAndNoOtherField(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(t *testing.T, s stopScopeRig, claim ClaimRegistration){
		"a claim": func(t *testing.T, s stopScopeRig, claim ClaimRegistration) { s.claimsKnown(t, claim) },
		"a stop":  func(t *testing.T, s stopScopeRig, _ ClaimRegistration) { s.stops(t)() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newStopScopeRig(t)
			s.testerRegisters(t, "admission-a", "PRIV")
			end(t, s, s.claimsLive(t))
			s.testerRequireFields(t, false)
		})
	}
}

func TestTesterARegistrationThatClearedTheRecordRecordsItselfAfterAnExpiryWrite(t *testing.T) {
	t.Parallel()
	const next = "person:grace@example.com"
	for _, row := range []struct {
		name   string
		twice  bool
		expiry bool
	}{
		{name: "cleared once, and nothing between"},
		{name: "cleared once", expiry: true},
		{name: "cleared again for an entry stored meanwhile", twice: true, expiry: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newStopScopeRig(t)
			ctx := testwait.Context(t)
			s.testerRegisters(t, "admission-a", "INFRA")
			reads := 0
			standing := func(ctx context.Context) EntryCredential {
				if reads++; reads == 1 && row.twice {
					held, err := s.r.ReadCredential(ctx, stopScopeSession)
					if err != nil {
						t.Errorf("read the entry's credential: %v", err)
					}
					entry := SessionEntry{MachineID: "edge-a", Title: testerJoinTitle, Projects: []string{"INFRA"}, BrokerToken: true, AdmissionToken: "admission-b"}
					if _, _, err := s.r.PutWithin(ctx, stopScopeSession, entry, nil); err != nil {
						t.Errorf("store the entry of a registration that left the record as it was: %v", err)
					}
					return held
				}
				held, err := s.r.ReadCredential(ctx, stopScopeSession)
				if err != nil {
					t.Errorf("read the entry's credential: %v", err)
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
			record, found, err := s.known.Read(ctx, stopScopeSession)
			if err != nil || !found || record.Principal != next || !slices.Equal(record.ScopeProjects(), []string{"PUB"}) {
				t.Fatalf("the record is of %q for %v (found %t, %v), want %q for PUB", record.Principal, record.ScopeProjects(), found, err, next)
			}
		})
	}
}
