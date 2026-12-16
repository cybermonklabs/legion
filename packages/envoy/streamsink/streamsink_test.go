package streamsink_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/streamsink"
)

// memSink is a Sink in memory: it stores every message it is given, counts how often it applied
// each, and accounts for sequences as Apply names them. refuse makes the next Apply calls fail;
// onUncovered, when set, runs once at the next Uncovered, before it answers.
type memSink struct {
	mu        sync.Mutex
	applied   map[uint64]int
	subjects  map[uint64]string
	accounted map[streamsink.Stream]map[uint64]bool
	lost      []streamsink.LostRange
	// lostIn is the incarnation each range of lost was recorded under.
	lostIn      []time.Time
	refuse      int
	refused     int
	onUncovered func()
	// onApply, when set, runs once at the start of the next Apply, outside the sink's lock.
	onApply func()
	// uncoveredWaits makes Uncovered wait until its context ends, as a sink whose replica never
	// catches up does.
	uncoveredWaits bool
	// passesHeld does the same while runUntil runs Run, so the reconcile passes Run starts on its
	// own (one at once, and the next at once after one that stopped at its bound) record nothing:
	// runUntil consumes, and a test judges the passes it runs itself. Without it, Run's passes
	// race the test's for the same holes.
	passesHeld bool
	// hookRan is set once onUncovered has run and returned.
	hookRan bool
	// labels is the incarnation each sequence was last applied with.
	labels map[uint64]time.Time
	// log is every message the sink was given, in order.
	log []appliedMessage
}

type appliedMessage struct {
	subject string
	created time.Time
}

func newMemSink() *memSink {
	return &memSink{applied: map[uint64]int{}, subjects: map[uint64]string{}, labels: map[uint64]time.Time{}, accounted: map[streamsink.Stream]map[uint64]bool{}}
}

var errRefused = errors.New("refused")

func (s *memSink) Apply(_ context.Context, b streamsink.Batch) error {
	s.mu.Lock()
	hook := s.onApply
	s.onApply = nil
	s.mu.Unlock()
	if hook != nil {
		hook()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refuse > 0 {
		s.refuse--
		s.refused++
		return errRefused
	}
	for i, m := range b.Messages {
		if i > 0 && b.Messages[i-1].Sequence >= m.Sequence {
			return fmt.Errorf("messages out of order: %d then %d", b.Messages[i-1].Sequence, m.Sequence)
		}
		s.applied[m.Sequence]++
		s.subjects[m.Sequence] = m.Subject
		s.labels[m.Sequence] = b.Stream.Created
		s.log = append(s.log, appliedMessage{subject: m.Subject, created: b.Stream.Created})
	}
	if s.accounted[b.Stream] == nil {
		s.accounted[b.Stream] = map[uint64]bool{}
	}
	for _, r := range b.Covered {
		for seq := r.First; seq <= r.Last; seq++ {
			s.accounted[b.Stream][seq] = true
		}
	}
	for _, l := range b.Lost {
		s.lost = append(s.lost, l)
		s.lostIn = append(s.lostIn, b.Stream.Created)
		for seq := l.First; seq <= l.Last; seq++ {
			s.accounted[b.Stream][seq] = true
		}
	}
	return nil
}

func (s *memSink) Uncovered(ctx context.Context, stream streamsink.Stream, want streamsink.Range) ([]streamsink.Range, error) {
	s.mu.Lock()
	waits := s.uncoveredWaits || s.passesHeld
	s.mu.Unlock()
	if waits {
		// As a sink waiting on a replica that never catches up: it answers only its context.
		<-ctx.Done()
		return nil, ctx.Err()
	}
	s.mu.Lock()
	hook := s.onUncovered
	s.onUncovered = nil
	s.mu.Unlock()
	if hook != nil {
		hook()
		s.mu.Lock()
		s.hookRan = true
		s.mu.Unlock()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []streamsink.Range
	for seq := want.First; seq <= want.Last; seq++ {
		if s.accounted[stream][seq] {
			continue
		}
		if n := len(out); n > 0 && out[n-1].Last+1 == seq {
			out[n-1].Last = seq
			continue
		}
		out = append(out, streamsink.Range{First: seq, Last: seq})
	}
	return out, nil
}

// forget drops seqs from what s holds and accounts for, as a restore of an older backup does.
func (s *memSink) forget(stream streamsink.Stream, seqs streamsink.Range) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for seq := seqs.First; seq <= seqs.Last; seq++ {
		delete(s.applied, seq)
		delete(s.accounted[stream], seq)
	}
}

func (s *memSink) snapshot() (applied map[uint64]int, lost []streamsink.LostRange, refused int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.applied), slices.Clone(s.lost), s.refused
}

type fixture struct {
	t      *testing.T
	server *testnats.Server
	js     jetstream.JetStream
	stream jetstream.Stream
	c      streamsink.Config
	sink   *memSink
	log    *slog.Logger
}

func newFixture(t *testing.T, filters ...string) *fixture {
	t.Helper()
	server, uri := testnats.Start(t)
	nc := testnats.Connect(t, uri)
	t.Cleanup(nc.Close)
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	stream, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: "SINK_TEST", Subjects: []string{"a.>", "b.>"}, Storage: jetstream.FileStorage})
	if err != nil {
		t.Fatal(err)
	}
	c := streamsink.Config{Stream: "SINK_TEST", Durable: "sink", Filters: filters, BatchSize: 8, BatchWait: 50 * time.Millisecond, AckWait: 2 * time.Second, ReconcileEvery: time.Hour, RetryWait: 100 * time.Millisecond}
	if _, err := js.CreateOrUpdateConsumer(ctx, c.Stream, c.ConsumerConfig()); err != nil {
		t.Fatal(err)
	}
	return &fixture{t: t, server: server, js: js, stream: stream, c: c, sink: newMemSink(), log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

func (f *fixture) publish(subject string, n int) []uint64 {
	f.t.Helper()
	var seqs []uint64
	for i := range n {
		ack, err := f.js.Publish(context.Background(), subject, fmt.Appendf(nil, "%s %d", subject, i))
		if err != nil {
			f.t.Fatal(err)
		}
		seqs = append(seqs, ack.Sequence)
	}
	return seqs
}

// runUntil runs Run until the consumer has acknowledged through seq, then stops it. The
// reconcile passes Run starts on its own wait in Uncovered until Run stops (memSink.passesHeld),
// so every hole a test asserts on is left to the passes the test runs itself.
func (f *fixture) runUntil(seq uint64) {
	f.t.Helper()
	f.sink.mu.Lock()
	f.sink.passesHeld = true
	f.sink.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- streamsink.Run(ctx, f.js, f.c, f.sink, f.log) }()
	deadline := time.Now().Add(30 * time.Second)
	for f.ackFloor() < seq {
		if time.Now().After(deadline) {
			cancel()
			f.t.Fatalf("the acknowledgement floor reached %d, want %d", f.ackFloor(), seq)
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	// Run returns only after its reconcile goroutine has ended, so no held pass outlives it.
	err := <-done
	f.sink.mu.Lock()
	f.sink.passesHeld = false
	f.sink.mu.Unlock()
	if !errors.Is(err, context.Canceled) {
		f.t.Fatalf("Run: %v", err)
	}
}

// start runs Run in the background and returns the function that stops it and checks it ended
// only because it was stopped.
func (f *fixture) start() func() {
	f.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- streamsink.Run(ctx, f.js, f.c, f.sink, f.log) }()
	return func() {
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			f.t.Errorf("Run: %v", err)
		}
	}
}

// waitApplied waits until the sink has applied every one of seqs.
func (f *fixture) waitApplied(seqs []uint64) {
	f.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		applied, _, _ := f.sink.snapshot()
		missing := 0
		for _, seq := range seqs {
			if applied[seq] == 0 {
				missing++
			}
		}
		if missing == 0 {
			return
		}
		if time.Now().After(deadline) {
			f.t.Fatalf("%d of %d sequences not applied after 30 s", missing, len(seqs))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// ackFloor is the durable's acknowledgement floor; 0 before anything has made it.
func (f *fixture) ackFloor() uint64 {
	f.t.Helper()
	c, err := f.js.Consumer(context.Background(), f.c.Stream, f.c.Durable)
	if errors.Is(err, jetstream.ErrConsumerNotFound) {
		return 0
	}
	if err != nil {
		f.t.Fatal(err)
	}
	info, err := c.Info(context.Background())
	if err != nil {
		f.t.Fatal(err)
	}
	return info.AckFloor.Stream
}

func (f *fixture) reconcile() streamsink.Result {
	f.t.Helper()
	res, err := streamsink.Reconcile(context.Background(), f.js, f.c, f.sink, f.log)
	if err != nil {
		f.t.Fatal(err)
	}
	return res
}

func (f *fixture) incarnation() streamsink.Stream {
	f.t.Helper()
	info, err := f.stream.Info(context.Background())
	if err != nil {
		f.t.Fatal(err)
	}
	return streamsink.Stream{Name: f.c.Stream, Created: info.Created}
}

func (f *fixture) uncovered(last uint64) []streamsink.Range {
	f.t.Helper()
	holes, err := f.sink.Uncovered(context.Background(), f.incarnation(), streamsink.Range{First: 1, Last: last})
	if err != nil {
		f.t.Fatal(err)
	}
	return holes
}

// A refused Apply acknowledges nothing: the server delivers the batch again and Run applies it
// once the sink takes it, so every message is applied and every sequence accounted for.
func TestARefusedBatchIsDeliveredAgain(t *testing.T) {
	f := newFixture(t)
	f.sink.refuse = 3
	seqs := f.publish("a.x", 40)
	f.runUntil(seqs[len(seqs)-1])
	applied, lost, refused := f.sink.snapshot()
	if refused != 3 {
		t.Fatalf("refused %d applies, want 3", refused)
	}
	for _, seq := range seqs {
		if applied[seq] == 0 {
			t.Fatalf("sequence %d never applied after the refusals", seq)
		}
	}
	if holes := f.uncovered(seqs[len(seqs)-1]); len(holes) != 0 || len(lost) != 0 {
		t.Fatalf("uncovered %v, lost %v; want none", holes, lost)
	}
}

// Messages the stream removes before the consumer reads them are recorded as lost once, as the
// one range below the stream's first sequence, and only by a reconcile pass: before it, the sink
// has recorded nothing and the range is the one uncovered. Run reconciles when it starts, so a
// second Run and a further pass record nothing more.
func TestAPurgeBeforeTheReadIsRecordedOnceAsLost(t *testing.T) {
	f := newFixture(t)
	read := f.publish("a.x", 10)
	f.runUntil(read[len(read)-1])
	dropped := f.publish("a.x", 10)
	if err := f.stream.Purge(context.Background(), jetstream.WithPurgeSequence(dropped[5])); err != nil {
		t.Fatal(err)
	}
	gone := streamsink.Range{First: dropped[0], Last: dropped[4]}
	if _, lost, _ := f.sink.snapshot(); len(lost) != 0 {
		t.Fatalf("control: lost %v recorded before any pass", lost)
	}
	if holes := f.uncovered(dropped[len(dropped)-1]); len(holes) != 1 || holes[0].First != gone.First {
		t.Fatalf("control: uncovered %v, want the purged range first", holes)
	}
	res := f.reconcile()
	want := []streamsink.LostRange{{Range: gone, Reason: streamsink.LostBelowFirst}}
	if !slices.Equal(res.Lost, want) {
		t.Fatalf("lost %v, want %v", res.Lost, want)
	}
	f.runUntil(dropped[len(dropped)-1])
	if again := f.reconcile(); len(again.Lost) != 0 || again.Reapplied != 0 {
		t.Fatalf("a later pass lost %v and reapplied %d, want nothing", again.Lost, again.Reapplied)
	}
	if _, lost, _ := f.sink.snapshot(); !slices.Equal(lost, want) {
		t.Fatalf("the sink recorded %v, want %v once", lost, want)
	}
	if holes := f.uncovered(dropped[len(dropped)-1]); len(holes) != 0 {
		t.Fatalf("uncovered %v after the pass", holes)
	}
}

// What the sink loses after it applied it, as a restore of an older backup loses it, the
// reconciler reads from the stream and applies again.
func TestWhatTheSinkLosesIsAppliedAgainFromTheStream(t *testing.T) {
	f := newFixture(t)
	seqs := f.publish("a.x", 30)
	f.runUntil(seqs[len(seqs)-1])
	f.sink.forget(f.incarnation(), streamsink.Range{First: seqs[10], Last: seqs[19]})
	res := f.reconcile()
	if res.Reapplied != 10 || len(res.Lost) != 0 {
		t.Fatalf("reapplied %d and lost %v, want 10 and none", res.Reapplied, res.Lost)
	}
	applied, _, _ := f.sink.snapshot()
	for _, seq := range seqs {
		if applied[seq] == 0 {
			t.Fatalf("sequence %d missing after the pass", seq)
		}
	}
}

// A pass reads at most 16 batches from the stream and reports that it stopped with holes left, so
// a store far behind is caught up over several passes, with Run consuming between them; the
// passes together apply every lost message once each.
func TestAPassStopsAtItsBoundAndTheNextGoesOn(t *testing.T) {
	f := newFixture(t)
	seqs := f.publish("a.x", 300)
	f.runUntil(seqs[len(seqs)-1])
	f.sink.forget(f.incarnation(), streamsink.Range{First: seqs[0], Last: seqs[len(seqs)-1]})
	bound := 16 * f.c.BatchSize
	first := f.reconcile()
	if first.Reapplied != bound || !first.More {
		t.Fatalf("the first pass reapplied %d (more %v), want %d and more", first.Reapplied, first.More, bound)
	}
	total := first.Reapplied
	for passes := 1; ; passes++ {
		if passes > 10 {
			t.Fatal("ten passes did not catch up")
		}
		res := f.reconcile()
		total += res.Reapplied
		if !res.More {
			break
		}
	}
	if total != len(seqs) {
		t.Fatalf("the passes reapplied %d messages, want %d", total, len(seqs))
	}
	if holes := f.uncovered(seqs[len(seqs)-1]); len(holes) != 0 {
		t.Fatalf("uncovered %v after the passes", holes)
	}
}

// A consumer with filters leaves the other subjects' sequences unaccounted; the reconciler reads
// them from the stream, applies none, and accounts for all of them.
func TestAFilteredConsumersOtherSubjectsAreAccountedForByTheReconciler(t *testing.T) {
	f := newFixture(t, "a.>")
	var want []uint64
	for range 5 {
		want = append(want, f.publish("a.x", 3)...)
		f.publish("b.y", 4)
	}
	f.runUntil(want[len(want)-1])
	if holes := f.uncovered(want[len(want)-1]); len(holes) == 0 {
		t.Fatal("control: the filtered consumer accounted for the other subjects' sequences itself")
	}
	res := f.reconcile()
	if res.Reapplied != 0 || len(res.Lost) != 0 {
		t.Fatalf("reapplied %d and lost %v, want neither", res.Reapplied, res.Lost)
	}
	if holes := f.uncovered(want[len(want)-1]); len(holes) != 0 {
		t.Fatalf("uncovered %v after the pass", holes)
	}
	applied, _, _ := f.sink.snapshot()
	for seq := range applied {
		if !slices.Contains(want, seq) {
			t.Fatalf("applied sequence %d, which the filter does not admit", seq)
		}
	}
}

// A sequence the stream deleted before the consumer read it is recorded as lost, by reason.
func TestADeletedSequenceIsRecordedAsLost(t *testing.T) {
	f := newFixture(t)
	seqs := f.publish("a.x", 10)
	if err := f.stream.DeleteMsg(context.Background(), seqs[6]); err != nil {
		t.Fatal(err)
	}
	f.runUntil(seqs[len(seqs)-1])
	res := f.reconcile()
	want := []streamsink.LostRange{{Range: streamsink.Range{First: seqs[6], Last: seqs[6]}, Reason: streamsink.LostDeleted}}
	if !slices.Equal(res.Lost, want) {
		t.Fatalf("lost %v, want %v", res.Lost, want)
	}
}

// The stream's last sequence, deleted before the consumer read it, sits above the consumer's
// acknowledgement floor for as long as nothing is published after it. A consumer with nothing to
// deliver and nothing unacknowledged has seen the whole stream, so the pass reconciles up to the
// stream's last sequence and records it lost now.
func TestADeletedLastSequenceIsRecordedWithNoLaterMessage(t *testing.T) {
	f := newFixture(t)
	seqs := f.publish("a.x", 10)
	last := seqs[len(seqs)-1]
	if err := f.stream.DeleteMsg(context.Background(), last); err != nil {
		t.Fatal(err)
	}
	f.runUntil(seqs[len(seqs)-2])
	if floor := f.ackFloor(); floor >= last {
		t.Fatalf("control: the acknowledgement floor is %d, at or past the deleted last sequence %d", floor, last)
	}
	res := f.reconcile()
	want := []streamsink.LostRange{{Range: streamsink.Range{First: last, Last: last}, Reason: streamsink.LostDeleted}}
	if !slices.Equal(res.Lost, want) {
		t.Fatalf("lost %v, want %v", res.Lost, want)
	}
}

// A message the stream removes after the pass read the stream's state, and before the walk
// reaches it, is recorded lost, not covered: the batch decides what it did not find from the
// stream's state read after its walk.
func TestAMessageRemovedDuringAPassIsLostNotCovered(t *testing.T) {
	f := newFixture(t)
	seqs := f.publish("a.x", 10)
	f.runUntil(seqs[len(seqs)-1])
	f.sink.forget(f.incarnation(), streamsink.Range{First: seqs[3], Last: seqs[5]})
	f.sink.onUncovered = func() {
		if err := f.stream.DeleteMsg(context.Background(), seqs[4]); err != nil {
			t.Error(err)
		}
	}
	res := f.reconcile()
	want := []streamsink.LostRange{{Range: streamsink.Range{First: seqs[4], Last: seqs[4]}, Reason: streamsink.LostDeleted}}
	if res.Reapplied != 2 || !slices.Equal(res.Lost, want) {
		t.Fatalf("reapplied %d and lost %v, want 2 and %v", res.Reapplied, res.Lost, want)
	}
	if holes := f.uncovered(seqs[len(seqs)-1]); len(holes) != 0 {
		t.Fatalf("uncovered %v after the pass", holes)
	}
}

// Holes that hold no message (sequences the stream deleted before the consumer read them) count
// against a pass's bound as batches do, so many small holes are closed over several passes.
func TestManyDeletedHolesAreBoundedPerPass(t *testing.T) {
	f := newFixture(t)
	seqs := f.publish("a.x", 120)
	for i := 1; i < 100; i += 2 {
		if err := f.stream.DeleteMsg(context.Background(), seqs[i]); err != nil {
			t.Fatal(err)
		}
	}
	f.runUntil(seqs[len(seqs)-1])
	first := f.reconcile()
	if len(first.Lost) > 16 || !first.More {
		t.Fatalf("the first pass recorded %d lost ranges (more %v), want at most 16 and more", len(first.Lost), first.More)
	}
	total := len(first.Lost)
	for passes := 1; ; passes++ {
		if passes > 10 {
			t.Fatal("ten passes did not close the holes")
		}
		res := f.reconcile()
		total += len(res.Lost)
		if !res.More {
			break
		}
	}
	if total != 50 {
		t.Fatalf("recorded %d lost ranges, want the 50 deleted sequences", total)
	}
}

// deleteConsumer deletes the durable, so Run makes it again, as the deployed store does after an
// operator deletes it.
func (f *fixture) deleteConsumer() {
	f.t.Helper()
	if err := f.js.DeleteConsumer(context.Background(), f.c.Stream, f.c.Durable); err != nil {
		f.t.Fatal(err)
	}
}

// declare sets the fixture's history declaration for the stream's incarnation now: the sequences
// below before are history.
func (f *fixture) declare(before uint64) time.Time {
	f.t.Helper()
	created := f.incarnation().Created
	f.c.HistoryBefore = &streamsink.HistoryBefore{Created: created, Seq: before}
	return created
}

// lostIn is the lost ranges the sink recorded under the incarnation created.
func (s *memSink) lostUnder(created time.Time) []streamsink.LostRange {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []streamsink.LostRange
	for i, l := range s.lost {
		if s.lostIn[i].Equal(created) {
			out = append(out, l)
		}
	}
	return out
}

// runUntilLost runs Run until the sink has recorded n lost ranges under created, and the
// acknowledgement floor has reached floor, then stops it.
func (f *fixture) runUntilLost(created time.Time, n int, floor uint64) {
	f.t.Helper()
	stop := f.start()
	defer stop()
	deadline := time.Now().Add(30 * time.Second)
	for len(f.sink.lostUnder(created)) < n || f.ackFloor() < floor {
		if time.Now().After(deadline) {
			f.t.Fatalf("after 30 s the sink recorded %v under %s and the floor is %d, want %d ranges and floor %d", f.sink.lostUnder(created), created, f.ackFloor(), n, floor)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func lost(first, last uint64, reason streamsink.LostReason) streamsink.LostRange {
	return streamsink.LostRange{Range: streamsink.Range{First: first, Last: last}, Reason: reason}
}

// A first deploy over a stream that starts at sequence 6: with the declaration for this
// incarnation and sequence 6, sequences 1-5 are recorded as history; with no declaration they are
// a loss; with a declaration for another incarnation they are a loss, the declaration is refused,
// and the refusal is logged once however many passes see it. Run makes the durable itself.
func TestAFirstDeployRecordsDeclaredHistoryOnly(t *testing.T) {
	for _, arm := range []string{"matching", "unset", "another incarnation", "another incarnation, named"} {
		t.Run(arm, func(t *testing.T) {
			f := newFixture(t)
			f.deleteConsumer()
			seqs := f.publish("a.x", 10)
			if err := f.stream.Purge(context.Background(), jetstream.WithPurgeSequence(seqs[5])); err != nil {
				t.Fatal(err)
			}
			created := f.incarnation().Created
			var logged bytes.Buffer
			f.log = slog.New(slog.NewTextHandler(&logged, nil))
			var refusals []bool
			var mu sync.Mutex
			f.c.ReportHistoryRefused = func(refused bool) {
				mu.Lock()
				refusals = append(refusals, refused)
				mu.Unlock()
			}
			want := []streamsink.LostRange{lost(1, 5, streamsink.LostBelowFirst)}
			switch arm {
			case "matching":
				f.declare(6)
				want = []streamsink.LostRange{lost(1, 5, streamsink.LostBeforeFirstRead)}
			case "another incarnation", "another incarnation, named":
				f.c.HistoryBefore = &streamsink.HistoryBefore{Created: created.Add(-time.Hour), Seq: 6}
				if arm == "another incarnation, named" {
					f.c.HistoryBeforeSource = "EVENTSTORE_HISTORY_BEFORE"
				}
			}
			// Several passes of one Run: the refusal is logged once for them all.
			f.c.ReconcileEvery = 50 * time.Millisecond
			stop := f.start()
			deadline := time.Now().Add(30 * time.Second)
			for {
				mu.Lock()
				passes := len(refusals)
				mu.Unlock()
				if passes >= 3 && len(f.sink.lostUnder(created)) >= 1 {
					break
				}
				if time.Now().After(deadline) {
					stop()
					t.Fatalf("after 30 s, %d passes and %v recorded", passes, f.sink.lostUnder(created))
				}
				time.Sleep(20 * time.Millisecond)
			}
			stop()
			if got := f.sink.lostUnder(created); !slices.Equal(got, want) {
				t.Fatalf("recorded %v, want %v", got, want)
			}
			mu.Lock()
			defer mu.Unlock()
			wantRefused := strings.HasPrefix(arm, "another incarnation")
			for _, refused := range refusals {
				if refused != wantRefused {
					t.Fatalf("passes reported refusals %v, want every one %t", refusals, wantRefused)
				}
			}
			if n := strings.Count(logged.String(), "the declared history names another stream incarnation"); (n == 1) != wantRefused {
				t.Fatalf("the refusal was logged %d times over %d passes, want once only when refused", n, len(refusals))
			}
			// The refusal names the setting to change: the program's, or the field when the
			// program named none.
			if wantRefused {
				setting := "setting=Config.HistoryBefore"
				if f.c.HistoryBeforeSource != "" {
					setting = "setting=" + f.c.HistoryBeforeSource
				}
				if !strings.Contains(logged.String(), setting) {
					t.Fatalf("the refusal log does not carry %q:\n%s", setting, logged.String())
				}
			}
		})
	}
}

// N1: the store read 1-10 of an incarnation declared from its start (sequence 1), the sink lost
// 1-5 (an older database restore) and the stream dropped them; with the durable kept they are
// exactly a loss. Control: with sequence 1 kept, 2-5 are.
func TestALostPrefixTheStoreHadReadIsALossNotHistory(t *testing.T) {
	for _, keepOne := range []bool{true, false} {
		f := newFixture(t)
		created := f.declare(1)
		seqs := f.publish("a.x", 10)
		f.runUntil(seqs[len(seqs)-1])
		if applied, _, _ := f.sink.snapshot(); len(applied) != 10 {
			t.Fatalf("applied %d messages before the fault, want 10", len(applied))
		}
		lostFirst := seqs[0]
		if keepOne {
			lostFirst = seqs[1]
		}
		f.sink.forget(streamsink.Stream{Name: f.c.Stream, Created: created}, streamsink.Range{First: lostFirst, Last: seqs[4]})
		if err := f.stream.Purge(context.Background(), jetstream.WithPurgeSequence(seqs[5])); err != nil {
			t.Fatal(err)
		}
		res := f.reconcile()
		want := []streamsink.LostRange{lost(lostFirst, seqs[4], streamsink.LostBelowFirst)}
		if !slices.Equal(res.Lost, want) || !slices.Equal(f.sink.lostUnder(created), want) {
			t.Fatalf("keeping sequence 1 %t: lost %v, recorded %v, want %v", keepOne, res.Lost, f.sink.lostUnder(created), want)
		}
	}
}

// N3: N1 with the durable deleted, so Run makes it again, and the sink's records of 6-10 kept;
// 1-5 are exactly a loss. Control: with sequence 1 kept, 2-5 are.
func TestADurableMadeAgainOverAReadStreamMarksNoHistory(t *testing.T) {
	for _, keepOne := range []bool{true, false} {
		f := newFixture(t)
		created := f.declare(1)
		seqs := f.publish("a.x", 10)
		f.runUntil(seqs[len(seqs)-1])
		lostFirst := seqs[0]
		if keepOne {
			lostFirst = seqs[1]
		}
		f.sink.forget(streamsink.Stream{Name: f.c.Stream, Created: created}, streamsink.Range{First: lostFirst, Last: seqs[4]})
		if err := f.stream.Purge(context.Background(), jetstream.WithPurgeSequence(seqs[5])); err != nil {
			t.Fatal(err)
		}
		f.deleteConsumer()
		more := f.publish("a.x", 3)
		f.runUntil(more[len(more)-1])
		f.reconcile()
		want := []streamsink.LostRange{lost(lostFirst, seqs[4], streamsink.LostBelowFirst)}
		if got := f.sink.lostUnder(created); !slices.Equal(got, want) {
			t.Fatalf("keeping sequence 1 %t: recorded %v, want %v", keepOne, got, want)
		}
	}
}

// N5: the store captured 6-10 of an incarnation declared before its first read with sequence 6;
// then the database lost everything (restored to before the first read), the durable was deleted,
// and the stream dropped 1-10. With the declaration unchanged, 1-5 are history and 6-10 exactly a
// loss: the cutoff does not move, and sequence 6 itself is not history. Another pass records
// nothing more. Control: with no declaration, all of 1-10 is a loss.
func TestACompleteRollbackKeepsTheDeclaredCutoff(t *testing.T) {
	for _, declared := range []bool{true, false} {
		f := newFixture(t)
		f.deleteConsumer()
		seqs := f.publish("a.x", 10)
		if err := f.stream.Purge(context.Background(), jetstream.WithPurgeSequence(seqs[5])); err != nil {
			t.Fatal(err)
		}
		created := f.incarnation().Created
		if declared {
			f.declare(6)
		}
		f.runUntil(seqs[9])
		if applied, _, _ := f.sink.snapshot(); len(applied) != 5 {
			t.Fatalf("captured %d messages before the fault, want 6-10", len(applied))
		}
		f.sink = newMemSink()
		f.deleteConsumer()
		if err := f.stream.Purge(context.Background()); err != nil {
			t.Fatal(err)
		}
		if first := f.streamFirst(); first != 11 {
			t.Fatalf("the stream's first sequence is %d after the purge, want 11", first)
		}
		want := []streamsink.LostRange{lost(1, 10, streamsink.LostBelowFirst)}
		if declared {
			want = []streamsink.LostRange{lost(1, 5, streamsink.LostBeforeFirstRead), lost(6, 10, streamsink.LostBelowFirst)}
		}
		f.runUntilLost(created, len(want), 0)
		if got := f.sink.lostUnder(created); !slices.Equal(got, want) {
			t.Fatalf("declared %t: recorded %v, want %v", declared, got, want)
		}
		if again := f.reconcile(); len(again.Lost) != 0 {
			t.Fatalf("declared %t: another pass recorded %v, want nothing", declared, again.Lost)
		}
	}
}

// A hole that crosses the declared cutoff is split at it: the store captured 6-10 of an
// incarnation declared with sequence 6, the database lost everything, the durable was deleted and
// the stream dropped 1-8; 1-5 are history, 6-8 exactly a loss, and 9-10 are stored again. Control,
// before the fault: the same declaration recorded 1-5 as history and nothing else.
func TestAHoleAcrossTheCutoffIsSplit(t *testing.T) {
	f := newFixture(t)
	f.deleteConsumer()
	seqs := f.publish("a.x", 10)
	if err := f.stream.Purge(context.Background(), jetstream.WithPurgeSequence(seqs[5])); err != nil {
		t.Fatal(err)
	}
	created := f.declare(6)
	f.runUntilLost(created, 1, seqs[9])
	if got, want := f.sink.lostUnder(created), []streamsink.LostRange{lost(1, 5, streamsink.LostBeforeFirstRead)}; !slices.Equal(got, want) {
		t.Fatalf("control: before the fault the sink recorded %v, want %v", got, want)
	}
	f.sink = newMemSink()
	f.deleteConsumer()
	if err := f.stream.Purge(context.Background(), jetstream.WithPurgeSequence(seqs[8])); err != nil {
		t.Fatal(err)
	}
	f.runUntilLost(created, 2, seqs[9])
	want := []streamsink.LostRange{lost(1, 5, streamsink.LostBeforeFirstRead), lost(6, 8, streamsink.LostBelowFirst)}
	if got := f.sink.lostUnder(created); !slices.Equal(got, want) {
		t.Fatalf("recorded %v, want %v", got, want)
	}
	if applied, _, _ := f.sink.snapshot(); applied[seqs[8]] == 0 || applied[seqs[9]] == 0 {
		t.Fatalf("9-10 not stored again: %v", applied)
	}
}

// N4: the stream, declared with its incarnation and sequence 6, is made again (a new incarnation
// with sequences from 1) during a reconcile pass's coverage read; Run makes its durable again and
// stores the new messages under the new incarnation; later the sink loses 1-5 of it and the stream
// drops them. They are exactly a loss under the new incarnation, and the declaration is refused
// there. Control: TestAFirstDeployRecordsDeclaredHistoryOnly's matching arm, the incarnation left
// alone.
func TestADeclarationDoesNotCrossAStreamRecreation(t *testing.T) {
	f := newFixture(t)
	old := f.publish("a.x", 10)
	if err := f.stream.Purge(context.Background(), jetstream.WithPurgeSequence(old[5])); err != nil {
		t.Fatal(err)
	}
	f.declare(6)
	var refusedLast bool
	var mu sync.Mutex
	f.c.ReportHistoryRefused = func(refused bool) { mu.Lock(); refusedLast = refused; mu.Unlock() }
	f.c.ReconcileEvery = 100 * time.Millisecond
	f.sink.onUncovered = func() { f.makeStreamAgain(false) }
	stop := f.start()
	deadline := time.Now().Add(30 * time.Second)
	for {
		f.sink.mu.Lock()
		ran := f.sink.hookRan
		f.sink.mu.Unlock()
		if ran {
			break
		}
		if time.Now().After(deadline) {
			stop()
			t.Fatal("the stream was not made again within 30 s")
		}
		time.Sleep(20 * time.Millisecond)
	}
	created := f.incarnation().Created
	fresh := f.publish("a.y", 10)
	f.waitLabelled(fresh, "a.y", created)
	for f.ackFloor() < fresh[len(fresh)-1] {
		if time.Now().After(deadline) {
			stop()
			t.Fatalf("the floor reached %d, want %d", f.ackFloor(), fresh[len(fresh)-1])
		}
		time.Sleep(20 * time.Millisecond)
	}
	stop()
	f.sink.forget(streamsink.Stream{Name: f.c.Stream, Created: created}, streamsink.Range{First: fresh[0], Last: fresh[4]})
	if err := f.stream.Purge(context.Background(), jetstream.WithPurgeSequence(fresh[5])); err != nil {
		t.Fatal(err)
	}
	f.reconcile()
	want := []streamsink.LostRange{lost(fresh[0], fresh[4], streamsink.LostBelowFirst)}
	if got := f.sink.lostUnder(created); !slices.Equal(got, want) {
		t.Fatalf("recorded %v under the new incarnation, want %v", got, want)
	}
	mu.Lock()
	defer mu.Unlock()
	if !refusedLast {
		t.Fatal("the declaration for the old incarnation was not refused on the new one")
	}
}

// A durable carrying the computed first-read boundary of an earlier version, in its metadata,
// has no say: with no declaration 1-5 are a loss, and with a declaration of sequence 3 that
// disagrees with it, 1-2 are history and 3-5 a loss.
func TestOldDurableMetadataHasNoAuthority(t *testing.T) {
	for _, before := range []uint64{0, 3} {
		f := newFixture(t)
		created := f.incarnation().Created
		config := f.c.ConsumerConfig()
		config.Metadata = map[string]string{"streamsink.first_read": fmt.Sprintf("%d/6", created.UnixNano())}
		if _, err := f.js.CreateOrUpdateConsumer(context.Background(), f.c.Stream, config); err != nil {
			t.Fatal(err)
		}
		seqs := f.publish("a.x", 10)
		if err := f.stream.Purge(context.Background(), jetstream.WithPurgeSequence(seqs[5])); err != nil {
			t.Fatal(err)
		}
		want := []streamsink.LostRange{lost(1, 5, streamsink.LostBelowFirst)}
		if before > 0 {
			f.declare(before)
			want = []streamsink.LostRange{lost(1, 2, streamsink.LostBeforeFirstRead), lost(3, 5, streamsink.LostBelowFirst)}
		}
		f.runUntilLost(created, len(want), seqs[9])
		if got := f.sink.lostUnder(created); !slices.Equal(got, want) {
			t.Fatalf("declared %d: recorded %v, want %v", before, got, want)
		}
	}
}

// While the NATS server is down when Run starts, Run waits and asks again rather than return;
// once the server is back it makes its durable and stores what the stream holds. Each connection
// reconnects without end and buffers nothing while it does, as the deployed bus client's does
// (internal/bus, ReconnectBufSize -1), so a request then fails at once. One arm's connection was
// made before the server stopped (it is reconnecting); the other's was never made, as a store
// started with NATS down connects in the background (bus.WithConnectInBackground), whose requests
// fail with nats.ErrReconnectBufExceeded.
func TestRunWaitsForAServerThatIsDownAtItsStart(t *testing.T) {
	for _, neverMade := range []bool{false, true} {
		f := newFixture(t)
		seqs := f.publish("a.x", 5)
		options := []nats.Option{nats.MaxReconnects(-1), nats.ReconnectWait(100 * time.Millisecond), nats.ReconnectBufSize(-1)}
		if neverMade {
			f.server.Stop(t)
			options = append(options, nats.RetryOnFailedConnect(true))
		}
		conn, err := nats.Connect(f.server.URL(), options...)
		if err != nil {
			t.Fatal(err)
		}
		js, err := jetstream.New(conn)
		if err != nil {
			t.Fatal(err)
		}
		f.js = js
		if !neverMade {
			f.server.Stop(t)
		}
		stop := f.start()
		time.Sleep(time.Second)
		f.server.Start(t)
		f.waitApplied(seqs)
		stop()
		conn.Close()
	}
}

func (f *fixture) streamFirst() uint64 {
	f.t.Helper()
	info, err := f.stream.Info(context.Background())
	if err != nil {
		f.t.Fatal(err)
	}
	return info.State.FirstSeq
}

// Run makes its durable itself and makes it again when it goes missing, as after a stream restored
// from a snapshot that carries no consumer: with the stream made again under its name, and no
// consumer, while Run runs, every message the new stream holds is applied with the new
// incarnation, and none with the old one. In the second arm the stream is made again while Run
// applies a batch, so no fetch is pending: the next fetch of the gone consumer is a pull request
// no server answers (nats.ErrNoResponders), as in the live stream restore.
func TestRunMakesItsConsumerAgainAfterTheStreamIsMadeAgain(t *testing.T) {
	for _, duringApply := range []bool{false, true} {
		f := newFixture(t)
		stop := f.start()
		f.waitApplied(f.publish("a.x", 20))
		oldCreated := f.incarnation().Created
		remade, release := make(chan struct{}), make(chan struct{})
		makeAgain := func() {
			if err := f.js.DeleteStream(context.Background(), f.c.Stream); err != nil {
				t.Error(err)
			}
			stream, err := f.js.CreateStream(context.Background(), jetstream.StreamConfig{Name: f.c.Stream, Subjects: []string{"a.>", "b.>"}, Storage: jetstream.FileStorage})
			if err != nil {
				t.Error(err)
			}
			f.stream = stream
			close(remade)
		}
		if duringApply {
			f.sink.mu.Lock()
			f.sink.onApply = func() {
				makeAgain()
				<-release
			}
			f.sink.mu.Unlock()
			f.publish("a.x", 1)
			<-remade
			close(release)
		} else {
			makeAgain()
		}
		newCreated := f.incarnation().Created
		if newCreated.Equal(oldCreated) {
			t.Fatal("control: the stream made again kept its creation time")
		}
		fresh := f.publish("a.y", 15)
		f.waitLabelled(fresh, "a.y", newCreated)
		if n := f.sink.appliedAs("a.y", oldCreated); n != 0 {
			t.Fatalf("made again during an Apply %t: %d messages of the new stream were applied with the old incarnation", duringApply, n)
		}
		stop()
	}
}

// With the stream and its durable made again under their names between Run's fetches, Run's
// consumer handle, which names them and not their creation, fetches the new stream's messages; Run
// refuses the batch whose incarnation changed during its fetch, and applies the new messages with
// the new incarnation only.
func TestABatchFetchedAcrossAStreamRecreationIsNotLabelledWithTheOldStream(t *testing.T) {
	f := newFixture(t)
	stop := f.start()
	defer stop()
	f.waitApplied(f.publish("a.x", 20))
	oldCreated := f.incarnation().Created
	f.makeStreamAgain(true)
	newCreated := f.incarnation().Created
	fresh := f.publish("a.y", 15)
	f.waitLabelled(fresh, "a.y", newCreated)
	if n := f.sink.appliedAs("a.y", oldCreated); n != 0 {
		t.Fatalf("%d messages of the new stream were applied with the old incarnation", n)
	}
}

// makeStreamAgain deletes the stream and makes it again under its name, with the durable when
// withConsumer is set.
func (f *fixture) makeStreamAgain(withConsumer bool) {
	f.t.Helper()
	ctx := context.Background()
	if err := f.js.DeleteStream(ctx, f.c.Stream); err != nil {
		f.t.Fatal(err)
	}
	stream, err := f.js.CreateStream(ctx, jetstream.StreamConfig{Name: f.c.Stream, Subjects: []string{"a.>", "b.>"}, Storage: jetstream.FileStorage})
	if err != nil {
		f.t.Fatal(err)
	}
	f.stream = stream
	if withConsumer {
		if _, err := f.js.CreateOrUpdateConsumer(ctx, f.c.Stream, f.c.ConsumerConfig()); err != nil {
			f.t.Fatal(err)
		}
	}
}

// waitLabelled waits until the sink has applied each of seqs as a message of subject with the
// incarnation created.
func (f *fixture) waitLabelled(seqs []uint64, subject string, created time.Time) {
	f.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		f.sink.mu.Lock()
		missing := 0
		for _, seq := range seqs {
			if f.sink.subjects[seq] != subject || !f.sink.labels[seq].Equal(created) {
				missing++
			}
		}
		f.sink.mu.Unlock()
		if missing == 0 {
			return
		}
		if time.Now().After(deadline) {
			f.t.Fatalf("%d of %d sequences not applied as %s of the incarnation created %s after 30 s", missing, len(seqs), subject, created)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// appliedAs counts the messages of subject the sink was ever given with the incarnation created.
func (s *memSink) appliedAs(subject string, created time.Time) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, a := range s.log {
		if a.subject == subject && a.created.Equal(created) {
			n++
		}
	}
	return n
}

// While the sink refuses every write, Run acknowledges nothing, so it pauses and drops nothing, and
// each pass reports the lag: every message published, the delivered ones awaiting their
// acknowledgement among them, and the time the stream stored the oldest. Once the sink takes
// writes again, every message is applied and the lag reported falls to none.
func TestARefusingSinkPausesRunAndItsLagIsReported(t *testing.T) {
	f := newFixture(t)
	f.sink.refuse = 1 << 20
	lags := make(chan streamsink.Lag, 1024)
	f.c.ReconcileEvery = 50 * time.Millisecond
	f.c.ReportLag = func(l streamsink.Lag) {
		select {
		case lags <- l:
		default:
		}
	}
	stop := f.start()
	defer stop()
	seqs := f.publish("a.x", 10)
	first, err := f.stream.GetMsg(context.Background(), seqs[0])
	if err != nil {
		t.Fatal(err)
	}
	waitLag := func(what string, ok func(streamsink.Lag) bool) streamsink.Lag {
		t.Helper()
		deadline := time.After(30 * time.Second)
		for {
			select {
			case l := <-lags:
				if ok(l) {
					return l
				}
			case <-deadline:
				t.Fatalf("no lag report %s within 30 s", what)
			}
		}
	}
	paused := waitLag("of the 10 messages, after a refused batch", func(l streamsink.Lag) bool {
		f.sink.mu.Lock()
		defer f.sink.mu.Unlock()
		return f.sink.refused > 0 && l.Messages == 10
	})
	if !paused.Oldest.Equal(first.Time) {
		t.Fatalf("the lag's oldest message was stored %s, want %s, the first message's time", paused.Oldest, first.Time)
	}
	if applied, _, _ := f.sink.snapshot(); len(applied) != 0 || f.ackFloor() != 0 {
		t.Fatalf("while the sink refused, %d messages were applied and the floor is %d, want none", len(applied), f.ackFloor())
	}
	f.sink.mu.Lock()
	f.sink.refuse = 0
	f.sink.mu.Unlock()
	f.waitApplied(seqs)
	waitLag("of none, once the sink takes writes", func(l streamsink.Lag) bool { return l.Messages == 0 && l.Oldest.IsZero() })
}

// A reconcile pass that waits in the sink's Uncovered, as one does while the replica it reads
// catches up, never holds up the consumer: messages published while it waits are applied and
// acknowledged before it returns.
func TestAWaitingPassNeverHoldsUpTheConsumer(t *testing.T) {
	f := newFixture(t)
	f.c.ReconcileEvery = 50 * time.Millisecond
	entered, release := make(chan struct{}), make(chan struct{})
	f.sink.onUncovered = func() {
		close(entered)
		<-release
	}
	stop := f.start()
	defer stop()
	// Released before stop on every exit, so a failure does not leave Run waiting in the hook.
	var once sync.Once
	releasePass := func() { once.Do(func() { close(release) }) }
	defer releasePass()
	f.waitApplied(f.publish("a.x", 5))
	select {
	case <-entered:
	case <-time.After(30 * time.Second):
		t.Fatal("no pass reached the sink's Uncovered within 30 s")
	}
	during := f.publish("a.y", 5)
	f.waitApplied(during)
	for floor := f.ackFloor(); floor < during[len(during)-1]; floor = f.ackFloor() {
		time.Sleep(20 * time.Millisecond)
	}
	f.sink.mu.Lock()
	returned := f.sink.hookRan
	f.sink.mu.Unlock()
	releasePass()
	if returned {
		t.Fatal("the waiting pass returned before the messages published during it were applied: the check proves nothing")
	}
}

// With Config.PassTimeout set, a pass whose sink never answers Uncovered ends at the deadline, so
// the next pass starts and reports the lag again: at least three reports in two seconds once the
// sink stops answering. Control: with no deadline the pass in Uncovered waits for ever, and at most
// one report (the one that pass made at its start) comes in those two seconds.
func TestAPassEndsAtItsDeadline(t *testing.T) {
	for _, deadline := range []time.Duration{200 * time.Millisecond, 0} {
		f := newFixture(t)
		f.c.ReconcileEvery, f.c.PassTimeout = 50*time.Millisecond, deadline
		var mu sync.Mutex
		reports := 0
		f.c.ReportLag = func(streamsink.Lag) { mu.Lock(); reports++; mu.Unlock() }
		stop := f.start()
		seqs := f.publish("a.x", 5)
		f.waitApplied(seqs)
		for f.ackFloor() < seqs[len(seqs)-1] {
			time.Sleep(20 * time.Millisecond)
		}
		f.sink.mu.Lock()
		f.sink.uncoveredWaits = true
		f.sink.mu.Unlock()
		// Let a pass that already read the sink end, then count.
		time.Sleep(200 * time.Millisecond)
		mu.Lock()
		reports = 0
		mu.Unlock()
		time.Sleep(2 * time.Second)
		mu.Lock()
		n := reports
		mu.Unlock()
		stop()
		switch {
		case deadline > 0 && n < 3:
			t.Fatalf("with a pass deadline of %s the lag was reported %d times in 2 s, want at least 3", deadline, n)
		case deadline == 0 && n > 1:
			t.Fatalf("control: with no pass deadline the lag was reported %d times in 2 s, want at most once: the test cannot tell a deadline from none", n)
		}
	}
}
