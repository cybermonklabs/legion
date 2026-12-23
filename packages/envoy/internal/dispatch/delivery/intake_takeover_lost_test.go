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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A holder that dies is replaced within the bound held_durable.go states, intakeHoldTTL plus one
// durableBindInterval, when the standby's take-over loses a JetStream reply with its connection.
// The standby's link runs through a relay that drops the take-over's read of the durable under the
// consumer lease, and the row then cuts that link (readHeld, bus.RequestOnConnectionWithoutWait).
//
// The bound is read on the standby's hold clock (heldDurable.holdClock), a fake only the row moves
// (holdTries), and not on the wall clock: on loaded CI runners the take-over's statements, and the
// reconnect the row's cut forces, take seconds the bound cannot give them. The holder's hold clock
// is a fake too, on which it renews nothing, so the row keeps the hold's row live as its renewals
// would (keepHoldRowLive), kills the holder -- its lease pool fails every statement and its NATS
// connection closes -- and lapses the row on the database's clock (killFakeClockHolder). The
// standby's next poll is the first of its tries to find the hold free, at the lapse on its clock;
// the lapse timer that tries there sooner is the cut-off and worst-phase rows' to check. From that
// try the standby must take the durable over within one durableBindInterval on its clock: by its
// next poll at the latest, with the waits its take-over made on that clock counted.
//
// The try whose read the relay dropped must end at the cut, its read failed as lost with its
// connection (bus.ErrRequestLostWithConnection), and not at a deadline of the read's own past it,
// which no span of the hold clock counts: the row fails on any other failure of that read. In a
// run with a -timeout, the standby's client waits for a JetStream answer until the test's give-up
// (bustest.Answered), so no wait of nats.go's own, ten seconds by default, can end the dropped read
// before the row cuts the link however late the row gets there; under -timeout 0 it keeps that
// wait. A take-over that sent the read again on the restored connection within the same try would
// take the durable over at that try, and the row lets it.
//
// The negative control is applied by go test -overlay to connWatch.bound in
// internal/bus/request_lost.go: a watch that never ends a request at the loss of its connection
// leaves the dropped read to wait for an answer until the test's give-up, which the row's wait for
// the try fails at.
func TestATakeOverThatLosesAReplyWithItsConnectionReplacesADeadHolderWithinTheStatedBound(t *testing.T) {
	t.Parallel()
	logs := captureIntakeLogs(t)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	publisher := intakeTestClient(t)

	holder, holderClock := startFakeClockHolder(t, pool, natsURL, publisher)
	held, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
	if err != nil {
		t.Fatalf("read the durable the holder bound: %v", err)
	}
	relay := testnats.StartUnansweredRelayOn(t, natsURL, "$JS.API.CONSUMER.INFO."+bus.Stream+"."+bus.DispatchDeliveryDurable)
	tries := newHoldTries()
	standby := startIntakeProcessWith(t, pool, relay.URL(), nil, tries.on, bustest.Answered(t)...)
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
		if len(failed) == 0 || !strings.Contains(failed[len(failed)-1], bus.ErrRequestLostWithConnection.Error()) {
			t.Fatalf("the standby's take-over whose read of the durable the relay dropped and the row cut did not fail as lost with its connection (%v); its failed reads: %q",
				bus.ErrRequestLostWithConnection, failed)
		}
		delivering = tries.next(t, "the standby's poll after the take-over that lost its read")
	}
	if !delivering {
		t.Fatalf("the standby's poll after the take-over that lost its read left it standing by: %s", consumerState(publisher))
	}
	took := tries.clock.Now().Sub(from)
	waitFor(t, func() bool {
		info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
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

func startFakeClockHolder(t *testing.T, pool *store.Pool, natsURL string, publisher *bus.Client) (*intakeProcess, *clocktest.Fake) {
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

// A holder that dies is replaced within the bound held_durable.go states at the worst phase there
// is: the standby's last poll before the lapse finds the hold live with worstPhaseLead left, and its
// next poll comes worstPhasePoll later, past the bound, so only its lapse timer, armed to the lapse
// that poll read, can take the durable over in time (heldDurable.run). The holder dies the instant
// after the renewal whose lapse that poll read, so its hold lasts the whole intakeHoldTTL from the
// death.
//
// The row places the phase on clocks it moves and on the hold's row, and on no span of the wall
// clock, and reads the bound on the standby's hold clock (heldDurable.holdClock): on loaded CI
// runners the take-over's statements take seconds the bound cannot give them. Both processes' hold
// clocks are fakes only the row moves (holdTries). The row kills the holder and lapses its hold's
// row on the database's clock (killFakeClockHolder), then moves the standby's clock to its next
// poll and answers that poll's read of the hold as one that reached Postgres worstPhaseLead before
// the lapse: the standby stands by and arms its lapse timer worstPhaseLead on. The holder died
// intakeHoldTTL before that lapse on the standby's clock. The row moves the clock to the lapse, and
// the standby's try there reads the lapsed row, takes the hold and takes the durable over. The row
// reads the bound on that clock as the try ends: intakeHoldTTL, and every wait the take-over made on
// that clock.
func TestADeadHolderIsReplacedWithinTheStatedBoundAtTheWorstPhase(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	publisher := intakeTestClient(t)

	holder, holderClock := startFakeClockHolder(t, pool, natsURL, publisher)
	held, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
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
		info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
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
		s.reads.DurableLeases = intake.leases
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
	DurableLeases

	mu    sync.Mutex
	reads []holdRead
	execs []leaseExec
	fail  func(sent time.Time) bool
	left  time.Duration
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
	return notedHoldRead{row: r.DurableLeases.QueryRow(ctx, sql, args...), reads: r, index: index, left: left}
}

func (r *holdReads) Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error) {
	tag, err := r.DurableLeases.Exec(ctx, sql, arguments...)
	r.mu.Lock()
	r.execs = append(r.execs, leaseExec{rows: tag.RowsAffected(), err: err})
	r.mu.Unlock()
	return tag, err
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

func (r *holdReads) noted() ([]holdRead, []leaseExec) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.reads), slices.Clone(r.execs)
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
