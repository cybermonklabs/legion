//go:build natslive

package fanouttest_test

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// ownerWorld is a rig with the mark stores, an owner stand-in on it, and the test playing fan-out
// on the owner's lane as fan-out's storage user.
type ownerWorld struct {
	rig    *fanouttest.Rig
	ops    fanouttest.Operators
	owner  *fanouttest.Owner
	fanout *natsgo.Conn
	key    []byte
}

func startOwnerWorld(t *testing.T, options fanouttest.Options, owner fanouttest.OwnerOptions) *ownerWorld {
	t.Helper()
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{Partitions: 1})
	ops := rig.ConnectOperators(t, 0)
	options.Marks, options.Partitions = true, 1
	fanouttest.Stores(t, ops, options)
	conn, _ := rig.ConnectFanout(t, 1)
	return &ownerWorld{rig: rig, ops: ops, owner: fanouttest.NewOwner(t, rig, 2, owner), fanout: conn, key: []byte(strings.Repeat("k", native.WakeKeyBytes))}
}

// nextMark waits for the owner's mark of sid stored past after in ENVOY_NOTIFICATIONS, read at the
// stream's leader as its operator, and returns its sequence and the mark, checking that its one
// header is a Nats-Msg-Id equal to the body's 32-hex publication id.
func (w *ownerWorld) nextMark(t *testing.T, sid string, after uint64) (uint64, native.MarkSource) {
	t.Helper()
	subject, err := native.MarkSubject(nativeaccounts.RigOwner, sid)
	if err != nil {
		t.Fatalf("the mark subject of %s: %v", sid, err)
	}
	msg := testwait.Until(t, "the owner's mark of "+sid+" after "+strconv.FormatUint(after, 10), func() (bus.SubjectMessage, bool) {
		msg, err := w.ops.Leader(bus.Stream).LastBySubject(testnats.Context(t), bus.Stream, subject)
		return msg, err == nil && msg.Sequence > after
	})
	src, err := native.DecodeMarkSource(subject, msg.Data)
	if err != nil {
		t.Fatalf("the owner's mark of %s at %d: %v", sid, msg.Sequence, err)
	}
	header := natsgo.Header(msg.Header)
	if len(header) != 1 || len(header[jetstream.MsgIDHeader]) != 1 || header.Get(jetstream.MsgIDHeader) != src.PublicationID {
		t.Fatalf("the owner's mark of %s at %d carries the headers %v, want its publication id %s as its Nats-Msg-Id alone", sid, msg.Sequence, msg.Header, src.PublicationID)
	}
	return msg.Sequence, src
}

// store stores m on the owner's lane as fan-out's storage user under its lane message id of kind
// over inputs, and returns its sequence.
func (w *ownerWorld) store(t *testing.T, m native.LaneMessage, kind string, inputs ...string) uint64 {
	t.Helper()
	body, err := native.EncodeLaneMessage(m)
	if err != nil {
		t.Fatalf("encode the lane message: %v", err)
	}
	return w.storeRaw(t, natsgo.Header{jetstream.MsgIDHeader: []string{native.LaneMsgID(w.key, kind, inputs...)}}, body)
}

// storeRaw stores body on the owner's lane as fan-out's storage user under header, and returns its
// sequence.
func (w *ownerWorld) storeRaw(t *testing.T, header natsgo.Header, body []byte) uint64 {
	t.Helper()
	lane := native.OwnerWakePrefix + nativeaccounts.RigOwner
	js, err := jetstream.New(w.fanout)
	if err != nil {
		t.Fatalf("open fan-out's JetStream: %v", err)
	}
	ack, err := js.PublishMsg(testnats.Context(t), &natsgo.Msg{Subject: lane, Header: header, Data: body})
	if err != nil {
		t.Fatalf("store on %s as fan-out: %v", lane, err)
	}
	return ack.Sequence
}

// answer stores fan-out's answer to src on the owner's lane: applied at p with contexts, where
// contexts is not nil, and otherwise refused for reason.
func (w *ownerWorld) answer(t *testing.T, src native.MarkSource, contexts []native.MarkAppliedContext, reason string) uint64 {
	t.Helper()
	subject, err := native.MarkSubject(src.Owner, src.Session)
	if err != nil {
		t.Fatalf("the mark subject: %v", err)
	}
	a := native.MarkAnswer{Session: src.Session, Echo: native.MarkEcho{Key: subject, BindingGeneration: src.BindingGeneration, N: src.N, PublicationID: src.PublicationID}}
	if contexts != nil {
		a.Applied = &native.MarkApplied{P: 100, Contexts: contexts}
	} else {
		a.Refused = &native.MarkRefused{Reason: reason}
	}
	return w.store(t, native.LaneMessage{MarkAnswer: &a}, native.LaneKindMarkAnswer, src.Session, native.OwnerWakePrefix+src.Owner, strconv.FormatUint(src.N, 10), src.PublicationID)
}

// endM stores fan-out's answer to the move back's end (m) of sid's mark at n of binding on the
// owner's lane.
func (w *ownerWorld) endM(t *testing.T, sid string, binding, n uint64) uint64 {
	t.Helper()
	a := native.EndAnswer{Session: sid, Echo: native.EndEcho{BindingGeneration: binding, N: n, Case: native.MarkEndCaseM}, Ended: &native.MarkEndReport{Case: native.MarkEndCaseM, N: n}}
	return w.store(t, native.LaneMessage{EndAnswer: &a}, native.LaneKindEndAnswer, sid, native.OwnerWakePrefix+nativeaccounts.RigOwner, strconv.FormatUint(n, 10), native.MarkEndCaseM, strconv.FormatUint(binding, 10))
}

// suspend runs the owner's suspend of sid at n of binding until it returns.
func (w *ownerWorld) suspend(t *testing.T, sid string, binding, n uint64) <-chan error {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		_, err := w.owner.Suspend(testnats.Context(t), sid, binding, n)
		done <- err
	}()
	return done
}

func awaitDone(t *testing.T, what string, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	case <-testnats.Context(t).Done():
		t.Fatalf("%s did not return", what)
	}
}

// ctxID is a context id, 64 lowercase hexadecimal characters, of the digit n.
func ctxID(n int) string {
	return strings.Repeat(strconv.Itoa(n), 64)
}

// The owner stand-in publishes a mark under a fresh 32-hex publication id, its one header, and
// freezes its agent only once fan-out's applied answer shows each context handled up to its last
// copy below P: an answer with a context handled below it leaves the agent awake, and the owner asks
// again with the same N under a fresh id. A refusal leaves the agent awake and ends the suspend.
func TestTheOwnerStandInFreezesOnlyOnceEachCopyIsHandled(t *testing.T) {
	t.Parallel()
	w := startOwnerWorld(t, fanouttest.Options{}, fanouttest.OwnerOptions{})
	const sid = "ses_freeze"
	done := w.suspend(t, sid, 3, 7)
	first, src := w.nextMark(t, sid, 0)
	if src.N != 7 || src.BindingGeneration != 3 || src.Owner != nativeaccounts.RigOwner {
		t.Fatalf("the owner marked %+v, want N 7 of binding 3 by %s", src, nativeaccounts.RigOwner)
	}
	read := w.answer(t, src, []native.MarkAppliedContext{{Context: ctxID(1), LastBelowP: 40, Handled: 40}, {Context: ctxID(2), LastBelowP: 41, Handled: 39}}, "")
	_, again := w.nextMark(t, sid, first)
	if again.N != src.N || again.PublicationID == src.PublicationID {
		t.Fatalf("the owner asked again with %+v after %+v, want the same N under a fresh publication id", again, src)
	}
	w.owner.AwaitRead(t, read)
	if state := w.owner.Agent(sid); state != fanouttest.AgentAwake {
		t.Fatalf("the agent is %v after an answer with a copy unhandled, want awake", state)
	}
	w.answer(t, again, []native.MarkAppliedContext{{Context: ctxID(1), LastBelowP: 40, Handled: 40}, {Context: ctxID(2), LastBelowP: 41, Handled: 41}}, "")
	awaitDone(t, "the suspend of "+sid, done)
	if state := w.owner.Agent(sid); state != fanouttest.AgentFrozen {
		t.Fatalf("the agent is %v once every copy is handled, want frozen", state)
	}

	const refused = "ses_refused"
	done = w.suspend(t, refused, 1, 1)
	_, src = w.nextMark(t, refused, 0)
	w.answer(t, src, nil, native.MarkRefusalFull)
	awaitDone(t, "the suspend of "+refused, done)
	if state := w.owner.Agent(refused); state != fanouttest.AgentAwake {
		t.Fatalf("the agent is %v after a refusal, want awake", state)
	}
}

// The owner stand-in reads its lane through its own durable by pull, holding no subscription on the
// lane, and acknowledges each message it takes. It refuses a lane message that carries a direct-get
// header, and one whose Nats-Msg-Id is neither fan-out's lane message id nor the role service's
// envoy-roles form, acting on neither; it takes a role service's message. It resumes its frozen
// agent on fan-out's answer of an end (m), which it did not write. Where no answer comes, it asks
// again with the same N, unless set never to ask again for that N.
func TestTheOwnerStandInReadsItsLaneByPull(t *testing.T) {
	t.Parallel()
	w := startOwnerWorld(t, fanouttest.Options{}, fanouttest.OwnerOptions{AnswerWait: 2 * time.Second, NeverRetry: []uint64{9}})
	const sid = "ses_lane_pull"
	done := w.suspend(t, sid, 2, 5)
	first, src := w.nextMark(t, sid, 0)
	second, again := w.nextMark(t, sid, first)
	if again.N != src.N || again.PublicationID == src.PublicationID {
		t.Fatalf("the owner asked again with %+v where %+v drew no answer, want the same N under a fresh publication id", again, src)
	}
	w.answer(t, again, []native.MarkAppliedContext{{Context: ctxID(1), LastBelowP: 3, Handled: 3}}, "")
	awaitDone(t, "the suspend of "+sid, done)
	if state := w.owner.Agent(sid); state != fanouttest.AgentFrozen {
		t.Fatalf("the agent is %v, want frozen", state)
	}

	body, err := native.EncodeLaneMessage(native.LaneMessage{EndAnswer: &native.EndAnswer{Session: sid, Echo: native.EndEcho{BindingGeneration: 2, N: 5, Case: native.MarkEndCaseM}, Ended: &native.MarkEndReport{Case: native.MarkEndCaseM, N: 5}}})
	if err != nil {
		t.Fatalf("encode an end (m) answer: %v", err)
	}
	validID := native.LaneMsgID(w.key, native.LaneKindEndAnswer, "forged")
	directGet := w.storeRaw(t, natsgo.Header{jetstream.MsgIDHeader: []string{validID}, "Nats-Stream": []string{bus.Stream}}, body)
	badID := w.storeRaw(t, natsgo.Header{jetstream.MsgIDHeader: []string{"envoy-fanout:forged"}}, body)
	role := w.storeRaw(t, natsgo.Header{jetstream.MsgIDHeader: []string{"envoy-roles:role_wake:" + strings.Repeat("e", 64)}}, []byte(`{"v":1}`))
	w.owner.AwaitRead(t, role)
	if state := w.owner.Agent(sid); state != fanouttest.AgentFrozen {
		t.Fatalf("the agent is %v after forged end (m) answers, want frozen", state)
	}
	var refused []uint64
	for _, r := range w.owner.Refused() {
		refused = append(refused, r.Seq)
	}
	if !slices.Equal(refused, []uint64{directGet, badID}) {
		t.Fatalf("the owner refused %+v, want the messages at %d and %d", w.owner.Refused(), directGet, badID)
	}
	if taken := w.owner.RoleMessages(); !slices.Equal(taken, []uint64{role}) {
		t.Fatalf("the owner took the role service's messages %v, want %d", taken, role)
	}
	resume := w.endM(t, sid, 2, 5)
	w.owner.AwaitRead(t, resume)
	if state := w.owner.Agent(sid); state != fanouttest.AgentAwake {
		t.Fatalf("the agent is %v after fan-out's end (m) answer, want resumed", state)
	}
	lane := native.OwnerWakePrefix + nativeaccounts.RigOwner
	if held := testnats.Subscriptions(t, w.owner.Conn(), lane); len(held) != 0 {
		t.Fatalf("the owner holds the subscriptions %v on its lane, want none", held)
	}
	consumer, err := w.ops.JetStream(bus.Stream).Consumer(testnats.Context(t), bus.Stream, nativeaccounts.OwnerLaneDurable(nativeaccounts.RigOwner))
	if err != nil {
		t.Fatalf("read the owner's lane durable: %v", err)
	}
	if info := consumer.CachedInfo(); info.AckFloor.Stream != resume || info.NumAckPending != 0 {
		t.Fatalf("the lane durable's acknowledged floor is %d with %d pending, want every message to %d acknowledged", info.AckFloor.Stream, info.NumAckPending, resume)
	}

	const never = "ses_never_retry"
	ctx, cancel := context.WithTimeout(testnats.Context(t), 6*time.Second)
	defer cancel()
	if _, err := w.owner.Suspend(ctx, never, 1, 9); !errors.Is(err, fanouttest.ErrNoAnswer) {
		t.Fatalf("a suspend at an N never asked again answered %v, want %v", err, fanouttest.ErrNoAnswer)
	}
	w.nextMark(t, never, second)
	subject := natsSubject(t, never)
	if status, err := w.ops.Leader(bus.Stream).StreamStatus(testnats.Context(t), bus.Stream, subject); err != nil || status.Subjects[subject] != 1 {
		t.Fatalf("%s holds %v marks of %s, %v; want one", bus.Stream, status.Subjects, never, err)
	}
}

func natsSubject(t *testing.T, sid string) string {
	t.Helper()
	subject, err := native.MarkSubject(nativeaccounts.RigOwner, sid)
	if err != nil {
		t.Fatalf("the mark subject of %s: %v", sid, err)
	}
	return subject
}

// endKey reads sid's end key at envoy_session_ends' leader as the operator.
func (w *ownerWorld) endKey(t *testing.T, sid string) (bus.SubjectMessage, error) {
	t.Helper()
	return w.ops.Leader("KV_"+native.EndsBucket).LastBySubject(testnats.Context(t), "KV_"+native.EndsBucket, "$KV."+native.EndsBucket+"."+native.EndKeyPrefix+nativeaccounts.RigOwner+"."+sid)
}

// At fan-out's restore wake the owner stand-in puts its last intent again for each session whose
// mark it ended within the age of the oldest admitted backup: the end key of a session it ended
// within that age, never one it ended before it, and, for a session it marked again after its end,
// the later mark, never the older end. An owner set never to resume keeps its agent frozen at an end
// (m) answer.
func TestTheOwnerStandInRePutsItsLastIntentAtARestoreWake(t *testing.T) {
	t.Parallel()
	var (
		mu  sync.Mutex
		now = time.Now()
	)
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	setBack := func(d time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		now = now.Add(-d)
	}
	w := startOwnerWorld(t, fanouttest.Options{}, fanouttest.OwnerOptions{OldestBackup: time.Hour, Now: clock, NeverResume: true})
	freeze := func(sid string, n uint64, after uint64) uint64 {
		done := w.suspend(t, sid, 1, n)
		seq, src := w.nextMark(t, sid, after)
		w.answer(t, src, []native.MarkAppliedContext{{Context: ctxID(1), LastBelowP: 2, Handled: 2}}, "")
		awaitDone(t, "the suspend of "+sid, done)
		return seq
	}
	end := func(sid string, kind string, n uint64) uint64 {
		put, err := w.owner.End(testnats.Context(t), sid, kind, 1, n)
		if err != nil {
			t.Fatalf("the owner's end (%s) of %s: %v", kind, sid, err)
		}
		return put.Seq
	}
	const old, recent, later = "ses_ended_long_ago", "ses_ended_recently", "ses_marked_again"
	freeze(old, 1, 0)
	setBack(2 * time.Hour)
	oldEnd := end(old, native.MarkEndCaseB, 1)
	setBack(-2 * time.Hour)
	freeze(recent, 1, 0)
	recentEnd := end(recent, native.MarkEndCaseA, 1)
	first := freeze(later, 1, 0)
	laterEnd := end(later, native.MarkEndCaseA, 1)
	remarked := freeze(later, 2, first)

	wake := w.store(t, native.LaneMessage{MarksRestored: &native.MarksRestored{Bucket: native.MarksBucket, StreamID: "restored-marks"}},
		native.LaneKindMarksRestored, native.OwnerWakePrefix+nativeaccounts.RigOwner, native.MarksBucket, "restored-marks")
	w.owner.AwaitRead(t, wake)
	again := testwait.Until(t, "the owner's end of "+recent+" put again", func() (bus.SubjectMessage, bool) {
		msg, err := w.endKey(t, recent)
		return msg, err == nil && msg.Sequence > recentEnd
	})
	if end, err := native.DecodeMarkEnd(again.Data); err != nil || end.Kind != native.MarkEndCaseA || end.N != 1 {
		t.Fatalf("the end of %s put again holds %+v, %v; want end (a) at N 1", recent, end, err)
	}
	seq, src := w.nextMark(t, later, remarked)
	if src.N != 2 {
		t.Fatalf("the owner put %+v again for %s, want its later mark at N 2", src, later)
	}
	for sid, put := range map[string]uint64{old: oldEnd, later: laterEnd} {
		if msg, err := w.endKey(t, sid); err != nil || msg.Sequence != put {
			t.Fatalf("%s's end key is at %d, %v; want the end at %d alone", sid, msg.Sequence, err, put)
		}
	}
	if msg, err := w.ops.Leader(bus.Stream).LastBySubject(testnats.Context(t), bus.Stream, natsSubject(t, later)); err != nil || msg.Sequence != seq {
		t.Fatalf("%s's last mark is at %d, %v; want the mark put again at %d", later, msg.Sequence, err, seq)
	}

	w.owner.AwaitRead(t, w.endM(t, later, 1, 2))
	if state := w.owner.Agent(later); state != fanouttest.AgentFrozen {
		t.Fatalf("the agent of an owner set never to resume is %v after an end (m) answer, want frozen", state)
	}
}

// An owner's end key that a full envoy_session_ends refuses is put again once room frees: the
// owner keeps the end, and puts it under a fresh publication id until the stream stores it.
func TestAnEndKeyRefusedFullIsPutAgain(t *testing.T) {
	t.Parallel()
	w := startOwnerWorld(t, fanouttest.Options{EndsMaxBytes: 4096}, fanouttest.OwnerOptions{EndRetry: 200 * time.Millisecond})
	ends := "KV_" + native.EndsBucket
	js := w.ops.JetStream(ends)
	var fillers []uint64
	for i := 0; ; i++ {
		ack, err := js.Publish(testnats.Context(t), "$KV."+native.EndsBucket+".fill."+strconv.Itoa(i), []byte(strings.Repeat("f", 100)))
		var apiErr *jetstream.APIError
		if errors.As(err, &apiErr) && apiErr.ErrorCode == 10077 {
			break
		}
		if err != nil || i > 100 {
			t.Fatalf("fill %s to its byte limit: %v after %d keys", ends, err, i)
		}
		fillers = append(fillers, ack.Sequence)
	}
	const sid = "ses_end_full"
	type ended struct {
		put fanouttest.EndPut
		err error
	}
	done := make(chan ended, 1)
	go func() {
		put, err := w.owner.End(testnats.Context(t), sid, native.MarkEndCaseA, 4, 2)
		done <- ended{put, err}
	}()
	testwait.Until(t, "the full bucket to refuse the owner's end key", func() (int, bool) {
		refused := w.owner.EndsRefusedFull(sid)
		return refused, refused > 0
	})
	if _, err := w.endKey(t, sid); !errors.Is(err, bus.ErrNoMessage) {
		t.Fatalf("the end key refused full reads %v, want no message", err)
	}
	stream, err := js.Stream(testnats.Context(t), ends)
	if err != nil {
		t.Fatalf("read %s: %v", ends, err)
	}
	for _, seq := range fillers[:3] {
		if err := stream.DeleteMsg(testnats.Context(t), seq); err != nil {
			t.Fatalf("free room in %s: %v", ends, err)
		}
	}
	var got ended
	select {
	case got = <-done:
	case <-testnats.Context(t).Done():
		t.Fatalf("the owner's end did not land once room freed")
	}
	msg, err := w.endKey(t, sid)
	if got.err != nil || err != nil || msg.Sequence != got.put.Seq || got.put.RefusedFull < 1 {
		t.Fatalf("the end landed as %+v, %v, and reads at %d, %v; want it stored after a full refusal", got.put, got.err, msg.Sequence, err)
	}
	if end, err := native.DecodeMarkEnd(msg.Data); err != nil || end != (native.MarkEnd{Kind: native.MarkEndCaseA, N: 2, Actor: fanouttest.OwnerActor, BindingGeneration: 4}) {
		t.Fatalf("the end key holds %+v, %v", end, err)
	}
	header := natsgo.Header(msg.Header)
	if id := header.Get(jetstream.MsgIDHeader); len(header) != 1 || len(id) != 32 || strings.Trim(id, "0123456789abcdef") != "" {
		t.Fatalf("the end key carries the headers %v, want a fresh 32-hex Nats-Msg-Id alone", msg.Header)
	}
}

// A stopped owner reads its lane no more: a wake stored after its stop waits in its durable, and
// the next owner of its token, started later, reads that wake and not the one the first owner took.
func TestAStoppedOwnersLaneWaitsForTheNextOwner(t *testing.T) {
	t.Parallel()
	const sid = "ses_stopped_owner"
	w := startOwnerWorld(t, fanouttest.Options{}, fanouttest.OwnerOptions{})
	wake := func(at time.Time) uint64 {
		t.Helper()
		return w.store(t, native.LaneMessage{MarkedMail: &native.MarkedMail{Session: sid, OldestWaitingAt: at}}, native.LaneKindMarkedMail, sid, at.String())
	}
	first := wake(time.Now().UTC().Truncate(time.Millisecond))
	w.owner.AwaitRead(t, first)
	w.owner.Stop()
	second := wake(time.Now().UTC().Truncate(time.Millisecond).Add(time.Second))
	for until := time.Now().Add(2 * time.Second); time.Now().Before(until); time.Sleep(100 * time.Millisecond) {
		if got := w.owner.Wakes(sid); got != 1 {
			t.Fatalf("the stopped owner read %d wakes of %s, want the one stored before its stop", got, sid)
		}
	}
	next := fanouttest.NewOwner(t, w.rig, 1, fanouttest.OwnerOptions{})
	next.AwaitRead(t, second)
	if got := next.Wakes(sid); got != 1 {
		t.Fatalf("the next owner read %d wakes of %s, want the one stored after the first owner's stop", got, sid)
	}
}

// The owner stand-in records when it first accepted each wake from its lane, on the wall clock as it
// reads it, whatever its Now option says: a wake stored while the owner was stopped is received when
// the next owner reads it, however promptly fan-out stored it, and the stopped owner records no
// receipt of it. Each receipt belongs to its own lane sequence. A forged message whose body is a
// wake, and a message that is no wake, record none.
func TestAWakeReceiptIsTheOwnersFirstAcceptedRead(t *testing.T) {
	t.Parallel()
	w := startOwnerWorld(t, fanouttest.Options{}, fanouttest.OwnerOptions{})
	const prompt, paused = "ses_receipt_prompt", "ses_receipt_paused"
	wake := func(sid string) (uint64, []byte) {
		t.Helper()
		m := native.LaneMessage{MarkedMail: &native.MarkedMail{Session: sid, OldestWaitingAt: time.Now().UTC().Truncate(time.Millisecond)}}
		body, err := native.EncodeLaneMessage(m)
		if err != nil {
			t.Fatalf("encode the wake of %s: %v", sid, err)
		}
		return w.store(t, m, native.LaneKindMarkedMail, sid, m.MarkedMail.OldestWaitingAt.String()), body
	}
	storedAt := func(seq uint64) time.Time {
		t.Helper()
		msg, err := w.ops.Leader(bus.Stream).NextBySubject(testnats.Context(t), bus.Stream, ">", seq)
		if err != nil || msg.Sequence != seq {
			t.Fatalf("read %s's message at %d at its leader: %+v, %v", bus.Stream, seq, msg.Sequence, err)
		}
		return msg.Time
	}

	before := time.Now()
	first, _ := wake(prompt)
	w.owner.AwaitRead(t, first)
	if got, ok := w.owner.WakeReceivedAt(first); !ok || got.Before(before) || got.After(time.Now()) {
		t.Fatalf("the owner's receipt of the wake at %d is %s, %v; want one taken while it read the wake, after %s", first, got, ok, before)
	}

	w.owner.Stop()
	held, body := wake(paused)
	const pause = 2 * time.Second
	testwait.Span(t, pause, "the stopped owner's lane holds the wake")
	restarted := time.Now()
	next := fanouttest.NewOwner(t, w.rig, 1, fanouttest.OwnerOptions{Now: func() time.Time { return time.Now().Add(-time.Hour) }})
	next.AwaitRead(t, held)
	received, ok := next.WakeReceivedAt(held)
	if !ok || received.Before(restarted) {
		t.Fatalf("the next owner's receipt of the wake at %d is %s, %v; want its own read, after it started at %s", held, received, ok, restarted)
	}
	if stored := storedAt(held); received.Sub(stored) < pause {
		t.Fatalf("the wake at %d was stored at %s and received at %s, %s later; want the receipt at least the %s the owner was stopped after the storage", held, stored, received, received.Sub(stored), pause)
	}
	if got, ok := w.owner.WakeReceivedAt(held); ok {
		t.Fatalf("the stopped owner holds a receipt %s of the wake at %d, which it never read", got, held)
	}
	if got, ok := next.WakeReceivedAt(first); ok {
		t.Fatalf("the next owner holds a receipt %s of the wake at %d, which the first owner read", got, first)
	}

	directGet := w.storeRaw(t, natsgo.Header{jetstream.MsgIDHeader: []string{native.LaneMsgID(w.key, native.LaneKindMarkedMail, "forged")}, "Nats-Stream": []string{bus.Stream}}, body)
	badID := w.storeRaw(t, natsgo.Header{jetstream.MsgIDHeader: []string{"envoy-fanout:forged"}}, body)
	otherKind := w.storeRaw(t, natsgo.Header{jetstream.MsgIDHeader: []string{native.LaneMsgID(w.key, native.LaneKindMarkAnswer, "forged")}}, body)
	role := w.storeRaw(t, natsgo.Header{jetstream.MsgIDHeader: []string{"envoy-roles:role_wake:" + strings.Repeat("e", 64)}}, []byte(`{"v":1}`))
	next.AwaitRead(t, role)
	for _, seq := range []uint64{directGet, badID, otherKind, role} {
		if got, ok := next.WakeReceivedAt(seq); ok {
			t.Fatalf("the owner holds a receipt %s of the message at %d, which is no wake it took", got, seq)
		}
	}
	if got := next.Wakes(paused); got != 1 {
		t.Fatalf("the next owner read %d wakes of %s, want the one fan-out stored, not the forged ones", got, paused)
	}
}
