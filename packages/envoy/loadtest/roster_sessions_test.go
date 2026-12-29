package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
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
