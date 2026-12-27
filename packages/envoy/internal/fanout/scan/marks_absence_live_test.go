//go:build natslive

package scan_test

import (
	"fmt"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// plantRecord puts rec as sid's record into envoy_session_marks and its copy into envoy_fanout, as
// an earlier owner's applied mark leaves them.
func (w *marksWorld) plantRecord(t *testing.T, sid string, rec native.MarkRecord) {
	t.Helper()
	value, err := native.EncodeMarkRecord(rec)
	if err != nil {
		t.Fatalf("encode the record of %s: %v", sid, err)
	}
	w.put(t, native.MarksBucket, native.MarkRecordKeyPrefix+sid, value)
	copyValue, err := native.EncodeMarkCopy(native.MarkCopy{Record: &rec})
	if err != nil {
		t.Fatalf("encode the copy of %s: %v", sid, err)
	}
	w.put(t, native.FanoutBucket, native.MarkCopyKeyPrefix+sid, copyValue)
}

// standingOf is a standing record of the rig's owner at N 1 of binding, with prior.
func (w *marksWorld) standingOf(binding uint64, prior ...native.MarkPriorEnd) native.MarkRecord {
	return native.MarkRecord{
		Owner: nativeaccounts.RigOwner, Actor: fanouttest.OwnerActor, BindingGeneration: binding, N: 1, PublicationID: strings.Repeat("d", 32),
		Lane: native.OwnerWakePrefix + nativeaccounts.RigOwner, Source: native.MarkPosition{StreamID: w.notifications, Seq: 1},
		MarkedAt: time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC), StoredVisibility: &native.Visibility{Known: true, Projects: []string{project}},
		PriorEnds: prior, Version: 1, Term: native.MarkTerm{Counter: 1, StreamID: "FANOUT1"},
	}
}

// endB is a retained end (b) of the rig's owner's binding, applied at at.
func (w *marksWorld) endB(binding uint64, at time.Time) native.MarkPriorEnd {
	return native.MarkPriorEnd{
		Owner: nativeaccounts.RigOwner, BindingGeneration: binding, Case: native.MarkEndCaseB, N: 1, At: at,
		Snapshot: native.MarkPosition{StreamID: "RECORDS1", Seq: 1},
	}
}

func (w *marksWorld) putEntryEnd(t *testing.T, sid string, rec native.MarkRecord) uint64 {
	t.Helper()
	var seq uint64
	for _, e := range rec.PriorEnds {
		if e.Case == native.MarkEndCaseB && e.Owner == nativeaccounts.RigOwner {
			seq = w.putOwnerEnd(t, sid, e.Case, e.BindingGeneration, e.N)
		}
	}
	return seq
}

// retirementsOf is the contexts of sid whose retirement the owners requested, by context id, each
// with the revision each request names.
func (w *marksWorld) retirementsOf(t *testing.T, sid string) map[string][]uint64 {
	t.Helper()
	out := map[string][]uint64{}
	for _, msg := range w.messagesOn(t, bus.Stream, native.RetirementRequestSubject(0)) {
		r, err := listenerwire.DecodeCatchup[listenerwire.CatchupOwnerRetirementRequest](msg.Data)
		if err != nil {
			t.Fatalf("decode the retirement request at %d: %v", msg.Sequence, err)
		}
		if r.SessionID == sid {
			out[r.ContextID] = append(out[r.ContextID], r.Revision)
		}
	}
	return out
}

// headRevision is the sequence of the newest head of sid's context ctx at envoy_context_records'
// leader.
func (w *marksWorld) headRevision(t *testing.T, sid, ctx string) uint64 {
	t.Helper()
	subject, err := native.ContextHeadKeySubject(sid, ctx)
	if err != nil {
		t.Fatal(err)
	}
	head, err := w.ops.Leader(store.ContextRecordsStream).LastBySubject(testnats.Context(t), store.ContextRecordsStream, subject)
	if err != nil {
		t.Fatalf("read the head of %s/%s at the leader: %v", sid, ctx, err)
	}
	return head.Sequence
}

// absenceWorld is a marks world whose owner runs on a fake clock, started at start, that checks
// absence each 100 ms of it, with sid's record planted standing before the activation, the owner's
// end key naming its retained end (b) put beside it (endKey, its sequence), and each context in
// contexts, of binding at its index, registered and decided by the core before the test goes on.
// proxy carries the owner's storage connection and pinned its pinned one, which the mark stores'
// reads take.
type absenceWorld struct {
	*marksWorld
	fake   *clocktest.Fake
	proxy  *testnats.Proxy
	pinned *testnats.Proxy
	sid    string
	ctxs   []*fanouttest.HeadContext
	endKey uint64
}

func startAbsence(t *testing.T, prefix string, start time.Time, rec func(*marksWorld, time.Time) native.MarkRecord, bindings ...uint64) *absenceWorld {
	t.Helper()
	return startAbsenceWith(t, prefix, start, rec, marksOn(), bindings...)
}

func startAbsenceWith(t *testing.T, prefix string, start time.Time, rec func(*marksWorld, time.Time) native.MarkRecord, loop *scan.MarksLoopConfig, bindings ...uint64) *absenceWorld {
	t.Helper()
	w := startMarksWorld(t, fanouttest.Options{})
	w.limitAbsence(t)
	a := &absenceWorld{marksWorld: w, fake: clocktest.New(start), sid: w.sessionIn(t, prefix, 0)}
	planted := rec(w, a.fake.Now())
	w.plantRecord(t, a.sid, planted)
	a.endKey = w.putEntryEnd(t, a.sid, planted)
	var decided atomic.Uint64
	cfg := w.marksConfig("fanout-a", loop)
	cfg.Clock, cfg.CheckpointEvery = a.fake, 100*time.Millisecond
	cfg.OnDecided = func(d scan.Decision) {
		if strings.HasPrefix(d.Subject, native.ContextPrefix+a.sid+".") && d.Seq > decided.Load() {
			decided.Store(d.Seq)
		}
	}
	p, proxy, pinned := w.startPinnedVia(t, cfg, nil)
	a.proxy, a.pinned = proxy, pinned
	awaitGate(t, p)
	for i, binding := range bindings {
		c := w.heads.ContextOf(a.sid, native.NewContextAuthority(native.ProjectScopePerson, false, contextProjects(t, ctxN(1)), nativeaccounts.RigOwner, binding))
		landed := c.Register()
		testwait.Until(t, "the core's decision of context "+strconv.Itoa(i)+"'s head", func() (uint64, bool) {
			at := decided.Load()
			return at, at >= landed
		})
		a.ctxs = append(a.ctxs, c)
	}
	return a
}

// absenceLimit bounds each case of the absence check's tests, each of which ends within half a minute.
const absenceLimit = 5 * time.Minute

// limitAbsence fails t once it has run for absenceLimit: it names, on stderr at once since a test's own
// log waits for its end, what each goroutine of t's test waits in and what each server holds of every
// stream and consumer, then closes the operators' connections, so a request of theirs that got no
// answer ends as well.
func (w *marksWorld) limitAbsence(t *testing.T) {
	t.Helper()
	test, _, _ := strings.Cut(t.Name(), "/")
	ended, reported := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(reported)
		select {
		case <-ended:
			return
		case <-time.After(absenceLimit):
		}
		stacks := make([]byte, 16<<20)
		var waits []string
		for _, stack := range strings.Split(string(stacks[:runtime.Stack(stacks, true)]), "\n\n") {
			if strings.Contains(stack, "."+test) {
				waits = append(waits, stack)
			}
		}
		report := fmt.Sprintf("%s has run for %s; its test waits in:\n%s\nthe servers say:\n%s", t.Name(), absenceLimit, strings.Join(waits, "\n\n"), w.rig.SaysOf("", ""))
		_, _ = os.Stderr.WriteString(report + "\n")
		t.Error(report)
		for _, account := range nativeaccounts.StoreAccounts {
			w.ops.AccountConn(account).Close()
		}
	}()
	t.Cleanup(func() {
		close(ended)
		<-reported
	})
}

// advance moves the owner's clock by d in steps of step, giving the owner a check after each.
func (a *absenceWorld) advance(d, step time.Duration) {
	for moved := time.Duration(0); moved < d; moved += step {
		a.fake.Advance(step)
		time.Sleep(150 * time.Millisecond)
	}
}

// sentRequest is a retirement request the owner stored: the revision it names and the time, on the
// owner's clock, of the check of absence that sent it.
type sentRequest struct {
	revision uint64
	at       time.Time
}

// requestLog is the retirement requests of an absence world's session that its owner stored while
// the test moved the clock through step, by context id.
type requestLog struct {
	a    *absenceWorld
	read int
	of   map[string][]sentRequest
}

// trackRequests starts a log of the retirement requests a's owner stores from now on.
func (a *absenceWorld) trackRequests(t *testing.T) *requestLog {
	t.Helper()
	return &requestLog{a: a, read: len(a.messagesOn(t, bus.Stream, native.RetirementRequestSubject(0))), of: map[string][]sentRequest{}}
}

// step moves the owner's clock by d and waits until the owner has committed its check of absence
// at the new time, which it commits only after the check has sent its retirement requests: while
// the session shows no presence, that check counts d more of the absence of a's first context. Each
// request stored since the step before is logged as sent at the new time.
func (l *requestLog) step(t *testing.T, d time.Duration) {
	t.Helper()
	a := l.a
	before := a.committedAbsence(t, a.ctxs[0].Ctx)
	a.fake.Advance(d)
	at := a.fake.Now()
	testwait.Until(t, "the owner's commit of its check of absence at "+at.String(), func() (time.Duration, bool) {
		absence := a.committedAbsence(t, a.ctxs[0].Ctx)
		return absence, absence >= before+d
	})
	msgs := a.messagesOn(t, bus.Stream, native.RetirementRequestSubject(0))
	for _, msg := range msgs[l.read:] {
		r, err := listenerwire.DecodeCatchup[listenerwire.CatchupOwnerRetirementRequest](msg.Data)
		if err != nil {
			t.Fatalf("decode the retirement request at %d: %v", msg.Sequence, err)
		}
		if r.SessionID == a.sid {
			l.of[r.ContextID] = append(l.of[r.ContextID], sentRequest{revision: r.Revision, at: at})
		}
	}
	l.read = len(msgs)
}

// committedAbsence is the absence that the state of a's context ctx committed in envoy_fanout
// holds, read at the leader.
func (a *absenceWorld) committedAbsence(t *testing.T, ctx string) time.Duration {
	t.Helper()
	stream, key := "KV_"+native.FanoutBucket, "$KV."+native.FanoutBucket+"."+store.ContextPrefix(0)+a.sid+"."+ctx
	msg, err := a.ops.Leader(stream).LastBySubject(testnats.Context(t), stream, key)
	if err != nil {
		t.Fatalf("read the committed state of %s/%s at the leader: %v", a.sid, ctx, err)
	}
	state, err := listenerwire.DecodeFanout[listenerwire.FanoutContextState](msg.Data)
	if err != nil {
		t.Fatalf("decode the committed state of %s/%s: %v", a.sid, ctx, err)
	}
	return time.Duration(state.AbsenceMs) * time.Millisecond
}

// partReads records the reads of the authority parts of a's context i at envoy_context_records'
// leader from now on.
func (a *absenceWorld) partReads(t *testing.T, i int) *testnats.RecordedAnswers {
	t.Helper()
	first, err := native.ContextAuthorityKey(a.sid, a.ctxs[i].Ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	return a.proxy.RecordAnswers("$JS.API.STREAM.MSG.GET."+store.ContextRecordsStream, `"last_by_subj":"$KV.`+native.ContextRecordsBucket+`.`+first+`"`)
}

// Beside a newer standing mark, the absence check releases a context only after reading its
// authority at the leader: a context whose binding a retained prior_ends entry shows ended (b) is
// read, released, and its retirement requested, each request naming its current head revision: the
// first once the bound has passed since the later of the end's application and its last presence,
// and none before, so a later presence restarts the clock, and each later one, which the owner
// publishes again while the retirement does not land (store.Owner.ResolveRetirements), at least an
// hour after the one before on the owner's clock; a context whose read fails, and contexts of the
// standing binding, of generation 0 and of a lower binding with no matching retained end (b), stay
// held past three bounds. A release confirmed before its bound whose retained (b) a new end then
// removes is cancelled and stays held, and a read made under the old record that answers after the
// new end releases nothing.
func TestAnAbsenceCheckReadsTheAuthorityBeforeReleasingAMarkedContext(t *testing.T) {
	t.Parallel()
	const late = 48 * time.Hour
	t.Run("a context an end (b) released, read at the leader", func(t *testing.T) {
		t.Parallel()
		a := startAbsence(t, "ses_released", time.Now(), func(w *marksWorld, now time.Time) native.MarkRecord {
			return w.standingOf(2, w.endB(1, now.Add(late)))
		}, 1, 2)
		reads := a.partReads(t, 0)
		a.advance(protocol.AbsenceLimit+time.Hour, 12*time.Hour)
		testwait.Until(t, "the absence check's read of the released context's authority at the leader", func() (int, bool) {
			n := len(reads.Answers())
			return n, n > 0
		})
		a.advance(time.Hour, 20*time.Minute)
		if got := a.retirementsOf(t, a.sid); len(got) != 0 {
			t.Fatalf("before the bound has passed since the end's application the owner requested %v, want none", got)
		}
		sent := a.trackRequests(t)
		for moved := time.Duration(0); moved < late; moved += 12 * time.Hour {
			sent.step(t, 12*time.Hour)
		}
		testwait.Until(t, "the released context's retirement request", func() (int, bool) {
			sent.step(t, time.Hour)
			n := len(sent.of[a.ctxs[0].Ctx])
			return n, n > 0
		})
		want := a.headRevision(t, a.sid, a.ctxs[0].Ctx)
		requests := sent.of[a.ctxs[0].Ctx]
		for i, r := range requests {
			if r.revision != want {
				t.Errorf("the released context's request sent at %v names revision %d, want %d", r.at, r.revision, want)
			}
			if i > 0 && r.at.Sub(requests[i-1].at) < store.RetirementResolveEvery {
				t.Errorf("the released context's requests were sent at %v and %v on the owner's clock, want them at least %v apart", requests[i-1].at, r.at, store.RetirementResolveEvery)
			}
		}
		if revs := sent.of[a.ctxs[1].Ctx]; len(revs) != 0 {
			t.Errorf("the standing binding's context was requested at %v, want it held", revs)
		}
	})
	t.Run("a later presence restarts the clock", func(t *testing.T) {
		t.Parallel()
		// Only a takeover gives an owner whose clock runs with the wall clock a saved absence past the
		// bound: owner A counts it on a clock it moves ahead, its part reads blocked so it releases
		// nothing, and owner B, on a clock that starts at the wall clock, releases the context from
		// the end applied a day before; a presence the server then stores is the later.
		w := startMarksWorld(t, fanouttest.Options{})
		w.limitAbsence(t)
		sid := w.sessionIn(t, "ses_present", 0)
		start := time.Now()
		planted := w.standingOf(2, w.endB(1, start.Add(-24*time.Hour)))
		w.plantRecord(t, sid, planted)
		w.putEntryEnd(t, sid, planted)
		c := w.heads.ContextOf(sid, native.NewContextAuthority(native.ProjectScopePerson, false, contextProjects(t, ctxN(1)), nativeaccounts.RigOwner, 1))
		landed := c.Register()
		key := protocol.ContextKey{Session: sid, Context: c.Ctx}
		var decided atomic.Uint64
		fakeA := clocktest.New(start)
		cfgA := w.marksConfig("fanout-a", marksOn())
		cfgA.Clock, cfgA.CheckpointEvery = fakeA, 100*time.Millisecond
		cfgA.OnDecided = func(d scan.Decision) {
			if strings.HasPrefix(d.Subject, native.ContextPrefix+sid+".") && d.Seq > decided.Load() {
				decided.Store(d.Seq)
			}
		}
		a := w.activate(t, 0, cfgA, 0)
		testwait.Until(t, "the former owner's decision of the context's head", func() (uint64, bool) {
			at := decided.Load()
			return at, at >= landed
		})
		fanouttest.BlockAuthorityPart(t, a.proxy, key)
		testwait.Until(t, "the former owner's saved absence of the context past the bound", func() (time.Duration, bool) {
			fakeA.Advance(6 * time.Hour)
			absence := w.savedAbsence(t, sid, c.Ctx)
			return absence, absence > protocol.AbsenceLimit
		})
		a.crash()

		b := &absenceWorld{marksWorld: w, fake: clocktest.New(start), sid: sid, ctxs: []*fanouttest.HeadContext{c}}
		cfgB := w.marksConfig("fanout-b", marksOn())
		cfgB.Clock, cfgB.CheckpointEvery = b.fake, 100*time.Millisecond
		p, proxy := w.startVia(t, cfgB, nil)
		b.proxy = proxy
		awaitGate(t, p)
		reads := b.partReads(t, 0)
		testwait.Until(t, "the new owner's read of the released context's authority at the leader", func() (int, bool) {
			b.advance(time.Minute, time.Minute)
			n := len(reads.Answers())
			return n, n > 0
		})
		put := fanouttest.PutPresence(t, w.ops, sid, "instance-a")
		testwait.Until(t, "the new owner's presence reader to take the session's presence", func() (uint64, bool) {
			b.advance(time.Minute, time.Minute)
			at := fanouttest.ReaderDelivered(t, w.ops, native.PresenceBucket, 0)
			return at, at >= put
		})
		// The bound since the end's application passes 48 hours after start; the one since the
		// presence a few minutes past 72 hours after it.
		b.advance(60*time.Hour, 12*time.Hour)
		if got := w.retirementsOf(t, sid); len(got) != 0 {
			t.Fatalf("before the bound has passed since the session's later presence the owner requested %v, want none", got)
		}
		got := testwait.Until(t, "the released context's retirement request once the bound has passed since the presence", func() ([]uint64, bool) {
			b.advance(time.Hour, time.Hour)
			revs := w.retirementsOf(t, sid)[c.Ctx]
			return revs, len(revs) > 0
		})
		if want := w.headRevision(t, sid, c.Ctx); len(got) != 1 || got[0] != want {
			t.Errorf("the released context's requests name the revisions %v, want one naming %d", got, want)
		}
	})
	t.Run("a failed authority read", func(t *testing.T) {
		t.Parallel()
		a := startAbsence(t, "ses_read_fails", time.Now(), func(w *marksWorld, now time.Time) native.MarkRecord {
			return w.standingOf(2, w.endB(1, now))
		}, 1)
		release := fanouttest.BlockAuthorityPart(t, a.proxy, protocol.ContextKey{Session: a.sid, Context: a.ctxs[0].Ctx})
		defer release()
		a.advance(3*protocol.AbsenceLimit, 12*time.Hour)
		// Each blocked read gives up after the client's request wait on the wall clock; the owner's
		// clock keeps moving meanwhile, as its liveness renewals need.
		a.advance(75*time.Minute, time.Minute)
		if got := a.retirementsOf(t, a.sid); len(got) != 0 {
			t.Fatalf("while the authority read fails the owner requested %v past three bounds, want the context held", got)
		}
	})
	t.Run("no matching retained end (b)", func(t *testing.T) {
		t.Parallel()
		a := startAbsence(t, "ses_no_end", time.Now(), func(w *marksWorld, now time.Time) native.MarkRecord {
			return w.standingOf(3, w.endB(2, now))
		}, 3, 0, 1)
		a.advance(3*protocol.AbsenceLimit, 12*time.Hour)
		a.advance(time.Hour, 20*time.Minute)
		if got := a.retirementsOf(t, a.sid); len(got) != 0 {
			t.Fatalf("the owner requested %v past three bounds, want the standing binding's, generation 0's and the lower binding's contexts held", got)
		}
	})
	t.Run("a release a new end removes", func(t *testing.T) {
		t.Parallel()
		a := startAbsence(t, "ses_release_removed", time.Now(), func(w *marksWorld, now time.Time) native.MarkRecord {
			return w.standingOf(3, w.endB(1, now.Add(late)))
		}, 1, 3)
		second := a.heads.ContextOf(a.sid, authorityOf(t, ctxN(2), nativeaccounts.RigOwner, 1))
		second.Register()
		a.awaitRegistered(t, second)
		first, err := native.ContextAuthorityKey(a.sid, second.Ctx, 0)
		if err != nil {
			t.Fatal(err)
		}
		lateRead := a.proxy.Withhold("$JS.API.STREAM.MSG.GET."+store.ContextRecordsStream, `"last_by_subj":"$KV.`+native.ContextRecordsBucket+`.`+first+`"`)
		t.Cleanup(lateRead.Release)
		reads := a.partReads(t, 0)
		a.advance(protocol.AbsenceLimit+time.Hour, 12*time.Hour)
		testwait.Until(t, "the first context's release read answered and the second's held", func() (int, bool) {
			a.advance(20*time.Minute, 20*time.Minute)
			n := len(reads.Answers())
			select {
			case <-lateRead.Held():
				return n, n > 0
			default:
				return n, false
			}
		})
		a.advance(time.Hour, 20*time.Minute)
		a.putOwnerEnd(t, a.sid, native.MarkEndCaseB, 2, 1)
		testwait.Until(t, "the record standing with the third binding's end (b) in place of the first's", func() (native.MarkRecord, bool) {
			a.advance(time.Minute, time.Minute)
			rec, _, ok := a.record(t, a.sid)
			return rec, ok && rec.Ended == nil && rec.BindingGeneration == 3 && len(rec.PriorEnds) == 1 && rec.PriorEnds[0].BindingGeneration == 2
		})
		lateRead.Release()
		a.advance(late+3*protocol.AbsenceLimit, 12*time.Hour)
		a.advance(time.Hour, 20*time.Minute)
		if got := a.retirementsOf(t, a.sid); len(got) != 0 {
			t.Fatalf("the owner requested %v past three bounds, want the released context and the one whose read answered late held", got)
		}
	})
}

func keptEndKeys() *scan.MarksLoopConfig {
	loop := marksOn()
	loop.EndKeyKeep = 30 * 24 * time.Hour
	return loop
}

func endKeyRead(t *testing.T, sid string) (subject, contains string) {
	return "$JS.API.STREAM.MSG.GET." + endsStream, `"last_by_subj":"$KV.` + native.EndsBucket + `.` + ownerEndKey(t, sid)
}

func holdsWithin(t *testing.T, what string, d time.Duration, holds func() bool) {
	t.Helper()
	for until := time.Now().Add(d); !holds(); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(until) {
			t.Fatalf("%s: it did not hold within %s", what, d)
		}
	}
}

func (a *absenceWorld) advanceWithin(t *testing.T, what string, step time.Duration, steps int, holds func() bool) {
	t.Helper()
	for i := 0; !holds(); i++ {
		if i == steps {
			t.Fatalf("%s: it did not hold within %d steps of %s of the owner's clock", what, steps, step)
		}
		a.advance(step, step)
	}
}

func (a *absenceWorld) requireHeld(t *testing.T, what string) {
	t.Helper()
	a.advance(3*protocol.AbsenceLimit, 12*time.Hour)
	a.advance(time.Hour, 20*time.Minute)
	if got := a.retirementsOf(t, a.sid); len(got) != 0 {
		t.Fatalf("%s: the owner requested %v past three bounds, want every context held", what, got)
	}
}

func (a *absenceWorld) registeredWithin(t *testing.T, c *fanouttest.HeadContext) {
	t.Helper()
	holdsWithin(t, "the registration marker in "+c.SID+"/"+c.Ctx+"'s mailbox", 30*time.Second, func() bool {
		for _, msg := range fanouttest.ApplicationMailboxItems(t, a.messagesOn(t, native.MailboxStream, mailbox(t, c))) {
			if marker := msg.Header[native.HeaderMarker]; len(marker) > 0 && marker[0] == native.MarkerRegistration {
				return true
			}
		}
		return false
	})
}

// Beside a newer standing mark, a retained end (b) releases its binding's contexts only while an
// end key of its owner, read at envoy_session_ends' leader, still names that end: a late context of
// the ended binding, registered after fan-out deleted that end key at its keep with no record write
// since, stays held past three bounds.
func TestAnAbsenceCheckReadsTheAuthorityBeforeReleasingAMarkedContextWithItsEndKeyGone(t *testing.T) {
	t.Parallel()
	loop := marksOn()
	loop.EndKeyKeep = time.Hour
	a := startAbsenceWith(t, "ses_key_gone", time.Now(), func(w *marksWorld, now time.Time) native.MarkRecord {
		return w.standingOf(2, w.endB(1, now))
	}, loop)
	a.advanceWithin(t, "the end key's delete at its keep", time.Hour, 48, func() bool { return !a.endKeyStands(t, a.endKey) })
	late := a.heads.ContextOf(a.sid, native.NewContextAuthority(native.ProjectScopePerson, false, contextProjects(t, ctxN(1)), nativeaccounts.RigOwner, 1))
	late.Register()
	a.registeredWithin(t, late)
	a.requireHeld(t, "a late context of the binding whose end key went")
	if rec, _, _ := a.record(t, a.sid); len(rec.PriorEnds) != 1 {
		t.Errorf("the record is %+v, want it unwritten since the end key's delete, still keeping the end (b)'s entry", rec)
	}
}

// A read of the retained end (b)'s end key that decides nothing releases nothing; once the core
// asks for the read again and it answers naming the end, the context is released and retires.
func TestAnAbsenceCheckReadsTheAuthorityBeforeReleasingAMarkedContextWhoseEndKeyReadFails(t *testing.T) {
	t.Parallel()
	a := startAbsenceWith(t, "ses_key_read_fails", time.Now(), func(w *marksWorld, now time.Time) native.MarkRecord {
		return w.standingOf(2, w.endB(1, now))
	}, keptEndKeys(), 1)
	refused := a.pinned.RefuseRequests(endKeyRead(t, a.sid))
	t.Cleanup(refused.Release)
	a.requireHeld(t, "while the end key's read fails")
	if refused.Requests() == 0 {
		t.Fatalf("the absence check sent no read of %s's end key", a.sid)
	}
	refused.Release()
	a.advanceWithin(t, "the context's retirement request once the end key's read answers", time.Hour, 72, func() bool {
		return len(a.retirementsOf(t, a.sid)[a.ctxs[0].Ctx]) > 0
	})
}

// A retained end (b) whose end key now names a later end of the same owner, which writes no record,
// counts for nothing: its binding's context stays held past three bounds.
func TestAnAbsenceCheckReadsTheAuthorityBeforeReleasingAMarkedContextWhoseEndKeyNamesALaterEnd(t *testing.T) {
	t.Parallel()
	a := startAbsenceWith(t, "ses_key_later", time.Now(), func(w *marksWorld, now time.Time) native.MarkRecord {
		return w.standingOf(2, w.endB(1, now))
	}, keptEndKeys(), 1)
	later := a.putOwnerEnd(t, a.sid, native.MarkEndCaseA, 1, 1)
	var answers []laneMessage
	for step := 0; ; step++ {
		answers = a.endAnswersTo(t, a.sid, ownerEndKey(t, a.sid))
		if slices.ContainsFunc(answers, func(m laneMessage) bool { return m.msg.EndAnswer.Echo.Case == native.MarkEndCaseA }) {
			break
		}
		if step == 120 {
			var echoes []native.EndEcho
			for _, m := range answers {
				echoes = append(echoes, m.msg.EndAnswer.Echo)
			}
			t.Fatalf("no answer to the later end (a) at %d within 120 minutes of the owner's clock; the key's answers echo %+v", later, echoes)
		}
		a.advance(time.Minute, time.Minute)
	}
	if rec, _, _ := a.record(t, a.sid); len(rec.PriorEnds) != 1 || rec.PriorEnds[0].Case != native.MarkEndCaseB {
		t.Fatalf("the record is %+v, want it unwritten by the later end, still keeping the end (b)'s entry", rec)
	}
	a.requireHeld(t, "a context of the binding whose end key names a later end")
}

// After a new identity of envoy_session_ends that holds no end key, a retained end (b) releases
// nothing: its binding's context stays held past three bounds.
func TestAnAbsenceCheckReadsTheAuthorityBeforeReleasingAMarkedContextUnderANewIdentityOfTheEnds(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_new_ends", 0)
	start := time.Now()
	empty := fanouttest.SnapshotBucket(t, w.ops, native.EndsBucket)
	planted := w.standingOf(2, w.endB(1, start))
	w.plantRecord(t, sid, planted)
	w.putEntryEnd(t, sid, planted)
	c := w.owned(t, sid, ctxN(1), 1)
	first := w.activate(t, 0, w.marksConfig("fanout-a", marksOn()), 0)
	awaitGate(t, first.Partition)
	holdsWithin(t, "the first owner's answer to the planted end key", 30*time.Second, func() bool {
		return len(w.endAnswersTo(t, sid, ownerEndKey(t, sid))) > 0
	})
	a := &absenceWorld{marksWorld: w, fake: clocktest.New(start), sid: sid, ctxs: []*fanouttest.HeadContext{c}}
	a.registeredWithin(t, c)
	first.stop()
	identity := id.New()
	fanouttest.RestoreBucket(t, w.ops, native.EndsBucket, empty, 1, identity, "restore-ends-"+identity)
	cfg := w.marksConfig("fanout-b", marksOn())
	cfg.Clock, cfg.CheckpointEvery = a.fake, 100*time.Millisecond
	p, proxy, pinned := w.startPinnedVia(t, cfg, nil)
	a.proxy, a.pinned = proxy, pinned
	awaitGate(t, p)
	a.requireHeld(t, "a context of the binding whose end key the new identity of envoy_session_ends lacks")
}

// The release's read of the end key runs off the partition's goroutine: while it stalls, the
// partition registers another session's context and copies that session's mail, and releases
// nothing.
func TestAnAbsenceCheckReadsTheAuthorityBeforeReleasingAMarkedContextWhileItsEndKeyReadStalls(t *testing.T) {
	t.Parallel()
	a := startAbsence(t, "ses_key_stalls", time.Now(), func(w *marksWorld, now time.Time) native.MarkRecord {
		return w.standingOf(2, w.endB(1, now))
	}, 1)
	held := a.pinned.Withhold(endKeyRead(t, a.sid))
	t.Cleanup(held.Release)
	a.advanceWithin(t, "the absence check's read of the end key, held", 12*time.Hour, 18, func() bool {
		select {
		case <-held.Held():
			return true
		default:
			return false
		}
	})
	other := a.sessionIn(t, "ses_key_stalls_other", 0)
	c := a.owned(t, other, ctxN(1), 1)
	a.registeredWithin(t, c)
	sent := []uint64{a.directMail(t, other), a.directMail(t, other)}
	var got []uint64
	holdsWithin(t, "the other session's copies while the end key's read stalls", 30*time.Second, func() bool {
		got = got[:0]
		for _, m := range a.mailboxCopies(t, c) {
			got = append(got, sourceSeq(t, m.Header))
		}
		return len(got) >= len(sent)
	})
	if !slices.Equal(got, sent) {
		t.Errorf("while the end key's read stalls the other session's mailbox holds copies of %v, want %v", got, sent)
	}
	if got := a.retirementsOf(t, a.sid); len(got) != 0 {
		t.Errorf("while the end key's read stalls the owner requested %v, want nothing released", got)
	}
}

// fullAnswer is a stream's refusal of a publish for room, as a full ENVOY_NOTIFICATIONS answers a
// retirement request.
var fullAnswer = testnats.Answer{Data: []byte(`{"error":{"code":503,"err_code":10077,"description":"maximum bytes exceeded"}}`)}

// refuseRetirements has proxy answer each retirement request of partition 0 as a full stream
// refuses it, until the returned release, and records each request the owner sends. The proxy
// replaces the stream's answer, so the stream keeps each request it answers refused: what the owner
// does once room frees is what it sends after the release.
func refuseRetirements(t *testing.T, proxy *testnats.Proxy) (refused *testnats.ReplacedAnswers, sent *testnats.RecordedPublishes) {
	t.Helper()
	subject := native.RetirementRequestSubject(0)
	refused = proxy.StaleAnswers(subject, "", testnats.UntilReleased, fullAnswer)
	t.Cleanup(refused.Release)
	return refused, proxy.RecordPublishes(subject)
}

// A refused retirement request is checked again before each retry: an absence request is sent again
// only while the core still owes it, and an end (b)'s by the context's head revision alone. Beside a
// standing mark, a released context's absence request refused as a full stream refuses it, then an
// end (b) of the same owner for a third binding, older than the standing mark's, replaces the end
// key, so the first binding's retained (b) entry goes and the record stays standing: once room frees
// no retirement request is sent and the context stays held past three bounds. An end (b)'s request
// refused, the session marked anew and room freed: that request is sent again.
func TestARefusedAbsenceRetirementIsCheckedAgainBeforeItsRetry(t *testing.T) {
	t.Parallel()
	t.Run("an absence request whose release a new end removed", func(t *testing.T) {
		t.Parallel()
		a := startAbsence(t, "ses_absence_refused", time.Now(), func(w *marksWorld, now time.Time) native.MarkRecord {
			return w.standingOf(3, w.endB(1, now))
		}, 1, 3)
		refused, sent := refuseRetirements(t, a.proxy)
		a.advance(protocol.AbsenceLimit+time.Hour, 12*time.Hour)
		testwait.Until(t, "the released context's retirement request refused", func() (int, bool) {
			a.advance(time.Hour, time.Hour)
			n := refused.Requests()
			return n, n > 0
		})
		a.putOwnerEnd(t, a.sid, native.MarkEndCaseB, 2, 1)
		testwait.Until(t, "the record standing with the third binding's end (b) in place of the first's", func() (native.MarkRecord, bool) {
			a.advance(time.Minute, time.Minute)
			rec, _, ok := a.record(t, a.sid)
			return rec, ok && rec.Ended == nil && rec.BindingGeneration == 3 && len(rec.PriorEnds) == 1 && rec.PriorEnds[0].BindingGeneration == 2
		})
		refused.Release()
		freed := len(sent.Publishes())
		a.advance(3*protocol.AbsenceLimit, 12*time.Hour)
		a.advance(time.Hour, 20*time.Minute)
		if n := len(sent.Publishes()) - freed; n != 0 {
			t.Fatalf("once room freed the owner sent %d retirement requests, want none: the core no longer owes the context's", n)
		}
	})
	t.Run("an end (b)'s request, the session marked anew", func(t *testing.T) {
		t.Parallel()
		w := startMarksWorld(t, fanouttest.Options{})
		sid := w.sessionIn(t, "ses_endb_refused", 0)
		c := w.owned(t, sid, ctxN(1), 1)
		p, proxy := w.startVia(t, w.marksConfig("fanout-a", marksOn()), nil)
		awaitGate(t, p)
		if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
			t.Fatalf("the mark is answered %+v, want applied", answer)
		}
		refused, sent := refuseRetirements(t, proxy)
		w.putOwnerEnd(t, sid, native.MarkEndCaseB, 1, 1)
		if answer := w.awaitEndAnswer(t, sid, ownerEndKey(t, sid)); !endedBy(answer, native.MarkEndCaseB, 1) {
			t.Fatalf("the end (b) is answered %+v, want ended (b) at N 1", answer)
		}
		testwait.Until(t, "the end (b)'s retirement request refused", func() (int, bool) {
			n := refused.Requests()
			return n, n > 0
		})
		if answer := w.markAnswered(t, sid, 1, 2); answer.Applied == nil {
			t.Fatalf("the mark anew at N 2 is answered %+v, want applied", answer)
		}
		refused.Release()
		freed := len(sent.Publishes())
		testwait.Until(t, "the end (b)'s request sent again once room frees", func() (int, bool) {
			n := len(sent.Publishes()) - freed
			return n, n > 0
		})
		revs := w.retirementsOf(t, sid)[c.Ctx]
		if want := w.headRevision(t, sid, c.Ctx); len(revs) == 0 || revs[len(revs)-1] != want {
			t.Errorf("the end (b)'s requests name the revisions %v, want the last naming %d", revs, want)
		}
	})
}
