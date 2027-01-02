package session

import (
	"errors"
	"testing"
)

// A move whose session has no known-session record, because none was written or it was deleted
// or purged (an operator's reset, or the bucket's maximum age), is a first registration of the
// moved principal: there is no prior registration left to move. The controls refuse the move as
// before: a record of another principal under another key, and a record that does not decode.
func TestAMoveOfASessionWithNoKnownRecordIsAFirstRegistration(t *testing.T) {
	old := KnownSession{Principal: "service:legacy", KeyThumbprint: "old-key", Topics: []string{"a.b"}}
	for _, tc := range []struct {
		name    string
		prepare func(t *testing.T, known *KnownSessions, sessionID string)
		refused bool
	}{
		{"never recorded", func(*testing.T, *KnownSessions, string) {}, false},
		{"deleted", func(t *testing.T, known *KnownSessions, sessionID string) {
			recordThen(t, known, old, sessionID, func() error { return known.watch().KV().Delete(sessionID) })
		}, false},
		{"purged", func(t *testing.T, known *KnownSessions, sessionID string) {
			recordThen(t, known, old, sessionID, func() error { return known.watch().KV().Purge(sessionID) })
		}, false},
		{"control: another principal under another key", func(t *testing.T, known *KnownSessions, sessionID string) {
			other := KnownSession{Principal: "service:other", KeyThumbprint: "other-key", Topics: old.Topics}
			recordThen(t, known, other, sessionID, func() error { return nil })
		}, true},
		{"control: a record that does not decode", func(t *testing.T, known *KnownSessions, sessionID string) {
			if _, err := known.watch().KV().Put(sessionID, []byte("not a record")); err != nil {
				t.Fatal(err)
			}
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			known := openKnownOn(t, setupNATS(t).Conn, stillNow())
			const sessionID = "ses_move_record_gone"
			tc.prepare(t, known, sessionID)
			proof := RegistrationMove{PriorPrincipal: old.Principal, PriorKey: old.KeyThumbprint, SandboxUID: "destination"}
			destination := KnownSession{SessionID: sessionID, Principal: "person:ada@example.com", KeyThumbprint: "new-key", Topics: old.Topics}
			admission, err := known.AdmitRegistration(ctx, sessionID, destination.Principal, nil, nil, proof)
			if tc.refused {
				if !errors.Is(err, ErrRegistrationMoveMismatch) {
					t.Fatalf("the move was admitted (moving=%t, err %v); want ErrRegistrationMoveMismatch", admission.Moving(), err)
				}
				return
			}
			if err != nil || admission.Moving() {
				t.Fatalf("the moved principal's registration: moving=%t err=%v; want a first registration", admission.Moving(), err)
			}
			if err := known.RecordRegistrationWithin(ctx, admission, destination, nil); err != nil {
				t.Fatalf("record the moved principal: %v", err)
			}
			kv := known.watch().KV()
			head, err := kv.ReadFromLeader(ctx, sessionID)
			if err != nil {
				t.Fatal(err)
			}
			prior, err := known.priorOf(ctx, kv, sessionID, head)
			if err != nil {
				t.Fatal(err)
			}
			if !prior.record.PrincipalRecorded || prior.record.Principal != destination.Principal || prior.record.KeyThumbprint != destination.KeyThumbprint || prior.record.PendingMove != nil {
				t.Fatalf("the record after the registration is %+v; want the moved principal and key, with no pending move", prior.record)
			}
		})
	}
}

func recordThen(t *testing.T, known *KnownSessions, record KnownSession, sessionID string, then func() error) {
	t.Helper()
	record.SessionID = sessionID
	if err := register(t, known, record); err != nil {
		t.Fatal(err)
	}
	if err := then(); err != nil {
		t.Fatal(err)
	}
}
