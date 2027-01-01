//go:build testhooks

package store

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// A unique build over two rows that share its key fails for good and drops its INVALID index: the
// call answers an *IndexBuildFailure of public.u_k with SQLSTATE 23505, and no INVALID u_k stands.
// With a writer holding u until the job's build waits for it, the failure's drop still runs at once
// once the writer commits. With a search build's key taken from afterOwedBuildFailure, the failure's
// drop still runs at once: the round read the key before its build, so a search build that took it
// since finds OwedIndexLockKey held and defers. With another session's partial build of u started from
// afterOwedBuildFailure and held in its scan, the INVALID u_k stands past the call, and past a later
// call whose leftAlone names it, which answers ErrIndexBuildDeferred; once that build has ended, a
// call whose leftAlone names u_k drops it, builds nothing and answers nil. The control is a job
// that leaves the drop to a later round, which leaves u_k after the first call.
func TestAUniqueBuildOverSharedKeysFailsForGoodAndDropsItsIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := owedStore(t, map[string]string{
		"0001_u.up.sql":   "create table u (k integer); insert into u select generate_series(1, 4000); insert into u values (1)",
		"0002_u_k.up.sql": "-- pgmigrate:non-transactional\ncreate unique index concurrently if not exists u_k on u (k);",
	})
	_, err := store.BuildOwedIndexes(ctx, nil, nil)
	failure := requireFailure(t, err, IndexName{"public", "u_k"}, "public.u")
	if !failure.SQLState.Is(pgerrcode.UniqueViolation) {
		t.Errorf("the failure's SQLState is %+v, want 23505", failure.SQLState)
	}
	if pgErr := failure.SQLState.PgError(); pgErr == nil || pgErr.Detail == "" || !strings.Contains(failure.Err.Error(), pgErr.Detail) ||
		!strings.Contains(failure.Err.Error(), "delete or change the rows that share a key") {
		t.Errorf("the failure's error %v lost the duplicate key's detail or repair", failure.Err)
	}
	if !strings.HasPrefix(failure.Err.Error(), "migration 0002_u_k.up.sql: ") {
		t.Errorf("the failure's error %v does not start with its migration's file", failure.Err)
	}
	t.Logf("the failure: %v", err)
	if _, _, found := indexValidity(t, store, "u_k"); found {
		t.Fatal("an INVALID u_k stands once the failed call answered, want it dropped at once")
	}

	commitWriter := lockTable(t, store, "u", "row exclusive")
	answered := startBuildOwedIndexes(ctx, store, nil, nil)
	waitForBuild(t, store, "u", "waiting for writers before build")
	if err := commitWriter(); err != nil {
		t.Fatal(err)
	}
	got := testwait.Receive(t, "the build to fail once the writer committed", answered)
	requireFailure(t, got.err, IndexName{"public", "u_k"}, "public.u")
	if _, _, found := indexValidity(t, store, "u_k"); found {
		t.Fatal("an INVALID u_k stands once the call that waited for the writer answered, want it dropped at once")
	}

	var freeSearchKey func()
	store.afterOwedBuildFailure = func(context.Context, IndexName) {
		freeSearchKey = holdKey(t, store, SearchIndexLockKey, false)
	}
	_, err = store.BuildOwedIndexes(ctx, nil, nil)
	store.afterOwedBuildFailure = nil
	requireFailure(t, err, IndexName{"public", "u_k"}, "public.u")
	if _, _, found := indexValidity(t, store, "u_k"); found {
		t.Fatal("an INVALID u_k stands once the failed call answered under a search build's key taken after the build, want it dropped at once")
	}
	freeSearchKey()

	var endScan func()
	store.afterOwedBuildFailure = func(context.Context, IndexName) {
		_, endScan = startPartialScan(t, store, "u", "k")
	}
	_, err = store.BuildOwedIndexes(ctx, nil, nil)
	store.afterOwedBuildFailure = nil
	requireFailure(t, err, IndexName{"public", "u_k"}, "public.u")
	oid, valid, found := indexValidity(t, store, "u_k")
	if !found || valid {
		t.Fatalf("u_k found %t, valid %t once the failed call answered beside a build of u; want its INVALID index standing", found, valid)
	}
	leftAlone := func(index IndexName) bool { return index == IndexName{"public", "u_k"} }
	built, err := store.BuildOwedIndexes(ctx, leftAlone, nil)
	requireDeferred(t, built, err, "public.u")
	if now, _, found := indexValidity(t, store, "u_k"); !found || now != oid {
		t.Fatalf("u_k is oid %d, found %t after the call left alone; want the INVALID index %d standing", now, found, oid)
	}
	endScan()
	if built, err := store.BuildOwedIndexes(ctx, leftAlone, nil); err != nil || len(built) != 0 {
		t.Fatalf("the call left alone once the build of u ended answered %q, %v; want nothing built and nil", built, err)
	}
	if _, _, found := indexValidity(t, store, "u_k"); found {
		t.Error("u_k stands after the call left alone, want its INVALID index dropped")
	}
}

func TestAFailedBuildsDropWaitsForABuildWhoseProgressTheJobCannotRead(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, _ := owedStore(t, map[string]string{
		"0001_u.up.sql": `create table u (k integer); insert into u select generate_series(1, 4000); insert into u values (1);
create function ib_slow(k integer) returns integer language plpgsql immutable as $$ begin perform pg_sleep(0.005); return k; end $$;`,
		"0002_u_k.up.sql": "-- pgmigrate:non-transactional\ncreate unique index concurrently if not exists u_k on u (k);",
	})
	_, login := owedJobLogin(t, database, "grant usage, create on schema public to %[1]s; grant select on public.schema_migrations to %[1]s; grant %[1]s to current_user with inherit true, set true; alter table u owner to %[1]s")
	job := storeWithPool(t, login.String(), func(*pgxpool.Config) {})
	job.migrations = database.migrations
	builder := connectForTest(t, ctx, database)
	var other int32
	var done <-chan error
	var left uint32
	job.afterOwedBuildFailure = func(context.Context, IndexName) {
		left, _, _ = indexValidity(t, database, "u_k")
		done = startStatement(t, builder, database, "create index concurrently u_other on u (ib_slow(k))")
		other = waitForBuild(t, database, "u", "building index: scanning table")
		var unread bool
		if err := job.Pool.QueryRow(ctx, "select relid is null from pg_stat_progress_create_index where pid = $1", other).Scan(&unread); err != nil || !unread {
			t.Fatalf("the job reads the table of the build of pid %d: %t (%v); want a progress row without its table", other, !unread, err)
		}
	}
	_, err := job.BuildOwedIndexes(ctx, nil, nil)
	job.afterOwedBuildFailure = nil
	requireFailure(t, err, IndexName{"public", "u_k"}, "public.u")
	if now, valid, found := indexValidity(t, database, "u_k"); left == 0 || !found || valid || now != left {
		t.Errorf("u_k is oid %d, found %t, valid %t once the failed call answered beside the build of pid %d; want the INVALID index %d standing", now, found, valid, other, left)
	}
	if _, err := database.Pool.Exec(ctx, "select pg_cancel_backend($1)", other); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the other build to end", done); !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		t.Errorf("the other build answered %v, want 57014", err)
	}
	if built, err := job.BuildOwedIndexes(ctx, func(index IndexName) bool { return index == IndexName{"public", "u_k"} }, nil); err != nil || len(built) != 0 {
		t.Fatalf("the call left alone once the other build ended answered %q, %v; want nothing built and nil", built, err)
	}
	if _, _, found := indexValidity(t, database, "u_k"); found {
		t.Error("u_k stands once the other build ended, want its INVALID index dropped")
	}
}

func TestTheJobBuildsTheEditedTextOfAMarkedBuildOnlyWhileItsIndexIsNotValid(t *testing.T) {
	t.Parallel()
	const file, first = "0002_u_k.up.sql", "-- pgmigrate:non-transactional\ncreate unique index concurrently if not exists u_k on u (k);"
	edited := "-- pgmigrate:non-transactional\n-- replaces: " + file + " sha256:" + pgmigrate.Checksum([]byte(first)) +
		"\ncreate unique index concurrently if not exists u_k on u (k, id);"
	for _, row := range []struct {
		name, keys, columns string
		builds              []IndexName
	}{
		{name: "its build failed", keys: "(1), (1)", columns: "(k, id)", builds: publicIndexes("u_k")},
		{name: "its index is valid", keys: "(1), (2)", columns: "(k)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			files := map[string]string{
				"0001_u.up.sql": "create table u (id integer generated always as identity, k integer); insert into u (k) values " + row.keys,
				file:            first,
			}
			released, databaseURL := owedStore(t, files)
			if _, err := released.BuildOwedIndexes(ctx, nil, nil); row.builds != nil {
				requireFailure(t, err, IndexName{"public", "u_k"}, "public.u")
			} else if err != nil {
				t.Fatalf("the build of the first text: %v", err)
			}

			files[file] = edited
			next := openSecondStore(t, databaseURL, files, WithLargeTableBytes(1))
			if err := next.Migrate(ctx); err != nil {
				t.Fatalf("migrate the set with the edited file: %v", err)
			}
			if built, err := next.BuildOwedIndexes(ctx, nil, nil); err != nil || !slices.Equal(built, row.builds) {
				t.Fatalf("the next release's job built %q and answered %v, want %q", built, err, row.builds)
			}
			var definition string
			var valid bool
			if err := next.Pool.QueryRow(ctx, `select pg_get_indexdef(indexrelid), indisvalid from pg_index where indexrelid = 'public.u_k'::regclass`).Scan(&definition, &valid); err != nil {
				t.Fatal(err)
			}
			if !valid || !strings.HasSuffix(definition, " "+row.columns) {
				t.Errorf("u_k is valid %t with the definition %q, want it valid on %s", valid, definition, row.columns)
			}
		})
	}
}

// Each permanent failure comes back as an *IndexBuildFailure of its index and table: class 22 (a
// cast of the text x to integer), class 42 (a column the table lacks), class 54 (a btree key over
// 9,600 bytes of md5 text), 0A000 (a hash index with included columns), a table of the index's name
// and an INVALID index of the name on another table (each *pgmigrate.IndexNameTakenError, with the
// zero SQLState). Each call's leftAlone names the indexes that failed before, so each call meets
// the next; the last builds nothing, and no INVALID index of any of their names stands on its
// table, while the INVALID p_other on other_dup still stands. The control is a job that tries a
// failed index again, which meets p22 at every call.
func TestEachPermanentFailureIsTold(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := owedStore(t, map[string]string{
		"0001_tables.up.sql": `create table t22 (c text); insert into t22 values ('x');
			create table t42 (c text); insert into t42 values ('x');
			create table t54 (c text); insert into t54 select string_agg(md5(i::text), '') from generate_series(1, 300) i;
			create table t0a (c integer, d integer); insert into t0a values (1, 1);
			create table taken (c integer); insert into taken values (1);
			create table p_taken (x integer);
			create table other (c integer); insert into other values (1);
			create table other_dup (c integer); insert into other_dup values (1), (1)`,
		"0002_p22.up.sql":     markedSQL("p22", "t22 ((c::int))"),
		"0003_p42.up.sql":     markedSQL("p42", "t42 (nosuch)"),
		"0004_p54.up.sql":     markedSQL("p54", "t54 (c)"),
		"0005_p0a.up.sql":     markedSQL("p0a", "t0a using hash (c) include (d)"),
		"0006_p_taken.up.sql": markedSQL("p_taken", "taken (c)"),
		"0007_p_other.up.sql": markedSQL("p_other", "other (c)"),
	})
	if _, err := store.Pool.Exec(ctx, "create unique index concurrently p_other on other_dup (c)"); !ReadSQLState(err).Is(pgerrcode.UniqueViolation) {
		t.Fatalf("the unique build of p_other on other_dup answered %v, want SQLSTATE 23505", err)
	}
	notTaken := func(s SQLState) bool { return s == (SQLState{}) }
	rows := []struct {
		index, table string
		class        func(SQLState) bool
		taken        bool
	}{
		{"p22", "t22", SQLState.DataException, false},
		{"p42", "t42", SQLState.SyntaxErrorOrAccessRuleViolation, false},
		{"p54", "t54", SQLState.ProgramLimitExceeded, false},
		{"p0a", "t0a", func(s SQLState) bool { return s.Is(pgerrcode.FeatureNotSupported) }, false},
		{"p_taken", "taken", notTaken, true},
		{"p_other", "other", notTaken, true},
	}
	var failed []IndexName
	leftAlone := func(index IndexName) bool { return slices.Contains(failed, index) }
	for _, row := range rows {
		_, err := store.BuildOwedIndexes(ctx, leftAlone, nil)
		failure := requireFailure(t, err, IndexName{"public", row.index}, "public."+row.table)
		if !row.class(failure.SQLState) {
			t.Errorf("the failure of %s has the SQLState %+v, of another class", row.index, failure.SQLState)
		}
		var taken *pgmigrate.IndexNameTakenError
		if errors.As(err, &taken) != row.taken {
			t.Errorf("the failure of %s is %v; want an *IndexNameTakenError %t", row.index, err, row.taken)
		}
		t.Logf("%s: %v", row.index, err)
		failed = append(failed, IndexName{"public", row.index})
	}
	if built, err := store.BuildOwedIndexes(ctx, leftAlone, nil); err != nil || len(built) != 0 {
		t.Fatalf("the call that leaves every failed index alone answered %q, %v; want nothing built", built, err)
	}
	for _, row := range rows {
		if invalidOn(t, store, row.index, row.table) {
			t.Errorf("an INVALID %s stands on %s", row.index, row.table)
		}
	}
	if !invalidOn(t, store, "p_other", "other_dup") {
		t.Error("the INVALID p_other on other_dup is gone, want it left as it was")
	}
}

// A lock timeout is no permanent failure: with the build's lock bound shortened to 1 s and H
// holding a in share mode, errors.As finds an *OwedIndexRetry of public.a_k, with the build's
// *pgmigrate.LockTimeoutError in it, and no *IndexBuildFailure.
func TestARetryableOwedBuildFailureIsNotPermanent(t *testing.T) {
	t.Parallel()
	store, _ := owedStore(t, map[string]string{
		"0001_a.up.sql":   "create table a (k integer); insert into a select generate_series(1, 10)",
		"0002_a_k.up.sql": markedSQL("a_k", "a (k)"),
	})
	store.owedIndexBuildTimeout = time.Second
	lockTable(t, store, "a", "share")
	_, err := store.BuildOwedIndexes(context.Background(), nil, nil)
	var retry *OwedIndexRetry
	var failure *IndexBuildFailure
	var timedOut *pgmigrate.LockTimeoutError
	if !errors.As(err, &retry) || retry.Index != (IndexName{"public", "a_k"}) || errors.As(err, &failure) || !errors.As(err, &timedOut) {
		t.Fatalf("BuildOwedIndexes behind H answered %v; want an *OwedIndexRetry of public.a_k holding a lock timeout, and no *IndexBuildFailure", err)
	}
	t.Logf("the retry: %v", err)
}

func owedJobLogin(t *testing.T, database *Store, grants string) (role string, login url.URL) {
	t.Helper()
	ctx := context.Background()
	role, password := "owed_job_"+randomDatabaseSuffix(t), randomDatabaseSuffix(t)
	if _, err := database.Pool.Exec(ctx, "create role "+role+" login nosuperuser nocreaterole password '"+password+"'"); err != nil {
		if ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			testdb.SkipOutsideCI(t, "the test server's login cannot create the login the job connects as (it needs CREATEROLE or superuser): %v", err)
		}
		t.Fatalf("create the job's login: %v", err)
	}
	t.Cleanup(func() { dropRoleAfterTestDatabase(t, database, role) })
	if _, err := database.Pool.Exec(ctx, fmt.Sprintf(grants, role)); err != nil {
		t.Fatalf("grant the job's login what it reads: %v", err)
	}
	login = adminDatabaseURL(t)
	login.User = url.UserPassword(role, password)
	login.Path = "/" + database.Pool.Config().ConnConfig.Database
	return role, login
}

func privateOwedStore(t *testing.T, rows string) *Store {
	t.Helper()
	database, _ := owedStore(t, map[string]string{
		"0001_t.up.sql":   "create schema ib_priv; create table ib_priv.t (k integer); insert into ib_priv.t " + rows,
		"0002_t_k.up.sql": markedSQL("t_k", "ib_priv.t (k)"),
	})
	return database
}

// A failure that no retry fixes in the job's read of an owed index's state, in the drop of its
// leftover or in that drop's last check is told as a build's failure is: t_k is owed on ib_priv.t,
// and the job's store connects as a login that meets SQLSTATE 42501 there. Without USAGE on
// ib_priv, the read's to_regclass raises it; with USAGE, the drop of an INVALID t_k that the login
// does not own raises it (must be owner), and so does the drop's last check once USAGE is revoked
// while the job waits at it (owedFinalDropGate). BuildOwedIndexes answers an *IndexBuildFailure of
// ib_priv.t_k on ib_priv.t with SQLSTATE 42501 and no *OwedIndexRetry; a call whose leftAlone names
// t_k, as a process's job leaves it after the failed line, answers a deferral naming it, so that
// line comes once; and t_k stays as it was, absent or INVALID. The controls: a read or drop whose
// every failure is a retry answers an *OwedIndexRetry; a left-alone index whose read fails so
// answers the failure again.
func TestAReadOrDropThatFailsForGoodIsTold(t *testing.T) {
	t.Parallel()
	const usage = "grant usage on schema ib_priv to %[1]s; grant select on public.schema_migrations to %[1]s"
	for _, row := range []struct {
		name, rows, grants string
		leftover, revoke   bool
	}{
		{"the state read", "select generate_series(1, 10)", "grant select on public.schema_migrations to %[1]s", false, false},
		{"the drop", "values (1), (2)", usage, true, false},
		{"the drop's last check", "values (1), (2)", usage, true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := privateOwedStore(t, row.rows)
			if row.leftover {
				leaveInvalidIndex(t, database, "t_k", "ib_priv.t", "k")
			}
			role, login := owedJobLogin(t, database, row.grants)
			gate := newOwedBoundaryGate(func(pgx.TraceQueryStartData) bool { return false })
			if row.revoke {
				gate = owedFinalDropGate()
			}
			job := storeWithPool(t, login.String(), func(config *pgxpool.Config) { config.ConnConfig.Tracer = gate })
			job.migrations = database.migrations
			defer gate.open()
			answered := startBuildOwedIndexes(ctx, job, nil, nil)
			if row.revoke {
				testwait.Receive(t, "the drop's last check", gate.arrived)
				if _, err := database.Pool.Exec(ctx, "revoke usage on schema ib_priv from "+role); err != nil {
					t.Fatal(err)
				}
				gate.open()
			}
			got := testwait.Receive(t, "the job's first call", answered)
			failure := requireFailure(t, got.err, IndexName{"ib_priv", "t_k"}, "ib_priv.t")
			var retry *OwedIndexRetry
			if !failure.SQLState.Is(pgerrcode.InsufficientPrivilege) || errors.As(got.err, &retry) {
				t.Errorf("the failure is %v with SQLState %+v; want 42501 and no *OwedIndexRetry", got.err, failure.SQLState)
			}
			t.Logf("the failure: %v", got.err)
			built, err := job.BuildOwedIndexes(ctx, func(index IndexName) bool { return index == IndexName{"ib_priv", "t_k"} }, nil)
			requireDeferred(t, built, err, "ib_priv.t_k")
			if row.leftover && !invalidOn(t, database, "t_k", "ib_priv.t") {
				t.Error("no INVALID t_k stands on ib_priv.t after the calls, want it as it was")
			}
			if _, _, found := indexValidity(t, database, "t_k"); !row.leftover && found {
				t.Error("t_k stands after the calls, want no build")
			}
		})
	}
}

// A failure of the build's last check that no retry fixes is told, and no cleanup follows a build
// that was never sent: t_k is owed on ib_priv.t with no leftover, the job's store connects as a
// login with USAGE on ib_priv, and that USAGE is revoked while the job waits at its second read of
// t_k's state, the build's last check (owedFinalDropGate). BuildOwedIndexes answers an
// *IndexBuildFailure of ib_priv.t_k on ib_priv.t with SQLSTATE 42501 from that check, the job logs
// no line of the cleanup of an INVALID index a failed build left, and no t_k stands. The control is
// a job that runs that cleanup after every failure no retry fixes, which logs its line.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the job's lines.
func TestABuildsLastCheckThatFailsForGoodIsToldWithNoCleanup(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	ctx := testwait.Context(t)
	database := privateOwedStore(t, "select generate_series(1, 10)")
	role, login := owedJobLogin(t, database, "grant usage on schema ib_priv to %[1]s; grant select on public.schema_migrations to %[1]s")
	gate := owedFinalDropGate()
	job := storeWithPool(t, login.String(), func(config *pgxpool.Config) { config.ConnConfig.Tracer = gate })
	job.migrations = database.migrations
	defer gate.open()
	answered := startBuildOwedIndexes(ctx, job, nil, nil)
	testwait.Receive(t, "the build's last check", gate.arrived)
	if _, err := database.Pool.Exec(ctx, "revoke usage on schema ib_priv from "+role); err != nil {
		t.Fatal(err)
	}
	gate.open()
	got := testwait.Receive(t, "the job to answer after its last check", answered)
	failure := requireFailure(t, got.err, IndexName{"ib_priv", "t_k"}, "ib_priv.t")
	if !failure.SQLState.Is(pgerrcode.InsufficientPrivilege) || !strings.Contains(got.err.Error(), "its last check before the build") {
		t.Errorf("the failure is %v with SQLState %+v; want 42501 from the build's last check", got.err, failure.SQLState)
	}
	t.Logf("the failure: %v", got.err)
	for _, record := range records.Records() {
		if strings.Contains(record.Message, "a failed owed build left") {
			t.Errorf("the job logged %q, want no cleanup of a build it never sent", record.Message)
		}
	}
	if _, _, found := indexValidity(t, database, "t_k"); found {
		t.Error("t_k stands after the call, want no build")
	}
}

// The job names an owed build's table as its statement does, and builds no index on a table other
// than the owed set's: t_k is owed on public.t, and a job store whose search_path is
// ib_other,public, where ib_other.t stands, resolves the statement's unqualified t to ib_other.t.
// BuildOwedIndexes answers an *IndexBuildFailure of public.t_k on public.t with the zero SQLState,
// naming ib_other.t, and no t_k stands on either table; a call whose leftAlone names t_k answers a
// deferral naming ib_other.t. The control is a job whose reads name public.t, which builds t_k on
// ib_other.t.
func TestTheJobBuildsNoIndexOnATableItsStatementResolvesElsewhere(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, _ := owedStore(t, map[string]string{
		"0001_t.up.sql":   "create table t (k integer); insert into t select generate_series(1, 10)",
		"0002_t_k.up.sql": markedSQL("t_k", "t (k)"),
	})
	if _, err := database.Pool.Exec(ctx, "create schema ib_other; create table ib_other.t (k integer); insert into ib_other.t values (1)"); err != nil {
		t.Fatal(err)
	}
	job := openWithSearchPath(t, database, "ib_other,public")
	job.migrations = database.migrations
	_, err := job.BuildOwedIndexes(ctx, nil, nil)
	failure := requireFailure(t, err, IndexName{"public", "t_k"}, "public.t")
	if failure.SQLState != (SQLState{}) || !strings.Contains(err.Error(), "ib_other.t") {
		t.Errorf("the failure is %v with SQLState %+v; want the zero SQLState and ib_other.t named", err, failure.SQLState)
	}
	t.Logf("the failure: %v", err)
	if oid, _, found := indexValidity(t, database, "t_k"); found {
		t.Errorf("t_k stands (oid %d) after the call, want no build", oid)
	}
	built, err := job.BuildOwedIndexes(ctx, func(index IndexName) bool { return index == IndexName{"public", "t_k"} }, nil)
	requireDeferred(t, built, err, "ib_other.t")
}
