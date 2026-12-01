package storetest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// adminLateChildEnv selects TestALaterAdminConnectionEndsByTheConnectEndChild in a child of this
// test binary, and holds the child's wait (adminLateChildWait).
const adminLateChildEnv = "STORETEST_ADMIN_LATE_CHILD"

// adminLateChildTimeout is the child's -timeout: its connect end (testdb.ConnectEnd) is 25 s into
// the run, and go test's alarm testwait.Margin past that end.
const adminLateChildTimeout = 55 * time.Second

// adminLateChildWait is how long after its admin pool opened the child asks it for a new
// connection: 5 s before the child's connect end. A connect timeout fixed when the pool opened is
// the 24 s then left before that end, rounded down, so that connect ends at least this wait less a
// second past the end, 19 s, which is past the child's give-up timer, testwait.Margin/2 past the
// end; a timeout taken as the connection is made is the 4 s left then, and ends by the end.
const adminLateChildWait = 20 * time.Second

// adminLateHold is how long the server holds each login of the child's admin pool: the child's
// -timeout and 5 s more. Every held login begins inside the child's run, so the hold outlasts each
// connect the child makes, which go test's alarm ends by the child's deadline at the latest, and
// its backend sleeps no longer than this past its login, not on beside the server's other tests.
const adminLateHold = adminLateChildTimeout + 5*time.Second

// TestALaterAdminConnectionEndsByTheConnectEnd is Tester5032's row (forcing FA on
// cybermonklabs/legion#5189): the admin pool, opened by the first test that asks, makes a
// connection long after, while the server holds that connection's login. The connect must end on
// pgx's own error by the binary's deadline less testwait's margin (testdb.ConnectEnd), never
// outlast it into go test's alarm, and the row fails by name where it has not ended by half the
// margin past that end. A pool whose new connections keep the first test's connect timeout, or
// one computed when the pool opened, fails it.
//
// The child, under -timeout 55s, opens its admin pool, makes its first connection, has the server
// hold every later login of that pool for 60 s (adminLateHold), and asks the pool for a new
// connection 20 s after it opened (adminLateChildWait), 5 s before its connect end. The hold is an
// event trigger on login, which needs a superuser on PostgreSQL 17 or later: the child skips where
// the test server's login cannot make it, and fails there on GitHub Actions, whose server can
// (testdb.SkipOutsideCI). It reaches only the child's own admin logins (their application_name,
// adminApplicationName, which names the child's process) and is dropped when the child's row
// ends. The child also skips where a connect of its own before the late one timed out on its
// bound, the connect end: that machine is too slow for the row to say anything. This row fails
// where the child fails, and skips on the child's skip.
func TestALaterAdminConnectionEndsByTheConnectEnd(t *testing.T) {
	if os.Getenv(adminLateChildEnv) != "" {
		t.Skip("this is the child's binary")
	}
	// It only waits on its child, so it runs beside this package's other such rows.
	t.Parallel()
	ready(t)
	ctx := testwait.Context(t)
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestALaterAdminConnectionEndsByTheConnectEndChild$", "-test.timeout="+adminLateChildTimeout.String(), "-test.v")
	child.Env = append(os.Environ(), adminLateChildEnv+"="+adminLateChildWait.String())
	var output bytes.Buffer
	child.Stdout, child.Stderr = &output, &output
	if err := child.Run(); err != nil {
		t.Fatalf("the child exited %v: its admin pool's late connection did not end on pgx's connect timeout by its connect end:\n%s", err, &output)
	}
	if strings.Contains(output.String(), "--- SKIP: TestALaterAdminConnectionEndsByTheConnectEndChild (") {
		t.Skipf("the child skipped, so the row says nothing here:\n%s", &output)
	}
	if !strings.Contains(output.String(), "--- PASS: TestALaterAdminConnectionEndsByTheConnectEndChild (") {
		t.Fatalf("the child's row did not pass, so it held no login and made no late connection:\n%s", &output)
	}
	// The child's timing lines, for the run that shows the row passing.
	t.Logf("the child passed:\n%s", &output)
}

// TestALaterAdminConnectionEndsByTheConnectEndChild is the child of
// TestALaterAdminConnectionEndsByTheConnectEnd. It runs only when the parent re-executes this
// binary, with the child's wait in adminLateChildEnv.
func TestALaterAdminConnectionEndsByTheConnectEndChild(t *testing.T) {
	if os.Getenv(adminLateChildEnv) == "" {
		t.Skip(adminLateChildEnv + " is not set: this test is the child of TestALaterAdminConnectionEndsByTheConnectEnd")
	}
	wait, err := time.ParseDuration(os.Getenv(adminLateChildEnv))
	if err != nil {
		t.Fatalf("%s: %v", adminLateChildEnv, err)
	}
	ready(t)
	opened := time.Now()
	end, bounded := testdb.ConnectEnd(t)
	if !bounded {
		t.Fatal("the child runs with no -test.timeout, so it has no connect end")
	}
	ctx := context.Background()
	if _, err := shared.admin.Exec(ctx, "select 1"); err != nil {
		if pgconn.Timeout(err) {
			t.Skipf("the first admin statement's connect timed out on its bound, the connect end %s from now: this machine is too slow for the row to say anything: %v", time.Until(end).Round(time.Millisecond), err)
		}
		t.Fatalf("the first admin statement: %v", err)
	}
	// The hold, made and dropped on a connection of the row's own, whose application_name the
	// trigger passes over. Its name is this process's, as the admin pool's is, so a hold another
	// run makes on the same server at the same time is another trigger.
	control, err := pgx.Connect(ctx, testdb.WithConnectDeadline(t, databaseURL(shared.server, "postgres"))+"&application_name=storetest-admin-hold")
	if err != nil {
		if pgconn.Timeout(err) {
			t.Skipf("the connect for the hold timed out on its bound, the connect end %s from now: this machine is too slow for the row to say anything: %v", time.Until(end).Round(time.Millisecond), err)
		}
		t.Fatalf("connect for the hold: %v", err)
	}
	trigger := fmt.Sprintf("storetest_admin_hold_%d", os.Getpid())
	testcleanup.Add(t, func() {
		_, _ = control.Exec(context.Background(), "drop event trigger if exists "+trigger)
		_, _ = control.Exec(context.Background(), "drop function if exists "+trigger+"()")
		_ = control.Close(context.Background())
	})
	name := strings.ReplaceAll(adminApplicationName(), "'", "")
	for _, statement := range []string{
		fmt.Sprintf("create or replace function %s() returns event_trigger language plpgsql as $f$ begin if current_setting('application_name') = '%s' then perform pg_sleep(%d); end if; end $f$", trigger, name, int64(adminLateHold/time.Second)),
		"create event trigger " + trigger + " on login execute function " + trigger + "()",
	} {
		if _, err := control.Exec(ctx, statement); err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "42501" {
				testdb.SkipOutsideCI(t, "the test server's login cannot make the event trigger on login that holds the admin pool's logins (it must be a superuser, on PostgreSQL 17 or later): %s: %v", statement, err)
			}
			t.Fatalf("%s: %v", statement, err)
		}
	}
	t.Logf("every login of this process's admin pool (application_name %q) held %s from %s, %s after the pool opened", name, adminLateHold, time.Now().UTC().Format(time.RFC3339), time.Since(opened).Round(time.Millisecond))
	// The stage of the row's subject, not a wait for a fact: only wall time between the pool's
	// opening and this connection tells a bound taken as a connection is made from one fixed when
	// the pool opened. It is counted from the opening, so a slow first connection or hold does not
	// move the late connection toward the connect end.
	time.Sleep(time.Until(opened.Add(wait)))
	shared.admin.Reset()
	began := time.Now()
	answered := make(chan error, 1)
	go func() {
		_, err := shared.admin.Exec(ctx, "select 1")
		answered <- err
	}()
	// A hang guard, not the bound this row proves: the connect's own timeout ends at the connect end,
	// whole seconds rounded down, so up to a second before it, and a shared wait gives up at that end
	// itself; correct code reaches this timer, testwait.Margin/2 past the end, only by stalling.
	giveUp := time.NewTimer(time.Until(end.Add(testwait.Margin / 2)))
	defer giveUp.Stop()
	select {
	case err := <-answered:
		left := time.Until(end)
		t.Logf("the late admin connection, asked for %s after the pool opened, answered %v after %s, %s before the connect end", began.Sub(opened).Round(time.Millisecond), err, time.Since(began).Round(time.Millisecond), left.Round(time.Millisecond))
		if err == nil {
			t.Fatalf("a connect whose login was held %s answered no error", adminLateHold)
		}
		if !pgconn.Timeout(err) {
			t.Fatalf("the late admin connection ended on %v; want pgx's connect timeout", err)
		}
		// The bound is whole seconds, rounded down (testdb.TimeoutUntil), so the timeout comes up
		// to a second before the end; a timeout well before it is a bound that ended for another
		// reason, as a shorter connect_timeout would. A reading of the clock that load cannot fail:
		// a loaded machine times out later, with less left.
		if left > 5*time.Second {
			t.Fatalf("the late admin connection timed out %s before the connect end; want it to time out at that end", left.Round(time.Second))
		}
	case <-giveUp.C:
		t.Fatalf("the late admin connection had not ended %s after it began, %s past the connect end (the binary's deadline less %s): its connect timeout outlasts that end", time.Since(began).Round(time.Second), time.Since(end).Round(time.Second), testwait.Margin)
	}
}
