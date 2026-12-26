//go:build natslive

package markcheck

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// fullMarksLimit is envoy_session_marks' test byte limit in case (9): room for the bucket's own
// keys and some tens of records, so that marking sessions one by one fills it.
const fullMarksLimit = 16 << 10

// fullMarkSessions caps how many sessions case (9) marks before one is refused.
const fullMarkSessions = 64

// refusedSettles is how long a case reads that a refused write left a record as it was: fan-out
// decides a refusal within a pass and retries nothing in that span.
const refusedSettles = 3 * time.Second

// awaitOwns waits until f runs every partition of the rig.
func awaitOwns(t *testing.T, r *Rig, f *Fanout) {
	t.Helper()
	want := make([]uint32, r.partitions)
	for p := range want {
		want[p] = uint32(p)
	}
	testwait.Until(t, f.Holder+" to run every partition", func() ([]uint32, bool) {
		owned := f.Owned()
		return owned, slices.Equal(owned, want)
	})
}

// endsDelivered is the stream sequence of the last delivery of partition's end durable, the end
// reader's, 0 where it cannot be read.
func endsDelivered(t *testing.T, r *Rig, partition uint32) uint64 {
	t.Helper()
	ends := "KV_" + native.EndsBucket
	consumer, err := r.Ops.JetStream(ends).Consumer(testnats.Context(t), ends, scan.EndReaderConsumerConfig(partition).Durable)
	if err != nil {
		return 0
	}
	info, err := consumer.Info(testnats.Context(t))
	if err != nil {
		return 0
	}
	return info.Delivered.Stream
}

// copying stores one more message for m and waits until each of its contexts holds its copy.
func copying(t *testing.T, r *Rig, m *mailed, n *int) {
	t.Helper()
	*n++
	m.mail(t, r, "copy "+strconv.Itoa(*n))
}

// marks-v-mail (9): give envoy_session_marks a test byte limit with discard new, and mark sessions
// through fan-out, while copies for other sessions of the same partition are stored, until a mark
// is refused. Take the partition over while the bucket is full. End a third marked session by (c),
// and keep storing copies for other sessions. Stop fan-out, let an operator put, by
// compare-and-set, the end of one standing mark and let the owner of another resume its agent, and
// start fan-out. Once fan-out's writes of those ends have been refused, let the owner that resumed
// suspend again, so its new mark takes the standing record, and restart fan-out once before that
// mark is refused and once after. Then let an operator raise the bucket's limit through the stores'
// route, and restart fan-out. Read fan-out's standing marks while the ended records are still
// stored. Pass: the refused mark is answered refused: full on the owner's lane, the partition goes
// on copying for the other sessions, the takeover finishes within 15 seconds, each mark stands
// until its end takes effect, after the restart neither refused mark stands and the record that
// the second suspend's mark met holds no field of that refused mark, the end (c) that the full
// bucket refused is retried and lands once the limit is raised, the second suspend's mark is
// answered refused, each refused end takes effect after the raise and its writer learns that it
// did, also where fan-out restarted before and after the second suspend's mark was refused, and
// fan-out's standing marks count the standing marks stored with the oldest's marked_at.
func TestMarksVMail9(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{MarksMaxBytes: fullMarksLimit})
	ctx := testnats.Context(t)
	a := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, a)
	puts := a.Proxy.RecordPublishes("$KV." + native.MarksBucket + "." + native.MarkRecordKeyPrefix)
	b := r.StartFanout(t, 1, r.FanoutOptions("fanout-b"))

	mail := &mailed{sid: "ses_full_mail", send: func(ctx context.Context, data []byte) (uint64, error) {
		return r.Senders.Daemon(ctx, "ses_full_mail", data)
	}}
	mail.contexts = []*fanouttest.HeadContext{r.Context(mail.sid, 1, 1)}
	mail.contexts[0].Register()
	r.AwaitItems(t, "the registration", mail.contexts[0], native.MarkerRegistration)
	var copies int

	var marked []string
	ctxs := map[string]*fanouttest.HeadContext{}
	var refused, refusedID string
	for i := range fullMarkSessions {
		sid := fmt.Sprintf("ses_full_%02d", i)
		c := r.Context(sid, 1, 1)
		ctxs[sid] = c
		c.Register()
		r.AwaitItems(t, "the registration", c, native.MarkerRegistration)
		id, _ := r.Mark(t, sid, 1, 1)
		answer := r.AwaitAnswer(t, sid, id)
		copying(t, r, mail, &copies)
		if answer.Applied != nil {
			marked = append(marked, sid)
			continue
		}
		if answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalFull {
			t.Fatalf("the mark of %s is answered %+v, want applied or refused: %s", sid, answer.MarkAnswer, native.MarkRefusalFull)
		}
		refused, refusedID = sid, id
		break
	}
	if refused == "" || len(marked) < 3 {
		t.Fatalf("marking %d sessions applied %d of them and none was refused %s, want at least 3 applied and then one refused: %d bytes do not fill envoy_session_marks", fullMarkSessions, len(marked), native.MarkRefusalFull, fullMarksLimit)
	}
	ownRetired, operated, resumed := marked[0], marked[1], marked[2]
	firstOfResumed := r.MarkSources(t, nativeaccounts.RigOwner, resumed)
	if _, ok := r.Record(t, refused); ok {
		t.Errorf("%s's mark, answered refused: full, has a record", refused)
	}
	requireNoRecordRetry(t, puts, refused)

	withheld := time.Now()
	a.Proxy.Withhold(livenessSubject(0), "")
	awaitOwns(t, r, b)
	copying(t, r, mail, &copies)
	if took := time.Since(withheld); took > fanouttest.ReplicaLossBound {
		t.Errorf("the takeover while envoy_session_marks is full resumed copying %s after the deposed owner's renewals were withheld, want within %s", took, fanouttest.ReplicaLossBound)
	}

	ctxs[ownRetired].Retire()
	copying(t, r, mail, &copies)
	testwait.Span(t, refusedSettles, "the end (c) that the full bucket refuses would end the record within this span")
	requireStands(t, r, "once the full bucket refused its end (c)", ownRetired, 1)
	copying(t, r, mail, &copies)

	a.Stop(t)
	b.Stop(t)
	opSeq, err := fanouttest.NewOperator(t, r.Rig, 0, r.Ops).End(ctx, nativeaccounts.RigOwner, operated, 2, fanouttest.OwnerActor, 1)
	if err != nil {
		t.Fatalf("the operator's end (b) of %s: %v", operated, err)
	}
	resumedEnd, err := r.Owner.End(ctx, resumed, native.MarkEndCaseA, 1, 1)
	if err != nil {
		t.Fatalf("the owner's end (a) of %s: %v", resumed, err)
	}
	c := r.StartFanout(t, 0, r.FanoutOptions("fanout-c"))
	awaitOwns(t, r, c)
	testwait.Until(t, "fan-out's end reader to take both ends", func() (uint64, bool) {
		got := endsDelivered(t, r, 0)
		return got, got >= max(opSeq, resumedEnd.Seq)
	})
	testwait.Span(t, refusedSettles, "an end the full bucket refuses would end its record within this span")
	for _, sid := range []string{ownRetired, operated, resumed} {
		requireStands(t, r, "while envoy_session_marks is full", sid, 1)
	}
	copying(t, r, mail, &copies)

	c.Stop(t)
	secondID, secondP := r.Mark(t, resumed, 1, 2)
	d := r.StartFanout(t, 0, r.FanoutOptions("fanout-d"))
	awaitOwns(t, r, d)
	answer, secondIDs := answerOrRetry(t, r, resumed, secondID, 1, 2)
	if answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalFull {
		t.Fatalf("the second suspend's mark of %s at N 2 is answered %+v, want refused: %s", resumed, answer.MarkAnswer, native.MarkRefusalFull)
	}
	d.Stop(t)
	e := r.StartFanout(t, 0, r.FanoutOptions("fanout-e"))
	awaitOwns(t, r, e)
	copying(t, r, mail, &copies)
	requireNoRefusedMark := func(when string) {
		t.Helper()
		if rec, ok := r.Record(t, refused); ok {
			t.Errorf("%s: %s, whose mark was refused full, has the record %+v; want none", when, refused, rec)
		}
		rec, ok := r.Record(t, resumed)
		if !ok || rec.N != 1 || slices.Contains(secondIDs, rec.PublicationID) || rec.Source.Seq == secondP || rec.Source.Seq != firstOfResumed[rec.PublicationID] {
			t.Errorf("%s: the record of %s that the refused mark at N 2 (%v, first at %d) met reads %+v (present %t); want its first mark's at N 1, with no field of the refused one", when, resumed, secondIDs, secondP, rec, ok)
		}
	}
	requireNoRefusedMark("after the restarts before and after the second suspend's mark was refused")
	for _, sid := range []string{ownRetired, operated, resumed} {
		requireStands(t, r, "after the restarts, while envoy_session_marks is full", sid, 1)
	}

	raiseMarksLimit(t, r)
	requireEnded(t, "the end (c) the full bucket refused, retried once the limit is raised", endAnswered(t, r, "after the raise, before the restart", ownRetired, "", native.MarkEndCaseC, 1), native.MarkEndCaseC, 1)
	endedAt(t, r, "the end (c) the full bucket refused, retried once the limit is raised", ownRetired, native.MarkEndCaseC, 1)
	requireEnded(t, "the operator's end the full bucket refused, retried once the limit is raised", endAnswered(t, r, "after the raise, before the restart", operated, endKey(t, operated, true), native.MarkEndCaseB, 2), native.MarkEndCaseB, 2)
	endedAt(t, r, "the operator's end the full bucket refused, retried once the limit is raised", operated, native.MarkEndCaseB, 2)
	requireEnded(t, "the owner's end the full bucket refused, retried once the limit is raised", endAnswered(t, r, "after the raise, before the restart", resumed, endKey(t, resumed, false), native.MarkEndCaseA, 1), native.MarkEndCaseA, 1)
	endedAt(t, r, "the owner's end the full bucket refused, retried once the limit is raised", resumed, native.MarkEndCaseA, 1)
	e.Stop(t)
	f := r.StartFanout(t, 0, r.FanoutOptions("fanout-f"))
	r.AwaitMarksOn(t, f)
	copying(t, r, mail, &copies)
	testwait.Span(t, refusedSettles, "a refused mark retried in the background would land within this span after the raise")
	if rec, ok := r.Record(t, refused); ok {
		t.Errorf("after the raise %s, whose mark %s was refused full, has the record %+v; want none", refused, refusedID, rec)
	}
	if rec, ok := r.Record(t, resumed); ok && (rec.N != 1 || slices.Contains(secondIDs, rec.PublicationID)) {
		t.Errorf("after the raise %s's record reads %+v; want no field of the refused marks %v at N 2", resumed, rec, secondIDs)
	}

	var want []string
	var oldest time.Time
	for _, sid := range marked {
		rec, ok := r.Record(t, sid)
		if !ok || rec.Ended != nil {
			continue
		}
		want = append(want, sid)
		if oldest.IsZero() || rec.MarkedAt.Before(oldest) {
			oldest = rec.MarkedAt
		}
	}
	standing := testwait.Until(t, "fan-out's standing marks to count the standing records stored", func() ([]string, bool) {
		marks, err := f.StandingMarks()
		if err != nil {
			t.Fatalf("fan-out's standing marks: %v", err)
		}
		var got []string
		for _, m := range marks {
			got = append(got, m.SID)
		}
		return got, slices.Equal(got, want)
	})
	marks, _ := f.StandingMarks()
	var gotOldest time.Time
	for _, m := range marks {
		if gotOldest.IsZero() || m.MarkedAt.Before(gotOldest) {
			gotOldest = m.MarkedAt
		}
	}
	if len(standing) != len(want) || !gotOldest.Equal(oldest) {
		t.Errorf("fan-out's standing marks are %d with the oldest marked at %s, want the %d standing records stored with the oldest marked at %s", len(standing), gotOldest, len(want), oldest)
	}
}

// requireNoRecordRetry fails the test where the owner that answered sid's mark refused: full sends
// sid's record put again within refusedSettles: puts holds each record put that owner's proxy
// carried, the refused one among them.
func requireNoRecordRetry(t *testing.T, puts *testnats.RecordedPublishes, sid string) {
	t.Helper()
	subject := "$KV." + native.MarksBucket + "." + native.MarkRecordKeyPrefix + sid
	count := func() int {
		n := 0
		for _, p := range puts.Publishes() {
			if p.Subject == subject {
				n++
			}
		}
		return n
	}
	before := count()
	testwait.Span(t, refusedSettles, "a refused mark's record put sent again in the background would leave its owner within this span")
	if after := count(); after != before {
		t.Errorf("once %s's mark was answered refused: full, its owner sent the record put %d more times; want none", sid, after-before)
	}
}

// raiseMarksLimit raises envoy_session_marks' byte limit to none, as an operator's run of the
// stores' route raises a declared limit.
func raiseMarksLimit(t *testing.T, r *Rig) {
	t.Helper()
	stream := "KV_" + native.MarksBucket
	js := r.Ops.JetStream(stream)
	s, err := js.Stream(testnats.Context(t), stream)
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	cfg := s.CachedInfo().Config
	cfg.MaxBytes = -1
	if _, err := js.UpdateStream(testnats.Context(t), cfg); err != nil {
		t.Fatalf("raise %s's byte limit: %v", stream, err)
	}
}
