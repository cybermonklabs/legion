package indexupkeep

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// oidsNamed checks a rebuild line against the OIDs a test read from pg_class: oid_before the
// index's OID before the rebuild and oid_after its OID after it.
func oidsNamed(line string, before, after uint32) error {
	for key, want := range map[string]uint32{"oid_before": before, "oid_after": after} {
		got, ok := horizontest.Field(line, key)
		if !ok {
			return fmt.Errorf("the rebuild line names no %s: %s", key, line)
		}
		if got != strconv.FormatUint(uint64(want), 10) {
			return fmt.Errorf("the rebuild line's %s is %q, want %d, the OID pg_class read: %s", key, got, want, line)
		}
	}
	return nil
}

// TestEachRebuildLineNamesTheOIDItStartedFromAndTheOIDItProduced (cf-rebuild a): an observed
// rebuild's line names, as oid_before, the index's OID that a read of pg_class gave before the
// pass and, as oid_after, the OID a read gave after the rebuild, a new one. The control strips
// oid_after from that same line and the check fails it.
func TestEachRebuildLineNamesTheOIDItStartedFromAndTheOIDItProduced(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	h.upkeep = h.buildWith(Config{Tables: named(t, "public.oids")})
	h.graphTable("oids", true, "a")
	before := h.oid("oids_a")
	h.passAndSettle()
	after := h.oid("oids_a")
	if after == before || after == 0 {
		t.Fatalf("the rebuild left public.oids_a at OID %d from %d, want a new OID", after, before)
	}
	lines := h.linesWhere(LineRebuild, "index", "public.oids_a")
	if len(lines) != 1 || h.field(lines[0], "outcome") != string(OutcomeCompleted) {
		t.Fatalf("the rebuild logged %q, want one completed line", lines)
	}
	if err := oidsNamed(lines[0], before, after); err != nil {
		t.Error(err)
	}
	stripped := regexp.MustCompile(` oid_after=\S+`).ReplaceAllString(lines[0], "")
	if err := oidsNamed(stripped, before, after); err == nil {
		t.Errorf("control: the check passed a rebuild line with no oid_after: %s", stripped)
	}
}

// TestAFoundCompletionNamesBothOIDsAndAnUnknownDuration (cf-rebuild f): a rebuild whose sending
// upkeep's context ends while it runs, as a stopping server's does, runs on to its end and its
// sender logs nothing of it; once its backend has ended, a new upkeep's pass finds it completed from
// the index's OID, logs completed_found with both OIDs a read of pg_class gave and an unknown
// duration, records as its duration the time from its start to that pass, an upper bound of its
// run, and the cycle goes on to the table's other graph.
func TestAFoundCompletionNamesBothOIDsAndAnUnknownDuration(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	config := Config{Tables: named(t, "public.found")}
	h.upkeep = h.buildWith(config)
	h.graphTable("found", true, "a", "all")
	before := h.oid("found_a")
	release := h.writer("found")
	stopping, stop := context.WithCancel(h.ctx)
	h.upkeep.Pass(stopping)
	h.waiting(store.MaintenanceReindexApplication)
	stop()
	release()
	h.keyFree()
	h.idle(h.upkeep)
	after := h.oid("found_a")
	if after == before {
		t.Fatalf("public.found_a kept OID %d: the rebuild did not run on past its sender's end", before)
	}
	if lines := h.lines(LineRebuild); len(lines) != 0 {
		t.Fatalf("the stopped sender logged %q, want nothing", lines)
	}
	started := h.rebuildStarted("found_a")
	var least float64
	if err := h.db.Pool.QueryRow(h.ctx, `select extract(epoch from clock_timestamp() - $1::timestamptz)::float8`, started).Scan(&least); err != nil {
		t.Fatal(err)
	}
	successor := h.buildWith(config)
	h.passOf(successor)
	found := h.linesWhere(LineRebuild, "index", "public.found_a")
	if len(found) != 1 || h.field(found[0], "outcome") != string(OutcomeCompletedFound) || h.field(found[0], "duration") != "unknown" {
		t.Fatalf("the successor logged %q, want one completed_found line with an unknown duration", found)
	}
	if err := oidsNamed(found[0], before, after); err != nil {
		t.Error(err)
	}
	var recorded *float64
	var most float64
	if err := h.db.Pool.QueryRow(h.ctx, `select rebuild_seconds, extract(epoch from clock_timestamp() - $1::timestamptz)::float8
		from index_upkeep where index_name = 'public.found_a'`, started).Scan(&recorded, &most); err != nil {
		t.Fatal(err)
	}
	if recorded == nil || *recorded < least || *recorded > most {
		t.Errorf("after the found completion the record holds the duration %v s, want the time from its start to the successor's pass, "+
			"between %.3f and %.3f s", recorded, least, most)
	}
	h.idle(successor)
	if got := h.started(StatementRebuild); len(got) != 2 || got[1] != "public.found_all" {
		t.Errorf("the starts are %q, want the cycle gone on to public.found_all", got)
	}
}

// rebuildStarted is the start the record holds for public.<index>'s undecided rebuild.
func (h *harness) rebuildStarted(index string) time.Time {
	h.t.Helper()
	var started time.Time
	if err := h.db.Pool.QueryRow(h.ctx, `select rebuild_started_at from index_upkeep where index_name = $1 and rebuild_started_at is not null`,
		"public."+index).Scan(&started); err != nil {
		h.t.Fatal(err)
	}
	return started
}

// TestAReusedPidIsNotTakenForTheRebuildsBackend: a recorded rebuild whose backend's pid a live
// session now holds, with a later backend_start, is decided at the next pass as unfinished, its
// start cleared. The control records that live session itself, pid and backend_start both, and the
// pass takes it as running: it logs nothing and keeps the start.
func TestAReusedPidIsNotTakenForTheRebuildsBackend(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	h.upkeep = h.buildWith(Config{Tables: named(t, "public.reused")})
	h.graphTable("reused", false, "a")
	h.passAndSettle()
	var pid uint32
	var started time.Time
	if err := h.connect().QueryRow(h.ctx, `select pid, backend_start from pg_stat_activity where pid = pg_backend_pid()`).Scan(&pid, &started); err != nil {
		t.Fatal(err)
	}
	record := func(backendStart time.Time) {
		h.exec(`update index_upkeep set rebuild_started_at = now(), rebuild_instance_start = pg_postmaster_start_time(),
			rebuild_backend = $1, rebuild_backend_start = $2, rebuild_workers = 0, rebuild_readings = '{}'
			where index_name = 'public.reused_a'`, pid, backendStart)
	}
	record(started)
	h.passAndSettle()
	if lines := h.lines(LineRebuild); len(lines) != 0 {
		t.Fatalf("control: with the live backend itself recorded the pass logged %q, want nothing", lines)
	}
	if _, ok := h.recordedStart("reused_a", false); !ok {
		t.Fatal("control: with the live backend itself recorded the pass cleared the start")
	}
	record(started.Add(-time.Hour))
	h.passAndSettle()
	ended := h.linesWhere(LineRebuild, "index", "public.reused_a")
	if len(ended) != 1 || h.field(ended[0], "outcome") != string(OutcomeUnfinished) {
		t.Fatalf("with an ended backend's pid now another's the pass logged %q, want one unfinished line", ended)
	}
	if _, ok := h.recordedStart("reused_a", false); ok {
		t.Error("the decided start is still recorded")
	}
}

// TestAnOperatorCancelAndTerminationAreNotFailures (cf-rebuild i): an operator's
// pg_cancel_backend and pg_terminate_backend of a running rebuild each end it cancelled or
// terminated, logged at INFO, the record keeping the cancel as what held the cycle; the next pass
// rebuilds the same graph again, to its completion.
func TestAnOperatorCancelAndTerminationAreNotFailures(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		terminate bool
		outcome   Outcome
	}{
		{"pg_cancel_backend", false, OutcomeCancelled},
		{"pg_terminate_backend", true, OutcomeTerminated},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, Config{})
			h.upkeep = h.buildWith(Config{Tables: named(t, "public.op")})
			h.graphTable("op", true, "a")
			release := h.writer("op")
			h.pass()
			h.signal(h.waiting(store.MaintenanceReindexApplication), row.terminate)
			release()
			h.idle(h.upkeep)
			ended := h.linesWhere(LineRebuild, "index", "public.op_a")
			if len(ended) != 1 || h.field(ended[0], "outcome") != string(row.outcome) || h.field(ended[0], "level") != "INFO" {
				t.Fatalf("the signalled rebuild logged %q, want one INFO line, %s", ended, row.outcome)
			}
			if held := h.held("op"); held["reason"] != "cancelled" {
				t.Errorf("the record keeps %v as what held the cycle, want cancelled", held)
			}
			h.passAndSettle()
			ended = h.linesWhere(LineRebuild, "index", "public.op_a")
			if len(ended) != 2 || h.field(ended[1], "outcome") != string(OutcomeCompleted) {
				t.Errorf("the next pass's rebuild logged %q, want a second line, completed", ended)
			}
		})
	}
}

// TestARebuildThatOutwaitsItsLockWaitIsAFailureAndRetried (cf-rebuild j): a rebuild that waits
// past its 1 s lock wait for a repeatable-read transaction's older snapshot fails, logged at WARN
// with SQLSTATE 55P03, the record keeping the failure as what held the cycle; once that
// transaction has ended, the next pass rebuilds the graph to its completion.
func TestARebuildThatOutwaitsItsLockWaitIsAFailureAndRetried(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	h.upkeep = h.buildWith(Config{Tables: named(t, "public.outwait"), RebuildWait: time.Second})
	h.graphTable("outwait", true, "a")
	old, err := h.connect().BeginTx(h.ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(h.ctx, `select 1`); err != nil {
		t.Fatal(err)
	}
	h.passAndSettle()
	ended := h.linesWhere(LineRebuild, "index", "public.outwait_a")
	if len(ended) != 1 || h.field(ended[0], "outcome") != string(OutcomeFailure) || h.field(ended[0], "level") != "WARN" ||
		h.field(ended[0], "sqlstate") != "55P03" {
		t.Fatalf("the rebuild behind the old snapshot logged %q, want one WARN failure with SQLSTATE 55P03", ended)
	}
	if held := h.held("outwait"); held["reason"] != "failure" {
		t.Errorf("the record keeps %v as what held the cycle, want the failure", held)
	}
	if err := old.Rollback(h.ctx); err != nil {
		t.Fatal(err)
	}
	h.passAndSettle()
	ended = h.linesWhere(LineRebuild, "index", "public.outwait_a")
	if len(ended) != 2 || h.field(ended[1], "outcome") != string(OutcomeCompleted) {
		t.Errorf("once the old snapshot ended the next rebuild logged %q, want a second line, completed", ended)
	}
}

// workerRefused reports whether err is a parallel worker's refusal of its leader's
// default_text_search_config, as the leader passes it on: the worker checks each of the leader's
// settings again as it restores them, and the leader rethrows the worker's error in the context
// "parallel worker".
func workerRefused(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "22023" && strings.Contains(pgErr.Message, `"default_text_search_config"`) &&
		strings.Contains(pgErr.Where, "parallel worker")
}

// TestTheCleanupVacuumRunsWithNoParallelWorker (cf-rebuild e): on a table with two btree indexes,
// with parallel_workers 2 and a database whose min_parallel_index_scan_size is 0, the cycle's
// cleanup vacuum starts no parallel worker. A parallel worker checks each of its leader's settings
// again as it starts, so in each round the database names as its default_text_search_config a
// configuration that the test drops while the cleanup waits for its table behind a lock of the
// test's: a worker of the cleanup would refuse that setting, and its error would end the cleanup,
// which completes instead. The control, the test's own VACUUM (INDEX_CLEANUP ON) of the same table
// queued behind the cleanup on a session opened before the drop, ends with that refusal. A VACUUM
// whose workers find no free slot on the server runs without them and completes, which would hide a
// worker of the cleanup too, so the rounds go on until a round's control starts a worker; a refusal
// that ends a cleanup fails the test in any round.
func TestTheCleanupVacuumRunsWithNoParallelWorker(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	h.upkeep = h.buildWith(Config{Tables: named(t, "public.par")})
	var database string
	if err := h.db.Pool.QueryRow(h.ctx, `select current_database()`).Scan(&database); err != nil {
		t.Fatal(err)
	}
	// A database's settings reach each session opened after them, the cleanup's own connection
	// among them: each index takes part in a parallel vacuum whatever its size.
	h.exec(`alter database ` + pgx.Identifier{database}.Sanitize() + ` set min_parallel_index_scan_size = 0`)
	h.exec(`create table par (id int primary key, a int, b int, embedding vector(3)) with (autovacuum_enabled = false, vacuum_index_cleanup = off, parallel_workers = 2)`)
	h.exec(`insert into par select g, g % 97, g % 89, array[random(), random(), random()]::vector from generate_series(1, 20000) g`)
	h.exec(`create index par_a on par (a)`)
	h.exec(`create index par_b on par (b)`)
	h.exec(`create index par_g on par using hnsw (embedding vector_l2_ops)`)
	h.exec(`delete from par where id % 4 = 0`)
	round := 0
	testwait.Until(t, "a round whose control VACUUM started a parallel worker", func() (int, bool) {
		round++
		return round, h.noWorkerRound(database, round)
	})
}

// noWorkerRound runs round of TestTheCleanupVacuumRunsWithNoParallelWorker and reports whether its
// control started a parallel worker. It fails the test where the cycle's cleanup ended otherwise
// than completed, or the control otherwise than completed or refused by a worker.
func (h *harness) noWorkerRound(database string, round int) bool {
	h.t.Helper()
	// Each session opened from here on, the cleanup's among them, holds the configuration's name,
	// which it checked as it started.
	configuration := fmt.Sprintf("public.no_worker_%d", round)
	h.exec(`create text search configuration ` + configuration + ` (copy = pg_catalog.simple)`)
	h.exec(`alter database ` + pgx.Identifier{database}.Sanitize() + ` set default_text_search_config = '` + configuration + `'`)
	control := h.connect()
	if _, err := control.Exec(h.ctx, `set application_name = 'cleanup-control'`); err != nil {
		h.t.Fatal(err)
	}
	var setting string
	if err := control.QueryRow(h.ctx, `select current_setting('default_text_search_config')`).Scan(&setting); err != nil {
		h.t.Fatal(err)
	}
	if setting != configuration {
		h.t.Fatalf("a session opened after the database's settings holds default_text_search_config %q, want %s", setting, configuration)
	}

	release := h.slow("par")
	defer release()
	h.owe("par")
	h.pass()
	h.waiting(store.MaintenanceCleanupApplication)
	controlled := make(chan error, 1)
	go func() {
		_, err := control.Exec(h.ctx, `vacuum (index_cleanup on) par`)
		controlled <- err
	}()
	h.waiting("cleanup-control")
	h.exec(`drop text search configuration ` + configuration)
	release()
	h.idle(h.upkeep)
	controlErr := testwait.Receive(h.t, "the control's vacuum", controlled)

	ended := h.linesWhere(LineCleanup, "table", "public.par")
	if len(ended) != round {
		h.t.Fatalf("the cycle's cleanups logged %q, want %d lines, one a round", ended, round)
	}
	if outcome := h.field(ended[round-1], "outcome"); outcome != string(OutcomeCompleted) {
		if text, _ := horizontest.Field(ended[round-1], "error"); strings.Contains(text, `"default_text_search_config"`) {
			h.t.Fatalf("the cycle's cleanup vacuum started a parallel worker, which refused its leader's default_text_search_config: %s", ended[round-1])
		}
		h.t.Fatalf("the cycle's cleanup vacuum ended %s, want completed: %s", outcome, ended[round-1])
	}
	if controlErr == nil {
		return false
	}
	if !workerRefused(controlErr) {
		h.t.Fatalf("control: the VACUUM (INDEX_CLEANUP ON) of par ended with %v, want a parallel worker's refusal of default_text_search_config", controlErr)
	}
	return true
}

// TestACleanupOutlivesItsWorkerAndIsFoundCompleted: a cycle cleanup whose sending upkeep's context
// ends while it waits for its table's lock runs on once the lock is free and its sender logs
// nothing of it; once its backend has ended, a new upkeep's pass finds the table's vacuum_count one
// past the count at its start and no key holder, logs completed_found with an unknown duration, and
// records as its duration the time from its start to that pass. A cleanup whose backend is
// terminated after its sender's end leaves vacuum_count where it was: a new upkeep's pass logs it
// unknown and runs the cleanup again, to its completion.
func TestACleanupOutlivesItsWorkerAndIsFoundCompleted(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	config := Config{Tables: named(t, "public.out")}
	h.upkeep = h.buildWith(config)
	h.graphTable("out", true, "a")
	h.owe("out")
	release := h.slow("out")
	stopping, stop := context.WithCancel(h.ctx)
	h.upkeep.Pass(stopping)
	h.waiting(store.MaintenanceCleanupApplication)
	stop()
	var counted int64
	if err := h.db.Pool.QueryRow(h.ctx, `select cleanup_vacuum_count from index_upkeep_tables where table_name = 'public.out'`).Scan(&counted); err != nil {
		t.Fatal(err)
	}
	release()
	h.keyFree()
	h.idle(h.upkeep)
	if n := h.vacuumCount("out"); n != counted+1 {
		t.Fatalf("vacuum_count is %d, want %d, one past the count at the cleanup's start: the cleanup did not run on", n, counted+1)
	}
	if lines := h.lines(LineCleanup); len(lines) != 0 {
		t.Fatalf("the stopped sender logged %q, want nothing", lines)
	}
	var least float64
	if err := h.db.Pool.QueryRow(h.ctx, `select extract(epoch from clock_timestamp() - cleanup_started_at)::float8 from index_upkeep_tables
		where table_name = 'public.out'`).Scan(&least); err != nil {
		t.Fatal(err)
	}
	var started time.Time
	if err := h.db.Pool.QueryRow(h.ctx, `select cleanup_started_at from index_upkeep_tables where table_name = 'public.out'`).Scan(&started); err != nil {
		t.Fatal(err)
	}
	successor := h.buildWith(config)
	h.passOf(successor)
	h.idle(successor)
	found := h.linesWhere(LineCleanup, "table", "public.out")
	if len(found) != 1 || h.field(found[0], "outcome") != string(OutcomeCompletedFound) || h.field(found[0], "duration") != "unknown" {
		t.Fatalf("the successor logged %q, want one completed_found line with an unknown duration", found)
	}
	var recorded *float64
	var most float64
	if err := h.db.Pool.QueryRow(h.ctx, `select cleanup_seconds, extract(epoch from clock_timestamp() - $1::timestamptz)::float8
		from index_upkeep_tables where table_name = 'public.out'`, started).Scan(&recorded, &most); err != nil {
		t.Fatal(err)
	}
	if recorded == nil || *recorded < least || *recorded > most {
		t.Errorf("after the found completion the record holds the cleanup's duration %v s, want the time from its start to the successor's "+
			"pass, between %.3f and %.3f s", recorded, least, most)
	}

	h.owe("out")
	release = h.slow("out")
	stopping, stop = context.WithCancel(h.ctx)
	successor.Pass(stopping)
	pid := h.waiting(store.MaintenanceCleanupApplication)
	stop()
	counted = h.vacuumCount("out")
	h.signal(pid, true)
	h.keyFree()
	h.idle(successor)
	release()
	if n := h.vacuumCount("out"); n != counted {
		t.Fatalf("after the termination vacuum_count is %d, want %d, where it was", n, counted)
	}
	third := h.buildWith(config)
	h.passOf(third)
	h.idle(third)
	lines := h.linesWhere(LineCleanup, "table", "public.out")
	if len(lines) != 3 || h.field(lines[1], "outcome") != string(OutcomeUnknown) || h.field(lines[2], "outcome") != string(OutcomeCompleted) {
		t.Fatalf("after the termination the cleanup lines are %q, want an unknown end, then the cleanup run again to completion", lines)
	}
}

// TestEachMaintenanceSessionCarriesItsIdentity: while each runs, the reindex, the leftover drop and
// the cycle's cleanup show dispatch-maintenance:reindex, :leftover-drop and :cleanup in
// pg_stat_activity, and store.MaintenanceBackend matches each.
func TestEachMaintenanceSessionCarriesItsIdentity(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	h.upkeep = h.buildWith(Config{Tables: named(t, "public.ident")})
	h.graphTable("ident", true, "a")
	check := func(application string, pid uint32) {
		t.Helper()
		if name, matched := h.maintenanceIdentity(pid); name != application || !matched {
			t.Errorf("the backend %d is named %q and matched by MaintenanceBackend %t, want %q and true", pid, name, matched, application)
		}
	}

	release := h.writer("ident")
	h.pass()
	pid := h.waiting(store.MaintenanceReindexApplication)
	check(store.MaintenanceReindexApplication, pid)
	h.signal(pid, false)
	release()
	h.idle(h.upkeep)

	h.exec(`update index_upkeep_state set paused = true`)
	release = h.slow("ident")
	passed := make(chan struct{})
	go func() {
		h.upkeep.Pass(h.ctx)
		close(passed)
	}()
	check(store.MaintenanceLeftoverDropApplication, h.waiting(store.MaintenanceLeftoverDropApplication))
	release()
	testwait.Receive(t, "the pass that drops the leftover", passed)
	h.exec(`update index_upkeep_state set paused = false`)

	h.owe("ident")
	release = h.slow("ident")
	h.pass()
	check(store.MaintenanceCleanupApplication, h.waiting(store.MaintenanceCleanupApplication))
	release()
	h.idle(h.upkeep)
}

// refusedBuildMemory answers a build memory whose shared-memory segment the server cannot allocate:
// one GiB more than the whole of the server's /dev/shm, in GB. A parallel HNSW build asks for one
// segment about the size of its build memory, and Linux's tmpfs refuses an allocation longer than
// the file system at once, with ENOSPC, before it hands out a page, so PostgreSQL refuses the build
// with SQLSTATE 53100. gVisor's tmpfs checks such an allocation against the file system's size one
// 4 GiB chunk at a time and commits each chunk before it checks the next, and its /dev/shm with no
// size given holds half the memory it counts, more than its sandbox may use: there the segment
// fills the server's memory before /dev/shm refuses it. It reads the size and the memory the server
// may use, the smaller of its MemTotal and its cgroup's limit (serverMemory), through the server (run
// by COPY FROM PROGRAM), so it reads the /dev/shm the server allocates in, which a test process
// elsewhere cannot see. Where no such build exists it skips t naming why, and fails t on GitHub
// Actions (testdb.SkipOutsideCI), where indexupkeep_test's server is one that has it: a server that
// keeps its segments elsewhere (dynamic_shared_memory_type is not posix), a login that may not run a
// program on the server, a /dev/shm with no size limit, one larger than the memory the server may
// use, or one too large for the build memory to pass within BuildMemoryCeiling.
func (h *harness) refusedBuildMemory() string {
	h.t.Helper()
	var kind string
	if err := h.db.Pool.QueryRow(h.ctx, `select current_setting('dynamic_shared_memory_type')`).Scan(&kind); err != nil {
		h.t.Fatal(err)
	}
	if kind != "posix" {
		testdb.SkipOutsideCI(h.t, "dynamic_shared_memory_type is %q, not posix: a build's segment goes where no size of /dev/shm refuses it", kind)
	}
	tx, err := h.db.Pool.Begin(h.ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	for _, step := range []string{`create temporary table server_memory (line text) on commit drop`,
		`copy server_memory from program 'stat -f -c "shm %b %S" /dev/shm && grep "^MemTotal:" /proc/meminfo &&
			echo cgroup $(cat /sys/fs/cgroup/memory.max /sys/fs/cgroup/memory/memory.limit_in_bytes 2>/dev/null | head -n 1)'`} {
		if _, err := tx.Exec(h.ctx, step); err != nil {
			testdb.SkipOutsideCI(h.t, "read the size of the server's /dev/shm and its memory (%s): %v", step, err)
		}
	}
	rows, err := tx.Query(h.ctx, `select line from server_memory`)
	if err != nil {
		h.t.Fatal(err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		h.t.Fatal(err)
	}
	read := serverMemory{shm: -1, memTotal: -1, cgroup: -1}
	for _, line := range lines {
		fields := strings.Fields(line)
		switch {
		case len(fields) == 3 && fields[0] == "shm":
			blocks, blocksErr := strconv.ParseInt(fields[1], 10, 64)
			unit, unitErr := strconv.ParseInt(fields[2], 10, 64)
			if blocksErr == nil && unitErr == nil {
				read.shm = blocks * unit
			}
		case len(fields) == 3 && fields[0] == "MemTotal:" && fields[2] == "kB":
			if kB, err := strconv.ParseInt(fields[1], 10, 64); err == nil {
				read.memTotal = kB << 10
			}
		case len(fields) == 2 && fields[0] == "cgroup":
			// A cgroup with no limit prints "max", or a number past any machine's memory.
			if limit, err := strconv.ParseInt(fields[1], 10, 64); err == nil {
				read.cgroup = limit
			}
		}
	}
	if read.shm < 0 || read.memTotal < 0 {
		h.t.Fatalf("the server printed %q, want its /dev/shm's blocks and block size and its MemTotal", lines)
	}
	if read.shm == 0 {
		testdb.SkipOutsideCI(h.t, "the server's /dev/shm has no size limit, so no build's segment is refused before it fills memory")
	}
	if why, past := read.pastMemory(); past {
		testdb.SkipOutsideCI(h.t, "%s", why)
	}
	shm := read.shm
	buildMemory := shm>>30 + 1
	if buildMemory<<30 > BuildMemoryCeiling {
		testdb.SkipOutsideCI(h.t, "the server's /dev/shm holds %d bytes, and a build memory past it, %dGB, is more than the %d bytes a build with workers may take", shm, buildMemory, BuildMemoryCeiling)
	}
	return fmt.Sprintf("%dGB", buildMemory)
}

// serverMemory is what refusedBuildMemory reads through the server, in bytes: the size of its
// /dev/shm, its MemTotal, and its cgroup's memory limit, -1 where the cgroup prints no number, as one
// with no limit prints "max".
type serverMemory struct {
	shm, memTotal, cgroup int64
}

// pastMemory answers whether the server's /dev/shm holds more than the memory the server may use,
// the smaller of its MemTotal and its cgroup's limit, and, where it does, why a refusal case skips,
// naming the three readings and the smaller of the two.
func (m serverMemory) pastMemory() (why string, past bool) {
	memory, smaller := m.memTotal, "MemTotal"
	cgroup := "none"
	if m.cgroup >= 0 {
		cgroup = strconv.FormatInt(m.cgroup, 10) + " bytes"
		switch {
		case m.cgroup < m.memTotal:
			memory, smaller = m.cgroup, "the cgroup's limit"
		case m.cgroup == m.memTotal:
			smaller = "both, equal"
		}
	}
	if m.shm <= memory {
		return "", false
	}
	return fmt.Sprintf("the server's /dev/shm holds %d bytes, more than the %d bytes of memory the server may use: its MemTotal is %d bytes "+
		"and its cgroup's limit %s, and the smaller is %s. A build's segment past /dev/shm fills that memory first where the kernel commits an "+
		"allocation before it checks the whole of it against the file system's size, as gVisor's tmpfs does a 4 GiB chunk at a time",
		m.shm, memory, m.memTotal, cgroup, smaller), true
}

// TestOnlyASharedMemoryPastTheServersMemorySkipsTheRefusalCases: refusedBuildMemory's skip of a
// /dev/shm past the server's memory holds on the readings of the gVisor builds pod that measured
// it, and on a /dev/shm one byte past the smaller of MemTotal and the cgroup's limit; it does not
// hold on the native class's readings, on a Linux host's default /dev/shm of half its memory with or
// without a cgroup limit, or on a /dev/shm exactly the memory the server may use. A skip names each
// reading and which of MemTotal and the cgroup's limit is the smaller.
func TestOnlyASharedMemoryPastTheServersMemorySkipsTheRefusalCases(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		read    serverMemory
		past    bool
		smaller string
	}{
		{"the native class (build-nosandbox): a 1 GiB /dev/shm under a 3 GiB cgroup", serverMemory{shm: 1 << 30, memTotal: 64818176 << 10, cgroup: 3 << 30}, false, ""},
		{"a Linux host's default /dev/shm, half its memory, with no cgroup limit", serverMemory{shm: 8 << 30, memTotal: 16 << 30, cgroup: -1}, false, ""},
		{"a Linux host's default /dev/shm under a cgroup v1 with no limit", serverMemory{shm: 8 << 30, memTotal: 16 << 30, cgroup: 9223372036854771712}, false, ""},
		{"a /dev/shm exactly the cgroup's limit", serverMemory{shm: 3 << 30, memTotal: 16 << 30, cgroup: 3 << 30}, false, ""},
		{"a /dev/shm one byte past the cgroup's limit", serverMemory{shm: 3<<30 + 1, memTotal: 16 << 30, cgroup: 3 << 30}, true, "the cgroup's limit"},
		{"a /dev/shm one byte past MemTotal, with no cgroup limit", serverMemory{shm: 16<<30 + 1, memTotal: 16 << 30, cgroup: -1}, true, "MemTotal"},
		{"the gVisor builds pod: /dev/shm with no size given, MemTotal and the cgroup's limit both 7.5 GiB", serverMemory{shm: 16300646400, memTotal: 8053063680, cgroup: 8053063680}, true, "both, equal"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			why, past := row.read.pastMemory()
			if past != row.past {
				t.Fatalf("pastMemory(%+v) = %t, %q, want %t", row.read, past, why, row.past)
			}
			if !past {
				return
			}
			for _, want := range []string{strconv.FormatInt(row.read.shm, 10), strconv.FormatInt(row.read.memTotal, 10), "the smaller is " + row.smaller + "."} {
				if !strings.Contains(why, want) {
					t.Errorf("the skip reads %q, want it to name %q", why, want)
				}
			}
			if row.read.cgroup >= 0 && !strings.Contains(why, strconv.FormatInt(row.read.cgroup, 10)+" bytes") {
				t.Errorf("the skip reads %q, want it to name the cgroup's limit, %d bytes", why, row.read.cgroup)
			}
		})
	}
}

// TestASharedMemoryRefusalIsAFailureRetried (cf-rebuild o): a rebuild with two workers and more
// build memory than the server's /dev/shm holds (refusedBuildMemory) asks for a shared-memory
// segment PostgreSQL cannot allocate, which it refuses with SQLSTATE 53100: its line reads failure
// with that SQLSTATE; the next pass, paused, drops its invalid _ccnew; and a later pass tries the
// same graph again with two workers.
func TestASharedMemoryRefusalIsAFailureRetried(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	memory := h.refusedBuildMemory()
	h.upkeep = h.buildWith(Config{Tables: named(t, "public.shm"), BuildMemory: memory, BuildWorkers: 2})
	h.graphTable("shm", true, "all")
	h.exec(`insert into shm (kind, embedding) select 'b', array[random(), random(), random()]::vector from generate_series(1, 200)`)
	h.exec(`alter table shm set (parallel_workers = 2)`)
	h.passAndSettle()
	ended := h.linesWhere(LineRebuild, "index", "public.shm_all")
	if len(ended) != 1 {
		t.Fatalf("the rebuild logged %q, want one line", ended)
	}
	if h.field(ended[0], "outcome") == string(OutcomeCompleted) {
		t.Fatalf("the rebuild with 2 workers and %s of build memory completed, though the server's /dev/shm is smaller than its segment: %s", memory, ended[0])
	}
	if h.field(ended[0], "outcome") != string(OutcomeFailure) || h.field(ended[0], "sqlstate") != "53100" {
		t.Fatalf("the rebuild logged %q, want a failure with SQLSTATE 53100", ended[0])
	}
	h.exec(`update index_upkeep_state set paused = true`)
	h.passAndSettle()
	if left := h.invalidLeftovers("shm"); len(left) != 0 {
		t.Fatalf("after the next pass the invalid leftovers %q remain, want none", left)
	}
	h.exec(`update index_upkeep_state set paused = false`)
	h.passAndSettle()
	starts := h.linesWhere(LineStarted, "index", "public.shm_all")
	if len(starts) != 2 || h.field(starts[1], "workers") != "2" {
		t.Errorf("the starts of public.shm_all are %q, want a second with two workers", starts)
	}
}

// TestABuildWithNoWorkersAndTheSameMemoryCompletes: the control of
// TestASharedMemoryRefusalIsAFailureRetried, the same table with no build workers and the same build
// memory, more than the server's /dev/shm holds, completes: a build with no workers asks for no
// shared-memory segment.
func TestABuildWithNoWorkersAndTheSameMemoryCompletes(t *testing.T) {
	t.Parallel()
	h := newHarness(t, Config{})
	h.upkeep = h.buildWith(Config{Tables: named(t, "public.serial"), BuildMemory: h.refusedBuildMemory()})
	h.graphTable("serial", true, "all")
	h.exec(`insert into serial (kind, embedding) select 'b', array[random(), random(), random()]::vector from generate_series(1, 200)`)
	h.exec(`alter table serial set (parallel_workers = 2)`)
	h.passAndSettle()
	ended := h.linesWhere(LineRebuild, "index", "public.serial_all")
	if len(ended) != 1 || h.field(ended[0], "outcome") != string(OutcomeCompleted) || h.field(ended[0], "workers") != "0" {
		t.Fatalf("the rebuild with no workers logged %q, want one completed line with workers 0", ended)
	}
}
