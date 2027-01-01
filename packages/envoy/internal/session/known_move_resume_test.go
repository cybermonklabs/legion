package session

import (
	"testing"
)

// A resumed move admission, over a record that already holds the pending move, writes nothing:
// its revision is the first admission's, and it reports no clear tried.
func TestAResumedMoveAdmissionWritesNothing(t *testing.T) {
	ctx := t.Context()
	known := openKnownOn(t, setupNATS(t).Conn, stillNow())
	old := KnownSession{SessionID: "ses_move_resume", Principal: "service:legacy", KeyThumbprint: "old-key", Topics: []string{"a.b"}}
	if err := register(t, known, old); err != nil {
		t.Fatal(err)
	}
	proof := RegistrationMove{PriorPrincipal: old.Principal, PriorKey: old.KeyThumbprint, SandboxUID: "destination"}
	first, err := known.AdmitRegistration(ctx, old.SessionID, "person:ada@example.com", nil, nil, proof)
	if err != nil || !first.Moving() || !first.ClearTried() {
		t.Fatalf("first admission: moving=%t clearTried=%t err=%v", first.Moving(), first.ClearTried(), err)
	}
	if _, _, err := known.JudgeRegistration(ctx, old.SessionID, "person:ada@example.com", nil, proof); err != nil {
		t.Fatalf("judge the resumed move: %v", err)
	}
	resumed, err := known.AdmitRegistration(ctx, old.SessionID, "person:ada@example.com", nil, nil, proof)
	if err != nil || !resumed.Moving() {
		t.Fatalf("resumed admission: moving=%t err=%v", resumed.Moving(), err)
	}
	if resumed.Revision() != first.Revision() || resumed.ClearTried() {
		t.Fatalf("the resumed admission wrote: revision %d -> %d, clearTried %t", first.Revision(), resumed.Revision(), resumed.ClearTried())
	}
	head, err := known.watch().KV().ReadFromLeader(ctx, old.SessionID)
	if err != nil || head.Revision != first.Revision() {
		t.Fatalf("leader revision %d (err %v), want %d", head.Revision, err, first.Revision())
	}
}
