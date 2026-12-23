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

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/duty/dutytest"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/hubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func runLoop(t *testing.T, build func(ctx context.Context) duty.WokenLoop) *dutytest.Run {
	t.Helper()
	return dutytest.RunWoken(t, dutytest.Loop{Name: "the announcer's loop", Build: build, Register: t.Cleanup})
}

func waitingWhere(t *testing.T, run *dutytest.Run, fake *clocktest.Fake, what string, holds func(dutytest.Wait) bool) dutytest.Wait {
	t.Helper()
	for {
		wait := run.Next(t, what)
		if (!wait.OK || wait.At.After(fake.Now())) && holds(wait) {
			return wait
		}
	}
}

func fakeLoopClock() *clocktest.Fake {
	return clocktest.New(time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC))
}

func withHubWakes(t *testing.T, database *store.Store, deps Deps) Deps {
	t.Helper()
	wakes := hubtest.Wakes(t, database, processes.MembershipChannel, AnnouncedChannel)
	deps.MembershipWake, deps.AnnouncedWake = wakes[0], wakes[1]
	return deps
}

type statementLog struct {
	mu   sync.Mutex
	sent []sentStatement
}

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

func (s *statementLog) take() []sentStatement {
	s.mu.Lock()
	defer s.mu.Unlock()
	sent := s.sent
	s.sent = nil
	return sent
}

func texts(sent []sentStatement) []string {
	all := make([]string, 0, len(sent))
	for _, s := range sent {
		all = append(all, s.sql)
	}
	return all
}

func foldSpace(sql string) string {
	return strings.Join(strings.Fields(sql), " ")
}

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

func requireLapseAt(t *testing.T, what string, wait dutytest.Wait, now, lapse, before, after time.Time, passes int64) {
	t.Helper()
	earliest, latest := now.Add(lapse.Sub(after)), now.Add(lapse.Sub(before))
	if !wait.OK || wait.Passes != passes || wait.At.Before(earliest) || wait.At.After(latest) {
		t.Fatalf("after %s the announcer waits %+v, want its timer armed after %d passes for the heartbeat's lapse at %v on the database's clock, "+
			"from %v to %v on its own", what, wait, passes, lapse, earliest, latest)
	}
}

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

func databaseNow(t *testing.T, database *store.Store) time.Time {
	t.Helper()
	var now time.Time
	if err := database.Pool.QueryRow(testwait.Context(t), `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	return now
}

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

func TestAPassThatFindsTheAnnounceLockHeldRetries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		atPublish bool
		booted    []string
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
					t.FailNow()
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
				t.FailNow()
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
