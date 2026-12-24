package main

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

var testerPrivateFields = []string{"tester private record", "tester-priv-cap", "notifications.team.tester-priv-topic"}

func testerPrivateRecord(target, principal string, projects []string, lastSeen int64) session.KnownSession {
	return session.KnownSession{
		SessionID: target, Title: testerPrivateFields[0], Capabilities: []string{testerPrivateFields[1]},
		Topics: []string{testerPrivateFields[2]}, LastSeen: lastSeen,
		Principal: principal, PrincipalRecorded: true, Scope: session.NewKnownScope(principal, projects),
	}
}

func putSnapshotRecord(t *testing.T, rig *privateRig, record session.KnownSession) {
	t.Helper()
	kv, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the known-session bucket: %v", err)
	}
	encoded, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kv.Put(record.SessionID, encoded); err != nil {
		t.Fatalf("write the record: %v", err)
	}
	testwait.Eventually(t, "the known-session copy to receive the snapshot", func() bool {
		got, found := rig.deps.known.Get(record.SessionID)
		return found && got.Title == record.Title && got.LastSeen == record.LastSeen &&
			got.ScopeRecorded() && slices.Equal(got.ScopeProjects(), record.ScopeProjects())
	})
}
