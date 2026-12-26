//go:build natslive

package markcheck

import (
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// replaySettles is how long a case reads after a takeover for what the new owner's replay of a
// stored end owes: its end reader reads the bucket again from its reset at once.
const replaySettles = 10 * time.Second

// ownerRetryAfter is how long the owner's stand-in waits for an answer before it marks again at the
// same N under a fresh publication id, as INFRA-9380's owner asks again: a mark stored while
// fan-out was stopped waits under the mark state's hold until a retry decides it.
const ownerRetryAfter = 20 * time.Second

// answerOrRetry waits up to ownerRetryAfter for the rig owner's answer to sid's mark under id, then
// marks again at n of binding and waits again, until an answer to any of the publication ids
// comes; it answers that answer and every id published.
func answerOrRetry(t *testing.T, r *Rig, sid, id string, binding, n uint64) (LaneAnswer, []string) {
	t.Helper()
	ids := []string{id}
	for until := time.Now().Add(ownerRetryAfter); ; time.Sleep(100 * time.Millisecond) {
		for _, a := range r.AnswersOf(t, nativeaccounts.RigOwner, sid) {
			if slices.Contains(ids, a.Echo.PublicationID) {
				return a, ids
			}
		}
		if time.Now().After(until) {
			if len(ids) > 3 {
				t.Fatalf("no answer to the marks %v of %s at N %d of binding %d", ids, sid, n, binding)
			}
			retry, _ := r.Mark(t, sid, binding, n)
			ids = append(ids, retry)
			until = time.Now().Add(ownerRetryAfter)
		}
	}
}

// targeted stores one daemon message to sid and waits until c's mailbox holds its copy.
func targeted(t *testing.T, r *Rig, what, sid string, c *fanouttest.HeadContext) uint64 {
	t.Helper()
	seq, err := r.Senders.Daemon(testnats.Context(t), sid, []byte(fmt.Sprintf(`{"test":%q}`, what)))
	if err != nil {
		t.Fatalf("store %s for %s: %v", what, sid, err)
	}
	testwait.Until(t, fmt.Sprintf("%s: %s/%s's mailbox to hold the copy of %d", what, c.SID, c.Ctx, seq), func() ([]string, bool) {
		items := r.Items(t, c)
		return items, slices.Contains(items, CopyOf(seq))
	})
	return seq
}

// requestedSince are the contexts of sid that fan-out requested the retirement of in a request
// stored after since.
func requestedSince(t *testing.T, r *Rig, sid string, since time.Time) []string {
	t.Helper()
	var out []string
	for _, msg := range r.Messages(t, bus.Stream, native.RetirementRequestSubject(uint64(native.FanoutPartition(sid, r.partitions)))) {
		if !msg.Time.After(since) {
			continue
		}
		req, err := listenerwire.DecodeCatchup[listenerwire.CatchupOwnerRetirementRequest](msg.Data)
		if err != nil {
			t.Fatalf("decode the retirement request at %d: %v", msg.Sequence, err)
		}
		if req.SessionID == sid {
			out = append(out, req.ContextID)
		}
	}
	return out
}

// marks-v-mail (5b): let the owner end a mark by (b) through end.<owner>.<sid> (not the operator's
// .op key); after the end first applies, let a context of the ended binding register; then let a
// newer mark of a new binding take the record, replay the end (b) after a takeover, and keep the
// late context without presence past fan-out's absence bound while the newer mark stands. With a
// second late context of the ended binding, let the owner end the newer mark by (a) and mark it
// again before that context's absence bound has passed, so that the end (b)'s entry goes. After
// three of that context's absence bounds pass with the newer mark still standing, send mail
// targeting that context and inspect its mailbox copy; end the newer mark by (a), send another
// message before absence retirement, then let the absence bound pass after the end. Then, with
// fan-out stopped, let the owner put an end (b) of a third marked session's binding, let that
// session return as a new binding that registers, runs and is marked, and start fan-out with its
// end reader held until the new mark is decided. Pass: the end (b) requests the retirement of the
// ended binding's contexts, which retire, no copy is deleted and the copies expire at their
// stream's age, the record keeps the end's scope and snapshot beside the newer mark, and the
// replay retires only the contexts in that snapshot, never the context registered after the end
// first applied and never the newer binding's, while that late context goes by absence once
// fan-out's absence bound has passed since the later of the end's application and its last
// presence, though the newer mark stands, and the second late context remains registered past
// three absence bounds because the end (b)'s entry has gone and a newer mark stands; that retained
// context receives the targeted mailbox copy and the copy sent after the newer mark ends but before
// absence retirement; it retires only once the later absence bound passes; and the third session's
// new mark takes the standing record and is answered applied, and the end (b), applied after it,
// leaves that record standing, retires the old binding's contexts and is answered ended.
//
// The newer binding's context registers before the end (b) first applies, so the end's snapshot
// holds it and the end and its replay each have it to leave alone. "No copy" covers fan-out's
// copy of the record too: it holds the ended record after the end (b), no tombstone.
func TestMarksVMail5b(t *testing.T) {
	t.Parallel()
	const sid, third = "ses_end_b_late", "ses_end_b_returned"
	r := StartRig(t, RigOptions{})
	ctx := testnats.Context(t)
	s := r.Settings
	a := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, a)
	b := r.StartFanout(t, 1, r.FanoutOptions("fanout-b"))

	ended := []*fanouttest.HeadContext{r.Context(sid, 1, 1), r.Context(sid, 2, 1)}
	for _, c := range ended {
		c.Register()
		r.AwaitItems(t, "the registration", c, native.MarkerRegistration)
	}
	stopPresence := keepPresent(t, r, sid)
	if answer := r.AwaitAnswer(t, sid, first(r.Mark(t, sid, 1, 1))); answer.Applied == nil {
		t.Fatalf("the mark of %s at binding 1 is answered %+v, want applied", sid, answer.MarkAnswer)
	}
	mailed := targeted(t, r, "a copy before the end (b)", sid, ended[0])
	type kept struct {
		c      *fanouttest.HeadContext
		seq    uint64
		stored time.Time
	}
	var copies []kept
	for _, c := range ended {
		for _, msg := range r.Copies(t, c) {
			copies = append(copies, kept{c: c, seq: msg.Sequence, stored: msg.Time})
		}
	}
	newer := r.Context(sid, 4, 2)
	newer.Register()
	r.AwaitItems(t, "the newer binding's registration", newer, native.MarkerRegistration)

	if _, err := r.Owner.End(ctx, sid, native.MarkEndCaseB, 1, 1); err != nil {
		t.Fatalf("the owner's end (b) of %s: %v", sid, err)
	}
	requireEnded(t, "the owner's end (b) through its end key", endAnswered(t, r, "the owner's end (b)", sid, endKey(t, sid, false), native.MarkEndCaseB, 1), native.MarkEndCaseB, 1)
	endB := endedAt(t, r, "the owner's end (b) through its end key", sid, native.MarkEndCaseB, 1)
	for _, c := range ended {
		answerRetirement(t, r, "the end (b)'s retirement of its binding's context", c)
	}
	requireNoRetirement(t, r, "the end (b) of binding 1", sid, newer.Ctx)
	for _, k := range copies {
		if !slices.ContainsFunc(r.Copies(t, k.c), func(m bus.SubjectMessage) bool { return m.Sequence == k.seq }) {
			t.Errorf("once the end (b) applied and its contexts retired, %s/%s's copy at %d of the source %d is gone; want no copy deleted", k.c.SID, k.c.Ctx, k.seq, mailed)
		}
	}
	if c, _, ok := r.MarkCopyOf(t, sid); !ok || c.Tombstone != nil || c.Record == nil || c.Record.Ended == nil || c.Record.Ended.Case != native.MarkEndCaseB {
		t.Errorf("once the end (b) applied, %s's copy in envoy_fanout is %+v (found %t); want the ended record's copy, no tombstone", sid, c, ok)
	}

	late := r.Context(sid, 3, 1)
	late.Register()
	r.AwaitItems(t, "the late context's registration", late, native.MarkerRegistration)
	if answer := r.AwaitAnswer(t, sid, first(r.Mark(t, sid, 2, 1))); answer.Applied == nil {
		t.Fatalf("the newer binding's mark of %s is answered %+v, want applied", sid, answer.MarkAnswer)
	}
	rec, ok := r.Record(t, sid)
	if !ok || rec.Ended != nil || rec.BindingGeneration != 2 || !slices.ContainsFunc(rec.PriorEnds, func(e native.MarkPriorEnd) bool {
		return e.Owner == nativeaccounts.RigOwner && e.BindingGeneration == 1 && e.Case == native.MarkEndCaseB && e.N == 1 && e.Snapshot == endB.Ended.Snapshot
	}) {
		t.Fatalf("beside the newer mark %s's record reads %+v (present %t); want binding 2 standing with the end (b) of binding 1 at N 1 and its snapshot %+v", sid, rec, ok, endB.Ended.Snapshot)
	}

	takenAt := time.Now()
	r.TakeOver(t, a, b, 0)
	testwait.Span(t, replaySettles, "the new owner's end reader reads the stored end (b) again from its reset, and a retirement its replay owes is requested, within this span")
	if got := requestedSince(t, r, sid, takenAt); slices.Contains(got, late.Ctx) || slices.Contains(got, newer.Ctx) {
		t.Errorf("the replay of the end (b) after the takeover requested the retirements %v; want none of the late context %s or the newer binding's %s", got, late.Ctx, newer.Ctx)
	}
	stopPresence()
	fanouttest.PutPresence(t, r.Ops, sid, "instance-a")
	lastPresence := time.Now()
	requireRetiredAtBound(t, r, "the late context of the ended binding beside the newer mark", late, laterOf(endB.Ended.At, lastPresence))
	requireStands(t, r, "while the late context goes by absence", sid, 1)

	secondLate := r.Context(sid, 5, 1)
	secondLate.Register()
	r.AwaitItems(t, "the second late context's registration", secondLate, native.MarkerRegistration)
	fanouttest.PutPresence(t, r.Ops, sid, "instance-a")
	secondPresence := time.Now()
	if _, err := r.Owner.End(ctx, sid, native.MarkEndCaseA, 2, 1); err != nil {
		t.Fatalf("the owner's end (a) of %s's newer mark: %v", sid, err)
	}
	endedAt(t, r, "the owner's end (a) of the newer mark", sid, native.MarkEndCaseA, 1)
	if answer := r.AwaitAnswer(t, sid, first(r.Mark(t, sid, 2, 2))); answer.Applied == nil {
		t.Fatalf("the mark of %s again at N 2 is answered %+v, want applied", sid, answer.MarkAnswer)
	}
	if since := time.Since(secondPresence); since >= s.AbsenceBound {
		t.Fatalf("the newer mark was ended and marked again %s after the second late context's last presence, not before its absence bound %s", since, s.AbsenceBound)
	}
	if rec, ok := r.Record(t, sid); !ok || rec.Ended != nil || rec.N != 2 || slices.ContainsFunc(rec.PriorEnds, func(e native.MarkPriorEnd) bool { return e.BindingGeneration == 1 && e.Case == native.MarkEndCaseB }) {
		t.Fatalf("once marked again %s's record reads %+v (present %t); want binding 2 standing at N 2 with the end (b) of binding 1's entry gone", sid, rec, ok)
	}
	testwait.Span(t, time.Until(secondPresence.Add(3*s.AbsenceBound+absenceSlack)), "the second late context stays without presence past three absence bounds while the newest mark stands")
	requireNoRetirement(t, r, "past three absence bounds while the newest mark stands", sid, secondLate.Ctx)
	if value, kept := r.Kept(t, secondLate); !kept {
		t.Errorf("the second late context, past three absence bounds while the newest mark stands, has the value %+v; want it kept registered", value)
	}
	targeted(t, r, "mail targeting the second late context while the newest mark stands", sid, secondLate)
	if _, err := r.Owner.End(ctx, sid, native.MarkEndCaseA, 2, 2); err != nil {
		t.Fatalf("the owner's end (a) of %s's newest mark: %v", sid, err)
	}
	newestEnd := endedAt(t, r, "the owner's end (a) of the newest mark", sid, native.MarkEndCaseA, 2)
	targeted(t, r, "mail sent after the newest mark ended, before absence retirement", sid, secondLate)
	requireRetiredAtBound(t, r, "the second late context once the newest mark ended", secondLate, laterOf(newestEnd.Ended.At, secondPresence))

	for _, k := range copies {
		due := k.stored.Add(s.CopyTTL)
		if wait := time.Until(due.Add(expirySlack)); wait > 0 {
			if time.Now().Before(due.Add(-expirySlack)) && !slices.ContainsFunc(r.Copies(t, k.c), func(m bus.SubjectMessage) bool { return m.Sequence == k.seq }) {
				t.Errorf("%s/%s's copy at %d, stored at %s, is gone before the stream's age %s", k.c.SID, k.c.Ctx, k.seq, k.stored.Format(time.RFC3339Nano), s.CopyTTL)
			}
			testwait.Span(t, wait, "the copies the end (b) kept reach the stream's age")
		}
		if slices.ContainsFunc(r.Copies(t, k.c), func(m bus.SubjectMessage) bool { return m.Sequence == k.seq }) {
			t.Errorf("%s/%s's copy at %d, stored at %s, is still held past the stream's age %s", k.c.SID, k.c.Ctx, k.seq, k.stored.Format(time.RFC3339Nano), s.CopyTTL)
		}
	}

	older := r.Context(third, 1, 1)
	older.Register()
	r.AwaitItems(t, "the registration", older, native.MarkerRegistration)
	if answer := r.AwaitAnswer(t, third, first(r.Mark(t, third, 1, 1))); answer.Applied == nil {
		t.Fatalf("the mark of %s at binding 1 is answered %+v, want applied", third, answer.MarkAnswer)
	}
	a.Stop(t)
	b.Stop(t)
	if _, err := r.Owner.End(ctx, third, native.MarkEndCaseB, 1, 1); err != nil {
		t.Fatalf("the owner's end (b) of %s's binding 1 while fan-out is stopped: %v", third, err)
	}
	returned := r.Context(third, 2, 2)
	returned.Register()
	newID, _ := r.Mark(t, third, 2, 1)
	decided, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	held := r.HookedFanoutOptions("fanout-c", CopyHooks{Ends: store.EndReaderHooks{BeforePull: func(uint32) {
		select {
		case <-decided:
		case <-release:
		}
	}}})
	c := r.StartFanout(t, 0, held)
	r.AwaitMarksOn(t, c)
	answer, _ := answerOrRetry(t, r, third, newID, 2, 1)
	close(decided)
	releaseOnce.Do(func() { close(release) })
	if answer.Applied == nil {
		t.Fatalf("the returned binding's mark of %s over the older binding's standing record is answered %+v, want applied", third, answer.MarkAnswer)
	}
	requireEnded(t, "the older binding's end (b) applied after the take", endAnswered(t, r, "the older end (b)", third, endKey(t, third, false), native.MarkEndCaseB, 1), native.MarkEndCaseB, 1)
	if rec, ok := r.Record(t, third); !ok || rec.Ended != nil || rec.BindingGeneration != 2 {
		t.Errorf("once the older binding's end (b) applied, %s's record reads %+v (present %t); want the returned binding's mark standing", third, rec, ok)
	}
	answerRetirement(t, r, "the older binding's end (b) beside the take", older)
	if value, kept := r.Kept(t, returned); !kept {
		t.Errorf("the returned binding's context has the value %+v once the older end (b) applied, want it kept registered", value)
	}
}
