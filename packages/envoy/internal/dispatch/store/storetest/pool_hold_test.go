package storetest

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const poolHoldEnv = "STORETEST_POOL_HOLD"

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

func TestATestsAdminStatementEndsByTheConnectEndWhileDropsHoldThePool(t *testing.T) {
	if os.Getenv(poolHoldEnv) == "" {
		t.Skip(poolHoldEnv + " is not set: this row holds the admin pool's logins for most of the binary's run")
	}
	ready(t)
	end, bounded := testdb.ConnectEnd(t)
	if !bounded {
		t.Skip("the row needs a -timeout: without one no connect has an end")
	}
	ctx := context.Background()
	slots := int(shared.admin.Config().MaxConns)
	names := make([]string, slots)
	dropped := false
	for i := range names {
		names[i] = randomName(t, testDatabasePrefix)
		if _, err := shared.admin.Exec(ctx, "create database "+names[i]+" strategy file_copy"); err != nil {
			t.Fatalf("create a database to drop: %v", err)
		}
		if _, err := shared.admin.Exec(ctx, testdb.WithoutJIT(names[i])); err != nil {
			t.Fatalf("turn JIT off on a database to drop: %v", err)
		}
	}
	testcleanup.Add(t, func() {
		if !dropped {
			for _, name := range names {
				dropDatabase(name)
			}
		}
	})
	trigger := fmt.Sprintf("storetest_pool_hold_%d", os.Getpid())
	control, err := pgx.Connect(ctx, testdb.WithConnectDeadline(t, databaseURL(shared.server, "postgres"))+"&application_name=storetest-pool-hold")
	if err != nil {
		t.Fatalf("connect for the hold: %v", err)
	}
	testcleanup.Add(t, func() {
		_, _ = control.Exec(context.Background(), "drop event trigger if exists "+trigger)
		_, _ = control.Exec(context.Background(), "drop function if exists "+trigger+"()")
		_ = control.Close(context.Background())
	})
	hold := time.Until(end) + 20*time.Second
	if hold >= testdb.NoDeadlineConnectTimeout {
		t.Fatalf("the hold would be %s, not under the drops' %s: run this row under a shorter -timeout (90s)", hold.Round(time.Second), testdb.NoDeadlineConnectTimeout)
	}
	name := strings.ReplaceAll(adminApplicationName(), "'", "")
	for _, statement := range []string{
		fmt.Sprintf("create or replace function %s() returns event_trigger language plpgsql as $f$ begin if current_setting('application_name') = '%s' then perform pg_sleep(%f); end if; end $f$", trigger, name, hold.Seconds()),
		"create event trigger " + trigger + " on login execute function " + trigger + "()",
	} {
		if _, err := control.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	shared.admin.Reset()
	dropped = true
	for _, name := range names {
		dropDatabase(name)
	}
	testwait.Until(t, "the drops to fill the admin pool", func() (string, bool) {
		stat := shared.admin.Stat()
		return fmt.Sprintf("%d of %d connections being made", stat.ConstructingConns(), slots), int(stat.ConstructingConns()) >= slots
	})
	t.Logf("%d drops wait on logins held %s from %s; the connect end is in %s", slots, hold.Round(time.Second), time.Now().UTC().Format(time.RFC3339), time.Until(end).Round(time.Second))

	failed := make(chan string, 1)
	done := make(chan struct{})
	began := time.Now()
	go func() {
		defer close(done)
		Empty(stopsOnFatal{T: t, failed: failed, returned: done})
	}()
	giveUp := time.NewTimer(time.Until(end.Add(testwait.Margin() / 2)))
	defer giveUp.Stop()
	select {
	case <-done:
		left := time.Until(end)
		select {
		case message := <-failed:
			t.Logf("Empty's statement ended %s after it began, %s before the connect end: %s", time.Since(began).Round(time.Second), left.Round(time.Second), message)
			if left > 5*time.Second {
				t.Fatalf("Empty's statement ended %s before the connect end; want it to end at that end, its bound", left.Round(time.Second))
			}
		default:
			t.Fatal("Empty made its database while the drops held every connection of the admin pool: the pool was not full, so this run proves nothing")
		}
	case <-giveUp.C:
		t.Errorf("Empty's statement had not ended %s after it began, %s past the connect end: its wait for one of the admin pool's connections outlasts that end", time.Since(began).Round(time.Second), time.Since(end).Round(time.Second))
		guard := time.NewTimer(time.Until(hangGuardAt(end)))
		defer guard.Stop()
		select {
		case <-done:
		case <-guard.C:
		}
	}
}

const poolHeldChildEnv = "STORETEST_POOL_HELD_CHILD"

const poolHeldChildTimeout = 35 * time.Second

func TestATestsAdminStatementEndsByTheConnectEndWhileEveryAdminConnectionIsHeld(t *testing.T) {
	if os.Getenv(poolHeldChildEnv) != "" {
		t.Skip("this is the child's binary")
	}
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

func TestATestsAdminStatementEndsByTheConnectEndWhileEveryAdminConnectionIsHeldChild(t *testing.T) {
	if os.Getenv(poolHeldChildEnv) == "" {
		t.Skip(poolHeldChildEnv + " is not set: this test is the child of TestATestsAdminStatementEndsByTheConnectEndWhileEveryAdminConnectionIsHeld")
	}
	ready(t)
	end, bounded := testdb.ConnectEnd(t)
	if !bounded {
		t.Fatal("the child runs with no -test.timeout, so it has no connect end")
	}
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
	giveUp := time.NewTimer(time.Until(end.Add(testwait.Margin() / 2)))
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
		letGo()
		guard := time.NewTimer(time.Until(hangGuardAt(end)))
		defer guard.Stop()
		select {
		case <-done:
		case <-guard.C:
		}
	}
}

var adminWait = regexp.MustCompile(`wait for an admin connection \(waited (\S+) of a (\S+) bound\): `)

func TestACleanupHangGuardLeavesTimeBeforeTheSameBinaryDeadline(t *testing.T) {
	t.Parallel()
	end := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	guard := hangGuardAt(end)
	deadline := testwait.DeadlineGivingUpAt(end)
	spare := deadline.Sub(guard)
	for _, row := range []struct {
		name  string
		began time.Time
		want  time.Time
	}{
		{"well before the guard", guard.Add(-2 * spare), guard},
		{"just before the guard", guard.Add(-spare / 2), guard.Add(spare / 4)},
		{"at the guard", guard, guard.Add(spare / 2)},
		{"past the guard", guard.Add(spare / 2), guard.Add(3 * spare / 4)},
		{"at the binary deadline", deadline, deadline},
		{"past the binary deadline", deadline.Add(time.Second), deadline},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := cleanupHangGuardAt(end, row.began); !got.Equal(row.want) {
				t.Fatalf("cleanup guard = %s, want %s", got, row.want)
			}
		})
	}
}

type cleanupAtDeadline struct {
	testing.TB
	deadline time.Time
	cleanup  func()
}

func (c *cleanupAtDeadline) Deadline() (time.Time, bool) { return c.deadline, true }

func (c *cleanupAtDeadline) Cleanup(cleanup func()) { c.cleanup = cleanup }

func TestAPoolCleanupPastTheHangGuardClosesIdleConnectionsAndReportsHeldOnes(t *testing.T) {
	t.Parallel()
	database := Open(t)
	for _, held := range []bool{false, true} {
		t.Run(fmt.Sprintf("held=%t", held), func(t *testing.T) {
			config := database.Pool.Config()
			config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
			opened, err := pgxpool.NewWithConfig(t.Context(), config)
			if err != nil {
				t.Fatal(err)
			}
			testcleanup.Add(t, opened.Close)
			connection, err := opened.Acquire(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if held {
				testcleanup.Add(t, connection.Release)
			} else {
				connection.Release()
			}
			const what = "the pool whose cleanup starts past the hang guard"
			deadline := time.Now().Add(2 * time.Second)
			failure := fatalOf(t, func(tb testing.TB) {
				cleanup := &cleanupAtDeadline{TB: tb, deadline: deadline}
				end, _ := testdb.ConnectEnd(cleanup)
				if !time.Now().After(hangGuardAt(end)) {
					tb.Fatal("the cleanup did not start past the hang guard, so this row proves nothing")
				}
				closeThroughTheSharedWait(cleanup, what, store.NewPool(opened))
				cleanup.cleanup()
			})
			if !held {
				if failure != "" {
					t.Fatalf("closing an idle pool failed: %s", failure)
				}
				if stat := opened.Stat(); stat.TotalConns() != 0 {
					t.Fatalf("the cleanup returned with %d connections still in its pool", stat.TotalConns())
				}
			} else {
				if !strings.Contains(failure, what) || !strings.Contains(failure, "did not close") {
					t.Fatalf("the cleanup of a pool with a held connection answered %q, want a failure naming the pool", failure)
				}
				if time.Now().After(deadline) {
					t.Fatalf("the cleanup reported the held connection after the binary deadline %s", deadline)
				}
			}
		})
	}
}
