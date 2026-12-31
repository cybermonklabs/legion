package delivery

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

// If this test fails because it is brittle, delete it.
func TestATakeOverThatLosesAReplyWithItsConnectionReplacesADeadHolderWithinTheStatedBound(t *testing.T) {
	t.Parallel()
	logs := captureIntakeLogs(t)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	publisher := intakeTestClient(t)

	holder, holderClock := startFakeClockHolder(t, pool, natsURL, publisher)
	held, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
	if err != nil {
		t.Fatalf("read the durable the holder bound: %v", err)
	}
	relay := testnats.StartUnansweredRelayOn(t, natsURL, "$JS.API.CONSUMER.INFO."+testnatsstream.NotificationsStream+"."+consumernames.DispatchDeliveryDurable)
	tries := newHoldTries()
	standby := startIntakeProcessWith(t, pool, relay.URL(), nil, tries.on, envoybustest.Answered(t)...)
	tries.standBy(t, "the standby, while the holder held the durable", 0)
	relay.PassThenDrop(1, 1)
	killFakeClockHolder(t, pool, holder, holderClock)

	tries.clock.Advance(durableBindInterval)
	from := tries.clock.Now()
	waitFor(t, func() bool { return relay.Sent() >= 2 }, func() string {
		return "the standby did not send the take-over's read of the durable: " + consumerState(publisher)
	})
	conn := standby.client.Connection()
	before := conn.Stats().Reconnects
	relay.Drop()
	waitFor(t, func() bool { return conn.Stats().Reconnects > before }, func() string {
		return "the standby's connection did not reconnect through the relay: " + consumerState(publisher)
	})
	delivering := tries.ended(t, "the standby's try whose take-over's read of the durable the relay dropped")
	if !delivering {
		failed := lookupFailures(logs())
		if len(failed) == 0 || !strings.Contains(failed[len(failed)-1], envoybustest.ErrRequestLostWithConnection.Error()) {
			t.Fatalf("the standby's take-over whose read of the durable the relay dropped and the row cut did not fail as lost with its connection (%v); its failed reads: %q",
				envoybustest.ErrRequestLostWithConnection, failed)
		}
		delivering = tries.next(t, "the standby's poll after the take-over that lost its read")
	}
	if !delivering {
		t.Fatalf("the standby's poll after the take-over that lost its read left it standing by: %s", consumerState(publisher))
	}
	took := tries.clock.Now().Sub(from)
	waitFor(t, func() bool {
		info, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		return err == nil && info.PushBound && info.Config.DeliverSubject != held.Config.DeliverSubject
	}, func() string {
		return "the standby delivers, and the durable is not push-bound to a subject of its own: " + consumerState(publisher)
	})
	t.Logf("the standby took the durable over %s after its first try that found the hold free, on its hold clock", took)
	if took > durableBindInterval {
		t.Errorf("the standby took the durable over %s after its first try that found the dead holder's hold free, on its hold clock, with one reply of its take-over lost with its connection; want within one durableBindInterval (%s)",
			took, durableBindInterval)
	}
}

func lookupFailures(records []map[string]any) []string {
	var failed []string
	for _, record := range records {
		if record["msg"] == "dispatch delivery: look up NATS consumer" {
			text, _ := record["error"].(string)
			failed = append(failed, text)
		}
	}
	return failed
}

func startFakeClockHolder(t *testing.T, pool *store.Pool, natsURL string, publisher *envoybustest.Client) (*intakeProcess, *clocktest.Fake) {
	t.Helper()
	holdClock := fakeIntakeClock()
	var tried <-chan struct{}
	holder := startIntakeProcessWith(t, pool, natsURL, nil, func(intake *Intake) {
		intake.holdClock = holdClock
		tried = firstTryEnded(intake)
	})
	awaitBoundDurable(t, publisher)
	testwait.Receive(t, "the holder's first try for the hold to end", tried)
	keepHoldRowLive(t, pool, holder.intake.holder)
	return holder, holdClock
}

func killFakeClockHolder(t *testing.T, pool *store.Pool, holder *intakeProcess, holdClock *clocktest.Fake) {
	t.Helper()
	holder.leases.cut.Store(true)
	holder.client.Close()
	loseHold(t, holdClock, holder.intake)
	lapseHoldRow(t, pool, holder.intake.holder)
}

const worstPhaseLead = 10 * time.Millisecond

const worstPhasePoll = 3 * durableBindInterval

func TestADeadHolderIsReplacedWithinTheStatedBoundAtTheWorstPhase(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	publisher := intakeTestClient(t)

	holder, holderClock := startFakeClockHolder(t, pool, natsURL, publisher)
	held, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
	if err != nil {
		t.Fatalf("read the durable the holder bound: %v", err)
	}
	standby, _ := startLapseStandby(t, pool, natsURL, worstPhasePoll)
	killFakeClockHolder(t, pool, holder, holderClock)

	standby.reads.answerNext(worstPhaseLead)
	standby.tries.clock.Advance(worstPhasePoll)
	if standby.tries.ended(t, "the standby's poll after the holder died") {
		t.Fatalf("the row is not arranged: the standby's poll, whose read the row answered with %s of the hold left, took the durable over: %s", worstPhaseLead, consumerState(publisher))
	}
	lapse := lapseArmedBy(t, standby.tries, standby.reads, "the standby's poll after the holder died")
	died := lapse.Add(-intakeHoldTTL)
	standby.takeOverAtLapse(t, ctx, pool, lapse, func() string { return consumerState(publisher) })
	took := standby.tries.clock.Now().Sub(died)
	waitFor(t, func() bool {
		info, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		return err == nil && info.PushBound && info.Config.DeliverSubject != held.Config.DeliverSubject
	}, func() string {
		return "the standby delivers, and the durable is not push-bound to a subject of its own: " + consumerState(publisher)
	})
	t.Logf("worst phase: the standby's poll found %s of the hold left; the standby took the durable over %s after the holder died, on its hold clock", worstPhaseLead, took)
	if bound := intakeHoldTTL + durableBindInterval; took > bound {
		t.Errorf("the standby took the durable over %s after the holder died the instant after a renewal, its poll %s before the lapse, on its hold clock; want within intakeHoldTTL plus one durableBindInterval (%s)",
			took, worstPhaseLead, bound)
	}
}

const lapseStandbyPoll = 4 * intakeHoldTTL

type lapseStandby struct {
	*intakeProcess
	tries   *holdTries
	reads   *holdReads
	fetched chan fetchedAt
}

type fetchedAt struct{ hold, wall time.Time }

func startLapseStandby(t *testing.T, pool *store.Pool, natsURL string, poll time.Duration) (*lapseStandby, time.Time) {
	t.Helper()
	s := &lapseStandby{tries: newHoldTries(), reads: new(holdReads), fetched: make(chan fetchedAt, 1)}
	s.reads.answerNext(intakeHoldTTL)
	s.intakeProcess = startIntakeProcessWith(t, pool, natsURL, nil, func(intake *Intake) {
		s.tries.on(intake)
		intake.bindEvery = poll
		s.reads.HoldPool = intake.leases
		intake.leases = s.reads
	})
	fetching := func(int) {
		select {
		case s.fetched <- fetchedAt{hold: s.tries.clock.Now(), wall: time.Now()}:
		default:
		}
	}
	s.fetching.Store(&fetching)
	s.tries.standBy(t, "the standby, while the holder held the durable", 0)
	return s, lapseArmedBy(t, s.tries, s.reads, "the standby's try as it started")
}

func (s *lapseStandby) takeOverAtLapse(t *testing.T, ctx context.Context, pool *store.Pool, lapse time.Time, state func() string) {
	t.Helper()
	if left := readHold(t, ctx, pool).left; left > 0 {
		t.Fatalf("the row is not arranged: the holder's hold still has %s left on the database's clock: %s", left, state())
	}
	s.tries.clock.Set(lapse)
	if !s.tries.ended(t, "the standby's try at the lapse its read found") {
		t.Fatalf("the standby's try at the lapse its read found left it standing by, and no poll of its comes before the bound: %s", state())
	}
}

func readsFrom(reads []holdRead, at time.Time) string {
	described := make([]string, len(reads))
	for i, read := range reads {
		described[i] = fmt.Sprintf("went out %s", read.sent.Sub(at))
		if read.err != nil {
			described[i] += fmt.Sprintf(" and failed: %v", read.err)
		} else {
			described[i] += fmt.Sprintf(" and found %s left", read.left)
		}
	}
	return strings.Join(described, "; ")
}

type holdReads struct {
	duty.HoldPool

	mu         sync.Mutex
	reads      []holdRead
	execs      []leaseExec
	notesTakes bool
	fail       func(sent time.Time) bool
	left       time.Duration
}

type holdRead struct {
	sent time.Time
	left time.Duration
	err  error
}

type leaseExec struct {
	rows int64
	err  error
}

func (r *holdReads) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	sent := time.Now()
	r.mu.Lock()
	index := len(r.reads)
	r.reads = append(r.reads, holdRead{sent: sent})
	cut := r.fail != nil && r.fail(sent)
	left := r.left
	r.left = 0
	r.mu.Unlock()
	if cut {
		r.answer(index, 0, errCutOff)
		return cutOffRow{}
	}
	return notedHoldRead{row: r.HoldPool.QueryRow(ctx, sql, args...), reads: r, index: index, left: left}
}

func (r *holdReads) Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error) {
	tag, err := r.HoldPool.Exec(ctx, sql, arguments...)
	r.noteWrite(leaseExec{rows: tag.RowsAffected(), err: err})
	return tag, err
}

func (r *holdReads) noteWrite(write leaseExec) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.execs = append(r.execs, write)
}

func (r *holdReads) leasesNotingTakes(t *testing.T, pool *store.Pool) duty.HoldPool {
	t.Helper()
	r.mu.Lock()
	r.notesTakes = true
	r.mu.Unlock()
	return deliveryTestLeases(t, storetest.Traced(t, pool, notedTakes{r}, nil))
}

type notedTakes struct{ reads *holdReads }

type notedTakeKey struct{}

func (notedTakes) TraceQueryStart(ctx context.Context, _ *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, notedTakeKey{}, strings.HasPrefix(query.SQL, holdTake))
}

func (n notedTakes) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, answer pgx.TraceQueryEndData) {
	if ctx.Value(notedTakeKey{}) == true {
		n.reads.noteWrite(leaseExec{rows: answer.CommandTag.RowsAffected(), err: answer.Err})
	}
}

func (r *holdReads) failWhile(fail func(sent time.Time) bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fail = fail
}

func (r *holdReads) answerNext(left time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.left = left
}

func (r *holdReads) answer(index int, left time.Duration, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reads[index].left, r.reads[index].err = left, err
}

type notedHoldRead struct {
	row   pgx.Row
	reads *holdReads
	index int
	left  time.Duration
}

func (n notedHoldRead) Scan(dest ...any) error {
	err := n.row.Scan(dest...)
	var left time.Duration
	if micros, ok := dest[len(dest)-1].(*int64); ok && err == nil {
		if n.left != 0 {
			*micros = n.left.Microseconds()
		}
		left = time.Duration(*micros) * time.Microsecond
	}
	n.reads.answer(n.index, left, err)
	return err
}

func (r *holdReads) noted() []holdRead {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.reads)
}

// writes fails the test where the leases are not leasesNotingTakes's: a take runs on a connection
// that TryHold acquires, past Exec, so an answer without it would show no take that landed.
func (r *holdReads) writes(t *testing.T) []leaseExec {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.notesTakes {
		t.Fatal("the hold's writes are asked of leases that note no take of it (leasesNotingTakes)")
	}
	return slices.Clone(r.execs)
}

type holdRow struct {
	expires time.Time
	left    time.Duration
	lapse   time.Time
}

func (r holdRow) landed() time.Time { return r.lapse.Add(-intakeHoldTTL) }

func readHold(t *testing.T, ctx context.Context, pool *store.Pool) holdRow {
	t.Helper()
	var row holdRow
	var seconds float64
	sent := time.Now()
	if err := pool.QueryRow(ctx, `select expires_at, extract(epoch from expires_at - now())::float8 from duty_holds where name = $1`,
		intakeHold).Scan(&row.expires, &seconds); err != nil {
		t.Fatalf("read the holder's hold: %v", err)
	}
	row.left = time.Duration(seconds * float64(time.Second))
	row.lapse = sent.Add(time.Since(sent) / 2).Add(row.left)
	return row
}
