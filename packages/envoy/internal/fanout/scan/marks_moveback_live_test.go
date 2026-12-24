//go:build natslive

// The move back's retire: the retire step (fanouttest.RetireStep, standing in for the partition
// side of INFRA-8633's retire step) publishes the session's retirement requests and, once the heads
// view holds them retired, calls the retire-end hook, whose body (Partition.RetireEnd) ends the
// session's mark by case (m) and stores the end's answer on the owner's lane before it reports done.

package scan_test

import (
	"context"
	"crypto/rand"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// startRetiring activates partition 0 of holder's configuration with marks and a retire step, and
// waits until its marks gate answers On.
func (w *marksWorld) startRetiring(t *testing.T, holder string, marks *scan.MarksLoopConfig) (*activated, *fanouttest.RetireStep) {
	t.Helper()
	cfg := w.marksConfig(holder, marks)
	step := fanouttest.NewRetireStep(&cfg)
	a := w.activate(t, 0, cfg, 0)
	awaitGate(t, a.Partition)
	return a, step
}

// endMLane is an end (m) answer on the owner's lane: its sequence, its Nats-Msg-Id and the answer.
type endMLane struct {
	seq    uint64
	id     string
	answer native.EndAnswer
}

// endMAnswers is every end (m) answer on the owner's lane to sid's mark, oldest first.
func (w *marksWorld) endMAnswers(t *testing.T, sid string) []endMLane {
	t.Helper()
	var out []endMLane
	for _, msg := range w.messagesOn(t, bus.Stream, native.OwnerWakePrefix+nativeaccounts.RigOwner) {
		m, err := native.DecodeLaneMessage(msg.Data)
		if err != nil {
			t.Fatalf("a message on the owner's lane at %d does not decode: %v", msg.Sequence, err)
		}
		if a := m.EndAnswer; a != nil && a.Session == sid && a.Echo.Key == "" && a.Echo.Case == native.MarkEndCaseM {
			out = append(out, endMLane{seq: msg.Sequence, id: natsgo.Header(msg.Header).Get(jetstream.MsgIDHeader), answer: *a})
		}
	}
	return out
}

// endMID is the Nats-Msg-Id of the end (m) answer of sid's mark of binding at n.
func (w *marksWorld) endMID(sid string, binding, n uint64) string {
	return marks.EndAnswerID(w.wake, sid, native.OwnerWakePrefix+nativeaccounts.RigOwner, n, marks.UnkeyedEnd{Case: marks.UnkeyedM, BindingGeneration: binding})
}

// requireEndedM fails the test unless sid's record is ended (m) at n and the owner's lane holds
// one end (m) answer of it, ended (m) at n under the id of binding's end at n.
func (w *marksWorld) requireEndedM(t *testing.T, what, sid string, binding, n uint64) {
	t.Helper()
	if rec, _, ok := w.record(t, sid); !ok || rec.Ended == nil || rec.Ended.Case != native.MarkEndCaseM || rec.Ended.N != n {
		t.Errorf("%s: the record of %s is %+v (found %t), want it ended (m) at N %d", what, sid, rec, ok, n)
	}
	answers := w.endMAnswers(t, sid)
	if len(answers) != 1 || !endedBy(answers[0].answer, native.MarkEndCaseM, n) || answers[0].id != w.endMID(sid, binding, n) {
		t.Errorf("%s: the owner's lane holds the end (m) answers %+v of %s, want one ended (m) at N %d under %s", what, answers, sid, n, w.endMID(sid, binding, n))
	}
}

// awaitRequested waits until the owner has requested the retirement of each of cs.
func (w *marksWorld) awaitRequested(t *testing.T, sid string, cs ...*fanouttest.HeadContext) {
	t.Helper()
	testwait.Until(t, "the retirement requests of "+sid+"'s contexts", func() (map[string][]uint64, bool) {
		got := w.retirementsOf(t, sid)
		for _, c := range cs {
			if len(got[c.Ctx]) == 0 {
				return got, false
			}
		}
		return got, true
	})
}

// retireRequested takes one retire step of sid, once the heads view holds each of cs registered,
// which publishes the retirement request of each and answers not done while they stand registered,
// and then retires each of cs as catch-up does at an owner's request (retireByRequest).
func (w *marksWorld) retireRequested(t *testing.T, step *fanouttest.RetireStep, sid string, cs ...*fanouttest.HeadContext) {
	t.Helper()
	for _, c := range cs {
		awaitHeadsView(t, step, c, listenerwire.FanoutContextStatusRegistered)
	}
	if done, err := step.Retire(testwait.Context(t), sid); err != nil || done {
		t.Fatalf("the first retire step of %s while its contexts stand registered answered %t, %v, want not done", sid, done, err)
	}
	w.awaitRequested(t, sid, cs...)
	for _, c := range cs {
		w.retireByRequest(t, c)
	}
}

// awaitHeadsView waits until the heads view of step's owner holds c with status.
func awaitHeadsView(t *testing.T, step *fanouttest.RetireStep, c *fanouttest.HeadContext, status listenerwire.FanoutContextStatus) {
	t.Helper()
	testwait.Until(t, "the heads view to hold "+c.SID+"/"+c.Ctx+" "+string(status), func() (listenerwire.FanoutContextStatus, bool) {
		var st protocol.ContextState
		step.Call(t, func(_ context.Context, p *scan.Partition) {
			st = p.State().Contexts[protocol.ContextKey{Session: c.SID, Context: c.Ctx}]
		})
		return st.Status, st.Status == status
	})
}

// retireLostByRequest commits c's retirement over its loss mark as catch-up does at an owner's
// request: retired with a retirement member, its status before unknown, keeping Lost, which leaves
// the core's forwarding status unknown.
func (w *marksWorld) retireLostByRequest(t *testing.T, c *fanouttest.HeadContext) uint64 {
	t.Helper()
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		t.Fatal(err)
	}
	head := c.Head()
	head.StatusBefore = listenerwire.CatchupStatusUnknown
	head.Status = listenerwire.CatchupStatusRetired
	head.Retirement = &listenerwire.CatchupHeadRetirement{Term: 1, Revision: w.headRevision(t, c.SID, c.Ctx)}
	head.Change = listenerwire.CatchupHeadChange{ID: hexOf(id[:]), Identity: head.Change.Identity, Kind: listenerwire.CatchupChangeRetirement, Topics: []listenerwire.CatchupHeadTouch{}}
	head.Collect = nil
	return c.Write(head)
}

// moveBack sends the move back's retire of sid to the handler with ops and answers its reply.
func moveBack(t *testing.T, sid string, ops service.MoveOps) native.MoveBackReply {
	t.Helper()
	req, err := native.EncodeMoveBackRequest(native.MoveBackRequest{Session: sid, RunID: "run-1"})
	if err != nil {
		t.Fatalf("encode retire of %s: %v", sid, err)
	}
	raw, err := service.MoveBackHandler(testwait.Context(t), req, ops)
	if err != nil {
		t.Fatalf("the move back's handler of retire of %s: %v", sid, err)
	}
	reply, err := native.DecodeMoveBackReply(raw)
	if err != nil {
		t.Fatalf("the move back's reply %q to retire of %s: %v", raw, sid, err)
	}
	return reply
}

// The move back's retire answers done only once the session's record is ended (m) and the end's
// answer is stored on the owner's lane: at the handler's first done the record reads ended (m) at
// the mark's N and the lane holds the end (m) answer, which an owner that starts only then reads
// from its lane durable.
func TestRetireEndsTheMarkBeforeItAnswersDone(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_moveback_done", 0)
	c := w.owned(t, sid, ctxN(1), 1)
	_, step := w.startRetiring(t, "fanout-a", marksOn())
	if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
		t.Fatalf("the mark is answered %+v, want applied", answer)
	}
	if reply := moveBack(t, sid, step); reply.Retire != native.MoveBackRetireNotDone {
		t.Fatalf("retire while the context stands registered is answered %+v, want not_done", reply)
	}
	w.awaitRequested(t, sid, c)
	w.retireByRequest(t, c)
	testwait.Until(t, "the move back's handler to answer done", func() (native.MoveBackReply, bool) {
		reply := moveBack(t, sid, step)
		return reply, reply.Retire == native.MoveBackRetireDone
	})
	w.requireEndedM(t, "at the handler's first done", sid, 1, 1)
	answers := w.endMAnswers(t, sid)
	if len(answers) == 0 {
		t.FailNow()
	}
	owner := fanouttest.NewOwner(t, w.rig, 1, fanouttest.OwnerOptions{})
	owner.AwaitRead(t, answers[0].seq)
	for _, r := range owner.Refused() {
		if r.Seq == answers[0].seq {
			t.Errorf("the owner that started after retire refused the end (m) answer: %s", r.Reason)
		}
	}
}

// A mark applied after retire's retirement requests are published and before the heads view holds
// the retirement is ended (m) by the move back, whose end is decided only once the retirement
// lands, never when retire arrives.
func TestAMarkBetweenRetiresPublishAndItsLandingIsEndedM(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_moveback_between", 0)
	c := w.owned(t, sid, ctxN(1), 1)
	_, step := w.startRetiring(t, "fanout-a", marksOn())
	awaitHeadsView(t, step, c, listenerwire.FanoutContextStatusRegistered)
	if done, err := step.Retire(testwait.Context(t), sid); err != nil || done {
		t.Fatalf("retire as it arrives, its context registered, answered %t, %v, want not done", done, err)
	}
	w.awaitRequested(t, sid, c)
	if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
		t.Fatalf("the mark between retire's requests and their landing is answered %+v, want applied", answer)
	}
	w.retireByRequest(t, c)
	step.AwaitDone(t, "once the retirement lands", sid)
	w.requireEndedM(t, "once the retirement lands", sid, 1, 1)
}

// Once retire's requested retirements land in the heads view the hook ends the record by case (m),
// never (c): an owner's requested retirement is no end (c), and the lane holds no end (c) answer.
func TestAMoveBackNeverEndsAMarkByC(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_moveback_never_c", 0)
	c1, c2 := w.owned(t, sid, ctxN(1), 1), w.owned(t, sid, ctxN(2), 1)
	_, step := w.startRetiring(t, "fanout-a", marksOn())
	if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
		t.Fatalf("the mark is answered %+v, want applied", answer)
	}
	w.retireRequested(t, step, sid, c1, c2)
	step.AwaitDone(t, "once both retirements land", sid)
	w.requireEndedM(t, "once both retirements land", sid, 1, 1)
	if answer, ok := w.endCAnswer(t, sid); ok {
		t.Errorf("the owner's lane holds the end (c) answer %+v, want none", answer)
	}
}

// Retire of a session with no mark is done once its retirement lands, with no record, no copy and
// no end answer.
func TestRetireOfAnUnmarkedSessionIsDoneWithNoEnd(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_moveback_unmarked", 0)
	c := w.owned(t, sid, ctxN(1), 1)
	_, step := w.startRetiring(t, "fanout-a", marksOn())
	w.retireRequested(t, step, sid, c)
	step.AwaitDone(t, "once the retirement lands", sid)
	if rec, _, ok := w.record(t, sid); ok {
		t.Errorf("after retire the record is %+v, want none", rec)
	}
	if got, ok := w.copyOf(t, sid); ok {
		t.Errorf("after retire the copy is %+v, want none", got)
	}
	if answers := w.endMAnswers(t, sid); len(answers) != 0 {
		t.Errorf("after retire the owner's lane holds %+v, want no end answer", answers)
	}
}

// After retire every head of the session reads retired, so a mark that would take the record is
// refused not_owner and writes nothing: a first mark of a session never marked, and a retake of a
// record that an end (a) ended before the move.
func TestAMarkAfterRetireIsRefusedNotOwner(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	first, retake := w.sessionIn(t, "ses_moveback_first", 0), w.sessionIn(t, "ses_moveback_retake", 0)
	c1, c2 := w.owned(t, first, ctxN(1), 1), w.owned(t, retake, ctxN(1), 1)
	_, step := w.startRetiring(t, "fanout-a", marksOn())
	if answer := w.markAnswered(t, retake, 1, 1); answer.Applied == nil {
		t.Fatalf("the mark of %s is answered %+v, want applied", retake, answer)
	}
	w.putOwnerEnd(t, retake, native.MarkEndCaseA, 1, 1)
	ended := w.awaitEnded(t, retake, native.MarkEndCaseA, 1)
	w.retireRequested(t, step, first, c1)
	w.retireRequested(t, step, retake, c2)
	step.AwaitDone(t, "the never-marked session", first)
	step.AwaitDone(t, "the session its owner ended (a)", retake)

	if answer := w.markAnswered(t, first, 1, 1); answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalNotOwner {
		t.Errorf("a first mark after retire is answered %+v, want refused: not_owner", answer)
	}
	if rec, _, ok := w.record(t, first); ok {
		t.Errorf("after the refused first mark the record is %+v, want none", rec)
	}
	if answer := w.markAnswered(t, retake, 1, 2); answer.Refused == nil || answer.Refused.Reason != native.MarkRefusalNotOwner {
		t.Errorf("a retake after retire is answered %+v, want refused: not_owner", answer)
	}
	if rec, _, ok := w.record(t, retake); !ok || rec.Version != ended.Version || rec.Ended == nil || rec.Ended.Case != native.MarkEndCaseA {
		t.Errorf("after the refused retake the record is %+v (found %t), want the record ended (a) unchanged", rec, ok)
	}
}

// Where envoy_session_marks refuses the end's record write for room, retire is not done, the record
// stands and its copy holds the end; once room returns, the next retire ends the record (m) and is
// done.
func TestRetireWithAFullStoreIsNotDone(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{MarksMaxBytes: 64 << 10})
	sid := w.sessionIn(t, "ses_moveback_full", 0)
	c := w.owned(t, sid, ctxN(1), 1)
	_, step := w.startRetiring(t, "fanout-a", marksOn())
	if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
		t.Fatalf("the mark is answered %+v, want applied", answer)
	}
	filler := w.fillMarks(t)
	w.retireRequested(t, step, sid, c)
	awaitHeadsView(t, step, c, listenerwire.FanoutContextStatusRetired)
	step.RequireNotDone(t, "while envoy_session_marks is full", sid, 3*time.Second)
	w.requireStanding(t, "while envoy_session_marks is full", sid, 1)
	if got, ok := w.copyOf(t, sid); !ok || got.Record == nil || got.Record.Ended == nil || got.Record.Ended.Case != native.MarkEndCaseM {
		t.Errorf("while envoy_session_marks is full the copy is %+v (found %t), want it ended (m)", got, ok)
	}
	w.freeMarks(t, filler)
	step.AwaitDone(t, "once room returns", sid)
	w.requireEndedM(t, "once room returns", sid, 1, 1)
}

// A crash between the ended (m) record's write and the store of its answer, the answer's publish
// dropped on its way: retire is not done while the answer is unstored, and once the owner crashed,
// retire taken again on its successor stores the answer under the same id and only then answers
// done.
func TestRetireStoresTheAnswerAgainAfterACrash(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_moveback_crash", 0)
	c := w.owned(t, sid, ctxN(1), 1)
	a, step := w.startRetiring(t, "fanout-a", marksOn())
	if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
		t.Fatalf("the mark is answered %+v, want applied", answer)
	}
	dropped := a.proxy.DropPublishes(native.OwnerWakePrefix)
	w.retireRequested(t, step, sid, c)
	awaitHeadsView(t, step, c, listenerwire.FanoutContextStatusRetired)
	testwait.Until(t, "the record ended (m) while its answer's publish is dropped", func() (native.MarkRecord, bool) {
		if done, err := step.Retire(testwait.Context(t), sid); err != nil || done {
			t.Fatalf("retire while the end's answer is unstored answered %t, %v, want not done", done, err)
		}
		rec, _, ok := w.record(t, sid)
		return rec, ok && rec.Ended != nil && rec.Ended.Case == native.MarkEndCaseM
	})
	testwait.Until(t, "the end's answer to reach the dropped publish", func() (int, bool) {
		n := len(dropped.Publishes())
		return n, n > 0
	})
	step.RequireNotDone(t, "while the end's answer is unstored", sid, 2*time.Second)
	a.crash()
	if answers := w.endMAnswers(t, sid); len(answers) != 0 {
		t.Fatalf("after the crash the owner's lane holds %+v, want no end answer", answers)
	}

	_, next := w.startRetiring(t, "fanout-b", marksOn())
	next.AwaitDone(t, "on the successor", sid)
	w.requireEndedM(t, "on the successor", sid, 1, 1)
}

// ownerSeam is part (2)'s pending seam of the owner it holds (Partition.SetPending and EndPending),
// which the marks loop calls on that owner's goroutine; a call before the owner is held is dropped.
type ownerSeam struct {
	owner atomic.Pointer[scan.Partition]
}

func (s *ownerSeam) SetPending(sid string, pos protocol.Position) {
	if p := s.owner.Load(); p != nil {
		p.SetPending(sid, pos)
	}
}

func (s *ownerSeam) EndPending(sid string) {
	if p := s.owner.Load(); p != nil {
		p.EndPending(sid)
	}
}

// Retire sent while a mark's record write is held: its retirement requests are published at once,
// the pending view, part (2)'s included, holding none of them, and every head reads retired; the
// hook called meanwhile reports not done; once the write lands the next retire ends the mark (m),
// and no applied answer reaches the owner after retire answers done.
func TestRetireWaitsForAPendingMarksOutcome(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_moveback_pending", 0)
	c := w.owned(t, sid, ctxN(1), 1)
	hooks := fanouttest.NewMarkHooks()
	seam := &ownerSeam{}
	cfg := marksOn()
	cfg.StoreHooks = hooks.Hooks()
	cfg.Pending = seam
	a, step := w.startRetiring(t, "fanout-a", cfg)
	seam.owner.Store(a.Partition)
	hold := hooks.HoldRecordWrite(sid)
	id, _ := w.mark(t, sid, 1, 1)
	testwait.Receive(t, "the mark's record put to be held", hold.Held())
	if _, own := a.MarkPending(sid).(marks.PendingOwnPut); !own {
		t.Fatalf("with the mark's put held MarkPending answers %T, want PendingOwnPut", a.MarkPending(sid))
	}
	if done, err := step.Retire(testwait.Context(t), sid); err != nil || done {
		t.Fatalf("retire while the mark's put is held answered %t, %v, want not done", done, err)
	}
	if got := w.retirementsOf(t, sid); len(got[c.Ctx]) == 0 {
		t.Fatalf("retire while the mark's put is held requested %v, want the context's retirement at once", got)
	}
	w.retireByRequest(t, c)
	awaitHeadsView(t, step, c, listenerwire.FanoutContextStatusRetired)
	step.RequireNotDone(t, "while the mark's put is held", sid, 2*time.Second)
	if rec, _, ok := w.record(t, sid); ok {
		t.Fatalf("while the mark's put is held the record is %+v, want none", rec)
	}
	hold.Release()
	step.AwaitDone(t, "once the mark's write lands", sid)
	w.requireEndedM(t, "once the mark's write lands", sid, 1, 1)
	answered := len(w.answersTo(t, sid, id))
	time.Sleep(2 * time.Second)
	if got := w.answersTo(t, sid, id); len(got) != answered {
		t.Errorf("after retire answered done the mark got the answers %+v, want none after the %d before", got[answered:], answered)
	}
}

// A loss-mark context, held unknown in the heads view with a stored head that keeps Lost: retire
// publishes its retirement request, which the absence path's status guard would drop, is not done
// while its leader-read stored head reads registered, and is done, the mark ended (m), once that
// head reads retired.
func TestRetireRequestsALossMarkContextsRetirement(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_moveback_lost", 0)
	c := w.owned(t, sid, ctxN(1), 1)
	_, step := w.startRetiring(t, "fanout-a", marksOn())
	if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
		t.Fatalf("the mark is answered %+v, want applied", answer)
	}
	loseHead(c)
	awaitHeadsView(t, step, c, protocol.StatusLost)
	if done, err := step.Retire(testwait.Context(t), sid); err != nil || done {
		t.Fatalf("retire of the loss-mark context answered %t, %v, want not done", done, err)
	}
	if got := w.retirementsOf(t, sid); len(got[c.Ctx]) == 0 {
		t.Fatalf("retire requested %v, want the loss-mark context's retirement", got)
	}
	step.RequireNotDone(t, "while the loss-mark context's stored head reads registered", sid, 2*time.Second)
	w.retireLostByRequest(t, c)
	step.AwaitDone(t, "once the loss-mark context's stored head reads retired", sid)
	w.requireEndedM(t, "once the loss-mark context's stored head reads retired", sid, 1, 1)
	awaitHeadsView(t, step, c, protocol.StatusLost)
}

// Retire decides from leader reads of the stored heads, not the core's forwarding status: a
// context the core holds retired while its stored head reads registered at the leader leaves
// retire not done, and a loss-mark context whose stored head reads retired while the core's status
// stays unknown lets it be done.
func TestRetireDecidesFromLeaderReadStoredRetirements(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	stored, core := w.sessionIn(t, "ses_moveback_stored", 0), w.sessionIn(t, "ses_moveback_core", 0)
	cs, cc := w.owned(t, stored, ctxN(1), 1), w.owned(t, core, ctxN(1), 1)
	_, step := w.startRetiring(t, "fanout-a", marksOn())
	for _, sid := range []string{stored, core} {
		if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
			t.Fatalf("the mark of %s is answered %+v, want applied", sid, answer)
		}
	}

	loseHead(cs)
	awaitHeadsView(t, step, cs, protocol.StatusLost)
	if done, err := step.Retire(testwait.Context(t), stored); err != nil || done {
		t.Fatalf("retire of %s answered %t, %v, want not done", stored, done, err)
	}
	w.awaitRequested(t, stored, cs)
	w.retireLostByRequest(t, cs)
	step.AwaitDone(t, "the stored head retired while the core's status is unknown", stored)
	w.requireEndedM(t, "the stored head retired while the core's status is unknown", stored, 1, 1)

	registered := cc.Head()
	w.retireRequested(t, step, core, cc)
	awaitHeadsView(t, step, cc, listenerwire.FanoutContextStatusRetired)
	w.heads.DetachEpoch()
	value, err := listenerwire.EncodeCatchup(registered)
	if err != nil {
		t.Fatalf("encode the registered head: %v", err)
	}
	key, err := native.ContextHeadKey(cc.SID, cc.Ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.contextRecords(t).Update(testnats.Context(t), key, value, w.headRevision(t, cc.SID, cc.Ctx)); err != nil {
		t.Fatalf("store the registered head again past the source: %v", err)
	}
	step.RequireNotDone(t, "the core's status retired while the stored head reads registered", core, 3*time.Second)
	w.requireStanding(t, "the core's status retired while the stored head reads registered", core, 1)
}
