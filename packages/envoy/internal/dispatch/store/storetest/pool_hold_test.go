package storetest

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
