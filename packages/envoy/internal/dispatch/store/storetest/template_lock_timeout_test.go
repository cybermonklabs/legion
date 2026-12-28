package storetest

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestATemplateBuildWaitsOutALockHolderPastTheRunnersAttempts checks the build's lock_timeout
// (templateBounds, testdb.LockTimeoutUntil): a lock held past production's lock_timeout, but less
// than the give-up, is waited out in one wait, and the run passes; at production's value the
// runner ends each wait after 5 s and waits again, within its retry budget. The work after that
// wait must still pass, so the one-wait case applies two more embedded migrations and then a
// concurrent index build, for which the runner sets and restores its session's settings. A holder
// that never lets go fails the build at the give-up, with an error that names it: the build's
// statement_timeout, testwait.CleanupShare later, ends no such wait first. The test cannot wait for
// its own binary's give-up, so that case gives the clock, the lock_timeout, the statement_timeout
// and the retry budget one give-up a few seconds ahead, as the build gives them the binary's.
func TestATemplateBuildWaitsOutALockHolderPastTheRunnersAttempts(t *testing.T) {
	t.Parallel()
	t.Run("one wait outlasts production attempts", func(t *testing.T) {
		t.Parallel()
		const hold = 23 * time.Second
		if hold <= pgmigrate.LockTimeout {
			t.Fatalf("the holder releases after %s of waiting, which does not outlast production's lock_timeout of %s", hold, pgmigrate.LockTimeout)
		}
		ctx, cancel := context.WithCancel(testwait.Context(t))
		defer cancel()
		database, holder, _ := holdAsksForTemplateBuild(t, ctx)
		set := fstest.MapFS{"migrations/0005_after_the_wait.up.sql": {Data: []byte("-- pgmigrate:non-transactional\ncreate index concurrently if not exists events_after_the_wait on events (id);")}}
		for _, name := range []string{
			"migrations/0001_init.up.sql", "migrations/0002_ask_custom.up.sql",
			"migrations/0003_events_unpublished_all.up.sql", "migrations/0004_events_backfill_published.up.sql",
		} {
			text, err := fs.ReadFile(store.Migrations(), name)
			if err != nil {
				t.Fatalf("read the embedded migration: %v", err)
			}
			set[name] = &fstest.MapFile{Data: text}
		}
		end, bounded := testwait.GiveUpAt(t)
		c := templateClock(end, bounded)
		lockTimeout, statementTimeout := templateBounds(end, bounded)
		result := make(chan error, 1)
		go func() { result <- database.MigrateSetOn(ctx, set, c, lockTimeout, statementTimeout) }()

		type lockWait struct {
			pid     uint32
			started time.Time
			elapsed time.Duration
		}
		var first lockWait
		last := testwait.Until(t, fmt.Sprintf("one template migration lock wait on asks to exceed %s", hold), func() (lockWait, bool) {
			// Keep the holder in place if a wait ends early. The runner can exhaust its retries
			// and report the cause, but no retry can count toward the original wait's age.
			select {
			case err := <-result:
				t.Fatalf("template build returned before one wait on asks exceeded %s: %v", hold, err)
			default:
			}
			var wait lockWait
			err := database.Pool.QueryRow(ctx, `
				select pid, waitstart, clock_timestamp() - waitstart from pg_locks
				where database = (select oid from pg_database where datname = current_database())
				  and relation = 'asks'::regclass and mode = 'AccessExclusiveLock'
				  and not granted and waitstart is not null`).Scan(&wait.pid, &wait.started, &wait.elapsed)
			if errors.Is(err, pgx.ErrNoRows) {
				return wait, false
			}
			if err != nil {
				t.Fatalf("read the template migration's lock wait on asks: %v", err)
			}
			if first.started.IsZero() {
				first = wait
			}
			return wait, wait.elapsed > hold
		})
		if last.pid != first.pid || !last.started.Equal(first.started) {
			t.Fatalf("the wait on asks changed from pid %d at %v to pid %d at %v before it reached %s", first.pid, first.started, last.pid, last.started, hold)
		}
		if err := holder.Commit(ctx); err != nil {
			t.Fatalf("release the lock on asks: %v", err)
		}
		if err := testwait.Receive(t, "the template build to finish after releasing asks", result); err != nil {
			t.Fatalf("template build after one wait of %s on asks: %v", last.elapsed, err)
		}
		var applied []int64
		if err := database.Pool.QueryRow(ctx, "select array_agg(version order by version) from schema_migrations").Scan(&applied); err != nil {
			t.Fatalf("read the migrations the build recorded: %v", err)
		}
		if want := []int64{1, 2, 3, 4, 5}; !slices.Equal(applied, want) {
			t.Errorf("the build recorded migrations %v; want %v", applied, want)
		}
		var valid bool
		if err := database.Pool.QueryRow(ctx, "select indisvalid from pg_index where indexrelid = to_regclass('events_after_the_wait')").Scan(&valid); err != nil {
			t.Fatalf("read the index the build made after the wait: %v", err)
		}
		if !valid {
			t.Error("the index the build made after the wait is not valid")
		}
	})
	t.Run("a holder that never lets go fails the build at the give-up", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		database, _, pid := holdAsksForTemplateBuild(t, ctx)
		giveUp := time.Now().Add(pgmigrate.LockTimeout + pgmigrate.LockTimeoutRetryPause)
		c := templateClock(giveUp, true)
		lockTimeout, statementTimeout := templateBounds(giveUp, true)
		err := migrateTemplate(ctx, database, c, lockTimeout, statementTimeout)
		// Postgres's lock_timeout, or the run's cut at the same moment (store.Store.MigrateOn), holds
		// the build until the give-up; the runner's own error says that no retry ran after it.
		if returned := time.Now(); returned.Before(giveUp) {
			t.Errorf("template build returned %v before the give-up; want once its one wait ended there", giveUp.Sub(returned))
		}
		if err == nil || !strings.Contains(err.Error(), "after 1 attempt:") {
			t.Errorf("template build with asks still locked returned %v; want its error after one attempt", err)
		}
		var timeout *pgmigrate.LockTimeoutError
		if !errors.As(err, &timeout) {
			t.Fatalf("template build with asks still locked returned %v; want a LockTimeoutError", err)
		}
		if timeout.Timeout != lockTimeout {
			t.Errorf("reported lock timeout = %s; want %s", timeout.Timeout, lockTimeout)
		}
		if timeout.Wait == nil || timeout.Wait.Mode != "AccessExclusiveLock" || timeout.Wait.Object != "asks" ||
			!slices.ContainsFunc(timeout.Wait.Holders, func(holder pgmigrate.Session) bool { return holder.PID == pid }) {
			t.Errorf("template build error does not report the AccessExclusiveLock wait on asks behind pid %d: %v", pid, err)
		}
		// The diagnosis runs past the give-up, on the duration the runner asks (templateClock).
		named := fmt.Sprintf("diagnosis of pid %d", pid)
		if !slices.ContainsFunc(timeout.Diagnoses, func(d string) bool { return strings.HasPrefix(d, named) && !strings.Contains(d, "not collected") }) {
			t.Errorf("template build error holds no diagnosis of pid %d: %q", pid, timeout.Diagnoses)
		}
	})
}

// With a give-up past five minutes, the full template runner applies a migration under exactly
// templateBounds' lock_timeout and statement_timeout, the latter past both the former and
// pgmigrate.MigrationStatementTimeout; concurrent build and drop migrations share the lock bound.
// The store package's
// TestOnBoundsStatementTimeoutEndsAMigrationStatement checks cancellation separately, after
// connection and transaction setup, so a short bound cannot cancel version-table setup.
func TestATemplateBuildRunsStatementsUnderItsConfiguredBounds(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, bounds := traceIndexBounds(t, openEmpty(t))
	giveUp := time.Now().Add(2 * pgmigrate.MigrationStatementTimeout)
	lockTimeout, statementTimeout := templateBounds(giveUp, true)
	if statementTimeout <= lockTimeout || statementTimeout == pgmigrate.IndexBuildStatementTimeout {
		t.Fatalf("the template statement allowance %s must differ from lock_timeout %s and the production DROP default %s", statementTimeout, lockTimeout, pgmigrate.IndexBuildStatementTimeout)
	}
	set := fstest.MapFS{
		"migrations/0001_seen.up.sql": {Data: []byte(`create table seen as select
			(select setting::bigint from pg_settings where name = 'lock_timeout') as lock_ms,
			(select setting::bigint from pg_settings where name = 'statement_timeout') as statement_ms;`)},
		"migrations/0002_build.up.sql": {Data: []byte("-- pgmigrate:non-transactional\ncreate index concurrently if not exists seen_lock_ms on seen (lock_ms);")},
		"migrations/0003_drop.up.sql":  {Data: []byte("-- pgmigrate:non-transactional\ndrop index concurrently if exists seen_lock_ms;")},
	}
	if err := database.MigrateSetOn(ctx, set, templateClock(giveUp, true), lockTimeout, statementTimeout); err != nil {
		t.Fatalf("apply 0001_seen under the build's bounds: %v", err)
	}
	var lockMillis, statementMillis int64
	if err := database.Pool.QueryRow(ctx, "select lock_ms, statement_ms from seen").Scan(&lockMillis, &statementMillis); err != nil {
		t.Fatalf("read the bounds 0001_seen ran under: %v", err)
	}
	if lockMillis != lockTimeout.Milliseconds() || statementMillis != statementTimeout.Milliseconds() {
		t.Errorf("0001_seen ran under lock_timeout %d ms and statement_timeout %d ms; want the build's %d ms and %d ms", lockMillis, statementMillis, lockTimeout.Milliseconds(), statementTimeout.Milliseconds())
	}
	if statementMillis <= pgmigrate.MigrationStatementTimeout.Milliseconds() || statementMillis <= lockMillis {
		t.Errorf("0001_seen ran under statement_timeout %d ms; want more than MigrationStatementTimeout's %d ms and than its lock_timeout's %d ms", statementMillis, pgmigrate.MigrationStatementTimeout.Milliseconds(), lockMillis)
	}
	if bounds.err != nil || len(bounds.rows) != 2 {
		t.Fatalf("read the concurrent build and drop: rows=%+v, read error %v; want both operations", bounds.rows, bounds.err)
	}
	for i, row := range bounds.rows {
		wantStatement := int64(0)
		drop := strings.Contains(row.sql, "drop index concurrently")
		if i == 1 {
			wantStatement = statementTimeout.Milliseconds()
		}
		if drop != (i == 1) || row.lock != lockTimeout.Milliseconds() || row.statement != wantStatement || row.transaction != 0 {
			t.Errorf("concurrent operation %d ran under %+v; want drop=%t, lock_timeout=%dms, statement_timeout=%dms, transaction_timeout=0ms",
				i, row, i == 1, lockTimeout.Milliseconds(), wantStatement)
		}
	}
}

func TestATemplateRetirementUsesItsBoundsWithoutChangingProduction(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, bounds := traceIndexBounds(t, Open(t))
	end := time.Now().Add(2 * pgmigrate.IndexBuildLockTimeout)
	for _, mode := range []string{"template", "unbounded template", "production"} {
		if _, err := database.Pool.Exec(ctx, `create index concurrently embeddings_cosine on public.embeddings
			using hnsw (embedding vector_cosine_ops) where embedding is not null`); err != nil {
			t.Fatalf("%s: rebuild the retired graph: %v", mode, err)
		}
		bounds.rows, bounds.err = nil, nil
		lockTimeout, statementTimeout := pgmigrate.IndexBuildLockTimeout, pgmigrate.IndexBuildStatementTimeout
		var dropped []string
		var err error
		if mode == "production" {
			dropped, err = database.RetireIndexes(ctx)
		} else {
			bounded := mode == "template"
			lockTimeout, statementTimeout = templateBounds(end, bounded)
			if bounded && (statementTimeout <= lockTimeout || statementTimeout == pgmigrate.IndexBuildStatementTimeout) {
				t.Fatalf("template statement allowance %s does not distinguish lock bound %s and production DROP default %s", statementTimeout, lockTimeout, pgmigrate.IndexBuildStatementTimeout)
			}
			dropped, err = database.RetireIndexesOn(ctx, templateClock(end, bounded), lockTimeout, statementTimeout)
		}
		if err != nil || !slices.Equal(dropped, []string{"public.embeddings_cosine"}) {
			t.Fatalf("%s: retirement dropped %q, %v; want [public.embeddings_cosine] and no error", mode, dropped, err)
		}
		if bounds.err != nil || len(bounds.rows) != 1 {
			t.Fatalf("%s: read the retirement DROP: rows=%+v, read error %v; want one drop", mode, bounds.rows, bounds.err)
		}
		row := bounds.rows[0]
		if !strings.HasPrefix(row.sql, "drop index concurrently") || row.lock != lockTimeout.Milliseconds() || row.statement != statementTimeout.Milliseconds() || row.transaction != 0 {
			t.Errorf("%s: retirement ran under %+v; want DROP with lock_timeout=%dms, statement_timeout=%dms, transaction_timeout=0ms",
				mode, row, lockTimeout.Milliseconds(), statementTimeout.Milliseconds())
		}
		var remaining *string
		if err := database.Pool.QueryRow(ctx, "select to_regclass('public.embeddings_cosine')::text").Scan(&remaining); err != nil || remaining != nil {
			t.Errorf("%s: public.embeddings_cosine still resolves to %v, %v", mode, remaining, err)
		}
		t.Logf("%s: retirement read %+v", mode, row)
	}
}

// Read the session's settings immediately before each real CREATE INDEX statement, then build
// again on the original store: the template's copy must not replace production's five-minute
// lock bound or its build settings.
func TestATemplateSearchIndexBuildUsesItsBoundsWithoutChangingProduction(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, bounds := traceIndexBounds(t, Open(t))
	first := store.SearchIndexes()[0]
	giveUp := time.Now().Add(2 * pgmigrate.IndexBuildLockTimeout)
	lockTimeout, statementTimeout := templateBounds(giveUp, true)
	for _, template := range []bool{true, false} {
		if _, err := database.Pool.Exec(ctx, "drop index "+pgx.Identifier{first.Name}.Sanitize()); err != nil {
			t.Fatalf("drop %s before its build: %v", first.Name, err)
		}
		var built []store.SearchIndexBuildResult
		var err error
		wantLock := int64(300000)
		if template {
			built, err = database.BuildSearchIndexesOn(ctx, templateClock(giveUp, true), lockTimeout, statementTimeout)
			wantLock = lockTimeout.Milliseconds()
		} else {
			built, err = database.BuildSearchIndexes(ctx)
		}
		if err != nil || !slices.Equal(built, []store.SearchIndexBuildResult{{Name: first.Name, Outcome: store.SearchIndexBuilt}}) {
			t.Fatalf("build the index with template=%t: built %+v, %v; want %s", template, built, err, first.Name)
		}
		if bounds.err != nil || len(bounds.rows) != 1 {
			t.Fatalf("read the settings of the real index build: rows=%d, %v", len(bounds.rows), bounds.err)
		}
		row := bounds.rows[0]
		lockMillis, statementMillis, transactionMillis := row.lock, row.statement, row.transaction
		bounds.rows = nil
		if lockMillis != wantLock || statementMillis != 0 || transactionMillis != 0 {
			t.Errorf("template=%t: CREATE INDEX ran under lock_timeout=%dms, statement_timeout=%dms, transaction_timeout=%dms; want %dms, 0ms, 0ms",
				template, lockMillis, statementMillis, transactionMillis, wantLock)
		}
		t.Logf("template=%t: CREATE INDEX read lock_timeout=%dms, statement_timeout=%dms, transaction_timeout=%dms", template, lockMillis, statementMillis, transactionMillis)
	}
}

// PostgreSQL's lock timeout runs on the server's clock, not the Go clock. Keep this real wait
// short; a longer give-up also requires observing the same wait past production's five minutes.
func TestATemplateSearchIndexBuildFailsAtItsGiveUpWithItsLockHolder(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := Open(t)
	first := store.SearchIndexes()[0]
	if _, err := database.Pool.Exec(ctx, "drop index "+pgx.Identifier{first.Name}.Sanitize()); err != nil {
		t.Fatalf("drop %s before its blocked build: %v", first.Name, err)
	}
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect the index build's lock holder: %v", err)
	}
	testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })
	holder, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the index build's lock holder: %v", err)
	}
	if _, err := holder.Exec(ctx, "lock table search_items in row exclusive mode"); err != nil {
		t.Fatalf("hold the writer the concurrent index build waits for: %v", err)
	}
	giveUp := time.Now().Add(7 * time.Second)
	lockTimeout, statementTimeout := templateBounds(giveUp, true)
	type answer struct {
		built []store.SearchIndexBuildResult
		err   error
	}
	result := make(chan answer, 1)
	go func() {
		built, err := database.BuildSearchIndexesOn(ctx, templateClock(giveUp, true), lockTimeout, statementTimeout)
		result <- answer{built, err}
	}()
	var backend uint32
	var began time.Time
	var oldest time.Duration
	got := testwait.Until(t, "the template index build's lock wait to reach its give-up", func() (answer, bool) {
		select {
		case got := <-result:
			return got, true
		default:
		}
		var pid uint32
		var started time.Time
		var elapsed time.Duration
		err := database.Pool.QueryRow(ctx, `select l.pid, l.waitstart, clock_timestamp() - l.waitstart
			from pg_locks l join pg_stat_activity a on a.pid = l.pid
			where a.datname = current_database() and a.query = $1 and not l.granted
			  and l.waitstart is not null and $2 = any(pg_blocking_pids(l.pid))`,
			first.Statement, conn.PgConn().PID()).Scan(&pid, &started, &elapsed)
		if errors.Is(err, pgx.ErrNoRows) {
			return answer{}, false
		}
		if err != nil {
			t.Fatalf("read the concurrent index build's queued lock: %v", err)
		}
		if began.IsZero() {
			backend, began = pid, started
		}
		if backend != pid || !began.Equal(started) {
			t.Fatalf("the index build's wait changed from pid %d at %v to pid %d at %v", backend, began, pid, started)
		}
		oldest = max(oldest, elapsed)
		return answer{}, false
	})
	if began.IsZero() {
		t.Errorf("the build returned without an observed wait behind its lock holder: %v", got.err)
	}
	if returned := time.Now(); returned.Before(giveUp) {
		t.Errorf("the index build returned %s before its give-up: %v", giveUp.Sub(returned), got.err)
	}
	var timeout *pgmigrate.LockTimeoutError
	if len(got.built) != 0 || !errors.As(got.err, &timeout) {
		t.Fatalf("the blocked build answered %+v, %v; want no index built and a LockTimeoutError", got.built, got.err)
	}
	if timeout.Timeout != lockTimeout || !timeout.NonTransactional {
		t.Errorf("the error reports Timeout=%s, NonTransactional=%t; want %s, true", timeout.Timeout, timeout.NonTransactional, lockTimeout)
	}
	if timeout.Wait == nil || !slices.ContainsFunc(timeout.Wait.Holders, func(s pgmigrate.Session) bool { return s.PID == conn.PgConn().PID() }) {
		t.Errorf("the error does not name its lock holder pid %d: %v", conn.PgConn().PID(), got.err)
	}
	if lockTimeout > pgmigrate.IndexBuildLockTimeout && oldest <= pgmigrate.IndexBuildLockTimeout {
		t.Errorf("the longest observed continuous wait was %s; want more than production's %s", oldest, pgmigrate.IndexBuildLockTimeout)
	}
	t.Logf("backend %d waited continuously from %v for at least %s behind pid %d; build failed at give-up under lock_timeout=%dms: %v",
		backend, began, oldest, conn.PgConn().PID(), lockTimeout.Milliseconds(), got.err)
}

// The template's partition step ends at the build's give-up, so a slow server cannot make it
// outlive the build, and it still runs where the binary has no give-up. A give-up in the past
// ends the step at once, so the test waits for nothing.
func TestTheTemplatesPartitionStepEndsAtTheBuildsGiveUp(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := Open(t)
	DropTextTreePartition(t, database, pmdoc.DisplayTreeVersion)
	made := func() bool {
		t.Helper()
		partitions, err := store.TextTreePartitions(ctx, database.Pool)
		if err != nil {
			t.Fatalf("read the partitions of text_trees: %v", err)
		}
		return slices.ContainsFunc(partitions, func(p store.TextTreePartition) bool { return p.From == pmdoc.DisplayTreeVersion })
	}
	past := time.Now().Add(-time.Second)
	if err := partitionTemplate(ctx, database, templateClock(past, true), past); !errors.Is(err, context.DeadlineExceeded) || made() {
		t.Errorf("past its give-up the step answered %v (partition made %t), want it ended with no partition made", err, made())
	}
	if err := partitionTemplate(ctx, database, templateClock(time.Time{}, false), time.Time{}); err != nil || !made() {
		t.Errorf("with no give-up the step answered %v (partition made %t), want the partition made", err, made())
	}
}

type indexBuildBounds struct {
	lock, statement, transaction int64
	sql                          string
}

// indexBoundsReader reads on the same idle connection after the build settings are pinned and
// immediately before CREATE/DROP INDEX is sent. Unlike an event trigger, it needs no superuser.
type indexBoundsReader struct {
	rows []indexBuildBounds
	err  error
}

func (r *indexBoundsReader) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.Contains(data.SQL, "create index concurrently") && !strings.Contains(data.SQL, "drop index concurrently") {
		return ctx
	}
	row := indexBuildBounds{sql: data.SQL}
	err := conn.QueryRow(ctx, `select
		max(setting::bigint) filter (where name = 'lock_timeout'),
		max(setting::bigint) filter (where name = 'statement_timeout'),
		max(setting::bigint) filter (where name = 'transaction_timeout')
		from pg_settings where name in ('lock_timeout', 'statement_timeout', 'transaction_timeout')`).
		Scan(&row.lock, &row.statement, &row.transaction)
	if err != nil {
		r.err = errors.Join(r.err, err)
	} else {
		r.rows = append(r.rows, row)
	}
	return ctx
}

func (*indexBoundsReader) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func traceIndexBounds(t testing.TB, database *store.Store) (*store.Store, *indexBoundsReader) {
	t.Helper()
	reader := &indexBoundsReader{}
	return TracedStore(t, database, reader), reader
}

// holdAsksForTemplateBuild answers a store on an empty database (Empty) migrated through version 1,
// a session that holds asks in access share mode in an open transaction, and that session's backend
// pid: version 2 of a template build on the store then waits for that session.
func holdAsksForTemplateBuild(t *testing.T, ctx context.Context) (*store.Store, pgx.Tx, uint32) {
	t.Helper()
	database := openEmpty(t)
	// Version 1 creates asks. Version 2 drops its custom column, which requires an
	// AccessExclusiveLock that conflicts with the holder's ACCESS SHARE lock.
	if err := database.MigrateThrough(ctx, 1); err != nil {
		t.Fatalf("migrate through version 1 for the lock on asks: %v", err)
	}
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect the lock holder for asks: %v", err)
	}
	testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })
	holder, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the lock holder's transaction: %v", err)
	}
	if _, err := holder.Exec(ctx, "lock table asks in access share mode"); err != nil {
		t.Fatalf("lock asks in access share mode: %v", err)
	}
	return database, holder, conn.PgConn().PID()
}

// openEmpty returns a store on a database of its own that carries no migration (Empty), its pool
// closed after t ends.
func openEmpty(t testing.TB) *store.Store {
	t.Helper()
	database, err := store.Open(context.Background(), Empty(t))
	if err != nil {
		t.Fatalf("open a store on the empty database: %v", err)
	}
	testcleanup.Add(t, database.Pool.Close)
	return database
}
