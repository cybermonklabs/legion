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

// lostReplyPoll is fine enough that what a row measures with it is not its own polling.
const lostReplyPoll = 5 * time.Millisecond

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
	// While the holder lives the standby stands by at the hold and reads nothing of the durable.
	// Once it holds the hold, its first read is the lookup outside the consumer lease, which the
	// relay passes, and its second the take-over's read under the lease, which the relay drops.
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

// lookupFailures is the error of each failed read of the durable a take-over logged, in order
// (heldDurable.takeOver).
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

// startFakeClockHolder runs a delivery intake on pool's database and natsURL's server whose hold
// clock is a fake only the row moves, waits until it has bound the durable and its first try has
// ended, and keeps its hold's row live as its renewals would (keepHoldRowLive): on its fake it
// renews nothing. It answers the holder and its hold clock.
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

// killFakeClockHolder kills holder, a startFakeClockHolder's, as the kernel's kill leaves a
// process: its lease pool fails every statement and its NATS connection closes, so the durable is
// no longer push-bound to it. Its hold is then lost at its loss deadline (loseHold), and its hold's
// row lapses on the database's clock (lapseHoldRow), as that clock passing intakeHoldTTL after its
// last renewal does.
func killFakeClockHolder(t *testing.T, pool *store.Pool, holder *intakeProcess, holdClock *clocktest.Fake) {
	t.Helper()
	holder.leases.cut.Store(true)
	holder.client.Close()
	loseHold(t, holdClock, holder.intake)
	lapseHoldRow(t, pool, holder.intake.holder)
}

// worstPhaseLead is how much of the dead holder's hold the worst-phase row's standby's last poll
// before the lapse finds left: the row answers that poll's read as one that reached Postgres that
// long before the lapse (holdReads.answerNext).
const worstPhaseLead = 10 * time.Millisecond

// worstPhasePoll is how often the worst-phase row's standby polls (heldDurable.bindEvery): three
// durableBindIntervals, so that a standby with no lapse timer tries again only past the bound,
// which the row fails. While the lapse timer works, this poll changes nothing the row measures:
// the timer's attempt at the lapse takes the durable over (heldDurable.run).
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
	lapse := standby.armedLapse(t, "the standby's poll after the holder died")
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

// lapseStandbyPoll is how often a lapse standby of the cut-off and replay rows polls
// (heldDurable.bindEvery): longer than intakeHoldTTL plus one durableBindInterval, so no poll comes
// between its start and the bound, and its one try in that span after its first is its lapse
// timer's.
const lapseStandbyPoll = 4 * intakeHoldTTL

// lapseStandby is a standby whose hold clock is a fake only the row moves (holdTries), which polls
// only as often as the row asks, notes its reads of the hold (holdReads), and notes its first fetch
// on that clock and on the wall clock, as its GitHub counts it (intakeProcess.fetching). A row reads
// a take-over's bound on that clock, which counts the waits the take-over makes on it and not the
// time Postgres, NATS and the machine take to answer.
type lapseStandby struct {
	*intakeProcess
	tries   *holdTries
	reads   *holdReads
	started time.Time
	fetched chan fetchedAt
}

// fetchedAt is a lapse standby's first fetch, on its hold clock and on the wall clock.
type fetchedAt struct{ hold, wall time.Time }

// startLapseStandby starts a lapse standby on pool's database and natsURL's server, polling every
// poll on its clock, and waits for its try as it starts, which must find the holder's hold live. It
// answers the standby and the lapse that try read, on the standby's clock, where the standby armed
// its lapse timer (armedLapse).
func startLapseStandby(t *testing.T, pool *store.Pool, natsURL string, poll time.Duration) (*lapseStandby, time.Time) {
	t.Helper()
	s := &lapseStandby{tries: newHoldTries(), reads: new(holdReads), started: time.Now(), fetched: make(chan fetchedAt, 1)}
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
	return s, s.armedLapse(t, "the standby's try as it started")
}

// armedLapse is the lapse the standby's try that just ended read, on the standby's clock, which
// stands where that read answered, and fails the row unless the read found the hold live and the
// standby armed its lapse timer there. what names the try.
func (s *lapseStandby) armedLapse(t *testing.T, what string) time.Time {
	t.Helper()
	noted, _ := s.reads.noted()
	if len(noted) == 0 || noted[len(noted)-1].err != nil || noted[len(noted)-1].left <= 0 {
		t.Fatalf("the row is not arranged: %s did not find the holder's hold live; the standby's reads of the hold since it started: %s", what, readsFrom(noted, s.started))
	}
	lapse := s.tries.clock.Now().Add(noted[len(noted)-1].left)
	if armed := s.tries.clock.Armed(); !slices.Contains(armed, lapse) {
		t.Fatalf("%s found the holder's hold live until %s on the standby's clock, and the standby armed no lapse timer there: armed %v", what, lapse, armed)
	}
	return lapse
}

// takeOverAtLapse waits for the holder's hold's row to lapse on the database's clock, moves the
// standby's clock to lapse, where its lapse timer is armed, and fails the row unless the try there
// took the durable over: no poll of the standby's comes before the bound. state describes the
// durable for a failure.
func (s *lapseStandby) takeOverAtLapse(t *testing.T, ctx context.Context, pool *store.Pool, lapse time.Time, state func() string) {
	t.Helper()
	waitFor(t, func() bool { return readHold(t, ctx, pool).left <= 0 }, func() string {
		return "the holder's hold did not lapse on the database's clock: " + state()
	})
	s.tries.clock.Set(lapse)
	if !s.tries.ended(t, "the standby's try at the lapse its read found") {
		t.Fatalf("the standby's try at the lapse its read found left it standing by, and no poll of its comes before the bound: %s", state())
	}
}

// readsFrom is each of reads as a failure reports it, from at: when it went out, and how long it
// found the hold had left, or its error.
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

// holdReads is a standby's lease pool that notes each of its reads of its durable's hold, the one
// statement it sends through QueryRow (duty.HoldToken), as a holdRead. A read that goes out while
// fail reports true fails as a cut-off process's read does (cutOffRow). The next read after
// answerNext answers the token Postgres read with the time left that answerNext names. It notes
// each statement it sends through Exec too, which while it holds no hold is its take (duty.TryHold).
type holdReads struct {
	DurableLeases

	mu    sync.Mutex
	reads []holdRead
	execs []leaseExec
	fail  func(sent time.Time) bool
	// left is what answerNext set for the next read to answer, zero when it set none.
	left time.Duration
}

// holdRead is one read of the hold as holdReads noted it: left is how long it found the hold had
// left, on the database's clock, or as answerNext set it; and answered is zero until its answer or
// its failure is noted (holdReads.answer).
type holdRead struct {
	sent, answered time.Time
	left           time.Duration
	err            error
}

// leaseExec is one statement a process sent through its lease pool's Exec, as that pool notes it
// (holdReads.Exec, heldRenewals.Exec).
type leaseExec struct {
	sent, forwarded, answered time.Time
	rows                      int64
	err                       error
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
	sent := time.Now()
	tag, err := r.DurableLeases.Exec(ctx, sql, arguments...)
	r.mu.Lock()
	r.execs = append(r.execs, leaseExec{sent: sent, forwarded: sent, answered: time.Now(), rows: tag.RowsAffected(), err: err})
	r.mu.Unlock()
	return tag, err
}

// failWhile makes every read that goes out while fail reports true for its send time fail.
func (r *holdReads) failWhile(fail func(sent time.Time) bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fail = fail
}

// answerNext has the next read the standby sends answer the token Postgres read with left of the
// hold left, whatever Postgres found: the answer of a read that reached Postgres left before the
// hold's lapse.
func (r *holdReads) answerNext(left time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.left = left
}

// answer notes the answer of the read at index.
func (r *holdReads) answer(index int, left time.Duration, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reads[index].answered, r.reads[index].left, r.reads[index].err = time.Now(), left, err
}

// notedHoldRead is the row one read of the hold answers, which notes that answer as it is
// scanned: duty.HoldToken scans the token and how long the hold has left, in microseconds. A left
// other than zero is what answerNext set, which the scan answers in place of what Postgres found.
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

// times is when the standby sent each read, in order.
func (r *holdReads) times() []time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	times := make([]time.Time, len(r.reads))
	for i, read := range r.reads {
		times[i] = read.sent
	}
	return times
}

// noted is every read noted so far and every statement sent through Exec, each in order.
func (r *holdReads) noted() ([]holdRead, []leaseExec) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.reads), slices.Clone(r.execs)
}

// awaitRead waits up to within for the first read the standby sent at or after from to be
// answered, and answers it. what names that read in the failure.
func (r *holdReads) awaitRead(t *testing.T, from time.Time, within time.Duration, what string) holdRead {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		reads, _ := r.noted()
		if i := slices.IndexFunc(reads, func(read holdRead) bool { return !read.sent.Before(from) }); i >= 0 && !reads[i].answered.IsZero() {
			return reads[i]
		}
		if time.Now().After(deadline) {
			t.Fatalf("the standby's %s was not answered within %s: its reads went out at %v", what, within, r.times())
		}
		time.Sleep(lostReplyPoll)
	}
}

// holdRow is the delivery durable's hold as one read of its row found it: the expiry the last
// renewal wrote, on the database's clock, how long the hold had left then, on the database's
// clock too, and that lapse on this process's clock, read as the time the hold had left from
// halfway through the read.
type holdRow struct {
	expires time.Time
	left    time.Duration
	lapse   time.Time
}

// landed is when the renewal that wrote the row landed, on this process's clock.
func (r holdRow) landed() time.Time { return r.lapse.Add(-intakeHoldTTL) }

// readHold reads the delivery durable's hold's row, and fails the test when there is none.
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

// awaitRenewal reads the hold's row every every until a renewal later than previous's has landed,
// and answers the row it wrote.
func awaitRenewal(t *testing.T, ctx context.Context, pool *store.Pool, previous holdRow, every time.Duration) holdRow {
	t.Helper()
	deadline := time.Now().Add(2 * intakeHoldRenew)
	for {
		row := readHold(t, ctx, pool)
		if row.expires.After(previous.expires) {
			return row
		}
		if time.Now().After(deadline) {
			t.Fatalf("the holder's hold was not renewed within %s", 2*intakeHoldRenew)
		}
		time.Sleep(every)
	}
}
