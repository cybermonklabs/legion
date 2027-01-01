package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
)

func TestColumnSourcesReadTheShippedSet(t *testing.T) {
	t.Parallel()
	set, err := store.EmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	want := map[pgmigrate.TableColumn]*kind{
		{Table: "embeddings_rate_limit", Column: "last_refill_at"}:      &transactionTime,
		{Table: "file_text_backlog_turn", Column: "next_at"}:            &transactionTime,
		{Table: "graph_nodes", Column: "made_at"}:                       &transactionTime,
		{Table: "graph_tuples", Column: "at"}:                           &transactionTime,
		{Table: "search_items_bm25_terms_fill", Column: "completed_at"}: &transactionTime,
		{Table: "meaning_vectors_fill", Column: "progress_at"}:          &clockTime,
	}
	columns := slices.Collect(maps.Keys(want))
	for name, migrations := range map[string][]pgmigrate.Migration{"the shipped set": set, "the shipped set without its covered files": withoutCoveredFiles(set)} {
		sources, err := pgmigrate.ColumnSources(migrations, columns)
		if err != nil {
			t.Fatalf("ColumnSources refuses %s: %v", name, err)
		}
		for c, wantKind := range want {
			got, err := kindOf(column{Schema: "public", Table: c.Table, Column: c.Column}, sources[c])
			if err != nil {
				t.Errorf("%s: %s.%s: %v", name, c.Table, c.Column, err)
				continue
			}
			if got != wantKind {
				t.Errorf("%s: %s.%s is of the kind %s; want %s", name, c.Table, c.Column, got.name, wantKind.name)
			}
		}
	}
}

func TestAColumnOfABaselineTakesTheVersionsItCovers(t *testing.T) {
	t.Parallel()
	files := crafted{"0001_a.up.sql": "select 1;\n", "0002_b.up.sql": "select 2;\n"}
	set := crafted{"0003_baseline.up.sql": baselineOver(t, files, "0001_a.up.sql", "0002_b.up.sql") + "UPDATE public.t SET at = clock_timestamp() WHERE id IN ('1'::integer);\n"}.load(t)
	at := column{Schema: "public", Table: "t", Column: "at"}
	found, _, problems := kindsOf(set, map[column][]key{at: {keyOf("1")}})
	if len(problems) > 0 {
		t.Fatalf("no kind holds the column: %v", problems)
	}
	if got := found[at]; got.kind != &clockTime || !slices.Equal(got.versions, []int{1, 2}) {
		t.Errorf("the column is of the kind %s, written by the versions %v; want %s and the versions that the baseline covers, [1 2]", got.name, got.versions, clockTime.name)
	}
}

func TestAColumnTakesTheKindThatCoversEveryOtherKindItsSourcesCall(t *testing.T) {
	t.Parallel()
	source := func(calls ...string) pgmigrate.ColumnSource {
		return pgmigrate.ColumnSource{File: "0001_t.up.sql", Line: 1, Text: "t", Calls: calls}
	}
	for _, tc := range []struct {
		name    string
		sources []pgmigrate.ColumnSource
		want    *kind
	}{
		{"a clock alone", []pgmigrate.ColumnSource{source("clock_timestamp")}, &clockTime},
		{"a transaction time and a clock", []pgmigrate.ColumnSource{source("now"), source("statement_timestamp")}, &clockTime},
		{"a transaction id and a clock", []pgmigrate.ColumnSource{source("pg_current_xact_id"), source("clock_timestamp")}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := kindOf(column{Schema: "public", Table: "t", Column: "at"}, tc.sources)
			switch {
			case tc.want == nil && !errors.As(err, new(undecided)):
				t.Errorf("the column takes the kind %v, %v; want a refusal that a new kind solves, since neither kind covers the other", got, err)
			case tc.want != nil && err != nil:
				t.Errorf("kindOf refuses the column: %v; want the kind %s", err, tc.want.name)
			case tc.want != nil && got != tc.want:
				t.Errorf("the column takes the kind %s; want %s", got.name, tc.want.name)
			}
		})
	}
}

func TestAFrozenTransactionIdSeedFailsItsAssertion(t *testing.T) {
	t.Parallel()
	server := testServer(t)
	set := editedFixtureFile().with(crafted{
		"0001_fill.up.sql": "create table fill_t (id integer primary key, migration_xid xid8 not null);\n" +
			"insert into fill_t (id, migration_xid) values (1, pg_current_xact_id());\n" +
			"create table stamped_t (id integer primary key, at timestamptz not null);\n" +
			"insert into stamped_t (id, at) values (1, now());\n" +
			"create table clocked_t (id integer primary key, at timestamptz not null default now());\n" +
			"insert into clocked_t (id) values (1);\n" +
			"update clocked_t set at = clock_timestamp();\n",
	})
	repo := newScratchRepo(t)
	commit := repo.commit(set)
	repo.setMain(commit)
	ctx := context.Background()
	text, err := cutBaseline(ctx, &testLog{t: t}, cutInputs{server: server, repo: repo.dir, from: commit, release: commit, cut: 1, version: cutVersion, lists: shipped})
	if err != nil {
		t.Fatalf("cut: %v", err)
	}
	name := strconv.Itoa(cutVersion) + "_baseline.up.sql"
	replay := migrated(t, server, set)
	conn, err := testdb.Connect(ctx, urlFlag, replay.URL())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	keys := []key{keyOf("1")}
	written := []int{1}
	cells := []struct {
		column column
		kind   varyingKind
		read   string
	}{
		{column{Schema: "public", Table: "fill_t", Column: "migration_xid"}, varyingKind{&transactionID, written}, "select migration_xid::text from fill_t where id = 1"},
		{column{Schema: "public", Table: "stamped_t", Column: "at"}, varyingKind{&transactionTime, written}, "select at::text from stamped_t where id = 1"},
		{column{Schema: "public", Table: "clocked_t", Column: "at"}, varyingKind{&clockTime, written}, "select at::text from clocked_t where id = 1"},
	}
	load := func(t *testing.T, text string) testdb.Scratch {
		t.Helper()
		database := testDatabase(t, server)
		if err := migrateWithTexts(t, database.URL(), set.with(crafted{name: text})); err != nil {
			t.Fatalf("the runner does not load the baseline: %v", err)
		}
		return database
	}
	loaded := load(t, text)
	for _, cell := range cells {
		findings, err := checkKind(ctx, loaded.URL(), "the loaded baseline", cell.column, cell.kind, keys)
		if err != nil {
			t.Fatal(err)
		}
		if len(findings) > 0 {
			t.Errorf("the cut's baseline fails the assertion of %s:%s", cell.column, findingsOf(findings))
		}
	}
	for _, cell := range cells {
		var frozen string
		if err := conn.QueryRow(ctx, cell.read).Scan(&frozen); err != nil {
			t.Fatal(err)
		}
		update := "UPDATE public." + cell.column.Table + " SET " + cell.column.Column + " = " + cell.kind.expression + " WHERE id IN ('1'::integer);\n"
		if !strings.Contains(text, update) {
			t.Fatalf("the baseline holds no line %q", update)
		}
		for _, variant := range []struct{ name, text string }{
			{"without its UPDATE line", strings.Replace(text, update, "", 1)},
			{"frozen at a replay's value", strings.Replace(text, update, strings.Replace(update, cell.kind.expression, "'"+frozen+"'", 1), 1)},
		} {
			t.Run(cell.column.String()+" "+variant.name, func(t *testing.T) {
				t.Parallel()
				findings, err := checkKind(ctx, load(t, variant.text).URL(), "the frozen baseline", cell.column, cell.kind, keys)
				if err != nil {
					t.Fatal(err)
				}
				if !hasFinding(findings, "assertion", cell.column.String()) {
					t.Errorf("the frozen cell passes its assertion; findings:%s", findingsOf(findings))
				}
			})
		}
	}
}

const guardedFile = `create function bytea_refusal() returns text language sql stable as $$
  select 'dispatch-test: bytea_output is ' || split_part(setting, '=', 2) || ', not hex'
  from pg_db_role_setting s cross join unnest(s.setconfig) setting
  where s.setdatabase = (select oid from pg_database where datname = current_database()) and s.setrole = 0
    and starts_with(setting, 'bytea_output=') and setting <> 'bytea_output=hex' $$;
create function bytea_refuse() returns void language plpgsql as $guard$
declare
  refusal text := bytea_refusal();
begin
  if refusal is not null then
    raise exception '%', refusal;
  end if;
end
$guard$;
select bytea_refuse();
drop function bytea_refuse();
create table guarded_t (id integer primary key);
`

func TestTheBaselineRepeatsADatabaseGuard(t *testing.T) {
	t.Parallel()
	server := testServer(t)
	set := editedFixtureFile().with(crafted{"0001_guarded.up.sql": guardedFile})
	repo := newScratchRepo(t)
	commit := repo.commit(set)
	repo.setMain(commit)
	ctx := context.Background()
	declared := []guard{{file: "0001_guarded.up.sql", statements: []string{"create function bytea_refuse()", "select bytea_refuse()", "drop function bytea_refuse()"}}}
	inputs := cutInputs{server: server, repo: repo.dir, from: commit, release: commit, cut: 1, version: cutVersion, lists: declarations{guards: declared}}
	text, err := cutBaseline(ctx, &testLog{t: t}, inputs)
	if err != nil {
		t.Fatalf("cut: %v", err)
	}
	name := strconv.Itoa(cutVersion) + "_baseline.up.sql"
	escape := func(t *testing.T) testdb.Scratch {
		t.Helper()
		database := testDatabase(t, server)
		execOn(t, server, "alter database "+database.Name+" set bytea_output = 'escape'")
		return database
	}

	refused := escape(t)
	err = migrateWithTexts(t, refused.URL(), set.with(crafted{name: text}))
	if err == nil || !strings.Contains(err.Error(), "dispatch-test: bytea_output is escape, not hex") {
		t.Fatalf("the baseline on an escape database: %v; want the guard's refusal", err)
	}
	conn, err := testdb.Connect(ctx, urlFlag, refused.URL())
	if err != nil {
		t.Fatal(err)
	}
	var tableExists bool
	var rows int
	if err := conn.QueryRow(ctx, "select to_regclass('guarded_t') is not null, (select count(*) from schema_migrations)").Scan(&tableExists, &rows); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close(ctx)
	if tableExists || rows != 0 {
		t.Errorf("the refused baseline left guarded_t (%t) and %d rows of schema_migrations; want neither", tableExists, rows)
	}

	if err := migrateWithTexts(t, testDatabase(t, server).URL(), set.with(crafted{name: text})); err != nil {
		t.Errorf("the baseline on a plain database: %v", err)
	}

	source, err := pgmigrate.Load(set.fs(), "migrations")
	if err != nil {
		t.Fatal(err)
	}
	statements, err := guardStatements(source, inputs.cut, declared)
	if err != nil {
		t.Fatal(err)
	}
	unguarded := text
	for _, statement := range statements {
		if !strings.Contains(unguarded, statement+";\n") {
			t.Fatalf("the baseline holds no guard statement %q", statement)
		}
		unguarded = strings.Replace(unguarded, statement+";\n", "", 1)
	}
	if err := migrateWithTexts(t, escape(t).URL(), set.with(crafted{name: unguarded})); err != nil {
		t.Errorf("the baseline without the guard's statements on an escape database: %v", err)
	}

	missing := []guard{{file: "0001_guarded.up.sql", statements: []string{"select bytea_refuse()", "select bytea_absent()"}}}
	inputs.lists.guards = missing
	if _, err := cutBaseline(ctx, &testLog{t: t}, inputs); err == nil || !strings.Contains(err.Error(), "select bytea_absent()") {
		t.Errorf("a cut whose guard declares a statement its file lacks: %v; want a refusal naming it", err)
	}
}

func TestTheRecordOfAColumnNamesItsFirstSourcesAndCountsTheRest(t *testing.T) {
	t.Parallel()
	sources := make([]pgmigrate.ColumnSource, shownPerTable+3)
	for i := range sources {
		sources[i] = pgmigrate.ColumnSource{File: fmt.Sprintf("%04d_a.up.sql", i+1), Line: 1, Text: "select now()", Calls: []string{"now"}}
	}
	described := describeSources(sources)
	last, first := sources[shownPerTable-1].File, sources[shownPerTable].File
	if !strings.Contains(described, last) || strings.Contains(described, first) || !strings.HasSuffix(described, "; and 3 more") {
		t.Errorf("the sources read %q; want them through %s, and then a count of 3 more", described, last)
	}
	if whole := describeSources(sources[:shownPerTable]); strings.Contains(whole, "more") {
		t.Errorf("%d sources read %q; want each named and no count", shownPerTable, whole)
	}
}
