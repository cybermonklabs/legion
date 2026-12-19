package storetest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The rows of this file read the sweep of the databases that ended runs left (sweepOrphans) and
// the run's lock that a binary's owner connection holds (claimRun). A row that starts copies of
// this test binary gives each a TMPDIR of its own, as each sandboxed test action of a Bazel run
// has: what a copy's sweep reads is on the server, not in a directory two copies share.

// runsChildEnv selects TestARunsDatabasesChild in a copy of this test binary and names its part:
// "holder" or "sweeper".
const runsChildEnv = "STORETEST_RUNS_CHILD"

// runsGatesEnv names the directory of the gate files a runs copy waits for.
const runsGatesEnv = "STORETEST_RUNS_GATES"

// runsResweepEnv, where set, has a holder sweep again once its resweep gate exists.
const runsResweepEnv = "STORETEST_RUNS_RESWEEP"

// runsFromKey is the key of the template of a holder's own (OpenFrom).
const runsFromKey = "storetest runs: OpenFrom"

// runsReady is the line a holder writes once it has its databases and its own sweep has ended.
const runsReady = "storetest runs: the holder is ready"

// sweepEnded begins the line a sweep writes as it ends (sweepOrphans).
const sweepEnded = "storetest: the sweep of the databases that ended runs left ended ("

// TestARunsDatabasesChild is the copies' test of the rows that start binaries whose databases a
// sweep reads. A holder opens a store and writes a row in it, makes a template of its own and a
// clone of that (OpenFrom), and writes runsReady once its own sweep has ended. It then waits for
// its continue gate, sweeping again first where runsResweepEnv says, and reads its row and clones
// its template again, which fails where a sweep dropped either. A sweeper opens a store, so its
// sweep runs, and waits for its exit gate once that sweep has ended. It runs only in a process
// that one of those rows starts.
func TestARunsDatabasesChild(t *testing.T) {
	part := os.Getenv(runsChildEnv)
	if part == "" {
		t.Skip(runsChildEnv + " is not set: this test is the copies' of the rows that start binaries whose databases a sweep reads")
	}
	gates := os.Getenv(runsGatesEnv)
	ctx := context.Background()
	database := Open(t)
	if part == "sweeper" {
		awaitSweepsEnded(t)
		awaitGateFile(t, "the sweeper's exit", filepath.Join(gates, "exit"))
		return
	}
	mark := "written by pid " + strconv.Itoa(os.Getpid())
	if _, err := database.Pool.Exec(ctx, "create table storetest_runs_mark (mark text not null)"); err != nil {
		t.Fatalf("make the table of the copy's row: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, "insert into storetest_runs_mark values ($1)", mark); err != nil {
		t.Fatalf("write the copy's row: %v", err)
	}
	var clone string
	if err := database.Pool.QueryRow(ctx, "select current_database()").Scan(&clone); err != nil {
		t.Fatalf("read the name of the copy's clone: %v", err)
	}
	OpenFrom(t, runsFromKey, rowMigrate)
	templates.Lock()
	template := templates.byKey[runsFromKey].name
	templates.Unlock()
	awaitSweepsEnded(t)
	t.Log(runsReady)
	if os.Getenv(runsResweepEnv) != "" {
		awaitGateFile(t, "the holder's resweep", filepath.Join(gates, "resweep"))
		end, bounded := testdb.ConnectEnd(t)
		startSweep(shared.server, shared.run, end, bounded)
		awaitSweepsEnded(t)
	}
	awaitGateFile(t, "the holder's continue", filepath.Join(gates, "continue"))
	conn, err := pgx.Connect(ctx, testdb.WithConnectDeadline(t, databaseURL(shared.server, clone)))
	if err != nil {
		t.Fatalf("connect to the holder's clone %s once the sweeps ended: %v", clone, err)
	}
	defer conn.Close(ctx)
	var read string
	if err := conn.QueryRow(ctx, "select mark from storetest_runs_mark").Scan(&read); err != nil || read != mark {
		t.Fatalf("read the holder's row once the sweeps ended: %q, %v; want %q", read, err, mark)
	}
	admin := openPostgresConn(t)
	check := randomName(t, "storetest_runs_check_")
	testcleanup.Add(t, func() { dropDatabases(t, admin, check) })
	if _, err := admin.Exec(ctx, cloneStatement(check, template)); err != nil {
		t.Fatalf("clone the holder's template %s once the sweeps ended: %v", template, err)
	}
	if _, err := admin.Exec(ctx, testdb.WithoutJIT(check)); err != nil {
		t.Fatalf("turn JIT off on %s: %v", check, err)
	}
}

// awaitSweepsEnded waits until each sweep this binary started has ended (shared.sweeping).
func awaitSweepsEnded(t *testing.T) {
	t.Helper()
	testwait.Until(t, "this binary's sweeps to end", func() (int32, bool) {
		sweeping := shared.sweeping.Load()
		return sweeping, sweeping == 0
	})
}

// startRunsChild starts a copy that runs TestARunsDatabasesChild as part, with env added, under a
// TMPDIR of its own, which holds its gate files too, and answers that TMPDIR.
func startRunsChild(t *testing.T, admin *pgx.Conn, s scheme, digest, name, part string, env ...string) (*rowChild, string) {
	t.Helper()
	temp := t.TempDir()
	child := startRowChild(t, admin, name, rowSet(s, digest, ""), []string{"-test.run=^TestARunsDatabasesChild$", "-test.v"},
		append([]string{runsChildEnv + "=" + part, runsGatesEnv + "=" + temp, "TMPDIR=" + temp}, env...)...)
	return child, temp
}

// openGate makes the gate file name in gates.
func openGate(t *testing.T, gates, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(gates, name), nil, 0o600); err != nil {
		t.Fatalf("open the gate %s: %v", name, err)
	}
}

// holderDatabases waits for the holder child to write runsReady and answers its databases: the
// clone of Open's template, the clone of its template of its own, and that template.
func holderDatabases(t *testing.T, child *rowChild) []string {
	t.Helper()
	clones := testwait.Until(t, "the copy "+child.name+" to make its databases and see its sweep end", func() ([]clonedFrom, bool) {
		child.mustRun(t, "it made its databases")
		clones := cloneLines(child.output.String())
		return clones, len(clones) == 2 && strings.Contains(child.output.String(), runsReady)
	})
	return []string{clones[0].database, clones[1].database, clones[1].template}
}

// awaitSessionsEnd waits until Postgres lists no session of the copy child that exited: none of its
// owner, admin, template and sweep connections, and none on one of databases. The server ends a
// session of a killed process once it reads the closed socket, and only then lets its locks go.
func awaitSessionsEnd(t *testing.T, admin *pgx.Conn, child *rowChild, databases []string) {
	t.Helper()
	pid := child.cmd.Process.Pid
	applications := []string{ownerApplicationName(pid), "storetest admin " + strconv.Itoa(pid), templateApplicationName(pid), sweepApplicationName(pid)}
	testwait.Until(t, "the sessions of the copy "+child.name+" to end", func() (int, bool) {
		var left int
		if err := admin.QueryRow(context.Background(), "select count(*) from pg_stat_activity where application_name = any($1) or datname = any($2)", applications, databases).Scan(&left); err != nil {
			t.Fatalf("count the sessions of the copy %s: %v", child.name, err)
		}
		return left, left == 0
	})
}

// TestABinaryKilledMidRunLeavesDatabasesTheNextBinaryDrops: a binary killed while it runs leaves
// its databases on the server, and the next binary's sweep drops them once the server has ended
// the killed binary's owner session, whatever temporary directory either runs in. A copy (the
// holder) clones Open's template, makes a template of its own and clones that, and is killed. Its
// three databases must still be on the server once the server has ended its sessions. A second
// copy, under another TMPDIR, as a second sandboxed test action of a Bazel run has, must drop each
// of them with its sweep and write a line naming it. A sweep that keeps the databases of every
// run fails here, as main's binaries, which sweep none, would, and so does one that reads a record
// of the run in its own TMPDIR. Both copies sign in as a login of the row's own (rowLogin), so no
// sweep of another binary on the server, whose login is another, drops the killed copy's databases
// before the second copy's sweep reads them.
func TestABinaryKilledMidRunLeavesDatabasesTheNextBinaryDrops(t *testing.T) {
	t.Parallel()
	role, password := rowLogin(t, openPostgresConn(t), "login createdb")
	server := shared.server
	server.User = url.UserPassword(role, password)
	signIn := DatabaseURLEnv + "=" + server.String()
	s := rowScheme(t)
	admin := rowAdmin(t, s)
	digest := rowDigest(t)
	killed, killedTemp := startRunsChild(t, admin, s, digest, "killed", "holder", signIn)
	left := holderDatabases(t, killed)
	run := runOf(t, left[0])
	if err := killed.cmd.Process.Kill(); err != nil {
		t.Fatalf("kill the copy %s: %v", killed.name, err)
	}
	testwait.Receive(t, "the killed copy to exit", killed.exited)
	awaitSessionsEnd(t, admin, killed, left)
	for _, name := range left {
		if !databaseExists(t, admin, name) {
			t.Fatalf("the killed copy's database %s was gone before the next binary started, so this row proves nothing:\n%s", name, killed.report())
		}
	}
	sweeper, sweeperTemp := startRunsChild(t, admin, s, digest, "sweeper", "sweeper", signIn)
	t.Logf("storetest runs: the killed copy ran under TMPDIR %s, and the next binary runs under TMPDIR %s", killedTemp, sweeperTemp)
	testwait.Until(t, "the next binary's sweep to end", func() (string, bool) {
		sweeper.mustRun(t, "its sweep ended")
		return "", strings.Contains(sweeper.output.String(), sweepEnded)
	})
	output := sweeper.output.String()
	for _, name := range left {
		if databaseExists(t, admin, name) {
			t.Fatalf("the killed copy's database %s is still on the server once the next binary's sweep ended:\n%s", name, sweeper.report())
		}
		if line := "storetest: swept " + name + ", of run " + run + ","; !strings.Contains(output, line) {
			t.Fatalf("the next binary's sweep wrote no line %q for the database it dropped:\n%s", line, sweeper.report())
		}
	}
	openGate(t, sweeperTemp, "exit")
	if err := sweeper.wait(t); err != nil {
		t.Fatalf("the copy %s failed: %v\n%s", sweeper.name, err, sweeper.report())
	}
	t.Logf("the next binary dropped %s, which the killed copy of run %s left", strings.Join(left, ", "), run)
}

// TestTwoBinariesRunsNeverDropEachOthers: a binary's sweep never drops a database of a binary that
// still runs, since that binary's owner connection holds its run's lock. Two copies (holders), each
// under a TMPDIR of its own, each clone Open's template and write a row in that clone, and make a
// template of their own, closed to connections, and a clone of that. The row starts the first, then
// the second, whose sweep reads the first's databases, then has the first sweep again, reading the
// second's. Every database of both must then still be on the server, no sweep may have written a
// line that dropped one, and each copy must read its row back and clone its template again. A
// sweep that drops a run without holding its lock fails here: it drops at least the other copy's
// template, which no session uses.
func TestTwoBinariesRunsNeverDropEachOthers(t *testing.T) {
	t.Parallel()
	s := rowScheme(t)
	admin := rowAdmin(t, s)
	digest := rowDigest(t)
	first, firstGates := startRunsChild(t, admin, s, digest, "first", "holder", runsResweepEnv+"=1")
	firstDatabases := holderDatabases(t, first)
	second, secondGates := startRunsChild(t, admin, s, digest, "second", "holder")
	secondDatabases := holderDatabases(t, second)
	openGate(t, firstGates, "resweep")
	testwait.Until(t, "the first copy's second sweep to end", func() (int, bool) {
		first.mustRun(t, "its second sweep ended")
		ended := strings.Count(first.output.String(), sweepEnded)
		return ended, ended == 2
	})
	for _, name := range slices.Concat(firstDatabases, secondDatabases) {
		if !databaseExists(t, admin, name) {
			t.Fatalf("a sweep dropped %s while the copy that made it ran:\n%s\n%s", name, first.report(), second.report())
		}
		for _, child := range []*rowChild{first, second} {
			if strings.Contains(child.output.String(), "storetest: swept "+name+",") {
				t.Fatalf("the copy %s's sweep wrote that it dropped %s, of a copy that runs:\n%s", child.name, name, child.report())
			}
		}
	}
	openGate(t, firstGates, "continue")
	openGate(t, secondGates, "continue")
	for _, child := range []*rowChild{first, second} {
		if err := child.wait(t); err != nil {
			t.Fatalf("the copy %s could not read its row or clone its template once the sweeps ended: %v\n%s", child.name, err, child.report())
		}
	}
	t.Logf("neither sweep dropped %s or %s", strings.Join(firstDatabases, ", "), strings.Join(secondDatabases, ", "))
}

// rowIdleTimeout is the idle_session_timeout and idle_in_transaction_session_timeout that
// TestALiveRunIsKeptWhereTheServerEndsIdleSessions sets on its login.
const rowIdleTimeout = time.Second

// TestALiveRunIsKeptWhereTheServerEndsIdleSessions: a binary's owner connection stays open however
// long it is idle, whatever idle timeouts the server sets, since it sets its own to 0 as it opens
// (claimRun), so the run's lock stays held and no sweep drops the run's databases while the binary
// runs. The row makes a login of its own, R, on which the server sets both idle timeouts to
// rowIdleTimeout, and opens as R an owner connection (claimRun), then a plain session, the probe.
// It makes two databases of the owner's run, R's (isolateSweep). The server must end the probe
// once it is idle past R's timeout; once the owner, idle since before the probe opened, has been
// idle 3 s past that timeout too, a sweep must keep both databases without a word. The row then
// closes the owner, as a binary's exit does, and a second sweep must drop both. An owner session
// that keeps the server's idle timeout ends before the probe does, and the first sweep then drops
// the run's databases.
func TestALiveRunIsKeptWhereTheServerEndsIdleSessions(t *testing.T) {
	t.Parallel()
	conn := openPostgresConn(t)
	ctx := context.Background()
	role, password := rowLogin(t, conn, "login createdb")
	for _, setting := range []string{"idle_session_timeout", "idle_in_transaction_session_timeout"} {
		if _, err := conn.Exec(ctx, "alter role "+role+" set "+setting+" = "+strconv.Itoa(int(rowIdleTimeout.Milliseconds()))); err != nil {
			t.Fatalf("set %s on the login %s: %v", setting, role, err)
		}
	}
	isolateSweep(t, role, conn)
	server := shared.server
	server.User = url.UserPassword(role, password)
	end, bounded := testdb.ConnectEnd(t)
	owner, run, err := claimRun(server, end, bounded)
	if err != nil {
		t.Fatalf("claim a run as %s: %v", role, err)
	}
	ownerOpen := true
	testcleanup.Add(t, func() {
		if ownerOpen {
			closeWithin(owner)
		}
	})
	ownerPID := int(owner.PgConn().PID())
	probe, err := pgx.Connect(ctx, testdb.WithConnectDeadline(t, databaseURL(server, "postgres")))
	if err != nil {
		t.Fatalf("open the probe as %s: %v", role, err)
	}
	testcleanup.Add(t, func() { closeWithin(probe) })
	names := []string{runDatabase(t, conn, "test", run), runDatabase(t, conn, "template", run)}
	awaitBackendEnd(t, conn, int(probe.PgConn().PID()), "the probe, a session of "+role+" idle past its timeout")
	t.Logf("storetest idle: the server ended the probe, a session of the login %s idle past its timeout of %s", role, rowIdleTimeout)
	owned := testwait.Until(t, "the owner session to be idle 3 s past the login's timeout, or to end", func() (string, bool) {
		var state string
		var idle float64
		err := conn.QueryRow(ctx, "select state, extract(epoch from clock_timestamp() - state_change)::float8 from pg_stat_activity where pid = $1", ownerPID).Scan(&state, &idle)
		if errors.Is(err, pgx.ErrNoRows) {
			return "the owner session has ended", true
		}
		if err != nil {
			t.Fatalf("read the owner session %d: %v", ownerPID, err)
		}
		return fmt.Sprintf("the owner session is %s, for %.1f s", state, idle), state == "idle" && idle > (rowIdleTimeout+3*time.Second).Seconds()
	})
	written := sweepOn(t, conn, "")
	for _, name := range names {
		if !databaseExists(t, conn, name) {
			t.Fatalf("the sweep dropped %s, of the live run %s, whose owner session the server's idle timeout must not end (%s):\n%s", name, run, owned, written)
		}
		if strings.Contains(written, name) {
			t.Fatalf("the sweep wrote of %s, of the live run %s, which it keeps without a word:\n%s", name, run, written)
		}
	}
	closeWithin(owner)
	ownerOpen = false
	awaitBackendEnd(t, conn, ownerPID, "the closed owner session")
	written = sweepOn(t, conn, "")
	for _, name := range names {
		if databaseExists(t, conn, name) {
			t.Fatalf("the sweep after the owner session ended kept %s, of run %s:\n%s", name, run, written)
		}
		if line := "storetest: swept " + name + ", of run " + run + ","; !strings.Contains(written, line) {
			t.Fatalf("the sweep wrote no line %q for a database it dropped", line)
		}
	}
}

// rowLogin makes a role of the row's own, with options (create role's, such as "login createdb")
// and a random password, grants it to conn's login, which so may act as it, drop its databases and
// read its sessions, and drops it when t ends. Where the server refuses conn's login a role (no
// CREATEROLE), the row skips outside CI and fails on GitHub Actions, whose login is a superuser
// (testdb.SkipOutsideCI).
func rowLogin(t *testing.T, conn *pgx.Conn, options string) (string, string) {
	t.Helper()
	ctx := context.Background()
	login := currentLogin(t, conn)
	role := "storetest_row_" + randomHex(t, 4)
	password := randomHex(t, 16)
	if _, err := conn.Exec(ctx, "create role "+role+" "+options+" password '"+password+"'"); err != nil {
		var pgError *pgconn.PgError
		if errors.As(err, &pgError) && pgError.Code == pgerrcode.InsufficientPrivilege {
			testdb.SkipOutsideCI(t, "the server refuses the login %s a role of the row's own (%s), so the row has no second login", login, pgError.Message)
		}
		t.Fatalf("make the login %s: %v", role, err)
	}
	testcleanup.Add(t, func() {
		if _, err := conn.Exec(context.Background(), "drop role if exists "+role); err != nil {
			t.Errorf("drop the login %s: %v", role, err)
		}
	})
	if _, err := conn.Exec(ctx, "grant "+role+" to current_user with inherit true"); err != nil {
		t.Fatalf("grant the login %s to %s: %v", role, login, err)
	}
	return role, password
}

// isolateSweep has each of conns act as role (set role), a role of the row's own (rowLogin), so the
// databases they make are role's and a sweep on one of them selects role's alone: no sweep of
// another row or binary, whose login is another, drops one of the row's databases or holds the lock
// of one of its runs while the row reads them. Call it before the row makes a database: each conn
// acts as its own login again when t ends, once the row's databases are dropped and before role
// is.
func isolateSweep(t *testing.T, role string, conns ...*pgx.Conn) {
	t.Helper()
	for _, conn := range conns {
		if _, err := conn.Exec(context.Background(), "set role "+role); err != nil {
			t.Fatalf("act as %s: %v", role, err)
		}
		testcleanup.Add(t, func() {
			if _, err := conn.Exec(context.Background(), "reset role"); err != nil {
				t.Errorf("act as this login again, not %s: %v", role, err)
			}
		})
	}
}

// holdRunLock takes run's lock (runKey) on a session of the row's own and holds it until t ends,
// as a running binary's owner connection does.
func holdRunLock(t *testing.T, run string) {
	t.Helper()
	holder := openPostgresConn(t)
	if _, err := holder.Exec(context.Background(), "select pg_advisory_lock($1)", runKey(run)); err != nil {
		t.Fatalf("take the lock of run %s: %v", run, err)
	}
}

// tryRunLock answers whether conn takes run's lock without waiting, and lets it go where it does.
func tryRunLock(t *testing.T, conn *pgx.Conn, run string) bool {
	t.Helper()
	var took bool
	if err := conn.QueryRow(context.Background(), "select pg_try_advisory_lock($1)", runKey(run)).Scan(&took); err != nil {
		t.Fatalf("try the lock of run %s: %v", run, err)
	}
	if took {
		if _, err := conn.Exec(context.Background(), "select pg_advisory_unlock($1)", runKey(run)); err != nil {
			t.Fatalf("let go of the lock of run %s: %v", run, err)
		}
	}
	return took
}

// runDatabase makes, on conn, a database of run of kind ("test" or "template"), named as
// runDatabaseName names one, and drops it when t ends, where it is still there.
func runDatabase(t *testing.T, conn *pgx.Conn, kind, run string) string {
	t.Helper()
	return namedDatabase(t, conn, "dispatch_"+kind+"_run_"+run+"_"+randomHex(t, 8))
}

// namedDatabase makes name on conn and drops it when t ends, where it is still there.
func namedDatabase(t *testing.T, conn *pgx.Conn, name string) string {
	t.Helper()
	testcleanup.Add(t, func() { dropDatabases(t, conn, name) })
	createRowDatabase(t, conn, name)
	return name
}

// sweepOn runs a sweep on conn as the run own, and answers what it wrote.
func sweepOn(t *testing.T, conn *pgx.Conn, own string) string {
	t.Helper()
	var written bytes.Buffer
	sweepOrphans(context.Background(), conn, own, &written)
	t.Logf("the sweep wrote:\n%s", &written)
	return written.String()
}

// TestASweepDropsOnlyTheDatabasesOfARunWhoseLockNoSessionHolds: a sweep drops a run's databases
// only where it takes the run's lock, which no session then holds. The row holds the lock of one
// run on a session of its own, as a running binary's owner connection does, and holds none of
// another, ended run; it makes, as a role of its own (isolateSweep), databases of each of those
// runs and of the sweep's own, and databases whose names carry the ended run but are not runName's:
// the names of a sweep that drops with force, the store package's single-segment names, and near
// misses. The sweep must drop the ended run's two databases and write a line for each, and keep
// every other database without a word.
func TestASweepDropsOnlyTheDatabasesOfARunWhoseLockNoSessionHolds(t *testing.T) {
	t.Parallel()
	conn := openPostgresConn(t)
	role, _ := rowLogin(t, conn, "nologin createdb")
	isolateSweep(t, role, conn)
	ended, held, own := randomHex(t, 8), randomHex(t, 8), randomHex(t, 8)
	holdRunLock(t, held)
	dropped := []string{runDatabase(t, conn, "test", ended), runDatabase(t, conn, "template", ended)}
	kept := map[string]string{
		runDatabase(t, conn, "test", held):                                          "whose lock a session holds",
		runDatabase(t, conn, "template", own):                                       "of the sweep's own run",
		namedDatabase(t, conn, "dispatch_test_"+ended+"_"+randomHex(t, 8)):          "in the names of a sweep that drops with force",
		namedDatabase(t, conn, "dispatch_test_"+ended):                              "in the store package's single-segment names",
		namedDatabase(t, conn, "dispatch_test_run_"+ended+"_"+randomHex(t, 8)[:15]): "with 15 hex past the run",
		namedDatabase(t, conn, "dispatch_test_run_"+ended+"_"+randomHex(t, 8)+"0"):  "with 17 hex past the run",
		namedDatabase(t, conn, "dispatch_tests_run_"+ended+"_"+randomHex(t, 8)):     "of another kind",
	}
	written := sweepOn(t, conn, own)
	for _, name := range dropped {
		if databaseExists(t, conn, name) {
			t.Fatalf("the sweep kept %s, of run %s, whose lock no session holds", name, ended)
		}
		if line := "storetest: swept " + name + ", of run " + ended + ","; !strings.Contains(written, line) {
			t.Fatalf("the sweep wrote no line %q for a database it dropped", line)
		}
	}
	for name, which := range kept {
		if !databaseExists(t, conn, name) {
			t.Fatalf("the sweep dropped %s, a database %s", name, which)
		}
		if strings.Contains(written, name) {
			t.Fatalf("the sweep wrote of %s, a database %s, which it keeps without a word", name, which)
		}
	}
}

// TestASweepHoldsTheLockOfARunThroughEachOfItsDrops: a sweep holds the lock of an ended run from its
// decision through each drop of the run, so no other sweep decides on the run beside it, and lets
// it go after. The row has a sweep drop the database of an ended run, as a role of its own
// (isolateSweep), through a relay that holds that drop's statement, and while the relay holds it,
// tries the run's lock on a session of its own. The lock must be refused; the sweep must then drop
// the database, and once it has ended, the row's session must take the lock.
func TestASweepHoldsTheLockOfARunThroughEachOfItsDrops(t *testing.T) {
	t.Parallel()
	conn := openPostgresConn(t)
	upstream, why := plainServerAddress(shared.server)
	if why != "" {
		t.Skip(why)
	}
	role, _ := rowLogin(t, conn, "nologin createdb")
	isolateSweep(t, role, conn)
	ended := randomHex(t, 8)
	name := runDatabase(t, conn, "test", ended)
	heldDrop := make(chan struct{})
	release := make(chan struct{})
	var holdOnce, releaseOnce sync.Once
	drop := "drop database " + pgx.Identifier{name}.Sanitize()
	relay := startStatementRelay(t, upstream, "the gate relay", func(statement string) bool {
		if statement == drop {
			holdOnce.Do(func() { close(heldDrop) })
			<-release
		}
		return false
	})
	testcleanup.Add(t, func() {
		releaseOnce.Do(func() { close(release) })
		relay.close()
	})
	server := shared.server
	server.Host = relay.address()
	sweeper, err := pgx.Connect(context.Background(), testdb.WithConnectDeadline(t, databaseURL(server, "postgres")))
	if err != nil {
		t.Fatalf("connect the sweep through the relay: %v", err)
	}
	testcleanup.Add(t, func() { _ = sweeper.Close(context.Background()) })
	isolateSweep(t, role, sweeper)
	done := make(chan string, 1)
	go func() {
		var written bytes.Buffer
		sweepOrphans(context.Background(), sweeper, "", &written)
		done <- written.String()
	}()
	testwait.Receive(t, "the sweep's drop of "+name+" to reach the relay", heldDrop)
	took := tryRunLock(t, conn, ended)
	releaseOnce.Do(func() { close(release) })
	written := testwait.Receive(t, "the sweep to end", done)
	t.Logf("the sweep wrote:\n%s", written)
	if took {
		t.Fatalf("a session of the row's took the lock of run %s while the sweep's drop of %s waited: the sweep did not hold the lock through its drop", ended, name)
	}
	if databaseExists(t, conn, name) {
		t.Fatalf("the sweep kept %s, of run %s, whose lock no session held:\n%s", name, ended, written)
	}
	if !tryRunLock(t, conn, ended) {
		t.Fatalf("the sweep still held the lock of run %s once it had ended", ended)
	}
}

// TestASweepDropsOnlyTheDatabasesItsLoginOwns: a sweep drops only databases its own login owns. The
// row makes two roles of its own, A and B, and grants B to A, which so may drop B's databases: a
// sweep that dropped every database of a run could, and no refusal of the server's would hide that.
// One database of an ended run is A's, made by the row acting as A (isolateSweep), and one is B's,
// made by a session signed in as B. A's sweep must drop A's and keep B's; B's sweep must then drop
// B's.
func TestASweepDropsOnlyTheDatabasesItsLoginOwns(t *testing.T) {
	t.Parallel()
	conn := openPostgresConn(t)
	ctx := context.Background()
	login, _ := rowLogin(t, conn, "nologin createdb")
	role, password := rowLogin(t, conn, "login createdb")
	if _, err := conn.Exec(ctx, "grant "+role+" to "+login+" with inherit true"); err != nil {
		t.Fatalf("grant %s to %s, so %s may drop its databases: %v", role, login, login, err)
	}
	isolateSweep(t, login, conn)
	server := shared.server
	server.User = url.UserPassword(role, password)
	other, err := pgx.Connect(ctx, testdb.WithConnectDeadline(t, databaseURL(server, "postgres")))
	if err != nil {
		t.Fatalf("sign in as %s: %v", role, err)
	}
	testcleanup.Add(t, func() { _ = other.Close(context.Background()) })
	ended := randomHex(t, 8)
	own := runDatabase(t, conn, "test", ended)
	theirs := "dispatch_test_run_" + ended + "_" + randomHex(t, 8)
	testcleanup.Add(t, func() { dropDatabases(t, conn, theirs) })
	createRowDatabase(t, other, theirs)
	written := sweepOn(t, conn, "")
	if databaseExists(t, conn, own) {
		t.Fatalf("%s's sweep kept %s, its own database of the ended run %s:\n%s", login, own, ended, written)
	}
	if !databaseExists(t, conn, theirs) {
		t.Fatalf("%s's sweep dropped %s, a database its login does not own, but %s:\n%s", login, theirs, role, written)
	}
	written = sweepOn(t, other, "")
	if databaseExists(t, conn, theirs) {
		t.Fatalf("%s's sweep kept %s, its own database of the ended run %s:\n%s", role, theirs, ended, written)
	}
}

// TestASweepKeepsADatabaseASessionStillUses: a sweep drops a database plainly, never with force, so
// a database that a session still uses stays, though no session holds its run's lock, and a later
// sweep drops it once that session is gone: a process that a killed binary started and that still
// uses one of its databases keeps that database. The row keeps a session on the database of an
// ended run, made as a role of its own (isolateSweep), and sweeps: the database must stay, with a
// line that says why. It ends the session and sweeps again: the database must go.
func TestASweepKeepsADatabaseASessionStillUses(t *testing.T) {
	t.Parallel()
	conn := openPostgresConn(t)
	role, _ := rowLogin(t, conn, "nologin createdb")
	isolateSweep(t, role, conn)
	ended := randomHex(t, 8)
	name := runDatabase(t, conn, "test", ended)
	session, err := pgx.Connect(context.Background(), testdb.WithConnectDeadline(t, databaseURL(shared.server, name)))
	if err != nil {
		t.Fatalf("open a session on %s: %v", name, err)
	}
	pid := int(session.PgConn().PID())
	written := sweepOn(t, conn, "")
	if !databaseExists(t, conn, name) {
		t.Fatalf("the sweep dropped %s, which a session still used:\n%s", name, written)
	}
	if line := "storetest: kept " + name + ", of run " + ended + ", whose lock no session holds, since a session still uses it"; !strings.Contains(written, line) {
		t.Fatalf("the sweep did not write %q", line)
	}
	_ = session.Close(context.Background())
	awaitBackendEnd(t, conn, pid, "the session on "+name)
	written = sweepOn(t, conn, "")
	if databaseExists(t, conn, name) {
		t.Fatalf("the later sweep kept %s, which no session uses any longer:\n%s", name, written)
	}
}

// sweepEndChildEnv selects TestASweepsEndChild in a copy of this test binary and names how the
// second sweep it starts ends: "failed", on a server that refuses its connection, before the test
// returns, or "running", on a server that takes its connection and never answers, still running
// when the copy's teardown ends.
const sweepEndChildEnv = "STORETEST_SWEEP_END_CHILD"

// TestASweepsEndChild is the copies' test of TestASweepThatFailsOrIsStillRunningLeavesTheTestsExitCode.
// It runs only in a copy that row starts.
func TestASweepsEndChild(t *testing.T) {
	how := os.Getenv(sweepEndChildEnv)
	if how == "" {
		t.Skip(sweepEndChildEnv + " is not set: this test is the copies' of TestASweepThatFailsOrIsStillRunningLeavesTheTestsExitCode")
	}
	Open(t)
	awaitSweepsEnded(t)
	server := shared.server
	switch how {
	case "failed":
		server.Host = testport.Refused(t)
	case "running":
		listener, err := testport.ListenLoopback()
		if err != nil {
			t.Fatalf("listen for the sweep that never ends: %v", err)
		}
		// Neither the listener nor a connection it takes is closed: the sweep must still wait on
		// its connection's answer when the copy's teardown ends, and the process's exit ends both.
		go func() {
			var taken []net.Conn
			for {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				taken = append(taken, conn)
			}
		}()
		server.Host = listener.Addr().String()
	default:
		t.Fatalf("%s=%q names no way a sweep ends", sweepEndChildEnv, how)
	}
	end, bounded := testdb.ConnectEnd(t)
	startSweep(server, shared.run, end, bounded)
	if how == "failed" {
		awaitSweepsEnded(t)
	}
}

// TestASweepThatFailsOrIsStillRunningLeavesTheTestsExitCode: the databases a sweep drops are other
// binaries', so how it ends changes no binary's exit code, whether it ends before the tests return
// or after. A copy whose test passes starts a second sweep, on a server that refuses its
// connection, which fails before the test returns, or on one that takes the connection and never
// answers, which is still running when the copy's teardown ends. The copy must exit 0 either way,
// with the line that names the failure, or the line that says its sweep had not ended.
func TestASweepThatFailsOrIsStillRunningLeavesTheTestsExitCode(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ how, line string }{
		{"failed", "storetest: could not sweep the databases that ended runs left: open the sweep connection: "},
		{"running", "storetest: this binary's sweep of the databases that ended runs left had not ended when its teardown did"},
	} {
		t.Run(row.how, func(t *testing.T) {
			t.Parallel()
			s := rowScheme(t)
			admin := rowAdmin(t, s)
			child := startRowChild(t, admin, row.how, rowSet(s, rowDigest(t), ""), []string{"-test.run=^TestASweepsEndChild$", "-test.v"},
				sweepEndChildEnv+"="+row.how)
			err := child.wait(t)
			output := child.output.String()
			if !strings.Contains(output, "--- PASS: TestASweepsEndChild (") {
				t.Fatalf("the copy's test did not pass:\n%s", child.report())
			}
			if err != nil {
				t.Fatalf("the copy exited %v though its test passed: its sweep changed its exit code:\n%s", err, child.report())
			}
			if !strings.Contains(output, row.line) {
				t.Fatalf("the copy wrote no line %q:\n%s", row.line, child.report())
			}
		})
	}
}
