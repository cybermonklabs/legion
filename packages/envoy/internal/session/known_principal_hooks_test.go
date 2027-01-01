//go:build testhooks

package session

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAClearOfAnExpiredRecordsPrincipalKeepsItsRegistrationKeyForTheNextAdmission(t *testing.T) {
	t.Parallel()
	const (
		earlier, later = "ada@example.com", "grace@example.com"
		key, hash      = "the-earlier-registrations-key", "the-earlier-registrations-proof-hash"
	)
	for _, row := range []struct {
		name string
		age  time.Duration
	}{
		{"a record past the retention", KnownSessionRetention + time.Hour},
		{"control: a record inside the retention", time.Hour},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			clock := time.Now()
			known := openKnown(t, func() time.Time { return clock })
			ctx := testwait.Context(t)
			const sessionID = "ses_cleared_key"
			value, err := json.Marshal(KnownSession{SessionID: sessionID, Title: "the earlier registration's", Topics: []string{"notifications.team.earlier"},
				LastSeen: clock.Add(-row.age).UnixMilli(), Principal: earlier, PrincipalRecorded: true, Scope: NewKnownScope(earlier, TokenProjects{Named: []string{"PUB"}}),
				KeyThumbprint: key, ProofHash: hash})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := known.watch().KV().Put(sessionID, value); err != nil {
				t.Fatalf("write the earlier registration's record: %v", err)
			}
			admission, err := known.AdmitRegistration(ctx, sessionID, later, nil, nil)
			if err != nil || !admission.ClearTried() {
				t.Fatalf("admit the registration as %s: %v (clear tried %t); the row needs the earlier principal cleared", later, err, admission.ClearTried())
			}
			known.SetRegistrationWriteFault(func(context.Context, string, []byte) error { return errWriteRefused })
			registered := KnownSession{SessionID: sessionID, Title: "the later registration's", Principal: later, KeyThumbprint: key, Scope: NewKnownScope(later, TokenProjects{Named: []string{"PUB"}})}
			if err := known.RecordRegistrationWithin(ctx, admission, registered, nil); err == nil {
				t.Fatal("the later registration's record write landed; the row needs it to fail")
			}
			known.SetRegistrationWriteFault(nil)
			next, err := known.AdmitRegistration(ctx, sessionID, later, nil, nil)
			if err != nil {
				t.Fatalf("admit the next registration: %v", err)
			}
			if gotKey, gotHash, issued, _ := next.RegistrationKey("another-key", "", false); issued || gotKey != key || gotHash != hash {
				t.Errorf("a registration presenting another key and no proof gets key %q, hash %q and a fresh proof %t; want the stored %q and %q and no proof", gotKey, gotHash, issued, key, hash)
			}
			if stored := storedRecord(t, known, sessionID); stored.KeyThumbprint != key || stored.ProofHash != hash || stored.LastSeen != clock.Add(-row.age).UnixMilli() {
				t.Errorf("the cleared record stores key %q, hash %q and last_seen %d; want the earlier registration's %q, %q and %d",
					stored.KeyThumbprint, stored.ProofHash, stored.LastSeen, key, hash, clock.Add(-row.age).UnixMilli())
			}
		})
	}
}

func TestARegistrationLandsThoughEachWriteAboutAReturnComesBeforeItsOwn(t *testing.T) {
	t.Parallel()
	const sessionID, principal, stay = "ses_back_while_it_registers", "ada@example.com", 2
	known := openKnown(t, stillNow())
	ctx := testwait.Context(t)
	record := KnownSession{SessionID: sessionID, Topics: []string{"notifications.team.one"}, Principal: principal, Scope: NewKnownScope(principal, TokenProjects{Named: []string{"PUB"}})}
	if err := register(t, known, record); err != nil {
		t.Fatal(err)
	}
	admission, err := known.AdmitRegistration(ctx, sessionID, principal, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	writes := []func(*KnownSession){
		func(held *KnownSession) { held.Return(stay, "stream-a", 57, record.Topics) },
		func(held *KnownSession) { held.Returned.Ready = true },
		func(held *KnownSession) { held.Returned.Letter = &bus.NoticeIdentity{EventID: "letter"} },
		func(held *KnownSession) { held.Returned.Told = true },
	}
	known.SetRegistrationWriteFault(func(ctx context.Context, _ string, _ []byte) error {
		if len(writes) == 0 {
			return nil
		}
		change := writes[0]
		writes = writes[1:]
		return known.UpdateExpiry(ctx, sessionID, func(held *KnownSession, _ uint64) error {
			change(held)
			return nil
		})
	})
	record.Title = "registered while it came back"
	if err := known.RecordRegistrationWithin(ctx, admission, record, nil); err != nil {
		t.Fatalf("the registration answered %v with %d writes about the return still to come, want it to land behind them all", err, len(writes))
	}
	stored := storedRecord(t, known, sessionID)
	if done := stored.Returned; stored.Title != record.Title || done == nil || done.Stay != stay || !done.Ready || !done.Told || done.Letter == nil {
		t.Fatalf("the record holds the title %q and the return %+v, want the registration's title and all that was written about the return", stored.Title, done)
	}
}
