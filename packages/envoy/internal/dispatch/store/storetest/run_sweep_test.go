package storetest

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"math"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestRunKeyAndNameContract checks runKey's 64-bit bit-preserving conversion (including high-bit
// runs), runName's exact private-database matching (excluding shared Open templates and
// single-segment store test databases), and reportFailures' reporting of completed drop and sweep
// errors. It needs no database.
func TestRunKeyAndNameContract(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		run  string
		want int64
	}{
		{"0000000000000000", 0},
		{"0000000000000001", 1},
		{"7fffffffffffffff", math.MaxInt64},
		{"8000000000000000", math.MinInt64},
		{"ffffffffffffffff", -1},
		{"fedcba9876543210", -81985529216486896},
	} {
		if got := runKey(row.run); got != row.want {
			t.Errorf("runKey(%q) = %d; want %d", row.run, got, row.want)
		}
	}

	for _, name := range []struct {
		database string
		wantRun  string
	}{
		{"dispatch_test_0123456789abcdef_fedcba9876543210", "0123456789abcdef"},
		{"dispatch_template_8000000000000000_0000000000000001", "8000000000000000"},
	} {
		match := runName.FindStringSubmatch(name.database)
		if match == nil || match[1] != name.wantRun {
			t.Errorf("runName.FindStringSubmatch(%q) = %v; want run %q", name.database, match, name.wantRun)
		}
	}

	for _, rejected := range []string{
		"dispatch_test_0123456789abcdef",
		"dispatch_template_0123456789abcdef",
		"dispatch_shared_v1_0123456789abcdef_0123456789ab",
		"dispatch_shared_v1_build_0123456789ab_0123456789abcdef",
		"dispatch_test_0123456789ABCDEF_0123456789abcdef",
		"dispatch_test_0123456789abcde_0123456789abcdef",
		"dispatch_test_0123456789abcdef_0123456789abcdef_extra",
		"broker_test_0123456789abcdef_0123456789abcdef",
		"postgres",
	} {
		if runName.MatchString(rejected) {
			t.Errorf("runName matched %q; want rejection of nonmatching name", rejected)
		}
	}

	var out bytes.Buffer
	if code := reportFailures(&out, 0, []string{"drop isolated database a: boom"}, []string{"sweep the databases gone binaries left: fail"}); code != 1 {
		t.Errorf("reportFailures(0, ...) = %d; want 1", code)
	}
	for _, want := range []string{
		"storetest: drop isolated database a: boom\n",
		"storetest: sweep the databases gone binaries left: fail\n",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("reportFailures output missing %q:\n%s", want, out.String())
		}
	}
	out.Reset()
	if code := reportFailures(&out, 2, nil, []string{"sweep fail"}); code != 2 {
		t.Errorf("reportFailures(2, nil, sweep) = %d; want preserved exit code 2", code)
	}
	out.Reset()
	if code := reportFailures(&out, 0, nil, nil); code != 0 || out.Len() != 0 {
		t.Errorf("reportFailures(0, nil, nil) = (%d, %q); want (0, \"\")", code, out.String())
	}
}

// TestClaimRunRespectsConnectEnd verifies that owner startup honors the opener's connect-end
// policy instead of hanging unbounded on an unresponsive server.
func TestClaimRunRespectsConnectEnd(t *testing.T) {
	t.Parallel()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen on loopback: %v", err)
	}
	var mu sync.Mutex
	var accepted []net.Conn
	testcleanup.Add(t, func() {
		_ = listener.Close()
		mu.Lock()
		for _, conn := range accepted {
			_ = conn.Close()
		}
		mu.Unlock()
	})
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			accepted = append(accepted, conn)
			mu.Unlock()
		}
	}()

	silent, err := url.Parse("postgres://legion_test@" + listener.Addr().String() + "/postgres?sslmode=disable")
	if err != nil {
		t.Fatalf("parse silent listener URL: %v", err)
	}
	var owner *pgx.Conn
	var claimErr error
	testwait.Returns(t, "claimRun against a silent server to end at its connect bound", func() {
		owner, _, claimErr = claimRun(*silent, time.Now().Add(time.Second), true)
	})
	if owner != nil {
		_ = owner.Close(context.Background())
		t.Fatal("claimRun returned a connection against a silent server; want a connect timeout error")
	}
	if claimErr == nil || !strings.Contains(claimErr.Error(), "open the owner connection") || !strings.Contains(claimErr.Error(), "timeout") {
		t.Fatalf("claimRun error = %v; want an open-owner-connection timeout error", claimErr)
	}
}

// openPostgresConn opens a dedicated connection to shared.server's postgres database, closed in
// test cleanup.
func openPostgresConn(t *testing.T) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), testdb.WithConnectDeadline(t, databaseURL(shared.server, "postgres")))
	if err != nil {
		t.Fatalf("connect to postgres: %v", err)
	}
	testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })
	return conn
}

// highBitRun draws a 16-hex run with bit 63 set so runKey(run) is negative, exercising full
// 64-bit advisory lock keys against PostgreSQL.
func highBitRun(t *testing.T) string {
	t.Helper()
	raw, err := hex.DecodeString(randomHex(t, 8))
	if err != nil {
		t.Fatalf("decode random hex: %v", err)
	}
	raw[0] |= 0x80
	return hex.EncodeToString(raw)
}

// isolateSweep gives conns a role of this test's own, so another binary's sweep cannot select
// its databases while this test frees a dead run's lock. The first connection creates the role
// and drops it after the test's database cleanups.
func isolateSweep(t *testing.T, conns ...*pgx.Conn) {
	t.Helper()
	admin := conns[0]
	role := pgx.Identifier{"sweeptest_" + randomHex(t, 8)}.Sanitize()
	ctx := context.Background()
	if _, err := admin.Exec(ctx, "create role "+role+" createdb"); err != nil {
		t.Fatalf("create the sweep test's role: %v", err)
	}
	testcleanup.Add(t, func() {
		if _, err := admin.Exec(ctx, "reset role"); err != nil {
			t.Errorf("reset the sweep test's role: %v", err)
		}
		if _, err := admin.Exec(ctx, "drop role "+role); err != nil {
			t.Errorf("drop the sweep test's role: %v", err)
		}
	})
	if _, err := admin.Exec(ctx, "grant "+role+" to current_user"); err != nil {
		t.Fatalf("grant the sweep test's role to its login: %v", err)
	}
	for _, conn := range conns {
		if _, err := conn.Exec(ctx, "set role "+role); err != nil {
			t.Fatalf("set the sweep test's role: %v", err)
		}
	}
}

// TestTheSweepDropsDeadRunsAndPreservesLiveAndNonmatchingDatabases drives real PostgreSQL
// advisory locks and catalog matching through sweepOrphans:
//   - a dead run's private test and template databases (with a high-bit 64-bit run key) are
//     reclaimed and returned by sweepOrphans;
//   - a live run's private test and template databases (whose lock another session holds) are
//     preserved;
//   - nonmatching names (single-segment dispatch_test_<16hex>, shared Open template shape
//     dispatch_shared_v1_…, and unrelated names) are never selected or dropped.
func TestTheSweepDropsDeadRunsAndPreservesLiveAndNonmatchingDatabases(t *testing.T) {
	t.Parallel()
	ready(t)
	ctx := context.Background()
	admin := openPostgresConn(t)
	holder := openPostgresConn(t)
	sweeper := openPostgresConn(t)
	isolateSweep(t, admin, sweeper)

	deadRun := highBitRun(t)
	liveRun := randomHex(t, 8)
	for liveRun == deadRun || liveRun == shared.run {
		liveRun = randomHex(t, 8)
	}
	if runKey(deadRun) >= 0 {
		t.Fatalf("highBitRun %s produced non-negative runKey %d", deadRun, runKey(deadRun))
	}

	deadTest := "dispatch_test_" + deadRun + "_" + randomHex(t, 8)
	deadTemplate := "dispatch_template_" + deadRun + "_" + randomHex(t, 8)
	liveTest := "dispatch_test_" + liveRun + "_" + randomHex(t, 8)
	liveTemplate := "dispatch_template_" + liveRun + "_" + randomHex(t, 8)
	nonmatchingSingle := "dispatch_test_" + randomHex(t, 8)
	nonmatchingShared := "dispatch_shared_v1_" + randomHex(t, 8) + "_" + randomHex(t, 6)
	nonmatchingOther := "storetest_unrelated_" + randomHex(t, 8)

	all := []string{
		deadTest, deadTemplate,
		liveTest, liveTemplate,
		nonmatchingSingle, nonmatchingShared, nonmatchingOther,
	}
	// Hold both runs' locks before creating the databases so no concurrent binary's background
	// sweep can drop deadRun before this test releases it.
	for _, run := range []string{deadRun, liveRun} {
		if _, err := holder.Exec(ctx, "select pg_advisory_lock($1)", runKey(run)); err != nil {
			t.Fatalf("take the lock of run %s: %v", run, err)
		}
	}
	testcleanup.Add(t, func() { dropDatabases(t, admin, all...) })
	for _, name := range all {
		createRowDatabase(t, admin, name)
	}

	var freed bool
	if err := holder.QueryRow(ctx, "select pg_advisory_unlock($1)", runKey(deadRun)).Scan(&freed); err != nil || !freed {
		t.Fatalf("release the lock of dead run %s: freed=%t err=%v", deadRun, freed, err)
	}

	dropped, err := sweepOrphans(ctx, sweeper, shared.run)
	if err != nil {
		t.Fatalf("sweepOrphans: %v", err)
	}
	for _, wantDropped := range []string{deadTest, deadTemplate} {
		if !slices.Contains(dropped, wantDropped) {
			t.Errorf("sweepOrphans did not report dropping dead-run database %s (dropped: %s)", wantDropped, namesOrNone(dropped))
		}
		if databaseExists(t, admin, wantDropped) {
			t.Errorf("the sweep left dead-run database %s on the server (dropped: %s)", wantDropped, namesOrNone(dropped))
		}
	}
	for _, wantKept := range []string{liveTest, liveTemplate, nonmatchingSingle, nonmatchingShared, nonmatchingOther} {
		if slices.Contains(dropped, wantKept) {
			t.Errorf("the sweep reported dropping preserved database %s", wantKept)
		}
		if !databaseExists(t, admin, wantKept) {
			t.Errorf("the sweep dropped preserved database %s (dropped: %s)", wantKept, namesOrNone(dropped))
		}
	}
}

// TestTheSweepDropsOnlyTheDatabasesItsLoginOwns checks that ownership, not permission to drop,
// limits a sweep: role A can drop role B's database but leaves it for role B's own sweep.
func TestTheSweepDropsOnlyTheDatabasesItsLoginOwns(t *testing.T) {
	t.Parallel()
	ready(t)
	ctx := context.Background()
	admin := openPostgresConn(t)
	roleA := openPostgresConn(t)
	roleB := openPostgresConn(t)
	isolateSweep(t, roleA)
	isolateSweep(t, roleB)

	// Let A drop B's databases, so PostgreSQL's permission check cannot hide a missing
	// ownership filter in sweepOrphans.
	grant := "grant " + pgx.Identifier{currentLogin(t, roleB)}.Sanitize() + " to " + pgx.Identifier{currentLogin(t, roleA)}.Sanitize()
	if _, err := admin.Exec(ctx, grant); err != nil {
		t.Fatalf("grant role B to role A: %v", err)
	}

	runA := highBitRun(t)
	for runA == shared.run {
		runA = highBitRun(t)
	}
	runB := highBitRun(t)
	for runB == runA || runB == shared.run {
		runB = highBitRun(t)
	}
	deadA := "dispatch_test_" + runA + "_" + randomHex(t, 8)
	deadB := "dispatch_test_" + runB + "_" + randomHex(t, 8)
	testcleanup.Add(t, func() { dropDatabases(t, admin, deadA, deadB) })
	createRowDatabase(t, roleB, deadB)
	createRowDatabase(t, roleA, deadA)

	dropped, err := sweepOrphans(ctx, roleA, shared.run)
	if !databaseExists(t, admin, deadB) {
		t.Fatalf("the sweep dropped a database its login does not own: %s", deadB)
	}
	if err != nil {
		t.Fatalf("sweepOrphans as role A: %v", err)
	}
	if !slices.Contains(dropped, deadA) || databaseExists(t, admin, deadA) {
		t.Fatalf("the sweep left its login's dead-run database %s (dropped: %s)", deadA, namesOrNone(dropped))
	}

	dropped, err = sweepOrphans(ctx, roleB, shared.run)
	if err != nil {
		t.Fatalf("sweepOrphans as role B: %v", err)
	}
	if !slices.Contains(dropped, deadB) || databaseExists(t, admin, deadB) {
		t.Fatalf("the sweep left its login's dead-run database %s (dropped: %s)", deadB, namesOrNone(dropped))
	}
}

// gateDropRelay forwards PostgreSQL wire messages between a sweeper and upstream, pausing the
// single simple-protocol DROP message that names target until release is closed.
type gateDropRelay struct {
	*statementRelay
	heldOnce sync.Once
	held     chan struct{}
	relOnce  sync.Once
	release  chan struct{}
}

func startGateDropRelay(t *testing.T, upstream, target string) *gateDropRelay {
	t.Helper()
	r := &gateDropRelay{
		held:    make(chan struct{}),
		release: make(chan struct{}),
	}
	r.statementRelay = startStatementRelay(t, upstream, "the gate relay", func(stmt string) bool {
		if strings.HasPrefix(stmt, "drop database if exists ") && strings.Contains(stmt, target) {
			r.heldOnce.Do(func() { close(r.held) })
			<-r.release
		}
		return false
	})
	testcleanup.Add(t, r.close)
	return r
}

func (r *gateDropRelay) unpause() {
	r.relOnce.Do(func() { close(r.release) })
}

func (r *gateDropRelay) close() {
	r.unpause()
	r.statementRelay.close()
}

// TestTheSweepHoldsTheRunLockThroughItsDrop verifies that sweepOrphans retains the candidate
// run's advisory lock across its DROP DATABASE statement, preventing a concurrent sweeper from
// taking the lock or racing the drop, and releases the lock once the drop completes.
func TestTheSweepHoldsTheRunLockThroughItsDrop(t *testing.T) {
	t.Parallel()
	ready(t)
	upstream, why := plainServerAddress(shared.server)
	if why != "" {
		t.Skip(why)
	}
	ctx := context.Background()
	admin := openPostgresConn(t)
	holder := openPostgresConn(t)
	concurrent := openPostgresConn(t)

	deadRun := randomHex(t, 8)
	for deadRun == shared.run {
		deadRun = randomHex(t, 8)
	}
	deadDB := "dispatch_test_" + deadRun + "_" + randomHex(t, 8)
	if _, err := holder.Exec(ctx, "select pg_advisory_lock($1)", runKey(deadRun)); err != nil {
		t.Fatalf("take the lock of run %s: %v", deadRun, err)
	}

	relay := startGateDropRelay(t, upstream, deadDB)
	relayedServer := shared.server
	relayedServer.Host = relay.address()
	gatedConn, err := pgx.Connect(ctx, testdb.WithConnectDeadline(t, databaseURL(relayedServer, "postgres")))
	if err != nil {
		t.Fatalf("connect gated sweeper: %v", err)
	}
	testcleanup.Add(t, func() { _ = gatedConn.Close(context.Background()) })
	isolateSweep(t, admin, gatedConn, concurrent)

	type sweepResult struct {
		dropped []string
		err     error
	}
	done := make(chan sweepResult, 1)
	testcleanup.Add(t, func() { dropDatabases(t, admin, deadDB) })
	createRowDatabase(t, admin, deadDB)
	var freed bool
	if err := holder.QueryRow(ctx, "select pg_advisory_unlock($1)", runKey(deadRun)).Scan(&freed); err != nil || !freed {
		t.Fatalf("release the lock of run %s: freed=%t err=%v", deadRun, freed, err)
	}
	go func() {
		dropped, err := sweepOrphans(ctx, gatedConn, shared.run)
		done <- sweepResult{dropped, err}
	}()

	testwait.Receive(t, "sweepOrphans to reach its drop statement for "+deadDB, relay.held)

	var took bool
	if err := concurrent.QueryRow(ctx, "select pg_try_advisory_lock($1)", runKey(deadRun)).Scan(&took); err != nil {
		t.Fatalf("probe the lock of run %s while sweepOrphans is dropping: %v", deadRun, err)
	}
	if took {
		_, _ = concurrent.Exec(ctx, "select pg_advisory_unlock($1)", runKey(deadRun))
		relay.unpause()
		testwait.Receive(t, "the first sweepOrphans to return", done)
		t.Fatalf("another session took the lock of run %s while sweepOrphans was dropping %s: the sweep did not retain its lock through the drop", deadRun, deadDB)
	}
	droppedConcurrent, err := sweepOrphans(ctx, concurrent, shared.run)
	if err != nil {
		t.Fatalf("concurrent sweepOrphans: %v", err)
	}
	if slices.Contains(droppedConcurrent, deadDB) || !databaseExists(t, admin, deadDB) {
		t.Fatalf("concurrent sweeper raced %s while the first sweeper held the run lock (concurrent dropped: %s)", deadDB, namesOrNone(droppedConcurrent))
	}

	relay.unpause()
	res := testwait.Receive(t, "the first sweepOrphans to finish dropping "+deadDB, done)
	if res.err != nil {
		t.Fatalf("first sweepOrphans: %v", res.err)
	}
	if !slices.Contains(res.dropped, deadDB) || databaseExists(t, admin, deadDB) {
		t.Fatalf("first sweepOrphans did not drop %s (dropped: %s)", deadDB, namesOrNone(res.dropped))
	}

	if err := concurrent.QueryRow(ctx, "select pg_try_advisory_lock($1)", runKey(deadRun)).Scan(&took); err != nil {
		t.Fatalf("probe the lock of run %s after sweepOrphans returned: %v", deadRun, err)
	}
	if !took {
		t.Fatalf("the lock of run %s remained held after sweepOrphans returned", deadRun)
	}
	_, _ = concurrent.Exec(ctx, "select pg_advisory_unlock($1)", runKey(deadRun))
}

const (
	runLiveChildEnv   = "STORETEST_RUN_LIVE_CHILD"
	runDeadChildEnv   = "STORETEST_RUN_DEAD_CHILD"
	runSweepChildEnv  = "STORETEST_RUN_SWEEP_CHILD"
	sweepFailChildEnv = "STORETEST_SWEEP_FAIL_CHILD"
)

// TestRunLiveChild is the live binary of TestSubsequentBinaryReclaimsDeadRunAndKeepsLiveRun:
// it opens Open, OpenFrom and OpenFilled stores and stays alive until its gate file exists.
// Not parallel: child process test run alone under -test.run.
func TestRunLiveChild(t *testing.T) {
	gate := os.Getenv(runLiveChildEnv)
	if gate == "" {
		t.Skip(runLiveChildEnv + " is not set: this test is a child of TestSubsequentBinaryReclaimsDeadRunAndKeepsLiveRun")
	}
	Open(t)
	OpenFrom(t, "run live child: OpenFrom", rowMigrate)
	openRowFilled(t, "run live child: Filled")
	awaitGateFile(t, "the live child's", gate)
}

// TestRunDeadChild is the killed binary of TestSubsequentBinaryReclaimsDeadRunAndKeepsLiveRun:
// it opens Open and OpenFrom stores, then waits on its gate until the parent kills it.
// Not parallel: child process test run alone under -test.run.
func TestRunDeadChild(t *testing.T) {
	gate := os.Getenv(runDeadChildEnv)
	if gate == "" {
		t.Skip(runDeadChildEnv + " is not set: this test is a child of TestSubsequentBinaryReclaimsDeadRunAndKeepsLiveRun")
	}
	Open(t)
	OpenFrom(t, "run dead child: OpenFrom", rowMigrate)
	awaitGateFile(t, "the dead child's", gate)
}

// TestRunSweepChild is the subsequent binary of TestSubsequentBinaryReclaimsDeadRunAndKeepsLiveRun:
// it opens one store (claiming its run and launching sweepInBackground) and stays alive until its
// gate file exists so the parent can observe the background sweep complete.
// Not parallel: child process test run alone under -test.run.
func TestRunSweepChild(t *testing.T) {
	gate := os.Getenv(runSweepChildEnv)
	if gate == "" {
		t.Skip(runSweepChildEnv + " is not set: this test is a child of TestSubsequentBinaryReclaimsDeadRunAndKeepsLiveRun")
	}
	Open(t)
	awaitGateFile(t, "the sweep child's", gate)
}

// backendsNamed lists the pids in pg_stat_activity whose application_name equals name.
func backendsNamed(conn *pgx.Conn, name string) ([]int, error) {
	rows, err := conn.Query(context.Background(), "select pid from pg_stat_activity where application_name = $1", name)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int])
}

// TestSubsequentBinaryReclaimsDeadRunAndKeepsLiveRun proves end-to-end across three real
// storetest child binaries that:
//   - a live binary holds its run's advisory lock in postgres on its dedicated owner connection;
//   - a killed binary leaves its private clone and OpenFrom template behind once its owner
//     backend exits;
//   - the next storetest binary's background sweep reclaims both dead-run databases while
//     preserving all of the live binary's private databases, templates and the shared template.
func TestSubsequentBinaryReclaimsDeadRunAndKeepsLiveRun(t *testing.T) {
	t.Parallel()
	s := rowScheme(t)
	admin := rowAdmin(t, s)
	deadRunHolder := openPostgresConn(t)
	digest := rowDigest(t)
	sharedTemplate := s.templateName(digest, currentLogin(t, admin))
	dir := t.TempDir()
	gateA := filepath.Join(dir, "gate-live")
	gateB := filepath.Join(dir, "gate-dead")
	gateC := filepath.Join(dir, "gate-sweep")

	liveChild := startRowChild(t, admin, "live", rowSet(s, digest, ""), []string{"-test.run=^TestRunLiveChild$", "-test.v"}, runLiveChildEnv+"="+gateA)
	var liveClones []clonedFrom
	testwait.Until(t, "the live child to create its three stores", func() (string, bool) {
		liveChild.mustRun(t, "it created its three stores")
		liveClones = cloneLines(liveChild.output.String())
		return fmt.Sprintf("clone lines: %+v", liveClones), len(liveClones) == 3
	})
	liveMatch := runName.FindStringSubmatch(liveClones[0].database)
	if liveMatch == nil {
		t.Fatalf("live child's clone %q does not match runName", liveClones[0].database)
	}
	liveRun := liveMatch[1]
	liveOwnerPIDs, err := backendsNamed(admin, ownerApplicationName(liveChild.cmd.Process.Pid))
	if err != nil || len(liveOwnerPIDs) != 1 {
		t.Fatalf("live child owner backends = %v (err %v); want 1\n%s", liveOwnerPIDs, err, liveChild.report())
	}
	var liveLocked bool
	if err := admin.QueryRow(context.Background(), `select exists (
		select from pg_locks
		where pid = $1 and locktype = 'advisory' and objsubid = 1 and granted
			and database = (select oid from pg_database where datname = 'postgres')
			and ((classid::bigint << 32) | objid::bigint) = $2
	)`, liveOwnerPIDs[0], runKey(liveRun)).Scan(&liveLocked); err != nil || !liveLocked {
		t.Fatalf("live child owner backend %d holding run %s advisory lock = %t (err %v)", liveOwnerPIDs[0], liveRun, liveLocked, err)
	}

	deadChild := startRowChild(t, admin, "dead", rowSet(s, digest, ""), []string{"-test.run=^TestRunDeadChild$", "-test.v"}, runDeadChildEnv+"="+gateB)
	var deadClones []clonedFrom
	testwait.Until(t, "the doomed child to create its clone and OpenFrom template", func() (string, bool) {
		deadChild.mustRun(t, "it created its two stores")
		deadClones = cloneLines(deadChild.output.String())
		return fmt.Sprintf("clone lines: %+v", deadClones), len(deadClones) == 2
	})
	deadOwnerPIDs, err := backendsNamed(admin, ownerApplicationName(deadChild.cmd.Process.Pid))
	if err != nil || len(deadOwnerPIDs) != 1 {
		t.Fatalf("doomed child owner backends = %v (err %v); want 1\n%s", deadOwnerPIDs, err, deadChild.report())
	}
	deadClone, deadTemplate := deadClones[0].database, deadClones[1].template
	deadSecondClone := deadClones[1].database
	deadRun := runName.FindStringSubmatch(deadClone)[1]
	locked := make(chan error, 1)
	go func() {
		_, err := deadRunHolder.Exec(context.Background(), "select pg_advisory_lock($1)", runKey(deadRun))
		locked <- err
	}()
	// Queue before the kill so the parent receives the lock as the owner session ends,
	// without exposing these databases to another binary's sweep before the presence check.
	testwait.Until(t, "the parent to queue for the doomed child's run lock", func() (string, bool) {
		var waiting bool
		if err := admin.QueryRow(context.Background(), `select exists (
			select from pg_locks where pid = $1 and locktype = 'advisory' and not granted
		)`, int(deadRunHolder.PgConn().PID())).Scan(&waiting); err != nil {
			t.Fatalf("read the parent's wait for the doomed child's run lock: %v", err)
		}
		return fmt.Sprintf("waiting: %t", waiting), waiting
	})

	if err := deadChild.cmd.Process.Kill(); err != nil {
		t.Fatalf("kill doomed child: %v", err)
	}
	testwait.Receive(t, "the killed child to exit", deadChild.exited)
	awaitBackendEnd(t, admin, deadOwnerPIDs[0], "the killed child's owner connection")
	if err := testwait.Receive(t, "the parent to hold the killed child's run lock", locked); err != nil {
		t.Fatalf("take the killed child's run lock: %v", err)
	}

	for _, name := range []string{deadClone, deadSecondClone, deadTemplate} {
		if !databaseExists(t, admin, name) {
			t.Fatalf("killed child's database %s is already gone before the next binary started", name)
		}
	}

	if _, err := deadRunHolder.Exec(context.Background(), "select pg_advisory_unlock($1)", runKey(deadRun)); err != nil {
		t.Fatalf("release the killed child's run lock: %v", err)
	}
	sweepChild := startRowChild(t, admin, "sweep", rowSet(s, digest, ""), []string{"-test.run=^TestRunSweepChild$", "-test.v"}, runSweepChildEnv+"="+gateC)
	testwait.Until(t, "the subsequent binary's sweep to reclaim the killed child's databases and finish", func() (string, bool) {
		liveChild.mustRun(t, "the subsequent binary swept the dead run")
		sweepChild.mustRun(t, "its background sweep finished")
		var remaining []string
		for _, name := range []string{deadClone, deadSecondClone, deadTemplate} {
			if databaseExists(t, admin, name) {
				remaining = append(remaining, name)
			}
		}
		if len(remaining) > 0 {
			return fmt.Sprintf("still present: %s", strings.Join(remaining, ", ")), false
		}
		sweepPIDs, err := backendsNamed(admin, sweepApplicationName(sweepChild.cmd.Process.Pid))
		if err != nil {
			t.Fatalf("list sweep child's sweep backend: %v", err)
		}
		return fmt.Sprintf("sweep backends still open: %v", sweepPIDs), len(sweepPIDs) == 0
	})

	liveChild.mustRun(t, "the live child's databases were verified after the sweep")
	liveDatabases := []string{
		liveClones[0].database,
		liveClones[1].database,
		liveClones[2].database,
		liveClones[1].template,
		liveClones[2].template,
		sharedTemplate,
	}
	for _, name := range liveDatabases {
		if !databaseExists(t, admin, name) {
			t.Fatalf("the subsequent binary's sweep dropped %s while its live owner was running\n%s\n%s", name, liveChild.report(), sweepChild.report())
		}
	}

	for _, gate := range []string{gateC, gateA} {
		if err := os.WriteFile(gate, nil, 0o600); err != nil {
			t.Fatalf("write gate %s: %v", gate, err)
		}
	}
	if err := sweepChild.wait(t); err != nil {
		t.Fatalf("sweep child failed: %v\n%s", err, sweepChild.report())
	}
	if err := liveChild.wait(t); err != nil {
		t.Fatalf("live child failed: %v\n%s", err, liveChild.report())
	}
	for _, name := range liveDatabases[:5] {
		if databaseExists(t, admin, name) {
			t.Fatalf("live child left its private database %s on the server after clean exit\n%s", name, liveChild.report())
		}
	}
	if !databaseExists(t, admin, sharedTemplate) {
		t.Fatalf("shared template %s is gone after live child exited", sharedTemplate)
	}
}

// TestSweepFailureReportsAndFailsRunChild triggers a completed sweepInBackground failure before
// returning so Run's withDropFails prints it and turns exit code 0 into 1.
// Not parallel: child process test run alone under -test.run.
func TestSweepFailureReportsAndFailsRunChild(t *testing.T) {
	if os.Getenv(sweepFailChildEnv) == "" {
		t.Skip(sweepFailChildEnv + " is not set: this test is a child of TestSweepFailureReportsAndFailsRun")
	}
	Open(t)
	badServer := shared.server
	badServer.Host = testport.Refused(t)
	sweepInBackground(badServer, shared.run, time.Now().Add(time.Second), true)
}

// TestSweepFailureReportsAndFailsRun verifies that a completed sweep error recorded by
// sweepInBackground is printed on stderr and fails Run even when all tests passed.
func TestSweepFailureReportsAndFailsRun(t *testing.T) {
	t.Parallel()
	s := rowScheme(t)
	admin := rowAdmin(t, s)
	digest := rowDigest(t)
	child := startRowChild(t, admin, "sweep-fail", rowSet(s, digest, ""), []string{"-test.run=^TestSweepFailureReportsAndFailsRunChild$", "-test.v"}, sweepFailChildEnv+"=1")
	err := child.wait(t)
	output := child.output.String()
	if !strings.Contains(output, "--- PASS: TestSweepFailureReportsAndFailsRunChild (") {
		t.Fatalf("child test did not pass before Run reported the sweep error\n%s", child.report())
	}
	if err == nil {
		t.Fatalf("child exited 0 despite a completed sweep error; want nonzero exit\n%s", child.report())
	}
	const wantLine = "storetest: sweep the databases gone binaries left: open the sweep connection:"
	if !strings.Contains(output, wantLine) {
		t.Fatalf("child output missing %q:\n%s", wantLine, child.report())
	}
}
