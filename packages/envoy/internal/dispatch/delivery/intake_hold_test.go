package delivery

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

var errCutOff = errors.New("the process is cut off from the database")

type cuttableLeases struct {
	pool         DurableLeases
	cut          atomic.Bool
	afterRenewal atomic.Pointer[func()]
}

func (l *cuttableLeases) Acquire(ctx context.Context) (*pgxpool.Conn, error) {
	if l.cut.Load() {
		return nil, errCutOff
	}
	return l.pool.Acquire(ctx)
}

func (l *cuttableLeases) AcquireForHold(ctx context.Context) (duty.HoldConn, error) {
	if l.cut.Load() {
		return nil, errCutOff
	}
	return l.pool.AcquireForHold(ctx)
}

func (l *cuttableLeases) Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error) {
	if l.cut.Load() {
		return pgconn.CommandTag{}, errCutOff
	}
	tag, err := l.pool.Exec(ctx, sql, arguments...)
	if l.afterRenewal.Load() != nil && err == nil && tag.RowsAffected() > 0 && strings.HasPrefix(sql, holdRenewal) {
		if then := l.afterRenewal.Swap(nil); then != nil {
			(*then)()
		}
	}
	return tag, err
}

func (l *cuttableLeases) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if l.cut.Load() {
		return cutOffRow{}
	}
	return l.pool.QueryRow(ctx, sql, args...)
}

func (l *cuttableLeases) afterNextRenewal(then func()) { l.afterRenewal.Store(&then) }

const holdRenewal = "update duty_holds set expires_at = now() + "

const holdTake = "with previous as (select held.holder, held.expires_at from duty_holds "

const holdRowDay = 24 * time.Hour

type dayLongHoldStatements struct{}

func (dayLongHoldStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	switch {
	case strings.HasPrefix(query.SQL, holdTake):
		query.Args[3] = holdRowDay.Seconds()
	case strings.HasPrefix(query.SQL, holdRenewal):
		query.Args[2] = holdRowDay.Seconds()
	}
	return ctx
}

func (dayLongHoldStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func dayLongLeases(t *testing.T, pool *store.Pool) DurableLeases {
	t.Helper()
	return deliveryTestLeases(t, storetest.Traced(t, pool, dayLongHoldStatements{}, nil))
}

func TestDayLongLeasesGiveTheRowOfATakeAndOfARenewalADay(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	holdClock, holder := fakeIntakeClock(), uuid.New()
	start := holdClock.Now()
	hold, err := duty.TryHold(ctx, dayLongLeases(t, pool), intakeHold, holder, duty.HoldOptions{
		TTL: intakeHoldTTL, Renew: intakeHoldRenew, Margin: intakeHoldMargin, Clock: holdClock,
	})
	if err != nil || hold == nil {
		t.Fatalf("take the hold = %v, %v; want it", hold, err)
	}
	t.Cleanup(func() { _ = hold.Release(context.Background()) })
	if left := readHold(t, ctx, pool).left; left < holdRowDay/2 {
		t.Fatalf("the take left the row %s, want about %s", left, holdRowDay)
	}

	setHoldRowLeft(t, pool, holder, time.Hour)
	renewal := start.Add(intakeHoldRenew)
	holdClock.AwaitArmedAt(t, "the hold's first renewal", renewal)
	holdClock.Set(renewal)
	holdClock.AwaitArmedAt(t, "the loss deadline that the renewal moved", renewal.Add(intakeHoldTTL-intakeHoldMargin))
	if left := readHold(t, ctx, pool).left; left < holdRowDay/2 {
		t.Fatalf("the renewal left the row %s, want about %s", left, holdRowDay)
	}
}

type cutOffRow struct{}

func (cutOffRow) Scan(...any) error { return errCutOff }

type natsCut struct {
	listener net.Listener
	target   string
	latency  time.Duration
	ended    <-chan struct{}

	mu    sync.Mutex
	cut   bool
	conns []net.Conn
	gate  chan struct{}
}

func startNATSCut(t *testing.T, natsURL string, latency time.Duration) (*natsCut, string) {
	t.Helper()
	parsed, err := url.Parse(natsURL)
	if err != nil {
		t.Fatalf("parse the NATS URL: %v", err)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the NATS relay: %v", err)
	}
	relay := &natsCut{listener: listener, target: parsed.Host, latency: latency, ended: t.Context().Done()}
	t.Cleanup(func() {
		_ = listener.Close()
		relay.Cut()
	})
	go relay.serve()
	parsed.Host = listener.Addr().String()
	return relay, parsed.String()
}

func (r *natsCut) serve() {
	for {
		client, err := r.listener.Accept()
		if err != nil {
			return
		}
		r.mu.Lock()
		if r.cut {
			r.mu.Unlock()
			_ = client.Close()
			continue
		}
		server, err := net.Dial("tcp", r.target)
		if err != nil {
			r.mu.Unlock()
			_ = client.Close()
			continue
		}
		r.conns = append(r.conns, client, server)
		r.mu.Unlock()
		go func() { r.toServer(server, client); _ = server.Close() }()
		go func() { _, _ = io.Copy(client, server); _ = client.Close() }()
	}
}

func (r *natsCut) toServer(server, client net.Conn) {
	buffer := make([]byte, 32*1024)
	for {
		n, err := client.Read(buffer)
		if n > 0 {
			r.mu.Lock()
			gate := r.gate
			r.mu.Unlock()
			if gate != nil {
				<-gate
			}
			if r.latency > 0 {
				select {
				case <-time.After(r.latency):
				case <-r.ended:
					return
				}
			}
			if _, err := server.Write(buffer[:n]); err != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func (r *natsCut) Hold() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.gate == nil {
		r.gate = make(chan struct{})
	}
}

func (r *natsCut) Release() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.gate != nil {
		close(r.gate)
		r.gate = nil
	}
}

func (r *natsCut) Cut() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cut = true
	for _, conn := range r.conns {
		_ = conn.Close()
	}
	r.conns = nil
	if r.gate != nil {
		close(r.gate)
		r.gate = nil
	}
}

func (r *natsCut) Restore() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cut = false
}

type intakeProcess struct {
	client   *envoybustest.Client
	intake   *Intake
	leases   *cuttableLeases
	stop     func()
	release  func()
	fetching atomic.Pointer[func(number int)]

	mu      sync.Mutex
	fetched map[int]int
}

func (p *intakeProcess) fetches(number int) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.fetched[number]
}

func (p *intakeProcess) keyedRunnerStopped() bool { return keyedRunnerStopped(p.intake) }

func subscribedDelivery(intake *Intake) *intakeDelivery {
	intake.mu.Lock()
	defer intake.mu.Unlock()
	return intake.delivering
}

func keyedRunnerStopped(intake *Intake) bool {
	delivering := subscribedDelivery(intake)
	if delivering == nil {
		return false
	}
	delivering.keys.mu.Lock()
	defer delivering.keys.mu.Unlock()
	return delivering.keys.drains.Stopped()
}

func keyedRunnerIdle(intake *Intake) bool {
	delivering := subscribedDelivery(intake)
	return delivering != nil && keysIdle(delivering)
}

func (p *intakeProcess) heldListReleased() bool { return heldListReleased(p.intake) }

func heldListReleased(intake *Intake) bool {
	delivering := subscribedDelivery(intake)
	if delivering == nil {
		return false
	}
	delivering.mu.Lock()
	defer delivering.mu.Unlock()
	return delivering.released
}

func (p *intakeProcess) holdLapsed() bool {
	delivering := subscribedDelivery(p.intake)
	return delivering != nil && !delivering.holdCovers()
}

func (p *intakeProcess) holdDeadline() time.Time {
	delivering := subscribedDelivery(p.intake)
	if delivering == nil || delivering.hold == nil {
		return time.Time{}
	}
	return delivering.hold.Deadline()
}

func startIntakeProcess(t *testing.T, pool *store.Pool, natsURL string, block func(number int) bool, options ...envoybustest.ConnectOption) *intakeProcess {
	t.Helper()
	return startIntakeProcessWith(t, pool, natsURL, block, nil, options...)
}

func startIntakeProcessWith(t *testing.T, pool *store.Pool, natsURL string, block func(number int) bool, before func(*Intake), options ...envoybustest.ConnectOption) *intakeProcess {
	t.Helper()
	return startIntakeProcessOn(t, pool, natsURL, block, before, false, options...)
}

func startIntakeProcessWithDayLongRows(t *testing.T, pool *store.Pool, natsURL string, block func(number int) bool, before func(*Intake), options ...envoybustest.ConnectOption) *intakeProcess {
	t.Helper()
	return startIntakeProcessOn(t, pool, natsURL, block, before, true, options...)
}

func startIntakeProcessOn(t *testing.T, pool *store.Pool, natsURL string, block func(number int) bool, before func(*Intake), dayLong bool, options ...envoybustest.ConnectOption) *intakeProcess {
	t.Helper()
	second := storetest.SecondProcess(t, &store.Store{Pool: pool})
	leases := deliveryTestLeases
	if dayLong {
		leases = dayLongLeases
	}
	client, err := envoybustest.Connect([]string{natsURL}, append([]envoybustest.ConnectOption{envoybustest.WithName(intakeConnectionName)}, options...)...)
	if err != nil {
		t.Fatalf("connect the process's intake: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	process := &intakeProcess{client: client, leases: &cuttableLeases{pool: leases(t, second.Pool)}, fetched: map[int]int{}}

	held := make(chan struct{})
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/{owner}/{repo}/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
		number, err := strconv.Atoi(r.PathValue("number"))
		if err != nil {
			t.Errorf("parse pull request number %q: %v", r.PathValue("number"), err)
		}
		process.mu.Lock()
		process.fetched[number]++
		if fetching := process.fetching.Load(); fetching != nil {
			(*fetching)(number)
		}
		process.mu.Unlock()
		if block != nil && block(number) {
			select {
			case <-held:
			case <-r.Context().Done():
			}
		}
		w.WriteHeader(http.StatusNotFound)
	})
	github := fake.newHoldingClient()
	process.release = sync.OnceFunc(func() { close(held) })
	t.Cleanup(process.release)

	intake := newIntake(tuningFor(t), client, second.Pool, process.leases, github, events.NewBroker(), loadedSettingsCache(t, t.Context(), second.Pool), NewAttributor())
	process.intake = intake
	if before != nil {
		before(intake)
	}
	process.stop = runIntake(t, intake)
	return process
}

type holdTries struct {
	clock    *clocktest.Fake
	renewals *renewalTicks
	events   testwait.Stream[holdTryEvent]
	reports  atomic.Uint64

	mu    sync.Mutex
	hold  *duty.Hold
	taken int
}

type holdTryEvent struct {
	number      uint64
	delivering  bool
	retryWait   time.Duration
	retryFrom   time.Time
	armedBefore []time.Time
}

func newHoldTries() *holdTries {
	c := fakeIntakeClock()
	return &holdTries{clock: c, renewals: &renewalTicks{Fake: c}}
}

func (h *holdTries) on(intake *Intake) {
	intake.holdClock = h.renewals
	report := func(event holdTryEvent) {
		event.number = h.reports.Add(1)
		h.events.Add(event)
	}
	onOwnTries(intake, func() {
		h.noteHold(intake.hold)
		report(holdTryEvent{delivering: intakeDelivers(intake)})
	})
	own := &intake.heldDurable
	hearRetries(intake.tuning, func(d *heldDurable, wait time.Duration) {
		if d == own {
			h.noteHold(d.hold)
			report(holdTryEvent{retryWait: wait, retryFrom: h.clock.Now(), armedBefore: h.clock.Armed()})
		}
	})
}

func (h *holdTries) noteHold(hold *duty.Hold) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if hold != nil && hold != h.hold {
		h.taken++
	}
	h.hold = hold
}

func (h *holdTries) renewalParked() (string, bool) {
	h.mu.Lock()
	hold, taken := h.hold, h.taken
	h.mu.Unlock()
	loops, live, earliest := h.renewals.activeState()
	now := h.clock.Now()
	switch {
	case loops < taken:
		return fmt.Sprintf("%d of the %d holds the intake took have not armed their renewal loop's first tick (duty.Hold.renew), with the hold clock at %s",
			taken-loops, taken, now), false
	case hold == nil || closedChannel(hold.Lost()):
		return "the intake holds no live hold", true
	case live == 0:
		return fmt.Sprintf("the live hold's renewal loop stopped its ticker, with the hold clock at %s (duty.Hold.renew)", now), false
	case !earliest.After(now):
		return fmt.Sprintf("the live hold's renewal loop armed its ticker for %s, with the hold clock at %s: a renewal is due, or on its way to the database or back (duty.Hold.renew)",
			earliest, now), false
	}
	return fmt.Sprintf("the live hold's renewal loop armed its ticker for %s, past the hold clock at %s", earliest, now), true
}

func (h *holdTries) awaitRenewalParked(t *testing.T, what string) {
	t.Helper()
	testwait.Until(t, what+": the hold's renewal loop to wait on its next tick before the hold clock moves", h.renewalParked)
}

func onOwnTries(intake *Intake, tried func()) {
	own := &intake.heldDurable
	hearAttempts(intake.tuning, func(d *heldDurable) {
		if d == own {
			tried()
		}
	})
}

func firstTryEnded(intake *Intake) <-chan struct{} {
	ended := make(chan struct{})
	onOwnTries(intake, sync.OnceFunc(func() { close(ended) }))
	return ended
}

func (h *holdTries) ended(t *testing.T, what string) bool {
	t.Helper()
	ended := testwait.Next(t, what, &h.events, func(event holdTryEvent) bool {
		if event.retryWait == 0 {
			return true
		}
		h.passRetry(t, what+": the take-over step's retry", event)
		return false
	})
	return ended.delivering
}

func (h *holdTries) passRetry(t *testing.T, what string, event holdTryEvent) {
	t.Helper()
	earliest := event.retryFrom.Add(event.retryWait)
	latest := h.clock.Now().Add(event.retryWait)
	testwait.Until(t, what, func() (string, bool) {
		if h.reports.Load() != event.number {
			return "a later try's event was reported", true
		}
		if reading, parked := h.renewalParked(); !parked {
			return reading, false
		}
		pending, moved := h.clock.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			before := event.armedBefore
			for _, at := range armed {
				if at.Before(earliest) {
					continue
				}
				if at.After(latest) {
					break
				}
				for len(before) != 0 && before[0].Before(at) {
					before = before[1:]
				}
				if len(before) == 0 || !before[0].Equal(at) {
					return now.Add(event.retryWait), true
				}
				before = before[1:]
			}
			return time.Time{}, false
		})
		return fmt.Sprintf("the retry's wait is not armed among %v", pending), moved
	})
}

func (h *holdTries) first(t *testing.T, what string) bool {
	t.Helper()
	return h.ended(t, what)
}

func (h *holdTries) next(t *testing.T, what string) bool {
	t.Helper()
	h.awaitRenewalParked(t, what)
	h.clock.Advance(durableBindInterval)
	return h.ended(t, what)
}

func (h *holdTries) untilDelivering(t *testing.T, what string) {
	t.Helper()
	tries := 0
	testwait.Until(t, what, func() (string, bool) {
		tries++
		delivers := h.next(t, fmt.Sprintf("%s: try %d", what, tries))
		return fmt.Sprintf("%d tries left the intake standing by", tries), delivers
	})
}

func (h *holdTries) standBy(t *testing.T, what string, n int) {
	t.Helper()
	if h.first(t, what+": the try at its start") {
		t.Fatalf("%s: the intake took the durable over at its try as it started", what)
	}
	for try := 1; try <= n; try++ {
		if h.next(t, fmt.Sprintf("%s: try %d after its start", what, try)) {
			t.Fatalf("%s: the intake took the durable over at its try %d after its start", what, try)
		}
	}
}

func intakeDelivers(intake *Intake) bool {
	delivering := subscribedDelivery(intake)
	return delivering != nil && !delivering.stopping.Load()
}

func moveTicks(t *testing.T, c *clocktest.Fake, every time.Duration, done func() bool, failure func() string) {
	t.Helper()
	waitFor(t, func() bool {
		if done() {
			return true
		}
		c.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			next := now.Add(every)
			return next, slices.ContainsFunc(armed, next.Equal)
		})
		return false
	}, failure)
}

func fakeCallClock(t *testing.T) *clocktest.Fake {
	t.Helper()
	tuning := tuningFor(t)
	c := fakeIntakeClock()
	tuning.callClock = c
	tuning.callWait.Store(int64(envoybustest.ConnLockWait))
	return c
}

func passNextWait(c *clocktest.Fake, callWait time.Duration) {
	if callWait == math.MaxInt64 {
		return
	}
	c.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
		if len(armed) == 0 || armed[0].After(now.Add(callWait)) {
			return time.Time{}, false
		}
		return armed[0], true
	})
}

func passCallWait(t *testing.T, c *clocktest.Fake, callWait time.Duration, what string) {
	t.Helper()
	at := c.Now().Add(callWait)
	c.AwaitArmedAt(t, what+" to arm its wait for NATS on the clock of the intake's calls (callNATS)", at)
	c.Set(at)
}

func loseHold(t *testing.T, holdClock *clocktest.Fake, intake *Intake) time.Time {
	t.Helper()
	delivering := subscribedDelivery(intake)
	if delivering == nil || delivering.hold == nil {
		t.Fatal("control: the holder delivers under no hold")
	}
	deadline := delivering.hold.Deadline()
	holdClock.AwaitArmedAt(t, "the holder's loss deadline, armed as its hold was taken or last renewed", deadline)
	holdClock.Set(deadline)
	if !closedChannel(delivering.hold.Lost()) {
		t.Fatalf("control: the holder's hold was not lost with its clock at the loss deadline %s", deadline)
	}
	return deadline
}

func passLossMargin(t *testing.T, holdClock *clocktest.Fake, intake *Intake, deadline time.Time) {
	t.Helper()
	waitFor(t, func() bool { return keyedRunnerStopped(intake) }, func() string {
		return "the holder never began to stop delivering at its lost hold"
	})
	end := deadline.Add(intakeHoldMargin)
	holdClock.AwaitArmedAt(t, "the budget the lost hold's stop gives the handlers still running (stopDeliveringWithin)", end)
	holdClock.Set(end)
}

func lapseHoldRow(t *testing.T, pool *store.Pool, holder uuid.UUID) {
	t.Helper()
	tag, err := pool.Exec(t.Context(), `update duty_holds set expires_at = now() where name = $1 and holder = $2`,
		intakeHoldName(consumernames.DispatchDeliveryDurable), holder)
	if err != nil {
		t.Fatalf("lapse the holder's hold row on the database's clock: %v", err)
	}
	if tag.RowsAffected() != 1 {
		t.Fatalf("control: the delivery durable's hold row does not name the holder %s, so the row has no hold of its to lapse", holder)
	}
}

func keepHoldRowLive(t *testing.T, pool *store.Pool, holder uuid.UUID) {
	t.Helper()
	tag, err := pool.Exec(t.Context(), `update duty_holds set expires_at = now() + interval '1 day' where name = $1 and holder = $2`,
		intakeHoldName(consumernames.DispatchDeliveryDurable), holder)
	if err != nil {
		t.Fatalf("keep the holder's hold row live on the database's clock as its renewals would: %v", err)
	}
	if tag.RowsAffected() != 1 {
		t.Fatalf("control: the delivery durable's hold row does not name the holder %s, so the row has no hold of its to keep live", holder)
	}
}

func publishMergedPullRequest(t *testing.T, publisher *envoybustest.Client, number int) uint64 {
	t.Helper()
	return publishPullRequestEnvelope(t, publisher, "acme", "widgets", number, map[string]string{
		"kind": "pr", "action": "closed", "merged": "true", "repo": "acme/widgets",
		"number": strconv.Itoa(number), "author": "octocat",
	})
}

func consumerState(publisher *envoybustest.Client) string {
	info, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
	if err != nil {
		return err.Error()
	}
	return fmt.Sprintf("push_bound=%t deliver_subject=%s delivered=%d ack_floor=%d ack_pending=%d pending=%d redelivered=%d",
		info.PushBound, info.Config.DeliverSubject, info.Delivered.Stream, info.AckFloor.Stream, info.NumAckPending, info.NumPending, info.NumRedelivered)
}

func awaitAckPending(t *testing.T, publisher *envoybustest.Client, want int) {
	t.Helper()
	waitFor(t, func() bool {
		info, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		return err == nil && info.NumAckPending == want
	}, func() string {
		return fmt.Sprintf("the durable does not have %d messages outstanding: %s", want, consumerState(publisher))
	})
}

func awaitEverythingAcknowledged(t *testing.T, publisher *envoybustest.Client) {
	t.Helper()
	last := streamLastSeq(t, publisher)
	waitFor(t, func() bool {
		info, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		return err == nil && info.AckFloor.Stream >= last && info.NumAckPending == 0 && info.NumPending == 0 && info.AckFloor.Consumer == info.Delivered.Consumer
	}, func() string {
		return fmt.Sprintf("the durable has not acknowledged through stream sequence %d, or still has messages to hand out or to be acknowledged: %s", last, consumerState(publisher))
	})
}

func awaitAckFloor(t *testing.T, client *envoybustest.Client, seq uint64, what string) {
	t.Helper()
	waitFor(t, func() bool {
		info, err := client.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		return err == nil && info.AckFloor.Stream >= seq
	}, func() string {
		return fmt.Sprintf("the old durable has not applied %s at stream sequence %d: %s", what, seq, consumerState(client))
	})
}

func stopHolderPastItsHandler(t *testing.T, holder *intakeProcess, publisher *envoybustest.Client, first uint64) {
	t.Helper()
	holderStopped := make(chan struct{})
	go func() {
		defer close(holderStopped)
		holder.stop()
	}()
	waitFor(t, holder.keyedRunnerStopped, func() string {
		return "the stopping holder has not stopped its keyed runner: " + consumerState(publisher)
	})
	holder.release()
	testwait.Receive(t, "the holder's stop to return once its handler finished", holderStopped)
	waitFor(t, func() bool {
		info, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		return err == nil && !info.PushBound && info.AckFloor.Stream >= first
	}, func() string {
		return fmt.Sprintf("the stopped holder's durable did not become unbound with an ack floor at or past stream sequence %d: %s",
			first, consumerState(publisher))
	})
}

func TestAGracefulStopHandsTheBufferedMessagesToTheStandby(t *testing.T) {
	t.Parallel()
	ackWaitPastTheRun(t)
	tuningFor(t).maxAckPending = 5
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	publisher := intakeTestClient(t)

	const inFlight = 100
	const queued = 4
	var holderTried <-chan struct{}
	holder := startIntakeProcessWith(t, pool, natsURL, func(number int) bool { return number == inFlight }, func(intake *Intake) {
		intake.clock = fakeIntakeClock()
		holderTried = firstTryEnded(intake)
	})
	awaitBoundDurable(t, publisher)
	testwait.Receive(t, "the holder's first try for the hold to end", holderTried)
	tries := newHoldTries()
	standby := startIntakeProcessWith(t, pool, natsURL, nil, tries.on)
	tries.standBy(t, "the standby, while the holder held the durable", 0)

	first := publishMergedPullRequest(t, publisher, inFlight)
	waitFor(t, func() bool { return holder.fetches(inFlight) == 1 }, func() string {
		return "the holder never started on the first message: " + consumerState(publisher)
	})
	for range queued {
		publishMergedPullRequest(t, publisher, inFlight)
	}
	awaitAckPending(t, publisher, 1+queued)

	stopped := testwait.Now()
	stopHolderPastItsHandler(t, holder, publisher, first)
	if !tries.next(t, "the standby's first try after the holder's stop released its hold") {
		t.Fatalf("the standby's first try after the holder's stop released its hold did not take the durable over: %s", consumerState(publisher))
	}
	waitFor(t, func() bool { return standby.fetches(inFlight) == queued }, func() string {
		return fmt.Sprintf("the standby has not handled the stopped holder's %d queued messages of pull request %d: standby %d, holder %d; %s",
			queued, inFlight, standby.fetches(inFlight), holder.fetches(inFlight), consumerState(publisher))
	})
	t.Logf("the standby handled the queued messages %s after the holder's stop", testwait.Now().Sub(stopped))
	if got := holder.fetches(inFlight); got != 1 {
		t.Errorf("the stopping holder fetched pull request %d %d times; want the one its handler held, the rest handed back", inFlight, got)
	}
	awaitEverythingAcknowledged(t, publisher)
	if got := standby.fetches(inFlight); got != queued {
		t.Errorf("with nothing left with the durable, the standby fetched pull request %d %d times; want the %d queued messages and no more: standby %d, holder %d; %s",
			inFlight, got, queued, got, holder.fetches(inFlight), consumerState(publisher))
	}
	if got := holder.fetches(inFlight); got != 1 {
		t.Errorf("with nothing left with the durable, the stopping holder fetched pull request %d %d times; want the one its handler held and no more: standby %d, holder %d; %s",
			inFlight, got, standby.fetches(inFlight), got, consumerState(publisher))
	}
}

const withheldHandBack = "dispatch delivery: the hold no longer covers this delivery, so the message is left with the durable for the next holder's take-over"

func TestAStopPastTheHoldsLapsePublishesNoHandBackAndTheStandbyHandlesEachMessageOnce(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	publisher := intakeTestClient(t)
	answers := durableAnswers(t, publisher)
	ackWaitPastTheRun(t)

	const inFlight = 300
	queued := tuningFor(t).maxAckPending - 1
	holdClock := fakeIntakeClock()
	var holderTried <-chan struct{}
	holder := startIntakeProcessWith(t, pool, natsURL, func(number int) bool { return number == inFlight }, func(intake *Intake) {
		intake.holdClock = holdClock
		holderTried = firstTryEnded(intake)
	})
	awaitBoundDurable(t, publisher)
	testwait.Receive(t, "the holder's first try for the hold to end", holderTried)
	keepHoldRowLive(t, pool, holder.intake.holder)
	tries := newHoldTries()
	standby := startIntakeProcessWith(t, pool, natsURL, nil, tries.on)
	tries.standBy(t, "the standby, while the holder held the durable", 0)

	publishMergedPullRequest(t, publisher, inFlight)
	waitFor(t, func() bool { return holder.fetches(inFlight) == 1 }, func() string {
		return "the holder never started on the first message: " + consumerState(publisher)
	})
	for range queued {
		publishMergedPullRequest(t, publisher, inFlight)
	}
	awaitAckPending(t, publisher, 1+queued)

	holder.leases.cut.Store(true)
	deadline := loseHold(t, holdClock, holder.intake)
	passLossMargin(t, holdClock, holder.intake, deadline)
	waitFor(t, holder.heldListReleased, func() string {
		return "the holder's stop never released the messages it held: " + consumerState(publisher)
	})

	lapseHoldRow(t, pool, holder.intake.holder)
	awaitDurableTakenOver(t, holder.intake, standby.intake, publisher, tries)
	waitFor(t, func() bool { return standby.fetches(inFlight) == 1+queued }, func() string {
		return fmt.Sprintf("the standby handled %d of the lapsed holder's %d messages: holder %d; %s",
			standby.fetches(inFlight), 1+queued, holder.fetches(inFlight), consumerState(publisher))
	})
	awaitEverythingAcknowledged(t, publisher)

	published := answersOnceAcknowledged(t, answers, 1+queued)
	var handedBack []string
	for _, answer := range published {
		if strings.HasPrefix(answer, "-NAK") {
			handedBack = append(handedBack, answer)
		}
	}
	if len(handedBack) > 0 {
		t.Errorf("hand-backs published to the delivery durable = %q, want none: the holder's hold had lapsed before its stop answered, so each of them lands on the durable the standby's take-over recreated",
			handedBack)
	}
	if got := standby.fetches(inFlight); got != 1+queued {
		t.Errorf("with nothing left with the durable, the standby fetched pull request %d %d times; want the lapsed holder's %d messages, each once: holder %d; %s",
			inFlight, got, 1+queued, holder.fetches(inFlight), consumerState(publisher))
	}
	if got := holder.fetches(inFlight); got != 1 {
		t.Errorf("the holder fetched pull request %d %d times; want the one its given-up handler held: %s", inFlight, got, consumerState(publisher))
	}
}

func TestAMessagePushedToADrainingHolderPastItsHoldsLapseIsLeftToTheStandby(t *testing.T) {
	t.Parallel()
	records := captureIntakeLogs(t)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	publisher := intakeTestClient(t)
	answers := durableAnswers(t, publisher)
	ackWaitPastTheRun(t)

	const lateNumber = 310
	relay, holderURL := startNATSCut(t, natsURL, 0)
	holdClock := fakeIntakeClock()
	var holderTried <-chan struct{}
	holder := startIntakeProcessWith(t, pool, holderURL, nil, func(intake *Intake) {
		intake.clock, intake.holdClock = fakeIntakeClock(), holdClock
		holderTried = firstTryEnded(intake)
	})
	awaitBoundDurable(t, publisher)
	testwait.Receive(t, "the holder's first try for the hold to end", holderTried)
	keepHoldRowLive(t, pool, holder.intake.holder)
	tries := newHoldTries()
	standby := startIntakeProcessWith(t, pool, natsURL, nil, tries.on)
	tries.standBy(t, "the standby, while the holder held the durable", 0)

	holder.leases.cut.Store(true)
	relay.Hold()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		holder.stop()
	}()
	waitFor(t, holder.heldListReleased, func() string {
		return "the holder's stop never released its held list: " + consumerState(publisher)
	})
	loseHold(t, holdClock, holder.intake)
	if !holder.holdLapsed() {
		t.Fatalf("control: the holder's hold still covers its delivery with its clock at the loss deadline %s", holder.holdDeadline())
	}
	publishMergedPullRequest(t, publisher, lateNumber)

	lateSubject := contracts.GithubResourceSubject("acme", "widgets", "pr", strconv.Itoa(lateNumber))
	withheldFor := func() int {
		withheld := 0
		for _, record := range records() {
			if record["msg"] == withheldHandBack && record["subject"] == lateSubject {
				withheld++
			}
		}
		return withheld
	}
	waitFor(t, func() bool {
		if subscribedDelivery(holder.intake).handedBack() {
			return true
		}
		for _, record := range records() {
			if record["subject"] == lateSubject {
				return true
			}
		}
		return false
	}, func() string {
		return fmt.Sprintf("the lapsed holder's draining subscription has not answered pull request %d: %s", lateNumber, consumerState(publisher))
	})
	relay.Release()
	testwait.Receive(t, "the holder's stop to return once its link moved", stopped)
	lapseHoldRow(t, pool, holder.intake.holder)
	tries.untilDelivering(t, "the standby to take the durable over once the stopped holder's hold row lapsed")
	waitFor(t, func() bool { return standby.fetches(lateNumber) == 1 }, func() string {
		return fmt.Sprintf("the standby handled the message published to the stopped holder %d times, want it once: holder %d; %s",
			standby.fetches(lateNumber), holder.fetches(lateNumber), consumerState(publisher))
	})

	if err := holder.client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("wait for what the stopped holder's client sent to reach the server: %v", err)
	}
	awaitEverythingAcknowledged(t, publisher)

	withheld := withheldFor()
	if withheld == 0 {
		t.Errorf("the lapsed holder withheld no hand-back for pull request %d, so that message never reached the callback of the subscription its stop was draining and the row measured nothing of that branch: %s",
			lateNumber, consumerState(publisher))
	}
	t.Logf("the lapsed holder withheld %d hand-back(s) for pull request %d", withheld, lateNumber)

	published := answersOnceAcknowledged(t, answers, 1)
	var handedBack []string
	for _, answer := range published {
		if strings.HasPrefix(answer, "-NAK") {
			handedBack = append(handedBack, answer)
		}
	}
	if len(handedBack) > 0 {
		t.Errorf("hand-backs published to the delivery durable = %q, want none: the holder's hold had lapsed before its callback was handed that message, so the hand-back lands on the durable the standby's take-over recreated",
			handedBack)
	}
	if got := holder.fetches(lateNumber); got != 0 {
		t.Errorf("the lapsed holder fetched pull request %d %d times; want none: its callback was handed that message after its stop had released the messages it held, and it may no longer act on the durable's messages: %s",
			lateNumber, got, consumerState(publisher))
	}
	if got := standby.fetches(lateNumber); got != 1 {
		t.Errorf("the standby fetched pull request %d %d times; want it once, from the durable its take-over recreated: holder %d; %s",
			lateNumber, got, holder.fetches(lateNumber), consumerState(publisher))
	}
}

// If this test fails because it is brittle, delete it.
func TestAnAbandonedHoldersMessagesReachTheStandbyWithinTheHoldsLapse(t *testing.T) {
	t.Parallel()
	logs := captureIntakeLogs(t)
	ackWaitPastTheRun(t)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	publisher := intakeTestClient(t)

	holdClock := fakeIntakeClock()
	take := holdClock.Now()
	var holderTried <-chan struct{}
	holder := startIntakeProcessWith(t, pool, natsURL, func(int) bool { return true }, func(intake *Intake) {
		intake.holdClock = holdClock
		holderTried = firstTryEnded(intake)
	})
	t.Cleanup(holder.release)
	awaitBoundDurable(t, publisher)
	testwait.Receive(t, "the holder's first try for the hold to end", holderTried)
	if got, want := holder.holdDeadline(), take.Add(intakeHoldTTL-intakeHoldMargin); !got.Equal(want) {
		t.Fatalf("the holder's hold has its loss deadline at %s, want %s: the take's moment plus intakeHoldTTL (%s) less intakeHoldMargin (%s)",
			got, want, intakeHoldTTL, intakeHoldMargin)
	}
	holdName := intakeHoldName(consumernames.DispatchDeliveryDurable)
	var withinTTL bool
	if err := pool.QueryRow(ctx, `select expires_at <= now() + make_interval(secs => $2) from duty_holds where name = $1 and holder = $3`,
		holdName, intakeHoldTTL.Seconds(), holder.intake.holder).Scan(&withinTTL); err != nil {
		t.Fatalf("read the lapse the holder's take stored: %v", err)
	}
	if !withinTTL {
		t.Fatalf("the holder's take stored a lapse more than intakeHoldTTL (%s) past the database's now()", intakeHoldTTL)
	}
	keepHoldRowLive(t, pool, holder.intake.holder)
	tries := newHoldTries()
	loggedBeforeStandby := len(logs())
	standby := startIntakeProcessWith(t, pool, natsURL, nil, tries.on)
	tries.standBy(t, "the standby, while the holder held the durable", 0)
	if !loggedMessage(logs()[loggedBeforeStandby:], heldElsewhere) {
		t.Fatalf("the standby never stood by for the durable the holder holds (%q); the messages it logged were %q",
			heldElsewhere, loggedMessages(logs()[loggedBeforeStandby:]))
	}

	stranded := []int{1, 2, 3, 4}
	for _, number := range stranded {
		publishMergedPullRequest(t, publisher, number)
	}
	awaitAckPending(t, publisher, len(stranded))

	holder.leases.cut.Store(true)
	envoybustest.Close(t, holder.client)
	loseHold(t, holdClock, holder.intake)

	if tries.next(t, "the standby's try while the abandoned hold's row is live") {
		t.Fatalf("the standby took the durable over while the abandoned hold's row was still live: %s", consumerState(publisher))
	}
	if !holdLive(t, pool, holder.intake.holder) {
		t.Fatalf("after the standby's try while the abandoned hold was live, the hold does not name the holder %s live",
			holder.intake.holder)
	}
	for _, number := range stranded {
		if got := standby.fetches(number); got != 0 {
			t.Fatalf("the standby handled pull request %d %d times while the abandoned hold was still live, want none: %s",
				number, got, consumerState(publisher))
		}
	}

	lapseHoldRow(t, pool, holder.intake.holder)
	if !tries.next(t, "the standby's first try after the abandoned hold's row lapsed") {
		t.Fatalf("the standby's first try after the abandoned hold's row lapsed, one durableBindInterval (%s) on its clock, did not take the durable over: %s",
			durableBindInterval, consumerState(publisher))
	}
	waitFor(t, func() bool {
		for _, number := range stranded {
			if standby.fetches(number) == 0 {
				return false
			}
		}
		return true
	}, func() string {
		return fmt.Sprintf("the standby took the durable over and has not handled the abandoned holder's messages %v: standby %v; %s",
			stranded, fetchesOf(standby, stranded), consumerState(publisher))
	})
}

func TestAHolderCutOffAndRestoredHandlesNothingTheStandbyTookOver(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	publisher := intakeTestClient(t)

	relay, relayedURL := startNATSCut(t, natsURL, 0)
	holdClock := fakeIntakeClock()
	start := holdClock.Now()
	var holderTried <-chan struct{}
	holder := startIntakeProcessWith(t, pool, relayedURL, nil, func(intake *Intake) {
		intake.holdClock = holdClock
		holderTried = firstTryEnded(intake)
	}, envoybustest.WithPromptReconnect())
	awaitBoundDurable(t, publisher)
	testwait.Receive(t, "the holder's first try for the hold to end", holderTried)
	keepHoldRowLive(t, pool, holder.intake.holder)
	tries := newHoldTries()
	standby := startIntakeProcessWith(t, pool, natsURL, nil, tries.on)
	tries.standBy(t, "the standby, while the holder held the durable", 0)

	holderConn := holder.client.Connection()
	reconnectsBeforeCut := holderConn.Stats().Reconnects
	reconnected := make(chan struct{}, 8)
	holder.client.AddReconnectHook(func(context.Context, *natsgo.Conn) error {
		reconnected <- struct{}{}
		return nil
	})
	relay.Cut()
	holder.leases.cut.Store(true)
	waitFor(t, func() bool { return !holder.client.Connected() }, func() string {
		return "the holder's client still reads connected after its link was cut"
	})
	deadline := loseHold(t, holdClock, holder.intake)
	lapseHoldRow(t, pool, holder.intake.holder)
	awaitDurableTakenOver(t, holder.intake, standby.intake, publisher, tries)
	keepHoldRowLive(t, pool, standby.intake.holder)

	relay.Restore()
	holder.leases.cut.Store(false)
	waitFor(t, func() bool {
		reconnected := holderConn.Stats().Reconnects > reconnectsBeforeCut
		return reconnected && holder.client.Connection() == holderConn && holderConn.Status() == natsgo.CONNECTED
	}, func() string {
		return fmt.Sprintf("the holder's NATS connection did not come back after the cut: nats.go counts %d reconnect(s) since the cut, the client still holds the connection it had = %t, and its status is %v",
			holderConn.Stats().Reconnects-reconnectsBeforeCut, holder.client.Connection() == holderConn, holderConn.Status())
	})
	testwait.Receive(t, "the holder's client to restore its subscriptions on its connection back", reconnected)
	if err := holder.client.Connection().FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the holder's restored connection: %v", err)
	}
	nextTry := start.Add((deadline.Sub(start)/durableBindInterval + 1) * durableBindInterval)
	holdClock.AwaitArmedAt(t, "the holder's next try for the hold, past its lost hold", nextTry)
	holdClock.Set(nextTry)
	holdClock.AwaitArmedAt(t, "the holder's try after that one, armed once the try the move brought has ended", nextTry.Add(durableBindInterval))
	if intakeDelivers(holder.intake) {
		t.Fatalf("the holder, back, took the durable over at its try while the standby held it: %s", consumerState(publisher))
	}
	waitFor(t, func() bool { return !intakeHoldsSubscription(holder.intake) }, func() string {
		return "the holder still holds a live delivery subscription after the standby took the durable over: " + consumerState(publisher)
	})
	fenced := subscribedDelivery(holder.intake)
	if fenced == nil {
		t.Fatal("the holder has no delivery at all, so the row cannot tell whether a new one was made: " + consumerState(publisher))
	}

	later := make([]int, 20)
	for i := range later {
		later[i] = 200 + i
		publishMergedPullRequest(t, publisher, later[i])
	}
	waitFor(t, func() bool {
		for _, number := range later {
			if standby.fetches(number)+holder.fetches(number) == 0 {
				return false
			}
		}
		return true
	}, func() string {
		return fmt.Sprintf("not every later message was handled: standby %v, holder %v; %s",
			fetchesOf(standby, later), fetchesOf(holder, later), consumerState(publisher))
	})
	awaitEverythingAcknowledged(t, publisher)
	if delivering := subscribedDelivery(holder.intake); delivering != fenced || intakeHoldsSubscription(holder.intake) {
		t.Fatalf("the holder subscribed for delivery again after the standby took the durable over: it has the delivery whose subscription closed = %t, and holds a live delivery subscription = %t: %s",
			delivering == fenced, intakeHoldsSubscription(holder.intake), consumerState(publisher))
	}
	for _, number := range later {
		if got := standby.fetches(number) + holder.fetches(number); got != 1 {
			t.Errorf("message %d was handled %d times (standby %d, holder %d), want exactly once",
				number, got, standby.fetches(number), holder.fetches(number))
		}
		if got := holder.fetches(number); got != 0 {
			t.Errorf("the holder the standby took the durable over from handled message %d %d times, want never: standby %d",
				number, got, standby.fetches(number))
		}
	}
}

func TestATakeOverCreatesTheDurableAlreadyBound(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	intakeTestClient(t)

	type lookup struct {
		bound bool
		err   error
	}
	lookups := make(chan lookup, 8)
	observer := testnats.Connect(t, natsURL)
	t.Cleanup(observer.Close)
	observerJS, err := observer.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the observer's JetStream context: %v", err)
	}
	created := "$JS.EVENT.ADVISORY.CONSUMER.CREATED." + testnatsstream.NotificationsStream + "." + consumernames.DispatchDeliveryDurable
	if _, err := observer.Subscribe(created, func(*natsgo.Msg) {
		info, err := observerJS.ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		select {
		case lookups <- lookup{bound: err == nil && info.PushBound, err: err}:
		default:
		}
	}); err != nil {
		t.Fatalf("subscribe to the durable's creation: %v", err)
	}
	if err := observer.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the observer's subscription: %v", err)
	}

	_, slowURL := startNATSCut(t, natsURL, 500*time.Millisecond)
	startIntakeProcess(t, pool, slowURL, nil)
	first := testwait.Receive(t, "the take-over to create the durable", lookups)
	if !first.bound {
		t.Fatalf("a lookup the moment the take-over created the durable found it unbound (error %v): a process that binds by lookup would have bound it too", first.err)
	}
}

const generationKey = "dispatch.consumer-generation"

const intakeHold = "delivery-intake-" + consumernames.DispatchDeliveryDurable

const intakeConsumerLease = "delivery-consumer-" + consumernames.DispatchDeliveryDurable

const previousGitHubIntakeSubject = "notifications.github.>"

func TestAStandbyOfAnOlderGenerationLeavesANewerConsumerAlone(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	publisher := intakeTestClient(t)

	newerGeneration := strconv.Itoa(consumerConfigGeneration + 1)
	newer := natsgo.ConsumerConfig{
		Durable:        consumernames.DispatchDeliveryDurable,
		DeliverSubject: natsgo.NewInbox(),
		FilterSubjects: githubIntakeSubjects,
		AckPolicy:      natsgo.AckExplicitPolicy,
		AckWait:        7 * time.Minute,
		MaxAckPending:  9,
		Metadata:       map[string]string{generationKey: newerGeneration},
	}
	before, err := publisher.JS().AddConsumer(testnatsstream.NotificationsStream, &newer)
	if err != nil {
		t.Fatalf("create the newer build's durable: %v", err)
	}
	newerBuild, err := envoybustest.Connect([]string{natsURL})
	if err != nil {
		t.Fatalf("connect the newer build's process: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, newerBuild) })
	newerLeases := deliveryTestLeases(t, storetest.SecondProcess(t, &store.Store{Pool: pool}).Pool)
	hold, err := duty.TryHold(ctx, newerLeases, intakeHold, uuid.New(),
		duty.HoldOptions{TTL: 15 * time.Second, Renew: 5 * time.Second, Margin: 2 * time.Second, Token: newer.DeliverSubject})
	if err != nil || hold == nil {
		t.Fatalf("take the newer build's hold: hold %v, error %v", hold, err)
	}
	t.Cleanup(func() { _ = hold.Release(context.Background()) })
	held, err := newerBuild.JS().Subscribe("", func(msg *natsgo.Msg) { _ = msg.Ack() },
		natsgo.Bind(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable), natsgo.ManualAck())
	if err != nil {
		t.Fatalf("bind the newer build's process: %v", err)
	}
	awaitPushBound(t, publisher, "", "the newer build's process is not bound")

	tries := newHoldTries()
	standby := startIntakeProcessWith(t, pool, natsURL, nil, tries.on)
	tries.standBy(t, "the standby while the newer build holds the durable", 4)
	after, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
	if err != nil {
		t.Fatalf("read the durable: %v", err)
	}
	if after.Config.AckWait != newer.AckWait || after.Config.MaxAckPending != newer.MaxAckPending ||
		after.Config.Metadata[generationKey] != newerGeneration || after.Config.DeliverSubject != newer.DeliverSubject ||
		!after.Created.Equal(before.Created) {
		t.Fatalf("the standby changed the newer build's durable: ack_wait %s max_ack_pending %d generation %q deliver_subject %s created %s, want %s %d %q %s %s",
			after.Config.AckWait, after.Config.MaxAckPending, after.Config.Metadata[generationKey], after.Config.DeliverSubject, after.Created,
			newer.AckWait, newer.MaxAckPending, newerGeneration, newer.DeliverSubject, before.Created)
	}

	if err := held.Unsubscribe(); err != nil {
		t.Fatalf("unsubscribe the newer build's process: %v", err)
	}
	if err := hold.Release(ctx); err != nil {
		t.Fatalf("release the newer build's hold: %v", err)
	}
	tries.untilDelivering(t, "the standby to take the released durable over")
	var taken *natsgo.ConsumerInfo
	waitFor(t, func() bool {
		taken, err = publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		return err == nil && taken.PushBound && taken.Config.DeliverSubject != newer.DeliverSubject
	}, func() string {
		return "the standby never took the released durable over: " + consumerState(publisher)
	})
	if taken.Config.AckWait != newer.AckWait || taken.Config.MaxAckPending != newer.MaxAckPending || taken.Config.Metadata[generationKey] != newerGeneration {
		t.Fatalf("the take-over recreated the durable with ack_wait %s max_ack_pending %d generation %q, want the newer build's %s %d %q",
			taken.Config.AckWait, taken.Config.MaxAckPending, taken.Config.Metadata[generationKey], newer.AckWait, newer.MaxAckPending, newerGeneration)
	}
	publishMergedPullRequest(t, publisher, 5)
	waitFor(t, func() bool { return standby.fetches(5) == 1 }, func() string {
		return "the standby that took the durable over did not handle a message: " + consumerState(publisher)
	})
}

func TestANewBuildStandbyWaitsForABindingNoHoldRecorded(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	publisher := intakeTestClient(t)

	previous := natsgo.ConsumerConfig{
		Durable:        consumernames.DispatchDeliveryDurable,
		DeliverSubject: natsgo.NewInbox(),
		FilterSubject:  previousGitHubIntakeSubject,
		AckPolicy:      natsgo.AckExplicitPolicy,
		AckWait:        tuningFor(t).ackWait(),
		MaxAckPending:  intakeMaxAckPending,
	}
	before, err := publisher.JS().AddConsumer(testnatsstream.NotificationsStream, &previous)
	if err != nil {
		t.Fatalf("create the previous build's durable: %v", err)
	}
	previousBuild, err := envoybustest.Connect([]string{natsURL})
	if err != nil {
		t.Fatalf("connect the previous build's process: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, previousBuild) })
	var received atomic.Int32
	held, err := previousBuild.JS().Subscribe(previousGitHubIntakeSubject, func(msg *natsgo.Msg) {
		received.Add(1)
		_ = msg.Ack()
	}, natsgo.Bind(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable), natsgo.ManualAck())
	if err != nil {
		t.Fatalf("bind the previous build's process: %v", err)
	}
	awaitPushBound(t, publisher, "", "the previous build's process is not bound")

	tries := newHoldTries()
	standby := startIntakeProcessWithDayLongRows(t, pool, natsURL, nil, tries.on)
	tries.standBy(t, "the standby while the previous build is bound", 3)
	first := publishMergedPullRequest(t, publisher, 1)
	waitFor(t, func() bool { return received.Load() == 1 }, func() string {
		return "the previous build's process stopped receiving while the standby stood by: " + consumerState(publisher)
	})
	after, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
	if err != nil {
		t.Fatalf("read the durable: %v", err)
	}
	if !after.Created.Equal(before.Created) || after.Config.DeliverSubject != previous.DeliverSubject || !held.IsValid() {
		t.Fatalf("the standby took the previous build's binding: created %s deliver_subject %s (want %s %s), subscription valid %t",
			after.Created, after.Config.DeliverSubject, before.Created, previous.DeliverSubject, held.IsValid())
	}
	if got := standby.fetches(1); got != 0 {
		t.Fatalf("the standby handled a message the previous build's process holds (%d fetches)", got)
	}

	awaitAckFloor(t, publisher, first, "the previous build's acknowledgement of pull request 1")
	if err := held.Unsubscribe(); err != nil {
		t.Fatalf("unsubscribe the previous build's process: %v", err)
	}
	tries.untilDelivering(t, "the standby to take the durable over once the previous build let go")
	taken := awaitPushBound(t, publisher, previous.DeliverSubject, "the standby never took the durable over on a deliver subject of its own once the previous build let go")
	if got := taken.Config.OptStartSeq; got != first+1 {
		t.Fatalf("the standby took the durable over at stream sequence %d, want %d, after the pull request the previous build acknowledged", got, first+1)
	}
	publishMergedPullRequest(t, publisher, 2)
	waitFor(t, func() bool { return standby.fetches(2) == 1 }, func() string {
		return "the standby that took the durable over did not handle a message: " + consumerState(publisher)
	})
	if got := received.Load(); got != 1 {
		t.Fatalf("the previous build's process received %d messages, want only the one before it let go", got)
	}
}

func fetchesOf(process *intakeProcess, numbers []int) map[int]int {
	counts := make(map[int]int, len(numbers))
	for _, number := range numbers {
		counts[number] = process.fetches(number)
	}
	return counts
}

func failCreatesWhile(t *testing.T, failing func() bool) *atomic.Int32 {
	t.Helper()
	attempts := &atomic.Int32{}
	tuning := tuningFor(t)
	create := tuning.createDurable
	tuning.createDurable = func(js natsgo.JetStreamContext, config *natsgo.ConsumerConfig, opts ...natsgo.JSOpt) (*natsgo.ConsumerInfo, error) {
		attempts.Add(1)
		if failing() {
			return nil, errors.New("the test fails the create: JetStream API timed out")
		}
		return create(js, config, opts...)
	}
	return attempts
}

func durablePartWayThrough(t *testing.T, ctx context.Context, publisher *envoybustest.Client, acknowledged, unacknowledged int) {
	t.Helper()
	for number := 1; number <= acknowledged+unacknowledged; number++ {
		publishMergedPullRequest(t, publisher, number)
	}
	if _, err := publisher.JS().AddConsumer(testnatsstream.NotificationsStream, &natsgo.ConsumerConfig{
		Durable:        consumernames.DispatchDeliveryDurable,
		FilterSubjects: githubIntakeSubjects,
		AckPolicy:      natsgo.AckExplicitPolicy,
	}); err != nil {
		t.Fatalf("create the durable: %v", err)
	}
	js, err := jetstream.New(publisher.Conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open the jetstream API: %v", err)
	}
	consumer, err := js.Consumer(ctx, testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
	if err != nil {
		t.Fatalf("look up the durable: %v", err)
	}
	batch, err := consumer.Fetch(acknowledged, jetstream.FetchContext(testwait.Context(t)))
	if err != nil {
		t.Fatalf("fetch from the durable: %v", err)
	}
	got := 0
	for msg := range batch.Messages() {
		if err := msg.DoubleAck(ctx); err != nil {
			t.Fatalf("acknowledge a message: %v", err)
		}
		got++
	}
	if err := batch.Error(); err != nil || got != acknowledged {
		t.Fatalf("fetch the first %d messages: got %d, err %v", acknowledged, got, err)
	}
	if info, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable); err != nil || info.AckFloor.Consumer != uint64(acknowledged) {
		t.Fatalf("the durable's ack floor = %s, want %d", consumerState(publisher), acknowledged)
	}
}

func requireDeliveredFromTheFloor(t *testing.T, publisher *envoybustest.Client, process *intakeProcess, acknowledged, unacknowledged int) {
	t.Helper()
	var acked, unacked []int
	for number := 1; number <= acknowledged+unacknowledged; number++ {
		if number <= acknowledged {
			acked = append(acked, number)
		} else {
			unacked = append(unacked, number)
		}
	}
	waitFor(t, func() bool {
		for _, number := range unacked {
			if process.fetches(number) == 0 {
				return false
			}
		}
		return true
	}, func() string {
		return fmt.Sprintf("the intake did not handle the unacknowledged messages %v: %v; %s", unacked, fetchesOf(process, unacked), consumerState(publisher))
	})
	awaitEverythingAcknowledged(t, publisher)
	for _, number := range acked {
		if got := process.fetches(number); got != 0 {
			t.Errorf("message %d was acknowledged before the take-over and was handled %d times after it", number, got)
		}
	}
	for _, number := range unacked {
		if got := process.fetches(number); got != 1 {
			t.Errorf("message %d was not acknowledged before the take-over and was handled %d times after it, want 1", number, got)
		}
	}
}

func awaitFirstCheckAndRenewal(t *testing.T, holdClock *clocktest.Fake, start time.Time) {
	t.Helper()
	due := start.Add(intakeHoldRenew)
	holdClock.AwaitArmedWhere(t, "the run loop's first check of the durable and the hold's first renewal alone to be due at "+due.Format(time.RFC3339Nano)+", the take's and the look-up's waits for that moment having ended", func(armed []time.Time) bool {
		return len(slices.DeleteFunc(slices.Clone(armed), func(at time.Time) bool { return !at.Equal(due) })) == 2
	})
}

func bringCreateRetries(t *testing.T, holdClock *clocktest.Fake, start time.Time, failed *atomic.Int32, gaveUp func() bool) int32 {
	t.Helper()
	finish := start.Add(takeOverFinishWithin)
	at, wait := start, takeOverFirstRetry
	for try := int32(1); ; try++ {
		retry := at.Add(wait)
		testwait.Until(t, fmt.Sprintf("try %d of the take-over's create to fail, %s past the intake's start, and its retry armed %s past it",
			try, at.Sub(start), retry.Sub(start)), func() (string, bool) {
			got := failed.Load()
			switch {
			case gaveUp():
				t.Fatalf("the take-over gave its create up after %d tries with its hold's clock %s past the intake's start, short of its finish deadline %s",
					got, holdClock.Now().Sub(start), takeOverFinishWithin)
			case got > try:
				t.Fatalf("the take-over tried the create %d times with its hold's clock %s past the intake's start, where try %d is not due before %s",
					got, holdClock.Now().Sub(start), try+1, retry.Sub(start))
			}
			armed := holdClock.Armed()
			pending := make([]time.Duration, len(armed))
			for i, deadline := range armed {
				pending[i] = deadline.Sub(start)
			}
			return fmt.Sprintf("%d failed tries, armed %v past the intake's start", got, pending), got == try && slices.ContainsFunc(armed, retry.Equal)
		})
		if !retry.Before(finish) {
			return try
		}
		if try == 1 {
			awaitFirstCheckAndRenewal(t, holdClock, start)
		}
		holdClock.Set(retry)
		at, wait = retry, min(2*wait, takeOverLastRetry)
	}
}

func createGivenUp(logs func() []map[string]any) bool {
	for _, record := range logs() {
		if record["level"] == "ERROR" && record["msg"] == "dispatch delivery: create NATS consumer" && record["name"] == consumernames.DispatchDeliveryDurable {
			return true
		}
	}
	return false
}

func TestATakeOverWhoseCreateFailsCreatesTheDurableAtItsFloorOnTheNextAttempt(t *testing.T) {
	t.Parallel()
	logs := captureIntakeLogs(t)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	publisher := intakeTestClient(t)
	const acknowledged, unacknowledged = 5, 4
	durablePartWayThrough(t, ctx, publisher, acknowledged, unacknowledged)

	gaveUp := func() bool { return createGivenUp(logs) }
	var failed atomic.Int32
	attempts := failCreatesWhile(t, func() bool {
		if gaveUp() {
			return false
		}
		failed.Add(1)
		return true
	})
	holdClock := fakeIntakeClock()
	start := holdClock.Now()
	process := startIntakeProcessWithDayLongRows(t, pool, natsURL, nil, func(intake *Intake) { intake.holdClock = holdClock })
	tries := bringCreateRetries(t, holdClock, start, &failed, gaveUp)
	if tries < 2 {
		t.Fatalf("the take-over tried the create %d times before its finish deadline %s, want it tried again", tries, takeOverFinishWithin)
	}
	if gaveUp() {
		t.Fatalf("the take-over gave its create up after %d tries with its hold's clock %s past the intake's start, short of its finish deadline %s",
			failed.Load(), holdClock.Now().Sub(start), takeOverFinishWithin)
	}
	holdClock.Set(start.Add(takeOverFinishWithin))
	testwait.Until(t, "the take-over to give its create up at its finish deadline", func() (int32, bool) { return failed.Load(), gaveUp() })
	if got := failed.Load(); got != tries {
		t.Fatalf("the take-over tried the create %d times before it gave up, want the %d tries due within its finish deadline %s", got, tries, takeOverFinishWithin)
	}
	requireDeliveredFromTheFloor(t, publisher, process, acknowledged, unacknowledged)
	if got, failedTries := attempts.Load(), failed.Load(); got <= failedTries {
		t.Fatalf("the intake tried the create %d times, want the %d failed ones and one after them", got, failedTries)
	}
}

func TestATakeOverWhoseCreateFailsLeavesTheFloorToTheNextHolder(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	publisher := intakeTestClient(t)
	const acknowledged, unacknowledged = 5, 4
	durablePartWayThrough(t, ctx, publisher, acknowledged, unacknowledged)

	var failing atomic.Bool
	failing.Store(true)
	attempts := failCreatesWhile(t, failing.Load)
	holdClock, stopClock := fakeIntakeClock(), fakeIntakeClock()
	start := holdClock.Now()
	first := startIntakeProcessWith(t, pool, natsURL, nil, func(intake *Intake) {
		intake.clock, intake.holdClock = stopClock, holdClock
	})
	waitFor(t, func() bool {
		_, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		return attempts.Load() > 0 && errors.Is(err, natsgo.ErrConsumerNotFound)
	}, func() string {
		return fmt.Sprintf("the first intake did not delete the durable and fail its create (%d creates): %s", attempts.Load(), consumerState(publisher))
	})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		first.stop()
	}()
	stopClock.AwaitArmedAt(t, "the first intake's stop deadline, armed as its Run's context ended", stopClock.Now().Add(tuningFor(t).stopBudget))
	holdClock.Set(start.Add(takeOverFinishWithin))
	testwait.Receive(t, "the first intake's stop to return once its take-over gave its create up at its finish deadline", stopped)
	failing.Store(false)

	next := startIntakeProcess(t, pool, natsURL, nil)
	requireDeliveredFromTheFloor(t, publisher, next, acknowledged, unacknowledged)
}

type previousBuild struct {
	t       *testing.T
	leases  duty.Leases
	client  *envoybustest.Client
	ackWait time.Duration

	created, present, passes atomic.Int32
	passed                   chan struct{}
	passedOnce               sync.Once

	mu  sync.Mutex
	end func()
}

func previousBuildReconciler(t *testing.T, pool *store.Pool, natsURL string) *previousBuild {
	t.Helper()
	leases := storetest.Leases(t, storetest.SecondProcess(t, &store.Store{Pool: pool}).Pool)
	client, err := envoybustest.Connect([]string{natsURL})
	if err != nil {
		t.Fatalf("connect the previous build's process: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	p := &previousBuild{t: t, leases: leases, client: client, ackWait: tuningFor(t).ackWait(), passed: make(chan struct{})}
	t.Cleanup(p.stop)
	return p
}

func (p *previousBuild) pass() {
	p.passes.Add(1)
	defer p.passedOnce.Do(func() { close(p.passed) })
	duty.Exclusive(context.Background(), nil, p.leases, intakeConsumerLease, time.Time{}, 0, func(context.Context) {
		_, err := p.client.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		switch {
		case errors.Is(err, natsgo.ErrConsumerNotFound):
			previous := natsgo.ConsumerConfig{
				Durable:        consumernames.DispatchDeliveryDurable,
				DeliverSubject: natsgo.NewInbox(),
				FilterSubject:  previousGitHubIntakeSubject,
				AckPolicy:      natsgo.AckExplicitPolicy,
				AckWait:        p.ackWait,
				MaxAckPending:  intakeMaxAckPending,
			}
			if _, err := p.client.JS().AddConsumer(testnatsstream.NotificationsStream, &previous); err == nil {
				p.created.Add(1)
			}
		case err == nil:
			p.present.Add(1)
		}
	})
}

func (p *previousBuild) reconcile() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.end != nil {
		return
	}
	quit, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		for {
			select {
			case <-quit:
				return
			default:
				p.pass()
			}
		}
	}()
	p.end = func() {
		close(quit)
		if _, err := testwait.ReceiveInHelper("previousBuild.stop", "the previous build's passes to end once quit closed", ended); err != nil {
			p.t.Error(err)
		}
	}
}

func (p *previousBuild) stop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.end != nil {
		p.end()
		p.end = nil
	}
}

func TestATakeOverWhoseCreateFailsCreatesTheDurableBeforeAPreviousBuildReconciles(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	publisher := intakeTestClient(t)
	const acknowledged, unacknowledged = 5, 4
	durablePartWayThrough(t, ctx, publisher, acknowledged, unacknowledged)
	floor, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
	if err != nil {
		t.Fatalf("read the durable: %v", err)
	}
	start := floor.AckFloor.Stream + 1

	previous := previousBuildReconciler(t, pool, natsURL)
	var creates atomic.Int32
	attempts := failCreatesWhile(t, func() bool {
		switch creates.Add(1) {
		case 1:
			previous.reconcile()
			if _, err := testwait.ReceiveInHelper("failCreatesWhile", "the previous build's first pass", previous.passed); err != nil {
				t.Error(err)
			}
			return true
		case 2:
			previous.stop()
		}
		return false
	})
	holdClock := fakeIntakeClock()
	process := startIntakeProcessWith(t, pool, natsURL, nil, func(intake *Intake) { intake.holdClock = holdClock })
	retry := holdClock.Now().Add(takeOverFirstRetry)
	holdClock.AwaitArmedAt(t, "the take-over's wait to try the create again after the one that failed", retry)
	holdClock.Set(retry)
	requireDeliveredFromTheFloor(t, publisher, process, acknowledged, unacknowledged)
	if got := attempts.Load(); got < 2 {
		t.Fatalf("the intake tried the create %d times, want the failed one and one after it", got)
	}
	if previous.passes.Load() == 0 {
		t.Fatal("the previous build's process made no pass between the take-over's failed create and the create after it, so this row proves nothing")
	}
	if got := previous.created.Load(); got != 0 {
		t.Fatalf("the previous build's process found the durable missing and created it %d times", got)
	}
	taken, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
	if err != nil {
		t.Fatalf("read the durable: %v", err)
	}
	if taken.Config.DeliverPolicy != natsgo.DeliverByStartSequencePolicy || taken.Config.OptStartSeq != start ||
		taken.Config.Metadata[generationKey] != strconv.Itoa(consumerConfigGeneration) {
		t.Fatalf("the durable has deliver policy %d, start %d, generation %q; want this build's durable by start sequence (%d) at %d, generation %d",
			taken.Config.DeliverPolicy, taken.Config.OptStartSeq, taken.Config.Metadata[generationKey],
			natsgo.DeliverByStartSequencePolicy, start, consumerConfigGeneration)
	}
	before := previous.present.Load()
	waitFor(t, func() bool {
		previous.pass()
		return previous.present.Load() > before
	}, func() string {
		return "the previous build's process did not find the durable present after the take-over: " + consumerState(publisher)
	})
	if got := previous.created.Load(); got != 0 {
		t.Fatalf("the previous build's process found the durable missing after the take-over and created it %d times", got)
	}
}
