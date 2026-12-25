package startup

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/duty/dutytest"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/hubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// runLoop runs the announcer's loop build makes as dutytest.RunWoken runs it, until the test ends.
func runLoop(t *testing.T, build func(ctx context.Context) duty.WokenLoop) *dutytest.Run {
	t.Helper()
	return dutytest.RunWoken(t, dutytest.Loop{Name: "the announcer's loop", Build: build, Register: t.Cleanup})
}

// waitingWhere takes the loop's waits until one at which it waits for a wake or for a due time
// still ahead on its clock, of which holds is true, and answers it. The loop's clock is a fake
// nothing moves, so a due time a pass asked for never comes, and only a wake runs a pass.
func waitingWhere(t *testing.T, run *dutytest.Run, fake *clocktest.Fake, what string, holds func(dutytest.Wait) bool) dutytest.Wait {
	t.Helper()
	for {
		wait := run.Next(t, what)
		if (!wait.OK || wait.At.After(fake.Now())) && holds(wait) {
			return wait
		}
	}
}

// fakeLoopClock is the fake an announcer's loop runs on in the tests of its waits.
func fakeLoopClock() *clocktest.Fake {
	return clocktest.New(time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC))
}

// withHubWakes is deps with the announcer's two wakes registered on a listener hub of the test's
// own on database (hubtest.Wakes), as cmd/dispatch's configureWakes registers them on the
// process's hub.
func withHubWakes(t *testing.T, database *store.Store, deps Deps) Deps {
	t.Helper()
	wakes := hubtest.Wakes(t, database, processes.MembershipChannel, AnnouncedChannel)
	deps.MembershipWake, deps.AnnouncedWake = wakes[0], wakes[1]
	return deps
}

// statementLog is a tracer (pgx.QueryTracer) of an announcer's pool that keeps every statement the
// announcer sends, so a test reads what each of its passes sent.
type statementLog struct {
	mu   sync.Mutex
	sent []sentStatement
}

// sentStatement is one statement an announcer sent: its text, its white space folded, and its
// arguments.
type sentStatement struct {
	sql  string
	args []any
}

func (s *statementLog) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, sentStatement{sql: foldSpace(data.SQL), args: data.Args})
	return ctx
}

func (s *statementLog) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// take is the statements sent since the last take.
func (s *statementLog) take() []sentStatement {
	s.mu.Lock()
	defer s.mu.Unlock()
	sent := s.sent
	s.sent = nil
	return sent
}

// texts is the text of each of sent.
func texts(sent []sentStatement) []string {
	all := make([]string, 0, len(sent))
	for _, s := range sent {
		all = append(all, s.sql)
	}
	return all
}

// foldSpace is sql with each run of white space one space, and none at either end.
func foldSpace(sql string) string {
	return strings.Join(strings.Fields(sql), " ")
}

// relationsRead is every table the plan of sent reads, by name, sorted, once each: the plan
// `explain (format json)` gives sent's text with its arguments, on database's pool, walked through
// its child plans and subplans. A statement's text names what the planner reads only as the plan
// shows it, so a check of what a pass reads reads the plan.
func relationsRead(t *testing.T, database *store.Store, sent sentStatement) []string {
	t.Helper()
	var plan []byte
	if err := database.Pool.QueryRow(testwait.Context(t), "explain (format json) "+sent.sql, sent.args...).Scan(&plan); err != nil {
		t.Fatalf("explain %q: %v", sent.sql, err)
	}
	var roots []map[string]any
	if err := json.Unmarshal(plan, &roots); err != nil {
		t.Fatalf("read the plan of %q: %v", sent.sql, err)
	}
	var names []string
	var walk func(node map[string]any)
	walk = func(node map[string]any) {
		if name, ok := node["Relation Name"].(string); ok {
			names = append(names, name)
		}
		children, _ := node["Plans"].([]any)
		for _, child := range children {
			if child, ok := child.(map[string]any); ok {
				walk(child)
			}
		}
	}
	for _, root := range roots {
		if node, ok := root["Plan"].(map[string]any); ok {
			walk(node)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// requireLapseAt fails unless wait is the loop's timer armed after passes passes for lapse, the
// lapse of a live process's heartbeat on the database's clock, which the pass read from before to
// after: on the loop's clock, read at now, the database's time left until lapse.
func requireLapseAt(t *testing.T, what string, wait dutytest.Wait, now, lapse, before, after time.Time, passes int64) {
	t.Helper()
	earliest, latest := now.Add(lapse.Sub(after)), now.Add(lapse.Sub(before))
	if !wait.OK || wait.Passes != passes || wait.At.Before(earliest) || wait.At.After(latest) {
		t.Fatalf("after %s the announcer waits %+v, want its timer armed after %d passes for the heartbeat's lapse at %v on the database's clock, "+
			"from %v to %v on its own", what, wait, passes, lapse, earliest, latest)
	}
}

// A roll's last old process deregisters at the end of its drain, and that delete's notification
// of the registry's members (processes.MembershipChannel) wakes the announcer, which announces the
// new build at once rather than at the next lapse of a member's heartbeat. The announcer runs Run's
// loop on Run's wake (loop, wake), on a listener hub of the test's own (withHubWakes), and its clock is a fake nothing
// moves, so no due time it asks for comes and only a wake runs a pass. Its boot pass and the
// passes the hub's LISTENs give its wakes read a C1 process and a C2 process live and announce
// nothing; the C1 process deregisters, and the pass its delete wakes announces C2 and publishes
// it.
func TestTheAnnouncerAnnouncesWhenTheLastOldProcessLeaves(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	old := register(t, database, c1)
	register(t, database, c2)
	publisher := &recordingPublisher{}
	announcer := New(withHubWakes(t, database, serving(database.Pool, publisher, c2)))
	fake := fakeLoopClock()
	announcer.clock = fake
	run := runLoop(t, func(ctx context.Context) duty.WokenLoop { return announcer.loop(ctx, announcer.wake(ctx)) })
	waitingWhere(t, run, fake, "the wait after the boot pass and the passes the hub's LISTENs owe",
		func(wait dutytest.Wait) bool { return wait.Passes >= 2 })
	requireEnvelopes(t, database, publisher)
	run.Release(t)

	deregister(t, old)
	waitingWhere(t, run, fake, "the wait after the pass the deregistration woke", func(dutytest.Wait) bool { return len(announcements(t, database)) > 0 })
	requireEnvelopes(t, database, publisher, c2)
}

// stampHeartbeat sets the registry row of instance to have heartbeated ahead of the database's
// clock (behind it, where ahead is negative), and answers the heartbeat it wrote.
func stampHeartbeat(t *testing.T, database *store.Store, instance string, ahead time.Duration) time.Time {
	t.Helper()
	var stamped time.Time
	if err := database.Pool.QueryRow(testwait.Context(t), `
		update server_processes set heartbeat_at = clock_timestamp() + make_interval(secs => $2) where instance = $1
		returning heartbeat_at`, instance, ahead.Seconds()).Scan(&stamped); err != nil {
		t.Fatalf("stamp process %s's heartbeat %v ahead of the database's clock: %v", instance, ahead, err)
	}
	return stamped
}

// databaseNow reads the database's clock.
func databaseNow(t *testing.T, database *store.Store) time.Time {
	t.Helper()
	var now time.Time
	if err := database.Pool.QueryRow(testwait.Context(t), `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	return now
}

// A process killed without deregistering stops heartbeating and leaves its row, and leaves the
// fleet the announcer reads once its heartbeat lapses (processes.LiveWindow), long before a prune
// removes the row: each whole pass arms the loop's timer for the earliest lapse of a live process's
// heartbeat, and the pass at that time finds the lapse and announces the build the rest serve. A
// C1 process and a C2 process whose heartbeats tick on a clock nothing moves, the C2 row stamped
// two hours ahead so it stays live; the C2 process's announcer runs Run's loop on a fake clock and
// no wake. The C1 row is stamped an hour ahead through the boot pass, so the pass reads it live
// however late it runs and arms the timer for that heartbeat's lapse, the earliest
// (requireLapseAt), and then stamped at the database's clock, its last heartbeat. Once that clock
// has passed the heartbeat's lapse, the test moves the fake to the timer the boot pass armed, and
// C2 is announced at a database time from the lapse to a live window after it, with the C1 row
// still in the registry.
func TestAProcessWhoseHeartbeatStopsLeavesTheFleetAtItsLapse(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	killed := registerStopped(t, database, c1)
	stampHeartbeat(t, database, registerStopped(t, database, c2).ID, 2*time.Hour)
	bootLapse := stampHeartbeat(t, database, killed.ID, time.Hour).Add(processes.LiveWindow)
	publisher := &recordingPublisher{}
	announcer := New(serving(database.Pool, publisher, c2))
	fake := fakeLoopClock()
	announcer.clock = fake
	run := runLoop(t, func(ctx context.Context) duty.WokenLoop { return announcer.loop(ctx, make(chan struct{})) })
	run.Next(t, "the announcer's wait before its boot pass")
	before := databaseNow(t, database)
	due := run.Next(t, "the announcer's wait after its boot pass")
	requireLapseAt(t, "a boot pass that read a C1 and a C2 process live", due, fake.Now(), bootLapse, before, databaseNow(t, database), 1)
	requireEnvelopes(t, database, publisher)

	lapse := stampHeartbeat(t, database, killed.ID, 0).Add(processes.LiveWindow)
	testwait.Until(t, "the database's clock to pass the C1 process's lapse", func() (time.Time, bool) {
		now := databaseNow(t, database)
		return now, !now.Before(lapse)
	})
	run.Release(t)
	fake.Set(due.At)
	run.Next(t, "the announcer's wait after the pass at the lapse")
	rows := announcements(t, database)
	if len(rows) != 1 || rows[0].commit != c2 {
		t.Fatalf("announcements after the pass at the C1 process's lapse at %v = %+v, want one naming %s", lapse, rows, c2)
	}
	if at := rows[0].announcedAt; at.Before(lapse) || at.After(lapse.Add(processes.LiveWindow)) {
		t.Fatalf("%s was announced at %v, want from the C1 process's lapse at %v to %v later", c2, at, lapse, processes.LiveWindow)
	}
	requireEnvelopes(t, database, publisher, c2)
	var held bool
	if err := database.Pool.QueryRow(testwait.Context(t), `select exists (select from server_processes where instance = $1)`, killed.ID).Scan(&held); err != nil || !held {
		t.Fatalf("the C1 process's row is held: %v (%v), want it still in the registry: no prune ran", held, err)
	}
}

func TestFleetCensusStaysAvailableUntilTheLapseReadAnswers(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	member := registerStopped(t, database, c1)
	stampHeartbeat(t, database, member.ID, time.Hour)
	deps := serving(database.Pool, nil, c1)
	deps.PodReports = &PodReportConfig{}
	announcer := New(deps)
	fake := fakeLoopClock()
	announcer.clock = fake

	read, err := announcer.announce(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	if read.lapse.IsZero() {
		t.Fatal("the live member did not arm a lapse read")
	}
	want := []FleetPod{{Pod: member.ID, Commit: c1}}
	if got := announcer.FleetPods(); !slices.Equal(got, want) {
		t.Fatalf("before the lapse check, fleet pods = %+v, want %+v", got, want)
	}
	announcer.cutoff = read.cutoff
	next := read.lapse
	for cycle := 1; cycle <= 2; cycle++ {
		fake.Set(next)
		if got := announcer.FleetPods(); !slices.Equal(got, want) {
			t.Fatalf("cycle %d, before refresh: fleet pods = %+v, want %+v", cycle, got, want)
		}
		stampHeartbeat(t, database, member.ID, time.Hour)
		lapsed, scheduled, err := announcer.lapsed(t.Context())
		if err != nil || lapsed || !scheduled.After(fake.Now()) {
			t.Fatalf("cycle %d: healthy refresh lapsed=%v, next=%s, error=%v", cycle, lapsed, scheduled, err)
		}
		if got := announcer.FleetPods(); !slices.Equal(got, want) {
			t.Fatalf("cycle %d, after refresh: fleet pods = %+v, want %+v", cycle, got, want)
		}
		next = scheduled
	}
}

func TestFleetCensusRefreshesMembershipWithoutADeregistrationWake(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	departed := registerStopped(t, database, c1)
	survivor := registerStopped(t, database, c2)
	stampHeartbeat(t, database, survivor.ID, time.Hour)
	deps := serving(database.Pool, nil, c2)
	deps.PodReports = &PodReportConfig{}
	announcer := New(deps)
	announcer.clock = fakeLoopClock()
	read, err := announcer.announce(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	announcer.cutoff = read.cutoff
	want := []FleetPod{{Pod: departed.ID, Commit: c1}, {Pod: survivor.ID, Commit: c2}}
	slices.SortFunc(want, func(a, b FleetPod) int { return strings.Compare(a.Pod, b.Pod) })
	if got := announcer.FleetPods(); !slices.Equal(got, want) {
		t.Fatalf("before the delete, fleet pods = %+v, want %+v", got, want)
	}

	tag, err := database.Pool.Exec(t.Context(), `delete from server_processes where instance = $1`, departed.ID)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("delete the departed pod's row: %d rows, %v", tag.RowsAffected(), err)
	}
	lapsed, _, err := announcer.lapsed(t.Context())
	if err != nil || lapsed {
		t.Fatalf("refresh with no expired row left in the database: lapsed=%v, %v", lapsed, err)
	}
	want = []FleetPod{{Pod: survivor.ID, Commit: c2}}
	if got := announcer.FleetPods(); !slices.Equal(got, want) {
		t.Fatalf("after the refresh, fleet pods = %+v, want %+v", got, want)
	}
}

// The cutoff a whole pass keeps for the passes at a lapse is the one it read the live processes by,
// in the same read: a process the pass counted live, whose heartbeat lapses after that read and
// before the pass ends, is found at the next lapse. A C1 process stamped an hour ahead and a C2
// process stamped two hours ahead, whose heartbeats tick on a clock nothing moves, with an
// announcement of C1 that another process inserted and nobody published; the C2 process's
// announcer runs Run's loop on a fake clock and no wake. Its boot pass reads both processes live,
// announces nothing and publishes C1, whose publish the test holds while it stamps the C1 row a
// live window behind the database's clock: lapsed, after the pass's read. Once the publish is
// released and the pass has armed the loop's timer for the lapse of the C1 heartbeat it read, the
// earliest (requireLapseAt), the test moves the fake to it, and that pass announces C2.
func TestAProcessThatLapsesAfterAPassReadTheFleetIsFoundAtTheNextLapse(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	lapsing := registerStopped(t, database, c1)
	stampHeartbeat(t, database, registerStopped(t, database, c2).ID, 2*time.Hour)
	bootLapse := stampHeartbeat(t, database, lapsing.ID, time.Hour).Add(processes.LiveWindow)
	if _, err := database.Pool.Exec(testwait.Context(t), `insert into server_build_announcements (commit, tuple_kinds) values ($1, $2)`,
		c1, buildKinds[c1]); err != nil {
		t.Fatalf("insert an announcement as another process does: %v", err)
	}
	entered := make(chan struct{})
	publisher := &recordingPublisher{held: make(chan struct{}), entered: entered}
	announcer := New(serving(database.Pool, publisher, c2))
	fake := fakeLoopClock()
	announcer.clock = fake
	run := runLoop(t, func(ctx context.Context) duty.WokenLoop { return announcer.loop(ctx, make(chan struct{})) })
	run.Next(t, "the announcer's wait before its boot pass")
	before := databaseNow(t, database)
	run.Release(t)
	testwait.Receive(t, "the boot pass's publish of C1", entered)
	after := databaseNow(t, database)
	stampHeartbeat(t, database, lapsing.ID, -processes.LiveWindow)
	publisher.release()
	due := run.Next(t, "the announcer's wait after its boot pass")
	requireLapseAt(t, "a boot pass that read a C1 and a C2 process live", due, fake.Now(), bootLapse, before, after, 1)
	requireEnvelopes(t, database, publisher, c1)

	run.Release(t)
	fake.Set(due.At)
	run.Next(t, "the announcer's wait after the pass at the lapse")
	requireEnvelopes(t, database, publisher, c1, c2)
}

func TestFleetCensusBecomesUnknownWhenPublishOutlastsALapse(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	lapsing := registerStopped(t, database, c1)
	survivor := registerStopped(t, database, c2)
	stampHeartbeat(t, database, survivor.ID, time.Hour)
	if _, err := database.Pool.Exec(t.Context(), `insert into server_build_announcements (commit, tuple_kinds) values ($1, $2)`,
		c1, buildKinds[c1]); err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	publisher := &recordingPublisher{held: make(chan struct{}), entered: entered}
	deps := serving(database.Pool, publisher, c2)
	deps.PodReports = &PodReportConfig{}
	announcer := New(deps)
	fake := fakeLoopClock()
	announcer.clock = fake
	lapse := stampHeartbeat(t, database, lapsing.ID, -processes.LiveWindow+4*time.Second).Add(processes.LiveWindow)
	before := databaseNow(t, database)
	ctx, cancel := context.WithCancel(t.Context())
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		announcer.pass(ctx)
	}()
	defer func() {
		cancel()
		<-finished
	}()
	testwait.Receive(t, "the fleet pass to block on publication", entered)

	want := []FleetPod{{Pod: lapsing.ID, Commit: c1}, {Pod: survivor.ID, Commit: c2}}
	slices.SortFunc(want, func(a, b FleetPod) int { return strings.Compare(a.Pod, b.Pod) })
	if got := announcer.FleetPods(); !slices.Equal(got, want) {
		t.Fatalf("the held publish began with fleet pods %+v, want %+v", got, want)
	}
	stampHeartbeat(t, database, lapsing.ID, -processes.LiveWindow)
	live, err := processes.Live(t.Context(), database.Pool)
	if err != nil || len(live) != 1 || live[0].ID != survivor.ID {
		t.Fatalf("the registry while publishing holds live processes %+v (%v), want only %s", live, err, survivor.ID)
	}
	fake.Set(fake.Now().Add(lapse.Sub(before)))
	if publisher.inFlight() != 1 {
		t.Fatal("the publish must still be blocked after the fleet read deadline")
	}
	if got := announcer.FleetPods(); got != nil {
		t.Fatalf("a blocked publish outlasted the fleet read deadline: fleet pods = %+v, want unknown", got)
	}
}

// A process whose heartbeat lapsed and then recovers rejoins the registry with no insert (renew),
// and the rejoin's notification of the registry's members (processes.MembershipChannel) wakes the
// announcer, which announces the build the process serves. A C2 process whose heartbeat ticks on a
// fake clock, its row stamped past the live window, and an announcement of C1; the C2 process's
// announcer runs Run's loop on a fake clock nothing moves and on the registry's members' wake,
// taken once its LISTEN stands and the registration's notification is read, so that no wake but
// the rejoin's runs a pass. Its boot pass reads no live process, publishes C1 and rests; the test
// moves the heartbeat's clock to its next tick, whose renew rejoins the row, and the pass that
// wakes announces C2.
func TestALapsedProcessThatRejoinsWakesTheAnnouncer(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	members := hubtest.Wakes(t, database, processes.MembershipChannel)[0]
	testwait.Receive(t, "the registry's members' wake once its LISTEN stands", members)
	start := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	heartbeats := clocktest.New(start)
	rejoining := registerOn(t, database, c2, heartbeats)
	testwait.Receive(t, "the registry's members' wake after the C2 process's registration", members)
	stampHeartbeat(t, database, rejoining.ID, -processes.LiveWindow-time.Second)
	if _, err := database.Pool.Exec(testwait.Context(t), `insert into server_build_announcements (commit, tuple_kinds) values ($1, $2)`,
		c1, buildKinds[c1]); err != nil {
		t.Fatalf("insert an announcement as another process does: %v", err)
	}
	publisher := &recordingPublisher{}
	announcer := New(serving(database.Pool, publisher, c2))
	fake := fakeLoopClock()
	announcer.clock = fake
	run := runLoop(t, func(ctx context.Context) duty.WokenLoop { return announcer.loop(ctx, members) })
	run.Next(t, "the announcer's wait before its boot pass")
	if rest := run.Next(t, "the announcer's wait after its boot pass"); rest.OK || rest.Passes != 1 {
		t.Fatalf("after a boot pass that read no live process the announcer waits %+v, want a rest after one pass", rest)
	}
	requireEnvelopes(t, database, publisher, c1)

	heartbeats.AwaitArmedAt(t, "the C2 process's heartbeat", start.Add(processes.HeartbeatInterval))
	run.Release(t)
	heartbeats.Advance(processes.HeartbeatInterval)
	waitingWhere(t, run, fake, "the announcer's wait after the pass the rejoin woke", func(wait dutytest.Wait) bool { return wait.Passes >= 2 })
	requireEnvelopes(t, database, publisher, c1, c2)
}

// holdAnnounceLock takes announceLock in a transaction of its own on pool, as another process's
// pass holds it, and answers the transaction, which the test ends to give the lock back and t's
// end ends otherwise; nil where it could not, having reported why on t. It ends no test, so it may
// run off the test goroutine.
func holdAnnounceLock(ctx context.Context, t testing.TB, pool *store.Pool) pgx.Tx {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Errorf("begin the lock holder's transaction: %v", err)
		return nil
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1)`, announceLock); err != nil {
		t.Errorf("take announceLock: %v", err)
		return nil
	}
	return tx
}

// lockingPublisher is a connected publisher (recordingPublisher) whose first Connected takes
// announceLock (holdAnnounceLock) and sends the transaction that holds it on held, which has room
// for it. A pass asks Connected once its announce has committed and before its publish tries the
// lock, so the lock is taken between the two, as another process's woken pass takes it to announce.
type lockingPublisher struct {
	*recordingPublisher
	t    *testing.T
	ctx  context.Context
	pool *store.Pool
	held chan<- pgx.Tx
	once sync.Once
}

func (p *lockingPublisher) Connected() bool {
	p.once.Do(func() { p.held <- holdAnnounceLock(p.ctx, p.t, p.pool) })
	return p.recordingPublisher.Connected()
}

// A pass that finds announceLock held retries announceRetry on, whether it finds it held when it
// would announce or when it would publish. The holder decides only for the commit it serves
// itself, and a holder whose heartbeat lapsed is no member of the fleet it reads; and a holder that
// is announcing publishes nothing in that transaction, and nothing at all where its bus is down.
// The retry, with the lock free, announces and publishes. A C1 process whose heartbeat ticks on a
// clock nothing moves, stamped an hour ahead so it stays live and lapses at one moment of the
// database's clock, and its announcer on a fake clock and no wake. Through the announce, the test
// holds the lock in a transaction of its own from before the boot pass, which announces nothing.
// Through the publish, the boot pass's announce takes the lock and announces C1, and its publisher,
// asked whether it is connected once that announce has committed, takes the lock in a transaction
// of its own (lockingPublisher), so the pass's publish finds it held and C1 stays unpublished.
// Either way the boot pass arms the loop's timer for announceRetry on; the test then ends the
// holder's transaction and moves the fake to the retry, which publishes C1 and arms the timer for
// that lapse (requireLapseAt).
//
// Control: a publish that reports the lock it could not take as taken, as a publish that held it
// reports, leaves the boot pass through the publish nothing to retry: its timer is armed for the
// lapse, an hour on, and that case fails.
func TestAPassThatFindsTheAnnounceLockHeldRetries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// atPublish has the publisher take the lock once the boot pass has announced
		// (lockingPublisher); otherwise the test takes it before the boot pass.
		atPublish bool
		// booted is the commit of each announcement the boot pass leaves, none of them published.
		booted []string
	}{
		{name: "through the announce"},
		{name: "through the publish", atPublish: true, booted: []string{c1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			live := registerStopped(t, database, c1)
			lapse := stampHeartbeat(t, database, live.ID, time.Hour).Add(processes.LiveWindow)
			ctx := testwait.Context(t)
			recorded := &recordingPublisher{}
			var publisher Publisher = recorded
			held := make(chan pgx.Tx, 1)
			if tc.atPublish {
				publisher = &lockingPublisher{recordingPublisher: recorded, t: t, ctx: ctx, pool: database.Pool, held: held}
			} else {
				holder := holdAnnounceLock(ctx, t, database.Pool)
				if holder == nil {
					t.FailNow() // holdAnnounceLock reported why
				}
				held <- holder
			}
			announcer := New(serving(database.Pool, publisher, c1))
			fake := fakeLoopClock()
			start := fake.Now()
			announcer.clock = fake
			run := runLoop(t, func(ctx context.Context) duty.WokenLoop { return announcer.loop(ctx, make(chan struct{})) })
			run.Next(t, "the announcer's wait before its boot pass")
			due := run.Next(t, "the announcer's wait after its boot pass, the lock held")
			if !due.OK || !due.At.Equal(start.Add(announceRetry)) || due.Passes != 1 {
				t.Fatalf("after a boot pass that found the lock held the announcer waits %+v, want its timer armed for %v after one pass",
					due, start.Add(announceRetry))
			}
			var booted []string
			for _, row := range announcements(t, database) {
				if row.published {
					t.Fatalf("a boot pass that found the lock held left %+v published", row)
				}
				booted = append(booted, row.commit)
			}
			if got := recorded.envelopes(); !slices.Equal(booted, tc.booted) || len(got) != 0 {
				t.Fatalf("after a boot pass that found the lock held the announcements name %v and the publisher holds %+v, want %v and nothing published",
					booted, got, tc.booted)
			}

			holder := testwait.Receive(t, "the transaction that held announceLock through the boot pass", held)
			if holder == nil {
				t.FailNow() // holdAnnounceLock reported why
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("give back announceLock: %v", err)
			}
			before := databaseNow(t, database)
			run.Release(t)
			fake.Set(due.At)
			retried := run.Next(t, "the announcer's wait after its retry")
			requireLapseAt(t, "the retry with the lock free", retried, fake.Now(), lapse, before, databaseNow(t, database), 2)
			requireEnvelopes(t, database, recorded, c1)
		})
	}
}

// Each statement the announcer sends that reads the registry, at a whole pass and at a pass at a
// lapse, is served by the index of heartbeat_at, so it reads the live rows and those its range
// names, never every row the processes that died without deregistering left until their prune.
// With 2,000 such rows analyzed beside one live process, the plan of each statement a boot pass and
// the pass at the next lapse sent, with the arguments it was sent with, scans no server_processes
// whole.
func TestTheAnnouncersReadsOfTheRegistryUseTheHeartbeatIndex(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into server_processes (instance, heartbeat_at, owner_lock_protocol)
		select gen_random_uuid(), now() - interval '1 minute' - make_interval(secs => n), $1 from generate_series(1, 2000) n`,
		store.OwnerLockProtocol); err != nil {
		t.Fatalf("insert the rows of processes that died: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `analyze server_processes`); err != nil {
		t.Fatalf("analyze server_processes: %v", err)
	}
	register(t, database, c1)
	statements := &statementLog{}
	announcer := New(serving(storetest.Traced(t, database.Pool, statements, nil), &recordingPublisher{}, c1))
	fake := fakeLoopClock()
	announcer.clock = fake
	run := runLoop(t, func(ctx context.Context) duty.WokenLoop { return announcer.loop(ctx, make(chan struct{})) })
	run.Next(t, "the announcer's wait before its boot pass")
	due := run.Next(t, "the announcer's wait after its boot pass")
	run.Release(t)
	fake.Set(due.At)
	run.Next(t, "the announcer's wait after the pass at the lapse")

	read := 0
	for _, sent := range statements.take() {
		if !strings.Contains(sent.sql, "server_processes") {
			continue
		}
		read++
		rows, err := database.Pool.Query(ctx, "explain "+sent.sql, sent.args...)
		if err != nil {
			t.Fatalf("explain %q: %v", sent.sql, err)
		}
		var plan []string
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatalf("read the plan of %q: %v", sent.sql, err)
			}
			plan = append(plan, line)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the plan of %q: %v", sent.sql, err)
		}
		if whole := strings.Join(plan, "\n"); strings.Contains(whole, "Seq Scan on server_processes") {
			t.Errorf("%q reads server_processes whole:\n%s", sent.sql, whole)
		}
	}
	if read < 2 {
		t.Fatalf("the boot pass and the pass at the lapse sent %d statements that read server_processes, want one each at least", read)
	}
}

// An announcement another process inserted, as a process whose bus is down announces, is
// published by this process at the insert's notification (AnnouncedChannel). The announcer runs
// Run's loop on Run's wake on a listener hub of the test's own (withHubWakes), on a fake clock nothing moves, with a
// connected publisher and no live process, so it announces nothing of its own. Once it waits after
// its boot pass and the passes the hub's LISTENs give its wakes, a row inserted as another process
// inserts one wakes it, and it publishes the row.
func TestAnAnnouncementAnotherProcessInsertedIsPublishedOnItsNotify(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	publisher := &recordingPublisher{}
	announcer := New(withHubWakes(t, database, serving(database.Pool, publisher, c1)))
	fake := fakeLoopClock()
	announcer.clock = fake
	run := runLoop(t, func(ctx context.Context) duty.WokenLoop { return announcer.loop(ctx, announcer.wake(ctx)) })
	waitingWhere(t, run, fake, "the wait after the boot pass and the passes the hub's LISTENs owe",
		func(wait dutytest.Wait) bool { return wait.Passes >= 2 })
	run.Release(t)

	if _, err := database.Pool.Exec(testwait.Context(t), `insert into server_build_announcements (commit, tuple_kinds) values ($1, $2)`,
		c1, buildKinds[c1]); err != nil {
		t.Fatalf("insert an announcement as another process does: %v", err)
	}
	waitingWhere(t, run, fake, "the wait after the pass the insert woke", func(dutytest.Wait) bool { return len(publisher.envelopes()) > 0 })
	requireEnvelopes(t, database, publisher, c1)
}

// While nothing changes, an announcer whose fleet has a live process sends one statement at each
// lapse of a live process's heartbeat, which reads the registry (server_processes) and no other
// table: no read of the announcements and no announcing transaction. Its loop runs as Run runs it
// (loop) on a wake the test signals as the listener hub does, on a fake clock, and on a pool that
// keeps every statement it sends (statementLog). The fleet's one process, C1, heartbeats on a clock
// nothing moves and is stamped an hour ahead, so it stays live and its heartbeat lapses at one
// moment of the database's clock, which that clock does not reach while the test runs: every due
// time the loop arms must be that lapse, on the loop's clock (requireLapseAt). Its boot pass
// announces the fleet's one build, publishes it, and arms the loop's timer for the lapse; the test
// then moves the clock to three due times one after another, and each pass sends one statement,
// whose plan reads the registry alone, and arms the timer for the lapse again. A wake then runs the
// pass whole, whose statements read the announcements: the log sees an announcing transaction where
// one runs.
//
// Control: a lapse read that also reads the announcements table fails the plan check, whatever
// its text.
func TestAnIdleAnnouncerReadsTheRegistryAloneAtEachLapse(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	live := registerStopped(t, database, c1)
	lapse := stampHeartbeat(t, database, live.ID, time.Hour).Add(processes.LiveWindow)
	statements := &statementLog{}
	publisher := &recordingPublisher{}
	announcer := New(serving(storetest.Traced(t, database.Pool, statements, nil), publisher, c1))
	fake := fakeLoopClock()
	announcer.clock = fake
	wake := make(chan struct{}, 1)
	run := runLoop(t, func(ctx context.Context) duty.WokenLoop { return announcer.loop(ctx, wake) })
	run.Next(t, "the announcer's wait before its boot pass")
	before := databaseNow(t, database)
	due := run.Next(t, "the announcer's wait after its boot pass")
	requireLapseAt(t, "a boot pass that announced and published the fleet's build", due, fake.Now(), lapse, before, databaseNow(t, database), 1)
	requireEnvelopes(t, database, publisher, c1)
	statements.take()

	for pass := int64(2); pass <= 4; pass++ {
		before = databaseNow(t, database)
		run.Release(t)
		fake.Set(due.At)
		due = run.Next(t, "the announcer's wait after the pass at its timer")
		requireLapseAt(t, "a pass at its timer with nothing changed", due, fake.Now(), lapse, before, databaseNow(t, database), pass)
		sent := statements.take()
		if len(sent) != 1 {
			t.Fatalf("pass %d, at its timer with nothing changed, sent %q, want one statement", pass, texts(sent))
		}
		if read := relationsRead(t, database, sent[0]); !slices.Equal(read, []string{"server_processes"}) {
			t.Fatalf("pass %d, at its timer with nothing changed, sent %q, which reads %q, want the registry alone, [server_processes]",
				pass, sent[0].sql, read)
		}
	}
	requireEnvelopes(t, database, publisher, c1)

	wake <- struct{}{}
	run.Next(t, "the announcer's wait for the pass the wake owes")
	run.Next(t, "the announcer's wait after the woken pass")
	if sent := texts(statements.take()); !slices.ContainsFunc(sent, func(s string) bool { return strings.Contains(s, "server_build_announcements") }) {
		t.Fatalf("the pass a wake ran sent %q, want it whole, reading the announcements", sent)
	}
	requireEnvelopes(t, database, publisher, c1)
}

// An announcement this process could publish is tried again announceRetry after each pass that
// left it unpublished, and only then: while the publisher is disconnected, and while it is
// connected but its publish fails. The pass whose publish succeeds waits for a wake alone. A pass
// whose read fails cannot tell whether one is unpublished, so it publishes what it finds and is
// tried again announceRetry on all the same; the retry that reads waits for a wake alone. A
// process with no publisher, where NATS is disabled, retries nothing: another process publishes at
// the insert's notification. The announcement is one another process inserted, and no process is
// live, so no lapse of a heartbeat arms a timer. Each loop runs as Run runs it (loop), on a wake
// nothing signals and on a fake clock the test moves to each due time the loop arms.
func TestAnUnpublishedAnnouncementIsRetriedOnlyWhileNATSIsDown(t *testing.T) {
	t.Parallel()
	announced := func(t *testing.T, database *store.Store) {
		t.Helper()
		if _, err := database.Pool.Exec(testwait.Context(t), `insert into server_build_announcements (commit, tuple_kinds) values ($1, $2)`,
			c1, buildKinds[c1]); err != nil {
			t.Fatalf("insert an announcement as another process does: %v", err)
		}
	}
	t.Run("a publisher disconnected, then failing, then publishing", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		announced(t, database)
		publisher := &recordingPublisher{disconnected: true}
		announcer := New(serving(database.Pool, publisher, c1))
		fake := fakeLoopClock()
		start := fake.Now()
		announcer.clock = fake
		run := runLoop(t, func(ctx context.Context) duty.WokenLoop { return announcer.loop(ctx, make(chan struct{})) })
		run.Next(t, "the announcer's wait before its boot pass")
		due := run.Next(t, "the announcer's wait after its boot pass, with the bus down")
		if !due.OK || !due.At.Equal(start.Add(announceRetry)) || due.Passes != 1 {
			t.Fatalf("after a boot pass with the bus down the announcer waits %+v, want its timer armed for %v after one pass",
				due, start.Add(announceRetry))
		}
		run.Release(t)
		fake.Set(due.At)
		due = run.Next(t, "the announcer's wait after its retry with the bus still down")
		if !due.OK || !due.At.Equal(start.Add(2*announceRetry)) || due.Passes != 2 {
			t.Fatalf("after a retry with the bus still down the announcer waits %+v, want its timer armed for %v after two passes",
				due, start.Add(2*announceRetry))
		}

		publisher.connect(true)
		publisher.fail(errors.New("stream unavailable"))
		run.Release(t)
		fake.Set(due.At)
		due = run.Next(t, "the announcer's wait after a retry whose publish failed")
		if !due.OK || !due.At.Equal(start.Add(3*announceRetry)) || due.Passes != 3 {
			t.Fatalf("after a retry whose publish failed the announcer waits %+v, want its timer armed for %v after three passes",
				due, start.Add(3*announceRetry))
		}

		publisher.fail(nil)
		run.Release(t)
		fake.Set(due.At)
		if rest := run.Next(t, "the announcer's wait after the retry that published"); rest.OK || rest.Passes != 4 {
			t.Fatalf("after the retry that published the announcer waits %+v, want a rest after four passes", rest)
		}
		requireEnvelopes(t, database, publisher, c1)
	})
	t.Run("a read that fails, with the publisher connected", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		announced(t, database)
		// With the registry renamed away the pass's read (passRead) fails, as a read the database
		// answers with an error does, and the publish, which reads the announcements alone, does not.
		if _, err := database.Pool.Exec(testwait.Context(t), `alter table server_processes rename to server_processes_away`); err != nil {
			t.Fatalf("rename the registry away: %v", err)
		}
		publisher := &recordingPublisher{}
		announcer := New(serving(database.Pool, publisher, c1))
		fake := fakeLoopClock()
		start := fake.Now()
		announcer.clock = fake
		run := runLoop(t, func(ctx context.Context) duty.WokenLoop { return announcer.loop(ctx, make(chan struct{})) })
		run.Next(t, "the announcer's wait before its boot pass")
		due := run.Next(t, "the announcer's wait after its boot pass, whose read failed")
		if !due.OK || !due.At.Equal(start.Add(announceRetry)) || due.Passes != 1 {
			t.Fatalf("after a boot pass whose read failed the announcer waits %+v, want its timer armed for %v after one pass",
				due, start.Add(announceRetry))
		}
		requireEnvelopes(t, database, publisher, c1)

		if _, err := database.Pool.Exec(testwait.Context(t), `alter table server_processes_away rename to server_processes`); err != nil {
			t.Fatalf("rename the registry back: %v", err)
		}
		run.Release(t)
		fake.Set(due.At)
		if rest := run.Next(t, "the announcer's wait after the retry that read the registry"); rest.OK || rest.Passes != 2 {
			t.Fatalf("after the retry that read the registry the announcer waits %+v, want a rest after two passes", rest)
		}
		requireEnvelopes(t, database, publisher, c1)
	})
	t.Run("no publisher", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		announced(t, database)
		announcer := New(serving(database.Pool, nil, c1))
		announcer.clock = fakeLoopClock()
		run := runLoop(t, func(ctx context.Context) duty.WokenLoop { return announcer.loop(ctx, make(chan struct{})) })
		run.Next(t, "the announcer's wait before its boot pass")
		if rest := run.Next(t, "the announcer's wait after its boot pass, with no publisher"); rest.OK || rest.Passes != 1 {
			t.Fatalf("after a boot pass with no publisher the announcer waits %+v, want a rest after one pass", rest)
		}
		if rows := announcements(t, database); len(rows) != 1 || rows[0].published {
			t.Fatalf("announcements after a pass with no publisher = %+v, want one unpublished", rows)
		}
	})
}

// A whole pass's read of whether any announcement is unpublished (passRead) is served by the partial
// index of the unpublished rows (server_build_announcements_unpublished), so it costs the same
// however many announcements the table holds: one a release, and none is ever deleted. With 2,000
// published announcements analyzed, the plan of its statement names the index.
func TestTheUnpublishedReadIsServedByItsPartialIndex(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	for _, statement := range []string{
		`insert into server_build_announcements (commit, published_at) select 'c' || n, now() from generate_series(1, 2000) n`,
		`analyze server_build_announcements`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	rows, err := database.Pool.Query(ctx, `explain `+passRead, processes.LiveWindow.Seconds())
	if err != nil {
		t.Fatalf("explain the read of the announcements: %v", err)
	}
	var plan []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatalf("read the plan: %v", err)
		}
		plan = append(plan, line)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the plan: %v", err)
	}
	if !strings.Contains(strings.Join(plan, "\n"), "server_build_announcements_unpublished") {
		t.Fatalf("the read of the announcements does not read server_build_announcements_unpublished:\n%s", strings.Join(plan, "\n"))
	}
}
