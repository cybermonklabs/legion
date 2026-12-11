package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// repairBase is the moment the clock of every registry these tests open starts at, and so the
// moment its start's read is sent on that clock.
var repairBase = time.Date(2026, 11, 13, 15, 0, 0, 0, time.UTC)

// repairBaseNow reads repairBase, the clock a seed stamps its claims on before the rig's own
// exists.
func repairBaseNow() time.Time { return repairBase }

// repairRig is a registry whose role claim watcher keeps its long waits, the missed change among
// them, for the test to fire (kvwatchtest.Waits), on a clock the test moves (manualClock), with the
// connection it was opened on, raw handles on its two buckets for the writes the registry does not
// make itself, and the lines the registry and its watchers log, to a logger of the rig's own
// (WithLogger, ownLogs). No loop runs the role copy's check: a test runs each attempt itself
// (check), so a loss it plants stays until it asks.
type repairRig struct {
	t         *testing.T
	conn      *natsgo.Conn
	reg       *Registry
	clock     *manualClock
	waits     *kvwatchtest.Waits
	roles     natsgo.KeyValue
	interests natsgo.KeyValue
	logs      *lockedBuffer
	// checkedAt is when the rig's last check began, on the registry's clock, or the start's
	// moment before the first, from which the listener's check loop arms its first wait.
	checkedAt time.Time
	// arms counts every wait the role claim watcher armed, kept or handed on (after), by its
	// delay. A wait is armed before the call that arms it returns, so a test reads as a fact that
	// a later action came - a probe's next wait, armed as that probe ends - or that a whole read
	// asked for at once (kvwatch.Watcher.ReadAgain, a missed change), the one wait armed with no
	// delay, did not, rather than wait the read out.
	armsMu sync.Mutex
	arms   map[time.Duration]int
}

// after is the AfterFunc the rig's role claim watcher arms its waits through: the rig's Waits,
// counted in arms.
func (rig *repairRig) after(d time.Duration, f func()) kvwatch.Timer {
	rig.armsMu.Lock()
	rig.arms[d]++
	rig.armsMu.Unlock()
	return rig.waits.After(d, f)
}

// armed is how many waits of delay d the role claim watcher has armed.
func (rig *repairRig) armed(d time.Duration) int {
	rig.armsMu.Lock()
	defer rig.armsMu.Unlock()
	return rig.arms[d]
}

// probesEnded waits until the role claim watcher's probes have ended n more times than they had
// at from, each one arming the next probe's wait as it ends, and returns the count then.
func (rig *repairRig) probesEnded(from, n int) int {
	rig.t.Helper()
	return testwait.Until(rig.t, fmt.Sprintf("%d more probes of the role bucket's stream to end", n), func() (int, bool) {
		ended := rig.armed(kvwatch.StreamProbeInterval)
		return ended, ended >= from+n
	})
}

// newRepairRig opens the rig's registry at repairBase, over a role bucket seed has written to when
// seed is not nil, with options after the rig's own, and returns once the start's read has
// completed and the copy follows the bucket.
func newRepairRig(t *testing.T, seed func(roles natsgo.KeyValue), options ...OpenOption) *repairRig {
	t.Helper()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	return openRepairRig(t, conn, seed, options...)
}

// openRepairRig is newRepairRig on conn. It opens the registry through openRegistry, with the rig's
// clock, a logger of the rig's own (ownLogs) and the rig's AfterFunc before options.
func openRepairRig(t *testing.T, conn *natsgo.Conn, seed func(roles natsgo.KeyValue), options ...OpenOption) *repairRig {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if seed != nil {
		roles, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.RoleClaimBucket, Storage: natsgo.FileStorage})
		if err != nil {
			t.Fatalf("create the role bucket: %v", err)
		}
		seed(roles)
	}
	logs, logger := ownLogs()
	rig := &repairRig{t: t, conn: conn, clock: &manualClock{at: repairBase}, waits: &kvwatchtest.Waits{}, logs: logs, checkedAt: repairBase, arms: map[time.Duration]int{}}
	rig.reg = openRegistry(t, conn, append([]OpenOption{WithClock(rig.clock.Now), WithLogger(logger), WithRoleClaimWatch(kvwatch.WithAfterFunc(rig.after))}, options...)...)
	if err := rig.reg.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("WaitForCacheReady: %v", err)
	}
	if rig.roles, err = js.KeyValue(bus.RoleClaimBucket); err != nil {
		t.Fatalf("open the role bucket: %v", err)
	}
	if rig.interests, err = js.KeyValue(bus.InterestBucket); err != nil {
		t.Fatalf("open the interest bucket: %v", err)
	}
	waitFor(t, func() bool { return rig.reg.roleWatcher.Following() })
	return rig
}

// due is the moment on the registry's clock the next check comes due: roleCopyCheckInterval after
// the last one began.
func (rig *repairRig) due() time.Time {
	return rig.checkedAt.Add(roleCopyCheckInterval)
}

// caughtUp waits until the role claim watcher has applied every record its bucket's stream holds
// and follows the bucket (kvwatch.Watcher.WaitCaughtUp), so a check the test runs next compares a
// copy that is behind its bucket by nothing in flight. It reads the stream itself, so a test that
// refuses or holds the watcher's stream reads arms that only after it.
func (rig *repairRig) caughtUp() {
	rig.t.Helper()
	ctx := testwait.Context(rig.t)
	testwait.Until(rig.t, "the role claim watcher to apply every record of its bucket and follow it", func() (string, bool) {
		progress, err := rig.reg.roleWatcher.WaitCaughtUp(ctx, time.Second)
		following := rig.reg.roleWatcher.Following()
		return fmt.Sprintf("%+v, %v, following %v", progress, err, following), err == nil && progress.CaughtUp && following
	})
}

// check moves the registry's clock to at and runs one attempt of the role copy's check there
// (checkRoleCopy), as the listener's loop does at each interval, and returns what it found. The
// attempt's deadline and its scan's idle bound run on the registry's timer clock, openRegistry's
// fake that nothing moves, so neither ends under the parallel tests' load. An attempt that fails
// fails the test: a row that means one to fail runs the loop instead.
func (rig *repairRig) check(at time.Time) roleCheckOutcome {
	rig.t.Helper()
	rig.clock.Set(at)
	rig.checkedAt = at
	outcome, err := rig.reg.checkRoleCopy(context.Background(), rig.reg.timerClock())
	if outcome == roleCheckFailed {
		rig.t.Fatalf("the role copy's check at %s failed: %v", at, err)
	}
	return outcome
}

// awaitRead waits through the shared wait (testwait.Until) until a whole read after before has
// completed and the copy follows its bucket again, and returns the report of that read. A give-up
// prints the last report it read.
func (rig *repairRig) awaitRead(before RoleClaimRepairReport) RoleClaimRepairReport {
	rig.t.Helper()
	return testwait.Until(rig.t, fmt.Sprintf("a whole read of the role claims past the %d completed before it, and the copy following its bucket again", before.Completed), func() (RoleClaimRepairReport, bool) {
		report := rig.reg.RoleClaimRepair()
		return report, report.Completed > before.Completed && rig.reg.roleWatcher.Following()
	})
}

// repair runs the check at the moment it comes due, once the copy has caught up with its bucket,
// and returns the report once what the check started is done: the whole read a difference asks
// for, completed, or the freshness an equal comparison published.
func (rig *repairRig) repair() RoleClaimRepairReport {
	rig.t.Helper()
	rig.caughtUp()
	before := rig.reg.RoleClaimRepair()
	if outcome := rig.check(rig.due()); outcome == roleCheckDiffers {
		return rig.awaitRead(before)
	}
	return rig.reg.RoleClaimRepair()
}

// rewatchRoles stops the registry's role claim watcher and starts one in its place over cache,
// with its waits kept for the test to fire (the rig's Waits, not counted in arms), the registry's
// clock (kvwatch.WithNow) and the rig's logger. It returns once the new watcher's view can be
// served and the watcher follows the bucket.
func (rig *repairRig) rewatchRoles(cache kvwatch.Cache) {
	rig.t.Helper()
	rig.reg.roleWatcher.Stop()
	rig.reg.roleWatcher = kvwatch.New("role claims", rig.reg.roles(), cache,
		kvwatch.WithAfterFunc(rig.waits.After), kvwatch.WithNow(rig.reg.now), kvwatch.WithLogger(rig.reg.Logger()))
	rig.reg.roleWatcher.Start()
	waitFor(rig.t, func() bool { return servableView(rig.reg) && rig.reg.roleWatcher.Following() })
}

// register is one registration of sessionID by the process instance, as POST
// /v1/interests/subscribe makes it (cmd/listener's subscribeHandler), at the registry clock's
// current moment: the interest row planned and written for topics (PlanInterest, UpsertPlanned),
// then the renewal of the session's role claims (RenewRoleClaims) over the row that write
// returned. It returns that row.
func (rig *repairRig) register(sessionID, instance string, topics ...string) Interest {
	rig.t.Helper()
	ctx := context.Background()
	plan, err := rig.reg.PlanInterest(ctx, sessionID, topics)
	if err != nil {
		rig.t.Fatalf("plan %s's registration: %v", sessionID, err)
	}
	row, err := rig.reg.UpsertPlanned(ctx, Interest{SessionID: sessionID, MachineID: "m1"}, plan)
	if err != nil {
		rig.t.Fatalf("write %s's registration: %v", sessionID, err)
	}
	if _, err := rig.reg.RenewRoleClaims(ctx, sessionID, instance, row, nil); err != nil {
		rig.t.Fatalf("renew %s's role claims: %v", sessionID, err)
	}
	return row
}

// loseRoleClaim takes role's holder out of the copy (kvwatch.Copy.Remove) while the bucket goes on
// holding its claim, as a write or a delivery the copy missed leaves it.
func loseRoleClaim(reg *Registry, role string) {
	reg.holdersMu.Lock()
	defer reg.holdersMu.Unlock()
	reg.roleHolders.Remove(role)
}

// rolesBySession is RolesBySession that fails the test when the view cannot answer.
func rolesBySession(t *testing.T, reg *Registry) map[string][]string {
	t.Helper()
	held, err := reg.RolesBySession()
	if err != nil {
		t.Fatalf("RolesBySession: %v", err)
	}
	return held
}

// withRoleCheckSeams sets the role copy check's test seams (roleCheckSeams) for one Open.
func withRoleCheckSeams(seams roleCheckSeams) OpenOption {
	return func(o *openOpts) { o.roleCheck = seams }
}

// errRefusedByTheTest is what a stream read or a watch's create the test refuses answers.
var errRefusedByTheTest = errors.New("the test refused the request")

// causeLine is the first line of logs whose structured cause is cause, as slog's text handler
// writes the attribute, so a test reads the line by the cause the code names rather than by the
// wording of its message.
func causeLine(t *testing.T, logs *lockedBuffer, cause string) string {
	t.Helper()
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, "cause="+strconv.Quote(cause)) {
			return line
		}
	}
	t.Fatalf("no line carries the cause %q; the log is:\n%s", cause, logs.String())
	return ""
}

// roleHold is one request a test holds (roleHandleFaults): reached closes once the request waits,
// and let lets it go on.
type roleHold struct {
	reached  chan struct{}
	released chan struct{}
	once     sync.Once
}

func newRoleHold() *roleHold {
	return &roleHold{reached: make(chan struct{}), released: make(chan struct{})}
}

func (h *roleHold) let() { h.once.Do(func() { close(h.released) }) }

// roleHandleFaults refuses or holds requests the role claim watcher's handle makes once a test
// arms them (kvwatch.WithHandleWrapper): its stream reads (bus.KeyValue.ReadStreamState), which
// the watcher's setups, its probes, the completion check of a read and the role copy's check make,
// and its watches' creates, which the watcher's reads and the check's scan make. Each fault takes
// the next request of its kind. Every watch it hands out records what its entries carry, so a test
// reads whether a scan delivered values.
type roleHandleFaults struct {
	mu sync.Mutex
	// skipReads stream reads go through before the next failReads fail; failWatches watch
	// creates fail next.
	skipReads   int
	failReads   int
	failWatches int
	heldRead    *roleHold
	heldWatch   *roleHold
	reads       int
	failedReads int
	watches     []*recordedRoleWatch
	failedWatch int
	// omitKey is left out of the next watch's first delivery, as a rewritten key whose
	// replacement arrives after the nil entry is.
	omitKey string
	// failLeader refuses the next read that settles an omitted key.
	failLeader bool
	// longestBound is the longest bound the bus armed for any stream read, on the clock of the
	// client that owns the connection (armedBound): the one bus.KeyValue.ReadStreamState arms for
	// each read, whatever deadline its caller set.
	longestBound time.Duration
}

// streamReadBound is the effective timeout of the handle's stream reads: the longest bound the bus
// armed for one of them (armedBound), once one has been made.
func (f *roleHandleFaults) streamReadBound() time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.longestBound
}

// wrap is kv with its stream reads, leader reads and watches going through f.
func (f *roleHandleFaults) wrap(kv bus.KeyValue) bus.KeyValue {
	return bus.NewKeyValue(faultyRoleLeader{KeyValue: kv.Legacy(), original: kv, faults: f}, faultyRoleWatches{KeyValue: kv.WatchHandle(), faults: f}, faultyRoleStreams{JetStream: kv.Streams(), faults: f})
}

type faultyRoleLeader struct {
	natsgo.KeyValue
	original bus.KeyValue
	faults   *roleHandleFaults
}

func (k faultyRoleLeader) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	k.faults.mu.Lock()
	fail := k.faults.failLeader
	k.faults.failLeader = false
	k.faults.mu.Unlock()
	if fail {
		return nil, errRefusedByTheTest
	}
	return k.original.NewestFromLeader(ctx, key)
}

// option is the watcher option that puts f on the role claim watcher's handles.
func (f *roleHandleFaults) option() OpenOption {
	return WithRoleClaimWatch(kvwatch.WithHandleWrapper(f.wrap))
}

// failStreamReads lets skip stream reads through and fails the n after them.
func (f *roleHandleFaults) failStreamReads(skip, n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.skipReads, f.failReads = skip, n
}

// failWatchCreates fails the next n watch creates.
func (f *roleHandleFaults) failWatchCreates(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failWatches = n
}

// holdStreamRead holds the next stream read until the hold is let go.
func (f *roleHandleFaults) holdStreamRead() *roleHold {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.heldRead = newRoleHold()
	return f.heldRead
}

// holdWatchCreate holds the next watch create until the hold is let go.
func (f *roleHandleFaults) holdWatchCreate() *roleHold {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.heldWatch = newRoleHold()
	return f.heldWatch
}

// omitFromNextWatch leaves key out of the next watch the handle creates.
func (f *roleHandleFaults) omitFromNextWatch(key string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.omitKey = key
}

// counts is how many stream reads were made and failed, and how many watches were created and
// refused.
func (f *roleHandleFaults) counts() (reads, failedReads, watches, failedWatches int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads, f.failedReads, len(f.watches), f.failedWatch
}

// watchesSince is every watch created from the mark-th on.
func (f *roleHandleFaults) watchesSince(mark int) []*recordedRoleWatch {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.watches[mark:])
}

// streamRead is the fault, if any, the next stream read takes.
func (f *roleHandleFaults) streamRead(ctx context.Context) error {
	f.mu.Lock()
	f.reads++
	if bound, ok := armedBound(ctx); ok {
		f.longestBound = max(f.longestBound, bound)
	}
	hold := f.heldRead
	f.heldRead = nil
	fail := false
	switch {
	case hold != nil:
	case f.skipReads > 0:
		f.skipReads--
	case f.failReads > 0:
		f.failReads--
		f.failedReads++
		fail = true
	}
	f.mu.Unlock()
	if hold != nil {
		close(hold.reached)
		select {
		case <-hold.released:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if fail {
		return errRefusedByTheTest
	}
	return nil
}

type faultyRoleStreams struct {
	jetstream.JetStream
	faults *roleHandleFaults
}

func (s faultyRoleStreams) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	if err := s.faults.streamRead(ctx); err != nil {
		return nil, err
	}
	return s.JetStream.Stream(ctx, name)
}

type faultyRoleWatches struct {
	jetstream.KeyValue
	faults *roleHandleFaults
}

func (k faultyRoleWatches) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	f := k.faults
	f.mu.Lock()
	hold := f.heldWatch
	f.heldWatch = nil
	omit := f.omitKey
	f.omitKey = ""
	fail := hold == nil && f.failWatches > 0
	if fail {
		f.failWatches--
		f.failedWatch++
	}
	f.mu.Unlock()
	if hold != nil {
		close(hold.reached)
		select {
		case <-hold.released:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if fail {
		return nil, errRefusedByTheTest
	}
	watcher, err := k.KeyValue.Watch(ctx, keys, opts...)
	if err != nil {
		return nil, err
	}
	recorded := &recordedRoleWatch{KeyWatcher: watcher, updates: make(chan jetstream.KeyValueEntry)}
	go func() {
		defer close(recorded.updates)
		for entry := range watcher.Updates() {
			if entry != nil && entry.Key() == omit {
				continue
			}
			if entry != nil {
				recorded.entries.Add(1)
				recorded.valueBytes.Add(int64(len(entry.Value())))
			}
			recorded.updates <- entry
		}
	}()
	f.mu.Lock()
	f.watches = append(f.watches, recorded)
	f.mu.Unlock()
	return recorded, nil
}

// recordedRoleWatch is a watch whose entries roleHandleFaults counts, with the bytes of value they
// carried, as it hands them on.
type recordedRoleWatch struct {
	jetstream.KeyWatcher
	updates    chan jetstream.KeyValueEntry
	entries    atomic.Int64
	valueBytes atomic.Int64
}

func (w *recordedRoleWatch) Updates() <-chan jetstream.KeyValueEntry { return w.updates }

// observedRoleCache is the role claim cache (kvwatch.WithCacheWrapper) that records every read
// that began and every read that completed, and holds the apply of a record the test names
// (holdKey) until the test lets it go.
type observedRoleCache struct {
	kvwatch.Cache
	mu        sync.Mutex
	begun     []kvwatch.Read
	completed []kvwatch.Read
	held      string
	hold      *roleHold
}

// option is the watcher option that puts c in front of the role claim cache.
func (c *observedRoleCache) option() OpenOption {
	return WithRoleClaimWatch(kvwatch.WithCacheWrapper(func(inner kvwatch.Cache) kvwatch.Cache {
		c.Cache = inner
		return c
	}))
}

// holdKey holds the next apply of a record of key until the hold is let go: the watcher's
// delivery, its progress through the stream and every hook after it wait there.
func (c *observedRoleCache) holdKey(t *testing.T, key string) *roleHold {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.held, c.hold = key, newRoleHold()
	t.Cleanup(c.hold.let)
	return c.hold
}

func (c *observedRoleCache) BeginRead(read kvwatch.Read) {
	c.mu.Lock()
	c.begun = append(c.begun, read)
	c.mu.Unlock()
	c.Cache.BeginRead(read)
}

func (c *observedRoleCache) Apply(entry kvwatch.Entry, read kvwatch.Read) {
	c.mu.Lock()
	var hold *roleHold
	if c.hold != nil && entry.Key == c.held {
		hold, c.hold = c.hold, nil
	}
	c.mu.Unlock()
	if hold != nil {
		close(hold.reached)
		<-hold.released
	}
	c.Cache.Apply(entry, read)
}

func (c *observedRoleCache) CompleteRead(read kvwatch.Read) {
	c.Cache.CompleteRead(read)
	c.mu.Lock()
	c.completed = append(c.completed, read)
	c.mu.Unlock()
}

// reads is every read that began, and completions every read that completed, in order.
func (c *observedRoleCache) reads() []kvwatch.Read {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.begun)
}

func (c *observedRoleCache) completions() []kvwatch.Read {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.completed)
}

// checkLoopRig is a repairRig whose registry runs the role copy's check loop as the listener does
// (StartRoleCopyCheck), on a fake clock the test moves (clocktest), which is the registry's clock,
// the loop's timers' clock and the role claim watcher's Now (kvwatch.WithNow, newRoleWatcher). The
// watcher's waits stay the repairRig's (kvwatchtest.Waits), so no move of the fake fires one,
// unless the test arms them on the fake itself through an option it hands newCheckLoopRigOn. Each
// attempt the loop makes reports what it found on outcomes.
type checkLoopRig struct {
	*repairRig
	fake     *clocktest.Fake
	outcomes chan checkAttempt
	stop     func()
}

// checkAttempt is what one attempt of the loop found, and the report as it ended.
type checkAttempt struct {
	outcome roleCheckOutcome
	err     error
	report  RoleClaimRepairReport
}

// newCheckLoopRig opens a repairRig whose registry runs on a fake clock starting at repairBase,
// which is the role claim watcher's Now as well, with seams and options after the rig's own, and
// starts its check loop on that fake.
func newCheckLoopRig(t *testing.T, seed func(roles natsgo.KeyValue), seams roleCheckSeams, options ...OpenOption) *checkLoopRig {
	t.Helper()
	return newCheckLoopRigOn(t, clocktest.New(repairBase), seed, seams, options...)
}

// newCheckLoopRigOn is newCheckLoopRig on fake, which the test made before the registry opens, so
// an option it passes can arm the role claim watcher's waits on the loop's own fake from the
// start's read on.
func newCheckLoopRigOn(t *testing.T, fake *clocktest.Fake, seed func(roles natsgo.KeyValue), seams roleCheckSeams, options ...OpenOption) *checkLoopRig {
	t.Helper()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	return openCheckLoopRig(t, conn, fake, seed, seams, options...)
}

// openCheckLoopRig is newCheckLoopRigOn on conn.
func openCheckLoopRig(t *testing.T, conn *natsgo.Conn, fake *clocktest.Fake, seed func(roles natsgo.KeyValue), seams roleCheckSeams, options ...OpenOption) *checkLoopRig {
	t.Helper()
	rig := &checkLoopRig{fake: fake, outcomes: make(chan checkAttempt, 64)}
	attempted := seams.attempted
	seams.attempted = func(outcome roleCheckOutcome, err error) {
		if attempted != nil {
			attempted(outcome, err)
		}
		rig.outcomes <- checkAttempt{outcome: outcome, err: err, report: rig.reg.RoleClaimRepair()}
	}
	options = append([]OpenOption{WithClock(fake.Now), withRoleCheckSeams(seams)}, options...)
	rig.repairRig = openRepairRig(t, conn, seed, options...)
	ctx, cancel := context.WithCancel(context.Background())
	done := rig.reg.StartRoleCopyCheck(ctx, fake)
	var once sync.Once
	rig.stop = func() {
		once.Do(func() {
			cancel()
			testwait.Receive(t, "the role copy's check loop to return", done)
		})
	}
	t.Cleanup(rig.stop)
	return rig
}

// advance waits until the loop has a wait armed for at, the fake's now plus d, and moves the fake
// there.
func (rig *checkLoopRig) advance(what string, d time.Duration) {
	rig.t.Helper()
	at := rig.fake.Now().Add(d)
	rig.fake.AwaitArmedAt(rig.t, what, at)
	rig.fake.Advance(d)
}

// attempt is the loop's next attempt.
func (rig *checkLoopRig) attempt(what string) checkAttempt {
	rig.t.Helper()
	got := testwait.Receive(rig.t, what, rig.outcomes)
	rig.t.Logf("%s: %v (%v), report %+v", what, got.outcome, got.err, got.report)
	return got
}

// TestRolesOfMatchesTheRoleViewForNamedSessions compares the two reads of the same claims.
func TestRolesOfMatchesTheRoleViewForNamedSessions(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t, func(roles natsgo.KeyValue) {
		putRoleClaim(t, roles, "reviewer", "ses_a", repairBaseNow)
		putRoleClaim(t, roles, "architect", "ses_a", repairBaseNow)
		putRoleClaim(t, roles, "planner", "ses_b", repairBaseNow)
		putRoleClaim(t, roles, "tester", "ses_c", repairBaseNow)
	})
	ids := []string{"ses_a", "ses_b", "ses_missing"}
	want := rolesBySession(t, rig.reg)
	delete(want, "ses_c")
	got, err := rig.reg.RolesOf(ids)
	if err != nil || !maps.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("RolesOf(%v) = %v, %v; want %v", ids, got, err, want)
	}
}

// The check runs often enough, and the whole read a difference starts fits behind it, inside the
// repair bound: the interval, one attempt's deadline, the scan's idle timeout and one setup retry
// of the whole read come to 90 s, which leaves 30 s of the 120 s bound for the whole read's own
// requests and delivery; and a copy behind a successful probe is shown complete no longer than the
// missed-change bound, the probe's spacing, its stream read's timeout, the interval and the
// deadline ago, 117 s at the base. The stream read's timeout is read off the role claim watcher's
// own handle, as the bound the bus arms for its probes on the clock of the rig's client
// (roleStreamReadTimeout): the bus's own bucket read bound (bus.RequestTimeout) at the base, where
// no client sets another (bus.WithBucketReadTimeout). The loop arms its first wait at the very
// interval the constant names, so the constant is what runs.
func TestTheRoleCopyCheckIntervalAndOneWholeReadFitInsideTheRepairBound(t *testing.T) {
	t.Parallel()
	setup := roleCopyCheckInterval + roleCopyCheckDeadline + kvwatch.ScanIdleTimeout + kvwatch.RereadDelay
	if setup != 90*time.Second || RoleClaimRepairBound-setup != 30*time.Second {
		t.Fatalf("the check's interval, deadline, the scan's idle timeout and one setup retry come to %s, leaving %s of the %s bound; want 90s, leaving 30s",
			setup, RoleClaimRepairBound-setup, RoleClaimRepairBound)
	}
	if caughtUp := roleCopyCheckInterval + roleCopyCheckDeadline; caughtUp != 75*time.Second {
		t.Fatalf("a caught-up copy is shown complete %s ago at the most, want 75s", caughtUp)
	}
	faults := &roleHandleFaults{}
	rig := openCheckLoopRig(t, boundRecordingConn(t), clocktest.New(repairBase), nil, roleCheckSeams{}, faults.option())
	rig.fake.AwaitArmedAt(t, "the check loop's first wait", repairBase.Add(roleCopyCheckInterval))
	timeout := roleStreamReadTimeout(t, faults)
	behind := roleMissedChangeBound + kvwatch.StreamProbeInterval + timeout + roleCopyCheckInterval + roleCopyCheckDeadline
	if behind >= RoleClaimRepairBound || behind != 117*time.Second {
		t.Fatalf("with the role handle's stream reads bound at %s, a copy behind a successful probe is shown complete %s ago at the most, want 117s, inside the %s bound",
			timeout, behind, RoleClaimRepairBound)
	}
}

// The missed-change bound and the whole read it starts fit inside the repair bound: the bound,
// the probe's spacing and its stream read's timeout, read off the role claim watcher's own handle
// (roleStreamReadTimeout), the scan's idle timeout of the whole read and one setup retry of it
// come to 57 s at the base, inside 120 s. The role claim watcher arms the missed change's wait at
// the bound from the probe that found its copy behind.
func TestTheMissedChangeBoundAndOneWholeReadFitInsideTheRepairBound(t *testing.T) {
	t.Parallel()
	observed := &observedRoleCache{}
	faults := &roleHandleFaults{}
	rig := openRepairRig(t, boundRecordingConn(t), nil, observed.option(), faults.option())
	timeout := roleStreamReadTimeout(t, faults)
	read := roleMissedChangeBound + kvwatch.StreamProbeInterval + timeout + kvwatch.ScanIdleTimeout + kvwatch.RereadDelay
	if read >= RoleClaimRepairBound || read != 57*time.Second {
		t.Fatalf("with the role handle's stream reads bound at %s, the missed-change bound, a probe and one whole read's idle timeout and setup retry come to %s, want 57s, inside the %s bound",
			timeout, read, RoleClaimRepairBound)
	}
	hold := observed.holdKey(t, "planner")
	putRoleClaim(t, rig.roles, "planner", "ses_behind", rig.clock.Now)
	testwait.Receive(t, "the watcher to hold the claim's delivery", hold.reached)
	wait := missedChangeWait(t, rig)
	if wait.Delay() > roleMissedChangeBound || wait.Delay() <= roleMissedChangeBound-5*time.Second {
		t.Fatalf("with its copy behind, the role claim watcher armed the missed change %s on, want the missed-change bound %s", wait.Delay(), roleMissedChangeBound)
	}
	hold.let()
}

// roleStreamReadTimeout is the effective timeout of the role claim watcher's stream reads, read off
// its handle (faults) once the watcher's probes have read the stream: the bound the bus armed for
// each read on the clock of the client that owns the rig's connection (armedBound), which it arms
// whatever deadline the read's caller set. The rig's registry is opened on a connection whose
// client sets no bound of its own (boundRecordingConn, bus.WithBucketReadTimeout), so the bound
// read must be the bus's base, bus.RequestTimeout.
func roleStreamReadTimeout(t *testing.T, faults *roleHandleFaults) time.Duration {
	t.Helper()
	reads := testwait.Until(t, "the role claim watcher's probes to read the stream", func() (int, bool) {
		reads, _, _, _ := faults.counts()
		return reads, reads >= 3
	})
	timeout := faults.streamReadBound()
	t.Logf("after %d stream reads the role handle's reads are bound at %s", reads, timeout)
	if timeout != bus.RequestTimeout {
		t.Fatalf("the role handle's stream reads are bound at %s, want the bus's own bound %s, which a registry on a client that sets none keeps", timeout, bus.RequestTimeout)
	}
	return timeout
}

// boundClock is a bus client's own clock (bus.WithClock), a fake, whose WithTimeout records on the
// context it makes the span it was asked for (armedBound): the bound the bus arms itself for a call
// on the client's connection, as bus.KeyValue.ReadStreamState arms each stream read's
// (clock.WithShownTimeout), which the fake's context keeps to itself. The context is the fake's own
// WithTimeout of ctx and d with d as a value over it, so its Done, Err and Deadline stay the fake's.
type boundClock struct {
	*clocktest.Fake
}

// armedBoundKey is the key boundClock records a bound under.
type armedBoundKey struct{}

func (c boundClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	timed, cancel := c.Fake.WithTimeout(ctx, d)
	return context.WithValue(timed, armedBoundKey{}, d), cancel
}

// armedBound is the bound a boundClock armed for the call ctx was made for, and false where no
// boundClock armed one.
func armedBound(ctx context.Context) (time.Duration, bool) {
	bound, ok := ctx.Value(armedBoundKey{}).(time.Duration)
	return bound, ok
}

// boundRecordingConn is the connection of a bus client built as bustest.HeldClient builds one, on
// a boundClock over the fake HeldClient's would be (bustest.MovedAtTheGiveUp), so a
// roleHandleFaults on a registry opened on it reads the bound the bus arms for each stream read
// (armedBound). bustest.Client closes the client when the test ends.
func boundRecordingConn(t *testing.T) *natsgo.Conn {
	t.Helper()
	recording := boundClock{Fake: bustest.MovedAtTheGiveUp(t, clocktest.New(time.Now()))}
	return bustest.Client(t, testnats.URL(t), bustest.Answered(t, bus.WithClock(recording))...).Connection()
}

// missedChangeWait is the role claim watcher's missed-change wait, once a probe found the copy
// behind: the one wait kept (kvwatchtest.Waits) that the bound times.
func missedChangeWait(t *testing.T, rig *repairRig) *kvwatchtest.Wait {
	t.Helper()
	return testwait.Until(t, "the role claim watcher to arm its missed change", func() (*kvwatchtest.Wait, bool) {
		wait := rig.waits.Armed()
		return wait, wait != nil && wait.Delay() <= roleMissedChangeBound
	})
}

// A claim the bucket holds and the copy lost is back in the copy once the check has run, with no
// registration in between: the check comes due no later than the bound after the loss, finds the
// claim missing, and the whole read it asks for delivers the claim again, whose report counts the
// claim put back and logs its role.
func TestARoleCopyLostClaimIsBackWithinTheRepairBound(t *testing.T) {
	t.Parallel()
	const (
		role   = "planner"
		holder = "ses_lost_claim"
		kept   = "ses_kept_claim"
	)
	rig := newRepairRig(t, func(roles natsgo.KeyValue) {
		putRoleClaim(t, roles, role, holder, repairBaseNow)
		putRoleClaim(t, roles, "reviewer", kept, repairBaseNow)
	})
	logs := rig.logs

	lostAt := rig.clock.Now()
	if due := rig.due(); due.Sub(lostAt) > RoleClaimRepairBound {
		t.Fatalf("the role copy's next check comes %s after the loss, past the repair bound of %s", due.Sub(lostAt), RoleClaimRepairBound)
	}
	loseRoleClaim(rig.reg, role)
	if got := rolesBySession(t, rig.reg)[holder]; len(got) != 0 {
		t.Fatalf("with its claim taken out of the copy, RolesBySession gives %s %v, want nothing", holder, got)
	}

	repaired := rig.repair()
	if got := rolesBySession(t, rig.reg)[holder]; !slices.Equal(got, []string{role}) {
		t.Fatalf("after the check RolesBySession gives %s %v, want [%s]: the read it asked for did not put back the claim the copy lost", holder, got, role)
	}
	if got := heldRoles(t, rig.reg, holder); !slices.Equal(got, []string{role}) {
		t.Fatalf("after the check RolesHeldBy(%s) = %v, want [%s]", holder, got, role)
	}
	if got := heldRoles(t, rig.reg, kept); !slices.Equal(got, []string{"reviewer"}) {
		t.Fatalf("after the check RolesHeldBy(%s) = %v, want [reviewer]: the repair moved a claim the copy held right", kept, got)
	}
	if repaired.PutBack != 1 || repaired.TookOut != 0 {
		t.Fatalf("the whole read's report = %+v, want one claim put back and none taken out", repaired)
	}
	if back := repaired.CompletedAt.Sub(lostAt); back > RoleClaimRepairBound {
		t.Fatalf("the claim the copy lost was back %s after the loss, past the repair bound of %s", back, RoleClaimRepairBound)
	}
	for _, want := range []string{"level=INFO", `msg="role claim repair put back 1 claims and took out 0"`, "put_back_roles=[" + role + "]"} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("registry logs %q, want them to contain %q", logs.String(), want)
		}
	}
}

// A claim the copy holds and the bucket does not is out of the copy once the check has run: the
// check finds the copy's entry with no live record behind it, and the whole read it asks for finds
// no evidence of it, its sweep removes it, and its report counts it taken out.
func TestARoleCopySurplusClaimIsOutWithinTheRepairBound(t *testing.T) {
	t.Parallel()
	const (
		role    = "surplus-role"
		surplus = "ses_surplus_claim"
		kept    = "ses_kept_claim"
	)
	rig := newRepairRig(t, func(roles natsgo.KeyValue) {
		putRoleClaim(t, roles, "planner", kept, repairBaseNow)
	})
	logs := rig.logs

	gainedAt := rig.clock.Now()
	rig.reg.applyRoleClaim(roleClaimEntry(role, surplus, 1))
	if got := heldRoles(t, rig.reg, surplus); !slices.Equal(got, []string{role}) {
		t.Fatalf("with a claim the bucket does not hold put in the copy, RolesHeldBy(%s) = %v, want [%s]", surplus, got, role)
	}

	repaired := rig.repair()
	for session, roles := range rolesBySession(t, rig.reg) {
		if slices.Contains(roles, role) {
			t.Fatalf("after the check RolesBySession gives %s the role %s, which the bucket holds no claim of", session, role)
		}
	}
	if got := heldRoles(t, rig.reg, surplus); len(got) != 0 {
		t.Fatalf("after the check RolesHeldBy(%s) = %v, want nothing", surplus, got)
	}
	if got := heldRoles(t, rig.reg, kept); !slices.Equal(got, []string{"planner"}) {
		t.Fatalf("after the check RolesHeldBy(%s) = %v, want [planner]: the sweep took out a claim the bucket holds", kept, got)
	}
	if repaired.PutBack != 0 || repaired.TookOut != 1 {
		t.Fatalf("the whole read's report = %+v, want none put back and one claim taken out", repaired)
	}
	if out := repaired.CompletedAt.Sub(gainedAt); out > RoleClaimRepairBound {
		t.Fatalf("the surplus claim was out %s after the copy took it, past the repair bound of %s", out, RoleClaimRepairBound)
	}
	for _, want := range []string{`msg="role claim repair put back 0 claims and took out 1"`, "took_out_roles=[" + role + "]"} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("registry logs %q, want them to contain %q", logs.String(), want)
		}
	}
}

// The role holder change hook (OnRoleHolderChange), which wakes the Envoy listener's task relay to
// send a claim's task value to its role's holder, hears each change the repair makes to the copy:
// a claim the copy lost that the whole read puts back, and a claim the bucket no longer holds that
// the read's sweep takes out. Neither change has another source here, so the relay hears a claim
// change the copy missed once the repair has made it. It holds for both whole reads that repair a
// copy that follows its bucket: the one a check that found the copy differs asks for, and the one
// a missed change starts - the watcher's consumer held lost, a delete marker of a key no claim
// ever named takes the stream past the copy, a probe finds the copy behind, and the missed change
// passes.
func TestTheRoleClaimRepairTellsTheRoleHolderChangeHook(t *testing.T) {
	t.Parallel()
	const (
		lost    = "planner"
		holder  = "ses_hook_lost"
		surplus = "surplus-role"
		gone    = "ses_hook_surplus"
	)
	for _, tc := range []struct {
		name string
		// behind readies the copy for the trigger before the loss is planted, and repair makes the
		// whole read and returns its report.
		behind func(t *testing.T, rig *repairRig)
		repair func(t *testing.T, rig *repairRig) RoleClaimRepairReport
	}{
		{
			name:   "the whole read a check asks for",
			behind: func(*testing.T, *repairRig) {},
			repair: func(_ *testing.T, rig *repairRig) RoleClaimRepairReport { return rig.repair() },
		},
		{
			name:   "the whole read a missed change starts",
			behind: func(t *testing.T, rig *repairRig) { holdRoleWatcherLost(t, rig) },
			repair: func(t *testing.T, rig *repairRig) RoleClaimRepairReport {
				before := rig.reg.RoleClaimRepair()
				behindAt := rig.clock.Now()
				if err := rig.roles.Delete("never-claimed"); err != nil {
					t.Fatalf("write a delete marker of a key no claim named: %v", err)
				}
				wait := missedChangeWait(t, rig)
				rig.clock.Set(behindAt.Add(roleMissedChangeBound))
				wait.Fire()
				return rig.awaitRead(before)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newRepairRig(t, func(roles natsgo.KeyValue) {
				putRoleClaim(t, roles, lost, holder, repairBaseNow)
			})
			tc.behind(t, rig)
			loseRoleClaim(rig.reg, lost)
			rig.reg.applyRoleClaim(roleClaimEntry(surplus, gone, 1))

			var mu sync.Mutex
			heard := map[string]int{}
			stop := rig.reg.OnRoleHolderChange(func(role string) {
				mu.Lock()
				defer mu.Unlock()
				heard[role]++
			})
			t.Cleanup(stop)
			heardOf := func(role string) int {
				mu.Lock()
				defer mu.Unlock()
				return heard[role]
			}

			repaired := tc.repair(t, rig)
			if repaired.PutBack != 1 || repaired.TookOut != 1 {
				t.Fatalf("the whole read's report = %+v, want one claim put back and one taken out", repaired)
			}
			waitFor(t, func() bool { return heardOf(lost) > 0 && heardOf(surplus) > 0 })
			if got := holderOf(rig.reg, lost); got != holder {
				t.Fatalf("after the whole read the copy names %q for %s, want %s", got, lost, holder)
			}
			if got := holderOf(rig.reg, surplus); got != "" {
				t.Fatalf("after the whole read the copy names %q for %s, want nobody", got, surplus)
			}
		})
	}
}

// The first read of an epoch fills the copy rather than repairing it, so it counts nothing. The
// start's read of a bucket holding claims, and the first read of that bucket recreated with other
// claims, each report none put back and none taken out, and neither logs a repair; the time of each
// is its stream read's send. So does the first read of the new revision space a check opens when
// it finds the stream back at a lower sequence under the same identity, which restores the claims
// below the old resume point; a later whole read of that same space repairs and counts again.
func TestTheFirstReadOfAnEpochCountsNoRepair(t *testing.T) {
	t.Parallel()
	t.Run("a recreated bucket", func(t *testing.T) {
		t.Parallel()
		rig := newRepairRig(t, func(roles natsgo.KeyValue) {
			putRoleClaim(t, roles, "planner", "ses_a", repairBaseNow)
			putRoleClaim(t, roles, "reviewer", "ses_b", repairBaseNow)
			putRoleClaim(t, roles, "architect", "ses_b", repairBaseNow)
		})
		logs := rig.logs
		started := rig.reg.RoleClaimRepair()
		if started.Completed != 1 || started.PutBack != 0 || started.TookOut != 0 || !started.CompletedAt.Equal(repairBase) {
			t.Fatalf("after the start's read the report = %+v, want one read completed at %s that counted nothing, though the copy it filled was empty",
				started, repairBase)
		}
		if want := map[string][]string{"ses_a": {"planner"}, "ses_b": {"architect", "reviewer"}}; !maps.EqualFunc(rolesBySession(t, rig.reg), want, slices.Equal) {
			t.Fatalf("after the start's read RolesBySession = %v, want %v", rolesBySession(t, rig.reg), want)
		}

		// Every read from here is sent a second on, so the report's time tells the recreated
		// bucket's reads from the start's whichever of them - the stream probe's or the Rewatch's -
		// reads it first.
		refilledAt := repairBase.Add(time.Second)
		rig.clock.Set(refilledAt)
		js, err := rig.conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("jetstream: %v", err)
		}
		if err := js.DeleteKeyValue(bus.RoleClaimBucket); err != nil {
			t.Fatalf("delete the role bucket: %v", err)
		}
		recreated := testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: bus.RoleClaimBucket, Replicas: 1, Storage: natsgo.FileStorage})
		putRoleClaim(t, recreated, "reviewer", "ses_a", rig.clock.Now)
		putRoleClaim(t, recreated, "lead", "ses_c", rig.clock.Now)
		if err := rig.reg.Rewatch(context.Background(), rig.conn); err != nil {
			t.Fatalf("Rewatch: %v", err)
		}
		want := map[string][]string{"ses_a": {"reviewer"}, "ses_c": {"lead"}}
		waitFor(t, func() bool {
			held, err := rig.reg.RolesBySession()
			return err == nil && maps.EqualFunc(held, want, slices.Equal)
		})
		refilled := rig.reg.RoleClaimRepair()
		if refilled.Completed <= started.Completed || refilled.PutBack != 0 || refilled.TookOut != 0 || !refilled.CompletedAt.Equal(refilledAt) {
			t.Fatalf("after the recreated bucket's read the report = %+v, want a later read completed at %s that counted nothing, though the new bucket's claims differ from the old one's",
				refilled, refilledAt)
		}
		if strings.Contains(logs.String(), `msg="role claim repair`) {
			t.Fatalf("a first read of an epoch logged a repair:\n%s", logs.String())
		}
	})

	t.Run("an observed rollback", func(t *testing.T) {
		t.Parallel()
		rig := newRoleRollbackRig(t)
		logs := rig.logs
		started := rig.reg.RoleClaimRepair()
		rig.rollBack(t)
		restoredAt := repairBase.Add(time.Second)
		if outcome := rig.check(restoredAt); outcome != roleCheckRolledBack {
			t.Fatalf("the check of a stream back at %d under its identity found %v, want the rollback", restoredRoleRevision, outcome)
		}
		restored := rig.awaitRead(started)
		if restored.PutBack != 0 || restored.TookOut != 0 || !restored.CompletedAt.Equal(restoredAt) {
			t.Fatalf("after the new revision space's first read the report = %+v, want a read completed at %s that counted nothing, though it took the copy back to the restored claims",
				restored, restoredAt)
		}
		if got := holderOf(rig.reg, rollbackRole); got != rollbackHolder(restoredRoleRevision) {
			t.Fatalf("after the new revision space's first read the copy names %q for %s, want the restored %q", got, rollbackRole, rollbackHolder(restoredRoleRevision))
		}
		if strings.Contains(logs.String(), `msg="role claim repair`) {
			t.Fatalf("the first read of a new revision space logged a repair:\n%s", logs.String())
		}

		// A later whole read of the same space repairs, and counts what it put back.
		loseRoleClaim(rig.reg, rollbackRole)
		repaired := rig.repair()
		if repaired.Completed <= restored.Completed || repaired.PutBack != 1 || repaired.TookOut != 0 {
			t.Fatalf("a later whole read of the restored space reports %+v, want one claim put back: a same-space repair counts", repaired)
		}
	})
}

// The repair reads the bucket through the copy's read protocol, so a claim granted while the whole
// read a check asks for (ReadAgain) is under way, after its scan passed the role's key, stands at
// the read's completion: the grant's write marks the key for that read and fences out the older
// record the scan delivered. The copy is read inside the read's completion, before the watcher
// hands over any record delivered after it, so the claim is the grant's own write and not a later
// delivery of it.
func TestARepairMidScanKeepsAClaimGrantedWhileTheReadRuns(t *testing.T) {
	t.Parallel()
	const (
		role = "planner"
		// passed is stored after role, so the scan delivers it after role's claim: the read is
		// held there, past role's key.
		passed  = "reviewer"
		before  = "ses_held_before_the_grant"
		granted = "ses_granted_mid_scan"
	)
	rig := newRepairRig(t, func(roles natsgo.KeyValue) {
		putRoleClaim(t, roles, role, before, repairBaseNow)
		putRoleClaim(t, roles, passed, "ses_other", repairBaseNow)
	})

	var asked atomic.Bool
	reached := make(chan struct{})
	gate := make(chan struct{})
	var reachOnce, openOnce sync.Once
	open := func() { openOnce.Do(func() { close(gate) }) }
	t.Cleanup(open)
	atCompletion := make(chan string, 1)
	cache := completionWatched{
		Cache: gatedRoleClaims{r: rig.reg, hold: func(key string) {
			if asked.Load() && key == passed {
				reachOnce.Do(func() { close(reached) })
				<-gate
			}
		}},
		completed: func(kvwatch.Read) {
			if asked.Load() {
				select {
				case atCompletion <- holderOf(rig.reg, role):
				default:
				}
			}
		},
	}
	rig.rewatchRoles(cache)

	asked.Store(true)
	report := rig.reg.RoleClaimRepair()
	if !rig.reg.roleWatcher.ReadAgain(rig.reg.roleWatcher.ReadPoint(), roleCopyDiffersCause) {
		t.Fatal("ReadAgain refused the role claim watcher's own point")
	}
	testwait.Receive(t, fmt.Sprintf("the whole read to pass %s's claim", role), reached)
	claimRoleAs(t, rig.reg, granted, "m1", role, roleClaimInstance)
	if got := heldRoles(t, rig.reg, granted); !slices.Equal(got, []string{role}) {
		t.Fatalf("with the whole read under way, RolesHeldBy(%s) = %v as the grant answers, want [%s]", granted, got, role)
	}

	open()
	if holder := testwait.Receive(t, "the whole read to complete", atCompletion); holder != granted {
		t.Fatalf("the whole read completed with %s's claim naming %q, want %s: the repair undid a claim granted after its scan passed the key",
			role, holder, granted)
	}
	repaired := rig.awaitRead(report)
	if repaired.PutBack != 0 || repaired.TookOut != 0 {
		t.Fatalf("the whole read's report = %+v, want nothing counted: the copy it read into held the bucket's claims, and the grant was the registry's own write", repaired)
	}
	if got := heldRoles(t, rig.reg, granted); !slices.Equal(got, []string{role}) {
		t.Fatalf("after the whole read RolesHeldBy(%s) = %v, want [%s]", granted, got, role)
	}
	if got := heldRoles(t, rig.reg, before); len(got) != 0 {
		t.Fatalf("after the whole read RolesHeldBy(%s) = %v, want nothing: the grant took %s from it", before, got, role)
	}
}

// completionWatched is a role claim cache whose completed reads call completed once the copy has
// swept, before the watcher's next hook can run (kvwatch.Cache: no two hooks of one watcher run at
// once), so a test reads the copy exactly as a read's completion left it, before any record
// delivered after that read reaches it.
type completionWatched struct {
	kvwatch.Cache
	completed func(read kvwatch.Read)
}

func (c completionWatched) CompleteRead(read kvwatch.Read) {
	c.Cache.CompleteRead(read)
	c.completed(read)
}

// missedRoleClaims is a role claim cache that drops each record miss reports, as a copy that
// missed that record's delivery while it followed the bucket leaves it (kvwatch.Cache).
type missedRoleClaims struct {
	kvwatch.Cache
	miss func(entry kvwatch.Entry) bool
}

func (c missedRoleClaims) Apply(entry kvwatch.Entry, read kvwatch.Read) {
	if c.miss(entry) {
		return
	}
	c.Cache.Apply(entry, read)
}

// A repairing read counts a claim it took out of the copy once, and a claim this registry's own
// release took out not at all. The delete is one the copy missed while it followed the bucket, so
// the check finds the copy holding a claim the bucket holds a marker for, and the whole read it
// asks for delivers that marker over the claim the copy still holds, which the read's own count of
// what that record did counts (roleClaimRepair.delivered). The release is this registry's own
// delete of its own claim, made while the scan is held past both keys, which removes the claim
// from the copy (forgetRoleHolder, an Evict) and repairs nothing. The copy hands both removals to
// swept (Rows.Removed), as it hands the sweep's, so only the sweeping flag keeps the delete from
// being counted twice and the release from being counted at all.
func TestARepairCountsADeleteItDeliversOnceAndAReleaseNotAtAll(t *testing.T) {
	t.Parallel()
	const (
		holder = "ses_repair_counts"
		// deleted's claim is deleted from the bucket while the copy misses the delete.
		deleted = "architect"
		// released is this registry's own claim, released while the whole read is held.
		released = "planner"
		// passed is stored after both, so the scan delivers it last: the whole read is held
		// there, past the other two keys.
		passed = "reviewer"
	)
	rig := newRepairRig(t, nil)
	logs := rig.logs
	claimRoleAs(t, rig.reg, holder, "m1", released, roleClaimInstance)
	claimRoleAs(t, rig.reg, holder, "m1", deleted, roleClaimInstance)

	var missing, asked atomic.Bool
	missed := make(chan struct{})
	reached := make(chan struct{})
	gate := make(chan struct{})
	var missOnce, reachOnce, openOnce sync.Once
	open := func() { openOnce.Do(func() { close(gate) }) }
	t.Cleanup(open)
	cache := missedRoleClaims{
		Cache: gatedRoleClaims{r: rig.reg, hold: func(key string) {
			if asked.Load() && key == passed {
				reachOnce.Do(func() { close(reached) })
				<-gate
			}
		}},
		miss: func(entry kvwatch.Entry) bool {
			if !missing.Load() || entry.Key != deleted || entry.Op == kvwatch.OpPut {
				return false
			}
			missOnce.Do(func() { close(missed) })
			return true
		},
	}
	rig.rewatchRoles(cache)

	missing.Store(true)
	if err := rig.roles.Delete(deleted); err != nil {
		t.Fatalf("delete %s's claim from the bucket: %v", deleted, err)
	}
	testwait.Receive(t, fmt.Sprintf("the watcher to deliver the delete of %s's claim", deleted), missed)
	missing.Store(false)
	if got := holderOf(rig.reg, deleted); got != holder {
		t.Fatalf("with the delete of %s's claim missed, the copy names %q for it, want %s", deleted, got, holder)
	}
	putRoleClaim(t, rig.roles, passed, "ses_other", rig.clock.Now)
	waitFor(t, func() bool { return holderOf(rig.reg, passed) == "ses_other" })

	asked.Store(true)
	report := rig.reg.RoleClaimRepair()
	rig.caughtUp()
	if outcome := rig.check(rig.due()); outcome != roleCheckDiffers {
		t.Fatalf("the check of a copy that kept %s's claim after the bucket deleted it found %v, want a difference", deleted, outcome)
	}
	testwait.Receive(t, fmt.Sprintf("the whole read to reach %s's claim", passed), reached)
	if got := holderOf(rig.reg, deleted); got != "" {
		t.Fatalf("with the whole read past %s's delete marker, the copy names %q for it, want nobody", deleted, got)
	}
	if stands, err := rig.reg.releaseRoleClaim(testwait.Context(t), holder, released, releasedByItsProcess); err != nil || stands {
		t.Fatalf("release %s's claim held by %s: stands %v, error %v; want it freed", released, holder, stands, err)
	}
	if got := holderOf(rig.reg, released); got != "" {
		t.Fatalf("with its release answered, the copy names %q for %s, want nobody", got, released)
	}

	open()
	repaired := rig.awaitRead(report)
	t.Logf("the whole read's report: %+v", repaired)
	if repaired.TookOut != 1 || repaired.PutBack != 0 {
		t.Fatalf("the whole read's report = %+v, want one claim taken out and none put back: the delete it delivered counts once, and the release this registry made while it ran not at all", repaired)
	}
	for _, want := range []string{`msg="role claim repair put back 0 claims and took out 1"`, "took_out_roles=[" + deleted + "]"} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("registry logs %q, want them to contain %q", logs.String(), want)
		}
	}
}

// A claim that neither the session's interest record nor the copy names is renewed again once the
// check has had it put back in the copy. The record is one this build cannot decode, so the
// registration's write replaces it with the registration's own topics, none of them the role's;
// the copy lost the claim just after a check found it equal, so a registration before the next
// check renews nothing. Other sessions and another process of the holder's session are refused
// the role while its claim is absent from the copy. The check finds the claim missing, the whole
// read puts it back, and the next registration renews it within the repair bound and one heartbeat
// of its last renewal, on the registry's clock.
func TestARescanBringsBackAClaimNeitherTheRecordNorTheCopyNames(t *testing.T) {
	t.Parallel()
	const (
		role   = "planner"
		holder = "ses_rescan_holder"
	)
	own := contracts.AgentTopicPrefix + holder
	rig := newRepairRig(t, nil)
	claimRoleAs(t, rig.reg, holder, "m1", role, roleClaimInstance)
	claimed := storedRoleClaim(t, rig.reg, role)
	lastRenewal := time.UnixMilli(claimed.LastAnsweredAt())

	if _, err := rig.interests.Put(holder, []byte(undecodableInterestRecord)); err != nil {
		t.Fatalf("store %s's interest record: %v", holder, err)
	}
	waitFor(t, func() bool {
		_, cached := rig.reg.Cached(holder)
		return !cached
	})
	rig.repair()
	loseRoleClaim(rig.reg, role)

	repairDue := rig.due()
	beat := lastRenewal.Add(contracts.SessionHeartbeat)
	if !beat.Before(repairDue) {
		t.Fatalf("the first registration after the loss comes at %s and the check at %s: the row needs a registration between the loss and the repair",
			beat, repairDue)
	}
	for _, claimant := range []struct {
		session  string
		instance string
	}{
		{session: "ses_rescan_contender", instance: roleClaimSecondInstance},
		{session: holder, instance: roleClaimSecondInstance},
	} {
		request := RoleClaimRequest{
			SessionID: claimant.session, MachineID: "m1", ClientInstanceID: claimant.instance,
			Role: role, Soft: true,
		}
		_, err := rig.reg.SetRoleWithPrevious(testwait.Context(t), request)
		var held *ErrRoleHeld
		if !errors.As(err, &held) || held.Role != role || held.Holder != holder {
			t.Fatalf("claim of %s by %s as %s while the copy lacks it: %v; want refused as held by %s",
				role, claimant.session, claimant.instance, err, holder)
		}
		if stored := storedRoleClaim(t, rig.reg, role); stored.Revision != claimed.Revision ||
			stored.HolderSessionID != holder || stored.ClientInstanceID != roleClaimInstance {
			t.Fatalf("after refusing %s's claim as %s the stored claim is %+v, want the holder's unchanged claim %+v",
				claimant.session, claimant.instance, stored, claimed)
		}
	}
	rig.clock.Set(beat)
	row := rig.register(holder, roleClaimInstance, own)
	if slices.Contains(row.Topics, contracts.RoleTopicPrefix+role) {
		t.Fatalf("the registration's row names %v, want no role topic: the record was to name no role", row.Topics)
	}
	if got := heldRoles(t, rig.reg, holder); len(got) != 0 {
		t.Fatalf("before the check RolesHeldBy(%s) = %v, want nothing: the copy lost the claim", holder, got)
	}
	if stored := storedRoleClaim(t, rig.reg, role); stored.RenewedAt != claimed.RenewedAt {
		t.Fatalf("a registration while neither the record nor the copy names the claim renewed it at %d, want it left at %d",
			stored.RenewedAt, claimed.RenewedAt)
	}

	repaired := rig.repair()
	if repaired.PutBack != 1 {
		t.Fatalf("the whole read's report = %+v, want the lost claim put back", repaired)
	}
	if got := heldRoles(t, rig.reg, holder); !slices.Equal(got, []string{role}) {
		t.Fatalf("after the whole read RolesHeldBy(%s) = %v, want [%s]", holder, got, role)
	}
	// The next registration is the first heartbeat at or after the repair.
	beat = beat.Add(contracts.SessionHeartbeat)
	for beat.Before(repaired.CompletedAt) {
		beat = beat.Add(contracts.SessionHeartbeat)
	}
	rig.clock.Set(beat)
	rig.register(holder, roleClaimInstance, own)
	renewed := storedRoleClaim(t, rig.reg, role)
	if renewed.RenewedAt != beat.UnixMilli() {
		t.Fatalf("the registration at %s after the repair left the claim renewed at %d, want %d: it did not renew the claim the repair put back",
			beat, renewed.RenewedAt, beat.UnixMilli())
	}
	if gap, limit := beat.Sub(lastRenewal), RoleClaimRepairBound+contracts.SessionHeartbeat; gap > limit {
		t.Fatalf("the claim was renewed %s after its last renewal, past the repair bound and one heartbeat (%s)", gap, limit)
	}
	if renewed.HolderSessionID != holder || renewed.ClientInstanceID != roleClaimInstance {
		t.Fatalf("the renewed claim is held by %s as %s, want %s as %s",
			renewed.HolderSessionID, renewed.ClientInstanceID, holder, roleClaimInstance)
	}
	if got := heldRoles(t, rig.reg, holder); !slices.Equal(got, []string{role}) {
		t.Fatalf("after its renewal RolesHeldBy(%s) = %v, want [%s]", holder, got, role)
	}
}

// RoleClaimRepairReport.Err ages the copy's last showing - the last whole read that completed, or
// the last check that found the copy equal to its bucket - against the bound on the registry's
// clock: a registry no read has completed for is reported so, a showing no older than the bound is
// not late, one older is, at the age the report carries, and the next check that finds the copy
// equal, however late, resets the age.
func TestARoleClaimRepairOlderThanItsBoundIsReportedLate(t *testing.T) {
	t.Parallel()
	if report := (&Registry{}).RoleClaimRepair(); report.Err() == nil || report.Completed != 0 {
		t.Fatalf("a registry no read has completed for reports %+v and the repair error %v, want no read and an error", report, report.Err())
	}
	rig := newRepairRig(t, nil)
	if err := rig.reg.RoleClaimRepair().Err(); err != nil {
		t.Fatalf("just after the start's read the repair error = %v, want nil", err)
	}
	rig.clock.Set(repairBase.Add(RoleClaimRepairBound))
	if err := rig.reg.RoleClaimRepair().Err(); err != nil {
		t.Fatalf("the bound after the start's read the repair error = %v, want nil", err)
	}
	late := repairBase.Add(RoleClaimRepairBound + time.Second)
	rig.clock.Set(late)
	if report := rig.reg.RoleClaimRepair(); report.Err() == nil || report.Age != RoleClaimRepairBound+time.Second {
		t.Fatalf("past the bound the report is %+v and the repair error %v, want an error at the age %s", report, report.Err(), RoleClaimRepairBound+time.Second)
	}

	rig.caughtUp()
	if outcome := rig.check(late); outcome != roleCheckEqual {
		t.Fatalf("the late check of a copy equal to its bucket found %v, want it equal", outcome)
	}
	repaired := rig.reg.RoleClaimRepair()
	if !repaired.CompletedAt.Equal(late) {
		t.Fatalf("the late check showed the copy complete at %s, want %s", repaired.CompletedAt, late)
	}
	if err := rig.reg.RoleClaimRepair().Err(); err != nil {
		t.Fatalf("after the late check the repair error = %v, want nil", err)
	}
}

// A resumed read of the role claims is no repair. A whole read puts back a claim the copy lost; then
// a disconnect and a rewatch resume after the revision the copy is complete through, and the
// resumed read delivers a claim another listener wrote meanwhile. The report stays the whole read's:
// its time, what it put back and took out, and the count of whole reads.
func TestAResumedRoleReadIsNoRepair(t *testing.T) {
	t.Parallel()
	const (
		role    = "planner"
		holder  = "ses_lost_claim"
		written = "ses_claim_written_while_away"
	)
	rig := newRepairRig(t, func(roles natsgo.KeyValue) {
		putRoleClaim(t, roles, role, holder, repairBaseNow)
	})
	logs := rig.logs
	loseRoleClaim(rig.reg, role)
	repaired := rig.repair()
	if repaired.PutBack != 1 || repaired.TookOut != 0 {
		t.Fatalf("the whole read's report = %+v, want one claim put back", repaired)
	}
	rig.reg.roleWatcher.Disconnected()
	putRoleClaim(t, rig.roles, "reviewer", written, rig.clock.Now)
	if err := rig.reg.roleWatcher.Rewatch(t.Context(), rig.conn); err != nil {
		t.Fatalf("the rewatch after the disconnect: %v", err)
	}
	waitFor(t, func() bool {
		roles, err := rig.reg.RolesHeldBy(written)
		return err == nil && slices.Equal(roles, []string{"reviewer"}) && rig.reg.roleWatcher.Following()
	})
	if !strings.Contains(logs.String(), "outcome=resumed") {
		t.Fatalf("registry logs %q, want the role claims' warm-up to say the rewatch resumed", logs.String())
	}
	after := rig.reg.RoleClaimRepair()
	if after.Completed != repaired.Completed || after.PutBack != repaired.PutBack || after.TookOut != repaired.TookOut || !after.CompletedAt.Equal(repaired.CompletedAt) {
		t.Fatalf("after the resumed read the report = %+v, want the whole read's %+v unchanged", after, repaired)
	}
}

// No interval reads the whole role bucket into a copy caught up with it. Over ten fake
// minutes the check loop runs at each interval and finds the copy equal: each check shows the copy
// complete at its own stream read's send and keeps the repair inside its bound, the role claim
// watcher begins no read of its own and completes no whole read, and the bucket's consumers are the
// checks' own scans, one per interval, and the reaper's scan, whose pass runs on a consumer of its
// own and is no read of the copy. The watcher arms every wait but a scan's idle wait on the loop's
// own fake (kvwatch.WithAfterFunc), so the ten fake minutes run each wait the watcher arms in them
// as their minutes pass: its stream probes, and a scheduled read, a missed change or a stop's
// unrepaired wait wherever one is armed. Its scan idle waits stay on the wall clock
// (kvwatch.WithScanIdleAfterFunc), where a scan's stall happens.
func TestNoWholeReadOfTheRoleBucketRunsWhileTheWatchFollows(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(repairBase)
	rig := newCheckLoopRigOn(t, fake, func(roles natsgo.KeyValue) {
		putRoleClaim(t, roles, "planner", "ses_follows", repairBaseNow)
	}, roleCheckSeams{}, WithRoleClaimWatch(
		kvwatch.WithAfterFunc(func(d time.Duration, f func()) kvwatch.Timer { return fake.AfterFunc(d, f) }),
		kvwatch.WithScanIdleAfterFunc(func(d time.Duration, f func()) kvwatch.Timer { return time.AfterFunc(d, f) }),
	))
	rig.caughtUp()
	started := rig.reg.RoleClaimRepair()
	reads := rig.reg.roleWatcher.StreamReads()
	creates := testnats.FollowConsumerCreates(t, rig.conn, "KV_"+bus.RoleClaimBucket)
	checks := 0
	for elapsed := time.Duration(0); elapsed+roleCopyCheckInterval <= 10*time.Minute; elapsed += roleCopyCheckInterval {
		rig.advance("the next check's wait", roleCopyCheckInterval)
		attempt := rig.attempt(fmt.Sprintf("the check at %s", rig.fake.Now().Sub(repairBase)))
		checks++
		if attempt.outcome != roleCheckEqual || !attempt.report.CompletedAt.Equal(rig.fake.Now()) || attempt.report.Err() != nil {
			t.Fatalf("the check %s after the start found %v and reports %+v (%v), want it equal, showing the copy complete now", rig.fake.Now().Sub(repairBase), attempt.outcome, attempt.report, attempt.report.Err())
		}
		if checks == 4 {
			if _, err := rig.reg.ReapRoleClaims(context.Background(), func(string) bool { return true }, time.Hour, time.Hour); err != nil {
				t.Fatalf("the reaper's pass: %v", err)
			}
		}
	}
	// The loop's last check falls at the last interval inside the ten minutes; the fake goes on to
	// the tenth minute itself, firing each wait the watcher armed for that last span, before the
	// report, the reads and the consumers are read.
	rig.fake.Advance(repairBase.Add(10 * time.Minute).Sub(rig.fake.Now()))
	after := rig.reg.RoleClaimRepair()
	if after.Completed != started.Completed || after.PutBack != started.PutBack || after.TookOut != started.TookOut {
		t.Fatalf("after ten fake minutes the report = %+v, want %d whole reads as at the start (%+v)", after, started.Completed, started)
	}
	if now := rig.reg.roleWatcher.StreamReads(); now != reads {
		t.Fatalf("over ten fake minutes the role claim watcher began %d reads of its bucket, want none", now-reads)
	}
	if got := creates.Take(t); len(got) != checks+1 {
		t.Fatalf("over ten fake minutes the role bucket's consumers were %+v, want %d: one scan for each of %d checks and the reaper's", got, checks+1, checks)
	}
}

// The reaper's scan fills no copy: a claim the bucket holds and the copy lost is still lost after
// the reaper's pass read it.
func TestTheReapersScanFillsNoCopy(t *testing.T) {
	t.Parallel()
	const (
		role   = "planner"
		holder = "ses_reaped_scan"
	)
	rig := newRepairRig(t, func(roles natsgo.KeyValue) {
		putRoleClaim(t, roles, role, holder, repairBaseNow)
	})
	rig.caughtUp()
	loseRoleClaim(rig.reg, role)
	sweep, err := rig.reg.ReapRoleClaims(context.Background(), func(string) bool { return true }, time.Hour, time.Hour)
	if err != nil {
		t.Fatalf("the reaper's pass: %v", err)
	}
	t.Logf("the reaper's pass: %+v", sweep)
	if got := holderOf(rig.reg, role); got != "" {
		t.Fatalf("after the reaper's pass the copy names %q for %s, want nobody: the reaper's scan filled the copy", got, role)
	}
	if stored := storedRoleClaim(t, rig.reg, role); stored.HolderSessionID != holder {
		t.Fatalf("the bucket's claim of %s names %q after the reaper's pass, want %s", role, stored.HolderSessionID, holder)
	}
}

// The check reads the bucket's metadata alone and fills no copy. At each of two intervals the loop
// makes one scan, whose entries carry no value (jetstream.MetaOnly), and the copy and its holder
// change hook hear nothing; no other consumer is made, and no whole read completes.
func TestTheRoleCopyCheckReadsOnlyMetadataEachInterval(t *testing.T) {
	t.Parallel()
	faults := &roleHandleFaults{}
	rig := newCheckLoopRig(t, func(roles natsgo.KeyValue) {
		putRoleClaim(t, roles, "planner", "ses_metadata_a", repairBaseNow)
		putRoleClaim(t, roles, "reviewer", "ses_metadata_b", repairBaseNow)
	}, roleCheckSeams{}, faults.option())
	rig.caughtUp()
	started := rig.reg.RoleClaimRepair()
	var heard atomic.Int64
	stop := rig.reg.OnRoleHolderChange(func(string) { heard.Add(1) })
	t.Cleanup(stop)
	creates := testnats.FollowConsumerCreates(t, rig.conn, "KV_"+bus.RoleClaimBucket)
	_, _, mark, _ := faults.counts()
	for interval := 1; interval <= 2; interval++ {
		rig.advance("the next check's wait", roleCopyCheckInterval)
		if attempt := rig.attempt(fmt.Sprintf("check %d", interval)); attempt.outcome != roleCheckEqual {
			t.Fatalf("check %d found %v (%v), want the copy equal", interval, attempt.outcome, attempt.err)
		}
		scans := faults.watchesSince(mark)
		if len(scans) != interval {
			t.Fatalf("after check %d the role claim watcher's handle made %d watches, want one for each check", interval, len(scans))
		}
		if scan := scans[interval-1]; scan.entries.Load() != 2 || scan.valueBytes.Load() != 0 {
			t.Fatalf("check %d's scan delivered %d entries with %d bytes of value, want the 2 claims' metadata and no value", interval, scan.entries.Load(), scan.valueBytes.Load())
		}
		if got := creates.Take(t); len(got) != 1 {
			t.Fatalf("check %d made the consumers %+v, want its scan's one", interval, got)
		}
	}
	if n := heard.Load(); n != 0 {
		t.Fatalf("the checks changed %d roles' entries in the copy, want none", n)
	}
	if after := rig.reg.RoleClaimRepair(); after.Completed != started.Completed {
		t.Fatalf("after two checks %d whole reads completed, want %d as before them", after.Completed, started.Completed)
	}
}

// The repair keeps its bound at the worst timing: the loss lands just after a check found the copy
// equal, the next check's setup fails once and is tried 5 s later, and the whole read it asks for
// fails its setup once and is tried again after the watcher's own re-read delay. The claim is back
// within 120 fake seconds of the loss.
func TestALossJustAfterAComparisonIsBackWithinTheRepairBound(t *testing.T) {
	t.Parallel()
	const (
		role   = "planner"
		holder = "ses_lost_after_a_check"
	)
	faults := &roleHandleFaults{}
	rig := newCheckLoopRig(t, func(roles natsgo.KeyValue) {
		putRoleClaim(t, roles, role, holder, repairBaseNow)
	}, roleCheckSeams{}, faults.option(), WithRoleClaimWatch(kvwatch.WithStreamProbeInterval(0)))
	rig.caughtUp()
	rig.advance("the first check's wait", roleCopyCheckInterval)
	if attempt := rig.attempt("the first check"); attempt.outcome != roleCheckEqual {
		t.Fatalf("the first check found %v (%v), want the copy equal", attempt.outcome, attempt.err)
	}
	lostAt := rig.fake.Now()
	loseRoleClaim(rig.reg, role)
	before := rig.reg.RoleClaimRepair()

	// The next check's stream read fails; its retry's goes through, as does that check's
	// certification read after its scan's create (B1), and the whole read's setup read after them
	// fails once.
	faults.failStreamReads(0, 1)
	rig.advance("the next check's wait", roleCopyCheckInterval)
	if attempt := rig.attempt("the next check"); attempt.outcome != roleCheckFailed {
		t.Fatalf("the check whose stream read the test refused found %v, want it failed", attempt.outcome)
	}
	faults.failStreamReads(2, 1)
	rig.advance("the failed check's retry", kvwatch.RereadDelay)
	if attempt := rig.attempt("the retried check"); attempt.outcome != roleCheckDiffers {
		t.Fatalf("the retried check found %v (%v), want the lost claim a difference", attempt.outcome, attempt.err)
	}
	testwait.Until(t, "the whole read's setup to fail once", func() (int, bool) {
		_, failed, _, _ := faults.counts()
		return failed, failed == 2
	})
	// The watcher tries the setup again after its re-read delay, on its own wait.
	rig.fake.Advance(kvwatch.RereadDelay)
	repaired := rig.awaitRead(before)
	if got := holderOf(rig.reg, role); got != holder || repaired.PutBack != 1 {
		t.Fatalf("after the repair the copy names %q for %s and the report is %+v, want %s put back", got, role, repaired, holder)
	}
	if back := repaired.CompletedAt.Sub(lostAt); back > RoleClaimRepairBound {
		t.Fatalf("the claim lost just after a check was back %s after the loss, past the repair bound of %s", back, RoleClaimRepairBound)
	}
	t.Logf("the claim lost just after a check was back %s after the loss", repaired.CompletedAt.Sub(lostAt))
}

// A check whose copy is behind its bucket compares through the revision the copy is complete
// through. A claim the copy lost below it is found, and a claim written above it, which the copy
// has not applied yet, is no difference. With no loss, a check of the same copy is equal and shows
// the copy complete no later than the watcher last showed it, not at the check's own send.
func TestACheckWhoseCopyIsBehindStillFindsALostClaim(t *testing.T) {
	t.Parallel()
	const (
		lost   = "planner"
		holder = "ses_behind_lost"
		later  = "reviewer"
	)
	observed := &observedRoleCache{}
	rig := newRepairRig(t, func(roles natsgo.KeyValue) {
		putRoleClaim(t, roles, lost, holder, repairBaseNow)
	}, observed.option(), WithRoleClaimWatch(kvwatch.WithStreamProbeInterval(0)))
	logs := rig.logs
	rig.caughtUp()
	shown := rig.reg.roleWatcher.ReadPoint().ShownAt
	hold := observed.holdKey(t, later)
	putRoleClaim(t, rig.roles, later, "ses_behind_later", rig.clock.Now)
	testwait.Receive(t, "the watcher to hold the later claim's delivery", hold.reached)

	// The copy is 25 s behind the stream at the check.
	behindAt := rig.clock.Now().Add(25 * time.Second)
	if outcome := rig.check(behindAt); outcome != roleCheckEqual {
		t.Fatalf("the check of a copy behind its bucket by an unapplied claim found %v, want no difference", outcome)
	}
	if completed := rig.reg.RoleClaimRepair().CompletedAt; completed.After(shown) {
		t.Fatalf("the check of a copy behind its bucket showed it complete at %s, past the watcher's own showing %s", completed, shown)
	}

	loseRoleClaim(rig.reg, lost)
	before := rig.reg.RoleClaimRepair()
	if outcome := rig.check(behindAt.Add(roleCopyCheckInterval)); outcome != roleCheckDiffers {
		t.Fatalf("the check of a copy behind its bucket that lost %s's claim found %v, want a difference", lost, outcome)
	}
	line := causeLine(t, logs, roleCopyDiffersCause)
	if !strings.Contains(line, "missing_roles=["+lost+"]") || strings.Contains(line, later) {
		t.Fatalf("the check logged %q, want it to name %s missing and not %s, which the copy has not applied yet", line, lost, later)
	}
	hold.let()
	repaired := rig.awaitRead(before)
	if got := holderOf(rig.reg, lost); got != holder || repaired.PutBack != 1 {
		t.Fatalf("after the whole read the copy names %q for %s and the report is %+v, want %s put back", got, lost, repaired, holder)
	}
}

// A check whose watcher is replaced while it compares repairs nothing and moves no freshness: the
// check is held after its scan while a disconnect and a rewatch move the watcher's generation, so
// it abandons its comparison, though the copy lost a claim. The rewatch resumes, and its
// completion has the loop run a check at once, which finds the loss and has the claim back within
// 120 s of it.
func TestACheckWhoseWatcherIsReplacedDuringItsComparisonRepairsNothingAndMovesNoFreshness(t *testing.T) {
	t.Parallel()
	const (
		role   = "planner"
		holder = "ses_replaced_during_check"
	)
	held := make(chan struct{})
	release := make(chan struct{})
	var holdOnce, releaseOnce sync.Once
	let := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(let)
	rig := newCheckLoopRig(t, func(roles natsgo.KeyValue) {
		putRoleClaim(t, roles, role, holder, repairBaseNow)
	}, roleCheckSeams{scanned: func() {
		first := false
		holdOnce.Do(func() { first = true })
		if first {
			close(held)
			<-release
		}
	}})
	rig.caughtUp()
	lostAt := rig.fake.Now()
	loseRoleClaim(rig.reg, role)
	before := rig.reg.RoleClaimRepair()
	rig.advance("the check's wait", roleCopyCheckInterval)
	testwait.Receive(t, "the check to finish its scan", held)
	rig.reg.roleWatcher.Disconnected()
	if err := rig.reg.roleWatcher.Rewatch(t.Context(), rig.conn); err != nil {
		t.Fatalf("the rewatch: %v", err)
	}
	let()
	abandoned := rig.attempt("the check the rewatch overtook")
	if abandoned.outcome != roleCheckAbandoned || !abandoned.report.CompletedAt.Equal(before.CompletedAt) || abandoned.report.Completed != before.Completed {
		t.Fatalf("the check the rewatch overtook found %v and left the report %+v, want it abandoned with the report as it was (%+v)", abandoned.outcome, abandoned.report, before)
	}
	again := rig.attempt("the check the resumed read's completion runs")
	if again.outcome != roleCheckDiffers {
		t.Fatalf("the check the resumed read's completion ran found %v (%v), want the loss", again.outcome, again.err)
	}
	repaired := rig.awaitRead(before)
	if got := holderOf(rig.reg, role); got != holder {
		t.Fatalf("after the repair the copy names %q for %s, want %s", got, role, holder)
	}
	if back := repaired.CompletedAt.Sub(lostAt); back > RoleClaimRepairBound {
		t.Fatalf("the claim was back %s after the loss, past the repair bound of %s", back, RoleClaimRepairBound)
	}
}

// A claim written between the check's stream read and its comparison is no difference, whether it
// lands before the scan, which then delivers it above the stream read's last sequence, or after
// it, when the copy holds it above that sequence: neither is compared, so no whole read starts.
func TestAClaimWrittenBetweenTheCheckAndItsComparisonIsNoDifference(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// holdScan writes the claim while the check's scan create is held, after its stream
		// read; otherwise the claim is written once the scan has ended (roleCheckSeams.scanned).
		holdScan bool
	}{
		{name: "before the scan", holdScan: true},
		{name: "after the scan"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const role = "planner"
			faults := &roleHandleFaults{}
			var rig *repairRig
			var written atomic.Bool
			write := func() {
				claimRoleAs(t, rig.reg, "ses_written_mid_check", "m1", role, roleClaimInstance)
				written.Store(true)
			}
			seams := roleCheckSeams{}
			if !tc.holdScan {
				seams.scanned = func() {
					if !written.Load() {
						write()
					}
				}
			}
			rig = newRepairRig(t, func(roles natsgo.KeyValue) {
				putRoleClaim(t, roles, "reviewer", "ses_kept", repairBaseNow)
			}, faults.option(), withRoleCheckSeams(seams), WithRoleClaimWatch(kvwatch.WithStreamProbeInterval(0)))
			rig.caughtUp()
			before := rig.reg.RoleClaimRepair()
			checked := make(chan roleCheckOutcome, 1)
			rig.clock.Set(rig.due())
			rig.checkedAt = rig.clock.Now()
			check := func() {
				outcome, err := rig.reg.checkRoleCopy(context.Background(), rig.reg.timerClock())
				if err != nil {
					t.Errorf("the check: %v", err)
				}
				checked <- outcome
			}
			if tc.holdScan {
				hold := faults.holdWatchCreate()
				go check()
				testwait.Receive(t, "the check's scan to wait", hold.reached)
				write()
				hold.let()
			} else {
				go check()
			}
			if outcome := testwait.Receive(t, "the check to compare", checked); outcome != roleCheckEqual {
				t.Fatalf("the check with a claim written %s found %v, want the copy equal", tc.name, outcome)
			}
			if after := rig.reg.RoleClaimRepair(); after.Completed != before.Completed {
				t.Fatalf("the check with a claim written %s completed %d whole reads, want none", tc.name, after.Completed-before.Completed)
			}
		})
	}
}

// A scan can omit a key rewritten while it runs: its old message is removed and its replacement
// arrives after the nil. The leader settles that candidate before a whole read is requested.
// A real delete, purge marker or absent key still repairs the surplus entry.
func TestAnOmittedRoleIsSettledFromTheLeaderBeforeAWholeRead(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"rewritten", "same revision", "deleted", "purged", "absent", "missing beside rewritten", "leader refused"} {
		t.Run(outcome, func(t *testing.T) {
			t.Parallel()
			const role, holder = "planner", "ses_omitted_claim"
			faults := &roleHandleFaults{}
			var omit atomic.Bool
			rig := newRepairRig(t, func(roles natsgo.KeyValue) {
				putRoleClaim(t, roles, role, holder, repairBaseNow)
				putRoleClaim(t, roles, "reviewer", "ses_kept", repairBaseNow)
			}, faults.option(), WithRoleClaimWatch(kvwatch.WithCacheWrapper(func(inner kvwatch.Cache) kvwatch.Cache {
				return missedRoleClaims{Cache: inner, miss: func(entry kvwatch.Entry) bool {
					return omit.Load() && entry.Key == role
				}}
			})))
			rig.caughtUp()
			omit.Store(true)
			rewritten := outcome == "rewritten" || outcome == "missing beside rewritten"
			if outcome == "deleted" || outcome == "purged" || outcome == "absent" {
				if outcome == "deleted" {
					if err := rig.roles.Delete(role); err != nil {
						t.Fatalf("delete the leader's claim: %v", err)
					}
				} else {
					if err := rig.roles.Purge(role); err != nil {
						t.Fatalf("purge the leader's claim: %v", err)
					}
					if outcome == "absent" {
						js, err := rig.conn.JetStream(testnats.MaxWait(t))
						if err != nil {
							t.Fatalf("jetstream: %v", err)
						}
						if err := js.PurgeStream("KV_"+bus.RoleClaimBucket, &natsgo.StreamPurgeRequest{Subject: "$KV." + bus.RoleClaimBucket + "." + role}, natsgo.Context(testwait.Context(t))); err != nil {
							t.Fatalf("remove the leader's marker: %v", err)
						}
					}
				}
				putRoleClaim(t, rig.roles, "reviewer", "ses_kept", rig.clock.Now)
				rig.caughtUp()
			}
			before := rig.reg.RoleClaimRepair()
			reads, asked := rig.reg.roleWatcher.StreamReads(), rig.armed(0)
			through := rig.reg.roleWatcher.ReadPoint().Through
			faults.omitFromNextWatch(role)
			hold := faults.holdWatchCreate()
			t.Cleanup(hold.let)
			at := rig.due()
			rig.clock.Set(at)
			if outcome == "leader refused" {
				faults.mu.Lock()
				faults.failLeader = true
				faults.mu.Unlock()
			}
			done := make(chan checkAttempt, 1)
			go func() {
				found, err := rig.reg.checkRoleCopy(testwait.Context(t), rig.reg.timerClock())
				done <- checkAttempt{outcome: found, err: err}
			}()
			testwait.Receive(t, "the check's scan create after its stream read", hold.reached)
			if rewritten {
				revision := putRoleClaim(t, rig.roles, role, holder, rig.clock.Now)
				if revision <= through {
					t.Fatalf("rewritten claim is at %d, want above the compared revision %d", revision, through)
				}
				if outcome == "missing beside rewritten" {
					loseRoleClaim(rig.reg, "reviewer")
				}
			}
			hold.let()
			got := testwait.Receive(t, "the check to settle the omitted role", done)
			if outcome == "leader refused" {
				after := rig.reg.RoleClaimRepair()
				if got.outcome != roleCheckFailed || !errors.Is(got.err, errRefusedByTheTest) ||
					rig.reg.roleWatcher.StreamReads() != reads || rig.armed(0) != asked || after.Completed != before.Completed || !after.CompletedAt.Equal(before.CompletedAt) {
					t.Fatalf("a refused leader read: outcome %v (%v), reads %d -> %d, whole reads armed %d -> %d, report %+v; want failed with no whole read or freshness",
						got.outcome, got.err, reads, rig.reg.roleWatcher.StreamReads(), asked, rig.armed(0), after)
				}
				return
			}
			if got.err != nil {
				t.Fatalf("the check failed: %v", got.err)
			}
			if outcome == "rewritten" || outcome == "same revision" {
				after := rig.reg.RoleClaimRepair()
				if got.outcome != roleCheckEqual || rig.reg.roleWatcher.StreamReads() != reads || rig.armed(0) != asked ||
					after.Completed != before.Completed || !after.CompletedAt.Equal(at) {
					t.Fatalf("a rewritten key omitted by the scan: outcome %v, reads %d -> %d, whole reads armed %d -> %d, report %+v; want equal, no whole read and freshness at %s",
						got.outcome, reads, rig.reg.roleWatcher.StreamReads(), asked, rig.armed(0), after, at)
				}
				return
			}
			if got.outcome != roleCheckDiffers {
				t.Fatalf("the check found %v for %s, want a difference", got.outcome, outcome)
			}
			omit.Store(false)
			repaired := rig.awaitRead(before)
			if outcome == "missing beside rewritten" {
				if line := causeLine(t, rig.logs, roleCopyDiffersCause); !strings.Contains(line, "surplus=0") || !strings.Contains(line, "missing=1") {
					t.Fatalf("the difference log names a settled key as surplus: %s", line)
				}
				if got := holderOf(rig.reg, "reviewer"); got != "ses_kept" || repaired.PutBack != 1 {
					t.Fatalf("the missing claim was not repaired: holder %q, report %+v", got, repaired)
				}
			} else if got := holderOf(rig.reg, role); got != "" || repaired.TookOut != 1 {
				t.Fatalf("the leader's %s left holder %q and report %+v, want one surplus claim removed", outcome, got, repaired)
			}
		})
	}
}

// A claim released between the check's scan and its comparison is no difference: the scan found
// it live, and the copy no longer holds it, but the release removed the entry the copy held at
// that revision. The release is this listener's own (forgetRoleHolder, an Evict) or another
// listener's, whose delete marker the watcher delivers.
func TestAClaimReleasedBetweenTheCheckAndItsComparisonIsNoDifference(t *testing.T) {
	t.Parallel()
	const (
		role   = "planner"
		holder = "ses_released_mid_check"
	)
	for _, tc := range []struct {
		name    string
		release func(t *testing.T, rig *repairRig)
	}{
		{name: "this listener's release", release: func(t *testing.T, rig *repairRig) {
			if stands, err := rig.reg.releaseRoleClaim(testwait.Context(t), holder, role, releasedByItsProcess); err != nil || stands {
				t.Errorf("release %s's claim: stands %v, error %v; want it freed", role, stands, err)
			}
		}},
		{name: "another listener's release", release: func(t *testing.T, rig *repairRig) {
			if err := rig.roles.Delete(role); err != nil {
				t.Errorf("delete %s's claim: %v", role, err)
			}
			waitFor(t, func() bool { return holderOf(rig.reg, role) == "" })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var rig *repairRig
			var released atomic.Bool
			rig = newRepairRig(t, nil, withRoleCheckSeams(roleCheckSeams{scanned: func() {
				if !released.Swap(true) {
					tc.release(t, rig)
				}
			}}))
			claimRoleAs(t, rig.reg, holder, "m1", role, roleClaimInstance)
			rig.caughtUp()
			before := rig.reg.RoleClaimRepair()
			if outcome := rig.check(rig.due()); outcome != roleCheckEqual {
				t.Fatalf("the check with %s between its scan and its comparison found %v, want the copy equal", tc.name, outcome)
			}
			if after := rig.reg.RoleClaimRepair(); after.Completed != before.Completed {
				t.Fatalf("the check with %s completed %d whole reads, want none", tc.name, after.Completed-before.Completed)
			}
		})
	}
}

// A record the copy refused to decode is no difference while it persists. A malformed record of
// a role lands before the check's first point, gives its role to nobody, and its fence is
// forgotten once the copy is complete through it; two checks an interval apart find the copy
// equal and start no whole read. A claim written over the record, and then a delete of it, each
// clear the refusal; and a whole read that no longer finds a refused record forgets its refusal.
func TestARecordTheCopyRefusedIsNoDifference(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t, nil)
	refusal := func(role string) (uint64, bool) {
		rig.reg.holdersMu.RLock()
		defer rig.reg.holdersMu.RUnlock()
		revision, refused := rig.reg.roleRepair.refused[role]
		return revision, refused
	}
	roles := storeUndecodableRoleClaims(t, rig.roles, "refused", 2)
	waitFor(t, func() bool {
		for _, role := range roles {
			if _, refused := refusal(role); !refused {
				return false
			}
		}
		return true
	})
	revision, _ := refusal(roles[0])
	forgottenRole(t, rig.reg, roles[0], revision)
	before := rig.reg.RoleClaimRepair()
	for check := 1; check <= 2; check++ {
		rig.caughtUp()
		if outcome := rig.check(rig.due()); outcome != roleCheckEqual {
			t.Fatalf("check %d of a copy that refused %v found %v, want no difference", check, roles, outcome)
		}
	}
	if after := rig.reg.RoleClaimRepair(); after.Completed != before.Completed {
		t.Fatalf("two checks over refused records completed %d whole reads, want none", after.Completed-before.Completed)
	}

	putRoleClaim(t, rig.roles, roles[0], "ses_replaced_refusal", rig.clock.Now)
	waitFor(t, func() bool { return holderOf(rig.reg, roles[0]) == "ses_replaced_refusal" })
	if revision, refused := refusal(roles[0]); refused {
		t.Fatalf("a claim written over %s's refused record left its refusal at %d", roles[0], revision)
	}
	if _, err := rig.roles.Put(roles[0], []byte(`["not a role claim"]`)); err != nil {
		t.Fatalf("store a record this build cannot decode under %s: %v", roles[0], err)
	}
	waitFor(t, func() bool { _, refused := refusal(roles[0]); return refused })
	if err := rig.roles.Delete(roles[0]); err != nil {
		t.Fatalf("delete %s: %v", roles[0], err)
	}
	waitFor(t, func() bool { _, refused := refusal(roles[0]); return !refused })

	js, err := rig.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if err := js.PurgeStream("KV_"+bus.RoleClaimBucket, &natsgo.StreamPurgeRequest{Subject: "$KV." + bus.RoleClaimBucket + "." + roles[1]}); err != nil {
		t.Fatalf("purge %s's records: %v", roles[1], err)
	}
	rig.caughtUp()
	before = rig.reg.RoleClaimRepair()
	if !rig.reg.roleWatcher.ReadAgain(rig.reg.roleWatcher.ReadPoint(), roleCopyDiffersCause) {
		t.Fatal("ReadAgain refused the role claim watcher's own point")
	}
	rig.awaitRead(before)
	if revision, refused := refusal(roles[1]); refused {
		t.Fatalf("a whole read that no longer found %s's refused record left its refusal at %d", roles[1], revision)
	}
}

// A rewrite between the check's stream read and its scan cannot date freshness past that stream
// read. The scan is held; K is rewritten above the stream read's last sequence, the copy applies
// the rewrite, and then loses K: the scan finds K above the compared revision, so this check finds
// the copy equal and shows it complete at its own send, before the loss. The next check finds the
// loss and has K back within 120 s of it. Then the copy loses K again and every check's setup
// fails: each tries again 5 s later, no freshness moves, and the repair is reported late no later
// than 120 s after the loss.
func TestARewriteAfterTheCheckSnapshotCannotPostdateFreshness(t *testing.T) {
	t.Parallel()
	const (
		role   = "planner"
		holder = "ses_rewritten"
	)
	faults := &roleHandleFaults{}
	rig := newCheckLoopRig(t, func(roles natsgo.KeyValue) {
		putRoleClaim(t, roles, role, holder, repairBaseNow)
	}, roleCheckSeams{}, faults.option(), WithRoleClaimWatch(kvwatch.WithStreamProbeInterval(0)))
	rig.caughtUp()
	hold := faults.holdWatchCreate()
	rig.advance("the check's wait", roleCopyCheckInterval)
	sent := rig.fake.Now()
	testwait.Receive(t, "the check's scan to wait", hold.reached)
	rewrite := putRoleClaim(t, rig.roles, role, holder, rig.fake.Now)
	waitFor(t, func() bool {
		rig.reg.holdersMu.RLock()
		defer rig.reg.holdersMu.RUnlock()
		return rig.reg.roleHolders.FenceFor(rig.reg.roleViewEpoch(), role) == rewrite
	})
	rig.fake.Advance(time.Second)
	lostAt := rig.fake.Now()
	loseRoleClaim(rig.reg, role)
	hold.let()
	equal := rig.attempt("the check whose scan the rewrite overtook")
	if equal.outcome != roleCheckEqual || !equal.report.CompletedAt.Equal(sent) {
		t.Fatalf("the check whose scan the rewrite overtook found %v and showed the copy complete at %s, want it equal at its own send %s, before the loss at %s",
			equal.outcome, equal.report.CompletedAt, sent, lostAt)
	}
	before := rig.reg.RoleClaimRepair()
	rig.advance("the next check's wait", roleCopyCheckInterval-time.Second)
	if next := rig.attempt("the next check"); next.outcome != roleCheckDiffers {
		t.Fatalf("the next check found %v (%v), want the loss", next.outcome, next.err)
	}
	repaired := rig.awaitRead(before)
	if back := repaired.CompletedAt.Sub(lostAt); holderOf(rig.reg, role) != holder || back > RoleClaimRepairBound {
		t.Fatalf("after the repair the copy names %q for %s, back %s after the loss; want %s within %s", holderOf(rig.reg, role), role, back, holder, RoleClaimRepairBound)
	}

	// The copy loses K again, and every check's setup fails from here.
	lostAgain := rig.fake.Now()
	loseRoleClaim(rig.reg, role)
	shown := rig.reg.RoleClaimRepair().CompletedAt
	faults.failWatchCreates(1 << 20)
	rig.advance("the check after the second loss", roleCopyCheckInterval)
	for retry := 1; ; retry++ {
		attempt := rig.attempt(fmt.Sprintf("failed check %d", retry))
		if attempt.outcome != roleCheckFailed || !attempt.report.CompletedAt.Equal(shown) {
			t.Fatalf("failed check %d found %v and shows the copy complete at %s, want it failed with the showing left at %s", retry, attempt.outcome, attempt.report.CompletedAt, shown)
		}
		err := attempt.report.Err()
		switch age, since := rig.fake.Now().Sub(shown), rig.fake.Now().Sub(lostAgain); {
		case since > RoleClaimRepairBound && err == nil:
			t.Fatalf("failed check %d, %s after the loss, reports the repair inside its bound, want it late past %s", retry, since, RoleClaimRepairBound)
		case age <= RoleClaimRepairBound && err != nil:
			t.Fatalf("failed check %d reports the repair late (%v) %s after the copy was last shown complete, inside the %s bound", retry, err, age, RoleClaimRepairBound)
		}
		if err != nil {
			break
		}
		rig.advance(fmt.Sprintf("failed check %d's retry", retry), kvwatch.RereadDelay)
	}
}

// A role check that finds the stream back at a lower sequence under the same native identity
// takes the watcher's one rollback transition (kvwatch.Watcher.ObserveRollback) before any probe
// does, and no ordinary ReadAgain: the point it took before the rollback asks for nothing after
// it, and exactly one replacement read begins, the first of a new revision space. That read is
// interrupted by a disconnect, and writes take the stream past the old resume point; the rewatch
// that follows still reads in full, since no read of the new space completed, and the copy takes
// the restored older value of the rolled-back key.
func TestTheRoleCheckRepairsARollbackWithTheSameNativeIdentity(t *testing.T) {
	t.Parallel()
	observed := &observedRoleCache{}
	rig := newRoleRollbackRig(t, observed.option())
	stale := rig.reg.roleWatcher.ReadPoint()
	rig.rollBack(t)
	hold := observed.holdKey(t, "f20")
	reads := len(observed.reads())
	if outcome := rig.check(repairBase.Add(time.Second)); outcome != roleCheckRolledBack {
		t.Fatalf("the check of a stream back at %d under its identity found %v, want the rollback", restoredRoleRevision, outcome)
	}
	testwait.Receive(t, "the new revision space's read to reach f20", hold.reached)
	if rig.reg.roleWatcher.ReadAgain(stale, roleCopyDiffersCause) {
		t.Fatalf("ReadAgain took a point from before the rollback (%+v)", stale)
	}
	if outcome := rig.check(repairBase.Add(2 * time.Second)); outcome != roleCheckSkipped {
		t.Fatalf("a check while the rollback's read is under way found %v, want it skipped", outcome)
	}
	begun := observed.reads()[reads:]
	if len(begun) != 1 || !begun[0].Recreated || begun[0].Resumed {
		t.Fatalf("the rollback began the reads %+v, want exactly one whole read, the first of a new revision space", begun)
	}

	// The new space's read is interrupted, and the stream passes the old resume point.
	rig.reg.roleWatcher.Disconnected()
	for i := range cachedRoleRevision - restoredRoleRevision + 5 {
		if _, err := rig.roles.Put(fmt.Sprintf("n%02d", i), roleClaimRecord(rollbackHolder(uint64(i)))); err != nil {
			t.Fatalf("write n%02d: %v", i, err)
		}
	}
	hold.let()
	if err := rig.reg.roleWatcher.Rewatch(t.Context(), rig.conn); err != nil {
		t.Fatalf("the rewatch after the interrupted read: %v", err)
	}
	waitFor(t, func() bool { return rig.reg.roleWatcher.Following() })
	last := observed.reads()[len(observed.reads())-1]
	if last.Resumed {
		t.Fatalf("the rewatch after the new space's interrupted read began %+v, want a whole read", last)
	}
	if got := holderOf(rig.reg, rollbackRole); got != rollbackHolder(restoredRoleRevision) {
		t.Fatalf("after the rewatch the copy names %q for %s, want the restored %q", got, rollbackRole, rollbackHolder(restoredRoleRevision))
	}
	if got := holderOf(rig.reg, removedRole); got != "" {
		t.Fatalf("after the rewatch the copy names %q for %s, which the rollback took out of the stream", got, removedRole)
	}
}

// A check made while a whole read is under way skips: the copy does not follow its bucket, and the
// read under way is the repair. The check creates no consumer of its own, and the read completes.
func TestARoleCheckSkipsAReadAlreadyUnderWay(t *testing.T) {
	t.Parallel()
	observed := &observedRoleCache{}
	rig := newRepairRig(t, func(roles natsgo.KeyValue) {
		putRoleClaim(t, roles, "planner", "ses_skip_a", repairBaseNow)
		putRoleClaim(t, roles, "reviewer", "ses_skip_b", repairBaseNow)
	}, observed.option())
	rig.caughtUp()
	before := rig.reg.RoleClaimRepair()
	hold := observed.holdKey(t, "reviewer")
	if !rig.reg.roleWatcher.ReadAgain(rig.reg.roleWatcher.ReadPoint(), roleCopyDiffersCause) {
		t.Fatal("ReadAgain refused the role claim watcher's own point")
	}
	testwait.Receive(t, "the whole read to reach reviewer", hold.reached)
	creates := testnats.FollowConsumerCreates(t, rig.conn, "KV_"+bus.RoleClaimBucket)
	reads := rig.reg.roleWatcher.StreamReads()
	if outcome := rig.check(rig.due()); outcome != roleCheckSkipped {
		t.Fatalf("a check while a whole read is under way found %v, want it skipped", outcome)
	}
	if got := creates.Take(t); len(got) != 0 || rig.reg.roleWatcher.StreamReads() != reads {
		t.Fatalf("the skipped check made the consumers %+v and began %d reads, want none", got, rig.reg.roleWatcher.StreamReads()-reads)
	}
	hold.let()
	if after := rig.awaitRead(before); after.Completed != before.Completed+1 {
		t.Fatalf("after the skipped check %d whole reads completed, want the one under way", after.Completed-before.Completed)
	}
}

// A comparison whose point a disconnect or a rewatch overtakes after the check read it changes
// nothing: one that found the copy equal publishes no freshness, and one that found a claim lost
// asks for no read.
func TestAComparisonInvalidatedBeforePublicationChangesNothing(t *testing.T) {
	t.Parallel()
	const role = "planner"
	for _, tc := range []struct {
		name string
		lose bool
		// overtake moves the watcher past the comparison's point, and returns once it has.
		overtake func(t *testing.T, rig *repairRig)
	}{
		{name: "a disconnect of an equal copy", overtake: disconnectRoleWatcher},
		{name: "a disconnect of a copy that lost a claim", lose: true, overtake: disconnectRoleWatcher},
		{name: "a rewatch of an equal copy", overtake: rewatchRoleWatcher},
		{name: "a rewatch of a copy that lost a claim", lose: true, overtake: rewatchRoleWatcher},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var rig *repairRig
			var overtaken atomic.Bool
			rig = newRepairRig(t, func(roles natsgo.KeyValue) {
				putRoleClaim(t, roles, role, "ses_overtaken", repairBaseNow)
			}, withRoleCheckSeams(roleCheckSeams{compared: func() {
				if !overtaken.Swap(true) {
					tc.overtake(t, rig)
				}
			}}))
			rig.caughtUp()
			if tc.lose {
				loseRoleClaim(rig.reg, role)
			}
			before := rig.reg.RoleClaimRepair()
			reads := rig.reg.roleWatcher.StreamReads()
			if outcome := rig.check(rig.due()); outcome != roleCheckAbandoned {
				t.Fatalf("the comparison %s overtook found %v, want it abandoned", tc.name, outcome)
			}
			waitFor(t, func() bool { return rig.reg.roleWatcher.StreamReads() > reads })
			after := rig.reg.RoleClaimRepair()
			if !after.CompletedAt.Equal(before.CompletedAt) && after.Completed == before.Completed {
				t.Fatalf("the comparison %s overtook moved the showing from %s to %s", tc.name, before.CompletedAt, after.CompletedAt)
			}
			if tc.lose && rig.reg.roleWatcher.StreamReads() > reads+1 {
				t.Fatalf("the comparison %s overtook asked for a read: %d reads began after it", tc.name, rig.reg.roleWatcher.StreamReads()-reads)
			}
		})
	}
}

// heldCompletionCache is the role claim cache (kvwatch.WithCacheWrapper) whose next whole read's
// completion, once hold is set, waits before the real roleCache.CompleteRead until the test lets
// it go, and reports when that real completion has returned.
type heldCompletionCache struct {
	kvwatch.Cache
	hold      atomic.Bool
	reached   chan struct{}
	release   chan struct{}
	completed chan struct{}
}

func (c *heldCompletionCache) CompleteRead(read kvwatch.Read) {
	if !c.hold.Swap(false) {
		c.Cache.CompleteRead(read)
		return
	}
	close(c.reached)
	<-c.release
	c.Cache.CompleteRead(read)
	close(c.completed)
}

// A whole read's cache completion that was queued before proof invalidation cannot publish
// freshness or count as a completed repair after the invalidation. The read is held before the
// real roleCache.CompleteRead; a real Rewatch whose continuity check fails on age invalidates the
// proof, and its consumer create, and every replacement's, is refused, so no fresh completion
// obscures what the held one records once it is let go: the report's count of whole reads and its
// freshness stay as they were.
func TestAPreInvalidationFullReadPublishesNoRoleFreshness(t *testing.T) {
	t.Parallel()
	cache := &heldCompletionCache{reached: make(chan struct{}), release: make(chan struct{}), completed: make(chan struct{})}
	faults := &roleHandleFaults{}
	rig := newRepairRig(t, func(roles natsgo.KeyValue) {
		putRoleClaim(t, roles, "planner", "ses_full_read_publication", repairBaseNow)
	}, faults.option(), WithRoleClaimWatch(kvwatch.WithStreamProbeInterval(0), kvwatch.WithCacheWrapper(func(inner kvwatch.Cache) kvwatch.Cache {
		cache.Cache = inner
		return cache
	})))
	var release sync.Once
	let := func() { release.Do(func() { close(cache.release) }) }
	t.Cleanup(let)
	rig.caughtUp()
	before := rig.reg.RoleClaimRepair()
	rig.clock.Set(repairBase.Add(time.Second))
	cache.hold.Store(true)
	watcher := rig.reg.roleWatcher
	if !watcher.ReadAgain(watcher.ReadPoint(), "the test's whole read") {
		t.Fatal("ReadAgain refused the current following point")
	}
	testwait.Receive(t, "the whole read to wait before its real cache completion", cache.reached)
	point := watcher.ReadPoint()

	// A real Rewatch continuity check expires the proof, but its consumer create fails. Keep
	// replacement creates refused so no fresh completion obscures the result.
	rig.clock.Set(repairBase.Add(95 * time.Second))
	faults.failWatchCreates(1 << 20)
	if err := watcher.Rewatch(t.Context(), rig.conn); err == nil {
		t.Fatal("the Rewatch whose consumer create is refused succeeded")
	}
	if current := watcher.ReadPoint(); current.ProofGeneration == point.ProofGeneration {
		t.Fatal("the continuity check did not invalidate the held read's proof")
	}
	let()
	testwait.Receive(t, "the old whole read's real cache completion to return", cache.completed)
	after := rig.reg.RoleClaimRepair()
	if after.Completed != before.Completed || !after.CompletedAt.Equal(before.CompletedAt) {
		t.Fatalf("a whole read completed after its proof was invalidated published report %+v, before %+v; want unchanged completion count and freshness", after, before)
	}
}

// disconnectRoleWatcher reports a disconnect to rig's role claim watcher and has it rewatch in
// the background (rewatchInBackground), so its read count moves once the overtaken comparison has
// let its locks go. It runs inside the comparison (roleCheckSeams.compared), on the test's
// goroutine, and waits for nothing there.
func disconnectRoleWatcher(t *testing.T, rig *repairRig) {
	rig.reg.roleWatcher.Disconnected()
	rewatchInBackground(t, rig)
}

// rewatchRoleWatcher moves rig's role claim watcher with a Rewatch. Its install waits for the
// role copy's mutex, which an equal comparison holds while it publishes, so it runs in the
// background (rewatchInBackground), and rewatchRoleWatcher returns once the watcher's generation
// has moved.
func rewatchRoleWatcher(t *testing.T, rig *repairRig) {
	generation := rig.reg.roleWatcher.ReadPoint().Generation
	rewatchInBackground(t, rig)
	waitFor(t, func() bool { return rig.reg.roleWatcher.ReadPoint().Generation != generation })
}

// rewatchInBackground starts a Rewatch of rig's role claim watcher on a goroutine of its own, which
// reports a Rewatch that fails to the test, and has the test's end wait for that Rewatch to return
// (testwait.Receive) before the cleanups registered ahead of this one run: cleanups run last
// registered first, so the rig's, which close its bus client, do not close it under a Rewatch
// still making its watch.
func rewatchInBackground(t *testing.T, rig *repairRig) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := rig.reg.roleWatcher.Rewatch(context.Background(), rig.conn); err != nil {
			t.Errorf("the rewatch: %v", err)
		}
	}()
	t.Cleanup(func() { testwait.Receive(t, "the background rewatch of the role claim watcher to return", done) })
}

// A local release during the comparison is no difference even when the entry's fence is gone:
// the claim at R is released after the check's scan found it, the release fences the role one
// past it (Evict(R+1)), a write of another role took the stream past R+1 before the check, and the
// copy, complete through the release's marker, forgets the fence before the comparison. The
// revision the copy held when the release removed the entry covers R, so no whole read starts.
func TestALocalReleaseDuringComparisonStartsNoWholeRead(t *testing.T) {
	t.Parallel()
	const (
		role   = "planner"
		holder = "ses_released_during_comparison"
	)
	var rig *repairRig
	var released atomic.Bool
	rig = newRepairRig(t, nil, withRoleCheckSeams(roleCheckSeams{scanned: func() {
		if released.Swap(true) {
			return
		}
		ctx := testwait.Context(t)
		if stands, err := rig.reg.releaseRoleClaim(ctx, holder, role, releasedByItsProcess); err != nil || stands {
			t.Errorf("release %s's claim: stands %v, error %v; want it freed", role, stands, err)
			return
		}
		state, err := rig.reg.roleWatcher.KV().ReadStreamState(ctx)
		if err != nil {
			t.Errorf("read the role bucket's stream: %v", err)
			return
		}
		forgottenRole(t, rig.reg, role, state.LastSeq)
	}}))
	claimRoleAs(t, rig.reg, holder, "m1", role, roleClaimInstance)
	claimed := storedRoleClaim(t, rig.reg, role)
	putRoleClaim(t, rig.roles, "reviewer", "ses_after_the_claim", rig.clock.Now)
	rig.caughtUp()
	if state, err := rig.reg.roleWatcher.KV().ReadStreamState(t.Context()); err != nil || state.LastSeq < claimed.Revision+1 {
		t.Fatalf("the stream's last sequence is %d (%v), want at least %d: the release's fence must lie inside the comparison", state.LastSeq, err, claimed.Revision+1)
	}
	before := rig.reg.RoleClaimRepair()
	if outcome := rig.check(rig.due()); outcome != roleCheckEqual {
		t.Fatalf("the check with a local release during its comparison found %v, want the copy equal", outcome)
	}
	if after := rig.reg.RoleClaimRepair(); after.Completed != before.Completed {
		t.Fatalf("the check with a local release during its comparison completed %d whole reads, want none", after.Completed-before.Completed)
	}
}

// Failed checks retry 5 s later, not a whole interval: two checks whose scans' creates fail are
// each tried again 5 fake seconds after they failed, and the third compares and shows the copy
// complete at its own send. Shutdown ends the loop while a failed check's retry waits, and no
// attempt follows.
func TestFailedRoleChecksRetryAfterFiveSecondsUntilTheyCompare(t *testing.T) {
	t.Parallel()
	faults := &roleHandleFaults{}
	rig := newCheckLoopRig(t, nil, roleCheckSeams{}, faults.option())
	rig.caughtUp()
	faults.failWatchCreates(2)
	rig.advance("the check's wait", roleCopyCheckInterval)
	for failed := 1; failed <= 2; failed++ {
		if attempt := rig.attempt(fmt.Sprintf("failed check %d", failed)); attempt.outcome != roleCheckFailed {
			t.Fatalf("check %d, whose scan the test refused, found %v, want it failed", failed, attempt.outcome)
		}
		rig.advance(fmt.Sprintf("failed check %d's retry", failed), kvwatch.RereadDelay)
	}
	compared := rig.attempt("the third check")
	if want := repairBase.Add(roleCopyCheckInterval + 2*kvwatch.RereadDelay); compared.outcome != roleCheckEqual || !compared.report.CompletedAt.Equal(want) {
		t.Fatalf("the third check found %v and showed the copy complete at %s, want it equal at its send %s", compared.outcome, compared.report.CompletedAt, want)
	}
	if _, _, _, refused := faults.counts(); refused != 2 {
		t.Fatalf("the failed checks had %d scan creates refused, want one each", refused)
	}

	faults.failWatchCreates(1)
	rig.advance("the next check's wait", roleCopyCheckInterval-2*kvwatch.RereadDelay)
	if attempt := rig.attempt("the check before the shutdown"); attempt.outcome != roleCheckFailed {
		t.Fatalf("the check before the shutdown found %v, want it failed", attempt.outcome)
	}
	rig.fake.AwaitArmedAt(t, "the failed check's retry", rig.fake.Now().Add(kvwatch.RereadDelay))
	rig.stop()
	rig.fake.Advance(kvwatch.RereadDelay)
	testwait.Quiet(t, "an attempt after the shutdown", rig.outcomes, time.Second, "the loop returned before the retry's wait passed, so no attempt can follow")
}

// A comparison that runs past its whole-attempt deadline must not publish freshness, including
// when its scan finished before the deadline and publication follows it: the attempt's clock is
// moved past roleCopyCheckDeadline once it has compared the copy equal, and the attempt fails with
// an error and leaves the copy's freshness where it was.
func TestAnExpiredRoleComparisonPublishesNothing(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(repairBase)
	rig := newRepairRig(t, nil, WithClock(fake.Now))
	rig.caughtUp()
	before := rig.reg.RoleClaimRepair()
	fake.Set(fake.Now().Add(time.Second))
	rig.reg.roleCheck.compared = func() {
		fake.Set(fake.Now().Add(roleCopyCheckDeadline + time.Second))
	}
	outcome, err := rig.reg.checkRoleCopy(context.Background(), fake)
	after := rig.reg.RoleClaimRepair()
	if outcome != roleCheckFailed || err == nil || !after.CompletedAt.Equal(before.CompletedAt) {
		t.Fatalf("comparison past its deadline: outcome=%v err=%v CompletedAt=%s, before=%s; want failed with an error and unchanged freshness", outcome, err, after.CompletedAt, before.CompletedAt)
	}
}

// A comparison that runs past its whole-attempt deadline asks for no whole read either: the copy
// lost a claim, the attempt's clock is moved past roleCopyCheckDeadline once it has found the
// difference, and the attempt fails with an error, begins no read and leaves the report and the
// copy as they were. The next attempt, inside its own deadline, finds the loss again and its whole
// read puts the claim back.
func TestAnExpiredRoleComparisonAsksForNoWholeRead(t *testing.T) {
	t.Parallel()
	const (
		role   = "planner"
		holder = "ses_expired_comparison"
	)
	fake := clocktest.New(repairBase)
	rig := newRepairRig(t, func(roles natsgo.KeyValue) {
		putRoleClaim(t, roles, role, holder, repairBaseNow)
	}, WithClock(fake.Now))
	rig.caughtUp()
	loseRoleClaim(rig.reg, role)
	before := rig.reg.RoleClaimRepair()
	reads := rig.reg.roleWatcher.StreamReads()
	asked := rig.armed(0)
	fake.Set(fake.Now().Add(time.Second))
	rig.reg.roleCheck.compared = func() {
		fake.Set(fake.Now().Add(roleCopyCheckDeadline + time.Second))
	}
	outcome, err := rig.reg.checkRoleCopy(context.Background(), fake)
	if outcome != roleCheckFailed || err == nil {
		t.Fatalf("a comparison that found a difference past its deadline: outcome=%v err=%v; want failed with an error", outcome, err)
	}
	// A whole read asked for (kvwatch.Watcher.ReadAgain) arms its wait, with no delay, before the
	// attempt returns, and nothing else arms one now.
	if armed := rig.armed(0) - asked; armed != 0 {
		t.Fatalf("the expired comparison armed %d whole reads, want none", armed)
	}
	after := rig.reg.RoleClaimRepair()
	if began := rig.reg.roleWatcher.StreamReads() - reads; began != 0 || after.Completed != before.Completed || !after.CompletedAt.Equal(before.CompletedAt) {
		t.Fatalf("after the expired comparison %d reads began and the report is %+v, want no read and the report %+v unchanged", began, after, before)
	}
	if got := holderOf(rig.reg, role); got != "" {
		t.Fatalf("after the expired comparison the copy names %q for %s, want the loss left for the next attempt", got, role)
	}

	rig.reg.roleCheck.compared = nil
	if outcome, err := rig.reg.checkRoleCopy(context.Background(), fake); outcome != roleCheckDiffers {
		t.Fatalf("the next attempt found %v (%v), want the difference", outcome, err)
	}
	repaired := rig.awaitRead(before)
	if got := holderOf(rig.reg, role); got != holder || repaired.PutBack != 1 {
		t.Fatalf("after the next attempt's whole read the copy names %q for %s and the report is %+v, want %s put back", got, role, repaired, holder)
	}
}

// One completion notification survives the comparison it arrives during. A check is held after its
// scan; a disconnect and a rewatch that resumes complete a read meanwhile, whose completion asks
// the loop for a check while one runs. The held check, let go, abandons its overtaken point, and
// exactly one new check runs at once, with no interval passed, and finds the copy equal.
func TestADisconnectDuringACheckEndsItAndTheNextResumeRunsOneAgain(t *testing.T) {
	t.Parallel()
	held := make(chan struct{})
	release := make(chan struct{})
	var holdOnce, releaseOnce sync.Once
	let := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(let)
	rig := newCheckLoopRig(t, func(roles natsgo.KeyValue) {
		putRoleClaim(t, roles, "planner", "ses_resumed_during_check", repairBaseNow)
	}, roleCheckSeams{scanned: func() {
		first := false
		holdOnce.Do(func() { first = true })
		if first {
			close(held)
			<-release
		}
	}})
	rig.caughtUp()
	rig.advance("the check's wait", roleCopyCheckInterval)
	testwait.Receive(t, "the check to finish its scan", held)
	at := rig.fake.Now()
	rig.reg.roleWatcher.Disconnected()
	if err := rig.reg.roleWatcher.Rewatch(t.Context(), rig.conn); err != nil {
		t.Fatalf("the rewatch: %v", err)
	}
	waitFor(t, func() bool { return rig.reg.roleWatcher.Following() })
	let()
	if attempt := rig.attempt("the held check"); attempt.outcome != roleCheckAbandoned {
		t.Fatalf("the check the disconnect overtook found %v, want it abandoned", attempt.outcome)
	}
	again := rig.attempt("the check the resumed read asked for")
	if again.outcome != roleCheckEqual || !rig.fake.Now().Equal(at) {
		t.Fatalf("the check the resumed read asked for found %v at %s, want the copy equal at once, at %s", again.outcome, rig.fake.Now(), at)
	}
	testwait.Quiet(t, "a third check", rig.outcomes, time.Second, "one notification asked for one check, and no interval passed")
}

// Each change the watch delivers corrects its role in the copy with no whole read: another
// listener's claim, its holder's change and its delete each reach the copy, and no read of the
// bucket begins or completes.
func TestEachWatchedRoleChangeCorrectsItsRoleWithNoWholeRead(t *testing.T) {
	t.Parallel()
	const role = "planner"
	rig := newRepairRig(t, nil)
	before := rig.reg.RoleClaimRepair()
	reads := rig.reg.roleWatcher.StreamReads()
	putRoleClaim(t, rig.roles, role, "ses_watched_first", rig.clock.Now)
	waitFor(t, func() bool { return holderOf(rig.reg, role) == "ses_watched_first" })
	putRoleClaim(t, rig.roles, role, "ses_watched_second", rig.clock.Now)
	waitFor(t, func() bool { return holderOf(rig.reg, role) == "ses_watched_second" })
	if err := rig.roles.Delete(role); err != nil {
		t.Fatalf("delete %s's claim: %v", role, err)
	}
	waitFor(t, func() bool { return holderOf(rig.reg, role) == "" })
	if after := rig.reg.RoleClaimRepair(); after.Completed != before.Completed || rig.reg.roleWatcher.StreamReads() != reads {
		t.Fatalf("the watched changes completed %d whole reads and began %d reads, want none", after.Completed-before.Completed, rig.reg.roleWatcher.StreamReads()-reads)
	}
}

// A disconnect runs the continuity check, and the role copy resumes when it passes: the rewatch
// resumes after the revision the copy is complete through, delivers the claim another listener
// wrote while the connection was down, and is no whole read and no repair.
func TestADisconnectWhoseContinuityHoldsResumesTheRoleCopy(t *testing.T) {
	t.Parallel()
	observed := &observedRoleCache{}
	rig := newRepairRig(t, func(roles natsgo.KeyValue) {
		putRoleClaim(t, roles, "planner", "ses_before_the_outage", repairBaseNow)
	}, observed.option())
	logs := rig.logs
	before := rig.reg.RoleClaimRepair()
	rig.reg.roleWatcher.Disconnected()
	putRoleClaim(t, rig.roles, "reviewer", "ses_written_in_the_outage", rig.clock.Now)
	if err := rig.reg.roleWatcher.Rewatch(t.Context(), rig.conn); err != nil {
		t.Fatalf("the rewatch: %v", err)
	}
	waitFor(t, func() bool {
		return holderOf(rig.reg, "reviewer") == "ses_written_in_the_outage" && rig.reg.roleWatcher.Following()
	})
	if last := observed.reads()[len(observed.reads())-1]; !last.Resumed {
		t.Fatalf("the rewatch after a short outage began %+v, want a resumed read", last)
	}
	if !strings.Contains(logs.String(), "outcome=resumed") {
		t.Fatalf("registry logs %q, want the role claims' warm-up to say the rewatch resumed", logs.String())
	}
	if after := rig.reg.RoleClaimRepair(); after.Completed != before.Completed || after.PutBack != before.PutBack || after.TookOut != before.TookOut {
		t.Fatalf("after the resumed read the report = %+v, want the whole read's %+v unchanged", after, before)
	}
}

// A completed resumed read of the role claims runs one check at once, after the copy follows the
// bucket again: the check does not skip, it finds the copy equal, and it shows the copy complete
// at its send, so the repair stays inside its bound across the outage with no whole read.
func TestACompletedResumedRoleReadRunsOneCheckAtOnce(t *testing.T) {
	t.Parallel()
	rig := newCheckLoopRig(t, func(roles natsgo.KeyValue) {
		putRoleClaim(t, roles, "planner", "ses_resumed_check", repairBaseNow)
	}, roleCheckSeams{})
	rig.caughtUp()
	before := rig.reg.RoleClaimRepair()
	rig.reg.roleWatcher.Disconnected()
	rig.fake.Advance(50 * time.Second)
	if err := rig.reg.RoleClaimRepair().Err(); err != nil {
		t.Fatalf("50 s into the outage the repair error = %v, want nil", err)
	}
	if err := rig.reg.roleWatcher.Rewatch(t.Context(), rig.conn); err != nil {
		t.Fatalf("the rewatch: %v", err)
	}
	attempt := rig.attempt("the check the resumed read asked for")
	if attempt.outcome != roleCheckEqual || !attempt.report.CompletedAt.Equal(rig.fake.Now()) || attempt.report.Err() != nil {
		t.Fatalf("the check the resumed read asked for found %v and reports %+v (%v), want it equal, showing the copy complete now", attempt.outcome, attempt.report, attempt.report.Err())
	}
	if attempt.report.Completed != before.Completed {
		t.Fatalf("across the outage %d whole reads completed, want none", attempt.report.Completed-before.Completed)
	}
	rig.fake.Advance(RoleClaimRepairBound - time.Second)
	if err := rig.reg.RoleClaimRepair().Err(); err != nil {
		t.Fatalf("a bound after the outage's check the repair error = %v, want nil", err)
	}
}

// holdRoleWatcherLost has the server lose the role claim watcher's ordered consumer and keeps
// nats.go from making it again (testnats.HoldConsumerLost), once the consumer reports every record
// of the stream delivered and the registry's connection has read them, so the copy is delivered
// nothing more while the hold lasts.
func holdRoleWatcherLost(t *testing.T, rig *repairRig) *testnats.ConsumerHold {
	t.Helper()
	rig.caughtUp()
	const stream = "KV_" + bus.RoleClaimBucket
	admin := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(admin.Close)
	js, err := jetstream.New(admin)
	if err != nil {
		t.Fatalf("admin JetStream: %v", err)
	}
	consumer := testwait.Until(t, "the role claim watcher's consumer to report every record delivered", func() (string, bool) {
		s, err := js.Stream(t.Context(), stream)
		if err != nil {
			return "", false
		}
		last := s.CachedInfo().State.LastSeq
		lister := s.ListConsumers(t.Context())
		var found []*jetstream.ConsumerInfo
		for info := range lister.Info() {
			found = append(found, info)
		}
		if len(found) != 1 {
			return "", false
		}
		return found[0].Name, found[0].Delivered.Stream == last && found[0].NumPending == 0
	})
	if err := rig.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the registry's connection: %v", err)
	}
	return testnats.HoldConsumerLost(t, admin, stream, consumer)
}

// A missed change starts one whole read: the role claim watcher's consumer is lost and held so, so
// a claim another listener writes never reaches the copy; a probe finds the copy behind, and once
// the missed-change bound has passed since that probe's send the watcher reads the bucket whole,
// which puts the claim in the listing within the bound and one read. The repair stays in its bound
// and the view answers meanwhile. Control: with the missed-change read taken off, the claim stays
// missing past the bound.
func TestAMissedRoleChangeStartsOneWholeRead(t *testing.T) {
	t.Parallel()
	const (
		role   = "planner"
		holder = "ses_missed_change"
	)
	t.Run("a watcher with the missed-change read", func(t *testing.T) {
		t.Parallel()
		rig := newRepairRig(t, nil)
		holdRoleWatcherLost(t, rig)
		before := rig.reg.RoleClaimRepair()
		writtenAt := rig.clock.Now()
		putRoleClaim(t, rig.roles, role, holder, rig.clock.Now)
		wait := missedChangeWait(t, rig)
		if err := rig.reg.RoleClaimRepair().Err(); err != nil || rig.reg.RoleViewErr() != nil || holderOf(rig.reg, role) != "" {
			t.Fatalf("with the copy behind, the repair error is %v, the view's %v and the copy names %q for %s; want both nil and the claim missing",
				err, rig.reg.RoleViewErr(), holderOf(rig.reg, role), role)
		}
		rig.clock.Set(writtenAt.Add(roleMissedChangeBound))
		wait.Fire()
		repaired := rig.awaitRead(before)
		if got := rolesBySession(t, rig.reg)[holder]; !slices.Equal(got, []string{role}) {
			t.Fatalf("after the missed change's whole read RolesBySession gives %s %v, want [%s]", holder, got, role)
		}
		if back := repaired.CompletedAt.Sub(writtenAt); back > roleMissedChangeBound || repaired.PutBack != 1 || repaired.Err() != nil {
			t.Fatalf("the missed change's whole read reports %+v (%v), %s after the write; want the claim put back within %s", repaired, repaired.Err(), back, roleMissedChangeBound)
		}
	})
	t.Run("control: a watcher with no missed-change read", func(t *testing.T) {
		t.Parallel()
		rig := newRepairRig(t, nil, WithRoleClaimWatch(kvwatch.WithMissedChangeRead(0)))
		holdRoleWatcherLost(t, rig)
		before := rig.reg.RoleClaimRepair()
		reads := rig.reg.roleWatcher.StreamReads()
		asked := rig.armed(0)
		putRoleClaim(t, rig.roles, role, holder, rig.clock.Now)
		rig.clock.Set(rig.clock.Now().Add(2 * roleMissedChangeBound))
		// Two probes end after the write: the second began after the first ended, so after the
		// claim was stored, and found the copy behind; a watcher with a missed-change read arms
		// its wait inside that probe, before the probe arms the next.
		rig.probesEnded(rig.armed(kvwatch.StreamProbeInterval), 2)
		if wait := rig.waits.Armed(); wait != nil {
			t.Fatalf("a watcher with no missed-change read armed a wait of %s", wait.Delay())
		}
		if armed := rig.armed(0) - asked; armed != 0 {
			t.Fatalf("a watcher with no missed-change read armed %d whole reads, want none", armed)
		}
		if got := holderOf(rig.reg, role); got != "" || rig.reg.RoleClaimRepair().Completed != before.Completed || rig.reg.roleWatcher.StreamReads() != reads {
			t.Fatalf("a watcher with no missed-change read names %q for %s and began %d reads, want the claim still missing and no read", got, role, rig.reg.roleWatcher.StreamReads()-reads)
		}
	})
}

// A lag that heals within the bound starts no whole read: the copy's delivery of a claim is held
// past a probe, which finds the copy behind and arms the missed change, and let go before the
// bound; the claim's delivery applies the probe, which disarms the wait, and no whole read begins.
func TestALagThatHealsWithinTheBoundStartsNoWholeRead(t *testing.T) {
	t.Parallel()
	const role = "planner"
	observed := &observedRoleCache{}
	rig := newRepairRig(t, nil, observed.option())
	before := rig.reg.RoleClaimRepair()
	reads := rig.reg.roleWatcher.StreamReads()
	hold := observed.holdKey(t, role)
	putRoleClaim(t, rig.roles, role, "ses_lagging", rig.clock.Now)
	testwait.Receive(t, "the watcher to hold the claim's delivery", hold.reached)
	wait := missedChangeWait(t, rig)
	shown := rig.reg.roleWatcher.ReadPoint().ShownAt
	rig.clock.Set(rig.clock.Now().Add(roleMissedChangeBound - time.Second))
	hold.let()
	waitFor(t, func() bool { return holderOf(rig.reg, role) == "ses_lagging" && rig.waits.Armed() == nil })
	asked := rig.armed(0)
	// Fire runs the missed change on this goroutine, and a whole read it asked for would arm its
	// wait, with no delay, before Fire returns.
	wait.Fire()
	if armed := rig.armed(0) - asked; armed != 0 {
		t.Fatalf("the missed change fired after the lag healed armed %d whole reads, want none", armed)
	}
	if after := rig.reg.RoleClaimRepair(); after.Completed != before.Completed || rig.reg.roleWatcher.StreamReads() != reads {
		t.Fatalf("the healed lag completed %d whole reads and began %d reads, want none", after.Completed-before.Completed, rig.reg.roleWatcher.StreamReads()-reads)
	}
	if now := rig.reg.roleWatcher.ReadPoint().ShownAt; now.Before(shown) {
		t.Fatalf("the healed lag moved the watcher's showing back from %s to %s", shown, now)
	}
}

// A missed change's whole read puts back and takes out as a whole read does: with the watcher's
// consumer held lost, a claim another listener writes is missing from the copy and one it deletes
// stays there; the whole read the missed change starts puts back the one and takes out the other.
func TestAMissedChangesWholeReadPutsBackAndTakesOut(t *testing.T) {
	t.Parallel()
	const (
		written = "planner"
		deleted = "reviewer"
	)
	rig := newRepairRig(t, func(roles natsgo.KeyValue) {
		putRoleClaim(t, roles, deleted, "ses_deleted_while_lost", repairBaseNow)
	})
	holdRoleWatcherLost(t, rig)
	before := rig.reg.RoleClaimRepair()
	at := rig.clock.Now()
	putRoleClaim(t, rig.roles, written, "ses_written_while_lost", rig.clock.Now)
	if err := rig.roles.Delete(deleted); err != nil {
		t.Fatalf("delete %s's claim: %v", deleted, err)
	}
	wait := missedChangeWait(t, rig)
	rig.clock.Set(at.Add(roleMissedChangeBound))
	wait.Fire()
	repaired := rig.awaitRead(before)
	if repaired.PutBack != 1 || repaired.TookOut != 1 {
		t.Fatalf("the missed change's whole read reports %+v, want one claim put back and one taken out", repaired)
	}
	if holderOf(rig.reg, written) != "ses_written_while_lost" || holderOf(rig.reg, deleted) != "" {
		t.Fatalf("after the missed change's whole read the copy names %q for %s and %q for %s, want the written claim and nobody",
			holderOf(rig.reg, written), written, holderOf(rig.reg, deleted), deleted)
	}
}

// The rollback rows' records: K (rollbackRole) at restoredRoleRevision and again at
// cachedRoleRevision, and a filler role at every other revision, each record one size, so the cut
// keeps exactly the first restoredRoleRevision of them. removedRole is the filler at
// cachedRoleRevision-1, which the rollback takes out of the stream.
const (
	rollbackRole         = "key"
	restoredRoleRevision = 40
	cachedRoleRevision   = 80
	removedRole          = "f78"
)

// rollbackHolder is the holder the rollback rows' claim at revision names: three digits, so every
// record is one size.
func rollbackHolder(revision uint64) string { return fmt.Sprintf("ses_%03d", revision) }

// roleClaimRecord is a claim naming holder as the bucket stores it.
func roleClaimRecord(holder string) []byte {
	return []byte(`{"holder_session_id":"` + holder + `"}`)
}

// roleRollbackRig is a repairRig on a server of the row's own, whose role bucket the row can take
// back to a lower sequence under the same identity (testnats.Server.CutStream). The registry's
// connection reconnects through the cut, and its role claim watcher arms no stream probe, so only
// the row's own check observes the rollback.
type roleRollbackRig struct {
	*repairRig
	server *testnats.Server
	admin  *natsgo.Conn
}

// newRoleRollbackRig starts the row's server, writes the rollback rows' records, and opens the rig
// with options after the rig's own.
func newRoleRollbackRig(t *testing.T, options ...OpenOption) *roleRollbackRig {
	t.Helper()
	server, uri := testnats.Start(t)
	connect := func(role string) *natsgo.Conn {
		conn, err := natsgo.Connect(uri, natsgo.Name(t.Name()+" "+role), natsgo.MaxReconnects(-1), natsgo.ReconnectWait(10*time.Millisecond))
		if err != nil {
			t.Fatalf("connect the %s connection: %v", role, err)
		}
		t.Cleanup(conn.Close)
		return conn
	}
	admin, conn := connect("test"), connect("registry")
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	// Two revisions of each key are kept, so K's record at restoredRoleRevision is still in the
	// stream once K is written again at cachedRoleRevision, and the cut leaves it K's last.
	roles, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.RoleClaimBucket, History: 2, Storage: natsgo.FileStorage})
	if err != nil {
		t.Fatalf("create the role bucket: %v", err)
	}
	filler := 0
	for revision := uint64(1); revision <= cachedRoleRevision; revision++ {
		key := rollbackRole
		if revision != restoredRoleRevision && revision != cachedRoleRevision {
			filler++
			key = fmt.Sprintf("f%02d", filler)
		}
		if written, err := roles.Put(key, roleClaimRecord(rollbackHolder(revision))); err != nil || written != revision {
			t.Fatalf("put %s as the bucket's record %d: revision %d, %v", key, revision, written, err)
		}
	}
	rig := &roleRollbackRig{server: server, admin: admin}
	rig.repairRig = openRepairRig(t, conn, nil, append([]OpenOption{WithRoleClaimWatch(kvwatch.WithStreamProbeInterval(0))}, options...)...)
	if got := holderOf(rig.reg, rollbackRole); got != rollbackHolder(cachedRoleRevision) {
		t.Fatalf("after the start's read the copy names %q for %s, want %q", got, rollbackRole, rollbackHolder(cachedRoleRevision))
	}
	return rig
}

// rollBack takes the role bucket's stream back to its restoredRoleRevision-th record under the
// same creation time, while the copy holds K at cachedRoleRevision. The watcher's consumer is held
// lost from before the cut, so nothing more is delivered to it; the cut restarts the server, the
// registry's connection reconnects, and rollBack returns once the test's own read finds the stream
// back at restoredRoleRevision.
func (rig *roleRollbackRig) rollBack(t *testing.T) {
	t.Helper()
	const stream = "KV_" + bus.RoleClaimBucket
	js, err := rig.admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	info, err := js.StreamInfo(stream)
	if err != nil || info.State.LastSeq != cachedRoleRevision {
		t.Fatalf("before the cut the stream reads %+v, %v: want its last sequence %d", info, err, cachedRoleRevision)
	}
	created := info.Created
	holdRoleWatcherLostOn(t, rig.repairRig, rig.admin)
	before := rig.conn.Stats().Reconnects
	size, kept := rig.server.CutStream(t, stream, func(size int64) int64 { return size / cachedRoleRevision * restoredRoleRevision })
	t.Logf("cut the role stream's first message block from %d bytes to %d", size, kept)
	testwait.Until(t, "the registry's connection to reconnect and the cut stream to answer", func() (string, bool) {
		if rig.conn.Status() != natsgo.CONNECTED || rig.conn.Stats().Reconnects <= before || rig.admin.Status() != natsgo.CONNECTED {
			return "reconnecting", false
		}
		info, err := js.StreamInfo(stream)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("last sequence %d, created %s", info.State.LastSeq, info.Created), info.State.LastSeq == restoredRoleRevision && info.Created.Equal(created)
	})
}

// holdRoleWatcherLostOn is holdRoleWatcherLost through admin, a connection of the row's own server.
func holdRoleWatcherLostOn(t *testing.T, rig *repairRig, admin *natsgo.Conn) *testnats.ConsumerHold {
	t.Helper()
	const stream = "KV_" + bus.RoleClaimBucket
	js, err := jetstream.New(admin)
	if err != nil {
		t.Fatalf("admin JetStream: %v", err)
	}
	consumer := testwait.Until(t, "the role claim watcher's consumer to report every record delivered", func() (string, bool) {
		s, err := js.Stream(t.Context(), stream)
		if err != nil {
			return "", false
		}
		last := s.CachedInfo().State.LastSeq
		lister := s.ListConsumers(t.Context())
		var found []*jetstream.ConsumerInfo
		for info := range lister.Info() {
			found = append(found, info)
		}
		if len(found) != 1 {
			return "", false
		}
		return found[0].Name, found[0].Delivered.Stream == last && found[0].NumPending == 0
	})
	if err := rig.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the registry's connection: %v", err)
	}
	return testnats.HoldConsumerLost(t, admin, stream, consumer)
}
