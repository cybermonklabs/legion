package session

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/kvchunk/kvchunktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The reviewer's item 4 at #12513's 5018ff4c: a keyed record (its key thumbprint and proof hash, a
// recorded principal and scope) whose chunk is deleted, then an interest write over it, then the next
// admission of the same principal presenting another key and no proof. The run reports whether that
// key is issued a fresh proof, and what the record a fresh store reads holds: key, hash and whether
// its principal is recorded (the handover gate refuses a record whose principal is unrecorded).
// Control: the same over the record whole, where the interest write only removes a topic and the
// stored key stands.
func TestTesterObserveAnInterestWriteOverADamagedKeyedRecord(t *testing.T) {
	t.Parallel()
	const (
		sessionID      = "ses_tester_damaged_key"
		principal      = "ada@example.com"
		key, hash      = "the-keyed-records-key", "the-keyed-records-proof-hash"
		left, removedT = "notifications.team.tester-left", "notifications.team.tester-removed"
	)
	topics := append(kvchunktest.Topics("keyed", 400), left)
	for _, damaged := range []bool{true, false} {
		name := "a_chunk_of_the_keyed_record_deleted"
		if !damaged {
			name = "control_the_keyed_record_whole"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			conn := kvchunktest.SmallPayloadNATS(t)
			known := openKnownOn(t, conn, stillNow())
			if err := testerSeedOnMain(ctx, known, KnownSession{SessionID: sessionID, Title: "the keyed record's", Capabilities: []string{"aside"},
				Topics: append(slices.Clone(topics), removedT), Principal: principal, PrincipalRecorded: true,
				Scope: NewKnownScope(principal, []string{"PUB"}), KeyThumbprint: key, ProofHash: hash}); err != nil {
				t.Fatalf("seed the keyed record: %v", err)
			}
			before, found := openKnownOn(t, conn, stillNow()).Get(sessionID)
			if !found || before.KeyThumbprint != key || before.ProofHash != hash {
				t.Fatalf("setup: a fresh store reads the seeded record found %t key %q hash %q", found, before.KeyThumbprint, before.ProofHash)
			}
			kv := rawKnown(t, conn)
			if damaged {
				chunks := kvchunktest.LiveChunkKeys(t, kv)
				if len(chunks) < 2 {
					t.Fatalf("setup: the keyed record is in chunks %v", chunks)
				}
				if err := kv.Delete(chunks[len(chunks)/2]); err != nil {
					t.Fatalf("delete a chunk: %v", err)
				}
			}
			if err := known.RecordWithin(ctx, KnownSession{SessionID: sessionID, Topics: topics}, nil); err != nil {
				t.Fatalf("the interest write: %v", err)
			}
			after, found := openKnownOn(t, conn, stillNow()).Get(sessionID)
			t.Logf("OBSERVE %s: a fresh store reads found %t title %q key %q hash %q principal %q recorded %t scope recorded %t, %d topics",
				name, found, after.Title, after.KeyThumbprint, after.ProofHash, after.Principal, after.PrincipalRecorded, after.ScopeRecorded(), len(after.Topics))
			next, err := known.AdmitRegistration(ctx, sessionID, principal, nil, nil)
			if err != nil {
				t.Fatalf("admit the next registration: %v", err)
			}
			gotKey, gotHash, issued := next.RegistrationKey("another-key", "", false)
			t.Logf("OBSERVE %s: another key with no proof gets key %q hash %q fresh proof %t", name, gotKey, gotHash, issued)
			if !damaged && (issued || gotKey != key || gotHash != hash) {
				t.Errorf("control: over the whole record another key with no proof gets key %q, hash %q and a fresh proof %t; want the stored %q and %q and no proof", gotKey, gotHash, issued, key, hash)
			}
		})
	}
}

// testerSeedOnMain writes a record through main's own registration write, which has no seedRecord.
func testerSeedOnMain(ctx context.Context, known *KnownSessions, record KnownSession) error {
	admission, err := known.AdmitRegistration(ctx, record.SessionID, record.Principal, nil, nil)
	if err != nil {
		return err
	}
	return known.RecordRegistrationWithin(ctx, admission, record, nil)
}
