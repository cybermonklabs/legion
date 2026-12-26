//go:build natslive

package service_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	standingMarksSeries         = "envoy_fanout_standing_marks"
	standingMarkOldestAgeSeries = "envoy_fanout_standing_mark_oldest_age_seconds"

	presenceAge   = 4 * time.Second
	presenceEvery = time.Second

	holdSpan     = 3 * time.Second
	readingReach = 5 * time.Second
	releaseReach = 15 * time.Second
	readingHold  = 2 * time.Second
	readingSlack = time.Second

	retainedPassEvery = 18 * time.Second
)

// A held session D with no presence key counts for both hold gauges while its mark.<sid> stands,
// as one with presence does: the first gauge reads now less D's hold_at and the second now less
// the stored time of D's held source, which the test stores at least 3 s before D's hold begins.
// The standing-mark series read 1 and now less D's marked_at, which the stand-in reader answers
// from the snapshot the test publishes, at least 3 s before both D's record's write and its
// hold_at. A reader that answers an error counts D as standing, both gauges reading its hold, and
// that scrape exports neither standing-mark series; once D's mark ends, the standing-mark series
// read 0 and 0 and the hold gauges 0, since D has neither presence nor a mark.
func TestTheHoldGaugesCountAStandingMark(t *testing.T) {
	w := startHoldWorld(t, 1, fanouttest.Options{PresenceAge: presenceAge})
	d := w.sessionIn(t, "ses_marked", 0)
	marks := &standIn{}
	markedAt := time.Now()
	marks.publish([]service.StandingMark{{SID: d, MarkedAt: markedAt}}, nil)
	seam := &holdSeam{}
	lagClock := clocktest.New(time.Now())
	opts := w.options("replica-a")
	opts.LagClock = lagClock
	opts.AuthorityPassEvery = time.Hour
	opts.HoldHooks.Turn = seam.turn
	r := w.run(t, 0, opts, nil)
	if err := r.RegisterStandingMark(marks.read); err != nil {
		t.Fatalf("register the stand-in standing-mark reader: %v", err)
	}
	w.awaitOwned(t, r.Service, "the replica to run partition 0")
	reading(t, r.Service, "before D's hold: both hold gauges at 0, and D's standing mark", time.Now(), readingReach,
		holdGauges(held{}), standingMarks(1, markedAt))

	testwait.Span(t, holdSpan, "D's marked_at is to stand at least 3 s before its record's write and its hold_at, which no state of the rig shows")
	w.register(t, d, ctxN(1), alpha)
	w.awaitItems(t, "D's registration", d, ctxN(1), registration)
	source := w.directMail(t, d)
	sourceAt := w.storedAt(t, source)

	testwait.Span(t, holdSpan, "D's held source is to be stored at least 3 s before its hold_at, which no state of the rig shows")
	holdAt := seam.hold(t, w, d, source)
	reading(t, r.Service, "D held with no presence and a standing mark", holdAt, readingReach,
		holdGauges(held{holdAt: holdAt, sourceAt: sourceAt}), standingMarks(1, markedAt))

	marks.publish(nil, errors.New("mark.<sid> is unreadable"))
	failed := time.Now()
	reading(t, r.Service, "the standing-mark reader answering an error", failed, readingReach,
		holdGauges(held{holdAt: holdAt, sourceAt: sourceAt}), noStandingMarks)

	w.awaitHeldValue(t, d, ctxN(1))
	lagClock.Advance(time.Minute)
	reading(t, r.Service, "D's held source past its checkpoint after the one-minute read", time.Now(), time.Second,
		partitionLag(0, sourceAt))
	marks.publish(nil, nil)
	ended := time.Now()
	reading(t, r.Service, "D's mark ended", ended, readingReach, holdGauges(held{}), standingMarks(0, time.Time{}))
	seam.end(t, w, d)
	w.awaitUnheldValue(t, d, ctxN(1))
	w.awaitCheckpoint(t, 0, w.lastSeq(t))
	lagClock.Advance(time.Minute)
	reading(t, r.Service, "D's released copies committed after the one-minute read", time.Now(), time.Second,
		partitionLag(0, time.Time{}))
}

// One replica holds three sessions, each in a partition of its own: A and B, which write their
// presence keys within each of envoy_presence's ages, and C, which has none. Their holds start in
// the order C, A, B, 3 s apart, each on a held source stored 3 s before its hold and before the
// next session's. Both gauges read 0 before any hold. Then they read A's hold, the longest over
// the held sessions with presence: now less A's hold_at and now less A's held source's stored
// time. Once C writes its presence key they read C's. Once C's key is deleted, and A's key is no
// longer written, they read B's once A's last write is older than the bucket's age, which removes
// it with no marker.
func TestTheHoldGaugesReadTheLongestHoldOverHeldSessionsWithPresence(t *testing.T) {
	w := startHoldWorld(t, 3, fanouttest.Options{PresenceAge: presenceAge})
	a, b, c := w.sessionIn(t, "ses_a", 0), w.sessionIn(t, "ses_b", 1), w.sessionIn(t, "ses_c", 2)
	presence := keepPresent(t, w, a, b)

	seam := &holdSeam{}
	opts := w.options("replica-a")
	opts.AuthorityPassEvery = time.Hour
	opts.HoldHooks.Turn = seam.turn
	r := w.run(t, 0, opts, nil)
	w.awaitOwned(t, r.Service, "the replica to run its three partitions")
	reading(t, r.Service, "before any hold", time.Now(), readingReach, holdGauges(held{}))

	sourceC := w.directMail(t, c)
	atC := w.storedAt(t, sourceC)
	testwait.Span(t, holdSpan, "C's held source is to be stored at least 3 s before C's hold_at, which no state of the rig shows")
	holdC := seam.hold(t, w, c, sourceC)
	sourceA := w.directMail(t, a)
	atA := w.storedAt(t, sourceA)
	testwait.Span(t, holdSpan, "A's hold is to start at least 3 s after C's, on a source stored 3 s before it, which no state of the rig shows")
	holdA := seam.hold(t, w, a, sourceA)
	sourceB := w.directMail(t, b)
	atB := w.storedAt(t, sourceB)
	testwait.Span(t, holdSpan, "B's hold is to start at least 3 s after A's, on a source stored 3 s before it, which no state of the rig shows")
	holdB := seam.hold(t, w, b, sourceB)
	reading(t, r.Service, "A's hold, the longest over A and B, which have presence", holdB, readingReach,
		holdGauges(held{holdAt: holdA, sourceAt: atA}))

	presence.keep(t, c)
	reading(t, r.Service, "C's hold, once C writes its presence key", time.Now(), readingReach,
		holdGauges(held{holdAt: holdC, sourceAt: atC}))

	presence.remove(t, c)
	lastA := presence.stop(a)
	reading(t, r.Service, "B's hold, once C's key is deleted and A's last write is older than the bucket's age",
		lastA.Add(presenceAge), readingReach, holdGauges(held{holdAt: holdB, sourceAt: atB}))
}

// One replica holds B, which has presence, on a source stored 3 s before B's hold. Once that
// source leaves ENVOY_NOTIFICATIONS by the test stream's age and B's drain writes its retention
// gap, the second gauge reads now less the stored time of the stream's first retained source,
// stored more than 3 s after B's hold_at, while the first still reads now less B's hold_at; no
// later source leaves the stream before B's hold ends, and both read 0 once it has.
func TestTheGaugesReadTheFirstRetainedSourceAfterARetentionGap(t *testing.T) {
	w := startHoldWorld(t, 1, fanouttest.Options{NotificationsAge: 15 * time.Second, PresenceAge: presenceAge})
	b, other := w.sessionIn(t, "ses_retained", 0), w.sessionIn(t, "ses_other", 0)
	keepPresent(t, w, b)

	seam, reads := &holdSeam{}, newHeldReads()
	opts := w.options("replica-a")
	lagClock := clocktest.New(time.Now())
	opts.LagClock = lagClock
	opts.AuthorityPassEvery = time.Hour
	opts.HoldHooks.Turn, opts.HoldHooks.BeforeHeldRead = seam.turn, reads.before
	r := w.run(t, 0, opts, nil)
	w.awaitOwned(t, r.Service, "the replica to run partition 0")
	w.register(t, b, ctxN(1), alpha)
	w.awaitItems(t, "B's registration", b, ctxN(1), registration)

	source := w.directMail(t, b)
	sourceAt := w.storedAt(t, source)
	testwait.Span(t, holdSpan, "B's held source is to be stored at least 3 s before its hold_at, which no state of the rig shows")
	holdAt := seam.hold(t, w, b, source)
	w.awaitHeldValue(t, b, ctxN(1))
	lagClock.Advance(time.Minute)
	reading(t, r.Service, "B's hold", holdAt, readingReach,
		holdGauges(held{holdAt: holdAt, sourceAt: sourceAt}), partitionLag(0, sourceAt))

	testwait.Span(t, 3*holdSpan, "the first retained source is to be stored more than 3 s after B's hold_at, and long enough after B's held source that the gap and the readings end before it leaves the stream; no state shows that span")
	w.directMail(t, b)
	w.directMail(t, other)
	gap := w.retentionGap(t, seam, reads, b, source)
	first, firstAt := w.firstRetained(t)
	if firstAt.Before(holdAt.Add(holdSpan)) {
		t.Fatalf("the stream's first retained source %d was stored at %v, less than 3 s after B's hold_at %v", first, firstAt, holdAt)
	}
	lagClock.Advance(time.Minute)
	reading(t, r.Service, "B's hold after its retention gap", gap, time.Second,
		holdGauges(held{holdAt: holdAt, sourceAt: firstAt}), partitionLag(0, firstAt))

	reads.open()
	reading(t, r.Service, "B's hold ended", time.Now(), readingReach, holdGauges(held{}))
	if now, _ := w.firstRetained(t); now != first {
		t.Fatalf("the stream's first retained source moved from %d to %d before B's hold ended", first, now)
	}
	w.awaitUnheldValue(t, b, ctxN(1))
	w.awaitCheckpoint(t, 0, w.lastSeq(t))
	lagClock.Advance(time.Minute)
	reading(t, r.Service, "B's released copies committed after the one-minute read", time.Now(), time.Second,
		partitionLag(0, time.Time{}))
}

// One replica holds B, which has presence, and C, held 3 s before B, whose presence key is deleted
// before B's hold starts, so C's hold is the longer and C has no presence. The partition then
// passes to a second replica while the first keeps running. R5's clock-skew release, which the
// case names, is not built yet, so the takeover is a cut of the first replica's connections until
// the second acquires the partition once its liveness key ages out; the first's owner then finds
// itself deposed and stops. Within 15 s of the takeover the first replica reads 0 for both hold
// gauges, and the second reads now less B's original hold_at and now less the stored time of B's
// held source, having counted C as having no presence. Both read 0 once B's hold ends.
func TestTheHoldGaugesCarryAHoldAcrossATakeover(t *testing.T) {
	options := fanouttest.Options{PresenceAge: presenceAge, LivenessAge: 3 * time.Second}
	w := startHoldWorld(t, 1, options)
	b, c := w.sessionIn(t, "ses_b", 0), w.sessionIn(t, "ses_c", 0)
	presence := keepPresent(t, w, b, c)

	seam := &holdSeam{}
	opts := w.takeoverOptions("replica-a", options, time.Hour)
	opts.HoldHooks.Turn = seam.turn
	lagClock := clocktest.New(time.Now())
	opts.LagClock = lagClock
	first := w.run(t, 0, opts, nil)
	w.awaitOwned(t, first.Service, "the first replica to run partition 0")
	w.register(t, b, ctxN(1), alpha)
	w.register(t, c, ctxN(1), alpha)
	w.awaitItems(t, "B's registration", b, ctxN(1), registration)
	w.awaitItems(t, "C's registration", c, ctxN(1), registration)

	sourceC := w.directMail(t, c)
	testwait.Span(t, holdSpan, "C's held source is to be stored at least 3 s before C's hold_at, which no state of the rig shows")
	seam.hold(t, w, c, sourceC)
	presence.remove(t, c)
	sourceB := w.directMail(t, b)
	sourceAt := w.storedAt(t, sourceB)
	testwait.Span(t, holdSpan, "B's hold is to start at least 3 s after C's, on a source stored 3 s before it, which no state of the rig shows")
	holdB := seam.hold(t, w, b, sourceB)
	w.awaitHeldValue(t, b, ctxN(1))
	w.awaitHeldValue(t, c, ctxN(1))
	lagClock.Advance(time.Minute)
	reading(t, first.Service, "the first replica: B's hold, C having no presence", holdB, readingReach,
		holdGauges(held{holdAt: holdB, sourceAt: sourceAt}))
	reading(t, first.Service, "C's held source counts without presence", time.Now(), time.Second,
		partitionLag(0, w.storedAt(t, sourceC)))

	secondOptions := w.takeoverOptions("replica-b", options, time.Hour)
	secondLagClock := clocktest.New(time.Now())
	secondOptions.LagClock = secondLagClock
	second, reads := w.takeOver(t, first, secondOptions)
	released := time.Now()
	reading(t, first.Service, "the first replica, which lost the partition", released, releaseReach, holdGauges(held{}))
	reading(t, second.Service, "the second replica: B's original hold, C having no presence", released, releaseReach,
		holdGauges(held{holdAt: holdB, sourceAt: sourceAt}))
	reading(t, first.Service, "the first replica exports no lag after losing its partition", released, releaseReach, noPartitionLag)
	reading(t, second.Service, "the second replica counts C's held source without presence", time.Now(), readingReach,
		partitionLag(0, w.storedAt(t, sourceC)))

	reads.open()
	reading(t, second.Service, "the second replica once B's hold ends", time.Now(), readingReach, holdGauges(held{}))
	w.awaitUnheldValue(t, b, ctxN(1))
	w.awaitUnheldValue(t, c, ctxN(1))
	w.awaitCheckpoint(t, 0, w.lastSeq(t))
	secondLagClock.Advance(time.Minute)
	reading(t, second.Service, "the second replica committed the released copies", time.Now(), time.Second,
		partitionLag(0, time.Time{}))
}

// One replica holds B, which has presence, on a source stored 3 s before B's hold, with B's cause
// standing, so no drain runs and B's stored hold position stays at that source while retention
// passes it; the stream's first retained source is stored more than 3 s after B's hold_at, and no
// later source leaves the stream before B's hold ends. The partition then passes to a second
// replica while the first keeps running, by a cut of the first's connections, since R5's
// clock-skew release, which the case names, is not built yet. The second replica recovers B's hold
// from that stored position, which names a source retention has passed, and its drain's reads wait,
// so it writes no retention gap meanwhile. Within 15 s of the takeover the first replica reads 0
// for both hold gauges, and the second reads now less B's original hold_at and now less the stored
// time of the stream's first retained source. Both read 0 once B's hold ends.
//
// Each authority pass stores its record in ENVOY_NOTIFICATIONS on the condition that the pass
// subject's previous record is still stored there, and a new owner of partition 0 refuses the stream
// once no pass record that ENVOY_CONTROL's newest pass copy names is left in it. So the owners pass
// each 18 s on a stream that keeps a source 25 s: each pass record stays 7 s past the next one, and
// a pass record always stands in the stream. The stream's first retained source, the direct mail
// stored 10 s after B's hold or the pass record after B's held source, whichever is first, outlives
// the takeover and the readings, which the test holds until B's hold ends.
func TestTheHoldGaugesCarryAHoldPastRetentionAcrossATakeover(t *testing.T) {
	options := fanouttest.Options{NotificationsAge: 25 * time.Second, PresenceAge: presenceAge, LivenessAge: 3 * time.Second}
	w := startHoldWorld(t, 1, options)
	b, other := w.sessionIn(t, "ses_retained", 0), w.sessionIn(t, "ses_other", 0)
	keepPresent(t, w, b)

	seam := &holdSeam{}
	opts := w.takeoverOptions("replica-a", options, retainedPassEvery)
	opts.HoldHooks.Turn = seam.turn
	lagClock := clocktest.New(time.Now())
	opts.LagClock = lagClock
	first := w.run(t, 0, opts, nil)
	w.awaitOwned(t, first.Service, "the first replica to run partition 0")
	w.register(t, b, ctxN(1), alpha)
	w.awaitItems(t, "B's registration", b, ctxN(1), registration)

	source := w.directMail(t, b)
	sourceAt := w.storedAt(t, source)
	testwait.Span(t, holdSpan, "B's held source is to be stored at least 3 s before its hold_at, which no state of the rig shows")
	holdAt := seam.hold(t, w, b, source)
	value := w.awaitHeldValue(t, b, ctxN(1))
	if *value.HoldSeq != source {
		t.Fatalf("B's stored hold position is %d, want its held source %d", *value.HoldSeq, source)
	}
	reading(t, first.Service, "the first replica: B's hold", holdAt, readingReach, holdGauges(held{holdAt: holdAt, sourceAt: sourceAt}))
	lagClock.Advance(time.Minute)
	reading(t, first.Service, "B's held source before retention", time.Now(), time.Second, partitionLag(0, sourceAt))
	testwait.Span(t, 10*time.Second, "a source stored more than 3 s after B's hold_at is to stand after B's held source long enough that the takeover and the readings end before it leaves the stream; no state shows that span")
	w.directMail(t, other)
	w.awaitRetentionPast(t, source)
	retained, retainedAt := w.firstRetained(t)
	if retainedAt.Before(holdAt.Add(holdSpan)) {
		t.Fatalf("the stream's first retained source is %d stored at %v, want one stored more than 3 s after B's hold_at %v", retained, retainedAt, holdAt)
	}
	lagClock.Advance(time.Minute)
	reading(t, first.Service, "the first retained source after retention", time.Now(), time.Second, partitionLag(0, retainedAt))

	secondOptions := w.takeoverOptions("replica-b", options, retainedPassEvery)
	secondLagClock := clocktest.New(time.Now())
	secondOptions.LagClock = secondLagClock
	second, reads := w.takeOver(t, first, secondOptions)
	released := time.Now()
	reading(t, first.Service, "the first replica, which lost the partition", released, releaseReach, holdGauges(held{}))
	reading(t, second.Service, "the second replica: B's original hold, recovered at a source retention has passed", released, releaseReach,
		holdGauges(held{holdAt: holdAt, sourceAt: retainedAt}))
	reading(t, first.Service, "the first replica exports no lag after losing its partition", released, releaseReach, noPartitionLag)
	reading(t, second.Service, "the second replica counts the first retained source", time.Now(), readingReach,
		partitionLag(0, retainedAt))

	reads.open()
	reading(t, second.Service, "the second replica once B's hold ends", time.Now(), readingReach, holdGauges(held{}))
	if now, _ := w.firstRetained(t); now != retained {
		t.Fatalf("the stream's first retained source moved from %d to %d before B's hold ended", retained, now)
	}
	w.awaitUnheldValue(t, b, ctxN(1))
	w.awaitCheckpoint(t, 0, w.lastSeq(t))
	secondLagClock.Advance(time.Minute)
	reading(t, second.Service, "the second replica committed the released copies", time.Now(), time.Second,
		partitionLag(0, time.Time{}))
}

func (w *holdWorld) takeoverOptions(holder string, options fanouttest.Options, passEvery time.Duration) service.Options {
	opts := w.options(holder)
	opts.AuthorityPassEvery = passEvery
	opts.LivenessEvery = options.LivenessEvery()
	return opts
}

func (w *holdWorld) takeOver(t *testing.T, first *holdReplica, opts service.Options) (*holdReplica, *heldReads) {
	t.Helper()
	reads := newHeldReads()
	reads.block(0, 0)
	opts.HoldHooks.BeforeHeldRead = reads.before
	second := w.run(t, 1, opts, nil)
	first.proxy.Cut()
	w.awaitOwned(t, second.Service, "the second replica to take partition 0 over")
	first.proxy.Restore()
	return second, reads
}

func (w *holdWorld) retentionGap(t *testing.T, seam *holdSeam, reads *heldReads, sid string, source uint64) time.Time {
	t.Helper()
	reads.block(native.FanoutPartition(sid, w.partitions), source)
	w.awaitRetentionPast(t, source)
	seam.end(t, w, sid)
	testwait.Until(t, fmt.Sprintf("the retention gap to move %s's stored hold position past %d", sid, source), func() (*uint64, bool) {
		value, _ := w.contextValue(t, sid, ctxN(1))
		return value.HoldSeq, value.HoldSeq != nil && *value.HoldSeq > source
	})
	return time.Now()
}

func (w *holdWorld) storedAt(t *testing.T, seq uint64) time.Time {
	t.Helper()
	msg, err := w.ops.Leader(bus.Stream).NextBySubject(testnats.Context(t), bus.Stream, ">", seq)
	if err != nil || msg.Sequence != seq {
		t.Fatalf("read %s at %d at the leader: %d, %v", bus.Stream, seq, msg.Sequence, err)
	}
	return msg.Time
}

func (w *holdWorld) firstRetained(t *testing.T) (uint64, time.Time) {
	t.Helper()
	status, err := w.ops.Leader(bus.Stream).StreamStatus(testnats.Context(t), bus.Stream, "")
	if err != nil {
		t.Fatalf("read %s at the leader: %v", bus.Stream, err)
	}
	return status.FirstSequence, w.storedAt(t, status.FirstSequence)
}

type standIn struct {
	snapshot atomic.Pointer[standingAnswer]
}

type standingAnswer struct {
	marks []service.StandingMark
	err   error
}

func (s *standIn) publish(marks []service.StandingMark, err error) {
	s.snapshot.Store(&standingAnswer{marks: marks, err: err})
}

func (s *standIn) read() ([]service.StandingMark, error) {
	answer := s.snapshot.Load()
	return answer.marks, answer.err
}

type holdSeam struct {
	mu    sync.Mutex
	calls []seamCall
}

type seamCall struct {
	partition uint32
	do        func(*scan.Partition) bool
	done      chan struct{}
}

func (s *holdSeam) turn(_ context.Context, partition uint32, p *scan.Partition) {
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := s.calls[:0]
	for _, c := range s.calls {
		if c.partition == partition && c.do(p) {
			close(c.done)
			continue
		}
		kept = append(kept, c)
	}
	s.calls = kept
}

func (s *holdSeam) call(t *testing.T, what string, partition uint32, do func(*scan.Partition) bool) {
	t.Helper()
	done := make(chan struct{})
	s.mu.Lock()
	s.calls = append(s.calls, seamCall{partition: partition, do: do, done: done})
	s.mu.Unlock()
	testwait.Receive(t, what, done)
}

func (s *holdSeam) hold(t *testing.T, w *holdWorld, sid string, seq uint64) time.Time {
	t.Helper()
	ctx := contextOf(t, sid, ctxN(1))
	var at time.Time
	s.call(t, fmt.Sprintf("the owner to hold %s at %d", sid, seq), native.FanoutPartition(sid, w.partitions), func(p *scan.Partition) bool {
		if p.Seen() < seq {
			return false
		}
		at = time.Now()
		p.HoldSession(sid, protocol.HoldUnavailable, ctx, protocol.Position{StreamID: p.Identity(), Seq: seq}, at)
		return true
	})
	return at
}

func (s *holdSeam) end(t *testing.T, w *holdWorld, sid string) {
	t.Helper()
	ctx := contextOf(t, sid, ctxN(1))
	s.call(t, fmt.Sprintf("the owner to end %s's hold cause", sid), native.FanoutPartition(sid, w.partitions), func(p *scan.Partition) bool {
		p.EndHoldCause(sid, protocol.HoldUnavailable, ctx)
		return true
	})
}

type heldReads struct {
	mu      sync.Mutex
	blocked map[uint32]uint64
	release chan struct{}
	once    sync.Once
}

func newHeldReads() *heldReads {
	return &heldReads{blocked: map[uint32]uint64{}, release: make(chan struct{})}
}

func (g *heldReads) block(partition uint32, after uint64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.blocked[partition] = after
}

func (g *heldReads) open() { g.once.Do(func() { close(g.release) }) }

func (g *heldReads) before(ctx context.Context, partition uint32, seq uint64) error {
	g.mu.Lock()
	after, blocked := g.blocked[partition]
	g.mu.Unlock()
	if !blocked || seq <= after {
		return nil
	}
	select {
	case <-g.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type presenceKeeper struct {
	kv   jetstream.KeyValue
	mu   sync.Mutex
	kept map[string]time.Time
	errs chan error
}

func keepPresent(t *testing.T, w *holdWorld, sids ...string) *presenceKeeper {
	t.Helper()
	kv, err := w.ops.JetStream("KV_"+native.PresenceBucket).KeyValue(testnats.Context(t), native.PresenceBucket)
	if err != nil {
		t.Fatalf("open %s: %v", native.PresenceBucket, err)
	}
	k := &presenceKeeper{kv: kv, kept: map[string]time.Time{}, errs: make(chan error, 1)}
	for _, sid := range sids {
		k.keep(t, sid)
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticks := time.NewTicker(presenceEvery)
		defer ticks.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticks.C:
			}
			k.mu.Lock()
			for sid := range k.kept {
				if err := k.write(sid); err != nil {
					select {
					case k.errs <- err:
					default:
					}
				}
			}
			k.mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		close(stop)
		<-done
		select {
		case err := <-k.errs:
			t.Errorf("the rig's presence writes: %v", err)
		default:
		}
	})
	return k
}

func presenceKeyOf(t *testing.T, sid string) string {
	t.Helper()
	key, err := native.PresenceKey(sid, "client-1")
	if err != nil {
		t.Fatalf("the presence key of %s: %v", sid, err)
	}
	return key
}

func (k *presenceKeeper) write(sid string) error {
	p := native.Presence{SessionID: sid, ClientInstanceID: "client-1", Plugin: "envoy-test", PluginVersion: "1.0.0", Host: "host-a", Dir: "/work", Title: "a test session"}
	key, err := p.Key()
	if err != nil {
		return err
	}
	raw, err := native.EncodePresence(p)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := k.kv.Put(ctx, key, raw); err != nil {
		return fmt.Errorf("store a presence of %s: %w", sid, err)
	}
	k.kept[sid] = time.Now()
	return nil
}

func (k *presenceKeeper) keep(t *testing.T, sid string) {
	t.Helper()
	k.mu.Lock()
	defer k.mu.Unlock()
	if err := k.write(sid); err != nil {
		t.Fatal(err)
	}
}

func (k *presenceKeeper) stop(sid string) time.Time {
	k.mu.Lock()
	defer k.mu.Unlock()
	last := k.kept[sid]
	delete(k.kept, sid)
	return last
}

func (k *presenceKeeper) remove(t *testing.T, sid string) {
	t.Helper()
	k.stop(sid)
	if err := k.kv.Delete(testnats.Context(t), presenceKeyOf(t, sid)); err != nil {
		t.Fatalf("delete %s's presence key: %v", sid, err)
	}
}

type held struct {
	holdAt, sourceAt time.Time
}

type check func(body string, now time.Time) string

func holdGauges(want held) check {
	return func(body string, now time.Time) string {
		expect := func(from time.Time) float64 {
			if from.IsZero() {
				return 0
			}
			return now.Sub(from).Seconds()
		}
		var problems []string
		for _, gauge := range []struct {
			name string
			from time.Time
		}{{native.FanoutHoldSecondsSeries, want.holdAt}, {native.FanoutHoldOldestAgeSeries, want.sourceAt}} {
			value, problem := unlabelled(body, gauge.name)
			if problem == "" && math.Abs(value-expect(gauge.from)) > readingSlack.Seconds() {
				problem = fmt.Sprintf("%s reads %g, want %g within %s", gauge.name, value, expect(gauge.from), readingSlack)
			}
			if problem != "" {
				problems = append(problems, problem)
			}
		}
		return strings.Join(problems, "; ")
	}
}

func standingMarks(count int, oldest time.Time) check {
	return func(body string, now time.Time) string {
		n, problem := unlabelled(body, standingMarksSeries)
		if problem != "" {
			return problem
		}
		if n != float64(count) {
			return fmt.Sprintf("%s reads %g, want %d", standingMarksSeries, n, count)
		}
		age, problem := unlabelled(body, standingMarkOldestAgeSeries)
		if problem != "" {
			return problem
		}
		want := 0.0
		if !oldest.IsZero() {
			want = now.Sub(oldest).Seconds()
		}
		if math.Abs(age-want) > readingSlack.Seconds() {
			return fmt.Sprintf("%s reads %g, want %g within %s", standingMarkOldestAgeSeries, age, want, readingSlack)
		}
		return ""
	}
}

func noStandingMarks(body string, _ time.Time) string {
	for _, name := range []string{standingMarksSeries, standingMarkOldestAgeSeries} {
		if samples := samplesOf(body, name); len(samples) != 0 {
			return fmt.Sprintf("%s is exported as %v, want no series", name, samples)
		}
	}
	return ""
}

type metricSample struct {
	labels string
	value  float64
}

func samplesOf(body, name string) []metricSample {
	var out []metricSample
	for line := range strings.Lines(body) {
		line = strings.TrimSpace(line)
		rest, ok := strings.CutPrefix(line, name)
		if !ok || strings.HasPrefix(line, "#") || rest == "" || rest[0] != ' ' && rest[0] != '{' {
			continue
		}
		labels := ""
		if rest[0] == '{' {
			end := strings.IndexByte(rest, '}')
			if end < 0 {
				continue
			}
			labels, rest = rest[:end+1], rest[end+1:]
		}
		value, err := strconv.ParseFloat(strings.TrimSpace(rest), 64)
		if err != nil {
			continue
		}
		out = append(out, metricSample{labels: labels, value: value})
	}
	return out
}

func unlabelled(body, name string) (float64, string) {
	samples := samplesOf(body, name)
	switch {
	case len(samples) == 0:
		return 0, name + " is not exported"
	case len(samples) > 1 || samples[0].labels != "":
		return 0, fmt.Sprintf("%s is exported as %v, want one series with no label", name, samples)
	}
	return samples[0].value, ""
}

func scrape(t *testing.T, s *service.Service) string {
	t.Helper()
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("/metrics answered %d: %s", rec.Code, rec.Body)
	}
	return rec.Body.String()
}

func reading(t *testing.T, s *service.Service, what string, step time.Time, reach time.Duration, checks ...check) {
	t.Helper()
	read := func() string {
		body := scrape(t, s)
		now := time.Now()
		var problems []string
		for _, c := range checks {
			if problem := c(body, now); problem != "" {
				problems = append(problems, problem)
			}
		}
		return strings.Join(problems, "; ")
	}
	deadline := step.Add(reach)
	last := testwait.Until(t, what, func() (string, bool) {
		problem := read()
		return problem, problem == "" || !time.Now().Before(deadline)
	})
	if last != "" {
		t.Fatalf("%s: not read within %s of its step: %s", what, reach, last)
	}
	end := time.Now().Add(readingHold)
	testwait.Until(t, what+" to hold over "+readingHold.String(), func() (string, bool) {
		if problem := read(); problem != "" {
			t.Fatalf("%s: read, then within %s: %s", what, readingHold, problem)
		}
		return "", !time.Now().Before(end)
	})
}

func TestTheLagGaugeCountsAHeldSessionWithNoPresenceOrMark(t *testing.T) {
	w := startHoldWorld(t, 1, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_unmarked", 0)
	seam := &holdSeam{}
	lagClock := clocktest.New(time.Now())
	opts := w.options("replica-a")
	opts.AuthorityPassEvery = time.Hour
	opts.LagClock = lagClock
	opts.HoldHooks.Turn = seam.turn
	r := w.run(t, 0, opts, nil)
	w.awaitOwned(t, r.Service, "the replica to run partition 0")
	w.register(t, sid, ctxN(1), alpha)
	w.awaitItems(t, "the registration", sid, ctxN(1), registration)
	source := w.directMail(t, sid)
	storedAt := w.storedAt(t, source)
	testwait.Span(t, holdSpan, "the held source stands at least 3 seconds before the hold")
	seam.hold(t, w, sid, source)
	w.awaitHeldValue(t, sid, ctxN(1))
	lagClock.Advance(time.Minute)
	reading(t, r.Service, "an unmarked absent session's held source", time.Now(), time.Second,
		holdGauges(held{}), partitionLag(0, storedAt))
	seam.end(t, w, sid)
	w.awaitUnheldValue(t, sid, ctxN(1))
	w.awaitCheckpoint(t, 0, w.lastSeq(t))
	lagClock.Advance(time.Minute)
	reading(t, r.Service, "the released source committed", time.Now(), time.Second,
		holdGauges(held{}), partitionLag(0, time.Time{}))
}

func partitionLag(partition uint32, storedAt time.Time) check {
	return func(body string, now time.Time) string {
		label := fmt.Sprintf(`{partition="%d"}`, partition)
		for _, sample := range samplesOf(body, service.PartitionLagSeries) {
			if sample.labels != label {
				continue
			}
			want := 0.0
			if !storedAt.IsZero() {
				want = now.Sub(storedAt).Seconds()
			}
			if math.Abs(sample.value-want) > readingSlack.Seconds() {
				return fmt.Sprintf("%s%s reads %g, want %g within %s", service.PartitionLagSeries, label, sample.value, want, readingSlack)
			}
			return ""
		}
		return service.PartitionLagSeries + label + " is not exported"
	}
}

func noPartitionLag(body string, _ time.Time) string {
	if samples := samplesOf(body, service.PartitionLagSeries); len(samples) != 0 {
		return fmt.Sprintf("%s exports %v, want no released partition's series", service.PartitionLagSeries, samples)
	}
	return ""
}
