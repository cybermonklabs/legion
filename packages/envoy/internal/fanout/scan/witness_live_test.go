//go:build natslive

package scan_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A partition owner that gets the result for a confirmed registration from the resolver's third
// row writes that pair as the registration's witness before it acts on it: a witness record, the
// head key's value with the witness added and nothing else changed, conditional on the revision it
// read. Context 1 registers following alpha and replica A applies it. Its head is then written
// again, the same registration whose birth pair names a stream identity ENVOY_NOTIFICATIONS' chain
// does not hold, so the resolver finds the registration's own record (row 3). A writes the pair of
// that record into the head key as the witness, keeps the birth pair and the follows, and copies an
// alpha source to the context.
func TestAThirdRowPairOfAConfirmedRegistrationIsWrittenAsItsWitness(t *testing.T) {
	t.Parallel()
	const partition = 1
	const alpha = "notifications.team.alpha"
	w := startWorld(t, 2, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_witness", partition)
	first := w.heads.Context(sid, native.ProjectScopePerson, false, contextProjects(t, ctxN(1))...)
	cut := first.Register(alpha)
	a := w.startArm(t, 0, w.config("replica-a"))
	w.awaitOwned(t, a.Arm, "replica A to own both partitions")
	w.awaitMarker(t, sid, ctxN(1))

	head := first.Head()
	foreignStream, err := native.RegistrationStream(id.New())
	if err != nil {
		t.Fatal(err)
	}
	foreign := native.ContextRetirementPair{Seq: cut, Stream: foreignStream}
	head.Registration.ContextRetirementPair = &foreign
	first.Write(head)
	witnessed := testwait.Until(t, "the witness record of context 1's registration", func() (listenerwire.CatchupContextHead, bool) {
		value := w.headValue(t, sid, ctxN(1))
		return value, value.Registration.Witness != nil
	})
	ownStream, err := native.RegistrationStream(w.notifications)
	if err != nil {
		t.Fatal(err)
	}
	want := native.ContextRetirementPair{Seq: cut, Stream: ownStream}
	if got := witnessed.Registration.Witness.ContextRetirementPair; got != want {
		t.Fatalf("the witness names the pair %+v, want the registration's own record %+v", got, want)
	}
	if got := witnessed.Registration.ContextRetirementPair; got == nil || *got != foreign {
		t.Fatalf("the witness record holds the birth pair %+v, want %+v unchanged", got, foreign)
	}
	if witnessed.Registration.ID != head.Registration.ID || len(witnessed.Follows) != len(head.Follows) {
		t.Fatalf("the witness record names the registration %s following %v, want %s following %v", witnessed.Registration.ID, witnessed.Follows, head.Registration.ID, head.Follows)
	}
	s := w.topic(t, alpha)
	w.awaitCopies(t, "after the witness record", sid, ctxN(1), s)
}

func (w *world) headValue(t *testing.T, sid, n string) listenerwire.CatchupContextHead {
	t.Helper()
	ctx := testnats.Context(t)
	kv, err := w.ops.JetStream(store.ContextRecordsStream).KeyValue(ctx, native.ContextRecordsBucket)
	if err != nil {
		t.Fatalf("open %s: %v", native.ContextRecordsBucket, err)
	}
	key, err := native.ContextHeadKey(sid, contextOf(t, sid, n))
	if err != nil {
		t.Fatal(err)
	}
	entry, err := kv.Get(ctx, key)
	if err != nil {
		t.Fatalf("read the head key %s: %v", key, err)
	}
	head, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](entry.Value())
	if err != nil {
		t.Fatalf("decode the head key %s: %v", key, err)
	}
	return head
}
