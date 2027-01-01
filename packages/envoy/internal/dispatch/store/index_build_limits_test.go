//go:build testhooks

package store

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// A store with no option builds the marked index of a table just under 64 MiB in the step and
// records that of a table just over it as owed. The sizes are written out here, since a comparison
// with LargeTableBytes holds at any value of it.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the step's line.
func TestTheDefaultBoundPartsTablesAt64MiB(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	ctx := testwait.Context(t)
	store, _ := openStepTestStore(t)
	const bound, pages, rowsUnder, rowsOver = 67108864, 32, 8180, 8193
	fill := func(name string, rows int) string {
		return fmt.Sprintf("create table %[1]s (k integer, pad text); alter table %[1]s alter pad set storage plain; insert into %[1]s select i, repeat('x', 7000) from generate_series(1, %[2]d) i", name, rows)
	}
	set := map[string]string{"0001_below.up.sql": fill("below", rowsUnder), "0002_above.up.sql": fill("above", rowsOver)}
	store.migrations = loadSet(t, set)
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var below, above int64
	if err := store.Pool.QueryRow(ctx, `select pg_total_relation_size('below'), pg_total_relation_size('above')`).Scan(&below, &above); err != nil {
		t.Fatal(err)
	}
	if below > bound || below < bound-pages*8192 || above <= bound || above > bound+pages*8192 {
		t.Fatalf("the tables hold %d and %d bytes, want one just under and one just over %d", below, above, bound)
	}
	set["0003_below_k.up.sql"], set["0004_above_k.up.sql"] = markedSQL("below_k", "below (k)"), markedSQL("above_k", "above (k)")
	store.migrations = loadSet(t, set)
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, valid, _ := indexValidity(t, store, "below_k"); !valid {
		t.Errorf("below_k, on %d bytes, is not valid after the run; want the step's build", below)
	}
	if _, _, found := indexValidity(t, store, "above_k"); found {
		t.Errorf("above_k, on %d bytes, stands after the run; want it owed", above)
	}
	lines := loggedLines(records, owedByItsSize)
	if len(lines) != 1 {
		t.Fatalf("the run logged %d lines reading %q, want one", len(lines), owedByItsSize)
	}
	stepLine(t, lines[0], "0004_above_k", "public.above_k", "public.above")
	if size, limit := loggedAttr(t, lines[0], "table_bytes").Int64(), loggedAttr(t, lines[0], "limit_bytes").Int64(); size != above || limit != bound {
		t.Errorf("the line names table_bytes %d and limit_bytes %d, want %d and %d", size, limit, above, bound)
	}
}

// Migrate refuses a marked build on a partitioned table at any size and under the budget, with the
// fix named, and records nothing of it.
func TestAMarkedBuildOnAPartitionedTableIsRefusedWithItsFix(t *testing.T) {
	t.Parallel()
	for name, opts := range map[string][]OpenOption{
		"the default bound":        nil,
		"a table over the bound":   {WithLargeTableBytes(1)},
		"a build under the budget": {WithIndexBuildBudget(SmallIndexBuildBudget)},
	} {
		for form, build := range map[string]string{
			"an index":       markedSQL("p_id", "p (id)"),
			"a unique index": strings.Replace(markedSQL("p_id", "p (id)"), "create index", "create unique index", 1),
		} {
			t.Run(form+" with "+name, func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				store, _ := openStepTestStore(t, opts...)
				set := map[string]string{"0001_p.up.sql": `create table p (id integer not null) partition by range (id);
create table p_low partition of p for values from (0) to (1000); insert into p select generate_series(0, 999)`}
				store.migrations = loadSet(t, set)
				if err := store.Migrate(ctx); err != nil {
					t.Fatal(err)
				}
				set["0002_p_id.up.sql"] = build
				store.migrations = loadSet(t, set)
				err := store.Migrate(ctx)
				var refused *PartitionedIndexBuildError
				if !errors.As(err, &refused) || refused.Table != "public.p" || refused.Index != "public.p_id" || !strings.Contains(err.Error(), "fix: ") {
					t.Fatalf("migrate answered %v; want the refusal of p_id on the partitioned table p, with its fix", err)
				}
				if got := recordedVersions(t, store); !slices.Equal(got, []int{1}) {
					t.Errorf("schema_migrations records %v, want [1]", got)
				}
				if got := declarations(t, store); len(got) != 0 {
					t.Errorf("index_build_declarations holds %+v, want none", got)
				}
				if _, _, found := indexValidity(t, store, "p_id"); found {
					t.Error("p_id stands after the refusal")
				}
			})
		}
	}
}

// The job's build waits for a lock as long as PostgreSQL lets a session wait, so an old transaction
// ends no build: the index's own expression reads the lock_timeout of the session that builds it,
// and refuses each other one.
func TestTheJobsBuildWaitsForALockAsLongAsPostgresAllows(t *testing.T) {
	t.Parallel()
	store, _ := owedStore(t, map[string]string{
		"0001_a.up.sql": `create table a (k integer); insert into a select generate_series(1, 10);
create function ib_bounded(k integer) returns integer language plpgsql immutable as $$
begin
	if current_setting('lock_timeout') <> '2147483647ms' then
		raise exception 'the build runs with lock_timeout %', current_setting('lock_timeout');
	end if;
	return k;
end $$;`,
		"0002_a_k.up.sql": markedSQL("a_k", "a (ib_bounded(k))"),
	})
	built, err := store.BuildOwedIndexes(testwait.Context(t), nil, nil)
	if _, valid, _ := indexValidity(t, store, "a_k"); err != nil || len(built) != 1 || !valid {
		t.Fatalf("the job answered %q, %v, and a_k is valid %t; want its build of a_k", built, err, valid)
	}
}

// The job counts a build whose progress row its login cannot read as a build of its own table: it
// defers and leaves its INVALID leftover, whose drop would wait behind that build, and it drops and
// builds once the other build has ended.
func TestTheJobDefersToABuildWhoseProgressItCannotRead(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, _ := owedStore(t, map[string]string{
		"0001_t.up.sql": `create table t (k integer); insert into t select generate_series(1, 20000);
create function ib_slow(k integer) returns integer language plpgsql immutable as $$ begin perform pg_sleep(0.005); return k; end $$;`,
		"0002_t_k.up.sql": markedSQL("t_k", "t (k)"),
	})
	left := leaveInvalidIndex(t, database, "t_k", "t", "k")
	role, login := owedJobLogin(t, database, "grant usage, create on schema public to %[1]s; grant select on public.schema_migrations to %[1]s; grant %[1]s to current_user with inherit true, set true; alter table t owner to %[1]s")
	job := storeWithPool(t, login.String(), func(*pgxpool.Config) {})
	job.migrations = database.migrations
	builder := connectForTest(t, ctx, database)
	done := startStatement(t, builder, database, "create index concurrently t_other on t (ib_slow(k))")
	pid := waitForBuild(t, database, "t", "building index: scanning table")
	var rows, unread int
	if err := job.Pool.QueryRow(ctx, `select count(*), count(*) filter (where relid is null)
		from pg_stat_progress_create_index where datname = current_database()`).Scan(&rows, &unread); err != nil || rows != 1 || unread != 1 {
		t.Fatalf("%s reads %d progress rows, %d without a table (%v); want one, without", role, rows, unread, err)
	}
	got := testwait.Receive(t, "the job's answer beside the build it cannot read", startBuildOwedIndexes(ctx, job, nil, nil))
	const reason = "an index build of public.t is in progress"
	if len(got.built) != 0 || !errors.Is(got.err, ErrIndexBuildDeferred) || !strings.Contains(got.err.Error(), reason) {
		t.Errorf("beside the build of pid %d the job answered %q, %v; want ErrIndexBuildDeferred, since %s", pid, got.built, got.err, reason)
	}
	if now, valid, found := indexValidity(t, database, "t_k"); !found || valid || now != left {
		t.Errorf("t_k is oid %d, found %t, valid %t beside the build; want the INVALID index %d", now, found, valid, left)
	}
	if _, err := database.Pool.Exec(ctx, "select pg_cancel_backend($1)", pid); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the other build to end", done); !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		t.Errorf("the other build answered %v, want 57014", err)
	}
	built, err := job.BuildOwedIndexes(ctx, nil, nil)
	if now, valid, _ := indexValidity(t, database, "t_k"); err != nil || !valid || now == left {
		t.Errorf("once the other build ended the job answered %q, %v; t_k is oid %d, valid %t; want a new valid index", built, err, now, valid)
	}
}
