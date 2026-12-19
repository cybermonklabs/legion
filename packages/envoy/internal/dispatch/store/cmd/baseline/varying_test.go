package main

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// Every statement of the shipped set that writes one of the eight columns whose values differ
// between two replays of it parses, and each column's sources call the functions of exactly the
// kind the measurement of two replays named: no other test parses the statements of those tables.
func TestColumnSourcesReadTheShippedSet(t *testing.T) {
	t.Parallel()
	set, err := store.EmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	want := map[pgmigrate.TableColumn]*kind{
		{Table: "graph_nodes", Column: "made_at"}:                        &transactionTime,
		{Table: "graph_tuples", Column: "at"}:                            &transactionTime,
		{Table: "embeddings_rate_limit", Column: "last_refill_at"}:       &transactionTime,
		{Table: "search_items_fill", Column: "completed_at"}:             &transactionTime,
		{Table: "priority_members_fill", Column: "migration_xid"}:        &transactionID,
		{Table: "issue_resolved_fill", Column: "migration_xid"}:          &transactionID,
		{Table: "priority_members_fields_fill", Column: "migration_xid"}: &transactionID,
		{Table: "priority_members_order_fill", Column: "migration_xid"}:  &transactionID,
	}
	var columns []pgmigrate.TableColumn
	for c := range want {
		columns = append(columns, c)
	}
	sources, err := pgmigrate.ColumnSources(set, columns)
	if err != nil {
		t.Fatalf("ColumnSources refuses the shipped set: %v", err)
	}
	for c, wantKind := range want {
		got, err := kindOf(column{Schema: "public", Table: c.Table, Column: c.Column}, sources[c])
		if err != nil {
			t.Errorf("%s.%s: %v", c.Table, c.Column, err)
			continue
		}
		if got != wantKind {
			t.Errorf("%s.%s is of the kind %s; want %s", c.Table, c.Column, got.name, wantKind.name)
		}
	}
}

// The cut's baseline computes a fill table's pg_current_xact_id() cell and a now() cell again in
// its load's transaction, so each kind's assertion holds on a database the runner loads it into. A
// copy of the baseline without the UPDATE line of either cell, which then holds the dump's fixed
// literal, and a copy that freezes the cell at the value a replay wrote, a committed transaction
// of this server and a real transaction time, each loads and fails its kind's assertion, naming
// the table and the column.
func TestAFrozenTransactionIdSeedFailsItsAssertion(t *testing.T) {
	t.Parallel()
	server := testServer(t)
	set := editedFixtureFile().with(crafted{
		"0001_fill.up.sql": "create table fill_t (id integer primary key, migration_xid xid8 not null);\n" +
			"insert into fill_t (id, migration_xid) values (1, pg_current_xact_id());\n" +
			"create table stamped_t (id integer primary key, at timestamptz not null);\n" +
			"insert into stamped_t (id, at) values (1, now());\n",
	})
	repo := newScratchRepo(t)
	commit := repo.commit(set)
	repo.setMain(commit)
	ctx := context.Background()
	text, err := cutBaseline(ctx, &testLog{t: t}, cutInputs{server: server, repo: repo.dir, from: commit, release: commit, cut: 1, version: cutVersion, guards: guards})
	if err != nil {
		t.Fatalf("cut: %v", err)
	}
	name := strconv.Itoa(cutVersion) + "_baseline.up.sql"
	replay := migrated(t, server, set)
	conn, err := connect(ctx, replay.url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	keys := []key{keyOf("1")}
	cells := []struct {
		column column
		kind   *kind
		read   string
	}{
		{column{Schema: "public", Table: "fill_t", Column: "migration_xid"}, &transactionID, "select migration_xid::text from fill_t where id = 1"},
		{column{Schema: "public", Table: "stamped_t", Column: "at"}, &transactionTime, "select at::text from stamped_t where id = 1"},
	}
	load := func(t *testing.T, text string) scratchDatabase {
		t.Helper()
		database := testDatabase(t, server)
		if err := migrateWithTexts(t, database.url, set.with(crafted{name: text})); err != nil {
			t.Fatalf("the runner does not load the baseline: %v", err)
		}
		return database
	}
	loaded := load(t, text)
	for _, cell := range cells {
		findings, err := checkKind(ctx, loaded.url, "the loaded baseline", cell.column, cell.kind, keys)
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
				findings, err := checkKind(ctx, load(t, variant.text).url, "the frozen baseline", cell.column, cell.kind, keys)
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

// guardedFile is a crafted file in the form of 20261130131125_pull_request_texts.up.sql's guard: a
// function that answers why the database is refused, one that raises that answer, its select and
// its drop. It refuses a database whose bytea_output is not hex.
const guardedFile = `create function bytea_refusal() returns text language sql stable as $$ select case when current_setting('bytea_output') <> 'hex' then 'dispatch-test: bytea_output is ' || current_setting('bytea_output') || ', not hex' end $$;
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

// The cut repeats a guard its declarations name, a crafted one in place of the shipped set's: its
// baseline, loaded through the runner on a database whose bytea_output is escape, fails with the
// guard's own message and stores nothing, and it loads on a plain database. The same baseline
// without the guard's statements loads on the escape database too, and a declared statement the
// file does not hold stops the cut, naming it.
func TestTheBaselineRepeatsADatabaseGuard(t *testing.T) {
	t.Parallel()
	server := testServer(t)
	set := editedFixtureFile().with(crafted{"0001_guarded.up.sql": guardedFile})
	repo := newScratchRepo(t)
	commit := repo.commit(set)
	repo.setMain(commit)
	ctx := context.Background()
	declared := []guard{{file: "0001_guarded.up.sql", statements: []string{"create function bytea_refuse()", "select bytea_refuse()", "drop function bytea_refuse()"}}}
	inputs := cutInputs{server: server, repo: repo.dir, from: commit, release: commit, cut: 1, version: cutVersion, guards: declared}
	text, err := cutBaseline(ctx, &testLog{t: t}, inputs)
	if err != nil {
		t.Fatalf("cut: %v", err)
	}
	name := strconv.Itoa(cutVersion) + "_baseline.up.sql"
	escape := func(t *testing.T) scratchDatabase {
		t.Helper()
		database := testDatabase(t, server)
		if err := admin(ctx, server, "alter database "+database.name+" set bytea_output = 'escape'"); err != nil {
			t.Fatal(err)
		}
		return database
	}

	refused := escape(t)
	err = migrateWithTexts(t, refused.url, set.with(crafted{name: text}))
	if err == nil || !strings.Contains(err.Error(), "dispatch-test: bytea_output is escape, not hex") {
		t.Fatalf("the baseline on an escape database: %v; want the guard's refusal", err)
	}
	conn, err := connect(ctx, refused.url)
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

	if err := migrateWithTexts(t, testDatabase(t, server).url, set.with(crafted{name: text})); err != nil {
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
	if err := migrateWithTexts(t, escape(t).url, set.with(crafted{name: unguarded})); err != nil {
		t.Errorf("the baseline without the guard's statements on an escape database: %v", err)
	}

	missing := []guard{{file: "0001_guarded.up.sql", statements: []string{"select bytea_refuse()", "select bytea_absent()"}}}
	inputs.guards = missing
	if _, err := cutBaseline(ctx, &testLog{t: t}, inputs); err == nil || !strings.Contains(err.Error(), "select bytea_absent()") {
		t.Errorf("a cut whose guard declares a statement its file lacks: %v; want a refusal naming it", err)
	}
}
