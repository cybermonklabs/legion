package rolescenarios

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func zzAnswerKey(t *testing.T, a *agent) string {
	t.Helper()
	key, err := native.RolesKey(owner, a.by.identity)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func zzAnswerRecord(t *testing.T, r *rig, key string) *nats.RawStreamMsg {
	t.Helper()
	return r.lastOn(linksStore, "$KV."+bus.RoleSuccessionBucket+"."+key)
}

func zzWriteAnswer(t *testing.T, r *rig, key string, value []byte, copies int) {
	t.Helper()
	for range copies {
		rolestoretest.Put(t, r.admin, bus.RoleSuccessionBucket, key, value)
	}
}

func zzPasses(t *testing.T, r *rig) []error {
	t.Helper()
	var failed []error
	for _, p := range r.replicas {
		if err := p.engine.Pass(testwait.Context(t)); err != nil {
			failed = append(failed, err)
		}
	}
	return failed
}

func TestZZRealStoresDriveDamagedAnswerDrainage(t *testing.T) {
	for _, state := range []string{"standing", "matching-end", "foreign-end", "known-absence", "unknown"} {
		t.Run(state, func(t *testing.T) {
			r := newRig(t)
			a := r.holder("ses_real_answer", "reviewer")
			r.suspends(a)
			r.pass()
			a.ownerHears("before damage", nothingWaits)
			key := zzAnswerKey(t, a)
			zzWriteAnswer(t, r, key, []byte("{}"), 3)
			switch state {
			case "matching-end":
				r.resumes(a)
			case "foreign-end":
				r.endsMark(a, strings.Repeat("f", 32))
			case "known-absence":
				r.lose(marksStore)
				r.marks.Complete(owner)
			case "unknown":
				r.lose(marksStore)
			}
			before := r.clock.Now()
			failed := zzPasses(t, r)
			left := zzAnswerRecord(t, r, key)
			switch state {
			case "standing":
				if left == nil {
					t.Fatal("the real answer vanished beside a standing mark")
				}
				answer, err := native.DecodeAnswer(left.Data)
				if err != nil || answer.ID != a.mark || answer.State != mailWaits || answer.Since.Before(before.Truncate(time.Millisecond)) {
					t.Fatalf("replacement on the real store = %+v (%v), passes %v", answer, err, failed)
				}
			case "unknown":
				if left == nil || !bytes.Equal(left.Data, []byte("{}")) || len(failed) == 0 {
					t.Fatalf("an unknown mark left %+v, passes %v", left, failed)
				}
			default:
				if left != nil {
					t.Fatalf("conditional drainage left %s at revision %d after %s, passes %v", left.Data, left.Sequence, state, failed)
				}
			}
			t.Logf("real-store drainage %s: %d incomplete passes; key present %v", state, len(failed), left != nil)
		})
	}
}

func TestZZRealStoresRecoverAnswerIdentityAndTime(t *testing.T) {
	r := newRig(t)
	a, sender := r.holder("ses_recover_answer", "reviewer"), r.agent("ses_recover_sender").by
	r.suspends(a)
	r.pass()
	r.send(sender, a.role, "kept-time", "kept-time")
	original, _ := a.told()
	if original == nil || original.State != mailWaits {
		t.Fatalf("the owner did not hear the real message: %+v", original)
	}
	key := zzAnswerKey(t, a)
	zzWriteAnswer(t, r, key, []byte("{}"), 1)
	r.clock.Pass(2 * time.Minute)
	zzPasses(t, r)
	recovered := zzAnswerRecord(t, r, key)
	if recovered == nil {
		t.Fatal("last-good recovery deleted the answer")
	}
	answer, err := native.DecodeAnswer(recovered.Data)
	if err != nil || answer.ID != original.ID || answer.State != mailWaits || !answer.Since.Equal(original.Since) {
		t.Fatalf("recovered answer %+v (%v), want original %+v", answer, err, original)
	}
	r.resumes(a)
	a.beat()
	if handled := a.handles(); len(handled) != 1 || !strings.Contains(handled[0], "kept-time") {
		t.Fatalf("the holder handled %q", handled)
	}
	zzPasses(t, r)
	if left := zzAnswerRecord(t, r, key); left != nil {
		t.Fatalf("matching end did not drain recovered answer: %s", left.Data)
	}
	t.Logf("recovered real answer %s retained its first wait %s", original.ID, original.Since)
}

func TestZZRealStoresWakeAnUnknownFormUnderItsOwnID(t *testing.T) {
	r := newRig(t)
	a, sender := r.holder("ses_later_answer", "reviewer"), r.agent("ses_later_sender").by
	r.suspends(a)
	r.pass()
	key := zzAnswerKey(t, a)
	later := []byte(fmt.Sprintf(`{"id":%q,"state":{"kind":"later"}}`, a.mark))
	zzWriteAnswer(t, r, key, later, 1)
	r.lose(marksStore)
	r.marks.Complete(owner)
	r.send(sender, a.role, "late-mail", "late-mail")
	stored := a.lastMail()
	if stored == nil {
		t.Fatal("the role's accepted message is absent")
	}
	r.clock.Pass(time.Minute)
	zzPasses(t, r)
	left := zzAnswerRecord(t, r, key)
	if left == nil {
		t.Fatal("an identified later form lost its real answer")
	}
	answer, err := native.DecodeAnswer(left.Data)
	if err != nil || answer.ID != a.mark || answer.State != mailWaits || !answer.Since.Equal(stored.Time.UTC().Truncate(time.Millisecond)) {
		t.Fatalf("late-form wake %+v (%v), want id %s since stored %s", answer, err, a.mark, stored.Time)
	}
	r.endsMark(a, strings.Repeat("e", 32))
	zzPasses(t, r)
	if kept := zzAnswerRecord(t, r, key); kept == nil {
		t.Fatal("a foreign end removed the retained wake")
	}
	r.endsMark(a, a.mark)
	zzPasses(t, r)
	if kept := zzAnswerRecord(t, r, key); kept != nil {
		t.Fatalf("the exact end left %s", kept.Data)
	}
	t.Logf("real-store later form kept id %s through wake and foreign end", a.mark)
}
