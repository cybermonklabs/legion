package delivery_test

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery/deliverytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func moveExec(t *testing.T, database *store.Store, what, statement string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), statement, args...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func holdWriteOfTheLog(t *testing.T, database *store.Store) *deliverytest.HeldWrite {
	t.Helper()
	moveExec(t, database, "write the project", `insert into projects (key, name, default_assignee) values ('MOVE', 'Move', 'alice')`)
	moveExec(t, database, "write the issues", `insert into issues (key, project_key, number, title, status, rank, created_by)
		values ('MOVE-1', 'MOVE', 1, 'Credited', 'todo', 'a', '{"kind":"user","id":"alice"}'),
			('MOVE-2', 'MOVE', 2, 'Other', 'todo', 'b', '{"kind":"user","id":"alice"}')`)
	merged := time.Now().UTC().Add(-time.Hour)
	created := merged.Add(-time.Hour)
	pr := delivery.DeliveryPullRequest{Repo: "acme/widgets", Number: 7, Title: "feat: held", URL: "https://github.com/acme/widgets/pull/7",
		Author: "octocat", CreatedAt: &created, MergedAt: &merged}
	if err := delivery.UpsertPullRequest(t.Context(), database.Pool, pr); err != nil {
		t.Fatalf("store the pull request: %v", err)
	}
	return deliverytest.HoldPullRequestWrite(t, database, pr, "MOVE-1")
}

func leaveWaiting(t *testing.T, database *store.Store, ref string) {
	t.Helper()
	moveExec(t, database, "leave a change waiting", `select delivery_change_log_pending('issue_facts', null, 'MOVE', $1, null, null)`, ref)
}

func requireRefused(t *testing.T, mover *delivery.ChangeMover) {
	t.Helper()
	if moved, refused, err := mover.Move(t.Context()); err != nil || !refused || moved != 0 {
		t.Errorf("a move while a write holds the change log's lock: moved %d, refused %t, %v; want it refused", moved, refused, err)
	}
}

func readOn(t *testing.T, database *store.Store, after int64) (refs []string, position int64) {
	t.Helper()
	changes, err := delivery.ChangesSince(t.Context(), database.Pool, after, 1000)
	if err != nil {
		t.Fatalf("read the change log after %d: %v", after, err)
	}
	position = after
	for _, change := range changes {
		refs, position = append(refs, change.Ref), change.Seq
	}
	return refs, position
}

func TestAReaderMissesNoChangeOfAWriteThatWasOpenWhenItRead(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		end  func(*deliverytest.HeldWrite, testing.TB)
		want []string
	}{
		{"the write commits", (*deliverytest.HeldWrite).Commit, []string{"7", "FACTS"}},
		{"the write rolls back", (*deliverytest.HeldWrite).RollBack, []string{"FACTS"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			write := holdWriteOfTheLog(t, database)
			head, err := delivery.ChangesHead(t.Context(), database.Pool)
			if err != nil {
				t.Fatalf("read the change log's head: %v", err)
			}
			leaveWaiting(t, database, "FACTS")
			requireRefused(t, delivery.NewChangeMover(t.Context(), database.Pool))
			waiting, err := delivery.WaitingChanges(t.Context(), database.Pool)
			if err != nil || len(waiting) != 1 || waiting[0].Ref != "FACTS" || waiting[0].Kind != delivery.ChangeKindIssueFacts || waiting[0].Repo != "MOVE" {
				t.Errorf("the changes that wait after a refused move = %+v, %v; want the one left waiting", waiting, err)
			}
			seen, position := readOn(t, database, head.Seq)

			c.end(write, t)
			deliverytest.AwaitNoWaitingChange(t, database)
			rest, _ := readOn(t, database, position)
			if seen = append(seen, rest...); !slices.Equal(seen, c.want) {
				t.Errorf("a reader that read once while the write was open and once after it saw %v, want %v", seen, c.want)
			}
		})
	}
}

func TestAWaitingChangeReachesTheLogThoughWritesNeverLeaveTheLockFree(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	writers := storetest.Reopened(t, database, func(config *pgxpool.Config) { config.MaxConns = 3 })
	writing, stop := context.WithCancel(context.Background())
	var running sync.WaitGroup
	testcleanup.Add(t, func() {
		stop()
		testwait.Returns(t, "the writers to return", running.Wait)
	})
	var handedOn atomic.Int64
	holdUntilTwoWait := func() error {
		tx, err := writers.Pool.Begin(writing)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		if _, err := tx.Exec(writing, `select pg_advisory_xact_lock(6900, 0)`); err != nil {
			return err
		}
		for waiting := 0; waiting < 2; {
			if waiting, err = storetest.LockWaiters(writing, tx); err != nil {
				return err
			}
		}
		handedOn.Add(1)
		return tx.Commit(writing)
	}
	for range 3 {
		running.Go(func() {
			for writing.Err() == nil {
				if err := holdUntilTwoWait(); err != nil && writing.Err() == nil {
					t.Errorf("a write of the log: %v", err)
					return
				}
			}
		})
	}
	testwait.Until(t, "the first writer to hand the lock on", func() (int64, bool) {
		handed := handedOn.Load()
		return handed, handed > 0
	})

	meter := testwait.StartStallMeter(t)
	mover := delivery.NewChangeMover(t.Context(), database.Pool)
	for i := range 8 {
		leaveWaiting(t, database, fmt.Sprintf("FACTS-%d", i))
		before, began := handedOn.Load(), time.Now()
		requireRefused(t, mover)
		deliverytest.AwaitNoWaitingChange(t, database)
		testwait.OnTimeWithin(t, meter, fmt.Sprintf("the move of change %d into the log", i), began, time.Second, 0)
		t.Logf("the writers handed the lock on %d times meanwhile", handedOn.Load()-before)
	}
}

func TestAMoveKeepsItsPlacePastTheRolesStatementTimeout(t *testing.T) {
	database := storetest.Open(t)
	write := holdWriteOfTheLog(t, database)
	storetest.SetRoleDefault(t, database, storetest.LockWaitRoleDefault)
	mover := delivery.NewChangeMover(t.Context(), storetest.Reopened(t, database, func(*pgxpool.Config) {}).Pool)
	leaveWaiting(t, database, "FACTS")
	requireRefused(t, mover)
	place := deliverytest.AwaitChangeLogTurn(t, database)
	storetest.HoldPastTheDefault(t)
	if now := deliverytest.ChangeLogTurns(t, database); !slices.Equal(now, []deliverytest.ChangeLogTurn{place}) {
		t.Errorf("past the role's statement_timeout the sessions that wait for the log's lock are %+v, want the one that waited before, %+v", now, place)
	}
	write.Commit(t)
	deliverytest.AwaitNoWaitingChange(t, database)
}

// stalledClient is a connection whose process stops as soon as it has sent the drain: it reads no
// answer and sends nothing more until released.
type stalledClient struct {
	net.Conn
	name     []byte
	sent     chan struct{}
	stalled  bool
	released <-chan struct{}
}

var drainPrepared = regexp.MustCompile("(stmtcache_[0-9a-f]+)\x00select delivery_changes_drain")

func (c *stalledClient) Write(p []byte) (int, error) {
	if c.stalled {
		<-c.released
	}
	n, err := c.Conn.Write(p)
	switch prepared := drainPrepared.FindSubmatch(p); {
	case prepared != nil:
		c.name = bytes.Clone(prepared[1])
	case c.name != nil && !c.stalled && bytes.Contains(p, c.name):
		c.stalled = true
		close(c.sent)
	}
	return n, err
}

func (c *stalledClient) Read(p []byte) (int, error) {
	select {
	case <-c.sent:
		<-c.released
	default:
	}
	return c.Conn.Read(p)
}

// TestADrainFreesTheLogsLockWithNoAnswerFromItsProcess: a process stops once it has sent the drain,
// before it reads any answer. The change is in the log and the log's lock is free all the same.
func TestADrainFreesTheLogsLockWithNoAnswerFromItsProcess(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	moveExec(t, database, "write the project", `insert into projects (key, name, default_assignee) values ('MOVE', 'Move', 'alice')`)
	leaveWaiting(t, database, "FACTS")
	sent, released := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	process := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		dial := config.ConnConfig.DialFunc
		config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := dial(ctx, network, address)
			if err != nil {
				return nil, err
			}
			return &stalledClient{Conn: conn, sent: sent, released: released}, nil
		}
	})
	drained := make(chan error, 1)
	go func() {
		moved, err := delivery.DrainPending(context.Background(), process.Pool)
		if err == nil && moved != 1 {
			err = fmt.Errorf("the drain moved %d changes, want 1", moved)
		}
		drained <- err
	}()
	testcleanup.Add(t, release)
	testwait.Receive(t, "the process to send the drain", sent)

	testwait.Until(t, "the change log's lock to be free, and the change in the log, while the process is stopped", func() (state struct{ free, moved bool }, done bool) {
		if err := database.Pool.QueryRow(testwait.Context(t), `
			select pg_try_advisory_xact_lock(6900, 0), not exists (select from delivery_changes_pending)`).Scan(&state.free, &state.moved); err != nil {
			t.Fatalf("try the change log's lock: %v", err)
		}
		return state, state.free && state.moved
	})
	release()
	if err := testwait.Receive(t, "the drain to return once its process goes on", drained); err != nil {
		t.Fatal(err)
	}
}

func TestTheReadThatWakesReadersRunsWhileAMoveHoldsTheLastSharedConnection(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	process := storetest.Reopened(t, database, func(config *pgxpool.Config) { config.MaxConns = 2 })
	reads, err := process.Pool.EventWakes()
	if err != nil {
		t.Fatalf("open the pool of the read that wakes the readers: %v", err)
	}
	woken := make(chan struct{}, 1)
	waker := events.NewLogWaker(reads)
	waker.Readers = func() {
		select {
		case woken <- struct{}{}:
		default:
		}
	}
	running, stop := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		waker.Run(running)
	}()
	testcleanup.Add(t, func() {
		stop()
		testwait.ReceiveInCleanup(t, "the read that wakes the readers to stop", stopped)
	})

	write := holdWriteOfTheLog(t, database)
	leaveWaiting(t, database, "FACTS")
	mover := delivery.NewChangeMover(t.Context(), process.Pool)
	requireRefused(t, mover)
	deliverytest.AwaitChangeLogTurn(t, database)
	last, err := process.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatalf("take the last shared connection: %v", err)
	}
	testcleanup.Add(t, last.Release)
	if use := process.Pool.Stat(); use.AcquiredConns() != use.MaxConns() {
		t.Fatalf("%d of the %d shared connections are taken, want all", use.AcquiredConns(), use.MaxConns())
	}
	select {
	case <-woken:
	default:
	}
	moveExec(t, database, "commit an event", `insert into events (issue_key, seq, type, actor, payload, notify)
		values ('MOVE-2', 1, 'issue.updated', '{"kind":"user","id":"alice"}', '{}', false)`)
	testwait.Receive(t, "the readers to be woken while every shared connection is taken", woken)
	write.Commit(t)
	deliverytest.AwaitNoWaitingChange(t, database)
}

func TestTheAgeOfTheOldestWaitingChangeIsExported(t *testing.T) {
	t.Parallel()
	const name = "envoy_dispatch_delivery_changes_waiting_oldest_seconds"
	const every = 10 * time.Second
	database := storetest.Open(t)
	registry := metrics.New()
	clock := clocktest.New(time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC))
	moveExec(t, database, "leave a change that has waited an hour, and one that has not", `
		insert into delivery_changes_pending (at, kind, repo, ref)
		values (clock_timestamp() - interval '1 hour', 'issue_facts', 'MOVE', 'OLD'), (clock_timestamp(), 'issue_facts', 'MOVE', 'NEW')`)
	running, stop := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		delivery.RunWaitingAge(running, database.Pool, registry, clock)
	}()
	testcleanup.Add(t, func() {
		stop()
		testwait.ReceiveInCleanup(t, "the reading of the age to stop", stopped)
	})
	require := func(when string, matches func(value int64, present bool) bool) {
		t.Helper()
		clock.AwaitArmedAt(t, "the wait after the read "+when, clock.Now().Add(every))
		var value int64
		present := false
		for line := range strings.Lines(string(registry.Text(name))) {
			if n, _ := fmt.Sscanf(line, name+" %d", &value); n == 1 {
				present = true
			}
		}
		if !matches(value, present) {
			t.Errorf("%s the metric is %d (present %t)", when, value, present)
		}
	}
	zero := func(value int64, present bool) bool { return present && value == 0 }

	require("with a change that waits since an hour", func(value int64, present bool) bool { return present && value >= 3600 && value < 7200 })
	if _, err := delivery.DrainPending(t.Context(), database.Pool); err != nil {
		t.Fatal(err)
	}
	clock.Advance(every)
	require("after the move", zero)
	moveExec(t, database, "make the read fail", `alter table delivery_changes_pending rename to delivery_changes_away`)
	clock.Advance(every)
	require("after a read that failed", func(_ int64, present bool) bool { return !present })
	moveExec(t, database, "let the read succeed", `alter table delivery_changes_away rename to delivery_changes_pending`)
	clock.Advance(every)
	require("once a read succeeds again", zero)
}
