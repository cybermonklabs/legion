package storetest

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// poolHoldEnv runs TestATestsAdminStatementEndsByTheConnectEndWhileAllAdminSlotsAreHeld when set.
const poolHoldEnv = "STORETEST_POOL_HOLD"

// stopsOnFatal is t with its Fatal and Fatalf recorded rather than failing t, for a call the row
// runs in a goroutine of its own and whose failure it reads: until returned is closed, which the
// row does when that call returns, each sends its message and ends that goroutine. Every other
// method is t's, Deadline among them, so testdb.ConnectEnd reads t's. A cleanup the call
// registered through it runs once t ends, after the call returned and its failure was read, so a
// Fatal or Fatalf after returned is closed fails t itself, by name: recorded, it would be read by
// no one, and the cleanup's failure lost.
type stopsOnFatal struct {
	*testing.T
	failed   chan<- string
	returned <-chan struct{}
}

func (s stopsOnFatal) Fatalf(format string, args ...any) {
	select {
	case <-s.returned:
		s.T.Helper()
		s.T.Fatalf(format, args...)
	default:
	}
	s.failed <- fmt.Sprintf(format, args...)
	runtime.Goexit()
}

func (s stopsOnFatal) Fatal(args ...any) {
	select {
	case <-s.returned:
		s.T.Helper()
		s.T.Fatal(args...)
	default:
	}
	s.failed <- fmt.Sprint(args...)
	runtime.Goexit()
}

// fatalOf runs call with t's Fatal and Fatalf recorded (stopsOnFatal), in a goroutine of its own,
// waits for it to end, and answers what it recorded: "" where call returned. The wait has no bound
// of its own: a call that never ends is bounded by go test's alarm.
func fatalOf(t *testing.T, call func(t testing.TB)) string {
	failed := make(chan string, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		call(stopsOnFatal{T: t, failed: failed, returned: done})
	}()
	<-done
	select {
	case message := <-failed:
		return message
	default:
		return ""
	}
}

// TestATestsAdminStatementEndsByTheConnectEndWhileAllAdminSlotsAreHeld adapts the held-login
// probe of cddf290615 on cybermonklabs/legion#5189 to C3: one real drop holds the drop slot,
// and three held logins take the three creation slots. Empty must end on its own error when its
// wait for a slot runs out, not wait for one of those logins to finish. The fixture releases the
// logins only after reading Empty's answer, or at a hang guard if it never answers.
//
// An event trigger on login needs a superuser. Run this test alone against a test server:
// STORETEST_POOL_HOLD=1 go test -timeout 90s -run '^TestATestsAdminStatementEndsByTheConnectEndWhileAllAdminSlotsAreHeld$'.
// TestATestsAdminStatementEndsByTheConnectEndWhileEveryAdminConnectionIsHeld tests the bound
// when all pool connections are held but a creation slot is free, without a superuser.
func TestATestsAdminStatementEndsByTheConnectEndWhileAllAdminSlotsAreHeld(t *testing.T) {
	if os.Getenv(poolHoldEnv) == "" {
		t.Skip(poolHoldEnv + " is not set: this row uses a login event trigger")
	}
	ready(t)
	end, bounded := testdb.ConnectEnd(t)
	if !bounded {
		t.Skip("the row needs a -timeout: without one no connect has an end")
	}
	ctx := testwait.Context(t)
	victim := randomName(t, "dispatch_test_")
	if err := adminExec(t, "create database "+victim+" strategy file_copy"); err != nil {
		t.Fatalf("create a database to drop: %v", err)
	}
	dropping := false
	testcleanup.Add(t, func() {
		if !dropping {
			dropDatabase(victim)
		}
	})
	trigger := fmt.Sprintf("storetest_pool_hold_%d", os.Getpid())
	control, err := pgx.Connect(ctx, databaseURL(shared.server, "postgres"))
	if err != nil {
		t.Fatalf("connect for the hold: %v", err)
	}
	testcleanup.Add(t, func() {
		for _, statement := range []string{"drop event trigger if exists " + trigger, "drop function if exists " + trigger + "()"} {
			if _, err := control.Exec(context.Background(), statement); err != nil {
				t.Errorf("%s: %v", statement, err)
			}
		}
		_ = control.Close(context.Background())
	})
	key := int64(os.Getpid())
	if _, err := control.Exec(ctx, "select pg_advisory_lock($1)", key); err != nil {
		t.Fatalf("hold the lock that blocks the logins: %v", err)
	}
	release := sync.OnceFunc(func() {
		if _, err := control.Exec(context.Background(), "select pg_advisory_unlock($1)", key); err != nil {
			t.Errorf("release the lock that blocks the logins: %v", err)
			_ = control.Close(context.Background())
		}
	})
	defer release()
	for _, statement := range []string{
		fmt.Sprintf("create function %s() returns event_trigger language plpgsql as $f$ begin if current_setting('application_name') = '%s' then perform pg_advisory_xact_lock_shared(%d); end if; end $f$", trigger, adminApplicationName(), key),
		"create event trigger " + trigger + " on login execute function " + trigger + "()",
	} {
		if _, err := control.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}

	shared.admin.Reset()
	dropping = true
	dropDatabase(victim)
	var logins sync.WaitGroup
	testcleanup.Add(t, logins.Wait)
	for range cap(shared.makeSlots) {
		shared.makeSlots <- struct{}{}
		logins.Go(func() {
			defer func() { <-shared.makeSlots }()
			// Use the drop's connect policy so the test deadline cannot end the fixture's hold.
			conn, err := shared.admin.Acquire(teardown)
			if err != nil {
				t.Errorf("hold a creation slot: %v", err)
				return
			}
			conn.Release()
		})
	}
	slots := shared.admin.Config().MaxConns
	testwait.Until(t, "a held login for each connection of the admin pool", func() (int32, bool) {
		connecting := shared.admin.Stat().ConstructingConns()
		return connecting, connecting == slots
	})

	failed := make(chan string, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		Empty(stopsOnFatal{T: t, failed: failed, returned: done})
	}()
	// A hang guard only: a bounded wait returns on its own error while the fixture holds the slots.
	guard := time.NewTimer(time.Until(end.Add(testwait.Margin / 2)))
	defer guard.Stop()
	select {
	case <-done:
		select {
		case message := <-failed:
			match := adminWait.FindStringSubmatch(message)
			if match == nil || !strings.Contains(message, "context deadline exceeded") {
				t.Fatalf("Empty ended on %q; want its admin wait's deadline", message)
			}
			waited, waitedErr := time.ParseDuration(match[1])
			bound, boundErr := time.ParseDuration(match[2])
			if waitedErr != nil || boundErr != nil || waited < bound {
				t.Fatalf("Empty did not report waiting out its bound: %s", message)
			}
			t.Log(message)
		default:
			t.Fatal("Empty made its database while all admin slots were held")
		}
	case <-guard.C:
		t.Error("Empty's wait for an admin slot outlasted its connect end")
		release()
		guard.Reset(time.Until(hangGuardAt(end)))
		select {
		case <-done:
		case <-guard.C:
		}
	}
}

// poolHeldChildEnv selects TestATestsAdminStatementEndsByTheConnectEndWhileEveryAdminConnectionIsHeldChild
// in a child of this test binary.
const poolHeldChildEnv = "STORETEST_POOL_HELD_CHILD"

// poolHeldChildTimeout is the child's -timeout: its connect end (testdb.ConnectEnd) is 5 s into
// the run, and go test's alarm testwait.Margin past that end.
const poolHeldChildTimeout = 35 * time.Second

// TestATestsAdminStatementEndsByTheConnectEndWhileEveryAdminConnectionIsHeld is the row CI runs
// for the bound on a test's wait for an admin connection (adminExec), with no superuser and no
// variable to set. The child, under -timeout 35s, holds every connection of its admin pool itself
// (shared.admin.Acquire, MaxConns times) and asks for an empty database (Empty). Empty must end on
// its wait's deadline, the connect end, before half the margin past that end. A wait on
// context.Background() has no bound: it waits for a held connection, and the child fails by name
// half the margin past the end, then lets its connections go so the wait ends. The child skips,
// and this row on its skip, where a held connection's connect times out: the seconds left before
// the connect end bound each of them, and a login slower than that says nothing of the wait.
func TestATestsAdminStatementEndsByTheConnectEndWhileEveryAdminConnectionIsHeld(t *testing.T) {
	if os.Getenv(poolHeldChildEnv) != "" {
		t.Skip("this is the child's binary")
	}
	// It only waits on its child, so it runs beside this package's other such rows.
	t.Parallel()
	ready(t)
	ctx := testwait.Context(t)
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestATestsAdminStatementEndsByTheConnectEndWhileEveryAdminConnectionIsHeldChild$", "-test.timeout="+poolHeldChildTimeout.String(), "-test.v")
	child.Env = append(os.Environ(), poolHeldChildEnv+"=1")
	var output bytes.Buffer
	child.Stdout, child.Stderr = &output, &output
	if err := child.Run(); err != nil {
		t.Fatalf("the child exited %v: a test's admin statement did not end by its connect end while every admin connection was held:\n%s", err, &output)
	}
	if strings.Contains(output.String(), "--- SKIP: TestATestsAdminStatementEndsByTheConnectEndWhileEveryAdminConnectionIsHeldChild (") {
		t.Skipf("the child skipped, so this machine was too slow for the row to say anything:\n%s", &output)
	}
	if !strings.Contains(output.String(), "--- PASS: TestATestsAdminStatementEndsByTheConnectEndWhileEveryAdminConnectionIsHeldChild (") {
		t.Fatalf("the child's row did not pass, so it held no connection and made no statement:\n%s", &output)
	}
}

// TestATestsAdminStatementEndsByTheConnectEndWhileEveryAdminConnectionIsHeldChild is the child of
// TestATestsAdminStatementEndsByTheConnectEndWhileEveryAdminConnectionIsHeld. It runs only when
// the parent re-executes this binary.
func TestATestsAdminStatementEndsByTheConnectEndWhileEveryAdminConnectionIsHeldChild(t *testing.T) {
	if os.Getenv(poolHeldChildEnv) == "" {
		t.Skip(poolHeldChildEnv + " is not set: this test is the child of TestATestsAdminStatementEndsByTheConnectEndWhileEveryAdminConnectionIsHeld")
	}
	ready(t)
	end, bounded := testdb.ConnectEnd(t)
	if !bounded {
		t.Fatal("the child runs with no -test.timeout, so it has no connect end")
	}
	// Every connection the pool may make, each made at once and held. Each acquire makes a new
	// connection, whose connect is bounded by the seconds left before the connect end (openAdmin),
	// so none of these waits outlasts that end by more than a second.
	slots := int(shared.admin.Config().MaxConns)
	type acquired struct {
		connection *pgxpool.Conn
		err        error
	}
	answers := make(chan acquired, slots)
	for range slots {
		go func() {
			connection, err := shared.admin.Acquire(context.Background())
			answers <- acquired{connection, err}
		}()
	}
	var held []*pgxpool.Conn
	letGo := func() {
		for _, connection := range held {
			connection.Release()
		}
	}
	testcleanup.Add(t, letGo)
	var timedOut, failed []string
	for range slots {
		answer := <-answers
		switch {
		case answer.err == nil:
			held = append(held, answer.connection)
		case pgconn.Timeout(answer.err):
			timedOut = append(timedOut, answer.err.Error())
		default:
			failed = append(failed, answer.err.Error())
		}
	}
	if len(failed) > 0 {
		t.Fatalf("hold the admin pool's %d connections: %s", slots, strings.Join(failed, "; "))
	}
	if len(timedOut) > 0 {
		t.Skipf("%d of the admin pool's %d connections timed out on their connect, bounded by the connect end %s from now: this machine is too slow for the row to say anything: %s", len(timedOut), slots, time.Until(end).Round(time.Millisecond), strings.Join(timedOut, "; "))
	}

	failure := make(chan string, 1)
	done := make(chan struct{})
	began := time.Now()
	go func() {
		defer close(done)
		Empty(stopsOnFatal{T: t, failed: failure, returned: done})
	}()
	// A hang guard, not the bound this row proves: Empty's wait ends at the connect end, whole
	// seconds rounded down, so up to a second before it, and a shared wait gives up at that end
	// itself; correct code reaches this timer, testwait.Margin/2 past the end, only by stalling.
	giveUp := time.NewTimer(time.Until(end.Add(testwait.Margin / 2)))
	defer giveUp.Stop()
	select {
	case <-done:
		select {
		case message := <-failure:
			if !adminWait.MatchString(message) || !strings.Contains(message, "context deadline exceeded") {
				t.Fatalf("Empty ended %s after it began on %q; want its wait for an admin connection to end on that wait's deadline", time.Since(began).Round(time.Millisecond), message)
			}
			t.Logf("Empty ended %s after it began, %s before the connect end, on its wait's deadline: %s", time.Since(began).Round(time.Millisecond), time.Until(end).Round(time.Millisecond), message)
		default:
			t.Fatal("Empty made its database while every connection of the admin pool was held: the pool was not full, so this run proves nothing")
		}
	case <-giveUp.C:
		t.Errorf("Empty had not ended %s after it began, %s past the connect end: its wait for one of the admin pool's connections outlasts that end", time.Since(began).Round(time.Second), time.Since(end).Round(time.Second))
		// The verdict is given. The held connections are let go so the wait ends, and the row waits
		// for Empty so it does not register a cleanup on a finished test. A hang guard only, past
		// the connect end, where every shared wait gives up, and before go test's alarm.
		letGo()
		guard := time.NewTimer(time.Until(hangGuardAt(end)))
		defer guard.Stop()
		select {
		case <-done:
		case <-guard.C:
		}
	}
}

func TestACloneMakesItsDatabaseWhileDropsHoldTheDropSlot(t *testing.T) {
	ready(t)
	ctx := testwait.Context(t)
	adminURL := databaseURL(shared.server, "postgres")
	connect := func(what string) *pgx.Conn {
		t.Helper()
		conn, err := pgx.Connect(ctx, adminURL)
		if err != nil {
			t.Fatalf("connect to %s: %v", what, err)
		}
		return conn
	}
	reader := connect("observe the drops")
	defer reader.Close(context.Background())
	holder := connect("hold the databases' locks")
	defer holder.Close(context.Background())

	const victims = 4 // enough to exhaust C0's admin pool when each drop takes a connection
	var names, statements []string
	started := false
	t.Cleanup(func() {
		if !started {
			for _, name := range names {
				dropDatabase(name)
			}
		}
	})
	for range victims {
		name := randomName(t, "dispatch_test_")
		if err := adminExec(t, "create database "+name+" strategy file_copy"); err != nil {
			t.Fatalf("create a database to drop: %v", err)
		}
		names = append(names, name)
		statements = append(statements, "drop database "+name)
	}
	tx, err := holder.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the database locks: %v", err)
	}
	for _, name := range names {
		// COMMENT takes a lock on the database object that DROP cannot take until rollback.
		if _, err := tx.Exec(ctx, "comment on database "+name+" is 'held'"); err != nil {
			t.Fatalf("hold the lock on %s: %v", name, err)
		}
	}

	blockedDrops := func() []string {
		t.Helper()
		var blocked []string
		if err := reader.QueryRow(ctx, `
			select coalesce(array_agg(query), '{}') from pg_stat_activity
			where datname = current_database() and query = any($1) and `+lockwaittest.Waiting+`
			and $2 = any(pg_blocking_pids(pid))
		`, statements, int32(holder.PgConn().PID())).Scan(&blocked); err != nil {
			t.Fatalf("read drops blocked by the holder: %v", err)
		}
		return blocked
	}
	queuedDrops := func() int {
		shared.dropMu.Lock()
		defer shared.dropMu.Unlock()
		queued := 0
		for _, name := range names {
			// C0 never reports this state; its four drops must all reach Postgres.
			if shared.dropping[name] == "waiting for the drop slot" {
				queued++
			}
		}
		return queued
	}

	started = true
	dropDatabase(names[0])
	testwait.Until(t, "the first drop to wait on its database lock in Postgres", func() ([]string, bool) {
		blocked := blockedDrops()
		return blocked, slices.Contains(blocked, statements[0])
	})
	for _, name := range names[1:] {
		dropDatabase(name)
	}
	pending := testwait.Until(t, "all four drops to wait on a database lock or the drop slot", func() (string, bool) {
		blocked, queued := blockedDrops(), queuedDrops()
		return fmt.Sprintf("%d blocked in Postgres and %d waiting for the drop slot", len(blocked), queued),
			slices.Contains(blocked, statements[0]) && len(blocked)+queued == victims
	})
	t.Log(pending)

	cloneURL, err := url.Parse(Empty(t))
	if err != nil {
		t.Fatal("the new database's connection string did not parse")
	}
	cloneName := strings.TrimPrefix(cloneURL.Path, "/")
	var exists bool
	if err := reader.QueryRow(ctx, "select exists(select from pg_database where datname = $1)", cloneName).Scan(&exists); err != nil {
		t.Fatalf("look up the new database: %v", err)
	}
	if !exists {
		t.Fatal("Empty returned before its database existed")
	}
	blocked := testwait.Until(t, "the first drop still to be blocked by the holder after Empty returns", func() ([]string, bool) {
		blocked := blockedDrops()
		return blocked, slices.Contains(blocked, statements[0])
	})
	if queued := queuedDrops(); len(blocked) != 1 || queued != victims-1 {
		t.Fatalf("after Empty returned: %d drops blocked in Postgres and %d waiting for the drop slot; want 1 and 3", len(blocked), queued)
	}
	t.Log("Empty made its database while the first drop held the slot and the other three waited")

	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("release the database locks: %v", err)
	}
	testwait.Until(t, "all four databases to be dropped after releasing their locks", func() ([]string, bool) {
		var remaining []string
		if err := reader.QueryRow(ctx, "select coalesce(array_agg(datname::text), '{}') from pg_database where datname = any($1)", names).Scan(&remaining); err != nil {
			t.Fatalf("look up the databases being dropped: %v", err)
		}
		return remaining, len(remaining) == 0
	})
}
