package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvchunk/kvchunktest"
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

type unansweredReads struct {
	nats.KeyValue
	base       bus.KeyValue
	unanswered func(key string) bool
}

func (r *unansweredReads) NewestFromLeader(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	if r.unanswered(key) {
		return nil, nats.ErrTimeout
	}
	return r.base.NewestFromLeader(ctx, key)
}

// The head of a record says alone whether its session moves and to which Sandbox, so everyone but that
// Sandbox is refused for good, also while a chunk of the record gets no answer. Only the destination
// waits for the whole record. Where the head gets no answer either, this listener's copy of it says
// nothing of who moves now.
func TestAnOpenMoveIsRefusedByItsHeadWhereAChunkGetsNoAnswer(t *testing.T) {
	t.Parallel()
	const person = "person:ada@example.com"
	old := KnownSession{SessionID: "ses_move_unread", Principal: "service:legacy", KeyThumbprint: "old-key", Topics: kvchunktest.Topics("one", 400)}
	destination := RegistrationMove{PriorPrincipal: old.Principal, PriorKey: old.KeyThumbprint, SandboxUID: "destination"}
	another := destination
	another.SandboxUID = "another"
	everyKey := func(string) bool { return true }
	for _, tc := range []struct {
		name       string
		principal  string
		moves      []RegistrationMove
		unanswered func(key string) bool
		want       error
	}{
		{"another Sandbox of the person", person, []RegistrationMove{another}, kvchunk.IsChunkKey, ErrRegistrationMoveMismatch},
		{"the earlier owner", old.Principal, nil, kvchunk.IsChunkKey, ErrRegistrationMoveMismatch},
		{"the destination", person, []RegistrationMove{destination}, kvchunk.IsChunkKey, ErrPrincipalUnrecorded},
		{"another Sandbox, whose head read gets no answer", person, []RegistrationMove{another}, everyKey, ErrPrincipalUnrecorded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			known := openKnownOn(t, kvchunktest.SmallPayloadNATS(t), stillNow())
			if err := register(t, known, old); err != nil {
				t.Fatal(err)
			}
			if _, err := known.AdmitRegistration(ctx, old.SessionID, person, nil, nil, destination); err != nil {
				t.Fatalf("open the move: %v", err)
			}
			base := known.watch().KV()
			if len(kvchunktest.LiveChunkKeys(t, base.Legacy())) == 0 {
				t.Fatal("the record is not chunked")
			}
			reads := &unansweredReads{KeyValue: base.Legacy(), base: base, unanswered: func(string) bool { return false }}
			useKnownKV(t, known, reads)
			if copied, found := known.Get(old.SessionID); !found || copied.PendingMove == nil {
				t.Fatalf("the listener's copy is %+v (found %t), want the open move", copied, found)
			}
			reads.unanswered = tc.unanswered
			if _, _, err := known.JudgeRegistration(ctx, old.SessionID, tc.principal, nil, tc.moves...); !errors.Is(err, tc.want) {
				t.Fatalf("the registration is judged %v, want %v", err, tc.want)
			}
		})
	}
}
