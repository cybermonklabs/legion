package session

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/kvchunk/kvchunktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The reviewer's item 4 at #12513's 5018ff4c, decided in ea208ec1: a keyed record (its key thumbprint
// and proof hash, a recorded principal and scope) whose chunk is deleted, then an interest write over
// it, which rewrites it from the entry, then the next admission of the same principal presenting
// another key and no proof. The rewrite must keep the head's key, proof hash and principal, and the
// other key must get the stored key and hash and no proof. Control: the same over the record whole,
// where the interest write only removes a topic.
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
			if err := seedRecord(ctx, known, KnownSession{SessionID: sessionID, Title: "the keyed record's", Capabilities: []string{"aside"},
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
			entry := SessionEntry{Title: "the entry's", Capabilities: []string{"steer"}, UpdatedAt: 1, CredentialAt: 1, Projects: []string{"ACME", "PUB"}, AdmissionToken: "the-entrys-admission"}
			if err := known.RecordWithin(ctx, KnownSession{SessionID: sessionID, Topics: topics}, entry, nil); err != nil {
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
			if issued || gotKey != key || gotHash != hash {
				t.Errorf("%s: another key with no proof gets key %q, hash %q and a fresh proof %t; want the stored %q and %q and no proof", name, gotKey, gotHash, issued, key, hash)
			}
			if damaged && (!found || after.KeyThumbprint != key || after.ProofHash != hash || !after.PrincipalRecorded || after.Principal != principal) {
				t.Errorf("after the interest write over the damaged record a fresh store reads found %t key %q hash %q principal %q recorded %t; want the head's key, hash and principal kept", found, after.KeyThumbprint, after.ProofHash, after.Principal, after.PrincipalRecorded)
			}
			if damaged {
				leader, leaderFound, err := known.Read(ctx, sessionID)
				if err != nil || !leaderFound {
					t.Fatalf("read the rewritten record from the leader: found %t, %v", leaderFound, err)
				}
				scope := leader.Scope
				t.Logf("OBSERVE %s: the leader's rewritten record holds scope %+v, title %q, capabilities %v; the fresh store's copy holds scope %+v", name, scope, leader.Title, leader.Capabilities, after.Scope)
				if scope == nil || scope.principal != principal || !slices.Equal(scope.projects, entry.Projects) || scope.registration != entry.AdmissionToken ||
					leader.Title != entry.Title || !slices.Equal(leader.Capabilities, entry.Capabilities) {
					t.Errorf("the rewritten record holds scope %+v, title %q, capabilities %v; want the entry's projects %v and admission %q under the head's principal %q, and the entry's title %q and capabilities %v",
						scope, leader.Title, leader.Capabilities, entry.Projects, entry.AdmissionToken, principal, entry.Title, entry.Capabilities)
				}
			}
		})
	}
}
