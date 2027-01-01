package session

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/kvchunk"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvchunk/kvchunktest"
)

func TestAMoveLeavesARecordItCannotFenceAsItWas(t *testing.T) {
	t.Parallel()
	old := KnownSession{SessionID: "ses_move_refused", Principal: "service:legacy", KeyThumbprint: "old-key", Topics: kvchunktest.Topics("one", 400)}
	for _, tc := range []struct {
		name  string
		plant func(t *testing.T, known *KnownSessions)
		want  error
	}{
		{"the record names another session", func(t *testing.T, known *KnownSessions) {
			record := old
			record.SessionID, record.Topics = "ses_move_other", []string{"a.b"}
			record.LastSeen = known.now().UnixMilli()
			record.markRegistration()
			value, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := known.watch().KV().Put(old.SessionID, value); err != nil {
				t.Fatal(err)
			}
		}, ErrRegistrationMoveMismatch},
		{"a chunk of the record is gone", func(t *testing.T, known *KnownSessions) {
			if err := register(t, known, old); err != nil {
				t.Fatal(err)
			}
			kv := known.watch().KV().Legacy()
			chunks := kvchunktest.LiveChunkKeys(t, kv)
			if len(chunks) == 0 {
				t.Fatal("the record is not chunked")
			}
			if err := kv.Delete(chunks[0]); err != nil {
				t.Fatal(err)
			}
		}, kvchunk.ErrDamaged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			known := openKnownOn(t, kvchunktest.SmallPayloadNATS(t), stillNow())
			tc.plant(t, known)
			before, err := known.watch().KV().ReadFromLeader(ctx, old.SessionID)
			if err != nil {
				t.Fatal(err)
			}
			proof := RegistrationMove{PriorPrincipal: old.Principal, PriorKey: old.KeyThumbprint, SandboxUID: "destination"}
			admission, err := known.AdmitRegistration(ctx, old.SessionID, "person:ada@example.com", nil, nil, proof)
			if !errors.Is(err, tc.want) || admission.Moving() {
				t.Fatalf("the move: moving=%t err=%v; want %v", admission.Moving(), err, tc.want)
			}
			after, err := known.watch().KV().ReadFromLeader(ctx, old.SessionID)
			if err != nil {
				t.Fatal(err)
			}
			if after.Revision != before.Revision || !bytes.Equal(after.Value, before.Value) {
				t.Fatalf("the refused move wrote revision %d over %d: %s", after.Revision, before.Revision, after.Value)
			}
		})
	}
}
