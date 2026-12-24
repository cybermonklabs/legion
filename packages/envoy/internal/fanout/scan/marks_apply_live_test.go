//go:build natslive

package scan_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A mark applies at its source P: the record stands with marked_at the source's stored time and
// its copy holds it, and the applied answer names, for each registered context, the mailbox
// sequence of its last copy below P, a context with several copies waiting among them, and the
// handled position its positions reader holds, 0 with none written.
func TestApplyMarkAnswersEachContextsPositions(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_positions", 0)
	c1, c2 := w.owned(t, sid, ctxN(1), 1), w.owned(t, sid, ctxN(2), 1)
	w.startMarked(t, w.marksConfig("fanout-a", marksOn()))
	for range 3 {
		w.directMail(t, sid)
	}
	last1 := w.awaitMailboxCopies(t, c1, 3)[2].Sequence
	last2 := w.awaitMailboxCopies(t, c2, 3)[2].Sequence
	id, p := w.mark(t, sid, 1, 1)
	answer := w.awaitAnswer(t, sid, id)
	want := []native.MarkAppliedContext{{Context: c1.Ctx, LastBelowP: last1}, {Context: c2.Ctx, LastBelowP: last2}}
	slices.SortFunc(want, func(a, b native.MarkAppliedContext) int {
		if a.Context < b.Context {
			return -1
		}
		return 1
	})
	if answer.Applied == nil || answer.Applied.P != p || !slices.Equal(answer.Applied.Contexts, want) {
		t.Fatalf("the mark at %d is answered %+v (applied %+v), want applied at %d with %+v", p, answer, answer.Applied, p, want)
	}
	rec := w.awaitRecord(t, sid, 1)
	if rec.Owner != nativeaccounts.RigOwner || rec.Source.Seq != p || !rec.MarkedAt.Equal(w.storedAt(t, p)) || rec.Ended != nil {
		t.Errorf("the record is %+v, want the owner's standing mark at %d marked at its source's stored time %s", rec, p, w.storedAt(t, p))
	}
	if c, ok := w.copyOf(t, sid); !ok || c.Record == nil || c.Record.N != 1 || c.Record.Version != rec.Version {
		t.Errorf("the copy is %+v (found %t), want the record's copy", c, ok)
	}
	_ = time.Second
}
