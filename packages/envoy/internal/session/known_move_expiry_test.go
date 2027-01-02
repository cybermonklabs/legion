package session

import (
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/kvchunk/kvchunktest"
)

// A move admitted again after its pending entry is written finishes over a write that changed
// only the record's expiry, as a first admission does, and still refuses one that changed more.
func TestAMoveFinishesOverAnExpiryOnlyWriteWhetherAdmittedOnceOrAgain(t *testing.T) {
	for _, layout := range []struct {
		name   string
		topics []string
	}{
		{"whole", []string{"notifications.team.one"}},
		{"chunked", kvchunktest.Topics("one", 400)},
	} {
		for _, tc := range []struct {
			name   string
			resume bool
			change string
		}{
			{"first_attempt_expiry", false, "expiry"},
			{"resumed_no_change", true, ""},
			{"resumed_non_expiry", true, "title"},
			{"resumed_expiry", true, "expiry"},
		} {
			t.Run(layout.name+"/"+tc.name, func(t *testing.T) {
				ctx := t.Context()
				known := openKnownOn(t, kvchunktest.SmallPayloadNATS(t), stillNow())
				old := KnownSession{SessionID: "ses_move_expiry", Principal: "service:legacy", KeyThumbprint: "old-key", Topics: layout.topics}
				if err := register(t, known, old); err != nil {
					t.Fatal(err)
				}
				destination := KnownSession{SessionID: old.SessionID, Principal: "person:ada@example.com", KeyThumbprint: "new-key", Topics: old.Topics}
				proof := RegistrationMove{PriorPrincipal: old.Principal, PriorKey: old.KeyThumbprint, SandboxUID: "destination"}
				admit := func() Admission {
					t.Helper()
					admission, err := known.AdmitRegistration(ctx, old.SessionID, destination.Principal, nil, nil, proof)
					if err != nil || !admission.Moving() {
						t.Fatalf("admit move: moving=%t err=%v", admission.Moving(), err)
					}
					return admission
				}
				admission := admit()
				if tc.resume {
					admission = admit()
				}
				read := func() knownHeld {
					t.Helper()
					kv := known.watch().KV()
					head, err := kv.ReadFromLeader(ctx, old.SessionID)
					if err != nil {
						t.Fatal(err)
					}
					prior, err := known.priorOf(ctx, kv, old.SessionID, head)
					if err != nil {
						t.Fatal(err)
					}
					if prior.layout.Chunked() != (layout.name == "chunked") {
						t.Fatalf("wrong layout: %+v", prior.layout)
					}
					return prior
				}
				before := read()
				if before.revision != admission.Revision() || before.record.PendingMove == nil || before.record.PrincipalRecorded {
					t.Fatalf("no pending move at admitted revision: %+v", before)
				}
				if tc.change != "" {
					if err := known.UpdateExpiry(ctx, old.SessionID, func(record *KnownSession, _ uint64) error {
						if tc.change == "title" {
							record.Title = "a newer non-expiry write"
						} else {
							record.Expiry = &KnownExpiry{StreamID: "test-stream", RegisteredAfter: 42}
						}
						return nil
					}); err != nil {
						t.Fatal(err)
					}
					changed := read()
					if changed.revision <= before.revision || changed.record.PendingMove == nil || *changed.record.PendingMove != *before.record.PendingMove {
						t.Fatalf("intervening update did not land with the pending move: %+v", changed)
					}
					if (changed.origin == before.origin) != (tc.change == "expiry") {
						t.Fatalf("unexpected origin after update: %d -> %d", before.origin, changed.origin)
					}
					if tc.change == "title" {
						err := known.RecordRegistrationWithin(ctx, admission, destination, nil)
						if !errors.Is(err, ErrRecordWrittenSince) {
							t.Fatalf("stale move accepted: %v", err)
						}
						if after := read(); after.revision != changed.revision {
							t.Fatalf("stale move changed revision: %+v", after)
						}
						return
					}
				}
				if err := known.RecordRegistrationWithin(ctx, admission, destination, nil); err != nil {
					t.Fatalf("move should finish, has admitted prior=%t: %v", admission.admitted.full, err)
				}
				after := read()
				if after.record.PendingMove != nil || !after.record.PrincipalRecorded || after.record.Principal != destination.Principal || after.record.KeyThumbprint != destination.KeyThumbprint {
					t.Fatalf("move did not finish: %+v", after.record)
				}
				if tc.change == "expiry" && (after.record.Expiry == nil || after.record.Expiry.RegisteredAfter != 42) {
					t.Fatalf("move dropped expiry: %+v", after.record.Expiry)
				}
			})
		}
	}
}
