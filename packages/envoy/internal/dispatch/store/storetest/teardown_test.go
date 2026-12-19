//go:build linux

package storetest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The rows of this file read the sweep of the databases that ended runs left (sweepOrphans). A
// row that starts copies of this test binary gives them a TMPDIR of the row's own (runsTemp), so
// their run records are there and only the row's copies read them: a binary beside the row, under
// another TMPDIR, keeps each of the copies' databases, whose binary it cannot tell has ended. A
// row that sweeps in this process makes its records in a directory of its own in the same way.

// runsChildEnv selects TestARunsDatabasesChild in a copy of this test binary and names its part:
// "holder", "sweeper", "starter" or "user".
const runsChildEnv = "STORETEST_RUNS_CHILD"

// runsGatesEnv names the directory of the gate files a runs copy waits for.
const runsGatesEnv = "STORETEST_RUNS_GATES"

// runsResweepEnv, where set, has a holder sweep again once its resweep gate exists.
const runsResweepEnv = "STORETEST_RUNS_RESWEEP"

// runsUserURLEnv and runsUserMarkEnv name, to the process a starter starts (the user), the URL of
// the starter's clone and the row the starter wrote in it.
const (
	runsUserURLEnv  = "STORETEST_RUNS_USER_URL"
	runsUserMarkEnv = "STORETEST_RUNS_USER_MARK"
)

// runsStarted is the line in which a starter names its user's pid and the clone the user reads.
var runsStarted = regexp.MustCompile(`storetest runs: the starter started its user, pid (\d+), on (\S+)`)

// runsUserRead is the line a user writes once it has read the starter's row.
const runsUserRead = "storetest runs: the user read the starter's row"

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
// sweep runs, and waits for its exit gate once that sweep has ended. A starter opens a store,
// writes a row in it and starts a user, a process of this test binary that opens no store of its
// own and holds no session on the starter's clone, then waits to be killed. A user waits for its
// use gate, then reads the starter's row on a connection of its own. It runs only in a process
// that one of those rows starts.
func TestARunsDatabasesChild(t *testing.T) {
	part := os.Getenv(runsChildEnv)
	if part == "" {
		t.Skip(runsChildEnv + " is not set: this test is the copies' of the rows that start binaries whose databases a sweep reads")
	}
	gates := os.Getenv(runsGatesEnv)
	ctx := context.Background()
	if part == "user" {
		awaitGateFile(t, "the user's use", filepath.Join(gates, "use"))
		conn, err := pgx.Connect(ctx, os.Getenv(runsUserURLEnv))
		if err != nil {
			t.Fatalf("connect to the starter's clone: %v", err)
		}
		defer conn.Close(ctx)
		var read string
		if err := conn.QueryRow(ctx, "select mark from storetest_runs_mark").Scan(&read); err != nil || read != os.Getenv(runsUserMarkEnv) {
			t.Fatalf("read the starter's row: %q, %v; want %q", read, err, os.Getenv(runsUserMarkEnv))
		}
		t.Log(runsUserRead)
		return
	}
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
	if part == "starter" {
		log, err := os.Create(filepath.Join(gates, "user.log"))
		if err != nil {
			t.Fatalf("make the user's log: %v", err)
		}
		user := exec.Command(os.Args[0], "-test.run=^TestARunsDatabasesChild$", "-test.v", "-test.timeout="+rowChildTimeout.String())
		user.Env = append(os.Environ(), runsChildEnv+"=user", runsUserURLEnv+"="+databaseURL(shared.server, clone), runsUserMarkEnv+"="+mark)
		user.Stdout, user.Stderr = log, log
		if err := user.Start(); err != nil {
			t.Fatalf("start the user: %v", err)
		}
		_ = log.Close()
		t.Logf("storetest runs: the starter started its user, pid %d, on %s", user.Process.Pid, clone)
		awaitGateFile(t, "the starter's exit, which the row never opens,", filepath.Join(gates, "exit"))
		return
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
	// The row ended every session of this copy, and a pool can hand out a connection whose session
	// the server ended, so the holder reads on connections of its own, as a process that
	// reconnects does.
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

// runsTemp is a directory of the row's own on a local filesystem, where a run record's lock is the
// kernel's alone (untrustedRecords): the test's temporary directory, or one under /tmp where that
// is not on one, as in a pod whose TMPDIR is on 9p. A row skips outside CI where neither is.
func runsTemp(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if onLocalFilesystem(dir) {
		return dir
	}
	made, err := os.MkdirTemp("/tmp", "storetest-runs-row-")
	if err != nil {
		t.Fatalf("make a directory of the row's own under /tmp: %v", err)
	}
	testcleanup.Add(t, func() { _ = os.RemoveAll(made) })
	if !onLocalFilesystem(made) {
		testdb.SkipOutsideCI(t, "neither %s nor %s is on a local filesystem, where a run record's lock is the kernel's alone", dir, made)
	}
	return made
}

func onLocalFilesystem(dir string) bool {
	var stat unix.Statfs_t
	return unix.Statfs(dir, &stat) == nil && localFilesystems[int64(stat.Type)]
}

// recordsIn is the run records' directory of a binary whose TMPDIR is temp (runRecords), made.
func recordsIn(t *testing.T, temp string) string {
	t.Helper()
	dir := filepath.Join(temp, "storetest-runs-"+strconv.Itoa(os.Geteuid()))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("make the run records' directory %s: %v", dir, err)
	}
	return dir
}

// startRunsChild starts a copy that runs TestARunsDatabasesChild as part, under the TMPDIR temp,
// with the gates of a directory of its own under temp, and with env added.
func startRunsChild(t *testing.T, admin *pgx.Conn, s scheme, digest, temp, name, part string, env ...string) (*rowChild, string) {
	t.Helper()
	gates := filepath.Join(temp, "gates-"+name)
	if err := os.Mkdir(gates, 0o700); err != nil {
		t.Fatalf("make the gates of the copy %s: %v", name, err)
	}
	child := startRowChild(t, admin, name, rowSet(s, digest, ""), []string{"-test.run=^TestARunsDatabasesChild$", "-test.v"},
		append([]string{runsChildEnv + "=" + part, runsGatesEnv + "=" + gates, "TMPDIR=" + temp}, env...)...)
	return child, gates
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

// endSessions ends every backend of the copy child, its admin, template and sweep connections and
// each connection to one of databases, as a server that restarts or an idle_session_timeout ends a
// running binary's sessions, and waits until Postgres lists none of them.
func endSessions(t *testing.T, admin *pgx.Conn, child *rowChild, databases []string) {
	t.Helper()
	pid := child.cmd.Process.Pid
	applications := []string{"storetest admin " + strconv.Itoa(pid), templateApplicationName(pid), sweepApplicationName(pid)}
	const theirs = `pid <> pg_backend_pid() and (application_name = any($1) or datname = any($2))`
	if _, err := admin.Exec(context.Background(), "select pg_terminate_backend(pid) from pg_stat_activity where "+theirs, applications, databases); err != nil {
		t.Fatalf("end the sessions of the copy %s: %v", child.name, err)
	}
	testwait.Until(t, "the sessions of the copy "+child.name+" to end", func() (int, bool) {
		var left int
		if err := admin.QueryRow(context.Background(), "select count(*) from pg_stat_activity where "+theirs, applications, databases).Scan(&left); err != nil {
			t.Fatalf("count the sessions of the copy %s: %v", child.name, err)
		}
		return left, left == 0
	})
}

// TestABinaryKilledMidRunLeavesDatabasesTheNextBinaryDrops: a binary killed while it runs leaves
// its databases on the server, and the next binary's sweep drops them once nothing holds the
// killed binary's run record. A copy (the holder) clones Open's template, makes a template of its
// own and clones that, and is killed. Its three databases must still be on the server then, since
// no binary but the row's copies reads the row's records. A second copy's sweep must drop each of
// them, write a line naming it, and remove the killed copy's record. A sweep that keeps the
// databases of every run fails here, as main's binaries, which sweep none, would.
func TestABinaryKilledMidRunLeavesDatabasesTheNextBinaryDrops(t *testing.T) {
	t.Parallel()
	s := rowScheme(t)
	admin := rowAdmin(t, s)
	digest := rowDigest(t)
	temp := runsTemp(t)
	killed, _ := startRunsChild(t, admin, s, digest, temp, "killed", "holder")
	left := holderDatabases(t, killed)
	run := runOf(t, left[0])
	if err := killed.cmd.Process.Kill(); err != nil {
		t.Fatalf("kill the copy %s: %v", killed.name, err)
	}
	testwait.Receive(t, "the killed copy to exit", killed.exited)
	for _, name := range left {
		if !databaseExists(t, admin, name) {
			t.Fatalf("the killed copy's database %s was gone before the next binary started, so this row proves nothing:\n%s", name, killed.report())
		}
	}
	sweeper, gates := startRunsChild(t, admin, s, digest, temp, "sweeper", "sweeper")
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
	if record := filepath.Join(recordsIn(t, temp), run); fileExists(t, record) {
		t.Fatalf("the killed copy's record %s is still there once no database of its run is left", record)
	}
	openGate(t, gates, "exit")
	if err := sweeper.wait(t); err != nil {
		t.Fatalf("the copy %s failed: %v\n%s", sweeper.name, err, sweeper.report())
	}
	t.Logf("the next binary dropped %s, which the killed copy of run %s left", strings.Join(left, ", "), run)
}

// TestTwoBinariesRunsNeverDropEachOthers: a binary's sweep never drops a database of a binary that
// still runs, even once the server has ended every session of that binary, since a run is kept
// while a process holds its record, whatever Postgres says. Two copies (holders) each clone Open's
// template and write a row in that clone, and make a template of their own, closed to connections,
// and a clone of that. The row ends every session of the first, then starts the second, whose
// sweep reads the first's databases; it ends every session of the second, then has the first sweep
// again, reading the second's. Every database of both must then still be on the server, no sweep
// may have written a line that dropped one, and each copy must read its row back and clone its
// template again. A sweep that took a lost session for a binary's end fails here.
func TestTwoBinariesRunsNeverDropEachOthers(t *testing.T) {
	t.Parallel()
	s := rowScheme(t)
	admin := rowAdmin(t, s)
	digest := rowDigest(t)
	temp := runsTemp(t)
	first, firstGates := startRunsChild(t, admin, s, digest, temp, "first", "holder", runsResweepEnv+"=1")
	firstDatabases := holderDatabases(t, first)
	endSessions(t, admin, first, firstDatabases)
	second, secondGates := startRunsChild(t, admin, s, digest, temp, "second", "holder")
	secondDatabases := holderDatabases(t, second)
	endSessions(t, admin, second, secondDatabases)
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

// TestAProcessABinaryStartedKeepsItsRunAfterTheBinaryEnds: a binary's run record stays locked
// while a process the binary started still runs, since that process holds the record's
// descriptor, so a database it may use outlives the binary until it ends too, and is then dropped.
// A copy (the starter) writes a row in its clone and starts a process (the user) that holds no
// session on the clone and waits; the row kills the starter. A second copy's sweep must keep the
// clone. The row then lets the user read its row, which must still be there, and waits until the
// user has ended. A third copy's sweep must then drop the clone. A sweep that took the starter's
// death for its run's end fails at the second copy; one that keeps every run fails at the third.
func TestAProcessABinaryStartedKeepsItsRunAfterTheBinaryEnds(t *testing.T) {
	t.Parallel()
	s := rowScheme(t)
	admin := rowAdmin(t, s)
	digest := rowDigest(t)
	temp := runsTemp(t)
	starter, gates := startRunsChild(t, admin, s, digest, temp, "starter", "starter")
	started := testwait.Until(t, "the starter to start its user", func() ([]string, bool) {
		starter.mustRun(t, "it started its user")
		match := runsStarted.FindStringSubmatch(starter.output.String())
		return match, match != nil
	})
	user, err := strconv.Atoi(started[1])
	if err != nil {
		t.Fatalf("read the user's pid %q: %v", started[1], err)
	}
	clone := started[2]
	userEnded := false
	testcleanup.Add(t, func() {
		if !userEnded {
			_ = unix.Kill(user, unix.SIGKILL)
		}
	})
	record := filepath.Join(recordsIn(t, temp), runOf(t, clone))
	userLog := func() string {
		written, _ := os.ReadFile(filepath.Join(gates, "user.log"))
		return string(written)
	}
	if err := starter.cmd.Process.Kill(); err != nil {
		t.Fatalf("kill the starter: %v", err)
	}
	testwait.Receive(t, "the killed starter to exit", starter.exited)
	if err := unix.Kill(user, 0); err != nil {
		t.Fatalf("the starter's user %d ended with the starter (%v), so this row proves nothing:\n%s", user, err, userLog())
	}
	keeper, keeperGates := startRunsChild(t, admin, s, digest, temp, "keeper", "sweeper")
	testwait.Until(t, "the sweep of the binary after the starter to end", func() (string, bool) {
		keeper.mustRun(t, "its sweep ended")
		return "", strings.Contains(keeper.output.String(), sweepEnded)
	})
	if !databaseExists(t, admin, clone) || strings.Contains(keeper.output.String(), "storetest: swept "+clone+",") {
		t.Fatalf("a sweep dropped %s, the clone of the killed starter, while the starter's user, which may use it, ran:\n%s", clone, keeper.report())
	}
	openGate(t, keeperGates, "exit")
	if err := keeper.wait(t); err != nil {
		t.Fatalf("the copy %s failed: %v\n%s", keeper.name, err, keeper.report())
	}
	openGate(t, gates, "use")
	testwait.Until(t, "the user to read the starter's row and end", func() (string, bool) {
		if !strings.Contains(userLog(), runsUserRead) {
			return "the user has not read the starter's row", false
		}
		fd, err := unix.Open(record, unix.O_RDONLY|unix.O_CLOEXEC, 0)
		if err != nil {
			t.Fatalf("open the starter's record %s: %v", record, err)
		}
		defer unix.Close(fd)
		held := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
		return fmt.Sprintf("lock of the starter's record: %v", held), held == nil
	})
	userEnded = true
	reclaimer, reclaimerGates := startRunsChild(t, admin, s, digest, temp, "reclaimer", "sweeper")
	testwait.Until(t, "the sweep of the binary after the user to end", func() (string, bool) {
		reclaimer.mustRun(t, "its sweep ended")
		return "", strings.Contains(reclaimer.output.String(), sweepEnded)
	})
	if databaseExists(t, admin, clone) || !strings.Contains(reclaimer.output.String(), "storetest: swept "+clone+",") {
		t.Fatalf("the sweep after the starter and its user ended kept %s:\n%s", clone, reclaimer.report())
	}
	openGate(t, reclaimerGates, "exit")
	if err := reclaimer.wait(t); err != nil {
		t.Fatalf("the copy %s failed: %v\n%s", reclaimer.name, err, reclaimer.report())
	}
	t.Logf("the killed starter's clone %s stayed while its user ran and was dropped once the user ended:\n%s", clone, userLog())
}

// fileExists reports whether path names a file, failing t where it cannot tell.
func fileExists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Lstat(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("look for %s: %v", path, err)
	}
	return err == nil
}

// sweepRecords is a run records' directory of the row's own (runsTemp, recordsIn) and the
// running kernel's boot id, which a record the row makes carries.
func sweepRecords(t *testing.T) (string, string) {
	t.Helper()
	boot, err := bootID()
	if err != nil {
		t.Fatalf("%v", err)
	}
	return recordsIn(t, runsTemp(t)), boot
}

// endedRecord makes run's record in dir, carrying boot, and lets its lock go, as a binary that
// ended does.
func endedRecord(t *testing.T, dir, run, boot string) {
	t.Helper()
	fd, _, err := makeRunRecord(dir, run, boot)
	if err != nil {
		t.Fatalf("make the record of run %s: %v", run, err)
	}
	_ = unix.Close(fd)
}

// heldRecord makes run's record in dir and holds its lock until t ends, as a running binary does.
func heldRecord(t *testing.T, dir, run, boot string) {
	t.Helper()
	fd, _, err := makeRunRecord(dir, run, boot)
	if err != nil {
		t.Fatalf("make the record of run %s: %v", run, err)
	}
	testcleanup.Add(t, func() { _ = unix.Close(fd) })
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

// sweepOn runs a sweep of the records in dir on conn as the run own, and answers what it wrote.
func sweepOn(t *testing.T, conn *pgx.Conn, dir, own string) string {
	t.Helper()
	var written bytes.Buffer
	sweepOrphans(context.Background(), conn, dir, own, &written)
	t.Logf("the sweep wrote:\n%s", &written)
	return written.String()
}

// TestASweepDropsOnlyTheDatabasesOfARunWhoseProcessesAllEnded: a sweep drops a run's databases
// only where it can take the run's record, which shows that every process that held it has ended.
// The row makes, in a directory of its own, the records of a run that ended, of a run whose record
// it holds, of a run made on another kernel and of one in no record's form, and no record for a run
// it names; and on the server, databases of each of those runs and of the sweep's own, and
// databases whose names carry the ended run but are not runName's: the names of a sweep that took
// a free Postgres lock for a binary's end, the store package's single-segment names, and near
// misses. The sweep must drop the ended run's two databases, write a line for each and remove the
// record, and keep every other database, writing why for the runs it cannot tell have ended.
func TestASweepDropsOnlyTheDatabasesOfARunWhoseProcessesAllEnded(t *testing.T) {
	t.Parallel()
	conn := openPostgresConn(t)
	dir, boot := sweepRecords(t)
	ended, held, unrecorded, otherKernel, unreadable, own := randomHex(t, 8), randomHex(t, 8), randomHex(t, 8), randomHex(t, 8), randomHex(t, 8), randomHex(t, 8)
	endedRecord(t, dir, ended, boot)
	heldRecord(t, dir, held, boot)
	endedRecord(t, dir, otherKernel, "a boot id of another kernel")
	if err := os.WriteFile(filepath.Join(dir, unreadable), []byte("not a run record\n"), 0o600); err != nil {
		t.Fatalf("write a file in no record's form: %v", err)
	}
	dropped := []string{runDatabase(t, conn, "test", ended), runDatabase(t, conn, "template", ended)}
	kept := map[string]string{
		runDatabase(t, conn, "test", held):                                          "whose record a process holds",
		runDatabase(t, conn, "template", own):                                       "of the sweep's own run",
		namedDatabase(t, conn, "dispatch_test_"+ended+"_"+randomHex(t, 8)):          "in the names of a sweep that read a Postgres lock",
		namedDatabase(t, conn, "dispatch_test_"+ended):                              "in the store package's single-segment names",
		namedDatabase(t, conn, "dispatch_test_run_"+ended+"_"+randomHex(t, 8)[:15]): "with 15 hex past the run",
		namedDatabase(t, conn, "dispatch_test_run_"+ended+"_"+randomHex(t, 8)+"0"):  "with 17 hex past the run",
		namedDatabase(t, conn, "dispatch_tests_run_"+ended+"_"+randomHex(t, 8)):     "of another kind",
	}
	why := map[string]string{
		runDatabase(t, conn, "test", unrecorded):  "no record of it is in " + dir,
		runDatabase(t, conn, "test", otherKernel): "was made on the kernel of boot a boot id of another kernel",
		runDatabase(t, conn, "test", unreadable):  "is no record of the form",
	}
	written := sweepOn(t, conn, dir, own)
	for _, name := range dropped {
		if databaseExists(t, conn, name) {
			t.Fatalf("the sweep kept %s, of run %s, whose record no process holds", name, ended)
		}
		if line := "storetest: swept " + name + ", of run " + ended + ","; !strings.Contains(written, line) {
			t.Fatalf("the sweep wrote no line %q for a database it dropped", line)
		}
	}
	if fileExists(t, filepath.Join(dir, ended)) {
		t.Fatalf("the record of run %s is still there once no database of its run is left", ended)
	}
	for name, which := range kept {
		if !databaseExists(t, conn, name) {
			t.Fatalf("the sweep dropped %s, a database %s", name, which)
		}
		if strings.Contains(written, name) {
			t.Fatalf("the sweep wrote of %s, a database %s, which it keeps without a word", name, which)
		}
	}
	for name, reason := range why {
		if !databaseExists(t, conn, name) {
			t.Fatalf("the sweep dropped %s, whose run it cannot tell has ended (%s)", name, reason)
		}
		prefix := "storetest: kept " + name + ", of run " + runOf(t, name) + ", whose binary this sweep cannot tell has ended: "
		if line := lineWith(written, prefix); !strings.Contains(line, reason) {
			t.Fatalf("the sweep wrote %q for %s; want a line %q that says %q", line, name, prefix, reason)
		}
	}
	if !fileExists(t, filepath.Join(dir, held)) {
		t.Fatalf("the sweep removed the record of run %s, which a process holds", held)
	}
}

// lineWith is the first line of written that begins with prefix, or "".
func lineWith(written, prefix string) string {
	for line := range strings.Lines(written) {
		if strings.HasPrefix(line, prefix) {
			return line
		}
	}
	return ""
}

// TestASweepHoldsTheRecordOfARunThroughEachOfItsDrops: a sweep keeps the record of an ended run
// locked from its decision through each drop of the run, so no other sweep decides on the run
// beside it. The row has a sweep drop the database of an ended run through a relay that holds that
// drop's statement, and while the relay holds it, tries to lock the run's record on a descriptor
// of its own. The lock must be refused; the sweep must then drop the database and remove the
// record.
func TestASweepHoldsTheRecordOfARunThroughEachOfItsDrops(t *testing.T) {
	t.Parallel()
	conn := openPostgresConn(t)
	upstream, why := plainServerAddress(shared.server)
	if why != "" {
		t.Skip(why)
	}
	dir, boot := sweepRecords(t)
	ended := randomHex(t, 8)
	endedRecord(t, dir, ended, boot)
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
	done := make(chan string, 1)
	go func() {
		var written bytes.Buffer
		sweepOrphans(context.Background(), sweeper, dir, "", &written)
		done <- written.String()
	}()
	testwait.Receive(t, "the sweep's drop of "+name+" to reach the relay", heldDrop)
	other, err := unix.Open(filepath.Join(dir, ended), unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatalf("open the record of run %s while the sweep drops its database: %v", ended, err)
	}
	took := unix.Flock(other, unix.LOCK_EX|unix.LOCK_NB)
	_ = unix.Close(other)
	releaseOnce.Do(func() { close(release) })
	written := testwait.Receive(t, "the sweep to end", done)
	t.Logf("the sweep wrote:\n%s", written)
	if took == nil {
		t.Fatalf("a descriptor of the row's took the record of run %s while the sweep's drop of %s waited: the sweep did not hold the record through its drop", ended, name)
	}
	if !errors.Is(took, unix.EWOULDBLOCK) {
		t.Fatalf("lock the record of run %s: %v", ended, took)
	}
	if databaseExists(t, conn, name) {
		t.Fatalf("the sweep kept %s, of run %s, whose record no process held:\n%s", name, ended, written)
	}
	if fileExists(t, filepath.Join(dir, ended)) {
		t.Fatalf("the record of run %s is still there once no database of its run is left", ended)
	}
}

// TestASweepDropsOnlyTheDatabasesItsLoginOwns: a sweep drops only databases its own login owns. The
// row makes a login of its own, B, and grants it to the row's login, A, which so may drop B's
// databases: a sweep that dropped every database of a run could, and no refusal of the server's
// would hide that. One database of an ended run is A's and one is B's. A's sweep must drop A's
// and keep B's, and keep the record, since a database of the run is left; B's sweep must then drop
// B's and remove the record. Where the server refuses A a role (no CREATEROLE), the row skips
// outside CI and fails on GitHub Actions, whose login is a superuser (testdb.SkipOutsideCI).
func TestASweepDropsOnlyTheDatabasesItsLoginOwns(t *testing.T) {
	t.Parallel()
	conn := openPostgresConn(t)
	ctx := context.Background()
	login := currentLogin(t, conn)
	role := "storetest_row_" + randomHex(t, 4)
	password := randomHex(t, 16)
	if _, err := conn.Exec(ctx, "create role "+role+" login createdb password '"+password+"'"); err != nil {
		var pgError *pgconn.PgError
		if errors.As(err, &pgError) && pgError.Code == "42501" {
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
		t.Fatalf("grant the login %s to %s, so %s may drop its databases: %v", role, login, login, err)
	}
	server := shared.server
	server.User = url.UserPassword(role, password)
	other, err := pgx.Connect(ctx, testdb.WithConnectDeadline(t, databaseURL(server, "postgres")))
	if err != nil {
		t.Fatalf("sign in as %s: %v", role, err)
	}
	testcleanup.Add(t, func() { _ = other.Close(context.Background()) })
	dir, boot := sweepRecords(t)
	ended := randomHex(t, 8)
	endedRecord(t, dir, ended, boot)
	own := runDatabase(t, conn, "test", ended)
	theirs := "dispatch_test_run_" + ended + "_" + randomHex(t, 8)
	testcleanup.Add(t, func() { dropDatabases(t, conn, theirs) })
	createRowDatabase(t, other, theirs)
	written := sweepOn(t, conn, dir, "")
	if databaseExists(t, conn, own) {
		t.Fatalf("%s's sweep kept %s, its own database of the ended run %s:\n%s", login, own, ended, written)
	}
	if !databaseExists(t, conn, theirs) {
		t.Fatalf("%s's sweep dropped %s, a database its login does not own, but %s:\n%s", login, theirs, role, written)
	}
	if !fileExists(t, filepath.Join(dir, ended)) {
		t.Fatalf("%s's sweep removed the record of run %s, though %s's database %s of that run is left", login, ended, role, theirs)
	}
	written = sweepOn(t, other, dir, "")
	if databaseExists(t, conn, theirs) {
		t.Fatalf("%s's sweep kept %s, its own database of the ended run %s:\n%s", role, theirs, ended, written)
	}
	if fileExists(t, filepath.Join(dir, ended)) {
		t.Fatalf("the record of run %s is still there once no database of its run is left", ended)
	}
}

// TestASweepKeepsADatabaseASessionStillUses: a sweep drops a database plainly, never with force, so
// a database that a session still uses stays, though its run ended, and a later sweep drops it
// once that session is gone. The row keeps a session on the database of an ended run and sweeps:
// the database and the record must stay, with a line that says why. It ends the session and sweeps
// again: the database must go and the record with it.
func TestASweepKeepsADatabaseASessionStillUses(t *testing.T) {
	t.Parallel()
	conn := openPostgresConn(t)
	dir, boot := sweepRecords(t)
	ended := randomHex(t, 8)
	endedRecord(t, dir, ended, boot)
	name := runDatabase(t, conn, "test", ended)
	session, err := pgx.Connect(context.Background(), testdb.WithConnectDeadline(t, databaseURL(shared.server, name)))
	if err != nil {
		t.Fatalf("open a session on %s: %v", name, err)
	}
	pid := int(session.PgConn().PID())
	written := sweepOn(t, conn, dir, "")
	if !databaseExists(t, conn, name) {
		t.Fatalf("the sweep dropped %s, which a session still used:\n%s", name, written)
	}
	if line := "storetest: kept " + name + ", of run " + ended + ", whose record no process holds, since a session still uses it"; !strings.Contains(written, line) {
		t.Fatalf("the sweep did not write %q", line)
	}
	if !fileExists(t, filepath.Join(dir, ended)) {
		t.Fatalf("the sweep removed the record of run %s, though its database %s is left", ended, name)
	}
	_ = session.Close(context.Background())
	awaitBackendEnd(t, conn, pid, "the session on "+name)
	written = sweepOn(t, conn, dir, "")
	if databaseExists(t, conn, name) {
		t.Fatalf("the later sweep kept %s, which no session uses any longer:\n%s", name, written)
	}
	if fileExists(t, filepath.Join(dir, ended)) {
		t.Fatalf("the record of run %s is still there once no database of its run is left", ended)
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
				sweepEndChildEnv+"="+row.how, "TMPDIR="+runsTemp(t))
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
