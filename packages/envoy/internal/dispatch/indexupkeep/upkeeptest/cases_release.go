package upkeeptest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/hnswfreeze"
	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// The lock watch's interval for each waiter of case g: a 25th of the wait's lock_timeout
// (pgmigrate.watchInterval), 80 ms for a migration's first lock, 200 ms for its statements, and
// 12 s for a concurrent build or drop at pgmigrate.IndexBuildLockTimeout.
const (
	migrationWatch = 200 * time.Millisecond
	buildWatch     = pgmigrate.IndexBuildLockTimeout / 25
)

// gaveWay is every give-way of the harness's own store and every gave-way line of the processes,
// as one list of lines.
func (h Harness) gaveWay(processes ...Process) []Line {
	var lines []Line
	for _, p := range processes {
		lines = append(lines, Lines(p.Logs(), indexupkeep.LineGaveWay, "")...)
	}
	if h.GaveWays != nil {
		for _, g := range h.GaveWays() {
			lines = append(lines, Line(fmt.Sprintf("msg=%q pid=%d application=%s to=%q lock=%q", indexupkeep.LineGaveWay,
				g.PID, g.Application, g.Waiter, g.Lock)))
		}
	}
	return lines
}

// caseG: give-way.
func (h Harness) caseG(ctx context.Context) (err error) {
	if h.GaveWays == nil {
		return errors.New("case g needs the harness's store to record its give-ways")
	}
	t := table{name: "g_t", hnsw: 2, btree: 1, rows: 20000, optionOff: true}
	// g_s's partial graph of wide vectors takes long to build: a REINDEX holds its snapshot through
	// the build, and every other concurrent build of the database waits for a REINDEX of a partial
	// index that holds one.
	s := table{name: "g_s", hnsw: 2, rows: 40000, optionOff: true, dims: 384}
	for _, x := range []table{t, s} {
		if err = h.makeTable(ctx, x); err != nil {
			return err
		}
	}
	name := qualified(t.name)
	retired := t.name + "_b1"
	evidence := map[string]any{}
	// The cycle's cleanup, after the rebuild arms, runs slowly enough for a release to meet it; a
	// vacuum's cost settings do not slow a rebuild.
	if err = h.slowVacuums(ctx, true); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, h.slowVacuums(context.WithoutCancel(ctx), false)) }()
	p, err := h.start("g", name, map[string]string{"DISPATCH_TEST_INDEX_UPKEEP_RETIRED": qualified(retired)})
	if err != nil {
		return err
	}
	defer stopped(&err, p)
	// releaseArm holds the rebuild, runs waiter, and judges that the rebuild ended cancelled within
	// one watch interval, that waiter finished, that the canceller recorded the give-way of the
	// rebuild's backend after the arm began (gaveWay holds every earlier arm's too), and that the
	// next pass leaves no leftover. Where phase is set, waiter starts once the rebuild reports it: the
	// retired drop's, at its wait for old snapshots, which the held snapshot keeps, so the drop is no
	// transaction that wait outlasts (deadlockArm drives that case). The migration's starts at once,
	// with the rebuild held at its wait for the writer's open transaction: a migration's watch reads
	// every 200 ms, before any deadlock check. The held rebuild is whichever graph the cycle runs
	// then, read from its start line by its backend: after an earlier arm the cycle may have rebuilt
	// one graph and gone on to the next.
	releaseArm := func(label string, interval time.Duration, phase string, waiter func() (time.Duration, error)) error {
		release, err := h.holdSnapshot(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = ignoreDone(release()) }()
		mark, seen := from(p), len(h.gaveWay())
		pid, err := h.backendOf(ctx, storeReindex, t.name)
		if err != nil {
			return err
		}
		index, err := h.startedIndex(ctx, p, name, pid)
		if err != nil {
			return err
		}
		if phase != "" {
			phaseCtx, cancelPhase := bounded(ctx, 2*time.Minute)
			err = h.atPhase(phaseCtx, pid, phase)
			cancelPhase()
			if err != nil {
				return err
			}
		}
		waited, waiterErr := waiter()
		endCtx, cancel := bounded(ctx, interval+2*time.Minute)
		defer cancel()
		ended, err := h.endLine(endCtx, p, mark, name, index)
		if err != nil {
			return failed("release_first", "%s: %v; the waiter ended %v after %s", label, err, waiterErr, waited)
		}
		atEnd, err := h.leftovers(ctx, name, []string{unqualified(index)})
		if err != nil {
			return err
		}
		if err = judgeReleaseFirst(waited, interval, waiterErr, ended, h.gaveWay()[seen:], pid); err != nil {
			return err
		}
		if err = release(); err != nil {
			return err
		}
		if err = h.waitNoLeftover(ctx, p, mark, name, []string{unqualified(index)}, atEnd); err != nil {
			return err
		}
		evidence[label] = map[string]any{"index": index, "waited_seconds": waited.Seconds(), "ended": ended}
		return nil
	}
	// A release's migration that alters the table, through the migration runner's watched path, while
	// another program's transaction holds a write lock the migration also waits for: the watch
	// cancels the rebuild and never that transaction, which commits.
	writer, err := h.DB.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = writer.Rollback(context.Background()) }()
	var writerPID int32
	if err = writer.QueryRow(ctx, `select pg_catalog.pg_backend_pid()`).Scan(&writerPID); err != nil {
		return err
	}
	if _, err = writer.Exec(ctx, `insert into `+name+` (id, kind, embedding) values (-1, 'out', '[1,0,0]')`); err != nil {
		return err
	}
	var commitErr error
	if err = releaseArm("migration", migrationWatch, "", func() (time.Duration, error) {
		migrated := make(chan error, 1)
		var took time.Duration
		go func() {
			var err error
			took, err = h.migrate(ctx, "g_alter.up.sql", `alter table `+name+` add column g_migrated integer`)
			migrated <- err
		}()
		// Once the rebuild has given way, the writer commits; the migration waited for both.
		cancelledCtx, cancel := bounded(ctx, 3*time.Minute)
		defer cancel()
		_, waitErr := h.waitLine(cancelledCtx, "the rebuild's end under the migration", p, 0, indexupkeep.LineRebuild, name,
			field("outcome", string(indexupkeep.OutcomeCancelled)))
		commitErr = writer.Commit(ctx)
		err := <-migrated
		return took, errors.Join(err, waitErr)
	}); err != nil {
		return err
	}
	if err = judgeForeignLockKept(commitErr, h.gaveWay(p), writerPID); err != nil {
		return err
	}
	// The drop of a retired index, through the store's watched drop.
	if err = releaseArm("retired_drop", buildWatch, phaseOldSnapshots, func() (time.Duration, error) { return h.dropRetired(ctx, retired) }); err != nil {
		return err
	}
	mark := from(p)
	if _, err = h.waitLine(ctx, "the cycle's cleanup start", p, 0, indexupkeep.LineStarted, name,
		field("statement", string(indexupkeep.StatementCleanup))); err != nil {
		return err
	}
	cleanupPID, err := h.backendOf(ctx, storeCleanup, t.name)
	if err != nil {
		return err
	}
	// The running cleanup keeps the slow cost it started with; the one the next pass starts after
	// the give-way runs at the database's ordinary cost.
	if err = h.slowVacuums(ctx, false); err != nil {
		return err
	}
	seen := len(h.gaveWay())
	migrated, migrateErr := h.migrate(ctx, "g_alter_cleanup.up.sql", `alter table `+name+` add column g_cleanup integer`)
	cleanupCtx, cancelCleanup := bounded(ctx, 5*time.Minute)
	defer cancelCleanup()
	cleanupEnd, err := h.endLine(cleanupCtx, p, 0, name, "")
	if err != nil {
		return failed("release_first", "cleanup: %v", err)
	}
	if err = judgeReleaseFirst(migrated, migrationWatch, migrateErr, cleanupEnd, h.gaveWay()[seen:], cleanupPID); err != nil {
		return err
	}
	evidence["cleanup"] = map[string]any{"waited_seconds": migrated.Seconds(), "ended": cleanupEnd}
	// After three give-ways in a row and no further release, the cycle completes.
	if _, err = h.waitLine(cleanupCtx, "the cycle's cleanup completed", p, mark, indexupkeep.LineCleanup, name,
		field("outcome", string(indexupkeep.OutcomeCompleted))); err != nil {
		return failed("completes_after_give_ways", "%v", err)
	}
	if err = judgeCompletesAfterGiveWays(len(h.gaveWay()), after(p, 0, indexupkeep.LineCleanup, name)); err != nil {
		return err
	}
	for _, kind := range []string{deadlockDrop, deadlockBuild} {
		if err = h.deadlockArm(ctx, p, t, kind, evidence); err != nil {
			return err
		}
	}
	// A rebuild whose server was killed gives way to a migration too: the watch reads the key and
	// the name, never the process. The table grows under the pause, before the snapshot is held, as
	// in case l: grow's ANALYZE would otherwise wait for a rebuild the snapshot holds.
	if err = h.SetPaused(ctx, true); err != nil {
		return err
	}
	if err = h.grow(ctx, t.name, 3, ` where id % 2 = 0`); err != nil {
		return err
	}
	release, err := h.holdSnapshot(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = ignoreDone(release()) }()
	if err = h.SetPaused(ctx, false); err != nil {
		return err
	}
	orphanCtx, cancelOrphan := bounded(ctx, 2*time.Minute)
	defer cancelOrphan()
	pid, err := h.backendOf(orphanCtx, storeReindex, t.name)
	if err != nil {
		return err
	}
	if err = h.atPhase(orphanCtx, pid, phaseOldSnapshots); err != nil {
		return err
	}
	if err = p.Kill(); err != nil {
		return err
	}
	seen = len(h.gaveWay())
	orphanWaited, orphanErr := h.migrate(ctx, "g_alter_orphan.up.sql", `alter table `+name+` add column g_orphan integer`)
	goneErr := h.waitGone(ctx, pid)
	if orphanErr != nil || goneErr != nil || orphanWaited > migrationWatch+10*time.Second || !containsPID(h.gaveWay()[seen:], pid) {
		return failed("release_first", "the killed server's rebuild: the migration ended %v after %s, its backend %v, recorded give-ways %q",
			orphanErr, orphanWaited, goneErr, h.gaveWay()[seen:])
	}
	evidence["orphan"] = map[string]any{"pid": pid, "waited_seconds": orphanWaited.Seconds()}
	if err = release(); err != nil {
		return err
	}
	// The post-boot search-index build wins: a second server boots while g_s's partial graph is being
	// rebuilt, and its concurrent build of a search index waits for that rebuild until its watch
	// cancels it.
	if err = h.searchBuildArm(ctx, s, evidence); err != nil {
		return err
	}
	return h.record("g", evidence)
}

// The two releases deadlockArm starts during a rebuild's build phase: the drop of a retired index,
// through the store's watched drop under the runner's retry (RetryLockTimeouts), and a concurrent
// build of an index of the same table, through the store's watched build path under
// RetryMaintenanceDeadlocks.
const (
	deadlockDrop  = "retired_drop"
	deadlockBuild = "concurrent_build"
)

// deadlockRuns bounds how often deadlockArm runs a release again after a run in which PostgreSQL
// ended the rebuild, not the release, or neither.
const deadlockRuns = 3

// deadlockArm is case g's deadlock arm for one release, kind. A release that starts during the
// rebuild's build waits for the rebuild's table lock, and is among the transactions the rebuild's
// later wait for old snapshots must outlast. PostgreSQL's deadlock check ends one of the two with
// SQLSTATE 40P01: the release where the rebuild reaches that wait within deadlock_timeout (1 s) of
// the release's own wait, before the release's lock watch's first reading, one 25th of
// IndexBuildLockTimeout into its wait; the rebuild where it reaches it later. So two writers hold the
// rebuild in turn, at its waits for the table's writers before its build and before its validation,
// and the release starts at the second, just before the validation of a small partial graph and the
// wait for old snapshots after it. The release tries again; a reader keeps the rebuild at a later
// wait (deadlockRun), so the retry waits for the rebuild's lock under the lock watch, whose give-way
// then cancels the rebuild. Each run records which statement got the 40P01, and only a run in which
// the release got
// it is judged; a run in which PostgreSQL ended the rebuild instead, or neither, runs again, up to
// deadlockRuns runs.
func (h Harness) deadlockArm(ctx context.Context, p Process, t table, kind string, evidence map[string]any) error {
	var runs []map[string]any
	for run := 1; run <= deadlockRuns; run++ {
		record, counted, err := h.deadlockRun(ctx, p, t, kind, run)
		runs = append(runs, record)
		evidence["deadlock_"+kind] = runs
		if err != nil || counted {
			return err
		}
	}
	return fmt.Errorf("case g's %s arm: PostgreSQL ended no release with SQLSTATE 40P01 in %d runs: %v", kind, deadlockRuns, runs)
}

// deadlockRun is one run of deadlockArm. It answers what it recorded, whether the run counts (the
// release got the 40P01) and the judgement of a run that counts.
func (h Harness) deadlockRun(ctx context.Context, p Process, t table, kind string, run int) (record map[string]any, counted bool, err error) {
	name := qualified(t.name)
	target := fmt.Sprintf("%s_deadlock_%d", t.name, run)
	record = map[string]any{"run": run, "release": kind, "target": target}
	// The table grows under the pause, before the snapshot is held, as in case l, once no rebuild of
	// an earlier run runs on; the index the drop removes is made then too, since a plain CREATE INDEX
	// waits for a running rebuild's lock.
	if err = h.SetPaused(ctx, true); err != nil {
		return record, false, err
	}
	quietCtx, cancelQuiet := bounded(ctx, 2*time.Minute)
	err = h.wait(quietCtx, "no rebuild on "+name, func() (bool, error) {
		var running bool
		err := h.DB.Pool.QueryRow(quietCtx, `select exists (select from pg_catalog.pg_stat_activity
			where application_name = $1 and state = 'active' and query like '%' || $2 || '%')`, storeReindex, t.name).Scan(&running)
		return !running, err
	})
	cancelQuiet()
	if err != nil {
		return record, false, err
	}
	if kind == deadlockDrop {
		if err = h.exec(ctx, `create index `+target+` on `+name+` (id)`); err != nil {
			return record, false, err
		}
	}
	// Four rounds over half of g_t's 20,000 rows add 40,000 elements to the whole-table graph just
	// rebuilt, three times its population, so the cycle is due again whatever an earlier run left;
	// three rounds over a third of the rows left it below twice its size.
	if err = h.grow(ctx, t.name, 4, ` where id % 2 = 0`); err != nil {
		return record, false, err
	}
	// No snapshot of the harness's is held: a REINDEX waits for its older transactions one after
	// another, in the server's order of backends, and one it waited for first would keep it from the
	// release's, so no cycle would form. A reader instead holds the rebuild after that wait, at its
	// wait for readers before it marks the old index dead: READ COMMITTED and idle, it holds ACCESS
	// SHARE on the table and no snapshot, so no wait for old snapshots counts it. The release's retry
	// then waits for the rebuild's lock under its watch, which cancels the rebuild.
	reader, err := h.DB.Pool.Begin(ctx)
	if err != nil {
		return record, false, err
	}
	defer func() { _ = reader.Rollback(context.Background()) }()
	if _, err = reader.Exec(ctx, `select 1 from `+name+` limit 1`); err != nil {
		return record, false, err
	}
	writer, err := h.DB.Pool.Begin(ctx)
	if err != nil {
		return record, false, err
	}
	defer func() { _ = writer.Rollback(context.Background()) }()
	if _, err = writer.Exec(ctx, `insert into `+name+` (id, kind, embedding) values (-3, 'out', '[1,0,0]')`); err != nil {
		return record, false, err
	}
	mark := from(p)
	if err = h.SetPaused(ctx, false); err != nil {
		return record, false, err
	}
	armCtx, cancel := bounded(ctx, 5*time.Minute)
	defer cancel()
	pid, err := h.backendOf(armCtx, storeReindex, t.name)
	if err != nil {
		return record, false, err
	}
	index, err := h.startedIndex(armCtx, p, name, pid)
	if err != nil {
		return record, false, err
	}
	record["index"] = index
	if err = h.atPhase(armCtx, pid, phaseWritersBeforeBuild); err != nil {
		return record, false, err
	}
	// The second writer begins while the rebuild waits for the first, so the rebuild's wait before
	// its build does not hold it, and its wait before validation does.
	second, err := h.DB.Pool.Begin(armCtx)
	if err != nil {
		return record, false, err
	}
	defer func() { _ = second.Rollback(context.Background()) }()
	if _, err = second.Exec(armCtx, `insert into `+name+` (id, kind, embedding) values (-4, 'out', '[1,0,0]')`); err != nil {
		return record, false, err
	}
	if err = writer.Commit(armCtx); err != nil {
		return record, false, err
	}
	if err = h.atPhase(armCtx, pid, phaseWritersBeforeValidation); err != nil {
		return record, false, err
	}
	attempts := make(chan error, 64)
	done := make(chan error, 1)
	started := time.Now()
	go func() { done <- h.deadlockRelease(armCtx, kind, t.name, target, attempts) }()
	waitErr := h.wait(armCtx, "the release's wait for "+name, func() (bool, error) {
		var waiting bool
		err := h.DB.Pool.QueryRow(armCtx, `select exists (select from pg_catalog.pg_locks
			where relation = $1::regclass and not granted and mode = 'ShareUpdateExclusiveLock' and pid <> $2)`, name, pid).Scan(&waiting)
		return waiting, err
	})
	commitErr := second.Commit(armCtx)
	// The reader ends once the rebuild has ended, or the release has: a drop's retry waits for it too
	// once it has the table's lock.
	var releaseErr error
	released := false
	endedErr := h.wait(armCtx, "the rebuild's end of "+index+" or the release's", func() (bool, error) {
		select {
		case releaseErr = <-done:
			released = true
			return true, nil
		default:
		}
		return slices.ContainsFunc(after(p, mark, indexupkeep.LineRebuild, name), func(l Line) bool { return l.Field("index") == index }), nil
	})
	readerErr := reader.Commit(armCtx)
	if !released {
		releaseErr = <-done
	}
	close(attempts)
	var each []error
	for e := range attempts {
		each = append(each, e)
	}
	ended, endErr := h.endLine(armCtx, p, mark, name, index)
	endErr = errors.Join(endErr, endedErr, readerErr)
	releaseDeadlock := len(each) > 0 && isDeadlock(each[0])
	rebuildDeadlock := ended.Field("sqlstate") == "40P01"
	record["release_seconds"] = time.Since(started).Seconds()
	record["release_attempts"] = len(each)
	record["release_error"] = fmt.Sprint(releaseErr)
	record["release_got_40P01"] = releaseDeadlock
	record["rebuild_got_40P01"] = rebuildDeadlock
	record["ended"] = ended
	if releaseDeadlock || errors.Join(waitErr, commitErr, endErr) != nil {
		if err = judgeReleaseAfterDeadlock(errors.Join(releaseErr, waitErr, commitErr, endErr), ended, h.gaveWay(), pid); err != nil {
			return record, true, err
		}
	}
	atEnd, err := h.leftovers(ctx, name, []string{unqualified(index)})
	if err != nil {
		return record, releaseDeadlock, err
	}
	return record, releaseDeadlock, h.waitNoLeftover(ctx, p, mark, name, []string{unqualified(index)}, atEnd)
}

// deadlockRelease runs deadlockArm's release of kind on target, an index of table, through the
// store's own watched path under the retry the store runs it with, and sends each attempt's error
// to attempts, in order.
func (h Harness) deadlockRelease(ctx context.Context, kind, table, target string, attempts chan<- error) error {
	locking := h.DB.IndexBuildLocking()
	attempt := func(statement func(context.Context, *pgx.Conn) error) func(context.Context) error {
		return func(ctx context.Context) error {
			conn, err := h.DB.Pool.Acquire(ctx)
			if err == nil {
				err = statement(ctx, conn.Conn())
				conn.Release()
			}
			attempts <- err
			return err
		}
	}
	if kind == deadlockDrop {
		drop := pgmigrate.IndexDrop{Name: "retire " + target, Schema: schema, Index: target}
		return locking.RetryLockTimeouts(ctx, drop.Name, attempt(func(ctx context.Context, conn *pgx.Conn) error {
			return locking.ExecIndexDrop(ctx, conn, drop, nil)
		}))
	}
	build := pgmigrate.IndexBuild{Name: "build " + target, Schema: schema, Table: table, Index: target, Definition: "(id)"}
	return locking.RetryMaintenanceDeadlocks(ctx, build.Name, attempt(func(ctx context.Context, conn *pgx.Conn) error {
		return locking.ExecIndexBuildOutlivingCancel(ctx, conn, build, nil, nil)
	}))
}

// isDeadlock reports whether err carries PostgreSQL's SQLSTATE 40P01.
func isDeadlock(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "40P01"
}

// searchBuildArm is case g's search-index arm, on a server that names s alone.
func (h Harness) searchBuildArm(ctx context.Context, s table, evidence map[string]any) (err error) {
	name := qualified(s.name)
	partial := s.name + "_h2"
	// A build memory of 1 MB holds no graph, so the partial graph's rebuild inserts on disk and runs
	// well past one 12 s watch interval of the booted server's build, which waits for it.
	p, err := h.start("g-search", name, map[string]string{"DISPATCH_INDEX_UPKEEP_BUILD_MEMORY": "1MB"})
	if err != nil {
		return err
	}
	defer stopped(&err, p)
	startLine, err := h.waitLine(ctx, "the partial graph's rebuild start", p, 0, indexupkeep.LineStarted, name, field("index", qualified(partial)))
	if err != nil {
		return err
	}
	pid, err := strconv.ParseInt(startLine.Field("backend"), 10, 32)
	if err != nil {
		return fmt.Errorf("the partial graph's start line names no backend: %s", startLine)
	}
	// The search index goes once the rebuild runs, so the booted server is the one that builds it:
	// a server builds every missing search index at its boot, the arm's own server too.
	if err = h.exec(ctx, `drop index if exists public.search_items_kind_written_at`); err != nil {
		return err
	}
	started := time.Now()
	booted, bootErr := h.start("g-boot", "", nil)
	if bootErr == nil {
		defer stopped(&err, booted)
	}
	// The booted server's build waits for the rebuild from its start, and its watch cancels it at
	// its first reading, one interval later: the rebuild's end is timed from the boot.
	endCtx, cancel := bounded(ctx, buildWatch+3*time.Minute)
	defer cancel()
	ended, err := h.endLine(endCtx, p, 0, name, qualified(partial))
	if err != nil {
		return failed("release_first", "search build: %v", err)
	}
	waited := time.Since(started)
	var bootLines []Line
	if bootErr == nil {
		bootLines = Lines(booted.Logs(), indexupkeep.LineGaveWay, "")
	}
	readyErr := h.wait(endCtx, "the booted server's search indexes built", func() (bool, error) { return store.SearchIndexesReady(ctx, h.DB.Pool) })
	if err = judgeReleaseFirst(waited, buildWatch+20*time.Second, errors.Join(bootErr, readyErr), ended, bootLines, int32(pid)); err != nil {
		return err
	}
	evidence["search_build"] = map[string]any{"seconds_to_end": waited.Seconds(), "ended": ended}
	return nil
}

func containsPID(lines []Line, pid int32) bool {
	for _, l := range lines {
		if l.Field("pid") == fmt.Sprint(pid) {
			return true
		}
	}
	return false
}

// caseH: near the freeze limit.
func (h Harness) caseH(ctx context.Context) (err error) {
	t := table{name: "h_t", hnsw: 1, rows: 400, optionOff: true}
	if err = h.makeTable(ctx, t); err != nil {
		return err
	}
	name := qualified(t.name)
	index := qualified(t.hnswNames()[0])
	oldest, err := hnswfreeze.Oldest(ctx, h.DB.Pool)
	if err != nil {
		return err
	}
	// The near-limit bound and the freeze's threshold both sit 20000 transaction IDs above the
	// oldest relation's age now, so nothing passes them until the harness assigns 30000.
	bound := oldest.Age + 20000
	release, err := h.holdSnapshot(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = ignoreDone(release()) }()
	p, err := h.start("h", name, map[string]string{
		"DISPATCH_TEST_INDEX_UPKEEP_NEAR_LIMIT": fmt.Sprint(bound),
		"DISPATCH_TEST_HNSW_FREEZE_THRESHOLD":   fmt.Sprint(bound),
		"DISPATCH_TEST_HNSW_FREEZE_INTERVAL":    "1s",
	})
	if err != nil {
		return err
	}
	defer stopped(&err, p)
	if _, err = h.backendOf(ctx, storeReindex, t.name); err != nil {
		return err
	}
	if err = h.consumeXIDs(ctx, 30000); err != nil {
		return err
	}
	past, err := hnswfreeze.Oldest(ctx, h.DB.Pool)
	if err != nil {
		return err
	}
	if past.Age < bound {
		return fmt.Errorf("the oldest relation's age %d did not reach the bound %d", past.Age, bound)
	}
	// The advance the case judges is the one the give-way lets the freeze make, so the relation's
	// frozen transaction id is read before the cancel: a vacuum freezes nothing a snapshot still
	// sees, so while the rebuild holds its own the freeze gets no further than that, and once the
	// rebuild is cancelled it gets as far as the harness's held snapshot, which it reaches within a
	// pass. The release that follows lets the next freeze pass go further still, which this case
	// does not wait for: the oldest age after the first advance is what the case consumed, and the
	// threshold it set is the age the database already carried plus that, so a later pass may have
	// nothing above the threshold to do.
	frozenBefore, err := h.relfrozenxid(ctx, past.Name)
	if err != nil {
		return err
	}
	mark := from(p)
	ended, err := h.endLine(ctx, p, mark, name, index)
	if err != nil {
		return failed("freezing_cancel", "%v", err)
	}
	if n := passes(p, mark); n > 2 {
		return failed("freezing_cancel", "the rebuild ended %d passes after the bound was reached, not within one", n)
	}
	atEnd, err := h.leftovers(ctx, name, t.hnswNames())
	if err != nil {
		return err
	}
	var frozenAfter string
	freezeCtx, cancel := bounded(ctx, 3*time.Minute)
	defer cancel()
	err = h.wait(freezeCtx, "the freeze to advance "+past.Name, func() (bool, error) {
		var err error
		frozenAfter, err = h.relfrozenxid(ctx, past.Name)
		return frozenAfter != frozenBefore, err
	})
	if judged := judgeFreezingCancel(ended, h.gaveWay(p), frozenBefore, frozenAfter); judged != nil {
		return errors.Join(judged, err)
	}
	if err = release(); err != nil {
		return err
	}
	if err = h.waitNoLeftover(ctx, p, mark, name, t.hnswNames(), atEnd); err != nil {
		return err
	}
	return h.record("h", map[string]any{"bound": bound, "relation": past.Name, "ended": ended,
		"relfrozenxid_before": frozenBefore, "relfrozenxid_after": frozenAfter})
}

func (h Harness) relfrozenxid(ctx context.Context, relation string) (string, error) {
	var value string
	err := h.DB.Pool.QueryRow(ctx, `select relfrozenxid::text from pg_catalog.pg_class where oid = $1::regclass`, relation).Scan(&value)
	return value, err
}

// caseK: one at a time.
func (h Harness) caseK(ctx context.Context) (err error) {
	a := table{name: "k_a", hnsw: 2, btree: 1, rows: 20000, optionOff: true}
	b := table{name: "k_b", hnsw: 2, btree: 1, rows: 20000, optionOff: true}
	for _, t := range []table{a, b} {
		if err = h.makeTable(ctx, t); err != nil {
			return err
		}
	}
	if err = h.slowVacuums(ctx, true); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, h.slowVacuums(context.WithoutCancel(ctx), false)) }()
	tables := qualified(a.name) + "," + qualified(b.name)
	release, err := h.holdSnapshot(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = ignoreDone(release()) }()
	first, err := h.start("k-first", tables, nil)
	if err != nil {
		return err
	}
	defer stopped(&err, first)
	second, err := h.start("k-second", tables, nil)
	if err != nil {
		return err
	}
	defer stopped(&err, second)
	var samples [][]Running
	sample := func() error {
		r, err := h.running(ctx)
		if err == nil {
			samples = append(samples, r)
		}
		return err
	}
	// While the first rebuild is held, a third process freezes every table it may vacuum: another
	// table's freeze beside the rebuild.
	if _, err = h.backendOf(ctx, storeReindex, "k_"); err != nil {
		return err
	}
	freezer, err := h.start("k-freezer", "", map[string]string{"DISPATCH_TEST_HNSW_FREEZE_THRESHOLD": "1", "DISPATCH_TEST_HNSW_FREEZE_INTERVAL": "1s"})
	if err != nil {
		return err
	}
	var beside [][]Running
	waitCtx, cancel := bounded(ctx, 2*time.Minute)
	err = h.wait(waitCtx, "a freeze beside the rebuild", func() (bool, error) {
		if err := sample(); err != nil {
			return false, err
		}
		var kept []Running
		for _, r := range samples[len(samples)-1] {
			// A freeze of a table under rebuild waits for its lock: only another table's counts.
			if r.Application == storeFreeze && (strings.Contains(r.Table, "k_a") || strings.Contains(r.Table, "k_b")) {
				continue
			}
			kept = append(kept, r)
		}
		beside = append(beside, kept)
		return judgeFreezeBeside(beside[len(beside)-1:]) == nil, nil
	})
	cancel()
	err = errors.Join(err, freezer.Stop())
	if judged := judgeFreezeBeside(beside); judged != nil {
		return errors.Join(judged, err)
	}
	if err = release(); err != nil {
		return err
	}
	// Then both tables' cycles run to their cleanups, the two processes taking turns.
	done := func() bool {
		completed := 0
		for _, t := range []string{a.name, b.name} {
			for _, p := range []Process{first, second} {
				if len(Lines(p.Logs(), indexupkeep.LineCleanup, qualified(t))) > 0 {
					completed++
					break
				}
			}
		}
		return completed == 2
	}
	if err = h.wait(ctx, "both cycles' cleanups", func() (bool, error) { return done(), sample() }); err != nil {
		return err
	}
	if err = judgeOneAtATime(samples); err != nil {
		return err
	}
	return h.record("k", map[string]any{"samples": len(samples)})
}
