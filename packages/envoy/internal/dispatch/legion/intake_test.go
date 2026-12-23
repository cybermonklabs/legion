package legion

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

type intakeRig struct {
	t                     *testing.T
	database              *store.Store
	publisher             *bus.Client
	leases                delivery.DurableLeases
	wake                  chan struct{}
	clock                 *intakeClock
	logs                  *logtest.Buffer
	logger                *slog.Logger
	changes               *rigChanges
	stateOptions          []Option
	run                   string
	published             int
	firstRetry, lastRetry time.Duration
	stopBudget            time.Duration

	mu                      sync.Mutex
	wakesSent, wakesHandled int
	backs                   map[*parkedHandBack]struct{}
	handBacks               int
	withholds               []*withheldHandBack
	stored                  uint64

	intake  *Intake
	stop    func()
	subject string
	client  *bus.Client
	current *intakeRun
}

type intakeRun struct {
	stopping      bool
	tookOver      chan struct{}
	once          sync.Once
	handBackAfter func(delivery.HeldMessage, time.Duration) bool
	takeOverHook  func(body func())
}

type intakeClock struct {
	*clocktest.Fake
	mu             sync.Mutex
	jump           time.Duration
	changes        *rigChanges
	deferred, made int
}

func newIntakeClock(changes *rigChanges) *intakeClock {
	return &intakeClock{Fake: clocktest.Held(), changes: changes}
}

func (c *intakeClock) Now() time.Time {
	c.mu.Lock()
	jump := c.jump
	c.mu.Unlock()
	if jump > 0 {
		c.Fake.Advance(jump)
	}
	return c.Fake.Now()
}

func (c *intakeClock) AfterFunc(d time.Duration, f func()) clock.Timer {
	c.mu.Lock()
	c.deferred++
	c.mu.Unlock()
	timer := c.Fake.AfterFunc(d, func() {
		f()
		c.mu.Lock()
		c.made++
		c.mu.Unlock()
		c.changes.signal()
	})
	c.changes.signal()
	return timer
}

func (c *intakeClock) advance(by time.Duration) {
	if by < 0 {
		c.Fake.SetWhen(func(now time.Time, _ []time.Time) (time.Time, bool) { return now.Add(by), true })
		return
	}
	c.Fake.Advance(by)
}

func (c *intakeClock) jumps(jump time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.jump = jump
}

func (c *intakeClock) deferrals() (deferred, made int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.deferred, c.made
}

func (c *intakeClock) deferredCalls() int {
	deferred, _ := c.deferrals()
	return deferred
}

func (c *intakeClock) peek() time.Time {
	return c.Fake.Now()
}

func (c *intakeClock) nextDue() (time.Time, bool) {
	armed := c.Fake.Armed()
	if len(armed) == 0 {
		return time.Time{}, false
	}
	return armed[0], true
}

type parkedHandBack struct {
	message  delivery.HeldMessage
	seq      uint64
	due      time.Time
	run      *intakeRun
	timer    clock.Timer
	withheld *withheldHandBack
}

func (r *intakeRig) park(run *intakeRun, m delivery.HeldMessage, back time.Duration) bool {
	seq, _ := deliveryOf(m.Msg)
	defer r.changes.signal()
	r.mu.Lock()
	defer r.mu.Unlock()
	if run.stopping {
		return false
	}
	r.handBacks++
	parked := &parkedHandBack{message: m, seq: uint64(seq), due: r.clock.peek().Add(back), run: run}
	for i, w := range r.withholds {
		if (w.nth != 0 && w.nth == r.handBacks) || (w.nth == 0 && w.seq == parked.seq) {
			parked.withheld, w.parked = w, parked
			r.withholds = slices.Delete(r.withholds, i, i+1)
			close(w.taken)
			break
		}
	}
	r.backs[parked] = struct{}{}
	if parked.withheld == nil {
		parked.timer = r.clock.Fake.AfterFunc(back, func() { r.handBack(parked) })
	}
	return true
}

func (r *intakeRig) handBack(parked *parkedHandBack) {
	defer r.changes.signal()
	r.mu.Lock()
	_, still := r.backs[parked]
	delete(r.backs, parked)
	r.mu.Unlock()
	if still {
		parked.message.HandBackAfter(0)
	}
}

func (r *intakeRig) stopping(run *intakeRun) {
	defer r.changes.signal()
	r.mu.Lock()
	defer r.mu.Unlock()
	run.stopping = true
	for parked := range r.backs {
		if parked.run != run {
			continue
		}
		if parked.timer != nil {
			parked.timer.Stop()
		}
		delete(r.backs, parked)
	}
}

func (r *intakeRig) parked() map[uint64]time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	parked := make(map[uint64]time.Time, len(r.backs))
	for back := range r.backs {
		parked[back.seq] = back.due
	}
	return parked
}

type withheldHandBack struct {
	rig    *intakeRig
	nth    int
	seq    uint64
	taken  chan struct{}
	parked *parkedHandBack
}

func (w *withheldHandBack) String() string {
	if w.nth != 0 {
		return fmt.Sprintf("hand-back %d", w.nth)
	}
	return fmt.Sprintf("the next hand-back of stream sequence %d", w.seq)
}

func (r *intakeRig) withhold(nth int) *withheldHandBack {
	r.t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if nth <= r.handBacks {
		r.t.Fatalf("withhold hand-back %d: the rig has parked %d hand-backs already", nth, r.handBacks)
	}
	w := &withheldHandBack{rig: r, nth: nth, taken: make(chan struct{})}
	r.withholds = append(r.withholds, w)
	return w
}

func (r *intakeRig) withholdOf(seq uint64) *withheldHandBack {
	r.mu.Lock()
	defer r.mu.Unlock()
	w := &withheldHandBack{rig: r, seq: seq, taken: make(chan struct{})}
	r.withholds = append(r.withholds, w)
	return w
}

func (w *withheldHandBack) await() (seq uint64, due time.Time) {
	w.rig.t.Helper()
	testwait.Receive(w.rig.t, fmt.Sprintf("the rig to park %s, which the test withholds", w), w.taken)
	w.rig.mu.Lock()
	defer w.rig.mu.Unlock()
	return w.parked.seq, w.parked.due
}

func (w *withheldHandBack) release() {
	r := w.rig
	defer r.changes.signal()
	due := func() *parkedHandBack {
		r.mu.Lock()
		defer r.mu.Unlock()
		parked := w.parked
		if parked == nil {
			r.withholds = slices.DeleteFunc(r.withholds, func(other *withheldHandBack) bool { return other == w })
			return nil
		}
		if parked.withheld == nil {
			return nil
		}
		parked.withheld = nil
		if _, still := r.backs[parked]; !still {
			return nil
		}
		if now := r.clock.peek(); parked.due.After(now) {
			parked.timer = r.clock.Fake.AfterFunc(parked.due.Sub(now), func() { r.handBack(parked) })
			return nil
		}
		delete(r.backs, parked)
		return parked
	}()
	if due != nil {
		due.message.HandBackAfter(0)
	}
}

func newIntakeRig(t *testing.T) *intakeRig {
	t.Helper()
	changes := &rigChanges{}
	logs := &logtest.Buffer{}
	logger := slog.New(slog.NewJSONHandler(signalledLog{logs: logs, changes: changes}, nil))
	database := storetest.Open(t)
	urls := []string{testnats.URL(t)}
	bustest.ProvisionStream(t, urls, testnatsstream.Settings{})
	publisher, err := bus.Connect(urls)
	if err != nil {
		t.Fatalf("connect the publisher: %v", err)
	}
	t.Cleanup(publisher.Close)
	callers, err := database.Pool.Leases()
	if err != nil {
		t.Fatalf("open the lease pool: %v", err)
	}
	leases, err := ReserveLeases(callers)
	if err != nil {
		t.Fatalf("reserve the intake's callers of the lease pool: %v", err)
	}
	return &intakeRig{
		t: t, database: database, publisher: publisher, leases: leases, wake: make(chan struct{}, 1),
		clock: newIntakeClock(changes), logs: logs, logger: logger, changes: changes, run: rigRun,
		backs: map[*parkedHandBack]struct{}{},
	}
}

func (r *intakeRig) start() {
	r.t.Helper()
	r.startWith(nil)
}

func (r *intakeRig) startWith(set func(*Intake)) {
	r.t.Helper()
	r.begin(r.clock, set)
	r.awaitTakeOver()
	r.drained(settingsKey)
}

func (r *intakeRig) startOn(now func() time.Time) {
	r.t.Helper()
	r.begin(clocktest.WithNow(r.clock, now), nil)
	r.awaitTakeOver()
}

func (r *intakeRig) startHeld(set func(*Intake)) {
	r.t.Helper()
	r.begin(r.clock, set)
}

func (r *intakeRig) startHandingBackOnNATS() (delays func() []time.Duration) {
	r.t.Helper()
	var mu sync.Mutex
	var recorded []time.Duration
	r.startWith(func(in *Intake) {
		in.handBackAfter = func(m delivery.HeldMessage, back time.Duration) bool {
			mu.Lock()
			recorded = append(recorded, back)
			mu.Unlock()
			return delivery.HeldMessage.HandBackAfter(m, back)
		}
	})
	return func() []time.Duration {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(recorded)
	}
}

func (r *intakeRig) begin(source timeSource, set func(*Intake)) {
	r.t.Helper()
	client, err := bus.Connect([]string{testnats.URL(r.t)})
	if err != nil {
		r.t.Fatalf("connect the intake: %v", err)
	}
	r.t.Cleanup(client.Close)
	intake := NewIntake(client, r.database.Pool, r.leases, r.wake, StateReaders{})
	intake.clock = source
	intake.handBackAfter = nil
	intake.wakeHandled = r.handledWake
	intake.log, intake.stateOptions = r.logger, r.stateOptions
	if r.firstRetry != 0 {
		intake.firstRetry, intake.lastRetry = r.firstRetry, r.lastRetry
	}
	if r.stopBudget != 0 {
		intake.durable.SetStopBudget(r.stopBudget)
	}
	if set != nil {
		set(intake)
	}
	r.runIntake(intake, client)
}

func (r *intakeRig) runIntake(intake *Intake, client *bus.Client) {
	r.t.Helper()
	run := &intakeRun{tookOver: make(chan struct{}), handBackAfter: intake.handBackAfter, takeOverHook: intake.takeOverHook}
	if intake == r.intake {
		run.handBackAfter, run.takeOverHook = r.current.handBackAfter, r.current.takeOverHook
	}
	intake.handBackAfter = run.handBackAfter
	if intake.handBackAfter == nil {
		intake.handBackAfter = func(m delivery.HeldMessage, back time.Duration) bool { return r.park(run, m, back) }
	}
	intake.takeOverHook = func(body func()) {
		ran := func() {
			body()
			run.once.Do(func() { close(run.tookOver) })
		}
		if run.takeOverHook != nil {
			run.takeOverHook(ran)
			return
		}
		ran()
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		intake.Run(ctx)
	}()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			r.stopping(run)
			cancel()
			<-done
		})
	}
	r.t.Cleanup(stop)
	previous := r.subject
	var info *natsgo.ConsumerInfo
	var err error
	r.waitFor(20*time.Second, func() bool {
		info, err = r.publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchLegionStateDurable)
		return err == nil && info.PushBound && info.Config.DeliverSubject != previous
	}, func() string { return fmt.Sprintf("the intake never bound its durable: %+v, %v", info, err) })
	r.intake, r.stop, r.subject, r.client, r.current = intake, stop, info.Config.DeliverSubject, client, run
}

func (r *intakeRig) awaitTakeOver() {
	r.t.Helper()
	testwait.Receive(r.t, "the take-over's callback (takenOver) to run its body", r.current.tookOver)
}

func (r *intakeRig) wakeUp() {
	defer r.changes.signal()
	r.mu.Lock()
	defer r.mu.Unlock()
	select {
	case r.wake <- struct{}{}:
		r.wakesSent++
	default:
	}
}

func (r *intakeRig) handledWake() {
	defer r.changes.signal()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.wakesHandled++
}

func (r *intakeRig) wakes() (sent, handled int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.wakesSent, r.wakesHandled
}

func (r *intakeRig) awaitWakes() {
	r.t.Helper()
	testwait.Until(r.t, "the intake to handle every wake the test sent", func() (string, bool) {
		sent, handled := r.wakes()
		return fmt.Sprintf("%d wakes sent, %d handled", sent, handled), handled >= sent
	})
}

func (r *intakeRig) queue(key string, work func(context.Context)) {
	r.t.Helper()
	if !r.intake.durable.Queue(key, work) {
		r.t.Fatalf("the intake took no work on the runner of %q: it delivers nothing from the durable, or its stop has begun", key)
	}
}

func (r *intakeRig) drained(key string) {
	r.t.Helper()
	ran := make(chan struct{})
	r.queue(key, func(context.Context) { close(ran) })
	testwait.Receive(r.t, fmt.Sprintf("the work queued on the runner of %q before a barrier to run", key), ran)
}

func (r *intakeRig) wakeLanded(project string) {
	r.t.Helper()
	r.awaitWakes()
	r.drained(project)
}

func (r *intakeRig) drainedAll(end time.Time) bool {
	r.t.Helper()
	type queued struct {
		ran []<-chan struct{}
		err error
	}
	in := r.intake
	listed := make(chan queued, 1)
	r.queue(settingsKey, func(ctx context.Context) {
		settings, err := ListSettings(ctx, in.pool)
		var barriers []<-chan struct{}
		for _, setting := range settings {
			ran := make(chan struct{})
			if !in.durable.Queue(setting.Project, func(context.Context) { close(ran) }) {
				err = fmt.Errorf("the intake took no work on the runner of %s", setting.Project)
				break
			}
			barriers = append(barriers, ran)
		}
		listed <- queued{ran: barriers, err: err}
	})
	barriers, ran := receivedBy(r.t, "the barrier on the settings read's runner to run", listed, end)
	if !ran {
		return false
	}
	if barriers.err != nil {
		r.t.Fatalf("queue a barrier on each configured project's runner: %v", barriers.err)
	}
	for _, barrier := range barriers.ran {
		if _, ran := receivedBy(r.t, "the barrier on a configured project's runner to run", barrier, end); !ran {
			return false
		}
	}
	return true
}

func receivedBy[T any](t *testing.T, what string, ch <-chan T, end time.Time) (T, bool) {
	t.Helper()
	if end.IsZero() {
		return testwait.Receive(t, what, ch), true
	}
	return testwait.Within(ch, time.Until(end))
}

func (r *intakeRig) holdRunner(key string) (release func()) {
	r.t.Helper()
	gate := make(chan struct{})
	release = sync.OnceFunc(func() { close(gate) })
	r.t.Cleanup(release)
	r.queue(key, func(ctx context.Context) {
		select {
		case <-gate:
		case <-ctx.Done():
		}
	})
	return release
}

type rigState struct {
	pending                               uint64
	ackPending                            int
	delivered, acknowledged               uint64
	deliveredStream, acknowledgedStream   uint64
	stored                                uint64
	busy                                  bool
	parked, handBacks, armed              int
	deferred, made                        int
	wakesSent, wakesHandled, wakesWaiting int
	logged                                int
}

func (s rigState) idle() bool {
	return s.pending == 0 && s.received() && s.ackPending == s.parked && !s.busy && s.wakesHandled == s.wakesSent && s.wakesWaiting == 0
}

func (s rigState) received() bool {
	return s.acknowledgedStream >= s.stored || (s.parked > 0 && s.deliveredStream >= s.stored)
}

func (r *intakeRig) state() rigState {
	r.t.Helper()
	info := r.consumerInfo()
	s := rigState{pending: info.NumPending, ackPending: info.NumAckPending, delivered: info.Delivered.Consumer,
		acknowledged: info.AckFloor.Consumer, deliveredStream: info.Delivered.Stream, acknowledgedStream: info.AckFloor.Stream,
		armed: len(r.clock.Armed()), logged: r.logs.Len()}
	s.deferred, s.made = r.clock.deferrals()
	in := r.intake
	in.mu.Lock()
	s.busy = len(in.waiting.calling) > 0 || len(in.reading) > 0
	for _, waiting := range in.waiting.projects {
		s.busy = s.busy || waiting > 0
	}
	in.mu.Unlock()
	r.mu.Lock()
	s.parked, s.handBacks, s.stored = len(r.backs), r.handBacks, r.stored
	s.wakesSent, s.wakesHandled, s.wakesWaiting = r.wakesSent, r.wakesHandled, len(r.wake)
	r.mu.Unlock()
	if s.wakesHandled > s.wakesSent {
		r.t.Fatalf("the rig's intakes handled %d wakes, more than the %d wakeUp sent: a wake sent on the rig's wake itself is one quiet cannot wait for; send it with wakeUp",
			s.wakesHandled, s.wakesSent)
	}
	return s
}

func (r *intakeRig) quiet() (rigState, bool) {
	r.t.Helper()
	return r.quietBy(time.Time{})
}

func (r *intakeRig) quietBy(end time.Time) (rigState, bool) {
	r.t.Helper()
	before := r.state()
	if !before.idle() {
		return before, false
	}
	if !r.drainedAll(end) {
		return before, false
	}
	after := r.state()
	return after, after == before
}

func (r *intakeRig) runUntil(cond func() bool, jumps, deadline time.Duration) bool {
	r.t.Helper()
	bound := testwait.Bounded(r.t, deadline, testwait.Margin)
	end := time.Now().Add(bound)
	var jumped time.Duration
	held := false
	step := func() bool {
		if cond() {
			held = true
			return true
		}
		if _, quiet := r.quietBy(end); !quiet {
			return false
		}
		if cond() {
			held = true
			return true
		}
		due, armed := r.clock.nextDue()
		if !armed {
			return true
		}
		by := max(due.Sub(r.clock.peek()), 0)
		if jumped+by > jumps {
			return true
		}
		r.clock.Fake.Advance(by)
		jumped += by
		return false
	}
	testwait.HoldsOnChange(bound, testwait.Poll, step, r.changes.next)
	return held
}

func (r *intakeRig) waitFor(within time.Duration, done func() bool, failure func() string) {
	r.t.Helper()
	if !testwait.HoldsOnChange(within, 25*time.Millisecond, done, r.changes.next) {
		r.t.Fatal(failure())
	}
}

type rigChanges struct {
	mu      sync.Mutex
	changed chan struct{}
}

func (c *rigChanges) next() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.changed == nil {
		c.changed = make(chan struct{})
	}
	return c.changed
}

func (c *rigChanges) signal() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.changed != nil {
		close(c.changed)
		c.changed = nil
	}
}

type signalledLog struct {
	logs    *logtest.Buffer
	changes *rigChanges
}

func (l signalledLog) Write(p []byte) (int, error) {
	n, err := l.logs.Write(p)
	l.changes.signal()
	return n, err
}

func (r *intakeRig) settled() {
	r.t.Helper()
	stream, err := r.publisher.JS().StreamInfo(bus.Stream)
	if err != nil {
		r.t.Fatalf("read the stream: %v", err)
	}
	last := stream.State.LastSeq
	var info *natsgo.ConsumerInfo
	r.waitFor(20*time.Second, func() bool {
		info, err = r.publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchLegionStateDurable)
		return err == nil && info.AckFloor.Stream >= last && info.NumAckPending == 0 && info.NumPending == 0
	}, func() string {
		return fmt.Sprintf("the intake has not acknowledged through stream sequence %d: %+v, %v", last, info, err)
	})
}

func (r *intakeRig) settledHolding(held int) {
	r.t.Helper()
	stream, err := r.publisher.JS().StreamInfo(bus.Stream)
	if err != nil {
		r.t.Fatalf("read the stream: %v", err)
	}
	last := stream.State.LastSeq
	var info *natsgo.ConsumerInfo
	r.waitFor(20*time.Second, func() bool {
		info, err = r.publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchLegionStateDurable)
		return err == nil && info.Delivered.Stream >= last && info.NumPending == 0 && info.NumAckPending == held &&
			len(r.logRecords(heldLine)) >= held
	}, func() string {
		return fmt.Sprintf("the intake has not answered through stream sequence %d with %d messages held (%d logged): %+v, %v",
			last, held, len(r.logRecords(heldLine)), info, err)
	})
}

func (r *intakeRig) waitingOn(project string) int {
	in := r.intake
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.waiting.projects[project]
}

func (r *intakeRig) judgedOrWaiting(project string) (string, bool) {
	r.t.Helper()
	info := r.consumerInfo()
	waiting := r.waitingOn(project)
	r.mu.Lock()
	parked, stored := len(r.backs), r.stored
	r.mu.Unlock()
	read := fmt.Sprintf("%d messages not delivered, delivered through stream sequence %d of %d stored, %d not acknowledged, %d waiting on %s's runner, %d parked",
		info.NumPending, info.Delivered.Stream, stored, info.NumAckPending, waiting, project, parked)
	return read, info.NumPending == 0 && info.Delivered.Stream >= stored && info.NumAckPending == waiting+parked
}

func (r *intakeRig) storedSeq() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stored
}

func (r *intakeRig) lastStreamSeq() uint64 {
	r.t.Helper()
	stream, err := r.publisher.JS().StreamInfo(bus.Stream)
	if err != nil {
		r.t.Fatalf("read the stream: %v", err)
	}
	return stream.State.LastSeq
}

func (r *intakeRig) consumerInfo() *natsgo.ConsumerInfo {
	r.t.Helper()
	info, err := r.publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchLegionStateDurable)
	if err != nil {
		r.t.Fatalf("read the durable: %v", err)
	}
	return info
}

func (r *intakeRig) awaitDeferredCalls(want int, why string) {
	r.t.Helper()
	r.waitFor(5*time.Second, func() bool { return r.clock.deferredCalls() >= want }, func() string {
		return fmt.Sprintf("%s deferred %d calls within 5 s, want at least %d", why, r.clock.deferredCalls(), want)
	})
}

func (r *intakeRig) awaitWholeReads(want int) {
	r.t.Helper()
	got := 0
	r.waitFor(20*time.Second, func() bool {
		if err := r.database.Pool.QueryRow(context.Background(),
			`select count(*) from legion_reads where kind = 'read'`).Scan(&got); err != nil {
			r.t.Fatalf("count the whole reads: %v", err)
		}
		return got >= want
	}, func() string { return fmt.Sprintf("%d whole reads recorded, want %d", got, want) })
}

const (
	rigStateID   = "3f6b2c8e-91d4-4a7b-b5e0-6c2d8f1a9e47"
	otherStateID = "c2a94f17-5e3b-4d08-9b6a-7e1f0d8c5b32"
	rigRun       = "5f0c7a3e-2b9d-4e61-8c47-1d3a9b6e2f80"
)

const stateSchema = 20261126163320

func (r *intakeRig) publish(project string, events ...map[string]any) time.Time {
	r.t.Helper()
	at := time.Now().UTC().Truncate(time.Microsecond)
	r.publishOf(project, r.run, at, events...)
	return at
}

func (r *intakeRig) publishOf(project, run string, at time.Time, events ...map[string]any) {
	r.t.Helper()
	stateID := rigStateID
	if run != r.run {
		stateID = otherStateID
	}
	r.publishIn(project, run, stateID, at, false, events...)
}

func (r *intakeRig) publishIn(project, run, stateID string, at time.Time, more bool, events ...map[string]any) {
	r.t.Helper()
	message := map[string]any{
		"project": project, "run": run, "stateId": stateID, "firstSeq": events[0]["seq"], "seq": events[len(events)-1]["seq"],
		"at": at.Format("2006-01-02T15:04:05.000000Z"), "events": events,
	}
	if more {
		message["more"] = true
	}
	r.publishMessage(project, message)
}

func (r *intakeRig) publishMessage(project string, message map[string]any) {
	r.t.Helper()
	payload, err := json.Marshal(message)
	if err != nil {
		r.t.Fatalf("encode the state message: %v", err)
	}
	r.published++
	id := fmt.Sprintf("%s-%d-%d", r.t.Name(), r.published, time.Now().UnixNano())
	if err := r.publishEnvelope(contracts.Envelope{
		EventID: id, Source: "agent", SourceEventID: id,
		Topic:          contracts.LegionStateSubject(strings.ToLower(project)),
		DedupeKey:      "legion-outbox:" + id,
		IssuedAt:       time.Now().UnixMilli(),
		PayloadSummary: fmt.Sprintf("%s state %v-%v", project, message["firstSeq"], message["seq"]),
		Payload:        string(payload),
		TraceID:        id,
	}); err != nil {
		r.t.Fatalf("publish the state message: %v", err)
	}
}

func (r *intakeRig) publishEnvelope(envelope contracts.Envelope) error {
	ack, err := r.publisher.PublishAckWithin(r.t.Context(), envelope)
	if err != nil {
		return err
	}
	if ack.Sequence == 0 {
		return fmt.Errorf("the stream acknowledged no sequence for the message on %s: it went over core NATS", envelope.Topic)
	}
	r.mu.Lock()
	r.stored = max(r.stored, ack.Sequence)
	r.mu.Unlock()
	r.changes.signal()
	return nil
}

func change(seq int, issue string, changes ...map[string]any) map[string]any {
	return map[string]any{"seq": seq, "kind": "change", "issue": issue, "changes": changes}
}

func moved(field string, value any) map[string]any {
	return map[string]any{"field": field, "old": nil, "new": value}
}

func claimMoved(role string, state any) map[string]any {
	return map[string]any{"field": "claim", "role": role, "old": nil, "new": state}
}

func admissionMoved(seq int, block map[string]any) map[string]any {
	return map[string]any{"seq": seq, "kind": "admission", "admission": block}
}

func booted(seq int, schemaVersion int64, admissionCap int) map[string]any {
	return map[string]any{"seq": seq, "kind": "boot", "schemaVersion": schemaVersion, "settings": map[string]any{
		"project": "INFRA", "dispatch_url": "http://dispatch.internal.example", "admission_cap": admissionCap,
	}}
}

func daemonState(project string, stateSeq int, issues string) string {
	return fmt.Sprintf(`{"daemon":{"project":%[1]q,"schemaVersion":%[4]d,"stateSeq":%[2]d,"stateId":%[5]q,"stateRun":%[6]q},
		"settings":{"project":%[1]q,"dispatch_url":"http://dispatch.internal.example","admission_cap":2},
		"admission":{"cap":2,"active":["%[1]s-1"],"waiting":[],"trees":["%[1]s-1"],"blocked":[],"held":[]},
		"issues":{%[3]s}}`, project, stateSeq, issues, stateSchema, rigStateID, rigRun)
}

func planning(project string) string {
	return fmt.Sprintf(`"%[1]s-1":{"key":"%[1]s-1","phase":"planning","tree":"%[1]s-1","status":"doing",
		"slot":{"index":0,"admittedAt":"2026-11-18T16:00:00Z"},
		"architect":{"session":"s-0","state":"working"},
		"workers":{"planner":{"claim":{"session":"s-1","state":"working"},"rounds":1}}}`, project)
}

func currentValues(t *testing.T, database *store.Store, project string) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select issue_key || '/' || field, value::text from legion_current where project = $1`, project)
	if err != nil {
		t.Fatalf("read legion_current: %v", err)
	}
	defer rows.Close()
	values := map[string]string{}
	for rows.Next() {
		var field, value string
		if err := rows.Scan(&field, &value); err != nil {
			t.Fatalf("scan legion_current: %v", err)
		}
		values[field] = value
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read legion_current: %v", err)
	}
	return values
}

func history(t *testing.T, database *store.Store, project, issue, field string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select value::text from legion_observations
		where project = $1 and issue_key = $2 and field = $3 order by observed_at
	`, project, issue, field)
	if err != nil {
		t.Fatalf("read the history of %s/%s: %v", issue, field, err)
	}
	values, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the history of %s/%s: %v", issue, field, err)
	}
	return values
}

type readRecord struct {
	kind   string
	reason *string
	ok     bool
	error  *string
	bytes  int
	readAt time.Time
}

func (r readRecord) String() string {
	reason, failure := "", ""
	if r.reason != nil {
		reason = *r.reason
	}
	if r.error != nil {
		failure = *r.error
	}
	return fmt.Sprintf("{%s reason=%q ok=%v error=%q bytes=%d at=%s}", r.kind, reason, r.ok, failure, r.bytes, r.readAt.Format(time.RFC3339Nano))
}

func readRecords(t *testing.T, database *store.Store, project string) []readRecord {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select kind, reason, ok, error, bytes, read_at from legion_reads where project = $1 order by id
	`, project)
	if err != nil {
		t.Fatalf("read legion_reads: %v", err)
	}
	defer rows.Close()
	var listed []readRecord
	for rows.Next() {
		var row readRecord
		if err := rows.Scan(&row.kind, &row.reason, &row.ok, &row.error, &row.bytes, &row.readAt); err != nil {
			t.Fatalf("scan legion_reads: %v", err)
		}
		listed = append(listed, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read legion_reads: %v", err)
	}
	return listed
}

func requireWholeRead(t *testing.T, row readRecord, reason string, ok bool) {
	t.Helper()
	if row.kind != readKindRead || row.reason == nil || *row.reason != reason || row.ok != ok {
		t.Fatalf("legion_reads row = %s, want a whole read (kind %q) for reason %q with ok %v", row, readKindRead, reason, ok)
	}
}

type cursorRow struct {
	stateURL         string
	lastSeq          *int64
	readOwed         bool
	run              *string
	stateID          *string
	readReasons      []string
	readHolder       *int64
	readHolds        int
	previousStateID  *string
	previousStateURL *string
	foreignStateIDs  []string
	releasedHolders  []int64
}

func (r cursorRow) String() string {
	return fmt.Sprintf("{stateUrl=%q lastSeq=%s readOwed=%v readReasons=%v readHolder=%s readHolds=%d run=%s stateId=%s previousStateId=%s previousStateUrl=%s foreignStateIds=%v releasedHolders=%v}",
		r.stateURL, orNone(r.lastSeq), r.readOwed, r.readReasons, orNone(r.readHolder), r.readHolds, orNone(r.run), orNone(r.stateID), orNone(r.previousStateID),
		orNone(r.previousStateURL), r.foreignStateIDs, r.releasedHolders)
}

func cursorOf(t *testing.T, database *store.Store, project string) cursorRow {
	t.Helper()
	var row cursorRow
	if err := database.Pool.QueryRow(context.Background(),
		`select state_url, last_seq, read_owed, run, state_id, read_reasons, read_holder, read_holds, previous_state_id,
			previous_state_url, foreign_state_ids, released_holders
		from legion_event_cursors where project = $1`, project).Scan(
		&row.stateURL, &row.lastSeq, &row.readOwed, &row.run, &row.stateID, &row.readReasons, &row.readHolder, &row.readHolds,
		&row.previousStateID, &row.previousStateURL, &row.foreignStateIDs, &row.releasedHolders); err != nil {
		t.Fatalf("read the cursor of %s: %v", project, err)
	}
	return row
}

func requireLastSeq(t *testing.T, database *store.Store, project string, want int64) {
	t.Helper()
	if got := cursorOf(t, database, project).lastSeq; got == nil || *got != want {
		t.Fatalf("the cursor of %s is at %s, want %d", project, orNone(got), want)
	}
}

func (r *intakeRig) logRecords(msg string) []map[string]any {
	var records []map[string]any
	for line := range strings.Lines(r.logs.String()) {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) == nil && record["msg"] == msg {
			records = append(records, record)
		}
	}
	return records
}

func (r *intakeRig) awaitLogRecords(msg string, want int) []map[string]any {
	r.t.Helper()
	return testwait.Until(r.t, fmt.Sprintf("the rig's intakes to log at least %d %q lines (the last read is the ones logged)", want, msg),
		func() ([]map[string]any, bool) {
			records := r.logRecords(msg)
			return records, len(records) >= want
		})
}

func (r *intakeRig) awaitStartingRead(project string) {
	r.t.Helper()
	r.awaitWholeReads(1)
	reads := readRecords(r.t, r.database, project)
	if len(reads) == 0 {
		r.t.Fatalf("no whole read of %s is recorded", project)
	}
	requireWholeRead(r.t, reads[0], ReadReasonStart, true)
	lines := r.awaitLogRecords(wholeReadLine, 1)
	if line := lines[0]; line["level"] != "INFO" || line["project"] != project || line["reason"] != ReadReasonStart || line["ok"] != true {
		r.t.Fatalf("the starting read's line = %v, want INFO for project %s, reason %s and ok", line, project, ReadReasonStart)
	}
	r.clock.advance(ReadRetryAfter + time.Second)
}

func (r *intakeRig) requireWholeReadLines(project string, reasons ...string) []map[string]any {
	r.t.Helper()
	lines := r.awaitLogRecords(wholeReadLine, len(reasons))
	if len(lines) != len(reasons) {
		r.t.Fatalf("logged %d whole reads %v, want %d for %v", len(lines), lines, len(reasons), reasons)
	}
	for index, line := range lines {
		if line["level"] != "INFO" || line["project"] != project || line["reason"] != reasons[index] {
			r.t.Fatalf("whole read line %d = %v, want INFO for project %s and reason %s", index, line, project, reasons[index])
		}
		for _, attribute := range []string{"stateSeq", "bytes", "duration", "started"} {
			if _, present := line[attribute]; !present {
				r.t.Fatalf("whole read line %d = %v, want it to name %s", index, line, attribute)
			}
		}
		started, _ := line["started"].(string)
		if _, err := time.Parse(time.RFC3339Nano, started); err != nil {
			r.t.Fatalf("whole read line %d = %v, want its started a time: %v", index, line, err)
		}
	}
	return lines
}

func TestAnEventLeavesEveryFieldItDoesNotNameAsItWas(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	before := currentValues(t, rig.database, "INFRA")
	for _, field := range []string{"/admission", "/settings", "INFRA-1/phase", "INFRA-1/tree", "INFRA-1/slot", "INFRA-1/claim.architect", "INFRA-1/claim.planner"} {
		if _, observed := before[field]; !observed {
			t.Fatalf("the starting read observed %v, want %s among them", before, field)
		}
	}
	rows := len(observations(t, rig.database, "INFRA"))

	rig.publish("INFRA", change(11, "INFRA-1", moved("phase", "implementing")))
	rig.publish("INFRA", change(12, "INFRA-1", claimMoved("planner", nil), claimMoved("implementer", "launching")))
	rig.publish("INFRA", admissionMoved(13, map[string]any{"cap": 3, "active": []string{"INFRA-1"}, "waiting": []string{}, "held": []string{}}))
	rig.settled()

	want := maps.Clone(before)
	want["INFRA-1/phase"] = `"implementing"`
	want["INFRA-1/claim.planner"] = `null`
	want["INFRA-1/claim.implementer"] = `"launching"`
	want["/admission"] = `{"cap": 3, "active": ["INFRA-1"]}`
	if after := currentValues(t, rig.database, "INFRA"); !maps.Equal(after, want) {
		t.Errorf("legion_current = %v, want %v: each event moves the fields it names and leaves the tree, the slot, the architect's claim and the settings as the read left them", after, want)
	}
	if written := len(observations(t, rig.database, "INFRA")) - rows; written != 4 {
		t.Errorf("the three messages wrote %d rows, want 4: one per field they name", written)
	}
	if served := daemon.served(); served != 1 {
		t.Errorf("the daemon served %d reads, want the starting one alone", served)
	}
}

func TestEachAppliedBatchRecordsAReadAtItsNewestEvent(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")

	first := rig.publish("INFRA", change(11, "INFRA-1", moved("phase", "implementing")), change(12, "INFRA-1", moved("slot", nil)))
	rig.settled()
	second := rig.publish("INFRA", change(13, "INFRA-1", moved("phase", "testing")))
	rig.settled()

	reads := readRecords(t, rig.database, "INFRA")
	if len(reads) != 3 {
		t.Fatalf("legion_reads = %v, want the starting read and one row per message", reads)
	}
	requireWholeRead(t, reads[0], ReadReasonStart, true)
	for index, at := range []time.Time{first, second} {
		row := reads[index+1]
		if row.kind != readKindEvents || row.reason != nil || !row.ok || row.error != nil || row.bytes == 0 || !row.readAt.Equal(at) {
			t.Errorf("legion_reads row %d = %s, want an `events` row at %s with its bytes and no reason", index+1, row, at.Format(time.RFC3339Nano))
		}
	}
	var observedAt time.Time
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select observed_at from legion_current where project = 'INFRA' and issue_key = 'INFRA-1' and field = 'slot'
	`).Scan(&observedAt); err != nil {
		t.Fatalf("read the slot's newest row: %v", err)
	}
	if !observedAt.Equal(first) {
		t.Errorf("the slot released at %s is observed at %s, want the message's at", first.Format(time.RFC3339Nano), observedAt.Format(time.RFC3339Nano))
	}
	requireLastSeq(t, rig.database, "INFRA", 13)
}

func TestEachAppliedBatchWakesTheProjectsBoard(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	announced := announcements(t, rig.database, "INFRA")

	rig.start()
	announced("the starting read")
	rig.awaitStartingRead("INFRA")
	rig.publish("INFRA", change(11, "INFRA-1", moved("phase", "implementing")))
	announced("a batch of state events")
	rig.publish("INFRA", change(12, "INFRA-1", claimMoved("planner", "idle")))
	announced("a second batch")
}

func TestAStoppedIntakeReplaysWhatItMissed(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	rig.publish("INFRA", change(11, "INFRA-1", moved("phase", "implementing")))
	rig.settled()

	rig.stop()
	rig.publish("INFRA", change(12, "INFRA-1", moved("phase", "testing")))
	rig.publish("INFRA", change(13, "INFRA-1", claimMoved("tester", "working")))
	if phase := currentValues(t, rig.database, "INFRA")["INFRA-1/phase"]; phase != `"implementing"` {
		t.Fatalf("the phase is %s with no intake running, want the implementing the running one applied", phase)
	}

	rig.start()
	rig.settled()
	if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); !slices.Equal(got, []string{`"planning"`, `"implementing"`, `"testing"`}) {
		t.Errorf("the phase's history is %v, want the read's, then each message's in order", got)
	}
	if claim := currentValues(t, rig.database, "INFRA")["INFRA-1/claim.tester"]; claim != `"working"` {
		t.Errorf("the tester's claim is %q, want the missed message's working", claim)
	}
	requireLastSeq(t, rig.database, "INFRA", 13)
	if served := daemon.served(); served != 1 {
		t.Errorf("the daemon served %d reads, want the starting one alone: the second take-over has the cursor to start from", served)
	}
	rig.requireWholeReadLines("INFRA", ReadReasonStart)
}

func TestAGapTheStreamNoLongerHoldsMakesOneWholeRead(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")

	daemon.serves(daemonState("INFRA", 15, strings.Replace(planning("INFRA"), `"planning"`, `"reviewing"`, 1)))
	rig.publish("INFRA", change(14, "INFRA-1", moved("phase", "testing")), change(15, "INFRA-1", moved("phase", "reviewing")))
	rig.settled()

	if served := daemon.served(); served != 2 {
		t.Fatalf("the daemon served %d reads, want the starting one and one for the gap", served)
	}
	reads := readRecords(t, rig.database, "INFRA")
	if len(reads) != 2 {
		t.Fatalf("legion_reads = %v, want the starting read and the gap's, and no batch: the message is at or below the read's sequence", reads)
	}
	requireWholeRead(t, reads[1], ReadReasonGap, true)
	requireLastSeq(t, rig.database, "INFRA", 15)
	lines := rig.requireWholeReadLines("INFRA", ReadReasonStart, ReadReasonGap)
	if lines[1]["stateSeq"] != float64(15) {
		t.Errorf("the gap's read logged stateSeq %v, want 15", lines[1]["stateSeq"])
	}

	rig.publish("INFRA", change(16, "INFRA-1", moved("phase", "accepting")))
	rig.settled()
	if phase := currentValues(t, rig.database, "INFRA")["INFRA-1/phase"]; phase != `"accepting"` {
		t.Errorf("the phase after the gap is %s, want the next message's accepting", phase)
	}
	if served := daemon.served(); served != 2 {
		t.Errorf("the daemon served %d reads, want no more once the gap was read", served)
	}
}

func TestAWholeReadAfterEventsAheadOfDispatchsClockIsTheNewestState(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")

	ahead := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	rig.publishOf("INFRA", rig.run, ahead,
		change(11, "INFRA-1", moved("phase", "implementing"), claimMoved("planner", "idle")))
	latest := ahead.Add(time.Second)
	rig.publishOf("INFRA", rig.run, latest, change(12, "INFRA-1", claimMoved("architect", "idle")))
	rig.settled()
	if current := currentValues(t, rig.database, "INFRA"); current["INFRA-1/phase"] != `"implementing"` ||
		current["INFRA-1/claim.planner"] != `"idle"` || current["INFRA-1/claim.architect"] != `"idle"` {
		t.Fatalf("legion_current after the events = %v, want their implementing and idle claims", current)
	}

	daemon.serves(daemonState("INFRA", 15, `"INFRA-1":{"key":"INFRA-1","phase":"reviewing","tree":"INFRA-1",
		"slot":{"index":0},"architect":{"session":"s-0","state":"working"}}`))
	rig.publishOf("INFRA", rig.run, latest.Add(time.Second),
		change(14, "INFRA-1", moved("phase", "testing")), change(15, "INFRA-1", moved("phase", "reviewing")))
	rig.settled()
	reads := readRecords(t, rig.database, "INFRA")
	requireWholeRead(t, reads[len(reads)-1], ReadReasonGap, true)
	var phaseChangedAt time.Time
	if err := rig.database.Pool.QueryRow(t.Context(), `select changed_at from legion_current where project='INFRA' and issue_key='INFRA-1' and field='phase'`).Scan(&phaseChangedAt); err != nil {
		t.Fatal(err)
	}
	if !phaseChangedAt.Equal(reads[len(reads)-1].readAt) {
		t.Errorf("whole-read phase changed_at %s, want read's own moment %s; synthetic ordering must not become phase age", phaseChangedAt.Format(time.RFC3339Nano), reads[len(reads)-1].readAt.Format(time.RFC3339Nano))
	}
	if readAt := reads[len(reads)-1].readAt; !readAt.Before(ahead) {
		t.Fatalf("the gap's read is recorded at %s, want its own time on Dispatch's clock, before the events' %s",
			readAt.Format(time.RFC3339Nano), ahead.Format(time.RFC3339Nano))
	}

	current, err := ReadCurrent(t.Context(), rig.database.Pool, "INFRA")
	if err != nil {
		t.Fatalf("read the current state: %v", err)
	}
	newest := map[string]string{}
	for _, one := range current.Newest {
		newest[one.IssueKey+"/"+one.Field] = string(one.Value)
	}
	if phase := newest["INFRA-1/phase"]; phase != `"reviewing"` {
		t.Errorf("ReadCurrent's phase is %s, want the whole read's reviewing: the read is newer than the events whatever their clock says", phase)
	}
	if claim, held := newest["INFRA-1/claim.planner"]; held {
		t.Errorf("ReadCurrent holds the planner's claim %s, want none: the whole read no longer carries it", claim)
	}
	if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); !slices.Equal(got, []string{`"planning"`, `"implementing"`, `"reviewing"`}) {
		t.Errorf("the phase's history is %v, want the starting read's, the event's, then the gap's read's", got)
	}

	written := map[string]time.Time{}
	for _, row := range observedRows(t, rig.database, "INFRA") {
		if row.at.After(latest) {
			written[row.issue+"/"+row.field] = row.at
		}
	}
	moment := latest.Add(time.Microsecond)
	if len(written) != 3 {
		t.Errorf("the gap's read wrote %v after the events, want the phase and the two claims", written)
	}
	for field, at := range written {
		if !at.Equal(moment) {
			t.Errorf("the gap's read wrote %s at %s, want every row of the read at %s, 1 µs after the project's newest row",
				field, at.Format(time.RFC3339Nano), moment.Format(time.RFC3339Nano))
		}
	}
}

func TestAStateEventBehindDispatchsClockChangesItsFieldAtTheMessagesAt(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")

	behind := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	rig.publishOf("INFRA", rig.run, behind, change(11, "INFRA-1", moved("phase", "implementing")))
	rig.settled()
	var observedAt, changedAt time.Time
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select observed_at, changed_at from legion_current where project = 'INFRA' and issue_key = 'INFRA-1' and field = $1
	`, FieldPhase).Scan(&observedAt, &changedAt); err != nil {
		t.Fatalf("read INFRA-1's phase row: %v", err)
	}
	if !changedAt.Equal(behind) || !observedAt.After(behind) {
		t.Fatalf("INFRA-1's phase observed at %s, changed at %s, want changed at the message's at %s and observed after it, after the starting read",
			observedAt.Format(time.RFC3339Nano), changedAt.Format(time.RFC3339Nano), behind.Format(time.RFC3339Nano))
	}
	current, err := ReadCurrent(t.Context(), rig.database.Pool, "INFRA")
	if err != nil {
		t.Fatalf("read the current state: %v", err)
	}
	for _, one := range current.Newest {
		if one.IssueKey == "INFRA-1" && one.Field == FieldPhase && (string(one.Value) != `"implementing"` || !one.ChangedAt.Equal(behind)) {
			t.Errorf("ReadCurrent's phase is %s changed at %s, want implementing changed at the message's at %s",
				one.Value, one.ChangedAt.Format(time.RFC3339Nano), behind.Format(time.RFC3339Nano))
		}
	}
}

func TestAWholeReadsFirstSightOfAnIssueAfterAnEventAheadOfDispatchsClockChangesAtTheReadsTime(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")

	ahead := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	rig.publishOf("INFRA", rig.run, ahead, change(11, "INFRA-1", moved("phase", "implementing")))
	rig.settled()

	daemon.serves(daemonState("INFRA", 13, `"INFRA-1":{"key":"INFRA-1","phase":"testing","tree":"INFRA-1"},
		"INFRA-2":{"key":"INFRA-2","phase":"planning","tree":"INFRA-2"}`))
	rig.publishOf("INFRA", rig.run, ahead.Add(time.Second), change(13, "INFRA-1", moved("phase", "testing")))
	rig.settled()
	reads := readRecords(t, rig.database, "INFRA")
	requireWholeRead(t, reads[len(reads)-1], ReadReasonGap, true)
	readAt := reads[len(reads)-1].readAt
	if !readAt.Before(ahead) {
		t.Fatalf("the gap's read is recorded at %s, want its own time on Dispatch's clock, before the event's %s",
			readAt.Format(time.RFC3339Nano), ahead.Format(time.RFC3339Nano))
	}

	var observedAt, changedAt time.Time
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select observed_at, changed_at from legion_current where project = 'INFRA' and issue_key = 'INFRA-2' and field = $1
	`, FieldPhase).Scan(&observedAt, &changedAt); err != nil {
		t.Fatalf("read INFRA-2's phase row: %v", err)
	}
	if !observedAt.After(ahead) || !changedAt.Equal(readAt) {
		t.Fatalf("INFRA-2's first phase row observed at %s, changed at %s, want observed after the event's %s and changed at the read's own %s",
			observedAt.Format(time.RFC3339Nano), changedAt.Format(time.RFC3339Nano), ahead.Format(time.RFC3339Nano), readAt.Format(time.RFC3339Nano))
	}
	current, err := ReadCurrent(t.Context(), rig.database.Pool, "INFRA")
	if err != nil {
		t.Fatalf("read the current state: %v", err)
	}
	found := false
	for _, one := range current.Newest {
		if one.IssueKey == "INFRA-2" && one.Field == FieldPhase {
			found = true
			if string(one.Value) != `"planning"` || !one.ChangedAt.Equal(readAt) {
				t.Errorf("ReadCurrent's INFRA-2 phase is %s changed at %s, want planning changed at the read's own %s",
					one.Value, one.ChangedAt.Format(time.RFC3339Nano), readAt.Format(time.RFC3339Nano))
			}
		}
	}
	if !found {
		t.Fatal("ReadCurrent holds no phase of INFRA-2")
	}
}

func TestABootThatDoesNotFollowMakesOneWholeRead(t *testing.T) {
	t.Parallel()
	const otherRun = "a7d1c0e2-6b8f-4c3a-9e51-0f2b8d4c6a19"
	for _, tc := range []struct {
		name     string
		before   func(rig *intakeRig)
		boot     func(rig *intakeRig)
		stateSeq int
		reason   string
	}{
		{
			name:     "a boot past the next sequence",
			boot:     func(rig *intakeRig) { rig.publish("INFRA", booted(13, stateSchema, 2)) },
			stateSeq: 13, reason: ReadReasonBoot,
		},
		{
			name: "a boot at or below the cursor under another run",
			before: func(rig *intakeRig) {
				rig.publish("INFRA", change(11, "INFRA-1", moved("phase", "implementing")))
			},
			boot: func(rig *intakeRig) {
				rig.publishIn("INFRA", otherRun, rigStateID, time.Now().UTC().Truncate(time.Microsecond), false, booted(4, stateSchema, 2))
			},
			stateSeq: 4, reason: ReadReasonBoot,
		},
		{
			name:     "a boot whose schema version is not the starting point's",
			boot:     func(rig *intakeRig) { rig.publish("INFRA", booted(11, stateSchema+1, 2)) },
			stateSeq: 11, reason: ReadReasonSchema,
		},
		{
			name:     "a boot that follows",
			boot:     func(rig *intakeRig) { rig.publish("INFRA", booted(11, stateSchema, 3)) },
			stateSeq: 11,
		},
		{
			name: "a boot that follows under another run than the cursor's",
			before: func(rig *intakeRig) {
				rig.publish("INFRA", change(11, "INFRA-1", moved("phase", "implementing")))
			},
			boot: func(rig *intakeRig) {
				rig.publishIn("INFRA", otherRun, rigStateID, time.Now().UTC().Truncate(time.Microsecond), false, booted(12, stateSchema, 3))
			},
			stateSeq: 12,
		},
		{
			name: "a boot replayed under the cursor's own run",
			before: func(rig *intakeRig) {
				rig.publish("INFRA", booted(11, stateSchema, 3))
				rig.publish("INFRA", change(12, "INFRA-1", moved("phase", "implementing")))
			},
			boot:     func(rig *intakeRig) { rig.publish("INFRA", booted(11, stateSchema, 3)) },
			stateSeq: 12,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newIntakeRig(t)
			daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
			seedLegionProject(t, rig.database, "INFRA", daemon.URL)
			rig.start()
			rig.awaitStartingRead("INFRA")
			if tc.before != nil {
				tc.before(rig)
				rig.settled()
			}
			daemon.serves(daemonState("INFRA", tc.stateSeq, planning("INFRA")))
			tc.boot(rig)
			rig.settled()

			reads := readRecords(t, rig.database, "INFRA")
			wholeReads := 0
			for _, row := range reads {
				if row.kind == readKindRead {
					wholeReads++
				}
			}
			if tc.reason == "" {
				if served := daemon.served(); served != 1 || wholeReads != 1 {
					t.Fatalf("the daemon served %d reads and legion_reads holds %v, want the starting read alone: the boot follows", served, reads)
				}
				if settings := currentValues(t, rig.database, "INFRA")["/settings"]; !strings.Contains(settings, `"admission_cap": 3`) {
					t.Errorf("the settings are %s, want the boot's", settings)
				}
				requireLastSeq(t, rig.database, "INFRA", int64(tc.stateSeq))
				rig.requireWholeReadLines("INFRA", ReadReasonStart)
				return
			}
			if served := daemon.served(); served != 2 || wholeReads != 2 {
				t.Fatalf("the daemon served %d reads and legion_reads holds %v, want the starting read and one for the boot", served, reads)
			}
			requireWholeRead(t, reads[len(reads)-1], tc.reason, true)
			requireLastSeq(t, rig.database, "INFRA", int64(tc.stateSeq))
			lines := rig.requireWholeReadLines("INFRA", ReadReasonStart, tc.reason)
			if lines[1]["stateSeq"] != float64(tc.stateSeq) {
				t.Errorf("the boot's read logged stateSeq %v, want %d", lines[1]["stateSeq"], tc.stateSeq)
			}
		})
	}
}

func TestANewBootRechecksGenerationWithAnUnchangedSchema(t *testing.T) {
	t.Parallel()
	const project, field = "INFRA", "INFRA-1/generation"
	const oldRun, currentRun = "a7d1c0e2-6b8f-4c3a-9e51-0f2b8d4c6a19", "9e3c5a71-2f4d-4b86-a0c9-6d1e8b7f3a52"
	const observed = `"INFRA-1":{"phase":"verifying","generation":1}`
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState(project, 10, observed))
	seedLegionProject(t, rig.database, project, daemon.URL)
	rig.start()
	rig.awaitStartingRead(project)

	requireGeneration := func(want string) {
		t.Helper()
		if got := currentValues(t, rig.database, project)[field]; got != want {
			t.Errorf("current generation = %q, want %q", got, want)
		}
	}
	requireGeneration("1")
	release := daemon.holds(t)
	daemon.serves(strings.Replace(daemonState(project, 11, `"INFRA-1":{"phase":"verifying"}`), rigRun, oldRun, 1))
	rig.publishIn(project, oldRun, rigStateID, rig.clock.Now(), false, booted(11, stateSchema, 2))
	finished := rig.finishedThrough(rig.lastStreamSeq())
	rig.waitFor(20*time.Second, func() bool { return daemon.served() == 2 || finished() },
		func() string { return "the earlier daemon's new boot neither requested a whole read nor finished" })
	if daemon.served() != 2 {
		t.Errorf("the earlier daemon's new boot did not request a whole read")
	}
	requireGeneration("null")
	release()
	rig.settled()
	requireGeneration("null")

	rig.clock.advance(ReadRetryAfter + time.Second)
	daemon.serves(strings.Replace(daemonState(project, 12, observed), rigRun, currentRun, 1))
	rig.publishIn(project, currentRun, rigStateID, rig.clock.Now(), false, booted(12, stateSchema, 2))
	rig.settled()
	if daemon.served() != 3 {
		t.Errorf("the current daemon's new boot did not request a whole read")
	}
	requireGeneration("1")
}

// If this test fails because it is brittle, delete it.
func TestABootOfTheRunTheStartingReadServedMakesNoRead(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	rows := observations(t, rig.database, "INFRA")

	rig.publish("INFRA", booted(10, stateSchema, 3))
	rig.settled()

	reads := readRecords(t, rig.database, "INFRA")
	if served := daemon.served(); served != 1 || len(reads) != 1 {
		t.Fatalf("the daemon served %d reads and legion_reads holds %v, want the starting read alone: the boot is one the read already holds", served, reads)
	}
	requireWholeRead(t, reads[0], ReadReasonStart, true)
	if after := observations(t, rig.database, "INFRA"); !slices.Equal(after, rows) {
		t.Errorf("observations = %v, want the starting read's %v alone", after, rows)
	}
	requireLastSeq(t, rig.database, "INFRA", 10)
	if run := cursorOf(t, rig.database, "INFRA").run; run == nil || *run != rig.run {
		t.Errorf("the cursor follows the run %s, want %s, the run that served the starting read", orNone(run), rig.run)
	}
	if line := rig.requireWholeReadLines("INFRA", ReadReasonStart)[0]; line["stateRun"] != rig.run {
		t.Errorf("the starting read's line = %v, want it to name the run that served it, %s", line, rig.run)
	}
}

// If this test fails because it is brittle, delete it.
func TestABootOfAnotherRunAtOrBelowTheStartingReadMakesOneRead(t *testing.T) {
	t.Parallel()
	const restoredRun = "9e3c5a71-2f4d-4b86-a0c9-6d1e8b7f3a52"
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")

	implementing := strings.Replace(planning("INFRA"), `"planning"`, `"implementing"`, 1)
	daemon.serves(strings.Replace(daemonState("INFRA", 10, implementing), rigRun, restoredRun, 1))
	rig.publishIn("INFRA", restoredRun, rigStateID, time.Now().UTC().Truncate(time.Microsecond), false, booted(10, stateSchema, 2))
	rig.settled()

	reads := readRecords(t, rig.database, "INFRA")
	if served := daemon.served(); served != 2 || len(reads) != 2 {
		t.Fatalf("the daemon served %d reads and legion_reads holds %v, want the starting read and one for the boot", served, reads)
	}
	requireWholeRead(t, reads[1], ReadReasonBoot, true)
	requireLastSeq(t, rig.database, "INFRA", 10)
	if phase := currentValues(t, rig.database, "INFRA")["INFRA-1/phase"]; phase != `"implementing"` {
		t.Errorf("INFRA-1's phase is %s, want the implementing the boot's read found", phase)
	}
	if run := cursorOf(t, rig.database, "INFRA").run; run == nil || *run != restoredRun {
		t.Errorf("the cursor follows the run %s, want %s, the run that served the boot's read", orNone(run), restoredRun)
	}
	if line := rig.requireWholeReadLines("INFRA", ReadReasonStart, ReadReasonBoot)[1]; line["stateRun"] != restoredRun {
		t.Errorf("the boot's read's line = %v, want it to name the run that served it, %s", line, restoredRun)
	}
}

func TestAnEventAtOrBelowTheReadsSequenceWritesNothing(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	rows := observations(t, rig.database, "INFRA")

	rig.publish("INFRA", change(9, "INFRA-1", moved("phase", "admitted")), change(10, "INFRA-1", moved("phase", "planning"), moved("slot", nil)))
	rig.publish("INFRA", change(10, "INFRA-1", moved("phase", "implementing")))
	rig.settled()

	if after := observations(t, rig.database, "INFRA"); !slices.Equal(after, rows) {
		t.Errorf("observations = %v, want the starting read's %v alone", after, rows)
	}
	if reads := readRecords(t, rig.database, "INFRA"); len(reads) != 1 {
		t.Errorf("legion_reads = %v, want the starting read alone", reads)
	}
	requireLastSeq(t, rig.database, "INFRA", 10)
	if served := daemon.served(); served != 1 {
		t.Errorf("the daemon served %d reads, want the starting one alone", served)
	}
}

func TestAProjectWithoutAStartingPointIsReadOnceAndNothingReadsItAgain(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	infra := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	linux := newFakeDaemon(t, daemonState("LINUX", 20, planning("LINUX")))
	seedLegionProject(t, rig.database, "INFRA", infra.URL)
	seedProject(t, rig.database, "LINUX")
	actor := model.Actor{Kind: "user", ID: "alice@example.com"}

	rig.start()
	rig.awaitStartingRead("INFRA")
	for seq := 11; seq <= 13; seq++ {
		rig.publish("INFRA", change(seq, "INFRA-1", moved("slot", seq-10)))
	}
	rig.settled()

	if _, err := PutSettings(t.Context(), rig.database.Pool, "LINUX", linux.URL, actor); err != nil {
		t.Fatalf("set LINUX's daemon: %v", err)
	}
	rig.wakeUp()
	rig.awaitWholeReads(2)
	rig.publish("LINUX", change(21, "LINUX-1", moved("phase", "implementing")))
	rig.publish("LINUX", change(22, "LINUX-1", moved("phase", "testing")))
	rig.settled()

	infra.serves(daemonState("INFRA", 13, planning("INFRA")))
	if _, err := PutSettings(t.Context(), rig.database.Pool, "INFRA", infra.URL, actor); err != nil {
		t.Fatalf("set INFRA's daemon again: %v", err)
	}
	if c := cursorOf(t, rig.database, "INFRA"); c.lastSeq != nil || c.stateID != nil || c.readOwed || c.readHolder != nil {
		t.Fatalf("INFRA's cursor after the PUT of the same URL is %s, want no sequence, no store, nothing owed and no holder", c)
	}
	rig.wakeUp()
	rig.awaitWholeReads(3)

	rig.intake.SettingsChanged(t.Context())
	rig.publish("INFRA", change(14, "INFRA-1", moved("phase", "implementing")))
	rig.publish("LINUX", change(23, "LINUX-1", moved("phase", "reviewing")))
	rig.settled()

	if served := infra.served(); served != 2 {
		t.Errorf("INFRA's daemon served %d reads, want two: the first creation's and the PUT's", served)
	}
	if served := linux.served(); served != 1 {
		t.Errorf("LINUX's daemon served %d reads, want one: its new setting's", served)
	}
	infraReads, linuxReads := readRecords(t, rig.database, "INFRA"), readRecords(t, rig.database, "LINUX")
	var wholeReads []readRecord
	for _, row := range slices.Concat(infraReads, linuxReads) {
		if row.kind == readKindRead {
			wholeReads = append(wholeReads, row)
		}
	}
	if len(wholeReads) != 3 {
		t.Fatalf("whole reads = %v, want three", wholeReads)
	}
	for _, row := range wholeReads {
		requireWholeRead(t, row, ReadReasonStart, true)
	}
	if phase := currentValues(t, rig.database, "LINUX")["LINUX-1/phase"]; phase != `"reviewing"` {
		t.Errorf("LINUX's phase is %s, want its last message's reviewing", phase)
	}
	requireLastSeq(t, rig.database, "INFRA", 14)
	requireLastSeq(t, rig.database, "LINUX", 23)
	lines := rig.awaitLogRecords(wholeReadLine, 3)
	var projects []string
	for _, line := range lines {
		if line["reason"] != ReadReasonStart || line["level"] != "INFO" {
			t.Errorf("whole read line %v, want INFO with reason %s", line, ReadReasonStart)
		}
		projects = append(projects, fmt.Sprint(line["project"]))
	}
	if want := []string{"INFRA", "LINUX", "INFRA"}; !slices.Equal(projects, want) {
		t.Errorf("whole reads logged for %v, want %v", projects, want)
	}
}

func TestAFailedWholeReadIsTriedAgainAtTheNextMessageAndNoSooner(t *testing.T) {
	t.Parallel()
	issue := planning("INFRA")
	for _, tc := range []struct {
		name     string
		state    string
		status   int
		failure  string
		observed bool
	}{
		{
			name: "a state with no stateSeq",
			state: `{"daemon":{"project":"INFRA","schemaVersion":20261117000000},
				"settings":{"dispatch_url":"http://dispatch.internal.example"},"issues":{` + issue + `}}`,
			failure: ErrNoStateSeq.Error(), observed: true,
		},
		{
			name:    "a state whose stateSeq is 0",
			state:   daemonState("INFRA", 0, issue),
			failure: ErrStateSeqZero.Error(), observed: true,
		},
		{
			name:    "a state whose settings carry no dispatch_url",
			state:   strings.Replace(daemonState("INFRA", 4, issue), `"dispatch_url":"http://dispatch.internal.example",`, ``, 1),
			failure: ErrNoDispatchURL.Error(), observed: true,
		},
		{
			name:    "a state whose daemon block serves no stateId",
			state:   strings.Replace(daemonState("INFRA", 4, issue), `,"stateId":"`+rigStateID+`"`, ``, 1),
			failure: ErrNoStateID.Error(), observed: true,
		},
		{
			name:    "a state of another project",
			state:   strings.Replace(daemonState("INFRA", 4, issue), `"daemon":{"project":"INFRA"`, `"daemon":{"project":"LINUX"`, 1),
			failure: ErrStateOfAnotherProject.Error(),
		},
		{
			name:    "a daemon that refuses",
			status:  http.StatusServiceUnavailable,
			failure: ErrUnavailable.Error(),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newIntakeRig(t)
			daemon := newFakeDaemon(t, tc.state)
			if tc.status != 0 {
				daemon.refuses(tc.status)
			}
			seedLegionProject(t, rig.database, "INFRA", daemon.URL)
			rig.start()
			rig.awaitWholeReads(1)

			reads := readRecords(t, rig.database, "INFRA")
			requireWholeRead(t, reads[0], ReadReasonStart, false)
			if reads[0].error == nil || !strings.Contains(*reads[0].error, tc.failure) {
				t.Fatalf("the failed read's error is %v, want it to name %q", reads[0].error, tc.failure)
			}
			phase, observed := currentValues(t, rig.database, "INFRA")["INFRA-1/phase"]
			if observed != tc.observed || (observed && phase != `"planning"`) {
				t.Fatalf("after the failed read the phase is %q (observed %v), want observed %v", phase, observed, tc.observed)
			}
			if current := cursorOf(t, rig.database, "INFRA"); !current.readOwed || current.lastSeq != nil {
				t.Fatalf("the cursor after the failed read is %+v, want a read owed and no sequence", current)
			}
			line := rig.requireWholeReadLines("INFRA", ReadReasonStart)[0]
			if line["ok"] != false || !strings.Contains(fmt.Sprint(line["error"]), tc.failure) {
				t.Fatalf("the failed read's line is %v, want ok false and its error", line)
			}

			before := currentValues(t, rig.database, "INFRA")
			rig.clock.advance(ReadRetryAfter / 2)
			rig.intake.SettingsChanged(t.Context())
			first := rig.withholdOf(rig.lastStreamSeq() + 1)
			rig.publish("INFRA", change(5, "INFRA-1", moved("phase", "implementing")))
			rig.settledHolding(1)
			if _, due := first.await(); due.Before(lastReadStartedAt(t, rig, "INFRA").Add(ReadRetryAfter)) {
				t.Errorf("the first message went back until %s on the intake's clock, want until the read is due, ReadRetryAfter after the failed read began at %s",
					due.Format(time.RFC3339Nano), lastReadStartedAt(t, rig, "INFRA").Format(time.RFC3339Nano))
			}
			rig.publish("INFRA", change(6, "INFRA-1", claimMoved("planner", "idle")))
			rig.settledHolding(1)
			if served := daemon.served(); served != 1 {
				t.Fatalf("the daemon served %d reads inside a minute of the failed one, want none more", served)
			}
			if after := currentValues(t, rig.database, "INFRA"); !maps.Equal(after, before) {
				t.Fatalf("legion_current while the cursor holds no store = %v, want the failed read's %v: no message is applied", after, before)
			}
			if current := cursorOf(t, rig.database, "INFRA"); !current.readOwed || current.lastSeq != nil || current.stateID != nil {
				t.Fatalf("the cursor is %+v, want no sequence, no store and the read still owed", current)
			}
			if drops := rig.awaitLogRecords(noStoreLine, 1); len(drops) != 1 || drops[0]["project"] != "INFRA" || drops[0]["seq"] != float64(6) {
				t.Fatalf("the drops logged = %v, want one naming INFRA and the second message's sequence: the first went back to the stream", drops)
			}
			if held := rig.logRecords(heldLine); len(held) != 1 || held[0]["seq"] != float64(5) || held[0]["delivery"] != float64(1) {
				t.Fatalf("the messages sent back = %v, want the first message once, at its first delivery", held)
			}

			daemon.serves(daemonState("INFRA", 7, strings.Replace(issue, `"planning"`, `"testing"`, 1)))
			rig.clock.advance(ReadRetryAfter/2 + time.Second)
			rig.publish("INFRA", change(7, "INFRA-1", moved("phase", "testing")))
			rig.settledHolding(1)
			if served := daemon.served(); served != 2 {
				t.Fatalf("the daemon served %d reads, want one more once the minute had passed", served)
			}
			reads = readRecords(t, rig.database, "INFRA")
			requireWholeRead(t, reads[len(reads)-1], ReadReasonRetry, true)
			if current := cursorOf(t, rig.database, "INFRA"); current.readOwed || current.lastSeq == nil || *current.lastSeq != 7 {
				t.Fatalf("the cursor after the good read is %+v, want it at the read's 7 and nothing owed", current)
			}
			rig.requireWholeReadLines("INFRA", ReadReasonStart, ReadReasonRetry)
		})
	}
}

func TestAMessageForAProjectWithNoSettingIsDropped(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	seedProject(t, rig.database, "LINUX")
	rig.start()
	rig.publish("LINUX", change(1, "LINUX-1", moved("phase", "planning")))
	rig.publish("GHOST", change(1, "GHOST-1", moved("phase", "planning")))
	rig.publish("LINUX", change(2, "LINUX-1", moved("phase", "implementing")))
	rig.publish("LINUX", change(3, "LINUX-1", moved("phase", "testing")))
	rig.settled()

	for _, project := range []string{"LINUX", "GHOST"} {
		if rows := observations(t, rig.database, project); len(rows) != 0 {
			t.Errorf("%s's observations = %v, want none", project, rows)
		}
		if reads := readRecords(t, rig.database, project); len(reads) != 0 {
			t.Errorf("%s's legion_reads = %v, want none", project, reads)
		}
	}
	var cursors int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from legion_event_cursors`).Scan(&cursors); err != nil {
		t.Fatalf("count the cursors: %v", err)
	}
	if cursors != 0 {
		t.Errorf("%d cursors, want none", cursors)
	}

	logged := func() map[string]int {
		counts := map[string]int{}
		for _, line := range rig.logRecords(droppedLine) {
			counts[fmt.Sprint(line["project"])]++
		}
		return counts
	}
	var counts map[string]int
	rig.waitFor(5*time.Second, func() bool {
		counts = logged()
		return counts["LINUX"] > 0 && counts["GHOST"] > 0
	}, func() string { return fmt.Sprintf("drops logged %v, want LINUX and GHOST", counts) })
	if want := map[string]int{"LINUX": 1, "GHOST": 1}; !maps.Equal(counts, want) {
		t.Fatalf("drops logged %v, want %v: one line per project inside dropLogEvery", counts, want)
	}

	rig.clock.advance(dropLogEvery)
	rig.publish("LINUX", change(4, "LINUX-1", moved("phase", "reviewing")))
	rig.settled()
	rig.waitFor(5*time.Second, func() bool {
		counts = logged()
		return counts["LINUX"] >= 2
	}, func() string {
		return fmt.Sprintf("drops logged %v, want a second LINUX line once dropLogEvery passed", counts)
	})
	if want := map[string]int{"LINUX": 2, "GHOST": 1}; !maps.Equal(counts, want) {
		t.Errorf("drops logged %v, want %v", counts, want)
	}
	rig.intake.mu.Lock()
	var remembered []string
	for key := range rig.intake.reported {
		if key.line == droppedLine {
			remembered = append(remembered, key.project)
		}
	}
	rig.intake.mu.Unlock()
	slices.Sort(remembered)
	if !slices.Equal(remembered, []string{"LINUX"}) {
		t.Errorf("the intake remembers the drops of %v, want LINUX alone: GHOST's entry is older than dropLogEvery", remembered)
	}
}

func TestTheIntakePrunesTheReadsAtMostOnceAnHour(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	aged := func() int64 {
		t.Helper()
		var id int64
		if err := rig.database.Pool.QueryRow(t.Context(), `
			insert into legion_reads (project, read_at, ok, bytes) values ('INFRA', $1, true, 1) returning id
		`, time.Now().Add(-ReadRetention-time.Hour)).Scan(&id); err != nil {
			t.Fatalf("write a read past the retention: %v", err)
		}
		return id
	}
	held := func(id int64) bool {
		t.Helper()
		var exists bool
		if err := rig.database.Pool.QueryRow(t.Context(),
			`select exists (select 1 from legion_reads where id = $1)`, id).Scan(&exists); err != nil {
			t.Fatalf("read legion_reads: %v", err)
		}
		return exists
	}
	prunedBy := func(id int64, what string) {
		t.Helper()
		rig.waitFor(10*time.Second, func() bool { return !held(id) }, func() string {
			return fmt.Sprintf("the read past the retention is still held after %s, want it pruned", what)
		})
	}

	first := aged()
	rig.publish("INFRA", change(11, "INFRA-1", moved("phase", "implementing")))
	rig.settled()
	prunedBy(first, "the first batch")

	second := aged()
	rig.publish("INFRA", change(12, "INFRA-1", moved("phase", "testing")))
	rig.publish("INFRA", change(13, "INFRA-1", moved("phase", "reviewing")))
	rig.settled()
	if !held(second) {
		t.Fatal("a batch inside pruneEvery of the last prune pruned again, want no prune until pruneEvery has passed")
	}

	rig.clock.advance(pruneEvery)
	rig.publish("INFRA", change(14, "INFRA-1", moved("phase", "accepting")))
	rig.settled()
	prunedBy(second, "the first batch past pruneEvery")
}

func TestAnApplyThatFailsIsRetriedBeforeAnyLaterMessage(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	rig.firstRetry, rig.lastRetry = 20*time.Millisecond, 100*time.Millisecond
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")

	if _, err := rig.database.Pool.Exec(t.Context(), `
		create function refuse_legion_events() returns trigger language plpgsql as $$
		begin
			raise exception 'the test refuses every batch of state events';
		end;
		$$;
		create trigger refuse_legion_events before insert on legion_reads
			for each row when (new.kind = 'events') execute function refuse_legion_events();
	`); err != nil {
		t.Fatalf("refuse the batches: %v", err)
	}
	rig.publish("INFRA", change(11, "INFRA-1", moved("phase", "implementing")))
	rig.publish("INFRA", change(12, "INFRA-1", moved("phase", "testing")))
	retried := func() int {
		count := 0
		for _, line := range rig.logRecords("legion intake: a database step failed; trying it again") {
			if line["project"] == "INFRA" {
				count++
			}
		}
		return count
	}
	rig.waitFor(20*time.Second, func() bool { return retried() >= 3 }, func() string {
		return fmt.Sprintf("the refused batch was tried %d times, want it tried again in place", retried())
	})
	if phase := currentValues(t, rig.database, "INFRA")["INFRA-1/phase"]; phase != `"planning"` {
		t.Fatalf("the phase is %s while the batches are refused, want the read's planning", phase)
	}
	requireLastSeq(t, rig.database, "INFRA", 10)

	if _, err := rig.database.Pool.Exec(t.Context(), `drop trigger refuse_legion_events on legion_reads`); err != nil {
		t.Fatalf("take the batches again: %v", err)
	}
	rig.settled()
	if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); !slices.Equal(got, []string{`"planning"`, `"implementing"`, `"testing"`}) {
		t.Errorf("the phase's history is %v, want the read's planning, then 11's implementing, then 12's testing", got)
	}
	requireLastSeq(t, rig.database, "INFRA", 12)
	events := 0
	for _, row := range readRecords(t, rig.database, "INFRA") {
		if row.kind == readKindEvents {
			events++
		}
	}
	if events != 2 {
		t.Errorf("%d batches recorded, want the two messages once each", events)
	}
}

type goldenStep struct {
	name     string
	envelope contracts.Envelope
	run      string
	seq      int64
	at       time.Time
	state    json.RawMessage
}

func readStateEventsGolden(t *testing.T) []goldenStep {
	t.Helper()
	raw, err := os.ReadFile(daemonAPIFixture("state-events.json"))
	if err != nil {
		t.Fatalf("read the daemon's state events golden: %v", err)
	}
	var golden struct {
		Steps []struct {
			Name     string               `json:"name"`
			Messages []contracts.Envelope `json:"messages"`
			State    json.RawMessage      `json:"state"`
		} `json:"steps"`
	}
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatalf("decode the daemon's state events golden: %v", err)
	}
	if len(golden.Steps) == 0 {
		t.Fatal("the daemon's state events golden holds no step, so there is nothing to compare")
	}
	steps := make([]goldenStep, 0, len(golden.Steps))
	for _, step := range golden.Steps {
		if len(step.Messages) != 1 {
			t.Fatalf("step %q holds %d messages, want one: a step's state is compared with the rows of one committed transaction", step.Name, len(step.Messages))
		}
		var message struct {
			Run string    `json:"run"`
			Seq int64     `json:"seq"`
			At  time.Time `json:"at"`
		}
		if err := json.Unmarshal([]byte(step.Messages[0].Payload), &message); err != nil {
			t.Fatalf("decode the message of step %q: %v", step.Name, err)
		}
		var state struct {
			Daemon struct {
				StateSeq int64 `json:"stateSeq"`
			} `json:"daemon"`
		}
		if err := json.Unmarshal(step.State, &state); err != nil {
			t.Fatalf("decode the state of step %q: %v", step.Name, err)
		}
		if state.Daemon.StateSeq != message.Seq {
			t.Fatalf("the state of step %q serves stateSeq %d and its message ends at %d: the state must hold the events up to the message's last and none after it",
				step.Name, state.Daemon.StateSeq, message.Seq)
		}
		steps = append(steps, goldenStep{
			name: step.Name, envelope: step.Messages[0], run: message.Run, seq: message.Seq, at: message.At, state: step.State,
		})
	}
	return steps
}

type observedRow struct {
	issue, field, value string
	at                  time.Time
}

func (r observedRow) String() string {
	return fmt.Sprintf("%s/%s=%s@%s", r.issue, r.field, r.value, r.at.UTC().Format(time.RFC3339Nano))
}

func observedRows(t *testing.T, database *store.Store, project string) []observedRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select issue_key, field, value::text, observed_at from legion_observations
		where project = $1 order by issue_key, field, observed_at
	`, project)
	if err != nil {
		t.Fatalf("read the observations of %s: %v", project, err)
	}
	listed, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (observedRow, error) {
		var observed observedRow
		err := row.Scan(&observed.issue, &observed.field, &observed.value, &observed.at)
		return observed, err
	})
	if err != nil {
		t.Fatalf("read the observations of %s: %v", project, err)
	}
	return listed
}

func rowsOutside(rows, others []observedRow) []observedRow {
	held := make(map[string]bool, len(others))
	for _, row := range others {
		held[row.String()] = true
	}
	var outside []observedRow
	for _, row := range rows {
		if !held[row.String()] {
			outside = append(outside, row)
		}
	}
	return outside
}

func currentDifference(events, reads map[string]string) []string {
	keys := slices.Collect(maps.Keys(events))
	for key := range reads {
		if _, held := events[key]; !held {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	text := func(values map[string]string, key string) string {
		if value, held := values[key]; held {
			return value
		}
		return "no row"
	}
	var differing []string
	for _, key := range keys {
		if fromEvents, fromReads := text(events, key), text(reads, key); fromEvents != fromReads {
			differing = append(differing, fmt.Sprintf("%s: %s from the events, %s from the reads", key, fromEvents, fromReads))
		}
	}
	return differing
}

func orNone[T any](value *T) string {
	if value == nil {
		return "none"
	}
	return fmt.Sprint(*value)
}

func TestEventsWriteTheRowsAWholeReadOfTheSameStatesWrites(t *testing.T) {
	t.Parallel()
	const events, reads = "LEGION", "READS"
	steps := readStateEventsGolden(t)
	rig := newIntakeRig(t)
	var clock atomic.Pointer[time.Time]
	clock.Store(&steps[0].at)
	daemon := newFakeDaemon(t, string(steps[0].state))
	seedLegionProject(t, rig.database, events, daemon.URL)
	rig.startOn(func() time.Time { return *clock.Load() })
	rig.awaitStartingRead(events)
	readsDaemon := newFakeDaemon(t, `{}`)
	seedLegionProject(t, rig.database, reads, readsDaemon.URL)
	readsSetting := Settings{Project: reads, StateURL: readsDaemon.URL}

	wholeReads := func() []string {
		var reasons []string
		for _, line := range rig.logRecords(wholeReadLine) {
			if line["project"] != events {
				continue
			}
			if line["ok"] != true {
				t.Fatalf("a whole read of %s failed: %v", events, line)
			}
			reasons = append(reasons, fmt.Sprint(line["reason"]))
		}
		return reasons
	}
	var before []observedRow
	var firstReads []string
	var firstServed, fromEvents int
	for index, step := range steps {
		name := fmt.Sprintf("step %d (%s)", index+1, step.name)
		clock.Store(&step.at)
		daemon.serves(string(step.state))
		if err := rig.publishEnvelope(step.envelope); err != nil {
			t.Fatalf("%s: publish its message: %v", name, err)
		}
		rig.settled()
		readsDaemon.serves(stateOfProject(t, step.state, reads))
		var pending *wholeRead
		if _, err := rig.intake.readWhole(t.Context(), readOf(readsSetting, ReadReasonStart), &pending); err != nil {
			t.Fatalf("%s: read its state whole for %s: %v", name, reads, err)
		}
		if last := readRecords(t, rig.database, reads); len(last) == 0 || !last[len(last)-1].ok || !last[len(last)-1].readAt.Equal(step.at) {
			t.Fatalf("%s: the whole reads of %s are %v, want a good one at the step's %s", name, reads, last, step.at.Format(time.RFC3339Nano))
		}

		if differing := currentDifference(currentValues(t, rig.database, events), currentValues(t, rig.database, reads)); len(differing) > 0 {
			t.Fatalf("%s: legion_current differs between the events and the reads:\n%s", name, strings.Join(differing, "\n"))
		}
		eventsRows, readsRows := observedRows(t, rig.database, events), observedRows(t, rig.database, reads)
		if onlyEvents, onlyReads := rowsOutside(eventsRows, readsRows), rowsOutside(readsRows, eventsRows); len(onlyEvents)+len(onlyReads) > 0 {
			t.Fatalf("%s: the histories differ\nrows only the events wrote: %v\nrows only the reads wrote: %v", name, onlyEvents, onlyReads)
		}
		written := rowsOutside(eventsRows, before)
		for _, row := range written {
			if !row.at.Equal(step.at) {
				t.Errorf("%s: the row %s is not at the message's at %s", name, row, step.at.Format(time.RFC3339Nano))
			}
		}
		before = eventsRows
		current := cursorOf(t, rig.database, events)
		if current.lastSeq == nil || *current.lastSeq != step.seq || current.readOwed {
			t.Fatalf("%s: the cursor is at %s with a read owed %v, want it at %d with none owed", name, orNone(current.lastSeq), current.readOwed, step.seq)
		}
		if current.run == nil || *current.run != step.run {
			t.Fatalf("%s: the cursor follows the run %s, want the message's %s", name, orNone(current.run), step.run)
		}

		if index == 0 {
			firstReads, firstServed = wholeReads(), daemon.served()
			if firstServed != 1 || !slices.Equal(firstReads, []string{ReadReasonStart}) {
				t.Fatalf("%s: the daemon served %d reads and the whole reads logged are %v, want the starting read alone: the boot is of the run the starting read served, at its stateSeq",
					name, firstServed, firstReads)
			}
			t.Logf("%s: seq %d at %s; the whole reads %v wrote %d rows", name, step.seq, step.at.Format(time.RFC3339Nano), firstReads, len(written))
			continue
		}
		if served, reasons := daemon.served(), wholeReads(); served != firstServed || !slices.Equal(reasons, firstReads) {
			t.Fatalf("%s: the daemon served %d reads and the whole reads logged are %v, want the first step's %d and %v: a step's rows must be its message's",
				name, served, reasons, firstServed, firstReads)
		}
		var batches int
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select count(*) from legion_reads where project = $1 and kind = $2 and read_at = $3
		`, events, readKindEvents, step.at).Scan(&batches); err != nil {
			t.Fatalf("%s: count its batches: %v", name, err)
		}
		if batches != 1 {
			t.Fatalf("%s: %d batches of events are recorded at its message's at, want one", name, batches)
		}
		fromEvents += len(written)
		t.Logf("%s: seq %d at %s; its message wrote %d rows", name, step.seq, step.at.Format(time.RFC3339Nano), len(written))
	}

	if fromEvents == 0 {
		t.Error("the messages wrote no row, so nothing past the starting point was compared")
	}
	if !slices.Contains(slices.Collect(maps.Values(currentValues(t, rig.database, events))), "null") {
		t.Error("legion_current holds no null row, so no null row was compared")
	}
	if served := readsDaemon.served(); served != len(steps) {
		t.Errorf("the daemon of %s served %d reads, want one per step, %d: its rows must be its whole reads' alone", reads, served, len(steps))
	}
}

func stateOfProject(t *testing.T, state json.RawMessage, project string) string {
	t.Helper()
	var document, daemon map[string]json.RawMessage
	if err := json.Unmarshal(state, &document); err != nil {
		t.Fatalf("decode the state: %v", err)
	}
	if err := json.Unmarshal(document["daemon"], &daemon); err != nil {
		t.Fatalf("decode the state's daemon block: %v", err)
	}
	daemon["project"], _ = json.Marshal(project)
	var err error
	if document["daemon"], err = json.Marshal(daemon); err != nil {
		t.Fatalf("encode the state's daemon block: %v", err)
	}
	encoded, err := json.Marshal(document)
	if err != nil {
		t.Fatalf("encode the state: %v", err)
	}
	return string(encoded)
}

func heldPartCount(t *testing.T, database *store.Store, project string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from legion_event_parts where project = $1`, project).Scan(&count); err != nil {
		t.Fatalf("count the held parts of %s: %v", project, err)
	}
	return count
}

func (r *intakeRig) wholeReadReasons(project string) []string {
	r.t.Helper()
	var reasons []string
	for _, line := range r.logRecords(wholeReadLine) {
		if line["project"] != project {
			continue
		}
		if line["ok"] != true {
			r.t.Fatalf("a whole read of %s failed: %v", project, line)
		}
		reasons = append(reasons, fmt.Sprint(line["reason"]))
	}
	return reasons
}

func TestAMessageOfAnotherStoreWritesNothingAndMakesOneRead(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	rows := observations(t, rig.database, "INFRA")

	at := time.Now().UTC().Truncate(time.Microsecond)
	rig.publishIn("INFRA", rig.run, otherStateID, at, false, change(11, "INFRA-1", moved("phase", "merging")))
	rig.publishIn("INFRA", rig.run, otherStateID, at, false, change(12, "INFRA-1", moved("phase", "merging")))
	rig.settled()

	if after := observations(t, rig.database, "INFRA"); !slices.Equal(after, rows) {
		t.Errorf("observations = %v, want the starting read's %v alone: a message of another store writes nothing", after, rows)
	}
	if current := cursorOf(t, rig.database, "INFRA"); current.readOwed || !slices.Equal(current.foreignStateIDs, []string{otherStateID}) ||
		current.lastSeq == nil || *current.lastSeq != 10 {
		t.Errorf("the cursor is %+v, want it at the starting read's 10 with no read owed and the other store marked as no daemon of INFRA", current)
	}
	reads := readRecords(t, rig.database, "INFRA")
	if len(reads) != 2 {
		t.Fatalf("legion_reads = %v, want the starting read and the one read of the other store's first message", reads)
	}
	requireWholeRead(t, reads[1], ReadReasonStore, true)
	if served := daemon.served(); served != 2 {
		t.Errorf("the daemon served %d reads, want the starting one and one for the other store", served)
	}
	lines := rig.requireWholeReadLines("INFRA", ReadReasonStart, ReadReasonStore)
	if lines[1]["stateSeq"] != float64(10) || lines[1]["stateId"] != rigStateID {
		t.Errorf("the store's read logged %v, want stateSeq 10 and the daemon's store %s", lines[1], rigStateID)
	}
	drop := rig.awaitLogRecords(otherStoreLine, 1)[0]
	if drop["project"] != "INFRA" || drop["stateId"] != otherStateID || drop["cursorStateId"] != rigStateID ||
		drop["run"] != rig.run || drop["firstSeq"] != float64(11) || drop["seq"] != float64(11) {
		t.Errorf("the drop's line = %v, want INFRA, both stores and the first message's run and sequences", drop)
	}

	rig.publish("INFRA", change(11, "INFRA-1", moved("phase", "implementing")))
	rig.settled()
	if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); !slices.Equal(got, []string{`"planning"`, `"implementing"`}) {
		t.Errorf("the phase's history is %v, want the starting read's planning, then the daemon's own message's implementing", got)
	}
	requireLastSeq(t, rig.database, "INFRA", 11)
	if served := daemon.served(); served != 2 {
		t.Errorf("the daemon served %d reads, want no more: the second message of the other store came inside ReadRetryAfter", served)
	}
	if drops := rig.logRecords(otherStoreLine); len(drops) != 1 {
		t.Errorf("logged %d drops of the other store %v, want one per dropLogEvery", len(drops), drops)
	}
}

func TestAMessagePastTheSequenceOfTheReadItCalledForWritesNothing(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	rig.publish("INFRA", change(11, "INFRA-1", moved("phase", "implementing")))
	rig.settled()

	daemon.serves(daemonState("INFRA", 11, strings.Replace(planning("INFRA"), `"planning"`, `"implementing"`, 1)))
	rig.publish("INFRA", change(13, "INFRA-1", moved("phase", "merging")))
	rig.settled()

	if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); !slices.Equal(got, []string{`"planning"`, `"implementing"`}) {
		t.Errorf("the phase's history is %v, want planning and implementing: the message past the read's sequence writes nothing", got)
	}
	requireLastSeq(t, rig.database, "INFRA", 11)
	reads := readRecords(t, rig.database, "INFRA")
	if len(reads) != 3 {
		t.Fatalf("legion_reads = %v, want the starting read, 11's batch and the gap's read", reads)
	}
	requireWholeRead(t, reads[2], ReadReasonGap, true)
	lines := rig.requireWholeReadLines("INFRA", ReadReasonStart, ReadReasonGap)
	if lines[1]["stateSeq"] != float64(11) {
		t.Errorf("the gap's read logged stateSeq %v, want 11", lines[1]["stateSeq"])
	}
	drop := rig.awaitLogRecords(beyondLine, 1)[0]
	if drop["project"] != "INFRA" || drop["run"] != rig.run || drop["firstSeq"] != float64(13) ||
		drop["seq"] != float64(13) || drop["stateSeq"] != float64(11) {
		t.Errorf("the drop's line = %v, want INFRA, the message's run and sequences 13, and the read's stateSeq 11", drop)
	}

	rig.publish("INFRA", change(12, "INFRA-1", moved("phase", "testing")))
	rig.settled()
	if phase := currentValues(t, rig.database, "INFRA")["INFRA-1/phase"]; phase != `"testing"` {
		t.Errorf("the phase is %s, want the daemon's next event's testing", phase)
	}
	requireLastSeq(t, rig.database, "INFRA", 12)
	if served := daemon.served(); served != 2 {
		t.Errorf("the daemon served %d reads, want the starting one and the gap's", served)
	}
}

func TestNoStartingPointIsTakenWhileAnEarlierBuildIsInTheFleet(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	var earlier string
	if err := rig.database.Pool.QueryRow(t.Context(), `
		insert into server_processes (instance, commit, dashboard_build, signing_keys, owner_lock_protocol)
		values (gen_random_uuid(), 'c0', 'build-c0', $1, 1)
		returning instance::text`, []string{"k0"}).Scan(&earlier); err != nil {
		t.Fatalf("register a process of the build before this one: %v", err)
	}

	rig.start()
	rig.awaitLogRecords(earlierBuildLine, 1)
	rig.publish("INFRA", change(11, "INFRA-1", moved("phase", "implementing")))
	rig.settled()
	if served := daemon.served(); served != 0 {
		t.Errorf("the daemon served %d reads while an earlier build is in the fleet, want none", served)
	}
	if reads := readRecords(t, rig.database, "INFRA"); len(reads) != 0 {
		t.Errorf("legion_reads = %v, want none", reads)
	}
	if rows := observations(t, rig.database, "INFRA"); len(rows) != 0 {
		t.Errorf("observations = %v, want none", rows)
	}
	var cursors int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from legion_event_cursors`).Scan(&cursors); err != nil {
		t.Fatalf("count the cursors: %v", err)
	}
	if cursors != 0 {
		t.Errorf("%d cursors, want none: no starting point is taken", cursors)
	}
	if lines := rig.logRecords(earlierBuildLine); len(lines) != 1 || lines[0]["project"] != "INFRA" {
		t.Errorf("logged %v, want one line for INFRA per dropLogEvery", lines)
	}

	if _, err := rig.database.Pool.Exec(t.Context(), `delete from server_processes where instance = $1`, earlier); err != nil {
		t.Fatalf("deregister the process of the earlier build: %v", err)
	}
	daemon.serves(daemonState("INFRA", 11, strings.Replace(planning("INFRA"), `"planning"`, `"implementing"`, 1)))
	rig.publish("INFRA", change(12, "INFRA-1", moved("phase", "testing")))
	rig.settled()
	if reasons := rig.wholeReadReasons("INFRA"); !slices.Equal(reasons, []string{ReadReasonStart}) {
		t.Errorf("whole reads %v, want the starting point the first message after the fleet cleared took", reasons)
	}
	if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); !slices.Equal(got, []string{`"implementing"`, `"testing"`}) {
		t.Errorf("the phase's history is %v, want the starting read's implementing, then the message's testing", got)
	}
	requireLastSeq(t, rig.database, "INFRA", 12)
}

func TestASplitTransactionIsAppliedOnlyWhole(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	rows := observations(t, rig.database, "INFRA")

	at := time.Now().UTC().Truncate(time.Microsecond)
	first := []map[string]any{change(11, "INFRA-1", moved("phase", "implementing")), change(12, "INFRA-1", claimMoved("implementer", "launching"))}
	rig.publishIn("INFRA", rig.run, rigStateID, at, true, first...)
	rig.publishIn("INFRA", rig.run, rigStateID, at, true, first...)
	rig.publishIn("INFRA", rig.run, rigStateID, at, true, change(13, "INFRA-1", moved("slot", nil)))
	rig.settled()
	if after := observations(t, rig.database, "INFRA"); !slices.Equal(after, rows) {
		t.Errorf("observations before the last part = %v, want the starting read's %v alone", after, rows)
	}
	if reads := readRecords(t, rig.database, "INFRA"); len(reads) != 1 {
		t.Errorf("legion_reads before the last part = %v, want the starting read alone", reads)
	}
	requireLastSeq(t, rig.database, "INFRA", 10)
	if held := heldPartCount(t, rig.database, "INFRA"); held != 2 {
		t.Errorf("%d parts held before the last part, want the two parts, the first one once", held)
	}

	rig.publishIn("INFRA", rig.run, rigStateID, at, false, change(14, "INFRA-1", claimMoved("planner", nil)))
	rig.settled()
	var written []string
	for _, row := range observedRows(t, rig.database, "INFRA") {
		if row.at.Equal(at) {
			written = append(written, row.issue+"/"+row.field+"="+row.value)
		}
	}
	slices.Sort(written)
	if want := []string{`INFRA-1/claim.implementer="launching"`, `INFRA-1/claim.planner=null`, `INFRA-1/phase="implementing"`, `INFRA-1/slot=null`}; !slices.Equal(written, want) {
		t.Errorf("the transaction wrote %v at its commit time, want %v", written, want)
	}
	if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); !slices.Equal(got, []string{`"planning"`, `"implementing"`}) {
		t.Errorf("the phase's history is %v, want the read's planning and the transaction's implementing once", got)
	}
	reads := readRecords(t, rig.database, "INFRA")
	if len(reads) != 2 || reads[1].kind != readKindEvents || !reads[1].readAt.Equal(at) || reads[1].bytes == 0 {
		t.Fatalf("legion_reads = %v, want the starting read and one `events` row at the transaction's commit time", reads)
	}
	requireLastSeq(t, rig.database, "INFRA", 14)
	if held := heldPartCount(t, rig.database, "INFRA"); held != 0 {
		t.Errorf("%d parts held after the last part, want none", held)
	}
	if served := daemon.served(); served != 1 {
		t.Errorf("the daemon served %d reads, want the starting one alone", served)
	}
}

func TestAPartOfASplitTransactionThatIsNotCompletedWritesNothing(t *testing.T) {
	t.Parallel()
	const otherRun = "e4b8a2d6-0c7f-4a1e-8d35-9f6b2c1a7e04"
	for _, tc := range []struct {
		name     string
		next     func(rig *intakeRig, at time.Time)
		stateSeq int
	}{
		{
			name: "a gap after the part",
			next: func(rig *intakeRig, at time.Time) {
				rig.publishIn("INFRA", rig.run, rigStateID, at, false, change(14, "INFRA-1", moved("phase", "testing")))
			},
			stateSeq: 14,
		},
		{
			name: "a part of another run",
			next: func(rig *intakeRig, at time.Time) {
				rig.publishIn("INFRA", otherRun, rigStateID, at, false, change(13, "INFRA-1", moved("phase", "testing")))
			},
			stateSeq: 13,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newIntakeRig(t)
			daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
			seedLegionProject(t, rig.database, "INFRA", daemon.URL)
			rig.start()
			rig.awaitStartingRead("INFRA")

			at := time.Now().UTC().Truncate(time.Microsecond)
			rig.publishIn("INFRA", rig.run, rigStateID, at, true,
				change(11, "INFRA-1", moved("phase", "merging")), change(12, "INFRA-1", claimMoved("implementer", "launching")))
			rig.settled()
			daemon.serves(daemonState("INFRA", tc.stateSeq, strings.Replace(planning("INFRA"), `"planning"`, `"testing"`, 1)))
			tc.next(rig, at.Add(time.Second))
			rig.settled()

			for _, value := range history(t, rig.database, "INFRA", "INFRA-1", FieldPhase) {
				if value == `"merging"` {
					t.Errorf("the phase's history %v holds the part's merging", history(t, rig.database, "INFRA", "INFRA-1", FieldPhase))
				}
			}
			if claim, held := currentValues(t, rig.database, "INFRA")["INFRA-1/claim.implementer"]; held {
				t.Errorf("the implementer's claim is %s, want none: only the part named it", claim)
			}
			if phase := currentValues(t, rig.database, "INFRA")["INFRA-1/phase"]; phase != `"testing"` {
				t.Errorf("the phase is %s, want the read's testing", phase)
			}
			reads := readRecords(t, rig.database, "INFRA")
			if len(reads) != 2 {
				t.Fatalf("legion_reads = %v, want the starting read and the gap's", reads)
			}
			requireWholeRead(t, reads[1], ReadReasonGap, true)
			rig.requireWholeReadLines("INFRA", ReadReasonStart, ReadReasonGap)
			requireLastSeq(t, rig.database, "INFRA", int64(tc.stateSeq))
			if held := heldPartCount(t, rig.database, "INFRA"); held != 0 {
				t.Errorf("%d parts held after the gap's read, want none", held)
			}
		})
	}
}

func TestAMessageTheDatabaseRefusesForGoodIsFinishedAndReadsItsProjectWhole(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	infra := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	linux := newFakeDaemon(t, daemonState("LINUX", 20, planning("LINUX")))
	seedLegionProject(t, rig.database, "INFRA", infra.URL)
	seedLegionProject(t, rig.database, "LINUX", linux.URL)
	rig.start()
	rig.awaitWholeReads(2)
	rig.clock.advance(ReadRetryAfter + time.Second)

	infra.serves(daemonState("INFRA", 11, `"INFRA-1":{"key":"INFRA-1","phase":"awaiting_person","tree":"INFRA-1",
		"waitingOn":{"kind":"ask","detail":"which name"}}`))
	rig.publish("INFRA", change(11, "INFRA-1", moved("phase", "awaiting_person"),
		moved("waitingOn", json.RawMessage(`{"kind":"ask","detail":"\ud800"}`))))
	rig.publish("LINUX", change(21, "LINUX-1", moved("phase", "implementing")))
	rig.publish("INFRA", change(12, "INFRA-1", moved("phase", "implementing")))
	rig.settled()

	refusal := rig.awaitLogRecords(refusedLine, 1)
	var sqlstate string
	if len(refusal) == 1 {
		sqlstate, _ = refusal[0]["sqlstate"].(string)
	}
	if len(refusal) != 1 || refusal[0]["level"] != "WARN" || refusal[0]["project"] != "INFRA" || refusal[0]["firstSeq"] != float64(11) ||
		refusal[0]["seq"] != float64(11) || !store.SQLStateOf(sqlstate).Is(pgerrcode.InvalidTextRepresentation) || refusal[0]["error"] == "" {
		t.Errorf("the refusal's lines = %v, want one WARN naming INFRA, the sequences 11, SQLSTATE %s and its message", refusal, pgerrcode.InvalidTextRepresentation)
	}
	for _, line := range rig.logRecords("legion intake: a database step failed; trying it again") {
		if line["project"] == "INFRA" {
			t.Errorf("the refused message was tried again in place: %v", line)
		}
	}
	if reasons := rig.wholeReadReasons("INFRA"); !slices.Equal(reasons, []string{ReadReasonStart, ReadReasonRefused}) {
		t.Errorf("INFRA's whole reads %v, want the starting read and the refused message's one", reasons)
	}
	reads := readRecords(t, rig.database, "INFRA")
	if len(reads) != 3 {
		t.Fatalf("INFRA's legion_reads = %v, want the starting read, the refused message's read and 12's batch", reads)
	}
	requireWholeRead(t, reads[1], ReadReasonRefused, true)
	current := currentValues(t, rig.database, "INFRA")
	if wait := current["INFRA-1/"+FieldWaitingOn]; wait != `{"kind": "ask", "detail": "which name"}` {
		t.Errorf("INFRA-1's wait is %s, want the read's", wait)
	}
	if phase := current["INFRA-1/phase"]; phase != `"implementing"` {
		t.Errorf("INFRA-1's phase is %s, want the next message's implementing", phase)
	}
	requireLastSeq(t, rig.database, "INFRA", 12)
	if served := infra.served(); served != 2 {
		t.Errorf("INFRA's daemon served %d reads, want the starting read and the refused message's", served)
	}
	if phase := currentValues(t, rig.database, "LINUX")["LINUX-1/phase"]; phase != `"implementing"` {
		t.Errorf("LINUX-1's phase is %s, want its message's implementing", phase)
	}
	requireLastSeq(t, rig.database, "LINUX", 21)
}

func TestAStateMessageWhoseEventsDoNotRunFromFirstSeqToSeqDoesNotDecode(t *testing.T) {
	t.Parallel()
	phase := func(seq int) map[string]any { return change(seq, "INFRA-1", moved("phase", "testing")) }
	for _, tc := range []struct {
		name          string
		firstSeq, seq int64
		events        []map[string]any
		decodes       bool
	}{
		{name: "one event at each sequence", firstSeq: 11, seq: 13, events: []map[string]any{phase(11), phase(12), phase(13)}, decodes: true},
		{name: "a seq past its last event", firstSeq: 11, seq: 1 << 62, events: []map[string]any{phase(11)}},
		{name: "an event missing between the two", firstSeq: 11, seq: 13, events: []map[string]any{phase(11), phase(13)}},
		{name: "events out of order", firstSeq: 11, seq: 12, events: []map[string]any{phase(12), phase(11)}},
		{name: "one sequence twice", firstSeq: 11, seq: 12, events: []map[string]any{phase(11), phase(11)}},
		{name: "an event before firstSeq", firstSeq: 11, seq: 11, events: []map[string]any{phase(10)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload, err := json.Marshal(map[string]any{
				"project": "INFRA", "run": rigRun, "stateId": rigStateID, "firstSeq": tc.firstSeq, "seq": tc.seq,
				"at": "2026-11-19T12:00:00.000000Z", "events": tc.events,
			})
			if err != nil {
				t.Fatalf("encode the message: %v", err)
			}
			message, err := decodeStateMessage(&contracts.Envelope{Payload: string(payload)}, nil)
			if !tc.decodes {
				if err == nil || !strings.Contains(err.Error(), "one sequence each") {
					t.Fatalf("the message decoded to %+v (error %v), want it refused for its events", message, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("decode the message: %v", err)
			}
			var sequences []int64
			for _, event := range message.Events {
				sequences = append(sequences, event.Seq)
			}
			if !slices.Equal(sequences, []int64{11, 12, 13}) {
				t.Errorf("the events decoded at %v, want 11, 12 and 13", sequences)
			}
		})
	}
}

func TestADesignGateChangeDecodesAndObservesNothing(t *testing.T) {
	t.Parallel()
	gate := func(step string, old, value any) map[string]any {
		return map[string]any{"field": "designGate", "step": step, "old": old, "new": value}
	}
	payload, err := json.Marshal(map[string]any{
		"project": "INFRA", "run": rigRun, "stateId": rigStateID, "firstSeq": 11, "seq": 12,
		"at": "2026-11-19T12:00:00.000000Z", "events": []map[string]any{
			change(11, "INFRA-1", moved("phase", "planning"), gate("spec", nil, "closed")),
			change(12, "INFRA-1", gate("spec", "closed", "open"), gate("criteria", "open", nil)),
		},
	})
	if err != nil {
		t.Fatalf("encode the message: %v", err)
	}
	message, err := decodeStateMessage(&contracts.Envelope{Payload: string(payload)}, nil)
	if err != nil {
		t.Fatalf("decode a message carrying designGate changes: %v, want it decoded", err)
	}
	if len(message.Events) != 2 {
		t.Fatalf("the message decoded to %d events, want its two", len(message.Events))
	}
	got := lastValues(message.Events)
	if len(got) != 1 || got[0].IssueKey != "INFRA-1" || got[0].Field != FieldPhase || string(got[0].Value) != `"planning"` {
		t.Errorf("the message observes %+v, want INFRA-1's phase planning alone", got)
	}
	if observed := message.Events[1].observations; len(observed) != 0 {
		t.Errorf("the event of designGate changes alone observes %+v, want nothing", observed)
	}
}

func TestAMessageWhoseSequenceItsEventsDoNotReachMovesNoCursor(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	rows := observations(t, rig.database, "INFRA")

	rig.publishMessage("INFRA", map[string]any{
		"project": "INFRA", "run": rig.run, "stateId": rigStateID, "firstSeq": 11, "seq": int64(1) << 62,
		"at":     time.Now().UTC().Format("2006-01-02T15:04:05.000000Z"),
		"events": []map[string]any{change(11, "INFRA-1", moved("phase", "merging"))},
	})
	rig.settled()
	if after := observations(t, rig.database, "INFRA"); !slices.Equal(after, rows) {
		t.Errorf("observations = %v, want the starting read's %v alone: the message writes nothing", after, rows)
	}
	requireLastSeq(t, rig.database, "INFRA", 10)
	refusal := rig.awaitLogRecords("legion intake: decode a state message; acknowledging it", 1)
	if len(refusal) != 1 || refusal[0]["level"] != "ERROR" || !strings.Contains(fmt.Sprint(refusal[0]["error"]), "one sequence each") {
		t.Errorf("the refusal's lines = %v, want one ERROR naming the events' rule", refusal)
	}

	rig.publish("INFRA", change(11, "INFRA-1", moved("phase", "implementing")))
	rig.settled()
	if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); !slices.Equal(got, []string{`"planning"`, `"implementing"`}) {
		t.Errorf("the phase's history is %v, want the read's planning, then the daemon's next message's implementing", got)
	}
	requireLastSeq(t, rig.database, "INFRA", 11)
	if served := daemon.served(); served != 1 {
		t.Errorf("the daemon served %d reads, want the starting one alone", served)
	}
}

func TestARepointedSettingWhoseFirstReadFailsAppliesNoMessageOfTheDaemonItNamedBefore(t *testing.T) {
	t.Parallel()
	const namedRun, namedStore = "2c7e9a14-5b3d-4f86-a1e0-8d6c4b2f9e37", "6e1f3a8c-2d4b-4c97-b5a0-9f7e1d3c8b26"
	rig := newIntakeRig(t)
	previous := newFakeDaemon(t, daemonState("INFRA", 2000000, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", previous.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")

	named := newFakeDaemon(t, "")
	named.refuses(http.StatusServiceUnavailable)
	if _, err := PutSettings(t.Context(), rig.database.Pool, "INFRA", named.URL, model.Actor{Kind: "user", ID: "alice@example.com"}); err != nil {
		t.Fatalf("point INFRA at the named daemon: %v", err)
	}
	rig.wakeUp()
	rig.awaitWholeReads(2)
	reads := readRecords(t, rig.database, "INFRA")
	requireWholeRead(t, reads[len(reads)-1], ReadReasonStart, false)
	before := currentValues(t, rig.database, "INFRA")

	rig.publish("INFRA", change(2000001, "INFRA-1", moved("phase", "merging")))
	rig.publish("INFRA", change(2000002, "INFRA-1", moved("phase", "merging")), change(2000003, "INFRA-1", claimMoved("planner", "idle")))
	rig.settled()
	if after := currentValues(t, rig.database, "INFRA"); !maps.Equal(after, before) {
		t.Errorf("legion_current = %v, want %v: no message of the daemon the setting named before is applied", after, before)
	}
	if c := cursorOf(t, rig.database, "INFRA"); !c.readOwed || c.lastSeq != nil || c.stateID != nil || c.readHolder != nil || c.readHolds != 0 {
		t.Errorf("the cursor is %s, want no sequence, no store, the read owed and no holder", c)
	}
	if served := named.served(); served != 1 {
		t.Errorf("the named daemon served %d reads inside a minute of its failed one, want that one alone", served)
	}

	implementing := strings.Replace(planning("INFRA"), `"planning"`, `"implementing"`, 1)
	named.serves(strings.Replace(strings.Replace(daemonState("INFRA", 5, implementing), rigStateID, namedStore, 1), rigRun, namedRun, 1))
	rig.clock.advance(ReadRetryAfter + time.Second)
	rig.publish("INFRA", change(2000004, "INFRA-1", moved("phase", "merging")))
	rig.settled()
	rig.awaitWholeReads(3)
	if served := named.served(); served != 2 {
		t.Errorf("the named daemon served %d reads, want the failed one and the one the message a minute on called for", served)
	}
	whole := wholeReadsOf(t, rig.database, "INFRA")
	if len(whole) != 3 {
		t.Fatalf("whole reads = %v, want the first daemon's, the named daemon's failed one and its good one", whole)
	}
	requireWholeRead(t, whole[2], ReadReasonRetry, true)
	if c := cursorOf(t, rig.database, "INFRA"); c.readOwed || c.lastSeq == nil || *c.lastSeq != 5 || c.stateID == nil || *c.stateID != namedStore || c.readHolder != nil {
		t.Errorf("the cursor after the good read is %s, want the named daemon's sequence 5 and store %s, nothing owed and no holder", c, namedStore)
	}
	if drops := rig.awaitLogRecords(forgottenLine, 1); len(drops) != 1 || drops[0]["project"] != "INFRA" || drops[0]["stateId"] != rigStateID {
		t.Errorf("the drops logged = %v, want one naming INFRA and the message's store", drops)
	}
	if held := rig.logRecords(heldLine); len(held) != 0 {
		t.Errorf("the messages sent back = %v, want none: no message of the daemon the setting named before holds a read", held)
	}

	rig.publishIn("INFRA", namedRun, namedStore, time.Now().UTC().Truncate(time.Microsecond), false, change(6, "INFRA-1", moved("phase", "testing")))
	rig.settled()
	if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); !slices.Equal(got, []string{`"planning"`, `"implementing"`, `"testing"`}) {
		t.Errorf("the phase's history is %v, want the first daemon's read's planning, the named daemon's read's implementing and its event's testing, and no merging", got)
	}
	requireLastSeq(t, rig.database, "INFRA", 6)
	if served := named.served(); served != 2 {
		t.Errorf("the named daemon served %d reads, want the failed one and the good one", served)
	}
}

func TestAFailedReadKeepsTheHeldPartsAndTheirTransactionIsAppliedWhole(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")

	daemon.refuses(http.StatusServiceUnavailable)
	gap := rig.withholdOf(rig.lastStreamSeq() + 1)
	rig.publish("INFRA", change(15, "INFRA-1", moved("phase", "merging")))
	rig.settledHolding(1)
	gap.await()
	if c := cursorOf(t, rig.database, "INFRA"); !c.readOwed || c.lastSeq == nil || *c.lastSeq != 10 {
		t.Fatalf("the cursor after the refused gap read is %+v, want it at 10 with the read owed", c)
	}

	at := time.Now().UTC().Truncate(time.Microsecond)
	rig.publishIn("INFRA", rig.run, rigStateID, at, true,
		change(11, "INFRA-1", moved("phase", "implementing")), change(12, "INFRA-1", claimMoved("implementer", "launching")))
	rig.settledHolding(1)
	if held := heldPartCount(t, rig.database, "INFRA"); held != 1 {
		t.Fatalf("%d parts held, want the transaction's first", held)
	}

	rig.clock.advance(ReadRetryAfter + time.Second)
	rig.stop()
	rig.start()
	rig.awaitWholeReads(3)
	reads := readRecords(t, rig.database, "INFRA")
	requireWholeRead(t, reads[len(reads)-1], ReadReasonRetry, false)
	if held := heldPartCount(t, rig.database, "INFRA"); held != 1 {
		t.Fatalf("%d parts held after the failed retry, want the first part still: a failed read holds none of its events", held)
	}

	rig.publishIn("INFRA", rig.run, rigStateID, at, false, change(13, "INFRA-1", moved("slot", nil)))
	rig.settledHolding(1)
	var written []string
	for _, row := range observedRows(t, rig.database, "INFRA") {
		if row.at.Equal(at) {
			written = append(written, row.issue+"/"+row.field+"="+row.value)
		}
	}
	slices.Sort(written)
	if want := []string{`INFRA-1/claim.implementer="launching"`, `INFRA-1/phase="implementing"`, `INFRA-1/slot=null`}; !slices.Equal(written, want) {
		t.Errorf("the transaction wrote %v at its commit time, want %v: every part of it", written, want)
	}
	requireLastSeq(t, rig.database, "INFRA", 13)
	if held := heldPartCount(t, rig.database, "INFRA"); held != 0 {
		t.Errorf("%d parts held after the last part, want none", held)
	}
	for _, value := range history(t, rig.database, "INFRA", "INFRA-1", FieldPhase) {
		if value == `"merging"` {
			t.Errorf("the phase's history %v holds the gap's merging", history(t, rig.database, "INFRA", "INFRA-1", FieldPhase))
		}
	}
}

func TestABurstOfMessagesThatCallForReadsMakesOneReadAMinute(t *testing.T) {
	t.Parallel()
	const burst = 300
	rig := newIntakeRig(t)
	infra := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	linux := newFakeDaemon(t, daemonState("LINUX", 20, planning("LINUX")))
	seedLegionProject(t, rig.database, "INFRA", infra.URL)
	seedLegionProject(t, rig.database, "LINUX", linux.URL)
	rig.start()
	rig.awaitWholeReads(2)
	rig.clock.advance(ReadRetryAfter + time.Second)

	infra.slows(200 * time.Millisecond)
	release := infra.holds(t)
	linuxAt := map[int]string{40: "implementing", 120: "testing", 200: "reviewing"}
	linuxSeq := 20
	holding := rig.withhold(1)
	rig.publish("INFRA", change(12, "INFRA-1", moved("phase", "merging")))
	rig.waitFor(20*time.Second, func() bool { return infra.served() >= 2 }, func() string {
		return fmt.Sprintf("INFRA's daemon was asked for %d reads, want the burst's after the starting one", infra.served())
	})
	for i := 1; i < burst; i++ {
		if i == burst/2 {
			rig.publish("INFRA", booted(1000, stateSchema, 3))
		}
		rig.publish("INFRA", change(12+i, "INFRA-1", moved("phase", "merging")))
		if phase, due := linuxAt[i]; due {
			linuxSeq++
			rig.publish("LINUX", change(linuxSeq, "LINUX-1", moved("phase", phase)))
		}
	}
	rig.publish("LINUX", change(linuxSeq+1, "LINUX-1", moved("phase", "accepting")))

	var linuxLast int64
	rig.waitFor(20*time.Second, func() bool {
		err := rig.database.Pool.QueryRow(t.Context(), `select coalesce(last_seq, 0) from legion_event_cursors where project = 'LINUX'`).Scan(&linuxLast)
		return err == nil && linuxLast >= int64(linuxSeq)
	}, func() string {
		return fmt.Sprintf("LINUX's cursor is at %d while INFRA's read is held, want its messages through %d applied", linuxLast, linuxSeq)
	})
	if served := infra.served(); served != 2 {
		t.Fatalf("INFRA's daemon was asked for %d reads while the burst's is held, want the starting read and that one", served)
	}
	release()
	rig.settledHolding(1)
	if _, due := holding.await(); due.Before(lastReadStartedAt(t, rig, "INFRA").Add(ReadRetryAfter)) {
		t.Errorf("the message past the cap went back until %s on the intake's clock, want until the next read is due, ReadRetryAfter after the burst's read began at %s",
			due.Format(time.RFC3339Nano), lastReadStartedAt(t, rig, "INFRA").Format(time.RFC3339Nano))
	}

	if served := infra.served(); served != 2 {
		t.Errorf("INFRA's daemon served %d reads, want the starting read and one for the whole burst", served)
	}
	if reasons := rig.wholeReadReasons("INFRA"); !slices.Equal(reasons, []string{ReadReasonStart, ReadReasonGap}) {
		t.Errorf("INFRA's whole reads %v, want the starting read and the burst's one", reasons)
	}
	if c := cursorOf(t, rig.database, "INFRA"); !c.readOwed || !slices.Equal(c.readReasons, []string{ReadReasonGap, ReadReasonBoot}) ||
		c.lastSeq == nil || *c.lastSeq != 10 {
		t.Errorf("INFRA's cursor is %+v, want it at 10 with a read owed for the gaps and then the boot", c)
	}
	if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); !slices.Equal(got, []string{`"planning"`}) {
		t.Errorf("INFRA-1's phase history is %v, want the read's planning alone: no message of the burst follows the cursor", got)
	}
	if drops := rig.logRecords(unfollowedLine); len(drops) != 1 || drops[0]["project"] != "INFRA" || drops[0]["reason"] != ReadReasonGap {
		t.Errorf("the drops logged = %v, want one naming INFRA and the gap", drops)
	}
	if got := history(t, rig.database, "LINUX", "LINUX-1", FieldPhase); !slices.Equal(got,
		[]string{`"planning"`, `"implementing"`, `"testing"`, `"reviewing"`, `"accepting"`}) {
		t.Errorf("LINUX-1's phase history is %v, want the read's and each of its messages'", got)
	}
	if served := linux.served(); served != 1 {
		t.Errorf("LINUX's daemon served %d reads, want the starting one alone", served)
	}

	rig.clock.advance(ReadRetryAfter)
	rig.publish("INFRA", change(11, "INFRA-1", moved("phase", "implementing")))
	rig.settledHolding(1)
	if served := infra.served(); served != 3 {
		t.Errorf("INFRA's daemon served %d reads, want one more once the minute had passed", served)
	}
	var last map[string]any
	for _, line := range rig.logRecords(wholeReadLine) {
		if line["project"] == "INFRA" {
			last = line
		}
	}
	if last["reason"] != ReadReasonGap || last["reasons"] != ReadReasonGap+","+ReadReasonBoot || last["ok"] != true {
		t.Errorf("the owed read's line = %v, want reason gap and reasons gap,boot", last)
	}
	if c := cursorOf(t, rig.database, "INFRA"); c.readOwed || len(c.readReasons) != 0 || c.lastSeq == nil || *c.lastSeq != 11 {
		t.Errorf("INFRA's cursor is %+v, want it at 11 with nothing owed", c)
	}
	if phase := currentValues(t, rig.database, "INFRA")["INFRA-1/phase"]; phase != `"implementing"` {
		t.Errorf("INFRA-1's phase is %s, want the daemon's own next event's implementing", phase)
	}
}

func TestAProjectThatOwesAReadAndGoesQuietIsReadWithinTheMinute(t *testing.T) {
	t.Parallel()
	const left = 8 * time.Second
	rig := newIntakeRig(t)
	infra := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	linux := newFakeDaemon(t, daemonState("LINUX", 20, planning("LINUX")))
	seedLegionProject(t, rig.database, "INFRA", infra.URL)
	seedLegionProject(t, rig.database, "LINUX", linux.URL)
	rig.start()
	rig.awaitWholeReads(2)
	rig.clock.advance(ReadRetryAfter + time.Second)

	infra.serves(daemonState("INFRA", 12, strings.Replace(planning("INFRA"), `"planning"`, `"implementing"`, 1)))
	rig.publish("INFRA", change(12, "INFRA-1", moved("phase", "implementing")))
	rig.settled()
	reads := readRecords(t, rig.database, "INFRA")
	requireWholeRead(t, reads[len(reads)-1], ReadReasonGap, true)
	minuteEnds := lastReadStartedAt(t, rig, "INFRA").Add(ReadRetryAfter)

	rig.clock.advance(ReadRetryAfter - left)
	infra.serves(daemonState("INFRA", 14, strings.Replace(planning("INFRA"), `"planning"`, `"testing"`, 1)))
	rig.publish("INFRA", change(14, "INFRA-1", moved("phase", "testing")))
	owed := time.Now()
	holder := rig.lastStreamSeq()
	rig.awaitLogRecords(heldLine, 1)

	var waiting []int
	for index, phase := range []string{"implementing", "testing", "reviewing"} {
		seq := 21 + index
		rig.publish("LINUX", change(seq, "LINUX-1", moved("phase", phase)))
		var info *natsgo.ConsumerInfo
		var applied int64
		rig.waitFor(5*time.Second, func() bool {
			var err error
			if info, err = rig.publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchLegionStateDurable); err != nil {
				return false
			}
			err = rig.database.Pool.QueryRow(t.Context(), `select coalesce(last_seq, 0) from legion_event_cursors where project = 'LINUX'`).Scan(&applied)
			return err == nil && applied >= int64(seq) && info.NumPending == 0 && info.NumAckPending <= 1
		}, func() string {
			return fmt.Sprintf("LINUX's cursor is at %d while INFRA's read is owed, want its message %d applied and acknowledged: %+v", applied, seq, info)
		})
		waiting = append(waiting, info.NumAckPending)
	}

	_, armed := rig.clock.nextDue()
	if _, parked := rig.parked()[holder]; !parked || !armed {
		t.Fatalf("control: the second gap's hand-back is not the deadline armed on the rig's clock once LINUX's events are applied: parked %v, armed %v", rig.parked(), rig.clock.Armed())
	}
	if served := infra.served(); served != 2 {
		t.Fatalf("INFRA's daemon served %d reads while the second gap's message waited out its hand-back, want the starting read and the first gap's: the owed read was made before the minute ended", served)
	}
	within := left + 10*time.Second
	if !rig.runUntil(func() bool { return infra.served() >= 3 }, left, time.Until(owed.Add(within))) {
		t.Fatalf("INFRA's daemon served %d reads in the %s after the owed gap, want its owed read made with no further message, within the %s left of the minute and one redelivery",
			infra.served(), time.Since(owed).Round(time.Second), left)
	}
	rig.awaitWholeReads(4)
	rig.settled()

	reads = readRecords(t, rig.database, "INFRA")
	retried := reads[len(reads)-1]
	requireWholeRead(t, retried, ReadReasonGap, true)
	if started := lastReadStartedAt(t, rig, "INFRA"); started.Before(minuteEnds) {
		t.Errorf("the owed read began at %s, want it once the minute after the first gap's read began ended, at %s",
			started.Format(time.RFC3339Nano), minuteEnds.Format(time.RFC3339Nano))
	}
	if served := infra.served(); served != 3 {
		t.Errorf("INFRA's daemon served %d reads, want the starting read, the first gap's and the owed one", served)
	}
	if c := cursorOf(t, rig.database, "INFRA"); c.readOwed || c.lastSeq == nil || *c.lastSeq != 14 {
		t.Errorf("INFRA's cursor is %+v, want it at the owed read's 14 with nothing owed", c)
	}
	if phase := currentValues(t, rig.database, "INFRA")["INFRA-1/phase"]; phase != `"testing"` {
		t.Errorf("INFRA-1's phase is %s, want the owed read's testing", phase)
	}
	holds := rig.logRecords(heldLine)
	if len(holds) != 1 || holds[0]["project"] != "INFRA" || holds[0]["seq"] != float64(14) {
		t.Fatalf("the messages sent back = %v, want INFRA's second gap once: its one redelivery made the read", holds)
	}
	if delay, _ := holds[0]["delay"].(float64); time.Duration(delay) < holdAtLeast || time.Duration(delay) > left {
		t.Errorf("the second gap went back for %s, want the %s or less left of the minute", time.Duration(delay), left)
	}
	if !slices.Equal(waiting, []int{1, 1, 1}) {
		t.Errorf("the messages waiting for an ack after each of LINUX's were %v, want INFRA's one each time", waiting)
	}
	if got := history(t, rig.database, "LINUX", "LINUX-1", FieldPhase); !slices.Equal(got,
		[]string{`"planning"`, `"implementing"`, `"testing"`, `"reviewing"`}) {
		t.Errorf("LINUX-1's phase history is %v, want the read's and each of its messages'", got)
	}
	info, err := rig.publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchLegionStateDurable)
	if err != nil {
		t.Fatalf("read the durable: %v", err)
	}
	if info.Config.MaxDeliver != -1 || info.Config.AckWait != stateAckWait || left >= info.Config.AckWait {
		t.Errorf("the durable's MaxDeliver is %d and its AckWait %s, want -1, no limit, and %s, past the %s delay",
			info.Config.MaxDeliver, info.Config.AckWait, stateAckWait, left)
	}
}

func wholeReadsOf(t *testing.T, database *store.Store, project string) []readRecord {
	t.Helper()
	var reads []readRecord
	for _, row := range readRecords(t, database, project) {
		if row.kind == readKindRead {
			reads = append(reads, row)
		}
	}
	return reads
}

func (r *intakeRig) requireReadsServed(project string, daemons ...*fakeDaemon) {
	r.t.Helper()
	served := 0
	for _, daemon := range daemons {
		served += daemon.served()
	}
	recorded := len(wholeReadsOf(r.t, r.database, project))
	switch {
	case served > recorded:
		r.t.Errorf("the daemons of %s served %d reads and the intake recorded %d whole reads of it, want one read served for each read recorded: a read reached its daemon twice, or one was made and not recorded",
			project, served, recorded)
	case served < recorded:
		r.t.Errorf("the daemons of %s served %d reads and the intake recorded %d whole reads of it, want one read served for each read recorded: a read was recorded that ended before its daemon took it, at the client's window or at a refused connection",
			project, served, recorded)
	}
}

func (r *intakeRig) heldValues(holder uint64, attribute string) []any {
	r.t.Helper()
	var values []any
	for _, line := range r.logRecords(heldLine) {
		if line["streamSeq"] != float64(holder) {
			r.t.Fatalf("a hand-back names %v, want the message at stream sequence %d alone", line, holder)
		}
		values = append(values, line[attribute])
	}
	return values
}

func oneTo(n int) []any {
	values := make([]any, 0, n)
	for value := range n {
		values = append(values, float64(value+1))
	}
	return values
}

func TestAHeldReadThatKeepsFailingLetsItsMessageGoAfterTenHandBacks(t *testing.T) {
	t.Parallel()
	const failures = 11
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")

	daemon.refuses(http.StatusServiceUnavailable)
	rig.clock.jumps(ReadRetryAfter - holdAtLeast)
	rig.publish("INFRA", change(12, "INFRA-1", moved("phase", "merging")))
	holder := rig.lastStreamSeq()
	var info *natsgo.ConsumerInfo
	if !rig.runUntil(func() bool {
		info = rig.consumerInfo()
		return info.AckFloor.Stream >= holder && info.NumAckPending == 0 && info.NumPending == 0
	}, stateMaxHolds*holdAtLeast, time.Minute) {
		t.Fatalf("the message that holds INFRA's read is not acknowledged after %d reads and %d hand-backs: %+v",
			daemon.served()-1, len(rig.logRecords(heldLine)), info)
	}

	if served := daemon.served(); served != 1+failures {
		t.Errorf("INFRA's daemon served %d reads, want the starting read and %d that failed", served, failures)
	}
	var reasons []string
	for _, read := range wholeReadsOf(t, rig.database, "INFRA")[1:] {
		if read.ok || read.reason == nil {
			t.Fatalf("INFRA's whole read %s after the starting read, want a failed one", read)
		}
		reasons = append(reasons, *read.reason)
	}
	want := []string{ReadReasonGap}
	for range failures - 1 {
		want = append(want, ReadReasonRetry)
	}
	if !slices.Equal(reasons, want) {
		t.Errorf("INFRA's failed reads were for %v, want %v: the gap's, then the retries its message made", reasons, want)
	}
	if got := rig.heldValues(holder, "delivery"); !slices.Equal(got, oneTo(10)) {
		t.Errorf("the message went back at its deliveries %v, want %v: once after each failed read but the last", got, oneTo(10))
	}
	if got := rig.heldValues(holder, "handBack"); !slices.Equal(got, oneTo(10)) {
		t.Errorf("the cursor counted the hand-backs %v, want %v", got, oneTo(10))
	}
	released := rig.awaitLogRecords(releasedLine, 1)
	if len(released) != 1 || released[0]["level"] != "WARN" || released[0]["project"] != "INFRA" ||
		released[0]["streamSeq"] != float64(holder) || released[0]["delivery"] != float64(failures) ||
		released[0]["handBacks"] != float64(10) {
		t.Errorf("the release lines = %v, want one WARN naming INFRA, the message, its delivery 11 and its 10 hand-backs",
			released)
	}
	if c := cursorOf(t, rig.database, "INFRA"); !slices.Equal(c.readReasons, []string{ReadReasonRetry}) || c.readHolder != nil ||
		c.readHolds != 0 || c.lastSeq == nil || *c.lastSeq != 10 {
		t.Errorf("INFRA's cursor is %s, want it at 10 with the read owed for retry, no holder and no hand-back counted", c)
	}

	daemon.serves(daemonState("INFRA", 13, strings.Replace(planning("INFRA"), `"planning"`, `"testing"`, 1)))
	rig.publish("INFRA", change(13, "INFRA-1", moved("phase", "testing")))
	rig.settled()
	if served := daemon.served(); served != 2+failures {
		t.Errorf("INFRA's daemon served %d reads, want one more for INFRA's next message", served)
	}
	reads := wholeReadsOf(t, rig.database, "INFRA")
	requireWholeRead(t, reads[len(reads)-1], ReadReasonRetry, true)
	if c := cursorOf(t, rig.database, "INFRA"); c.readOwed || c.readHolder != nil || c.lastSeq == nil || *c.lastSeq != 13 {
		t.Errorf("INFRA's cursor is %s, want it at the read's 13 with nothing owed and no holder", c)
	}
	if phase := currentValues(t, rig.database, "INFRA")["INFRA-1/phase"]; phase != `"testing"` {
		t.Errorf("INFRA-1's phase is %s, want the read's testing", phase)
	}
	if got := len(rig.logRecords(heldLine)); got != 10 {
		t.Errorf("%d hand-backs logged, want the held message's 10 and none for the next message", got)
	}
}

func TestAHeldReadThatFailsTwiceIsMadeByItsThirdRedelivery(t *testing.T) {
	t.Parallel()
	const left = 3 * time.Second
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")

	daemon.serves(daemonState("INFRA", 12, strings.Replace(planning("INFRA"), `"planning"`, `"implementing"`, 1)))
	rig.publish("INFRA", change(12, "INFRA-1", moved("phase", "implementing")))
	rig.settled()

	daemon.serves(daemonState("INFRA", 14, strings.Replace(planning("INFRA"), `"planning"`, `"testing"`, 1)))
	daemon.refusesFor(2, http.StatusServiceUnavailable)
	rig.clock.advance(ReadRetryAfter - left)
	rig.publish("INFRA", change(14, "INFRA-1", moved("phase", "testing")))
	holder := rig.lastStreamSeq()
	rig.settledHolding(1)
	if _, parked := rig.parked()[holder]; !parked {
		t.Fatalf("control: the second gap's first hand-back is not parked on the rig's clock as the jump is set: %v", rig.parked())
	}
	rig.clock.jumps(ReadRetryAfter - holdAtLeast)
	if !rig.runUntil(rig.finishedThrough(holder), left+2*holdAtLeast, 20*time.Second) {
		t.Fatalf("the intake has not acknowledged through stream sequence %d: %+v", holder, rig.consumerInfo())
	}

	if served := daemon.served(); served != 5 {
		t.Errorf("INFRA's daemon served %d reads, want the starting read, the first gap's and three the second gap's redeliveries made", served)
	}
	reads := wholeReadsOf(t, rig.database, "INFRA")
	if len(reads) != 5 {
		t.Fatalf("INFRA's whole reads are %v, want five", reads)
	}
	requireWholeRead(t, reads[2], ReadReasonGap, false)
	requireWholeRead(t, reads[3], ReadReasonRetry, false)
	requireWholeRead(t, reads[4], ReadReasonRetry, true)
	if got := rig.heldValues(holder, "delivery"); !slices.Equal(got, oneTo(3)) {
		t.Errorf("the message went back at its deliveries %v, want 1, 2 and 3: its fourth delivery, the third redelivery, made the good read", got)
	}
	if got := rig.heldValues(holder, "handBack"); !slices.Equal(got, oneTo(3)) {
		t.Errorf("the cursor counted the hand-backs %v, want 1, 2 and 3", got)
	}
	if released := rig.logRecords(releasedLine); len(released) != 0 {
		t.Errorf("release lines %v, want none: the message went back three times", released)
	}
	if c := cursorOf(t, rig.database, "INFRA"); c.readOwed || c.readHolder != nil || c.readHolds != 0 || c.lastSeq == nil || *c.lastSeq != 14 {
		t.Errorf("INFRA's cursor is %s, want it at the good read's 14 with nothing owed, no holder and no hand-back counted", c)
	}
	if phase := currentValues(t, rig.database, "INFRA")["INFRA-1/phase"]; phase != `"testing"` {
		t.Errorf("INFRA-1's phase is %s, want the good read's testing", phase)
	}
}

func TestATakeOverDuringAHoldReplaysOnlyTheMessagesSinceTheHolder(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	infra := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	linux := newFakeDaemon(t, daemonState("LINUX", 20, planning("LINUX")))
	seedLegionProject(t, rig.database, "INFRA", infra.URL)
	seedLegionProject(t, rig.database, "LINUX", linux.URL)
	rig.start()
	rig.awaitWholeReads(2)
	rig.clock.advance(ReadRetryAfter + time.Second)

	rig.publish("LINUX", change(21, "LINUX-1", moved("phase", "implementing")))
	infra.serves(daemonState("INFRA", 12, strings.Replace(planning("INFRA"), `"planning"`, `"implementing"`, 1)))
	rig.publish("INFRA", change(12, "INFRA-1", moved("phase", "implementing")))
	rig.settled()

	rig.publish("INFRA", change(14, "INFRA-1", moved("phase", "testing")))
	holder := rig.lastStreamSeq()
	rig.publish("LINUX", change(22, "LINUX-1", moved("phase", "testing")))
	rig.publish("LINUX", change(23, "LINUX-1", moved("phase", "reviewing")))
	rig.settledHolding(1)
	requireLastSeq(t, rig.database, "LINUX", 23)
	last := rig.lastStreamSeq()
	if floor := rig.consumerInfo().AckFloor.Stream; floor != holder-1 {
		t.Fatalf("the durable's ack floor is %d while the message at %d holds INFRA's read, want %d", floor, holder, holder-1)
	}

	rig.stop()
	rig.start()
	var info *natsgo.ConsumerInfo
	rig.waitFor(20*time.Second, func() bool {
		info = rig.consumerInfo()
		return info.Delivered.Stream >= last && info.NumPending == 0 && info.NumAckPending == 1 && len(rig.logRecords(heldLine)) >= 2
	}, func() string {
		return fmt.Sprintf("the next intake has not answered through stream sequence %d with the holder sent back again: %+v", last, info)
	})
	if info.Config.OptStartSeq != holder || info.Delivered.Consumer != last-holder+1 {
		t.Errorf("the take-over's durable starts at %d and delivered %d messages, want the holder's %d and the %d from it on",
			info.Config.OptStartSeq, info.Delivered.Consumer, holder, last-holder+1)
	}
	if got := rig.heldValues(holder, "delivery"); !slices.Equal(got, []any{float64(1), float64(1)}) {
		t.Errorf("the holder went back at its deliveries %v, want its first to each intake's durable", got)
	}
	if got := rig.heldValues(holder, "handBack"); !slices.Equal(got, oneTo(2)) {
		t.Errorf("the cursor counted the holder's hand-backs %v, want 1 and 2: the count goes on across the take-over", got)
	}
	if c := cursorOf(t, rig.database, "INFRA"); c.readHolder == nil || uint64(*c.readHolder) != holder || c.readHolds != 2 {
		t.Errorf("INFRA's cursor is %s, want the holder at %d with 2 hand-backs counted", c, holder)
	}
	if got := history(t, rig.database, "LINUX", "LINUX-1", FieldPhase); !slices.Equal(got,
		[]string{`"planning"`, `"implementing"`, `"testing"`, `"reviewing"`}) {
		t.Errorf("LINUX-1's phase history is %v, want the read's and each message's once", got)
	}
	if served := linux.served(); served != 1 {
		t.Errorf("LINUX's daemon served %d reads, want the starting one alone", served)
	}
	if served := infra.served(); served != 2 {
		t.Errorf("INFRA's daemon served %d reads, want the starting read and the first gap's", served)
	}
}

func TestAHoldsHandBacksAreCountedAcrossATakeOver(t *testing.T) {
	t.Parallel()
	const before = 4
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")

	daemon.refuses(http.StatusServiceUnavailable)
	rig.clock.jumps(ReadRetryAfter - holdAtLeast)
	rig.withhold(before)
	rig.publish("INFRA", change(12, "INFRA-1", moved("phase", "merging")))
	holder := rig.lastStreamSeq()
	if !rig.runUntil(func() bool { return len(rig.logRecords(heldLine)) >= before }, stateMaxHolds*holdAtLeast, 30*time.Second) {
		t.Fatalf("the message went back %d times, want %d before the take-over", len(rig.logRecords(heldLine)), before)
	}
	rig.stop()
	first := len(rig.logRecords(heldLine))
	if first >= stateMaxHolds {
		t.Fatalf("the message went back %d times before the take-over, want fewer than %d", first, stateMaxHolds)
	}

	rig.start()
	var info *natsgo.ConsumerInfo
	if !rig.runUntil(func() bool {
		info = rig.consumerInfo()
		return info.AckFloor.Stream >= holder && info.NumAckPending == 0 && info.NumPending == 0
	}, stateMaxHolds*holdAtLeast, time.Minute) {
		t.Fatalf("the message that holds INFRA's read is not acknowledged after %d hand-backs, %d of them before the take-over: %+v",
			len(rig.logRecords(heldLine)), first, info)
	}

	deliveries := rig.heldValues(holder, "delivery")
	if len(deliveries) != stateMaxHolds {
		t.Fatalf("the message went back %d times in all, %d of them before the take-over, want %d: the count goes on across the take-over",
			len(deliveries), first, stateMaxHolds)
	}
	split := slices.Index(deliveries[1:], any(float64(1))) + 1
	if want := append(oneTo(split), oneTo(stateMaxHolds-split)...); split == 0 || !slices.Equal(deliveries, want) {
		t.Errorf("the message went back at its deliveries %v, want two runs from 1, one to each durable", deliveries)
	}
	if split != first {
		t.Errorf("the message went back at its deliveries %v, the second durable's run from 1 after %d of them, want after the %d logged before the take-over",
			deliveries, split, first)
	}
	if got := rig.heldValues(holder, "handBack"); !slices.Equal(got, oneTo(stateMaxHolds)) {
		t.Errorf("the cursor counted the hand-backs %v, want %v across the take-over", got, oneTo(stateMaxHolds))
	}
	released := rig.awaitLogRecords(releasedLine, 1)
	if len(released) != 1 || released[0]["level"] != "WARN" || released[0]["streamSeq"] != float64(holder) ||
		released[0]["handBacks"] != float64(stateMaxHolds) || released[0]["delivery"] != float64(stateMaxHolds-split+1) {
		t.Errorf("the release lines = %v, want one WARN naming the message, its %d hand-backs and its delivery %d to the second durable",
			released, stateMaxHolds, stateMaxHolds-split+1)
	}
	if c := cursorOf(t, rig.database, "INFRA"); !slices.Equal(c.readReasons, []string{ReadReasonRetry}) || c.readHolder != nil || c.readHolds != 0 {
		t.Errorf("INFRA's cursor is %s, want the read owed for retry, no holder and no hand-back counted", c)
	}
}

func TestOnlyAGoodWholeReadClearsTheHolderOfTheOwedRead(t *testing.T) {
	t.Parallel()
	daemon := newFakeDaemon(t, "")
	daemon.refuses(http.StatusServiceUnavailable)
	database, setting := configured(t, daemon.URL)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into legion_event_cursors (project, state_url, read_reasons, last_read_started_at, read_holder, read_holds)
		values ('INFRA', 'http://another-daemon.example', '{retry}', now() - interval '2 minutes', 42, 3)
	`); err != nil {
		t.Fatalf("write INFRA's cursor: %v", err)
	}
	stateURL := func() string {
		var url string
		if err := database.Pool.QueryRow(t.Context(), `select state_url from legion_event_cursors where project = 'INFRA'`).Scan(&url); err != nil {
			t.Fatalf("read the URL INFRA's cursor follows: %v", err)
		}
		return url
	}
	requireHolder := func(after string) {
		t.Helper()
		if c := cursorOf(t, database, "INFRA"); c.readHolder == nil || *c.readHolder != 42 || c.readHolds != 3 ||
			!slices.Equal(c.readReasons, []string{ReadReasonRetry}) {
			t.Errorf("INFRA's cursor after %s is %s, want the read owed for retry and held by 42, gone back 3 times", after, c)
		}
	}

	if err := ReadWhole(t.Context(), database.Pool, setting, ReadReasonRetry); err != nil {
		t.Fatalf("read INFRA's daemon whole: %v", err)
	}
	if url := stateURL(); url != daemon.URL {
		t.Fatalf("INFRA's cursor follows %q after the failed read, want the setting's %s", url, daemon.URL)
	}
	requireHolder("a failed read while it followed another daemon")

	if err := ReadWhole(t.Context(), database.Pool, setting, ReadReasonRetry); err != nil {
		t.Fatalf("read INFRA's daemon whole again: %v", err)
	}
	requireHolder("a failed read while it followed the setting's daemon")

	daemon.serves(daemonState("INFRA", 10, planning("INFRA")))
	if err := ReadWhole(t.Context(), database.Pool, setting, ReadReasonRetry); err != nil {
		t.Fatalf("read INFRA's daemon whole a third time: %v", err)
	}
	if c := cursorOf(t, database, "INFRA"); c.readOwed || c.readHolder != nil || c.readHolds != 0 || c.lastSeq == nil || *c.lastSeq != 10 {
		t.Errorf("INFRA's cursor after a good read is %s, want it at the read's 10 with nothing owed, no holder and no hand-back counted", c)
	}
	if reads := wholeReadsOf(t, database, "INFRA"); len(reads) != 3 || reads[0].ok || reads[1].ok || !reads[2].ok {
		t.Errorf("INFRA's whole reads are %v, want two failed reads and a good one", reads)
	}
}

func TestAHeldReadThatTimesOutHoldsTheFloorAboutElevenMinutes(t *testing.T) {
	t.Parallel()
	const failures = stateMaxHolds + 1
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")

	daemon.stalls(func() { rig.clock.advance(RequestTimeout) })
	from := rig.clock.Now()
	rig.publish("INFRA", change(12, "INFRA-1", moved("phase", "merging")))
	holder := rig.lastStreamSeq()

	first := rig.awaitLogRecords(heldLine, 1)[0]
	if delay, _ := first["delay"].(float64); time.Duration(delay) != holdAtLeast {
		t.Fatalf("after a read that timed out the message went back for %s, want holdAtLeast (%s): the read began RequestTimeout (%s) before, and the minute counts from the read's start",
			time.Duration(delay), holdAtLeast, RequestTimeout)
	}
	var info *natsgo.ConsumerInfo
	if !rig.runUntil(func() bool {
		info = rig.consumerInfo()
		return info.AckFloor.Stream >= holder && info.NumAckPending == 0 && info.NumPending == 0
	}, stateMaxHolds*holdAtLeast, time.Minute) {
		t.Fatalf("the message that holds INFRA's read is not acknowledged after %d reads and %d hand-backs: %+v",
			daemon.served()-1, len(rig.logRecords(heldLine)), info)
	}
	held := rig.clock.Now().Sub(from)

	if served := daemon.served(); served != 1+failures {
		t.Errorf("INFRA's daemon served %d reads, want the starting read and %d that timed out", served, failures)
	}
	for _, line := range rig.logRecords(heldLine) {
		if delay, _ := line["delay"].(float64); time.Duration(delay) != holdAtLeast {
			t.Errorf("a hand-back after a read that timed out is %s long, want holdAtLeast (%s): %v", time.Duration(delay), holdAtLeast, line)
		}
	}
	if got := rig.heldValues(holder, "handBack"); !slices.Equal(got, oneTo(stateMaxHolds)) {
		t.Errorf("the cursor counted the hand-backs %v, want %v", got, oneTo(stateMaxHolds))
	}
	if released := rig.awaitLogRecords(releasedLine, 1); len(released) != 1 || released[0]["streamSeq"] != float64(holder) {
		t.Errorf("the release lines = %v, want one naming the message", released)
	}
	reads := time.Duration(failures) * RequestTimeout
	if held < reads || held >= reads+time.Minute {
		t.Errorf("on the intake's clock the message held the ack floor for %s, want at least the %s of its %d reads and less than a minute more",
			held.Round(time.Second), reads, failures)
	}
	rig.requireReadsServed("INFRA", daemon)
}

// If this test fails because it is brittle, delete it.
func TestAMessageThatGoesBackToTheStreamIsLoggedAsHeldAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		failedStart bool
		publish     func(rig *intakeRig)
		reason      string
	}{
		{
			name:    "a gap",
			publish: func(rig *intakeRig) { rig.publish("INFRA", change(14, "INFRA-1", moved("phase", "testing"))) },
			reason:  ReadReasonGap,
		},
		{
			name: "a message of another store",
			publish: func(rig *intakeRig) {
				rig.publishIn("INFRA", rig.run, otherStateID, time.Now().UTC().Truncate(time.Microsecond), false,
					change(13, "INFRA-1", moved("phase", "testing")))
			},
			reason: ReadReasonStore,
		},
		{
			name: "a message the database refuses for good",
			publish: func(rig *intakeRig) {
				rig.publish("INFRA", change(13, "INFRA-1", moved("waitingOn", json.RawMessage(`{"kind":"ask","detail":"\ud800"}`))))
			},
			reason: ReadReasonRefused,
		},
		{
			name:        "a message while the cursor holds no store",
			failedStart: true,
			publish:     func(rig *intakeRig) { rig.publish("INFRA", change(5, "INFRA-1", moved("phase", "testing"))) },
			reason:      "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newIntakeRig(t)
			daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
			if tc.failedStart {
				daemon.refuses(http.StatusServiceUnavailable)
			}
			seedLegionProject(t, rig.database, "INFRA", daemon.URL)
			rig.start()
			rig.awaitWholeReads(1)
			if !tc.failedStart {
				rig.clock.advance(ReadRetryAfter + time.Second)
				daemon.serves(daemonState("INFRA", 12, planning("INFRA")))
				rig.publish("INFRA", change(12, "INFRA-1", moved("phase", "planning")))
				rig.settled()
			}
			tc.publish(rig)
			rig.settledHolding(1)
			held := rig.logRecords(heldLine)
			if len(held) != 1 || held[0]["project"] != "INFRA" || held[0]["reason"] != tc.reason || held[0]["delivery"] != float64(1) {
				t.Fatalf("the hand-backs logged = %v, want one naming INFRA, the reason %q and the first delivery", held, tc.reason)
			}
			for _, line := range []string{unfollowedLine, noStoreLine, otherStoreLine, refusedLine} {
				if records := rig.logRecords(line); len(records) != 0 {
					t.Errorf("the held message also logged %v", records)
				}
			}
		})
	}
}
