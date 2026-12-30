package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestRosterSessionsPreferCopyIDsAndFillOnlyTheShortfall(t *testing.T) {
	t.Parallel()
	rec := newRosterSessions([]string{"ses-lg-0000", "ses-lg-0001"}, 4, []string{"recent", "older"})
	if rec.Registered != 2 || rec.Added != 4 || rec.FromCopy != 2 || rec.MadeUp != 2 || !slices.Equal(rec.IDs, []string{"recent", "older", "ses-lg-0002", "ses-lg-0003"}) {
		t.Fatalf("the shared record is %+v", rec)
	}
	file := filepath.Join(t.TempDir(), "roster-sessions.json")
	body, _ := json.Marshal(rec)
	if err := os.WriteFile(file, body, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := readRosterSessions(file)
	if err != nil || !slices.Equal(got.IDs, rec.IDs) {
		t.Fatalf("read record: %+v: %v", got, err)
	}
	rec.IDs[0] = "ses-lg-0000"
	body, _ = json.Marshal(rec)
	if err := os.WriteFile(file, body, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readRosterSessions(file); err == nil {
		t.Fatal("the file reused a registered id as an added one")
	}
}

func TestMixReadersUseTheRosterFrontsAddedIDs(t *testing.T) {
	t.Parallel()
	s := mixTestSetup(t, mixReplayOptions{sessions: 2, registered: 1})
	rec := newRosterSessions(s.registeredIDs(s.sessionIDs()), s.sessions-s.registered, []string{"recent-copy-session", "older-copy-session"})
	file := filepath.Join(t.TempDir(), "roster-sessions.json")
	body, _ := json.Marshal(rec)
	if err := os.WriteFile(file, body, 0o600); err != nil {
		t.Fatal(err)
	}
	s = mixTestSetup(t, mixReplayOptions{sessions: 2, registered: 1, rosterSessionsPath: file})
	ids := s.sessionIDs()
	if !slices.Equal(ids[s.registered:], rec.IDs) || ids[0] != "ses-lg-0000" || ids[s.registered] != "recent-copy-session" {
		t.Fatalf("the driver uses %v; the front adds %v", ids, rec.IDs)
	}
	rec.IDs = rec.IDs[:len(rec.IDs)-1]
	rec.Added--
	rec.MadeUp--
	body, _ = json.Marshal(rec)
	if err := os.WriteFile(file, body, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := newMixSetup(mixReplayOptions{mixPath: mixFixtureFile, copyPath: copyFixtureFile, sessions: 2, registered: 1, rate: 1, hour: "day", rosterSessionsPath: file}, dryMixPools(4096))
	if err == nil {
		t.Fatal("the driver took an id file made for another population")
	}
}

func TestTheReportNamesTheSessionsThatTheListenerNeverHeld(t *testing.T) {
	t.Parallel()
	live := true
	rec := newRosterSessions([]string{"ses-lg-0000", "ses-lg-0001"}, 4, []string{"recent", "older"})
	rec.AddedRegistryLive = &live
	in := standIn{AnswerTime: standInListener, Sessions: &rec, Served: &standInServed{Alive: true, Answered: 7}}
	standIns := &stepStandIns{rosterFrontKey: &in}
	measures := standInMeasures(judgeInput{StandIns: standIns})
	var b strings.Builder
	renderStandInsMarkdown(&b, standIns, measures)
	for _, want := range []string{"| session_list | the real listener's answer |", "Dispatch sees 6 sessions, 2 of them registered: the other 4 (2 with events in the copy, 2 made up)",
		"The run shows neither the message bus nor the listener with 6 sessions.", "read live through a Dispatch pod's GET /v1/registry/<id>: true", "| pass: 7 answers"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("the stand-ins section does not say %q:\n%s", want, b.String())
		}
	}
	rec.Added = 5
	if got := standInMeasures(judgeInput{StandIns: standIns}); len(got) != 1 || got[0].State != measureUnmeasured || !strings.Contains(got[0].Reason, "do not add up") {
		t.Errorf("a population that does not add up is judged %+v", got)
	}
	in.Sessions = nil
	if got := standInMeasures(judgeInput{StandIns: standIns}); len(got) != 1 || got[0].State != measureUnmeasured {
		t.Errorf("a session list with no population is judged %+v", got)
	}
}
