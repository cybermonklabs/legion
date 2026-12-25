//go:build natslive

// The mark step's record put against a scripted marks store: a wrapper of the partition's adapter
// (MarksHooks.MarkStore) that answers a session's record puts as the test's script says, which no
// server gives on demand, and logs what the step asks of the store for that session.

package scan_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// What the step asks of the scripted store for a session: a first record put (Write), a resend
// (PutRecordAgain), and a leader read of the record (Record).
const (
	askedWrite = "write"
	askedAgain = "again"
	askedRead  = "read"
)

// writeAnswer is how the scripted store answers a session's first record put of a mark, given the
// partition's adapter.
type writeAnswer func(ctx context.Context, adapter scan.MarkStore, owner *store.Owner, w store.MarkWrite) (store.WriteResult, error)

// copyOnly writes the mark's copy, as the adapter does first, then sends no record put and answers
// result, as a put whose answer timed out before it reached the stream; then, where set, runs
// before it answers.
func copyOnly(result store.WriteResult, then func(context.Context) error) writeAnswer {
	return func(ctx context.Context, _ scan.MarkStore, owner *store.Owner, w store.MarkWrite) (store.WriteResult, error) {
		if _, err := owner.WriteOwnKey(ctx, native.MarkCopyKeyPrefix+w.Session, w.Copy, w.CopyLast); err != nil {
			return nil, err
		}
		if then != nil {
			if err := then(ctx); err != nil {
				return nil, err
			}
		}
		return result, nil
	}
}

// landedAs makes the adapter's own write, the copy and the record put, and answers result in place
// of the put's answer, as a put that landed and whose answer was lost.
func landedAs(result store.WriteResult) writeAnswer {
	return func(ctx context.Context, adapter scan.MarkStore, owner *store.Owner, w store.MarkWrite) (store.WriteResult, error) {
		if _, err := adapter.Write(ctx, owner, w); err != nil {
			return nil, err
		}
		return result, nil
	}
}

// nothingWritten writes nothing and answers result, as a marks store that takes no write.
func nothingWritten(result store.WriteResult) writeAnswer {
	return func(context.Context, scan.MarkStore, *store.Owner, store.MarkWrite) (store.WriteResult, error) {
		return result, nil
	}
}

// putScript is how the scripted store answers one session: write answers its first record put, the
// adapter's every later one; again answers each resend in turn, a nil entry and each resend past
// them the adapter's, but every, where set, answers each resend past them until land.
type putScript struct {
	write writeAnswer
	again []store.WriteResult
	every store.WriteResult

	mu      sync.Mutex
	asked   []string
	writes  int
	resends int
	adapter scan.MarkStore
	owner   *store.Owner
	kept    store.MarkWrite
}

// log notes what the step asked; s.mu is held.
func (s *putScript) log(asked string) { s.asked = append(s.asked, asked) }

// afterWrite is what the step asked of the store for the session after its first record put.
func (s *putScript) afterWrite() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := slices.Index(s.asked, askedWrite); i >= 0 {
		return slices.Clone(s.asked[i+1:])
	}
	return nil
}

// count is how many times the step asked what.
func (s *putScript) count(what string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, asked := range s.asked {
		if asked == what {
			n++
		}
	}
	return n
}

// land sends the session's first record put, which copyOnly or nothingWritten kept unsent, through
// the adapter, as a put held past its timeout lands, and leaves every later resend to the adapter.
func (s *putScript) land(ctx context.Context) error {
	s.mu.Lock()
	adapter, owner, w := s.adapter, s.owner, s.kept
	s.every = nil
	s.mu.Unlock()
	if adapter == nil {
		return errors.New("the session's first record put was never asked for")
	}
	result, err := adapter.PutRecordAgain(ctx, owner, w, w.RecordLast)
	if err != nil {
		return err
	}
	if _, stored := result.(store.Stored); !stored {
		return fmt.Errorf("the kept record put was answered %+v, want it stored", result)
	}
	return nil
}

// putScripts are the scripted store's scripts, by session.
type putScripts struct {
	mu        sync.Mutex
	bySession map[string]*putScript
}

func newPutScripts() *putScripts { return &putScripts{bySession: map[string]*putScript{}} }

// set scripts sid's record puts, and returns the script.
func (p *putScripts) set(sid string, s *putScript) *putScript {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.bySession[sid] = s
	return s
}

func (p *putScripts) of(sid string) *putScript {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.bySession[sid]
}

// hooks are the marks hooks that wrap a partition's adapter in the scripted store.
func (p *putScripts) hooks() scan.MarksHooks {
	return scan.MarksHooks{MarkStore: func(_ uint32, adapter scan.MarkStore) scan.MarkStore {
		return scriptedStore{MarkStore: adapter, scripts: p}
	}}
}

// scriptedStore is the partition's marks store adapter, with each scripted session's record puts
// answered as its script says.
type scriptedStore struct {
	scan.MarkStore
	scripts *putScripts
}

func (s scriptedStore) Record(ctx context.Context, sid string) (store.Record, error) {
	if script := s.scripts.of(sid); script != nil {
		script.mu.Lock()
		script.log(askedRead)
		script.mu.Unlock()
	}
	return s.MarkStore.Record(ctx, sid)
}

func (s scriptedStore) Write(ctx context.Context, owner *store.Owner, w store.MarkWrite) (store.WriteResult, error) {
	script := s.scripts.of(w.Session)
	if script == nil {
		return s.MarkStore.Write(ctx, owner, w)
	}
	script.mu.Lock()
	script.log(askedWrite)
	script.writes++
	answer := script.write
	if script.writes > 1 {
		answer = nil
	} else {
		script.adapter, script.owner, script.kept = s.MarkStore, owner, w
	}
	script.mu.Unlock()
	if answer == nil {
		return s.MarkStore.Write(ctx, owner, w)
	}
	return answer(ctx, s.MarkStore, owner, w)
}

func (s scriptedStore) PutRecordAgain(ctx context.Context, owner *store.Owner, w store.MarkWrite, expected uint64) (store.WriteResult, error) {
	script := s.scripts.of(w.Session)
	if script == nil {
		return s.MarkStore.PutRecordAgain(ctx, owner, w, expected)
	}
	script.mu.Lock()
	script.log(askedAgain)
	script.resends++
	var result store.WriteResult
	switch i := script.resends - 1; {
	case i < len(script.again):
		result = script.again[i]
	default:
		result = script.every
	}
	script.mu.Unlock()
	if result == nil {
		return s.MarkStore.PutRecordAgain(ctx, owner, w, expected)
	}
	return result, nil
}

// The refusals and losses a scripted put answers.
var (
	errAnswerLost = errors.New("the record put's answer was lost")
	fullRefusal   = store.Refused{Reason: store.Reason{Code: 10077, Description: "maximum bytes exceeded"}}
)

// putRecord stores rec at sid's record key of envoy_session_marks as the operator, as a write of
// another owner, or of a deposed one, lands there.
func (w *marksWorld) putRecord(ctx context.Context, sid string, rec native.MarkRecord) error {
	value, err := native.EncodeMarkRecord(rec)
	if err != nil {
		return err
	}
	_, err = w.ops.JetStream("KV_"+native.MarksBucket).Publish(ctx, "$KV."+native.MarksBucket+"."+native.MarkRecordKeyPrefix+sid, value)
	return err
}

// standingRecord is a record of the rig's owner of N n at binding 1, of the mark at seq, as another
// owner wrote it.
func standingRecord(notifications string, n, seq uint64) native.MarkRecord {
	return native.MarkRecord{
		Owner: nativeaccounts.RigOwner, Actor: fanouttest.OwnerActor, BindingGeneration: 1, N: n, PublicationID: hexOf([]byte{byte(n), 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}),
		Lane: native.OwnerWakePrefix + nativeaccounts.RigOwner, Source: native.MarkPosition{StreamID: notifications, Seq: seq},
		MarkedAt: time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC), Version: 1, Term: native.MarkTerm{Counter: 1, StreamID: "FANOUT-OTHER"},
	}
}

// writtenBack is the mark a start's reconcile wrote back for a session: the rig's owner's N 1 at
// binding 1, of the mark at seq.
func writtenBack(notifications string, seq uint64) native.MarkPending {
	return native.MarkPending{
		Owner: nativeaccounts.RigOwner, Actor: fanouttest.OwnerActor, BindingGeneration: 1, N: 1, PublicationID: hexOf(make([]byte, 16)),
		Lane: native.OwnerWakePrefix + nativeaccounts.RigOwner, Source: native.MarkPosition{StreamID: notifications, Seq: seq},
		MarkedAt: time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC),
	}
}

// deposedCreate is the record the deposed owner's create of m writes, which lands after a reconcile
// wrote m back.
func deposedCreate(m native.MarkPending) native.MarkRecord {
	return native.MarkRecord{
		Owner: m.Owner, Actor: m.Actor, BindingGeneration: m.BindingGeneration, N: m.N, PublicationID: m.PublicationID,
		Lane: m.Lane, Source: m.Source, MarkedAt: m.MarkedAt, Version: 1, Term: native.MarkTerm{Counter: 1, StreamID: "FANOUT-DEPOSED"},
	}
}

// setWrittenBack sets sid's view on p pending on the written-back m at revision 0, as a reconcile
// sets it, and waits until the partition holds it.
func setWrittenBack(t *testing.T, p *scan.Partition, sid string, m native.MarkPending) {
	t.Helper()
	at := protocol.Position{StreamID: m.Source.StreamID, Seq: m.Source.Seq}
	p.SetMarkView(sid, protocol.PendingView{Kind: marks.PendingWrittenBack{Mark: m}}, &at)
	testwait.Until(t, "the written-back view of "+sid+" to stand pending", func() (marks.Pending, bool) {
		pending := p.MarkPending(sid)
		_, ok := pending.(marks.PendingWrittenBack)
		return pending, ok
	})
}

// awaitRegistered waits until c's mailbox holds its registration marker, so the partition's heads
// view holds the context before a mark of its session.
func (w *marksWorld) awaitRegistered(t *testing.T, c *fanouttest.HeadContext) {
	t.Helper()
	testwait.Until(t, "the registration marker in "+c.SID+"/"+c.Ctx+"'s mailbox", func() (bool, bool) {
		for _, msg := range fanouttest.ApplicationMailboxItems(t, w.messagesOn(t, native.MailboxStream, mailbox(t, c))) {
			if msg.Header[native.HeaderMarker] != nil && msg.Header[native.HeaderMarker][0] == native.MarkerRegistration {
				return true, true
			}
		}
		return false, false
	})
}

// advanceUntil advances fake by step at each read until read holds, so a step that waits on the
// owner's clock, a put's resend among them, goes on.
func advanceUntil[T any](t *testing.T, fake *clocktest.Fake, step time.Duration, what string, read func() (T, bool)) T {
	t.Helper()
	return testwait.Until(t, what, func() (T, bool) {
		fake.Advance(step)
		return read()
	})
}

// A record put whose answer is unknown is settled only by sending it again, byte for byte, never by
// a leader read alone: a resend's acknowledgement applies the mark; a 10071 is the one answer read
// at the leader after it, which applies the mark where the record holds the put's bytes, and
// otherwise settles the put lost and decides the mark again from the record it shows; a full
// refusal answers refused: full with the copy set back; a held-back put, another refusal, a
// timeout and a 10164 are each sent again with no read; and the owner's stop ends the resends. The
// written-back mark's end (m), and an end over a written-back pending view, settle the same way.
func TestATimedOutPutIsSettledOnlyByItsAnswer(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	fake := clocktest.New(time.Now())
	scripts := newPutScripts()
	var registered []*fanouttest.HeadContext
	owned := func(prefix string) string {
		sid := w.sessionIn(t, prefix, 0)
		registered = append(registered, w.owned(t, sid, ctxN(1), 1))
		return sid
	}
	unknown := store.Unknown{Err: errAnswerLost}
	ack, landed, later, full := owned("ses_ack"), owned("ses_landed"), owned("ses_later"), owned("ses_full")
	resent := map[string]store.WriteResult{
		owned("ses_held_back"): store.HeldBack{Reason: store.Reason{Code: 10210, Description: "too many inflight atomic publish requests"}},
		owned("ses_refused"):   store.Refused{Reason: store.Reason{Code: 10176, Description: "invalid batch id"}},
		owned("ses_timeout"):   store.Unknown{Err: context.DeadlineExceeded},
		owned("ses_in_flight"): store.Unknown{Err: &jetstream.APIError{Code: 400, ErrorCode: 10164, Description: "wrong last sequence"}},
	}
	stopped := owned("ses_stopped")
	pendingEnd := owned("ses_pending_end")
	endedM := w.sessionIn(t, "ses_ended_m", 0)
	owner := fanouttest.NewOwner(t, w.rig, 2, fanouttest.OwnerOptions{})

	scripts.set(ack, &putScript{write: copyOnly(unknown, nil)})
	scripts.set(landed, &putScript{write: landedAs(unknown)})
	laterRecord := standingRecord(w.notifications, 5, 1)
	scripts.set(later, &putScript{write: copyOnly(unknown, func(ctx context.Context) error { return w.putRecord(ctx, later, laterRecord) })})
	scripts.set(full, &putScript{write: copyOnly(unknown, nil), again: []store.WriteResult{fullRefusal}})
	for sid, answer := range resent {
		scripts.set(sid, &putScript{write: copyOnly(unknown, nil), again: []store.WriteResult{answer}})
	}
	scripts.set(stopped, &putScript{write: copyOnly(unknown, nil), every: unknown})
	endedMark := writtenBack(w.notifications, 1)
	scripts.set(endedM, &putScript{write: copyOnly(unknown, func(ctx context.Context) error { return w.putRecord(ctx, endedM, deposedCreate(endedMark)) })})
	pendingMark := writtenBack(w.notifications, 1)
	scripts.set(pendingEnd, &putScript{write: copyOnly(unknown, func(ctx context.Context) error { return w.putRecord(ctx, pendingEnd, deposedCreate(pendingMark)) })})

	loop := marksOn()
	release := holdEndReader(loop)
	cfg := w.marksConfig("fanout-a", loop)
	cfg.Clock, cfg.CheckpointEvery, cfg.MarksHooks = fake, 100*time.Millisecond, scripts.hooks()
	a := w.activate(t, 0, cfg, 0)
	t.Cleanup(release)
	awaitGate(t, a.Partition)
	for _, c := range registered {
		w.awaitRegistered(t, c)
	}
	setWrittenBack(t, a.Partition, endedM, endedMark)
	setWrittenBack(t, a.Partition, pendingEnd, pendingMark)
	if _, err := owner.End(within(t, 10*time.Second), pendingEnd, native.MarkEndCaseA, 1, 1); err != nil {
		t.Fatalf("the owner's end (a) of %s's N 1: %v", pendingEnd, err)
	}

	ids := map[string]string{}
	for _, sid := range append([]string{ack, landed, later, full, stopped, endedM, pendingEnd}, mapKeys(resent)...) {
		ids[sid], _ = w.mark(t, sid, 1, 1)
	}
	answers := advanceUntil(t, fake, time.Second, "an answer to each mark but the one whose resends never settle", func() (map[string]native.MarkAnswer, bool) {
		got := map[string]native.MarkAnswer{}
		for sid, id := range ids {
			if a, _, ok := w.answerTo(t, sid, id); ok && sid != stopped {
				got[sid] = a
			}
		}
		return got, len(got) == len(ids)-1
	})

	requireAsked := func(sid, what string, want ...string) {
		t.Helper()
		if got := scripts.of(sid).afterWrite(); !slices.Equal(got, want) {
			t.Errorf("%s: after the first put the step asked %v of the store, want %v", what, got, want)
		}
	}
	requireApplied := func(sid, what string) {
		t.Helper()
		if a := answers[sid]; a.Applied == nil {
			t.Errorf("%s: the mark is answered %+v, want applied", what, a)
		}
		if rec, _, ok := w.record(t, sid); !ok || rec.N != 1 || rec.Ended != nil {
			t.Errorf("%s: the record is %+v (found %t), want the mark's N 1 standing", what, rec, ok)
		}
	}
	requireApplied(ack, "a resend acknowledged")
	requireAsked(ack, "a resend acknowledged", askedAgain)
	requireApplied(landed, "a 10071 whose read shows the put's bytes")
	requireAsked(landed, "a 10071 whose read shows the put's bytes", askedAgain, askedRead)

	if a := answers[later]; a.Stale == nil || a.Stale.StandingN != laterRecord.N {
		t.Errorf("a 10071 whose read shows a later record: the mark is answered %+v, want stale below the standing N %d", a, laterRecord.N)
	}
	if got := scripts.of(later).afterWrite(); len(got) < 2 || !slices.Equal(got[:2], []string{askedAgain, askedRead}) || scripts.of(later).count(askedAgain) != 1 {
		t.Errorf("a 10071 whose read shows a later record: after the first put the step asked %v, want one resend and the read after it, then no resend: the put is settled lost", got)
	}
	if rec, _, ok := w.record(t, later); !ok || rec.N != laterRecord.N || rec.PublicationID != laterRecord.PublicationID {
		t.Errorf("a 10071 whose read shows a later record: the record is %+v (found %t), want that later record unchanged", rec, ok)
	}

	if a := answers[full]; a.Refused == nil || a.Refused.Reason != native.MarkRefusalFull {
		t.Errorf("a full refusal of the resend: the mark is answered %+v, want refused: full", a)
	}
	requireAsked(full, "a full refusal of the resend", askedAgain)
	if c, ok := w.copyOf(t, full); ok {
		t.Errorf("a full refusal of the resend: the copy holds %+v, want it set back to none", c)
	}
	if rec, _, ok := w.record(t, full); ok {
		t.Errorf("a full refusal of the resend: the record %+v stands, want none", rec)
	}

	for sid, answer := range resent {
		what := "a resend answered " + resultName(answer)
		requireApplied(sid, what)
		requireAsked(sid, what, askedAgain, askedAgain)
	}

	if a := answers[endedM]; a.Refused == nil || a.Refused.Reason != native.MarkRefusalNotOwner {
		t.Errorf("the written-back mark's end (m), lost to the deposed create: the mark is answered %+v, want refused: not_owner", a)
	}
	if got := scripts.of(endedM).afterWrite(); len(got) < 2 || !slices.Equal(got[:2], []string{askedAgain, askedRead}) || scripts.of(endedM).count(askedAgain) != 1 {
		t.Errorf("the written-back mark's end (m), lost to the deposed create: after the first put the step asked %v, want one resend and the read after it", got)
	}
	if rec, _, ok := w.record(t, endedM); !ok || rec.Ended == nil || rec.Ended.Case != native.MarkEndCaseM || rec.PublicationID != endedMark.PublicationID {
		t.Errorf("the written-back mark's end (m), lost to the deposed create: the record is %+v (found %t), want the deposed create ended (m)", rec, ok)
	}

	if a := answers[pendingEnd]; a.Ended == nil || *a.Ended != (native.MarkEndReport{Case: native.MarkEndCaseA, N: 1}) {
		t.Errorf("an end over a written-back pending view, lost to the deposed create: the mark is answered %+v, want ended by the owner's end (a) at N 1", a)
	}
	if rec, _, ok := w.record(t, pendingEnd); !ok || rec.Ended == nil || rec.Ended.Case != native.MarkEndCaseA || rec.PublicationID != pendingMark.PublicationID {
		t.Errorf("an end over a written-back pending view, lost to the deposed create: the record is %+v (found %t), want the deposed create ended by the stored end (a)", rec, ok)
	}

	script := scripts.of(stopped)
	advanceUntil(t, fake, time.Second, "the put whose answers stay unknown to be sent again", func() (int, bool) {
		n := script.count(askedAgain)
		return n, n >= 2
	})
	if reads := script.count(askedRead); reads != 1 {
		t.Errorf("a put whose resends stay unknown: the step read the record %d times, want once, before its first put", reads)
	}
	a.stop()
	sent := script.count(askedAgain)
	for range 10 {
		fake.Advance(time.Minute)
		time.Sleep(50 * time.Millisecond)
	}
	if again := script.count(askedAgain); again != sent {
		t.Errorf("after the owner's stop the put was sent again %d more times, want none", again-sent)
	}
	if _, _, ok := w.answerTo(t, stopped, ids[stopped]); ok {
		t.Errorf("a put whose resends never settled is answered")
	}
}

// resultName names a scripted answer for a test's message.
func resultName(r store.WriteResult) string {
	switch r := r.(type) {
	case store.HeldBack:
		return "held back"
	case store.Refused:
		return "refused " + r.Reason.Description
	case store.Unknown:
		return "unknown, " + r.Err.Error()
	}
	return "stored"
}

func mapKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// A record put that lands after part (2)'s batch bound sets the session's view: the bound settles
// the mark with no answer, and the resend's 10071 and the leader read after it show the put's
// record, so the view reads standing. Where a leader read at the bound shows no record and the put
// lands only later, the view stays pending throughout, so no context of the session retires for
// absence, and reads standing once the resend is refused 10071 and read. A Reanswer of a standing
// record the view did not hold sets it.
func TestAWriteThatLandsAfterTheBatchBoundSetsTheView(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	fake := clocktest.New(time.Now())
	scripts := newPutScripts()
	contexts := map[string]*fanouttest.HeadContext{}
	owned := func(prefix string) string {
		sid := w.sessionIn(t, prefix, 0)
		contexts[sid] = w.owned(t, sid, ctxN(1), 1)
		return sid
	}
	bound, held, reanswered, unmarked := owned("ses_bound"), owned("ses_held_past_bound"), owned("ses_reanswered"), owned("ses_unmarked")
	unknown := store.Unknown{Err: errAnswerLost}
	scripts.set(bound, &putScript{write: landedAs(unknown)})
	heldScript := scripts.set(held, &putScript{write: copyOnly(unknown, nil), every: unknown})
	standing := standingRecord(w.notifications, 1, 1)
	if err := w.putRecord(testnats.Context(t), reanswered, standing); err != nil {
		t.Fatalf("store %s's record: %v", reanswered, err)
	}

	seam := &scan.RecordingPendingSeam{}
	cfg := marksOn()
	cfg.Pending = seam
	config := w.marksConfig("fanout-a", cfg)
	config.Clock, config.CheckpointEvery, config.MarksHooks = fake, 100*time.Millisecond, scripts.hooks()
	p := w.startMarked(t, config)
	for _, c := range contexts {
		w.awaitRegistered(t, c)
	}
	requireStanding := func(sid, what string) native.MarkRecord {
		t.Helper()
		rec, _, ok := w.record(t, sid)
		if !ok {
			t.Fatalf("%s: no record stands", what)
		}
		return advanceUntil(t, fake, time.Second, what+": the view to read the record standing", func() (protocol.MarkView, bool) {
			v, ok := p.MarkView(sid).(protocol.Standing)
			return p.MarkView(sid), ok && v.Record.N == rec.N && v.Record.Version == rec.Version && v.Record.PublicationID == rec.PublicationID
		}).(protocol.Standing).Record
	}

	if v := p.MarkView(reanswered); v != nil {
		t.Fatalf("before its mark the partition holds %+v for %s, whose record it never read, want none", v, reanswered)
	}
	id, _ := w.mark(t, reanswered, 1, 1)
	if a := w.awaitAnswer(t, reanswered, id); a.Applied == nil {
		t.Fatalf("the mark of a standing record's own N is answered %+v, want applied", a)
	}
	rec := requireStanding(reanswered, "a Reanswer of a record the view did not hold")
	if c, ok := w.copyOf(t, reanswered); !ok || c.Record == nil || c.Record.Version != rec.Version || c.Record.PublicationID != rec.PublicationID {
		t.Errorf("a Reanswer of a record the view did not hold: the copy holds %+v (found %t), want the record's", c, ok)
	}

	id, _ = w.mark(t, bound, 1, 1)
	testwait.Until(t, "the first put of "+bound+"'s mark to land", func() (bool, bool) {
		_, _, landed := w.record(t, bound)
		return landed, landed && scripts.of(bound).count(askedWrite) == 1
	})
	p.BatchBoundReached(bound)
	requireStanding(bound, "a put that landed before the bound and whose answer was lost")
	if got := scripts.of(bound).afterWrite(); !slices.Equal(got, []string{askedAgain, askedRead}) {
		t.Errorf("a put that landed before the bound: after the first put the step asked %v, want one resend and the read after its 10071", got)
	}
	w.requireNoAnswer(t, "a mark the batch bound settled", bound, id, time.Second)

	id, _ = w.mark(t, held, 1, 1)
	testwait.Until(t, "the first put of "+held+"'s mark", func() (int, bool) {
		n := heldScript.count(askedWrite)
		return n, n == 1
	})
	p.BatchBoundReached(held)
	if rec, _, ok := w.record(t, held); ok {
		t.Fatalf("at the bound a leader read shows the record %+v, want none: the put is still held", rec)
	}
	requirePending := func(what string) {
		t.Helper()
		if pending := p.MarkPending(held); pending != (marks.PendingOwnPut{}) {
			t.Fatalf("%s: the view of %s is pending on %T, want its own put still in flight", what, held, pending)
		}
	}
	for range 10 {
		requirePending("after the bound")
		time.Sleep(100 * time.Millisecond)
	}
	retired := func() []string {
		var out []string
		for _, msg := range w.messagesOn(t, bus.Stream, native.RetirementRequestSubject(0)) {
			req, err := listenerwire.DecodeCatchup[listenerwire.CatchupOwnerRetirementRequest](msg.Data)
			if err != nil {
				t.Fatalf("decode a retirement request: %v", err)
			}
			out = append(out, req.SessionID)
		}
		return out
	}
	advanceUntil(t, fake, time.Hour, "the unmarked session's context to retire for absence", func() ([]string, bool) {
		requirePending("while the absence bound passes")
		got := retired()
		return got, slices.Contains(got, unmarked)
	})
	if got := retired(); slices.Contains(got, held) {
		t.Fatalf("while its put is held past the bound, %s's context is requested to retire for absence: %v", held, got)
	}
	if err := heldScript.land(testnats.Context(t)); err != nil {
		t.Fatalf("land the held put: %v", err)
	}
	requireStanding(held, "a put that landed after the bound")
	if got := heldScript.afterWrite(); len(got) < 2 || !slices.Equal(got[len(got)-2:], []string{askedAgain, askedRead}) || heldScript.count(askedRead) != 2 {
		t.Errorf("a put that landed after the bound: after the first put the step asked %v, want resends and one read, after the 10071 of the last", got)
	}
	if got := retired(); slices.Contains(got, held) {
		t.Errorf("%s's context is requested to retire for absence: %v", held, got)
	}
	w.requireNoAnswer(t, "a mark the batch bound settled", held, id, time.Second)
	if calls := seam.Calls(); !slices.Contains(calls, scan.PendingCall{Sid: held, End: true}) {
		t.Errorf("once the held put settled the seam took %+v, want EndPending of %s", calls, held)
	}
}

// boundingSeam is part (2)'s seam as a test plays it at once: it records each call, and calls the
// partition's BatchBoundReached for each session SetPending holds, as part (2) does at its batch
// bound.
type boundingSeam struct {
	scan.RecordingPendingSeam
	p  *scan.Partition
	mu sync.Mutex
}

func (s *boundingSeam) SetPending(sid string, pos protocol.Position) {
	s.RecordingPendingSeam.SetPending(sid, pos)
	s.mu.Lock()
	p := s.p
	s.mu.Unlock()
	if p != nil {
		p.BatchBoundReached(sid)
	}
}

func (s *boundingSeam) of(p *scan.Partition) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.p = p
}

// A marks store that answers every write held back or unknown stops no partition: once part (2)'s
// batch bound is reached, each mark settles with no answer, its session stays pending, and the
// partition goes on copying every session's mail, the marked ones' among them, and checkpoints past
// it. One row plays part (2) at once (a seam that reaches the bound at each SetPending); the other
// binds the partition's own part (2) as the service does (MarksLoopConfig.Bind and
// Config.BatchBoundReached), whose real checkpoint passes the marks at its batch bound.
func TestAnUnavailableMarksStoreStopsNoPartition(t *testing.T) {
	t.Parallel()
	t.Run("part (2) played at once", func(t *testing.T) { unavailableMarksStore(t, false) })
	t.Run("part (2) bound as the service binds it", func(t *testing.T) { unavailableMarksStore(t, true) })
}

// unavailableMarksStore is a row of TestAnUnavailableMarksStoreStopsNoPartition, its part (2) the
// partition's own where bound.
func unavailableMarksStore(t *testing.T, bound bool) {
	w := startMarksWorld(t, fanouttest.Options{})
	scripts := newPutScripts()
	heldBack, unknown, other := w.sessionIn(t, "ses_held_back", 0), w.sessionIn(t, "ses_unknown", 0), w.sessionIn(t, "ses_other", 0)
	contexts := map[string]*fanouttest.HeadContext{}
	for _, sid := range []string{heldBack, unknown, other} {
		contexts[sid] = w.owned(t, sid, ctxN(1), 1)
	}
	held := store.HeldBack{Reason: store.Reason{Code: 10210, Description: "too many inflight atomic publish requests"}}
	lost := store.Unknown{Err: errAnswerLost}
	scripts.set(heldBack, &putScript{write: nothingWritten(held), every: held})
	scripts.set(unknown, &putScript{write: nothingWritten(lost), every: lost})
	seam := &boundingSeam{}
	cfg := marksOn()
	var config scan.Config
	if bound {
		config = w.boundConfig("fanout-a", cfg, 3)
	} else {
		cfg.Pending = seam
		config = w.marksConfig("fanout-a", cfg)
	}
	config.MarksHooks = scripts.hooks()
	p := w.startMarked(t, config)
	seam.of(p)
	for _, c := range contexts {
		w.awaitRegistered(t, c)
	}

	ids := map[string]string{}
	positions := map[string]uint64{}
	for _, sid := range []string{heldBack, unknown} {
		ids[sid], positions[sid] = w.mark(t, sid, 1, 1)
	}
	testwait.Until(t, "each mark's put to be sent again", func() (bool, bool) {
		sent := scripts.of(heldBack).count(askedAgain) >= 1 && scripts.of(unknown).count(askedAgain) >= 1
		return sent, sent
	})
	mail := map[string]uint64{}
	for _, sid := range []string{heldBack, unknown, other} {
		mail[sid] = w.directMail(t, sid)
	}
	for _, sid := range []string{heldBack, unknown, other} {
		copies := w.awaitMailboxCopies(t, contexts[sid], 1)
		if got := sourceSeq(t, copies[0].Header); got != mail[sid] {
			t.Errorf("%s's mailbox holds a copy of %d, want the mail at %d", sid, got, mail[sid])
		}
	}
	w.awaitCheckpoint(t, 0, slices.Max(mapValues(mail)))
	for _, sid := range []string{heldBack, unknown} {
		w.requireNoAnswer(t, "a mark whose store answers no write", sid, ids[sid], time.Second)
		if pending := p.MarkPending(sid); pending != (marks.PendingOwnPut{}) {
			t.Errorf("%s's view is pending on %T, want its own put still in flight", sid, pending)
		}
		if _, _, ok := w.record(t, sid); ok {
			t.Errorf("a record of %s stands, want none", sid)
		}
	}
	want := []scan.PendingCall{
		{Sid: heldBack, Pos: protocol.Position{StreamID: p.Identity(), Seq: positions[heldBack]}},
		{Sid: unknown, Pos: protocol.Position{StreamID: p.Identity(), Seq: positions[unknown]}},
	}
	if calls := seam.Calls(); !bound && !slices.Equal(calls, want) {
		t.Errorf("the seam took %+v, want SetPending of each marked session and no EndPending: %+v", calls, want)
	}
	if err := p.Err(); err != nil {
		t.Errorf("the partition's owner stopped: %v", err)
	}
}

func mapValues[V any](m map[string]V) []V {
	out := make([]V, 0, len(m))
	for _, k := range mapKeys(m) {
		out = append(out, m[k])
	}
	return out
}
