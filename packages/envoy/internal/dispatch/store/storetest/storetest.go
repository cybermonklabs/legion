// Package storetest gives each Postgres-backed Dispatch test its own fully migrated database, and
// waits for backends to queue behind a lock a test holds (WaitForLockWaiters). It is an ordinary
// package rather than a _test.go file so every package whose tests need a Dispatch database can
// import it; Go cannot share test-only code across packages.
//
// Open clones each database from a template migrated once for each Postgres server, set of
// migrations and login, which every test process that runs against that server as that login
// finds and clones. Running every migration in its declared execution mode is most of the
// Postgres work a test would otherwise do, so a package's wall time would scale with its test
// count times the speed of the Postgres it runs against. A clone creates the database and
// disables JIT on one admin connection. Open's template is the server's (serverTemplate): its
// name, dispatch_shared_v1_<16 hex>_<12 hex> (templateName), holds the digest of the embedded
// migration files and of the steps storetest adds to them (templateDigest), and the login's key
// (loginKey), and ends in _no_owable where the template lacks the owable indexes
// (store.WithoutOwableIndexesEnv). The first test process to look for a template no process has made
// makes it, with this tree's runner, under the build lock, an exclusive advisory lock in the
// server's postgres database; every other finds it. This tree's runner migrates it on a clock
// whose bounds end at the test binary's give-up (templateClock; its lock_timeout ends there too,
// testdb.LockTimeoutUntil). Each process keeps the hold, a shared advisory lock, on the template it
// resolved for as long as it runs (templateConn), and resolves it again where it lost the hold and
// a sweep dropped the template (createFrom). A test process drops a server template in two places
// only. A process that made one then sweeps: it drops each other template of its scheme and login
// that no running process holds, so a server that outlives runs keeps the templates in use plus
// the newest. And a maker drops, under the build lock, a database of its template's name that a
// cut-off drop left invalid, which no process can clone, before it builds the template again
// (buildUnderLock). docs/testing/a-database-a-go-test-creates.md, "A database a Go test creates",
// says how to drop one by hand.
// Every other template is the test binary's own, made once per key (makeTemplate) and dropped by
// Run: each OpenFrom caller's, and each filled template (Filled), a copy of Open's, or of another
// filled template's (Filled.From), into which a Fill writes rows once, for tests that each need
// the same rows; OpenFilled clones it. For tests that need state written by a process, Built
// starts from a copy of Open's template, of template1 (Template1) or of another Built's, and is
// the binary's own too. OpenBuilt clones the result.
//
// Main and Run find or make Open's template in TestMain, before any test runs, so no test pays for
// it: making it took 3.8 to 8.5 s of the first test that asked in CI's envoy-go job, and finding it
// costs a look. A package whose TestMain is MainEager (or RunEager) has each filled template it
// names made there too. MainEagerFrom (or RunEagerFrom) also makes the OpenFrom templates it names
// before the tests, so no test pays for them, and MainEagerBuilt (or RunEagerBuilt) makes each Built
// it names, with the Built that each one's From field names where that is not Template1. Any other
// template is made by the first test that asks.
//
// Before that, Main and Run take the binary's slots of the server's test connection budget
// (testdb.MainSlots): Dispatch test binaries sharing one Postgres server and one slot directory
// (testdb.SlotsDirEnv, or os.TempDir()/dispatch-test-slots) share one budget, a slot for each test
// at work, one for the binary's harness and one for each Dispatch process (RunProcesses), so
// binaries that run at once wait for each other's slots rather than spend the server's
// max_connections. docs/testing/the-test-connection-budget.md, "The test connection budget", says how it is counted.
//
// A clone copies the template's files (strategy file_copy). Postgres's default from 15, strategy
// wal_log, writes every page of the template into the write-ahead log instead: 6.4 MB of the
// 12.7 MB template per clone, 16 GiB over one run of the api and docs packages. A file copy writes
// a few hundred bytes of log; Postgres forces a checkpoint before and after the copy.
//
// The harness changes no setting of the server: fsync, full_page_writes and max_wal_size belong
// to the whole server DatabaseURLEnv names, which can hold other databases (the one
// packages/envoy/scripts/dev-postgres.sh runs holds the local Dispatch's), and a change to them
// outlives the run. It sets two settings of each database it makes, a template included, which go
// with the database: JIT is off (testdb.WithoutJIT), as on production's database, and the login's
// role starts each session there at store.RoleStatementTimeout
// (testdb.WithRoleStatementTimeout), the default that migration
// 20261224031500_role_statement_timeout gives the server's role in production's database, which a
// copy of a database does not keep. So each test runs under production's statement bound, and a
// statement path that outlasts it fails the test as it would fail its caller. Open's template also
// turns autovacuum off for two tables, embeddings and search_items, which each clone copies
// (embeddingsStatistics, searchItemsStatistics).
//
// A test's database is dropped in the background once the test ends, and Main waits for the
// drops, up to a bound (Run). Dropping a database forces a checkpoint and waits for it, and every
// package testing against the same server queues on its one checkpointer: a test that waited for
// its own drop spent that queue's time on its clock.
//
// Each private test database (dispatch_test_run_<run>_<suffix>) and each template of the binary's
// own (dispatch_template_run_<run>_<suffix>: OpenFrom's, each Filled's and each Built's) carries
// the binary's 16-hex run, and the binary's owner connection holds the run's session advisory lock
// in the server's postgres database from before the first of them exists until the binary ends
// (claimRun). A database a binary leaves on the server, because it was killed or its teardown
// stopped waiting for a drop (Run), is dropped by the next storetest binary on that server that
// takes the lock (startSweep, sweepOrphans), whatever machine or temporary directory it runs in. A
// run whose lock a session holds keeps its databases, and so does a database a session still uses:
// each drop is plain. Shared Open templates (dispatch_shared_v1_…) belong to the server and are
// never selected by this sweep.
//
// Run reports the number of per-test databases made, the time spent acquiring admin connections,
// creating databases and opening pools, and the wall time with at least one database being made.
// The summary excludes template creation (including filled templates) and teardown.
package storetest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testservicetiming"
)

// DatabaseURLEnv names the Postgres server the tests run against. Its database path is ignored:
// the admin connection uses the postgres database, and every test gets a database of its own.
const DatabaseURLEnv = "DISPATCH_TEST_DATABASE_URL"

// DatabaseURLFromEnv, where it is set, names another variable that names the server in place of
// DatabaseURLEnv, for a test binary whose tests need a server of their own: the Bazel target
// //packages/envoy/internal/dispatch/api/tests/issues:pg_stat_test sets it to DISPATCH_PG_STAT_DATABASE_URL,
// the URL its service gives of a Postgres of its own that preloads pg_stat_statements. Where the
// variable it names is unset or empty, the server is DatabaseURLEnv's, so a run that sets only
// DatabaseURLEnv still chooses the server.
const DatabaseURLFromEnv = "DISPATCH_TEST_DATABASE_URL_FROM"

// WithoutOwableIndexes reports whether store.WithoutOwableIndexesEnv is 1 in this process, for a harness
// that starts processes on its databases: cmd/dispatch's starts each with the index build job off,
// so no process builds the dropped indexes again. In a build without testhooks it is false, and every
// index stands.
func WithoutOwableIndexes() bool { return withoutOwableIndexes }

// DropOwableIndexes restores the index-free fixture state after a test applies more migrations.
// With store.WithoutOwableIndexesEnv unset it changes nothing; otherwise it drops every standing index
// of the store's owable set and verifies that none remains before the test reads the database.
func DropOwableIndexes(t testing.TB, database *store.Store) {
	t.Helper()
	if !withoutOwableIndexes {
		return
	}
	if err := dropOwableIndexes(t.Context(), database); err != nil {
		t.Fatal(err)
	}
	if err := checkNoOwableIndexStands(t.Context(), database); err != nil {
		t.Fatal(err)
	}
}

var templateSuffix = func() string {
	if withoutOwableIndexes {
		return "_no_owable"
	}
	return ""
}()

var shared struct {
	// main is set by Run before the package's tests run; Open refuses to run without it, since
	// only Run drops the binary's own templates and waits for the per-test drops.
	main   bool
	once   sync.Once
	err    error
	server url.URL
	admin  *pgxpool.Pool
	// run names this binary's private test databases and templates of its own
	// (runDatabaseName), and owner is the connection that holds the run's lock while the binary
	// runs (claimRun).
	run   string
	owner *pgx.Conn
	// sweeping counts this binary's sweeps not yet ended (startSweep), which Run reads once the
	// drops' wait is over.
	sweeping atomic.Int32

	drops     sync.WaitGroup
	dropMu    sync.Mutex
	dropFails []string
	// dropping is each drop not yet ended, by its database, with the statement it runs or last
	// ran (goDrop, teardownExec): what Run names at its bound.
	dropping    map[string]string
	teardownEnd time.Time
	dropBound   time.Time
}

// openKey is the key of Open's template in templates: the server's template of this tree's
// migrations (serverTemplate), which this tree's runner migrates where no process has made it yet
// (migrateWithThisTree).
const openKey = "this tree's runner (storetest.Open)"

// Open returns a store on a new database carrying every migration, dropped after t ends: a clone
// of the server's template, resolved in TestMain or on demand when preparation is lazy. It skips t when
// DISPATCH_TEST_DATABASE_URL is unset. Where the clone finds the template gone, which a sweep can
// drop once this process's template connection, and with it its hold, was lost, it resolves the
// template again, once, and clones it (clone).
func Open(t testing.TB) *store.Store {
	t.Helper()
	return openTemplate(t, openKey, makeOpen, resolveOpen)
}

// migrateWithThisTree migrates the database databaseURL names with this tree's runner over the
// embedded set, runs each of templateSteps on it, in order (migrateTemplate), then builds the
// search indexes (store.Store.BuildSearchIndexesOn), drops the indexes this release retires
// (store.Store.RetireIndexesOn) and makes the text_trees partition of this build's display-tree
// version (partitionTemplate), as a boot does after its migrations on a table this small and once
// it serves: a build of Open's template. So every clone of it, and every Filled and Built copy,
// holds the search indexes, no retired index and that partition, and a search and a first store
// find them as on a booted server; templateForm names each step. The templates of a database
// history (migrateWith's callers) hold no search index, no such partition and every index their
// migrations built, as a boot of that history left them, and the later Migrate a test runs over
// one builds and drops none either.
// The migrations, search index builds and retirement run on one clock whose bounds end at the test binary's
// give-up (testwait.MainGiveUpAt, templateClock). Their lock_timeout and the migration retry budget
// end there too; transactional statements' and standalone drops' statement_timeout ends testwait.CleanupShare after it
// (templateBounds, store.Store.MigrateOn). Concurrent builds keep statement_timeout and
// transaction_timeout at 0 through the runner's existing build path. Each store copy keeps the
// MainGiveUpAt Deadline throughStore set (WithBuildDeadline) for session-settings restore and holder
// diagnosis.
// The partition step ends at the give-up on the same clock.
// The pool closes before this returns, so the build is left with no connection.
//
// With production's discipline, each lock wait ends after 5 s and the run tries again within its
// three-minute retry budget (pgmigrate.LockTimeoutRetryBudget), whose cut also ends a wait that
// holds readers. A holder slowed by load can outlast a 5 s wait, and a failed template build fails
// every Postgres-backed test of the binary. The span to the give-up is read once as the migration
// begins: a lock wait that starts later ends later by as much. It still ends within the 30 s the
// binary keeps past the give-up if it starts within 30 s of the migration starting. A retry pause
// past the give-up ends at once (templateMigrationClock.Sleep). The runner's first lock on a
// transactional migration's tables (pgmigrate.FirstLockTimeout) waits at most 2 s an attempt in
// the build too, and in a build only an autovacuum can hold a lock it waits for, since each build
// migrates a database of its own name under the build lock (server_template.go). Postgres cancels
// a routine autovacuum after deadlock_timeout (1 s), and the first lock waits for an
// anti-wraparound one, which Postgres does not cancel, up to its 2 s an attempt, then times out as
// any wait does.
func migrateWithThisTree(databaseURL string) error {
	end, bounded := testwait.MainGiveUpAt()
	return throughStore(databaseURL, func(ctx context.Context, database *store.Store) error {
		lockTimeout, statementTimeout := templateBounds(end, bounded)
		c := templateClock(end, bounded)
		if err := migrateTemplate(ctx, database, c, lockTimeout, statementTimeout); err != nil {
			return err
		}
		if _, err := database.BuildSearchIndexesOn(ctx, c, lockTimeout, statementTimeout); err != nil {
			return fmt.Errorf("build the search indexes on the template: %w", err)
		}
		if _, err := database.RetireIndexesOn(ctx, c, lockTimeout, statementTimeout); err != nil {
			return fmt.Errorf("retire the retired indexes on the template: %w", err)
		}
		if err := partitionTemplate(ctx, database, c, end); err != nil {
			return err
		}
		if withoutOwableIndexes {
			return dropOwableIndexes(ctx, database)
		}
		return nil
	})
}

func dropOwableIndexesIn(databaseURL string) error {
	return throughStore(databaseURL, func(ctx context.Context, database *store.Store) error {
		if err := dropOwableIndexes(ctx, database); err != nil {
			return err
		}
		return checkNoOwableIndexStands(ctx, database)
	})
}

// partitionTemplate makes the text_trees partition of this build's display-tree version on the
// template with the function a server's boot and envoy-dispatch migrate call. That function takes
// no clock and gives each lock wait its own 500 ms, so its context carries the build's bound: it
// ends at end, the give-up of c (templateClock), and has no end where the build has none.
func partitionTemplate(ctx context.Context, database *store.Store, c clock.Clock, end time.Time) error {
	ctx, cancel := c.WithDeadline(ctx, end)
	defer cancel()
	if err := store.EnsureTextTreePartition(ctx, database.Pool, pmdoc.DisplayTreeVersion); err != nil {
		return fmt.Errorf("make the display tree partition on the template: %w", err)
	}
	return nil
}

// templateBounds is the lock_timeout and the statement_timeout of a template build whose give-up is
// end. lock_timeout ends at end (testdb.LockTimeoutUntil), where every other bound of the build
// ends. Postgres starts a statement's lock_timeout when its lock wait starts and its
// statement_timeout when the statement starts, so a statement_timeout at end would end a lock wait
// there first, as a statement timeout that names no holder. statement_timeout therefore ends
// testwait.CleanupShare after end: a lock wait still ends at end with the
// pgmigrate.LockTimeoutError that names its holder, and a statement that waits on no lock ends
// CleanupShare after end, and not at pgmigrate.MigrationStatementTimeout's 5 minutes, which can
// come before end: the store's test targets run under an eternal timeout. Without a deadline
// (bounded false) both are LockTimeoutUntil's largest.
func templateBounds(end time.Time, bounded bool) (lockTimeout, statementTimeout time.Duration) {
	return testdb.LockTimeoutUntil(end, bounded), testdb.LockTimeoutUntil(end.Add(testwait.CleanupShare()), bounded)
}

// migrateWith migrates the database databaseURL names with this tree's runner over set, a
// directory laid out as the embedded one (store.Store.MigrateSet), on production's lock
// discipline, and then runs each of templateSteps on it, in order (runTemplateSteps): a build of
// OpenAtSendRequestKeyColumn's template and of the question revision templates, over the sets of
// their database histories. It closes its pool before it returns, so the database is left with no
// connection.
func migrateWith(databaseURL string, set fs.FS) error {
	return migrateThen(databaseURL, func(ctx context.Context, database *store.Store) error {
		return database.MigrateSet(ctx, set)
	})
}

func migrateThen(databaseURL string, migrate func(ctx context.Context, database *store.Store) error) error {
	return throughStore(databaseURL, func(ctx context.Context, database *store.Store) error {
		if err := migrate(ctx, database); err != nil {
			return err
		}
		return runTemplateSteps(ctx, database)
	})
}

// migrateTemplate runs this tree's migrations on c, lockTimeout and statementTimeout
// (store.Store.MigrateOn), then each of templateSteps, in order (runTemplateSteps), and loads
// facts.HandWrittenRows, which the templates of an older schema cannot hold.
func migrateTemplate(ctx context.Context, database *store.Store, c clock.Clock, lockTimeout, statementTimeout time.Duration) error {
	if err := database.MigrateOn(ctx, c, lockTimeout, statementTimeout); err != nil {
		return err
	}
	if err := runTemplateSteps(ctx, database); err != nil {
		return err
	}
	if _, err := database.Pool.Exec(ctx, facts.HandWrittenRows); err != nil {
		return fmt.Errorf("load the facts of the rows that a test writes by hand: %w", err)
	}
	if _, err := database.Pool.Exec(ctx, guardPrototype); err != nil {
		return fmt.Errorf("load the guard prototype: %w", err)
	}
	return nil
}

const guardPrototype = `-- A prototype for the list of work in plan.md, part 1 of 2: comments and questions.
-- Load it into the test template on a branch that nobody merges. It loads without part 2 (guard-prototype-bar.sql).
-- At the end of each transaction it guards author, time, documents and state of questions, and author, time and documents of comments.
-- It fills nothing. The two CHECK constraints of asks that tie the state to the answer stay.
create function public.copied_document(p_kind text, p_id text, p_relation text) returns uuid language sql stable as $$
  select a.id from public.artifacts a where a.ref_key = (
    select f.to_id from (
      select distinct on (t.to_id) t.to_id, t.asserted from public.graph_tuples t
      where t.from_kind = p_kind and t.from_id = p_id and t.kind = p_relation and t.to_kind = 'artifact'
      order by t.to_id, t.seq desc) f
    where f.asserted)
$$;
create function public.comment_copies(p_id uuid) returns table(author jsonb, created_at timestamptz, artifact_id uuid, quoted_id uuid) language sql stable as $$
  select n.made_by, n.made_at, public.copied_document('comment', n.id, 'owned_by'), public.copied_document('comment', n.id, 'anchored_to')
  from public.graph_nodes n where n.kind = 'comment' and n.id = p_id::text
$$;
create function public.ask_copies(p_id uuid) returns table(author jsonb, created_at timestamptz, state text, artifact_id uuid, block_artifact_id uuid, quoted_id uuid) language sql stable as $$
  select n.made_by, n.made_at,
    coalesce((select case when t.asserted then t.to_id end from public.graph_tuples t
      where t.from_kind = 'ask' and t.from_id = n.id and t.kind = 'answer_state' and t.to_kind = 'value' order by t.seq desc limit 1), 'open'),
    public.copied_document('ask', n.id, 'owned_by'), d.block, case when d.block is null then public.copied_document('ask', n.id, 'anchored_to') end
  from public.graph_nodes n cross join lateral (select public.copied_document('ask', n.id, 'part_of') as block offset 0) d
  where n.kind = 'ask' and n.id = p_id::text
$$;
create function public.guard_comment(p_id uuid) returns void language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare held public.comments; stated record;
begin
  select * into held from public.comments where id = p_id for no key update;
  if not found then return; end if;
  select * into stated from public.comment_copies(p_id);
  if not found then raise exception 'comment % has no node', p_id using errcode = 'check_violation', constraint = 'comments_follow_graph'; end if;
  if (held.author, held.created_at, held.artifact_id, (held.anchor->>'artifact_id')::uuid) is distinct from (stated.author, stated.created_at, stated.artifact_id, stated.quoted_id) then
    raise exception 'comment % differs from the graph: author %, time %, document %, quoted %', p_id, held.author is not distinct from stated.author, held.created_at is not distinct from stated.created_at,
      held.artifact_id is not distinct from stated.artifact_id, (held.anchor->>'artifact_id')::uuid is not distinct from stated.quoted_id using errcode = 'check_violation', constraint = 'comments_follow_graph';
  end if;
end $$;
create function public.guard_ask(p_id uuid) returns void language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare held public.asks; stated record; quoted uuid;
begin
  select * into held from public.asks where id = p_id for no key update;
  if not found then return; end if;
  select * into stated from public.ask_copies(p_id);
  if not found then raise exception 'question % has no node', p_id using errcode = 'check_violation', constraint = 'asks_follow_graph'; end if;
  quoted := case when held.block_artifact_id is null then (held.anchor->>'artifact_id')::uuid end;
  if (held.author, held.created_at, held.state, held.artifact_id, held.block_artifact_id, quoted) is distinct from (stated.author, stated.created_at, stated.state, stated.artifact_id, stated.block_artifact_id, stated.quoted_id) then
    raise exception 'question % differs from the graph: author %, time %, state %, document %, block %, quoted %', p_id, held.author is not distinct from stated.author, held.created_at is not distinct from stated.created_at, held.state is not distinct from stated.state,
      held.artifact_id is not distinct from stated.artifact_id, held.block_artifact_id is not distinct from stated.block_artifact_id, quoted is not distinct from stated.quoted_id using errcode = 'check_violation', constraint = 'asks_follow_graph';
  end if;
end $$;
create function public.guard_item(p_kind text, p_id text) returns void language plpgsql as $$
begin
  if p_kind = 'comment' then perform public.guard_comment(p_id::uuid); elsif p_kind = 'ask' then perform public.guard_ask(p_id::uuid); end if;
end $$;
create function public.guard_row() returns trigger language plpgsql as $$ begin perform public.guard_item(tg_argv[0], new.id::text); return null; end $$;
create function public.guard_node() returns trigger language plpgsql as $$
begin
  perform public.guard_item(old.kind, old.id);
  if tg_op = 'UPDATE' then perform public.guard_item(new.kind, new.id); end if;
  return null;
end $$;
create function public.guard_fact() returns trigger language plpgsql as $$
begin
  if tg_op <> 'INSERT' then perform public.guard_item(old.from_kind, old.from_id); end if;
  if tg_op <> 'DELETE' then perform public.guard_item(new.from_kind, new.from_id); end if;
  return null;
end $$;
create constraint trigger item_guard_insert after insert on public.comments deferrable initially deferred for each row execute function public.guard_row('comment');
create constraint trigger item_guard_update after update on public.comments deferrable initially deferred for each row
  when ((old.id, old.author, old.created_at, old.artifact_id, old.anchor->>'artifact_id') is distinct from (new.id, new.author, new.created_at, new.artifact_id, new.anchor->>'artifact_id')) execute function public.guard_row('comment');
create constraint trigger item_guard_insert after insert on public.asks deferrable initially deferred for each row execute function public.guard_row('ask');
create constraint trigger item_guard_update after update on public.asks deferrable initially deferred for each row
  when ((old.id, old.author, old.created_at, old.state, old.artifact_id, old.block_artifact_id, old.anchor->>'artifact_id') is distinct from (new.id, new.author, new.created_at, new.state, new.artifact_id, new.block_artifact_id, new.anchor->>'artifact_id')) execute function public.guard_row('ask');
create constraint trigger item_guard_update after update on public.graph_nodes deferrable initially deferred for each row
  when ((old.kind in ('comment', 'ask') or new.kind in ('comment', 'ask')) and (old.kind, old.id, old.made_by, old.made_at) is distinct from (new.kind, new.id, new.made_by, new.made_at)) execute function public.guard_node();
create constraint trigger item_guard_delete after delete on public.graph_nodes deferrable initially deferred for each row when (old.kind in ('comment', 'ask')) execute function public.guard_node();
create constraint trigger item_guard_insert after insert on public.graph_tuples deferrable initially deferred for each row
  when (new.from_kind in ('comment', 'ask') and new.kind in ('owned_by', 'part_of', 'anchored_to', 'answer_state')) execute function public.guard_fact();
create constraint trigger item_guard_update after update on public.graph_tuples deferrable initially deferred for each row
  when ((old.from_kind in ('comment', 'ask') and old.kind in ('owned_by', 'part_of', 'anchored_to', 'answer_state')) or (new.from_kind in ('comment', 'ask') and new.kind in ('owned_by', 'part_of', 'anchored_to', 'answer_state'))) execute function public.guard_fact();
create constraint trigger item_guard_delete after delete on public.graph_tuples deferrable initially deferred for each row
  when (old.from_kind in ('comment', 'ask') and old.kind in ('owned_by', 'part_of', 'anchored_to', 'answer_state')) execute function public.guard_fact();
`

// runTemplateSteps runs each of templateSteps on database, in order.
func runTemplateSteps(ctx context.Context, database *store.Store) error {
	for _, step := range templateSteps {
		if _, err := database.Pool.Exec(ctx, step); err != nil {
			return fmt.Errorf("run the template step %q: %w", step, err)
		}
	}
	return nil
}

// throughStore runs write on a store opened on the database databaseURL names, and closes the
// store's pool before it returns, so write leaves the database with no connection of the store's:
// a template's migrate (migrateWithThisTree, migrateWith), and a Filled's Fill, which runs on a
// second store opened beside this one (fillThroughStore).
func throughStore(databaseURL string, write func(ctx context.Context, database *store.Store) error) error {
	// Where the store holds no Deadline, as in every build without testhooks, the runner restores the
	// session's settings on this context alone, so a context with no end would let a stalled restore
	// hang the binary and name nothing.
	ctx, cancel := testwait.MainReadingContext()
	defer cancel()
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("open the database: %w", err)
	}
	WithBuildDeadline(database)
	defer database.Pool.Close()
	return write(ctx, database)
}

// fillThroughStore runs fill, the Fill of the Filled whose key is key, on a store opened on the
// template databaseURL names, closes every pool of that store, and answers the backend pid of each
// connection those pools closed and of each connection fill took out of them and closed. Postgres
// ends a backend a moment after its client closes the connection, so those backends can still be
// listed on the template as fill returns: noSessionLeftOpen waits for them to end rather than take
// them for sessions fill left open.
//
// Each pool records a connection as it closes it (pgxpool's BeforeClose). store.Open builds the
// production configuration and takes no hook, so the store fill is given is a second pool opened
// from the configuration of throughStore's, with the record added. The pools the given store
// opens on demand (store.Pool.Rooms and the rest) copy its configuration, record included, as does
// a pool fill opens from database.Pool.Config(); a pool fill leaves open closes nothing, so its
// connections are in no record. throughStore's own pool holds only the connection store.Open
// pinged on, recorded before fill runs, and closes as throughStore returns. A connection no pool
// closes and the count below does not see is in no record either: one fill opens otherwise and
// closes itself.
//
// A store's Close returns only once every connection acquired from its pools is given back
// (pgxpool's Close). Closed at once, the store of a fill that returned with a pgx.Rows it did not
// close, or a pgxpool.Conn it did not release, held fillThroughStore for good: noSessionLeftOpen
// never ran, and under MainEager the test binary hung in TestMain until cmd/go killed it, with no
// word of key. So the configuration also carries a count (heldConnections, a tracer beside the
// store's own) of the connections acquired from those pools and not yet released, which every
// pool copied from it keeps too. pgxpool's own count would not do: it counts a connection given
// back closed, busy or inside a transaction as acquired while it destroys it on a goroutine of its
// own, after Release has returned, so a fill whose statement was cancelled, which closes that
// statement's connection, failed though it had given every connection back. A connection
// store.Pool.Listener or Dedicated takes out of its pool (pgxpool's Hijack) is acquired
// and never released: it stays in the count, which split reads as closed once fill has closed it,
// and the record takes its backend, since no pool closes it.
//
// Where a connection the count holds is still open as fill returns, fillThroughStore does not wait:
// it answers an error that names key, how many are held and what holds one, joined with fill's own
// error where fill had one, and closes the store on a goroutine of its own, which returns once
// whatever holds those connections releases them, so the leak hangs no test. The record is then
// still being written, which matters to no one: makeFilled checks no session of a Fill that
// failed. Where none is, it closes the store and waits for the close through testwait
// (ReceiveInHelper, whose one bound is the binary's deadline less testwait's margin). The close
// waits for each connection given back that its pool is still destroying, which ends at once, and
// for any connection no one gave back that the count does not hold open, such as one that broke
// under a pgx.Rows fill did not close, which never ends: there the wait gives up and the error
// names key. Once the close has returned the record is whole.
func fillThroughStore(key, databaseURL string, fill func(ctx context.Context, database *store.Store) error) ([]int32, error) {
	var closed closedConnections
	var held heldConnections
	err := throughStore(databaseURL, func(ctx context.Context, opened *store.Store) (err error) {
		for _, connection := range opened.Pool.AcquireAllIdle(ctx) {
			closed.record(connection.Conn())
			connection.Release()
		}
		config := opened.Pool.Config()
		config.BeforeClose = closed.record
		// store.Open's configuration carries the store's own tracer (withArgumentRelease, never
		// nil), which New keeps under each tracer interface it implements, so the Fill's pools keep
		// it. held traces only acquires and releases, which pgxpool reads from ConnConfig.Tracer,
		// so it joins those two lists alone.
		tracer := multitracer.New(config.ConnConfig.Tracer)
		tracer.PoolAcquireTracers = append(tracer.PoolAcquireTracers, &held)
		tracer.PoolReleaseTracers = append(tracer.PoolReleaseTracers, &held)
		config.ConnConfig.Tracer = tracer
		pool, err := pgxpool.NewWithConfig(ctx, config)
		if err != nil {
			return fmt.Errorf("open the Fill's pool: %w", err)
		}
		database := WithBuildDeadline(&store.Store{Pool: store.NewPool(pool, defaultDecorators...)})
		// Deferred, so the store is closed after a fill that ends its test (t.Fatal) too.
		defer func() {
			open, takenOut := held.split()
			if open > 0 {
				go database.Pool.Close()
				err = errors.Join(fmt.Errorf("the Fill of Filled %q returned with %d connection(s) of its store still held: a pgx.Rows not closed, a pgxpool.Conn not released, or a connection store.Pool.Listener or Dedicated took out of its pool and the Fill did not close holds one; a Fill gives back or closes each connection it takes before it returns, and the store's pools close once those it holds are given back", key, open), err)
				return
			}
			for _, connection := range takenOut {
				closed.record(connection)
			}
			pools := make(chan struct{})
			go func() {
				defer close(pools)
				database.Pool.Close()
			}()
			what := fmt.Sprintf("the pools of Filled %q's store to close once its Fill returned holding none of their connections open", key)
			if _, waited := testwait.ReceiveInHelper("storetest", what, pools); waited != nil {
				err = errors.Join(fmt.Errorf("the Fill of Filled %q returned holding no open connection of its store, and the store's pools still waited for one no one gave back, such as one that broke under a pgx.Rows the Fill did not close: %w", key, waited), err)
			}
		}()
		return fill(ctx, database)
	})
	return closed.backends(), err
}

// closedConnections holds the backend pid of each connection a Fill's pools closed, and of each
// the Fill took out of them and closed (fillThroughStore). A pool closes its connections on
// goroutines of its own, and a pool the Fill left open, which copied the record, can close one
// after the record was read, so it is locked.
type closedConnections struct {
	mu   sync.Mutex
	pids []int32
}

// record keeps connection's backend pid. Postgres's pid is an int4, which pgconn hands out as a
// uint32.
func (c *closedConnections) record(connection *pgx.Conn) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pids = append(c.pids, int32(connection.PgConn().PID()))
}

// backends is a copy of the pids recorded so far.
func (c *closedConnections) backends() []int32 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.pids)
}

// heldConnections is the tracer fillThroughStore adds to the configuration of a Fill's pools: it
// holds each connection acquired from one of them that has not been released. pgxpool calls
// TraceAcquireEnd as each Acquire returns one (pgxpool/pool.go:629-636 at pgx v5.13.0), and
// TraceRelease at the start of Release, before it destroys a connection given back closed, busy or
// inside a transaction on a goroutine of its own (pgxpool/conn.go:28-40): so a connection given
// back is forgotten whatever its pool still does with it. Hijack calls no tracer, so a connection
// store.Pool.Listener or Dedicated takes out stays here; split tells it by whether it is closed.
// Connections are acquired and released on whatever goroutines use them, so it is locked.
type heldConnections struct {
	mu          sync.Mutex
	connections map[*pgx.Conn]struct{}
}

// TraceAcquireStart implements pgxpool.AcquireTracer.
func (*heldConnections) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	return ctx
}

// TraceAcquireEnd implements pgxpool.AcquireTracer: it holds the connection acquired, where the
// Acquire returned one.
func (h *heldConnections) TraceAcquireEnd(_ context.Context, _ *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
	if data.Conn == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.connections == nil {
		h.connections = map[*pgx.Conn]struct{}{}
	}
	h.connections[data.Conn] = struct{}{}
}

// TraceRelease implements pgxpool.ReleaseTracer: it forgets the connection given back.
func (h *heldConnections) TraceRelease(_ *pgxpool.Pool, data pgxpool.TraceReleaseData) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.connections, data.Conn)
}

// split answers how many of the connections held are still open, and those that are closed: each
// one taken out of its pool (Hijack) and closed, which the Fill no longer holds and no pool will
// close, or one whose connection broke while it was held, which its pool's Close still waits for.
func (h *heldConnections) split() (open int, closed []*pgx.Conn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for connection := range h.connections {
		if connection.IsClosed() {
			closed = append(closed, connection)
		} else {
			open++
		}
	}
	return open, closed
}

// embeddingsStatistics turns autovacuum off for embeddings in Open's template, and so in every
// clone, which copies the table's options: the table's statistics are then only what the test
// writes and any analyze it runs itself.
//
// Meaning search's plan follows those statistics, and the plan decides its answer. Autovacuum
// analyzes a clone when its own schedule reaches it, which it did inside one unloaded run of a
// test a few seconds long. An analyze that lands after a test has written its windows and before
// their vectors reads every row as holding none, and the planner then takes each meaning arm
// through its kind's HNSW graph, pgvector's approximate index, which can miss an item an exact
// scan and sort of a table this small finds. A test whose subject is the planner's choice
// analyzes the table itself (search_index_test.go, docs' block_index_test.go).
const embeddingsStatistics = `alter table embeddings set (autovacuum_enabled = false, toast.autovacuum_enabled = false)`

// searchItemsStatistics turns autovacuum off for search_items in each template storetest builds
// (Open's, which OpenFilled and OpenBuilt copy, OpenAtSendRequestKeyColumn's and the two question
// revision templates), and so in each clone of them, for the reason embeddingsStatistics turns it
// off for embeddings: the table's statistics are then only the template's and any analyze the
// test runs itself. A template whose OpenFrom migrate does not call migrateWith,
// Built{From: Template1} and Empty keep autovacuum on.
//
// A test fills search_items by draining search_items_queue, a batch at a time, oldest first. An
// autovacuum pass that analyzes the clone part way through that drain records the kinds not yet
// drained as almost absent, and until its next pass a plan prices them so: the generic plan of a
// search of comments alone reads search_items through a hashed scan of every comment's row in
// search_items_kind_written_at, not one row by its key. A fixture that analyzes for a plan check
// drains the queue first (api's drainThenAnalyze).
const searchItemsStatistics = `alter table search_items set (autovacuum_enabled = false, toast.autovacuum_enabled = false)`

const readRoleGrants = `do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    revoke all on all tables in schema public from dispatch_reader;
    revoke usage on schema public from dispatch_reader;
  end if;
end
$$`

const readRoleColumnsVersion = "20261224052013"

// templateSteps are the statements storetest runs, each in turn and in this order, on each
// template it builds, after the migrations: Open's template (migrateTemplate), and
// OpenAtSendRequestKeyColumn's template and the two question revision templates (migrateWith).
// The list also names Open's template alone (templateForm, server_template.go), so a step added
// here changes that template's name.
var templateSteps = []string{embeddingsStatistics, searchItemsStatistics, readRoleGrants}

// ready makes sure the package's TestMain runs Run, skips t when DISPATCH_TEST_DATABASE_URL is
// unset, and opens the admin pool, once: here, in the first test that asks, with that test's
// connect end, unless RunEager or RunEagerBuilt opened it before the tests to make the templates
// its TestMain names. It makes no template: Open's resolves on its own connection (templateConn),
// not on the admin pool, in TestMain when preparation is eager or when the first test asks for it.
// The first test that asks makes any other template TestMain did not prepare. The
// server's URL is kept as DISPATCH_TEST_DATABASE_URL names it, with no bound of this package's
// (shared.server), so no connect inherits the bound of whoever opened the pool. Each connect
// string this package hands out instead takes, when it is made, the seconds left until the test
// binary's deadline less testwait's margin (testdb.WithConnectDeadline), not pgx's default (two
// minutes in a pool, no bound through pgx.Connect): a clone's store, Empty's URL, and the URL each
// template's migrate, Fill or Build is given, made by whoever makes the template when it makes it
// (makeTemplate and serverTemplate: the test that asks, or TestMain, whose bound is
// testwait.MainGiveUpAt). The admin pool's connections take that bound as each is made
// (openAdmin). A pool opened from such a string measures its bound from when the string was made:
// a connection it makes s seconds later can end s seconds past the binary's deadline less the
// margin, which a migrate, made and run at once, and a test's own store keep within the margin
// unless the test runs on for longer than it. The admin URL is read (serverFromEnv) before the
// Once, so a URL that cannot be read fails each test that asks, and never leaves the Once done with
// no admin pool for a later test to call.
func ready(t testing.TB) {
	t.Helper()
	if !shared.main {
		t.Fatal("storetest.Open needs the package's TestMain to be: func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }, or storetest.Run around another harness's Main")
	}
	SkipWithoutDatabase(t)
	raw, _, err := serverFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	end, bounded := testdb.ConnectEnd(t)
	shared.once.Do(func() { shared.err = openAdmin(raw, end, bounded) })
	if shared.err != nil {
		t.Fatalf("open the admin pool: %v", shared.err)
	}
}

// SkipWithoutDatabase skips t when no test database is set (serverVariable names no URL), with the
// reason every Postgres-backed test here skips with, for a test that opens no database itself, such
// as one whose cases each open their own. On GitHub Actions, where the target starts the server, no
// database is a misconfiguration and a skip would test nothing, so it fails there instead
// (testdb.SkipOutsideCI).
func SkipWithoutDatabase(t testing.TB) {
	t.Helper()
	if _, set, _ := serverFromEnv(); !set {
		testdb.SkipOutsideCI(t, "%s must be set to run Postgres-backed Dispatch tests", serverVariable())
	}
}

// serverVariable is the variable that names the server: the one DISPATCH_TEST_DATABASE_URL_FROM
// names where that one is set and not empty, and DISPATCH_TEST_DATABASE_URL otherwise.
func serverVariable() string {
	if from := os.Getenv(DatabaseURLFromEnv); from != "" && os.Getenv(from) != "" {
		return from
	}
	return DatabaseURLEnv
}

// serverFromEnv reads the server's variable (serverVariable) for ready, eagerServer and
// findOrMakeOpen: raw is its value, set is whether it names one, and err, where it does not parse,
// is a fixed text that carries nothing of the URL. url.Parse's error quotes the URL, and even the
// error it wraps can (an invalid port's quotes what follows the authority's last colon, which for a
// password holding an unescaped '#', '/' or '?' is the password's first part).
func serverFromEnv() (raw string, set bool, err error) {
	variable := serverVariable()
	raw = os.Getenv(variable)
	if raw == "" {
		return "", false, nil
	}
	if _, err = url.Parse(raw); err != nil {
		return "", true, errors.New(variable + " does not parse")
	}
	return raw, true, nil
}

// clone returns a store on a new database cloned from template, dropped after t ends, and logs
// `storetest: <database> cloned from <template> in <d>` through t, which go test prints under -v
// or -json, or where t failed: which test of a process opened a database first, and what one
// clone cost. It releases the admin connection used to create the database and disable JIT before
// opening the store's pool. After t ends, the pool closes before the drop runs
// (closeThroughTheSharedWait). The forced drop ends any connections still held (dropDatabase). The
// store ends the settings restore and the lock-holder diagnosis of its migrations at t's give-up
// (withTestDeadline).
//
// again, where not nil, answers template once more, for Open's template, the server's: where the
// clone fails because template does not exist (SQLSTATE 3D000), clone has again resolve it, once,
// and clones what it answers (createFrom says when that comes true). A clone already running
// when a drop starts finishes first: drop database waits for the lock the clone's create database
// holds on its template. A binary's own templates take no again: nothing but Run drops them.
func clone(t testing.TB, template string, again func() (string, error)) *store.Store {
	t.Helper()
	name := newPrivateDatabaseName(t, testDatabasePrefix)
	requireTurns(t, name)
	var timing cloneTiming
	defer clones.record(&timing)
	began := time.Now()
	template = createTestDatabase(t, name, template, again, &timing)
	t.Logf("storetest: %s cloned from %s in %s", name, template, time.Since(began).Round(time.Millisecond))
	url := testdb.WithConnectDeadline(t, databaseURL(shared.server, name))
	opening := time.Now()
	database, err := store.Open(context.Background(), url, store.WithDecorator(defaultDecorators...))
	timing.end = time.Now()
	timing.open = timing.end.Sub(opening)
	if err != nil {
		t.Fatalf("open isolated database: %v", err)
	}
	if withoutOwableIndexes {
		if err := checkNoOwableIndexStands(context.Background(), database); err != nil {
			database.Pool.Close()
			t.Fatalf("storetest: %s, a clone of %s: %v", name, template, err)
		}
	}
	if limit := idleLimit(); limit != store.IdleTransactionTimeout {
		database.Pool.Close()
		return Reopened(t, database, func(config *pgxpool.Config) {
			config.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] = strconv.FormatInt(limit.Milliseconds(), 10)
		})
	}
	closeThroughTheSharedWait(t, "the test's database pool", database.Pool)
	return withTestDeadline(t, database)
}

// createFrom runs create, a create database that copies from, and answers what it copied and its
// error. Where create fails because from does not exist (SQLSTATE 3D000) and again is not nil, it
// has again answer from once more, once, and runs create on what again answers: Open's template,
// which a sweep of another migration set by the same login can drop once this process's hold was
// lost with its template connection, is resolved again (resolveOpen: a new connection, the hold
// taken again, the template found or made again). Open's clone and a Filled's template, a copy of
// Open's, take it (clone, makeTemplate).
func createFrom(from string, again func() (string, error), create func(from string) error) (string, error) {
	err := create(from)
	if again == nil || !store.ReadSQLState(err).Is(pgerrcode.InvalidCatalogName) {
		return from, err
	}
	resolved, againErr := again()
	if againErr != nil {
		return from, fmt.Errorf("%w, and resolving it again failed: %w", err, againErr)
	}
	return resolved, create(resolved)
}

// closeThroughTheSharedWait closes pool after t ends, through the shared wait (closeAtTheSharedWait).
func closeThroughTheSharedWait(t testing.TB, what string, pool *store.Pool) {
	testcleanup.Add(t, func() { closeAtTheSharedWait(t, what, pool) })
}

// closeAtTheSharedWait closes pool through the shared wait (testwait.Returns): store.Pool's Close
// returns only once every connection in use has come back, and a row that failed, or the defect it
// caught, can leave the code under test holding one for good, parked on a fake clock no one moves
// or a gate no one opens. The wait then fails naming what, the pool, where Close alone would hang
// the test binary to its timeout.
//
// The shared wait gives up at the connect end (testdb.ConnectEnd and testwait.GiveUpAt name the
// same moment), and past it asks once and fails, so in a cleanup that starts at or past that end,
// as the cleanups of a test that makes its statements past it do, it would give up on a Close
// still destroying the pool's idle connections. There Close waits until the hang guard's moment
// (hangGuardAt) instead: a correct Close returns once each idle connection is destroyed, and only
// a connection never given back holds it, which the guard then names.
func closeAtTheSharedWait(t testing.TB, what string, pool *store.Pool) {
	end, bounded := testdb.ConnectEnd(t)
	if !bounded || time.Now().Before(end) {
		testwait.Returns(t, "every connection of "+what+" to come back, so the pool closes", pool.Close)
		return
	}
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		pool.Close()
	}()
	guard := time.NewTimer(time.Until(hangGuardAt(end)))
	defer guard.Stop()
	select {
	case <-closed:
	case <-guard.C:
		t.Fatalf("storetest: every connection of %s had not come back at the hang guard, %s past the connect end, so a connection was never given back and the pool did not close", what, hangGuardPastEnd())
	}
}

// hangGuardMargin is the most a hang guard leaves before go test's alarm (the binary's deadline),
// for the failure it reports and the cleanups after it: hangGuardMargin, or half of testwait's
// Margin where that is shorter, so the guard is always past the connect end.
const hangGuardMargin = 5 * time.Second

// hangGuardPastEnd is how long past the connect end (testdb.ConnectEnd) the hang guard is.
func hangGuardPastEnd() time.Duration {
	return testwait.Margin() - min(hangGuardMargin, testwait.Margin()/2)
}

// hangGuardAt is the moment a wait past the connect end (end, testdb.ConnectEnd) gives up: past
// that end the shared wait cannot serve, since it gives up there itself, so such a wait runs until
// the binary's deadline less what the hang guard leaves (hangGuardMargin). Only a call that never
// returns reaches it: a guard against a hang, never a bound a row proves.
func hangGuardAt(end time.Time) time.Time {
	return end.Add(hangGuardPastEnd())
}

// AwaitStopped waits, in a cleanup, for done, closed when a goroutine the test started has
// returned once its context ended, as closeThroughTheSharedWait waits for a pool to close: through
// the shared wait, or, in a cleanup that starts at or past the connect end, until the hang guard's
// moment (hangGuardAt), since past that end the shared wait asks once and fails. A goroutine that
// returns once its context ends never reaches the guard; only one that never returns does, which
// the failure names by what.
func AwaitStopped(t testing.TB, what string, done <-chan struct{}) {
	t.Helper()
	end, bounded := testdb.ConnectEnd(t)
	if !bounded || time.Now().Before(end) {
		testwait.Receive(t, what, done)
		return
	}
	guard := time.NewTimer(time.Until(hangGuardAt(end)))
	defer guard.Stop()
	select {
	case <-done:
	case <-guard.C:
		t.Fatalf("storetest: waiting for %s, it had not happened at the hang guard, %s past the connect end", what, hangGuardPastEnd())
	}
}

// Empty returns the connection string of a new database that holds nothing, not even the
// version table. It makes no template. It creates the database and disables JIT on one admin
// connection, then returns that connection to the pool. It drops the database after t ends.
// Tests such as the two-build suite can then run their own migrations in production's order.
func Empty(t testing.TB) string {
	t.Helper()
	ready(t)
	return newTestDatabase(t, emptyTemplate)
}

// newTestDatabase returns the connection string of a new database of t's, a copy of template
// (createTestDatabase), dropped after t ends, with JIT off: what Empty and CopyOf share, each after
// its own ready.
func newTestDatabase(t testing.TB, template string) string {
	t.Helper()
	name := newPrivateDatabaseName(t, testDatabasePrefix)
	requireTurns(t, name)
	var timing cloneTiming
	defer clones.record(&timing)
	createTestDatabase(t, name, template, nil, &timing)
	return testdb.WithConnectDeadline(t, databaseURL(shared.server, name))
}

// testDatabasePrefix begins the name of each database this package makes for one test.
const testDatabasePrefix = "dispatch_test_"

// createTestDatabase makes name, t's database, a copy of template, dropped after t ends, with JIT
// off, on one admin connection (createDatabase), and answers the template it copied: where
// template is gone and again is not nil, what again answers (createFrom). timing records its admin
// statements for the clone summary (clones). Where again answers a template, only timing's
// interval starts over, at the next admin Acquire, so the rebuild again may have made of Open's
// template stays out of the summary, as every template's making does; the wait and the failed
// create before it still count.
func createTestDatabase(t testing.TB, name, template string, again func() (string, error), timing *cloneTiming) string {
	t.Helper()
	if again != nil {
		resolve := again
		again = func() (string, error) {
			resolved, err := resolve()
			if err == nil {
				timing.start = time.Time{}
			}
			return resolved, err
		}
	}
	var settingsErr error
	template, createErr := createFrom(template, again, func(from string) (err error) {
		err, settingsErr = createDatabase(t, name, from, timing)
		return err
	})
	if createErr != nil {
		if template == emptyTemplate {
			t.Fatalf("create empty database: %v", createErr)
		}
		t.Fatalf("clone isolated database from template %s: %v", template, createErr)
	}
	if settingsErr != nil {
		t.Fatal(settingsErr)
	}
	return template
}

// templates are the templates this test binary's tests clone, by key, each resolved once: Open's
// (openKey), which is the server's (serverTemplate) and which Run leaves on the server, and each
// OpenFrom caller's, each Filled's and each Built's, which the binary made and Run drops.
var templates = struct {
	sync.Mutex
	byKey map[string]*templateDatabase
}{byKey: map[string]*templateDatabase{}}

// templateDatabase is one template: once makes it, or finds it, name is its database, and err is
// why it could not be made.
type templateDatabase struct {
	once sync.Once
	name string
	err  error
}

// templateEntry is the entry of key in templates, made where none is yet: the one place an entry
// is made, for makeOpen and makeTemplate.
func templateEntry(key string) *templateDatabase {
	templates.Lock()
	defer templates.Unlock()
	entry := templates.byKey[key]
	if entry == nil {
		entry = &templateDatabase{}
		templates.byKey[key] = entry
	}
	return entry
}

// emptyTemplate is the database each build of Open's template (serverTemplate), each OpenFrom
// caller's template, each template of a Built whose From is Template1 and Empty's database copy:
// template1, the one Postgres copies where a create database names none.
const emptyTemplate = "template1"

// CopyOf returns the connection string of a new database that is a file copy of source, a
// database this package handed t (Empty's, say), dropped after t ends, with JIT off: two databases
// that must hold the same rows take one restore and one copy rather than two restores. Postgres
// copies a database only while no session is connected to it, so source must have none open. A
// source that would connect anywhere but this package's server, read as pgx reads it (its host and
// port parameters and fallbacks included), or one this package did not make for a test, fails t.
func CopyOf(t testing.TB, source string) string {
	t.Helper()
	ready(t)
	config, err := pgconn.ParseConfig(source)
	if err != nil {
		// pgconn's error can quote the connection string's password, so none of it is printed.
		t.Fatalf("storetest.CopyOf: the source's connection string does not parse")
	}
	server, err := pgconn.ParseConfig(shared.server.String())
	if err != nil {
		t.Fatalf("storetest.CopyOf: this package's server's connection string does not parse")
	}
	at := hostPort(server.Host, server.Port)
	targets := append([]*pgconn.FallbackConfig{{Host: config.Host, Port: config.Port}}, config.Fallbacks...)
	for _, target := range targets {
		if to := hostPort(target.Host, target.Port); to != at || !strings.HasPrefix(config.Database, testDatabasePrefix) {
			t.Fatalf("storetest.CopyOf copies a %s database of this package's server %s, and the source is %q on %s",
				testDatabasePrefix, at, config.Database, to)
		}
	}
	return newTestDatabase(t, config.Database)
}

// hostPort is the address a connection to host and port dials.
func hostPort(host string, port uint16) string {
	return net.JoinHostPort(host, strconv.Itoa(int(port)))
}

// OpenFrom is Open for a database migrate brings to its schema instead of this tree's runner
// alone: it returns a store on a new database cloned from the template of key, dropped after t
// ends. The template is made once per key in the test binary (makeTemplate), by the first test
// that asks, or by RunEagerFrom before the tests when its From names the same key, and Run drops
// it: a new empty database whose connection string migrate is given, which migrate migrates and
// leaves with no connection open. That string's connect bound is the seconds left, when the
// template is made, until the binary's deadline less testwait's margin (testdb.WithConnectEnd with
// the connect end of the test that asks, or RunEagerFrom's), so a template first asked for long
// after the admin pool opened still fails on pgx's error inside the margin. A template whose
// migrate failed, or ended its test, fails every test that asks for it again.
func OpenFrom(t testing.TB, key string, migrate func(databaseURL string) error) *store.Store {
	t.Helper()
	return openTemplate(t, key, func(end time.Time, bounded bool) (string, error) {
		return makeFrom(key, migrate, end, bounded)
	}, nil)
}

// From names an OpenFrom template to make before the tests under MainEagerFrom or RunEagerFrom.
// Key is the same key its OpenFrom callers pass, in the namespace shared with Filled and Open.
// Migrate brings an empty database to the schema those callers need and closes every connection
// before it returns, as OpenFrom's migrate does. The first maker of Key supplies its migration.
type From struct {
	Key     string
	Migrate func(databaseURL string) error
}

// Filled is a template that holds rows, for the tests of a package that each need the same rows:
// Fill writes them once, into a copy of Open's template, or of From's where From is set, and each
// test that asks (OpenFilled) clones the result instead of writing them itself.
//
// Key names the template in the test binary, in the one namespace OpenFrom's keys are in, so no
// OpenFrom call and no other Filled names it. The template is made once per Key, with the Fill of
// whoever makes it: RunEager, where the package's TestMain names the Filled, otherwise the first
// test that asks, as OpenFrom's templates are.
//
// The template is a file copy of Open's (cloneStatement), resolved again where a sweep dropped it,
// or of From's template where From is set, which only Run drops (makeFilled), so it holds every
// migration and runs none again, and it runs with JIT off
// (testdb.WithoutJIT). Fill writes through database, a store opened on the template whose connects
// end by the maker's connect end (testdb.WithConnectEnd); ctx has no deadline, as a migrate's
// context has none. Fill gives back each connection it takes from database's pools before it
// returns, closing each pgx.Rows, releasing each pgxpool.Conn and closing each connection
// store.Pool.Listener or Dedicated took out of its pool: where one of them is still held as Fill
// returns, the template is not made, its error names Key, how many are held and what holds one,
// and the store's pools close once those connections are released, so the Fill hangs no test
// (fillThroughStore). A connection given back is no longer held, though its pool may still be
// closing it. Otherwise, once Fill returns, the store's pools are closed, and the template is
// closed to connections. Fill closes anything else it opens before it returns: Postgres refuses to
// clone a database another session is connected to. So before the template is closed, storetest
// reads the sessions still connected to it (noSessionLeftOpen), and where Fill left one open the
// template is not made: its error names Key and each such session's application_name, state and
// query. storetest ends none of them while it makes the template, since ending one would hide the
// leak; Run's drop of the template ends them at the binary's end, once the error has named Key. It
// first waits for Postgres to end the backends of the connections that database's pools closed as
// Fill returned, of each connection Fill took out of them and closed, and of any pool Fill opened
// from database.Pool.Config() and closed: each of those pools records the connections it closes,
// and storetest the ones Fill took out (fillThroughStore). A connection Fill opens otherwise and
// closes is in no record, and Postgres can still list it when storetest reads, which fails the
// template as a session left open does; a Fill that needs a connection of its own takes it from
// such a pool, or from store.Pool.Listener or Dedicated. A filled template whose Fill failed,
// still held a connection of database's pools or left a session open, or whose Open template, or
// From's, could not be made, fails every test that asks for it, with the error.
type Filled struct {
	// Key names the template in the test binary.
	Key string
	// Fill writes the template's rows through database.
	Fill func(ctx context.Context, database *store.Store) error
	// From, where set, is the Filled whose template this one copies in place of Open's, so Fill
	// writes on the rows From's Fill wrote, and none of them is written twice: makeFilled makes
	// From's template first where no caller has, and copies it once it is made. From names no
	// Filled that copies this one. Nil copies Open's.
	From *Filled
}

// OpenFilled is Open for a test that needs filled's rows: it returns a store on a new database
// cloned from filled's template, dropped after t ends. It skips t when DISPATCH_TEST_DATABASE_URL
// is unset. Where RunEager has not made it, the first test that asks makes filled's template
// (Filled), from Open's, which TestMain resolved (Run), or from From's, made first where no caller
// has.
func OpenFilled(t testing.TB, filled Filled) *store.Store {
	t.Helper()
	return openTemplate(t, filled.Key, func(end time.Time, bounded bool) (string, error) {
		return makeFilled(filled, end, bounded)
	}, nil)
}

// Built is a template that a process brings to its state, for example a Dispatch server that
// uploads and settles a document. OpenFrom starts with an empty database instead. Filled checks
// for open sessions as soon as Fill ends (noSessionLeftOpen), so it can fail on a process's
// session that Postgres is still ending.
//
// Key names the template in the same namespace as OpenFrom and Filled. RunEagerBuilt, where the
// package's TestMain names the Built, or otherwise the first test that asks for its Key, makes its
// template as a file copy of From's template, making From's first if needed. If From is nil, the
// source is Open's migrated template, the server's. If From is Template1, the source is template1,
// an empty database, as OpenFrom's is (Template1).
//
// Build gets the template's connection string, whose connects end by the maker's connect end
// (testdb.WithConnectEnd). Its context has no deadline. After Build returns, storetest closes the
// template to new connections without reading its sessions. Postgres waits up to five seconds
// for any session still ending when it copies the template. If Build returns an error or ends
// its test, every later caller fails with the template's error.
type Built struct {
	Key   string
	From  *Built
	Build func(ctx context.Context, databaseURL string) error
}

// Template1 is the From of a Built whose template copies template1, an empty database, as
// OpenFrom's does, rather than Open's migrated template: for a Build that brings a database from
// empty to a schema of its own, such as an earlier release's, which Open's has already passed.
// storetest knows it by this pointer alone and treats it as template1 wherever it reads a From: it
// runs no Build for it, makes no template of it and drops nothing for it. Name it only as a From,
// never as the Built a test opens (OpenBuilt) or a TestMain makes (MainEagerBuilt, RunEagerBuilt):
// it has no Build.
var Template1 = &Built{Key: emptyTemplate}

// OpenBuilt returns a store on a new database cloned from built's template and drops the clone
// after t ends. Tests clone the state Build wrote instead of running the process again. It skips t
// when DISPATCH_TEST_DATABASE_URL is unset. Where RunEagerBuilt has not made it, the first test
// that asks makes built's template (Built).
func OpenBuilt(t testing.TB, built Built) *store.Store {
	t.Helper()
	return openTemplate(t, built.Key, func(end time.Time, bounded bool) (string, error) {
		return makeBuilt(built, end, bounded)
	}, nil)
}

// openTemplate is what Open, OpenFrom, OpenFilled and OpenBuilt share: it makes sure t can have a
// database (ready), has maker answer the template of key under t's connect end (testdb.ConnectEnd),
// failing t where it could not be made, and returns a store on a new database cloned from it,
// dropped after t ends. again, Open's alone, answers the template once more under the same end
// where the clone finds it gone (clone).
func openTemplate(t testing.TB, key string, maker, again func(end time.Time, bounded bool) (string, error)) *store.Store {
	t.Helper()
	ready(t)
	end, bounded := testdb.ConnectEnd(t)
	name, err := maker(end, bounded)
	if err != nil {
		t.Fatalf("prepare template database %q: %v", key, err)
	}
	var resolveAgain func() (string, error)
	if again != nil {
		resolveAgain = func() (string, error) { return again(end, bounded) }
	}
	return clone(t, name, resolveAgain)
}

// makeFrom answers the template of key, made where no caller has made it yet (makeTemplate): a new
// empty database (emptyTemplate) whose connection string migrate is given. It is what OpenFrom's
// templates and each From under RunEagerFrom share.
func makeFrom(key string, migrate func(databaseURL string) error, end time.Time, bounded bool) (string, error) {
	return makeTemplate(key, end, bounded, emptyTemplate, nil, "migrate", func(_, databaseURL string) error {
		return migrate(databaseURL)
	})
}

// makeOpen answers Open's template, the server's, which it resolves once in the test binary
// (resolveOpen) where no caller has: Run does before the tests wherever a test could ask
// (eagerServer), under TestMain's connect end, so a test finds it resolved; were none to have, the
// first test that asks would, under its own. Its entry is openKey's, for Open, makeFilled,
// makeBuilt and Run, which Run leaves on the server.
func makeOpen(end time.Time, bounded bool) (string, error) {
	entry := templateEntry(openKey)
	entry.once.Do(func() { entry.name, entry.err = resolveOpen(end, bounded) })
	return entry.name, entry.err
}

// makeFilled answers filled's template, made where no caller has made it yet (makeTemplate), as a
// copy of Open's, which it resolves first where no caller has (makeOpen), and again, once, where
// the copy finds it gone (createFrom, through resolveOpenTiming), as Open's clone does; or, where
// filled.From is set, as a copy of From's template, which it makes first where no caller has
// (makeFilled), and which only Run drops, so it is not resolved again. Where the template it
// copies could not be made it answers that template's error, which is every later caller's too,
// since each is made once. Once the Fill has returned, and before the template is closed to
// connections, the template fails where the Fill still held a connection of its store's pools, or
// those pools did not close (fillThroughStore), or where it left a session connected to the
// template (noSessionLeftOpen).
func makeFilled(filled Filled, end time.Time, bounded bool) (string, error) {
	// makeTemplate's timing includes this retry, so its resolve must not append another line for
	// the same time. The resolve's human log and creation error are still returned unchanged.
	fromKey, again := openKey, func() (string, error) { return resolveOpenTiming(end, bounded, false) }
	var from string
	var err error
	if filled.From != nil {
		fromKey, again = filled.From.Key, nil
		from, err = makeFilled(*filled.From, end, bounded)
	} else {
		from, err = makeOpen(end, bounded)
	}
	if err != nil {
		return "", fmt.Errorf("prepare the template it copies, %q: %w", fromKey, err)
	}
	return makeTemplate(filled.Key, end, bounded, from, again, "fill", func(name, databaseURL string) error {
		closed, err := fillThroughStore(filled.Key, databaseURL, filled.Fill)
		if err != nil {
			return err
		}
		return noSessionLeftOpen(filled.Key, name, closed, end, bounded)
	})
}

// makeBuilt prepares the source before asking makeTemplate to copy it. A failure to prepare the
// source names its key so the caller can tell which template failed. Where From is nil the source
// is Open's template, the server's, which it resolves again, once, where the copy finds it gone,
// as makeFilled does. Where From is Template1 the source is template1 (emptyTemplate), for which
// it builds and makes nothing, and which no sweep drops. Any other From's template is the binary's
// own, made first where no caller has, which no sweep drops either.
func makeBuilt(built Built, end time.Time, bounded bool) (string, error) {
	fromKey := openKey
	var from string
	var again func() (string, error)
	var err error
	switch built.From {
	case nil:
		from, err = makeOpen(end, bounded)
		again = func() (string, error) { return resolveOpenTiming(end, bounded, false) }
	case Template1:
		from = emptyTemplate
	default:
		fromKey = built.From.Key
		from, err = makeBuilt(*built.From, end, bounded)
	}
	if err != nil {
		return "", fmt.Errorf("prepare the template it copies, %q: %w", fromKey, err)
	}
	return makeTemplate(built.Key, end, bounded, from, again, "build", func(_, databaseURL string) error {
		return built.Build(context.Background(), databaseURL)
	})
}

// leftOpenQueryShown is how many characters of a session's query noSessionLeftOpen's error
// quotes; a longer query is cut there and ends in "…". Postgres keeps up to
// track_activity_query_size of it, 1 kB by default, and an error that quoted that much of each
// session would bury the key.
const leftOpenQueryShown = 200

// noSessionLeftOpen answers an error where a Filled's Fill, whose key is key, returned leaving a
// session connected to its template, the database template names. Postgres refuses to clone a
// database another session is connected to: each clone waits five seconds for the session to end,
// then fails with an error that names only the template's random database ("is being accessed by
// other users"), not the Filled whose Fill left the session. The error names key and each session
// found, by its application_name, its state and its query (cut to leftOpenQueryShown). It ends
// none of them: ending one here would hide the Fill's leak. Run's drop of the template ends them
// at the binary's end (dropThenForce), once this error has named key.
//
// It reads pg_stat_activity on an admin connection, whose wait is adminExecUntil's (bounded by end
// where bounded). That connection is on the server's postgres database, so it is never among the
// sessions read, and only client backends count: an autovacuum worker can be on the template, and
// a clone ends one rather than fail. closed are the backends of the connections the Fill's pools
// closed, and of those the Fill took out of them and closed (fillThroughStore), which Postgres can
// still list for a moment. It waits through testwait (InHelper, whose one bound is the binary's
// deadline less testwait's margin) until none of them is listed, which comes true as soon as
// Postgres has ended them; any session listed then is one the Fill left open, and it fails at
// once.
//
// Only a Fill supplies the backend identifiers to this check. It cannot tell a migration
// backend that is still ending from a connection the migration left open. It would fail
// migrations that left none, so those use the bounded grace in WaitForNoClientSessions.
func noSessionLeftOpen(key, template string, closed []int32, end time.Time, bounded bool) error {
	connection, err := acquireAdminUntil(end, bounded, nil)
	if err != nil {
		return err
	}
	defer connection.Release()
	var sessions []templateSession
	var readErr error
	what := fmt.Sprintf("Postgres to end the backends of the %d connections that the pools of Filled %q closed, or its Fill took out of them and closed, as its Fill returned, on its template %s", len(closed), key, template)
	if err := testwait.InHelper("storetest", what, func() bool {
		sessions, readErr = templateSessions(context.Background(), connection, template)
		return readErr != nil || !slices.ContainsFunc(sessions, func(session templateSession) bool {
			return slices.Contains(closed, session.pid)
		})
	}); err != nil {
		return err
	}
	if readErr != nil {
		return fmt.Errorf("read the sessions connected to the template database: %w", readErr)
	}
	if len(sessions) == 0 {
		return nil
	}
	found := make([]string, len(sessions))
	for i, session := range sessions {
		found[i] = fmt.Sprintf("application_name %q, state %q, query %q", session.application, session.state, session.query)
	}
	return fmt.Errorf("the Fill of Filled %q returned with %d session(s) still connected to its template %s, which Postgres refuses to clone; a Fill closes each connection it opens before it returns, and storetest ends none before its teardown drops the template: %s",
		key, len(sessions), template, strings.Join(found, "; "))
}

// WaitForNoClientSessions checks a migrated database from the admin database without
// ending any client sessions. It gives backends five seconds to exit. At expiry, a fresh
// read with a separate one-second budget decides the result. An empty final read passes,
// even if an earlier read found clients. Both bounds respect the test deadline.
func WaitForNoClientSessions(t testing.TB, databaseURL string) error {
	t.Helper()
	config, err := store.ConnConfig(databaseURL)
	if err != nil {
		return err
	}
	ready(t)
	end, bounded := testdb.ConnectEnd(t)
	admin, err := acquireAdminUntil(end, bounded, nil)
	if err != nil {
		return fmt.Errorf("acquire admin connection to check client sessions: %w", err)
	}
	defer admin.Release()
	testCtx := testwait.Context(t)
	ctx, cancel := context.WithTimeout(testCtx, 5*time.Second)
	defer cancel()
	ticker := time.NewTicker(testwait.Poll)
	defer ticker.Stop()
	for ctx.Err() == nil {
		sessions, err := templateSessions(ctx, admin, config.Database)
		if err != nil {
			if ctx.Err() == context.DeadlineExceeded && errors.Is(err, context.DeadlineExceeded) {
				break
			}
			return fmt.Errorf("read client sessions on %q: %w", config.Database, err)
		}
		if len(sessions) == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}

	// An interrupted query may have closed its connection. Give it back before the final read.
	admin.Release()
	finalCtx, cancelFinal := context.WithTimeout(testCtx, time.Second)
	defer cancelFinal()
	finalAdmin, err := shared.admin.Acquire(finalCtx)
	if err != nil {
		return fmt.Errorf("acquire admin connection for final read of client sessions on %q: %w", config.Database, err)
	}
	defer finalAdmin.Release()
	sessions, err := templateSessions(finalCtx, finalAdmin, config.Database)
	if err != nil {
		return fmt.Errorf("final read of client sessions on %q: %w", config.Database, err)
	}
	if len(sessions) == 0 {
		return nil
	}
	found := make([]string, len(sessions))
	for i, session := range sessions {
		found[i] = fmt.Sprintf("pid %d, application_name %q, state %q", session.pid, session.application, session.state)
	}
	return fmt.Errorf("client sessions still connected to %q after waiting for exit: %s", config.Database, strings.Join(found, "; "))
}

// templateSession is a client session connected to a template database, as pg_stat_activity lists
// it.
type templateSession struct {
	pid                       int32
	application, state, query string
}

// templateSessions reads the client sessions connected to template, oldest first, each query cut
// to leftOpenQueryShown characters.
func templateSessions(ctx context.Context, connection *pgxpool.Conn, template string) ([]templateSession, error) {
	rows, err := connection.Query(ctx, `
		select pid, coalesce(application_name, ''), coalesce(state, ''),
			left(coalesce(query, ''), $2) || case when length(query) > $2 then '…' else '' end
		from pg_stat_activity
		where datname = $1 and backend_type = 'client backend'
		order by backend_start, pid`, template, leftOpenQueryShown)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (templateSession, error) {
		var session templateSession
		err := row.Scan(&session.pid, &session.application, &session.state, &session.query)
		return session, err
	})
}

// makeTemplate answers the template of key, which it makes once per key in the test binary,
// through the entries OpenFrom, OpenFilled, OpenBuilt, RunEager and RunEagerBuilt share
// (templates), where no caller has made it yet: a new database that copies from's files
// (cloneStatement), or, where from is gone and again is not nil, the files of what again answers
// (createFrom: OpenFilled's from is Open's template, the server's, and so is a Built's whose From
// is nil; OpenFrom's is template1, as is a Built's whose From is Template1, and another Built's is
// the binary's own, and those take none), runs with JIT off, is brought to what the template holds
// by fill, given its name and its connection string, and is then closed to connections. Each
// template it makes is the binary's own, which Run drops; Open's, the server's, is
// serverTemplate's. end and bounded are its maker's connect end, a test's (testdb.ConnectEnd) or
// TestMain's (testwait.MainGiveUpAt): they bound each of its admin
// statements' wait (adminExecUntil) and the connects of fill's connection string
// (testdb.WithConnectEnd). step names fill in fill's error ("<step> template database: …") and in
// the error a fill that ended its test leaves. A caller after the maker gets what the maker got:
// the template's database, or why it could not be made.
func makeTemplate(key string, end time.Time, bounded bool, from string, again func() (string, error), step string, fill func(name, databaseURL string) error) (string, error) {
	entry := templateEntry(key)
	entry.once.Do(func() {
		// Set first, and cleared only once fill returns, so a fill that ends its test
		// (t.Fatal) leaves a template no later test clones.
		entry.err = fmt.Errorf("the test that made it ended before its %s returned", step)
		began := time.Now()
		name, err := runDatabaseName("dispatch_template_")
		if err != nil {
			entry.err = err
			return
		}
		// The template is a file copy of from, for the reason each clone of it is one.
		if _, err := createFrom(from, again, func(from string) error {
			return adminExecUntil(end, bounded, cloneStatement(name, from))
		}); err != nil {
			entry.err = fmt.Errorf("create template database: %w", err)
			return
		}
		// Named once it exists, so Run drops exactly the templates that were made.
		entry.name = name
		if err := productionSettings(end, bounded, name, "the template database"); err != nil {
			entry.err = err
			return
		}
		connect, err := testdb.WithConnectEnd(databaseURL(shared.server, name), end, bounded)
		if err != nil {
			entry.err = err
			return
		}
		if err := fill(name, connect); err != nil {
			entry.err = fmt.Errorf("%s template database: %w", step, err)
			return
		}
		if withoutOwableIndexes {
			if err := throughStore(connect, dropOwableIndexes); err != nil {
				entry.err = fmt.Errorf("drop the owable indexes of the template database: %w", err)
				return
			}
		}
		// Postgres refuses to clone a database another session is connected to. Refusing
		// connections to the template keeps any stray session from making a clone wait or fail.
		if err := adminExecUntil(end, bounded, "alter database "+name+" with allow_connections false"); err != nil {
			entry.err = fmt.Errorf("close template database to connections: %w", err)
			return
		}
		// The template's timing line, once per template of the binary (testservicetiming.Template),
		// under Main as under RunEager; one that cannot be written fails each test that asks.
		entry.err = testservicetiming.Template(time.Since(began), testdb.Endpoint(shared.server.String()))
	})
	return entry.name, entry.err
}

// cloneStatement returns the create database that makes name a copy of template's files rather
// than a copy through the write-ahead log (the package comment says why).
func cloneStatement(name, template string) string {
	return "create database " + pgx.Identifier{name}.Sanitize() + " template " + pgx.Identifier{template}.Sanitize() + " strategy file_copy"
}

func productionSettings(end time.Time, bounded bool, name, what string) error {
	if err := adminExecUntil(end, bounded, testdb.WithoutJIT(name)); err != nil {
		return fmt.Errorf("turn JIT off on %s: %w", what, err)
	}
	if err := adminExecUntil(end, bounded, testdb.WithRoleStatementTimeout(name, store.RoleStatementTimeout)); err != nil {
		return fmt.Errorf("give the role its statement_timeout on %s: %w", what, err)
	}
	return nil
}

// createDatabase creates name from template and sets JIT and the role's statement timeout on
// one admin connection. It registers the drop as soon as creation succeeds, even if a later
// setting fails, and returns the connection before its caller reports an error.
func createDatabase(t testing.TB, name, template string, timing *cloneTiming) (createErr, settingsErr error) {
	end, bounded := testdb.ConnectEnd(t)
	connection, err := acquireAdminUntil(end, bounded, timing)
	if err != nil {
		return err, nil
	}
	defer connection.Release()

	ctx := context.Background()
	executing := time.Now()
	defer func() {
		timing.end = time.Now()
		timing.create += timing.end.Sub(executing)
	}()
	if _, err := connection.Exec(ctx, cloneStatement(name, template)); err != nil {
		return err, nil
	}
	testcleanup.Add(t, func() { dropDatabase(name) })
	what := "the clone " + name
	if template == emptyTemplate {
		what = name
	}
	if _, err := connection.Exec(ctx, testdb.WithoutJIT(name)); err != nil {
		return nil, fmt.Errorf("turn JIT off on %s: %w", what, err)
	}
	if _, err := connection.Exec(ctx, testdb.WithRoleStatementTimeout(name, store.RoleStatementTimeout)); err != nil {
		return nil, fmt.Errorf("give the role its statement_timeout on %s: %w", what, err)
	}
	return nil, nil
}

// adminExecUntil runs one of makeTemplate's statements on the admin pool. Its
// wait for one of the pool's connections ends by end, the connect end of the test
// (testdb.ConnectEnd) or of TestMain (testwait.MainGiveUpAt), or a second from now where less than
// one is left: testdb.TimeoutUntil, the rule each new connection's connect bound follows
// (openAdmin). That one bound ends the wait whatever it waits for: the pool's semaphore, while
// drops or other statements hold all four of its connections (MaxConns); a new connection's
// connect, where the pool has none idle; and pgxpool's ping of a connection idle more than a
// second. So past the connect end the wait for a busy pool and that ping get one second, and a new
// connection's connect has a second of its own. A drop holds a connection while the server holds
// its login, so a statement whose wait had no bound waited for four such drops past the connect
// end, into go test's alarm
// (TestATestsAdminStatementEndsByTheConnectEndWhileDropsHoldThePool, and in CI
// TestATestsAdminStatementEndsByTheConnectEndWhileEveryAdminConnectionIsHeld). The statement
// itself then runs with no bound of this package's, so a test that makes one after its connect
// end, on a server that answers, still gets its database once its wait has a connection within
// that second: a deadline on the statement failed docs' leak-check child, whose template, under
// load, was still being made 5 s past its connect end. So a statement that hangs once it has its
// connection, on a server that accepted it and never answers, is bounded only by go test's alarm,
// and in TestMain, where m.Run has not started that alarm yet, by cmd/go's kill: the connect end
// is too short a bound for it, and this package names no other. Without bounded (a t that names no
// deadline, or TestMain under -timeout 0) the wait has none. A failed wait says how long it waited
// and its bound ("wait for an admin connection (waited 1.001s of a 1s bound)"), so a reader can
// tell a wait that ran out from one that never waited. The wait is measured from before its
// deadline is set, so one that ran out reads at least its bound.
func adminExecUntil(end time.Time, bounded bool, statement string) error {
	connection, err := acquireAdminUntil(end, bounded, nil)
	if err != nil {
		return err
	}
	defer connection.Release()
	_, err = connection.Exec(context.Background(), statement)
	return err
}

// acquireAdminUntil is adminExecUntil's wait for one of the admin pool's connections, with its
// bound and its error, for a caller that runs more than one statement on the connection
// (noSessionLeftOpen, WaitForNoClientSessions). The caller releases it.
func acquireAdminUntil(end time.Time, bounded bool, timing *cloneTiming) (*pgxpool.Conn, error) {
	began := time.Now()
	if timing != nil && timing.start.IsZero() {
		timing.start = began
	}
	ctx, cancel := context.Background(), func() {}
	var timeout time.Duration
	if bounded {
		timeout = testdb.TimeoutUntil(end)
		ctx, cancel = context.WithTimeout(ctx, timeout)
	}
	connection, err := shared.admin.Acquire(ctx)
	acquired := time.Now()
	cancel()
	if timing != nil {
		timing.wait += acquired.Sub(began)
	}
	if err != nil {
		if timing != nil && !timing.end.IsZero() {
			// A create ran, but a later wait failed: for the create after again resolved the
			// template (createTestDatabase).
			timing.end = acquired
		}
		bound := "no"
		if bounded {
			bound = "a " + timeout.String()
		}
		return nil, fmt.Errorf("wait for an admin connection (waited %s of %s bound): %w", acquired.Sub(began).Round(time.Millisecond), bound, err)
	}
	return connection, nil
}

// DefaultParallel is how many tests of a package run at once when its TestMain calls
// SetDefaultParallel and the command line names no -parallel: four, the parallelism the
// build-cluster measurement of those packages ran at (a 4-CPU pod) and go test's default on CI's
// 4-CPU runner. Left to go test's default of GOMAXPROCS, a machine with more CPUs would run more of
// them at once than any run has measured. A package measured at a number of its own sets that
// number in its own TestMain, with its reason (internal/dispatch/api, internal/dispatch/docs).
const DefaultParallel = 4

// SetDefaultParallel sets the test binary's default -parallel to DefaultParallel. A package's
// TestMain calls it before Main, Run, MainEager, RunEager, MainEagerBuilt or RunEagerBuilt, and so
// before the command line is parsed (by Run before the tests, where DISPATCH_TEST_DATABASE_URL
// is set, or by m.Run), where a -parallel still wins.
func SetDefaultParallel() {
	if err := flag.Set("test.parallel", strconv.Itoa(DefaultParallel)); err != nil {
		panic("storetest: set the default -parallel: " + err.Error())
	}
}

var defaultDecorators []store.Decorator

// SetDefaultDecorators gives the stores this package opens, those reopened from them (Reopened,
// Traced, Planned) and a Filled's the decorators the package's code is served through in
// production: a package whose tests read at a cut gives asof.Decorate. TestMain calls it before Main,
// Run or an eager variant, so no store is open before it.
func SetDefaultDecorators(decorators ...store.Decorator) { defaultDecorators = decorators }

// Main takes the binary's slots of the server's test connection budget, finds or makes Open's
// template on the server, runs the package's tests, then drops every template of the binary's own
// they were cloned from beside their databases' drops, and waits for all of them (Run). Open's
// template, the server's, stays for the next test process. A package whose tests call Open uses it
// as its TestMain: func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }. It is the default:
// each other template is made by the first test that asks for it, which pays for it. MainEager
// makes the filled templates before the tests too.
func Main(m *testing.M) int { return Run(func() int { return testwait.Run(m) }) }

// Run is Main for a package whose tests also need another harness's Main, which runs the tests
// itself, through testwait.Run: run runs the package's tests through that Main, and Run does what
// Main does before and after them. internal/dispatch/delivery shares one merge-window origin across
// its tests (mergewindowtest.Main):
// func TestMain(m *testing.M) { os.Exit(storetest.Run(func() int { return mergewindowtest.Main(m) })) }.
//
// Before run, where a test could ask for a database (eagerServer), it takes the binary's slots
// of the test connection budget of the server DISPATCH_TEST_DATABASE_URL names (testdb.MainSlots,
// with no Dispatch processes; RunProcesses takes them for a package that runs some). Where
// MainSlots refuses the run it answers 1 and runs neither run nor the template setup.
//
// Before run it finds or makes Open's template on the server DISPATCH_TEST_DATABASE_URL names
// (resolveOpen), so no test pays for it, and writes one line to stderr, naming the server by the
// URL's host and port alone: `storetest: Open's template <name> on <host:port> found in <d>`,
// `storetest: Open's template <name> on <host:port> made in <d>`, or `storetest: Open's template
// on <host:port> could not be made after <d>: <error>`. A service with a declared Bazel snapshot
// requires its template before running any cases, even in a lazy suite. On a native server a
// build error stays in the entry, and each test that asks for that template fails with it.
// The resolver uses the process's template connection alone (templateConn) and opens no admin pool:
// the first test that asks opens that (ready), with its own connect end. Its connect end is
// testwait.MainGiveUpAt, the -timeout flag's deadline from the process's start less testwait's
// margin, which is no later than any test's (testdb.ConnectEnd): it bounds the template
// connection's connect, the wait for the build lock and the connects of the migrate's connection
// string (serverTemplate), and the bounds the migration runner arms in the build of Open's
// template end by it (templateClock; its lock_timeout ends there too, testdb.LockTimeoutUntil).
// go test's alarm starts only in m.Run, so a statement that hangs once it has its connection is
// bounded here only by cmd/go's kill; the time this takes is the binary's before the tests, which
// testdb.TeardownGrace's margin under that kill counts. It makes nothing, and the tests skip or
// fail as they would, where DISPATCH_TEST_DATABASE_URL is unset or cannot be parsed, and where the
// command line names -test.list: go test -list runs TestMain and no test (eagerServer). It reads
// the command line (-test.list, -test.parallel, -test.timeout) before run, and so parses it, as
// m.Run would: a package whose TestMain calls SetDefaultParallel calls it before Run. So a run of
// one test by name, even one that opens no database, takes its slots and looks for Open's
// template, and makes it where the server holds none of this migration set for this login.
//
// After run its wait for the drops is bounded (testdb.TeardownDeadline: testdb.TeardownGrace past
// the -timeout, counted from the start of the tests, and five minutes from their end under
// -timeout 0). go test's alarm stops when the tests return, so a wait with no bound for a drop the
// server never answers held the binary until cmd/go's kill ("ran too long", which names no drop
// and no database), and for ever under -timeout 0. No drop has a deadline of its own: a
// cancel request does end a drop's barrier wait, and ends the drop with it, leaving the database
// on the server (measured on PostgreSQL 18.6 and 16), so each drop runs to its end or to the
// process's exit, whose closed socket the server does not read while a drop waits: the server
// finishes the drop once the backend it waits on accepts the barrier. The drops of the binary's
// own templates, every one but Open's, start as soon as the tests return, beside the drops their
// cleanups started: a clone is a database of its own, so no template's drop waits on one. One
// wait, under the one bound, covers them all, so at the bound Run names every database whose drop
// is still in flight, templates among them, with the statement it ran; a template's drop that
// could start only after the clones' left every template unnamed and its drop unsent once a
// clone's drop reached the bound. Each of those templates is dropped through dropThenForce, as a
// test's database is. At the bound Run reads once what the server's backends wait on
// (testdb.WaitingOn), and returns the tests' exit code with the failures of the drops that ended,
// since every test has reported by then. It leaves the admin pool open, because closing it waits
// for the connections those drops hold; the process's exit closes them, and a database whose drop
// the server never read stays on the server under the name Run printed until a sweep of a later
// binary drops it, once this binary's owner connection has ended (sweepOrphans). Where every drop
// ended, Run closes the owner connection, and so lets the run's lock go. Where this binary's sweep
// of the databases that ended runs left has not ended once the drops' wait is over, Run writes a
// line that says so, and waits for it no longer: what that sweep did not reach is the next
// sweep's, and the exit code stays the tests'.
//
// Where every drop ended and the process opened a template connection, it then writes one more
// line, read on that connection under the same bound (listSharedTemplates): `storetest: shared
// templates on <host:port> after this binary's tests: <names>`, each database on the server whose
// name begins with Open's scheme's prefix. Where a drop did not end it writes none.
func Run(run func() int) int {
	return runPackage(0, 0, func(int) int { return run() }, true, nil, nil, nil)
}

// RunProcesses is RunEager for a package whose tests start Dispatch server processes beside their
// tests (cmd/dispatch): it takes, with the binary's tests, a slot for each of up to most processes
// at once, and runs with no fewer than fewest however few slots it took (testdb.MainSlots), then
// makes Open's template and each of filled's as RunEager does, unless eager is false. In that case
// every template is built only if a test asks for it. run gets how many processes it
// may run at once after the take: the take's Processes, and most where Run takes nothing (no
// server, -test.list) or the binary is a copy of one that holds slots. cmd/dispatch's TestMain
// sizes its process slots by it (dispatchSlots).
func RunProcesses(most, fewest int, run func(processes int) int, eager bool, filled ...Filled) int {
	return runPackage(most, fewest, run, eager, nil, filled, nil)
}

// MainEager is Main for a package whose tests should not pay for its filled templates either:
// before the tests it resolves Open's template, as Main does, then makes each of filled's
// (Filled), as RunEager says. Such a package's TestMain is func TestMain(m *testing.M) {
// os.Exit(storetest.MainEager(m, filled...)) }, where filled are the Filled its tests pass to
// OpenFilled, or none.
func MainEager(m *testing.M, filled ...Filled) int {
	return RunEager(func() int { return testwait.Run(m) }, filled...)
}

// MainEagerFrom is MainEager with OpenFrom templates too: before the tests it resolves Open's
// template, as Main does, then makes each of filled's and each of from's beside them, as
// RunEagerFrom says.
func MainEagerFrom(m *testing.M, from []From, filled ...Filled) int {
	return RunEagerFrom(func() int { return testwait.Run(m) }, from, filled...)
}

// RunEager is Run, but before run, once Open's template is resolved, it also makes each of
// filled's templates, in order, each once, through the entries OpenFilled reads (makeTemplate), so
// the tests find them made and none pays for them. Under Main the first test that calls OpenFilled
// pays for its template; under RunEager TestMain pays it. The time moves from that test to
// TestMain and is not saved: it stays in the package's time, which go test prints beside the
// package. So a run of one test by name, even one that opens no database, pays for every template
// RunEager makes, where under Main it pays only for those it asks for. With no filled it is Run.
//
// Where filled names a template, it opens the admin pool before the tests with TestMain's connect
// end, as ready would with a test's (openAdmin), so the pool's new connections take it for the
// rest of the run; each of its admin statements' wait ends by it (adminExecUntil); and each Fill
// is given a connection string bounded by it (testdb.WithConnectEnd). With no filled, the first
// test that asks opens the pool, as under Main. After each filled template it writes one line to
// stderr: `storetest: template "<key>" made in <d>`, or `storetest: template "<key>" could not be
// made after <d>: <error>`. A template that could not be made does not stop the run: its entry
// keeps the error, and each test that asks for the template fails with it, as each test that asks
// for one whose first maker failed does under Main. It makes nothing where Run makes nothing.
func RunEager(run func() int, filled ...Filled) int {
	return runPackage(0, 0, func(int) int { return run() }, true, nil, filled, nil)
}

// RunEagerFrom is RunEager with OpenFrom templates too: once Open's template is resolved it makes
// each Filled in filled, in order, and each From in from beside them, since a From copies no other
// template; OpenFrom with the same Key reuses the template without running Migrate again; it uses
// RunEager's bounds, logging and failure handling, and makes nothing where Run makes nothing.
func RunEagerFrom(run func() int, from []From, filled ...Filled) int {
	return runPackage(0, 0, func(int) int { return run() }, true, from, filled, nil)
}

// MainEagerBuilt is MainEager for a package whose tests pass Built templates to OpenBuilt: before
// the tests it resolves Open's template, as Main does, then makes each of built's, as
// RunEagerBuilt says. Such a package's TestMain is func TestMain(m *testing.M) {
// os.Exit(storetest.MainEagerBuilt(m, built...)) }, where built are the Built its tests pass to
// OpenBuilt.
func MainEagerBuilt(m *testing.M, built ...Built) int {
	return RunEagerBuilt(func() int { return testwait.Run(m) }, built...)
}

// RunEagerBuilt is RunEager for Built templates: before run, once Open's template is resolved, it
// makes each of built's templates, in order, each once, through the entries OpenBuilt reads
// (makeBuilt), and the Built its From field names first where no caller has made it, so a From
// that two of them share is made once; for a From that is Template1 it makes nothing. Its admin
// pool, its bounds and a template that could not be made are as RunEager says, and it writes
// RunEager's line for each of built's, whose time takes in each From it made first. Run drops each
// template it made after run, each From among them, and never template1. With no built it is Run.
func RunEagerBuilt(run func() int, built ...Built) int {
	return runPackage(0, 0, func(int) int { return run() }, true, nil, nil, built)
}

// runPackage is what Run, RunProcesses, RunEager, RunEagerFrom and RunEagerBuilt do: before run,
// where a test could ask for a database (eagerServer), the take of the binary's slots for its tests
// and up to most Dispatch processes, no fewer than fewest (testdb.MainSlots), which ends the binary
// with 1 where MainSlots refuses the run, and optionally the step makeEagerly takes; then run, given the
// processes the take allows; then the drops of the binary's own templates beside its databases',
// the wait for all of them under the teardown's bound, and the listing of the server's templates.
func runPackage(most, fewest int, run func(processes int) int, eager bool, from []From, filled []Filled, built []Built) int {
	shared.main = true
	processes := most
	if raw, ok := eagerServer(); ok {
		slots, ok := testdb.MainSlots(raw, most, fewest)
		if !ok {
			return 1
		}
		processes = slots.Processes
		if os.Getenv(bazelTemplateEnv) == "1" {
			if _, err := makeOpen(testwait.MainGiveUpAt()); err != nil {
				return 1
			}
		}
		if eager {
			makeEagerly(raw, from, filled, built)
		}
	}
	started := time.Now()
	shared.dropMu.Lock()
	shared.teardownEnd = testdb.TeardownDeadline(started)
	shared.dropMu.Unlock()
	code := run(processes)
	clones.print(os.Stderr, time.Since(started))
	bound := testdb.TeardownDeadline(started)
	ended := true
	if shared.admin != nil {
		templates.Lock()
		names := make([]string, 0, len(templates.byKey))
		for key, entry := range templates.byKey {
			if entry.name != "" && key != openKey {
				names = append(names, entry.name)
			}
		}
		templates.Unlock()
		for _, name := range names {
			goDrop(name, func() string { return dropThenForce(name, "template database") })
		}
		if ended = awaitDrops(started, bound); ended {
			shared.admin.Close()
			closeWithin(shared.owner)
		}
	}
	if shared.sweeping.Load() != 0 {
		fmt.Fprintln(os.Stderr, "storetest: this binary's sweep of the databases that ended runs left had not ended when its teardown did: what it did not reach is the next sweep's")
	}
	if ended {
		listSharedTemplates(bound)
	}
	return withDropFails(code)
}

// eagerServer is the server Run resolves Open's template on, and RunEager, RunEagerFrom and
// RunEagerBuilt make their templates on: the one serverVariable's variable names. It answers
// false where they make none: the variable is unset or cannot be parsed, for which ready skips or
// fails each test that asks, or the command line names -test.list, under which m.Run lists the
// tests and runs none. It parses the command line when nothing has yet, as m.Run would.
func eagerServer() (string, bool) {
	raw, set, err := serverFromEnv()
	if !set || err != nil {
		return "", false
	}
	if !flag.Parsed() {
		flag.Parse()
	}
	list := flag.Lookup("test.list")
	return raw, list == nil || list.Value.String() == ""
}

// makeEagerly is the step Run, RunEager, RunEagerFrom and RunEagerBuilt take before the tests, on
// the server raw names, under TestMain's connect end (testwait.MainGiveUpAt): it resolves Open's
// template (makeOpen) on the template connection alone, and, where filled, built or from names a
// template, opens the admin pool, as ready would, and makes each of filled's and then each of
// built's in order on one goroutine, and each of from's on a goroutine of its own beside them,
// writing one line to stderr for each; it returns once every one is made or failed. Where the
// admin pool could not be opened it makes none of them, and each line says why; ready then fails
// each test that asks with the same error, as under Main.
func makeEagerly(raw string, from []From, filled []Filled, built []Built) {
	end, bounded := testwait.MainGiveUpAt()
	// Its error stays in Open's entry, for each test that asks; resolveOpen wrote its line.
	_, _ = makeOpen(end, bounded)
	if len(filled) == 0 && len(built) == 0 && len(from) == 0 {
		return
	}
	shared.once.Do(func() { shared.err = openAdmin(raw, end, bounded) })
	made := func(key string, build func() (string, error)) {
		began := time.Now()
		var err error
		if shared.err != nil {
			err = fmt.Errorf("open the admin pool: %w", shared.err)
		} else {
			_, err = build()
		}
		took := time.Since(began).Round(time.Millisecond)
		if err != nil {
			fmt.Fprintf(os.Stderr, "storetest: template %q could not be made after %s: %v\n", key, took, err)
			return
		}
		fmt.Fprintf(os.Stderr, "storetest: template %q made in %s\n", key, took)
	}
	// Open's template is resolved above; a filled template copies it, a Built copies it, template1
	// or the Built its From field names, and a From copies the empty template, so the filled and
	// then the Built templates are made in order on one goroutine and each From on one of its own
	// beside them. makeTemplate makes each key once, whichever goroutine asks first.
	var making sync.WaitGroup
	making.Go(func() {
		for _, each := range filled {
			made(each.Key, func() (string, error) { return makeFilled(each, end, bounded) })
		}
		for _, each := range built {
			made(each.Key, func() (string, error) { return makeBuilt(each, end, bounded) })
		}
	})
	for _, each := range from {
		making.Go(func() {
			made(each.Key, func() (string, error) { return makeFrom(each.Key, each.Migrate, end, bounded) })
		})
	}
	making.Wait()
}

// withDropFails prints each drop that failed and answers code, or 1 where code is 0 and one did.
func withDropFails(code int) int {
	shared.dropMu.Lock()
	defer shared.dropMu.Unlock()
	for _, failure := range shared.dropFails {
		fmt.Fprintf(os.Stderr, "storetest: %s\n", failure)
		if code == 0 {
			code = 1
		}
	}
	return code
}

// awaitDrops waits for every drop started so far until bound, and answers whether they ended. At
// bound it names each database whose drop is still in flight and the statement that drop ran or
// waits to run, and what the server's backends wait on, read once (testdb.WaitingOn): those drops
// keep their connections.
func awaitDrops(started, bound time.Time) bool {
	shared.dropMu.Lock()
	shared.dropBound = bound
	shared.dropMu.Unlock()
	ended := make(chan struct{})
	go func() {
		shared.drops.Wait()
		close(ended)
	}()
	timer := time.NewTimer(time.Until(bound))
	defer timer.Stop()
	select {
	case <-ended:
	case <-timer.C:
	}
	shared.dropMu.Lock()
	databases := slices.Sorted(maps.Keys(shared.dropping))
	statements := make([]string, 0, len(databases))
	for _, database := range databases {
		statements = append(statements, shared.dropping[database])
	}
	shared.dropMu.Unlock()
	if len(databases) == 0 {
		// Each drop ended; Wait returns as their goroutines do.
		<-ended
		return true
	}
	after := time.Since(started).Round(time.Second)
	for i, database := range databases {
		fmt.Fprintf(os.Stderr, "storetest: drop database %s: still waiting at the teardown's bound, %s after the tests began, so the database may be left on the server (%q)\n", database, after, statements[i])
	}
	fmt.Fprintf(os.Stderr, "storetest: at the teardown's bound: %s\n", testdb.WaitingOn(databaseURL(shared.server, "postgres"), statements...))
	return false
}

// dropWindow and dropPause bound the plain drop's retry: how long a drop is tried again while
// Postgres says the database is still in use, and the wait between tries.
const (
	dropWindow = 15 * time.Second
	dropPause  = 200 * time.Millisecond
)

// teardownKey marks teardown, the context of every drop on the admin pool: dropDatabase's, which a
// test's cleanup starts and Run waits for after the tests, and Run's template drops. pgxpool hands
// BeforeConnect a context with the values of the call that asked for the connection (puddle's
// constructor context, at pgx v5.13.0 and puddle v2.2.3).
type teardownKey struct{}

var teardown = context.WithValue(context.Background(), teardownKey{}, true)

// goDrop runs drop, the drop of database, in the background, as one of the drops Run waits for:
// until it returns Run names database at its bound (shared.dropping).
func goDrop(database string, drop func() (failure string)) {
	shared.dropMu.Lock()
	if shared.dropping == nil {
		shared.dropping = map[string]string{}
	}
	shared.dropping[database] = "drop database " + database
	shared.dropMu.Unlock()
	shared.drops.Go(func() {
		failure := drop()
		shared.dropMu.Lock()
		defer shared.dropMu.Unlock()
		if failure != "" && !shared.dropBound.IsZero() && !time.Now().Before(shared.dropBound) {
			return
		}
		delete(shared.dropping, database)
		if failure != "" {
			shared.dropFails = append(shared.dropFails, failure)
		}
	})
}

// teardownExec runs statement, a drop of database, on the admin pool under teardown, and keeps it
// as the statement database's drop runs (shared.dropping).
func teardownExec(database, statement string) error {
	shared.dropMu.Lock()
	shared.dropping[database] = statement
	shared.dropMu.Unlock()
	_, err := shared.admin.Exec(teardown, statement)
	return err
}

// dropDatabase drops name, a test's database, without waiting for it; Main waits for every drop,
// up to its bound. Drops in flight together share one checkpoint. Run drops each of the binary's
// own templates the same way (dropThenForce); it never drops Open's template, which is the
// server's.
func dropDatabase(name string) {
	goDrop(name, func() string { return dropThenForce(name, "isolated database") })
}

// dropThenForce drops name, a database of the kind what names ("isolated database", a test's, or
// "template database", one of the binary's own templates, which Run drops), and answers the failure
// Run prints for it, "" where the database was dropped.
//
// Postgres ends each backend for `drop database ... with (force)` under TerminateOtherDBBackends's
// rule: a login may end a backend of a role whose privileges it has, its own among them, or any
// non-superuser's backend where it has pg_signal_backend, and only a superuser ends a superuser's;
// a backend it may not end makes the force fail with `permission denied to
// terminate process`. Every connection storetest makes (the admin pool's, each clone's, each Fill's)
// is the one login's (databaseURL(shared.server, ...)), so the force can end each of them. An
// autovacuum worker on the database is not the login's: a login without pg_signal_backend fails the
// force on it, where a plain drop makes the server end that worker itself. So the drop is tried
// plainly first, and tried again while Postgres answers SQLSTATE 55006 (object_in_use), the code it
// gives whatever words it puts on the message, up to dropWindow: a test's own pool is closed before
// its database is dropped (Open's cleanups are LIFO), and Postgres tears a backend down a moment
// after the client closes its socket. `with (force)` is the last attempt, whose failure Run prints,
// for whatever is still connected past dropWindow.
//
// A template whose Fill left a session connected to it, or still held a connection of its store,
// can still have that session when Run drops it, and a plain drop alone left such a template on
// the server. The force ends the session. That hides no leak: the template failed as its Fill
// returned, with an error that named the Filled's key (fillThroughStore, noSessionLeftOpen), and
// every test that asked for it failed with that error.
func dropThenForce(name, what string) string {
	deadline := time.Now().Add(dropWindow)
	var err error
	for {
		if err = teardownExec(name, "drop database "+name); err == nil {
			return ""
		}
		if !store.ReadSQLState(err).Is(pgerrcode.ObjectInUse) || time.Now().After(deadline) {
			break
		}
		time.Sleep(dropPause)
	}
	forced := teardownExec(name, "drop database "+name+" with (force)")
	if forced == nil {
		return ""
	}
	// The forced drop is the last attempt, so its error is the one reported; the plain drop's
	// says what the force was for.
	return fmt.Sprintf("drop %s %s: %v, after the plain drop answered: %v", what, name, forced, err)
}

// openAdmin claims this binary's run (claimRun), opens the admin pool, on the server raw names,
// that every test's database and every template of the binary's own is created and dropped
// through, starts the sweep of the databases that ended runs left (startSweep), and keeps raw as
// the server's URL (shared.server), with no bound of this package's; Open's template, the
// server's, is made on the template connection instead (templateConn). The run is claimed first,
// under the opener's connect end, so its lock is held before any database of the run exists. The
// pool outlives whoever opens it, the first test that asks (ready), RunEager where it makes Filled
// templates, or RunEagerBuilt where it makes Built templates, and makes connections for later
// tests, so a connection's connect timeout is not one fixed when the pool opened: each new
// connection a test's statement asks for takes the seconds left until end, the opener's connect
// end, as it is made (testdb.TimeoutUntil), so one made late ends on pgx's own error with
// testwait's margin left, not after go test's alarm.
// A drop holds a pool connection while its login is held, so drops a test's cleanups start can
// fill the pool's four. A test's own statement then fails by name at end (createDatabase), and no
// drop leaks. A drop that starts late, where the tests end near -timeout, can take longer than Run
// waits. Run's wait ends at its bound, testdb.TeardownGrace past -timeout from the tests' start,
// before cmd/go's kill (testdb.TeardownGrace says when that comes), and names each drop still in
// flight, so a database such a drop leaves on the server is named. Without bounded (no deadline)
// raw's bound stands, pgxpool's two minutes where raw names none.
func openAdmin(raw string, end time.Time, bounded bool) error {
	server, err := url.Parse(raw)
	if err != nil {
		// url.Parse's error, and the error it wraps, can quote the URL's password, so none of it is printed.
		return fmt.Errorf("%s does not parse", DatabaseURLEnv)
	}
	shared.server = *server
	ctx := context.Background()
	owner, run, err := claimRun(shared.server, end, bounded)
	if err != nil {
		return err
	}
	config, err := pgxpool.ParseConfig(databaseURL(shared.server, "postgres"))
	if err != nil {
		closeWithin(owner)
		return fmt.Errorf("parse admin database URL: %w", err)
	}
	// The name each admin connection gives the server, this binary's alone, so a row can hold
	// this pool's logins and no other client's (TestATestsAdminStatementEndsByTheConnectEndWhileDropsHoldThePool).
	config.ConnConfig.RuntimeParams["application_name"] = adminApplicationName()
	// Drops run concurrently on this pool. Its default size is the CPU count, and on a large
	// machine the packages testing against one server at once would exceed its connection limit.
	config.MaxConns = 4
	if bounded {
		config.BeforeConnect = func(asked context.Context, connection *pgx.ConnConfig) error {
			if asked.Value(teardownKey{}) != nil {
				shared.dropMu.Lock()
				teardownEnd := shared.teardownEnd
				shared.dropMu.Unlock()
				connection.ConnectTimeout = max(time.Until(teardownEnd), time.Second)
				return nil
			}
			connection.ConnectTimeout = testdb.TimeoutUntil(end)
			return nil
		}
	}
	admin, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		closeWithin(owner)
		return fmt.Errorf("open admin pool: %w", err)
	}
	shared.owner, shared.run, shared.admin = owner, run, admin
	startSweep(shared.server, run, end, bounded)
	return nil
}

// connectPostgres opens a dedicated connection to server's postgres database named application,
// its connect bounded by end (testdb.WithConnectEnd), or by testdb.NoDeadlineConnectTimeout
// without bounded. what names the connection in any error ("sweep", "template").
func connectPostgres(server url.URL, application, what string, end time.Time, bounded bool) (*pgx.Conn, error) {
	config, err := postgresConfig(server, application, what, end, bounded)
	if err != nil {
		return nil, err
	}
	conn, err := pgx.ConnectConfig(context.Background(), config)
	if err != nil {
		return nil, fmt.Errorf("open the %s connection: %w", what, err)
	}
	return conn, nil
}

// postgresConfig is the configuration of a connection connectPostgres opens, for a caller that
// adds to it.
func postgresConfig(server url.URL, application, what string, end time.Time, bounded bool) (*pgx.ConnConfig, error) {
	connect, err := testdb.WithConnectEnd(databaseURL(server, "postgres"), end, bounded)
	if err != nil {
		return nil, err
	}
	config, err := pgx.ParseConfig(connect)
	if err != nil {
		return nil, fmt.Errorf("parse the %s connection's URL: %w", what, err)
	}
	config.RuntimeParams["application_name"] = application
	return config, nil
}

// closeWithin closes conn, waiting no more than a second for a server that no longer answers.
func closeWithin(conn *pgx.Conn) {
	closing, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = conn.Close(closing)
}

// adminApplicationName is the application_name of this test binary's admin connections:
// "storetest admin" and the binary's pid, which no other process on the machine holds.
func adminApplicationName() string {
	return "storetest admin " + strconv.Itoa(os.Getpid())
}

func databaseURL(server url.URL, database string) string {
	server.Path = "/" + database
	return server.String()
}

func randomSuffix() (string, error) {
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", fmt.Errorf("random database name: %w", err)
	}
	return hex.EncodeToString(suffix[:]), nil
}
