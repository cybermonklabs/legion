package store

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func catalogCallWitness(t *testing.T, files []string, listed map[int]string) (*Store, []string) {
	t.Helper()
	ctx := t.Context()
	database := openEmptyTestStore(t)
	database.migrations = loadFiles(t, files[0])
	made := &madeKeys{}
	database.statementCheck = made
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("apply the catalog witness's base: %v", err)
	}
	keys, err := made.keys(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	set := loadFiles(t, files...)
	database.migrations = set
	for n, reason := range listed {
		database.admitted = append(database.admitted, pgmigrate.AdmittedText{Version: 20991231000000 + n,
			Checksum: tokenChecksum(t, files[n-1]), Reason: reason})
	}
	check := newLaterCheck(set, func(version int) bool { return version > 20991231000001 }, nil, nil, keys)
	database.statementCheck = check
	database.markedBuildBytes = func(context.Context, pgmigrate.Querier, string) (int64, error) {
		return database.LargeTableBytes() + 1, nil
	}
	ran := database.Migrate(ctx)
	if check.err != nil {
		t.Fatalf("the later-index trial could not read its catalog: %v", check.err)
	}
	if ran != nil {
		t.Fatalf("the catalog witness did not apply with the marked build owed: %v", ran)
	}
	var versions, indexes, declarations int
	if err := database.Pool.QueryRow(ctx, `select (select count(*) from schema_migrations),
		(select count(*) from pg_class where relnamespace = 'public'::regnamespace and relname = 'ib_t_ab'),
		(select count(*) from index_build_declarations where schema = 'public' and table_name = 'ib_t' and index_name = 'ib_t_ab')`).Scan(
		&versions, &indexes, &declarations); err != nil {
		t.Fatal(err)
	}
	if versions != len(files) || indexes != 0 || declarations != 1 {
		t.Errorf("catalog trial left versions=%d indexes=%d declarations=%d; want %d, 0, 1", versions, indexes, declarations, len(files))
	}
	checkRefusals(t, ReleaseOrderRefusals(set, nil, nil), len(files), nil, releaseFirst)
	return database, check.refusals
}

func TestAddedMigrationsTriggerRelianceUsesAppliedCatalogDefinitions(t *testing.T) {
	t.Parallel()
	const upsert = `create function ib_up() returns trigger language plpgsql as $f$ begin
		insert into ib_t (a, b) values (new.x, new.y) on conflict (a, b) do nothing;
		return new;
	end $f$`
	const noop = `create or replace function ib_up() returns trigger language plpgsql as $f$ begin return new; end $f$`
	const skipped = `do $d$ begin if exists (select from ib_u) then ` + noop + `; end if; end $d$`
	const replaced = `do $d$ begin ` + noop + `; end $d$`
	const trigger = `create trigger ib_u_up after insert on ib_u for each row execute function ib_up()`
	for _, row := range []struct {
		name, tables, replacement string
		listed, reliance, writes  bool
	}{
		{"a skipped replacement leaves the entry body callable", ibTables, skipped, true, true, true},
		{"an executed listed replacement leaves the no-op in the catalog", ibTables, replaced, true, false, false},
		{"a deterministic top-level replacement leaves the no-op in the catalog", ibTables, noop, false, false, false},
		{"a separately held key makes the unchanged body valid", `create table ib_t (a integer, b integer, primary key (a, b)); create table ib_u (x integer, y integer)`, skipped, true, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			files := []string{row.tables + "; insert into ib_t values (9, 10); " + upsert, row.replacement, ibBuild, trigger}
			var listed map[int]string
			if row.listed {
				listed = map[int]string{2: "the block may replace the earlier trigger function before its later registration"}
			}
			database, refusals := catalogCallWitness(t, files, listed)
			var want []wantRefusal
			if row.reliance {
				want = []wantRefusal{atLine(4, 1, ibIndex)}
			}
			checkRefusals(t, refusals, len(files), want, saysArbiter)
			var triggers, targetRows, targetSum, sourceRows int
			if err := database.Pool.QueryRow(t.Context(), `select
				(select count(*) from pg_trigger where tgrelid = 'public.ib_u'::regclass and tgname = 'ib_u_up'
					and tgfoid = 'public.ib_up()'::regprocedure and not tgisinternal),
				(select count(*) from public.ib_t), (select sum(a + b) from public.ib_t),
				(select count(*) from public.ib_u)`).Scan(&triggers, &targetRows, &targetSum, &sourceRows); err != nil {
				t.Fatal(err)
			}
			if triggers != 1 || targetRows != 1 || targetSum != 19 || sourceRows != 0 {
				t.Errorf("registration left triggers=%d target=%d/%d source=%d; want 1, 1/19, 0", triggers, targetRows, targetSum, sourceRows)
			}
			_, err := database.Pool.Exec(t.Context(), `insert into public.ib_u values (1, 2)`)
			if row.reliance {
				var failure *pgconn.PgError
				if !errors.As(err, &failure) || failure.Code != "42P10" {
					t.Errorf("the named trigger with its key owed returned %v, want PostgreSQL SQLSTATE 42P10", err)
				}
			} else if err != nil {
				t.Fatalf("execute the registered trigger with its applied definition: %v", err)
			}
			if err := database.Pool.QueryRow(t.Context(), `select (select count(*) from public.ib_t),
				(select sum(a + b) from public.ib_t), (select count(*) from public.ib_u)`).Scan(&targetRows, &targetSum, &sourceRows); err != nil {
				t.Fatal(err)
			}
			wantTargetRows, wantTargetSum, wantSourceRows := 1, 19, 1
			if row.reliance {
				wantSourceRows = 0
			} else if row.writes {
				wantTargetRows, wantTargetSum = 2, 22
			}
			if targetRows != wantTargetRows || targetSum != wantTargetSum || sourceRows != wantSourceRows {
				t.Errorf("named trigger left target=%d/%d source=%d; want %d/%d, %d",
					targetRows, targetSum, sourceRows, wantTargetRows, wantTargetSum, wantSourceRows)
			}
		})
	}
}

func TestAddedMigrationsSamePieceCallKeepsItsEntryCatalogBody(t *testing.T) {
	t.Parallel()
	const upsert = `create function ib_up() returns void language plpgsql as $f$ begin
		insert into ib_t (a, b) values (1, 2) on conflict (a, b) do nothing;
	end $f$`
	const noop = `create or replace function ib_up() returns void language plpgsql as $f$ begin null; end $f$`
	for _, row := range []struct {
		name, body, tables string
		reliance           bool
	}{
		{"the entry call runs before a possible replacement", `do $d$ begin perform ib_up(); ` + noop + `; end $d$`,
			ibPlainKey, true},
		{"an earlier deterministic piece replaces the entry body", noop + `; do $d$ begin perform ib_up(); end $d$`,
			ibPlainKey, false},
		{"the entry call has a separately held key", `do $d$ begin perform ib_up(); ` + noop + `; end $d$`,
			`create table ib_t (a integer, b integer, primary key (a, b)); create table ib_u (x integer, y integer);`, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			files := []string{row.tables + upsert, ibBuild, row.body}
			listed := map[int]string{3: "the call may run the entry definition before the block replaces it"}
			database, refusals := catalogCallWitness(t, files, listed)
			var want []wantRefusal
			if row.reliance {
				want = []wantRefusal{atLine(3, 1, ibIndex)}
			}
			checkRefusals(t, refusals, len(files), want, saysArbiter)
			var rows, value, functions int
			if err := database.Pool.QueryRow(t.Context(), `select (select count(*) from public.ib_t),
				(select coalesce(sum(a + b), 0) from public.ib_t),
				(select count(*) from pg_proc where oid = 'public.ib_up()'::regprocedure and prorettype = 'void'::regtype)`).Scan(
				&rows, &value, &functions); err != nil {
				t.Fatal(err)
			}
			wantRows, wantValue := 1, 3
			if row.name == "an earlier deterministic piece replaces the entry body" {
				wantRows, wantValue = 0, 0
			}
			if rows != wantRows || value != wantValue || functions != 1 {
				t.Errorf("same-piece call left rows=%d value=%d functions=%d; want %d, %d, 1", rows, value, functions, wantRows, wantValue)
			}
			if _, err := database.Pool.Exec(t.Context(), `select public.ib_up()`); err != nil {
				t.Fatalf("call the applied no-op definition: %v", err)
			}
			var afterRows int
			if err := database.Pool.QueryRow(t.Context(), `select count(*) from public.ib_t`).Scan(&afterRows); err != nil {
				t.Fatal(err)
			}
			if afterRows != wantRows {
				t.Errorf("the applied no-op left %d rows after a second call, want %d", afterRows, wantRows)
			}
		})
	}
}
