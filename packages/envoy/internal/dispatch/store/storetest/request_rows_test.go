//go:build testhooks

package storetest

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// laterTablesClosed closes each table that ClosedLater keeps open: the index check judges only a table with row security.
func laterTablesClosed() []string {
	var statements []string
	for _, name := range slices.Sorted(maps.Keys(store.RowSecurityClasses)) {
		if store.RowSecurityClasses[name].ClosedLater != "" {
			statements = append(statements, "alter table "+publicTable(name)+" enable row level security",
				"create policy dispatch_row_security on "+publicTable(name)+" to "+store.RequestRole+" using (false) with check (false)")
		}
	}
	return statements
}

func checkConnection(t *testing.T, statements ...string) (context.Context, *pgx.Conn) {
	t.Helper()
	ctx := testwait.Context(t)
	p0 := time.Now()
	database := Open(t)
	probeSince("checkConnection Open", p0)
	p0 = time.Now()
	for _, statement := range statements {
		if err := RunScript(ctx, database.Pool, statement); err != nil {
			t.Fatalf("%s: %v", excerpt(statement), err)
		}
	}
	probeSince("checkConnection statements", p0)
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(connection.Release)
	return ctx, connection.Conn()
}

func prepared(t *testing.T, ctx context.Context, conn *pgx.Conn) (pgx.Tx, checkCatalog) {
	t.Helper()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(ctx)) })
	p0 := time.Now()
	catalog, err := prepareTables(ctx, tx, nil)
	if err != nil {
		t.Fatalf("prepare the tables: %v", err)
	}
	probeSince("prepared prepareTables", p0)
	return tx, catalog
}

func TestTheIndexCheckSeedsEveryProtectedTableWithItsSchemaInPlace(t *testing.T) {
	t.Parallel()
	ctx, conn := checkConnection(t)
	constraints := func(rows pgx.Rows, err error) []string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		read, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return read
	}
	const definitions = `select conrelid::regclass::text || ' ' || conname || ' ' || pg_get_constraintdef(oid) || ' ' || convalidated::text
		from pg_constraint where connamespace = 'public'::regnamespace order by 1`
	before := constraints(conn.Query(ctx, definitions))

	tx, catalog := prepared(t, ctx, conn)

	oneRow := []string{}
	for _, table := range slices.Sorted(maps.Keys(catalog.protected)) {
		rows := catalog.protected[table]
		if rows.refused != nil {
			t.Errorf("%s: %v", table, rows.refused)
		}
		if rows.oneRow != "" {
			oneRow = append(oneRow, table)
			t.Logf("%s holds one row by its schema: %s", table, rows.oneRow)
			if rows.held != 1 {
				t.Errorf("%s holds %d rows, want the one its schema allows", table, rows.held)
			}
		}
	}
	if !slices.Equal(before, constraints(tx.Query(ctx, definitions))) {
		t.Error("the seed changed a constraint")
	}
	var large, inflated int
	if err := tx.QueryRow(ctx, `select count(*) filter (where relname = 'issues'), count(*) filter (where relname::text = any($1::text[]))
		from pg_class where relnamespace = 'public'::regnamespace and reltuples = 1000000`, oneRow).Scan(&large, &inflated); err != nil {
		t.Fatal(err)
	}
	if large != 1 || inflated != 0 {
		t.Errorf("the planner is told that issues (%d) and %d tables of one row are large, want issues alone", large, inflated)
	}
}

func TestTheIndexCheckSeedsRouteRosterSessionsAsAJSONArray(t *testing.T) {
	t.Parallel()
	ctx, conn := checkConnection(t)
	tx, _ := prepared(t, ctx, conn)

	var kind string
	var count int
	if err := tx.QueryRow(ctx, `select jsonb_typeof(sessions), (select count(*) from jsonb_array_elements(sessions)) from public.route_roster`).Scan(&kind, &count); err != nil {
		t.Fatalf("read seeded route_roster.sessions as array: %v", err)
	}
	if kind != "array" || count != 0 {
		t.Errorf("seeded route_roster.sessions has typeof=%q and %d elements, want array with 0 elements", kind, count)
	}
}

func TestTheIndexCheckSeedMeetsChecksAndForeignKeys(t *testing.T) {
	t.Parallel()
	ctx, conn := checkConnection(t, `
		create table seed_owner (key text primary key check (key ~ '^[A-Z][A-Z0-9]{1,9}$'));
		create table seed_item (
			id uuid primary key default gen_random_uuid(), owner_key text references seed_owner(key), other_key text references seed_owner(key),
			state text not null check (state in ('open', 'done')), done_at timestamptz, version integer not null check (version < 5),
			check ((state = 'done') = (done_at is not null)), check ((owner_key is null) <> (other_key is null)));
		alter table seed_item enable row level security;
		create table seed_left (id uuid primary key);
		create table seed_right (id uuid primary key, left_id uuid references seed_left(id));
		alter table seed_left add column right_id uuid references seed_right(id);
		alter table seed_left enable row level security;
		create table seed_part (owner_key text references seed_owner(key), id text, primary key (owner_key, id));
		create table seed_link (
			owner_key text references seed_owner(key), from_id text, to_id text, primary key (owner_key, from_id, to_id),
			foreign key (owner_key, from_id) references seed_part(owner_key, id), foreign key (owner_key, to_id) references seed_part(owner_key, id));
		alter table seed_link enable row level security;
		create table seed_never (word text not null check (length(word) > 1000));
		alter table seed_never enable row level security`)

	tx, catalog := prepared(t, ctx, conn)

	for _, table := range []string{"seed_item", "seed_left", "seed_link"} {
		if rows := catalog.protected[table]; rows.refused != nil || rows.held != seededRows {
			t.Errorf("%s holds %d rows, %v, want %d", table, rows.held, rows.refused, seededRows)
		}
	}
	if rows := catalog.protected["seed_never"]; rows.held != 0 || rows.refused == nil || !strings.Contains(rows.refused.Error(), "seed_never_word_check") {
		t.Errorf("seed_never holds %d rows, %v, want none and the check that no value of the seed meets", rows.held, rows.refused)
	}
	var orphans int
	if err := tx.QueryRow(ctx, `select count(*) from seed_item i where not exists (
		select from seed_owner o where o.key = coalesce(i.owner_key, i.other_key))`).Scan(&orphans); err != nil || orphans != 0 {
		t.Errorf("%d rows of seed_item name no owner, %v", orphans, err)
	}
}

func TestTheIndexCheckTakesATableOfOneRowFromItsSchema(t *testing.T) {
	t.Parallel()
	ctx, conn := checkConnection(t, `
		create table one_flag (singleton boolean primary key default true check (singleton), note text);
		create table one_number (id integer primary key default 1 check (id = 1), note text);
		create table small_today (id integer primary key check (id in (1, 2)), note text);
		create table many_rows (id boolean not null check (id), word text not null, note text, primary key (id, word))`,
		`do $$ declare name text; begin
			foreach name in array array['one_flag', 'one_number', 'small_today', 'many_rows'] loop
				execute format('create index on %I (lower(note))', name);
				execute format('alter table %I enable row level security', name);
				execute format('create policy viewer on %I to dispatch_app using ((select dispatch_viewer_open()))', name);
				execute format('grant select on %I to dispatch_app', name);
			end loop; end $$`)

	report, err := checkStatements(ctx, conn, []requestStatement{
		{sql: "select f.note from one_flag f, one_number n where lower(f.note) = $1 and lower(n.note) = $1", place: "the reads of one row"},
		{sql: "select m.note from one_flag f, many_rows m where lower(f.note) = $1 and lower(m.note) = $1", place: "a read beside many rows"},
		{sql: "select note from small_today where lower(note) = $1", place: "the small table"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	lost := map[string]bool{}
	for _, fault := range report.faults {
		switch fault.Table {
		case "many_rows":
			lost[fault.Table] = lost[fault.Table] || slices.Equal(fault.Without, []string{"note"})
		case "small_today":
			lost[fault.Table] = fault.Refused != nil
		default:
			t.Errorf("the check answered %s, want no fault of a table that its schema holds to one row", fault)
		}
	}
	if !lost["many_rows"] || !lost["small_today"] {
		t.Errorf("the check answered %v, want many_rows judged as usual and small_today not proved", report.faults)
	}
	if flag, number := len(report.oneRow["one_flag"].sent), len(report.oneRow["one_number"].sent); len(report.oneRow) != 2 || flag != 2 || number != 1 {
		t.Errorf("the check names the reads of one row %q, want two statements of one_flag and one of one_number", report.oneRow.lines())
	}
}

func TestTheIndexCheckAcceptsOnlyACheckThatAllowsOneValue(t *testing.T) {
	t.Parallel()
	for expression, want := range map[string]bool{
		"id": true, "(id = 1)": true, "(id = '-1'::integer)": true, "(id = true)": true, "(id = 'only'::text)": true,
		"(id > 0)": false, "(id = ANY (ARRAY[1, 2]))": false, "((id = 1) OR (id = 2))": false, "(id = other)": false, "(NOT id)": false, "(id <= 1)": false,
	} {
		if got := (keyCheck{Column: "id", Expression: expression}).allowsOneValue(); got != want {
			t.Errorf("check (%s) allows one value: %t, want %t", expression, got, want)
		}
	}
}

func TestTheIndexCheckNamesEachDirectUseOfATableOfTheServer(t *testing.T) {
	t.Parallel()
	ctx, conn := checkConnection(t, `
		create table server_probe (word text primary key);
		alter table server_probe enable row level security;
		create policy closed on server_probe to dispatch_app using (false) with check (false);
		grant select, insert on server_probe to dispatch_app;
		create table server_revoked_probe (word text primary key);
		alter table server_revoked_probe enable row level security;
		create policy closed on server_revoked_probe to dispatch_app using (false) with check (false);
		revoke select, insert, update, delete on server_revoked_probe from dispatch_app;
		create table open_revoked_probe (word text primary key);
		alter table open_revoked_probe enable row level security;
		create policy viewer on open_revoked_probe to dispatch_app using ((select dispatch_viewer_open()));
		revoke select, insert, update, delete on open_revoked_probe from dispatch_app;
		create function server_probe_word(sought text) returns text language sql stable security definer
			set search_path = pg_catalog, public, pg_temp as $$ select p.word from public.server_probe p where p.word = sought $$;
		grant execute on function server_probe_word(text) to dispatch_app`)

	report, err := checkStatements(ctx, conn, []requestStatement{
		{sql: "select word from server_probe where word = $1", place: "a read"},
		{sql: "insert into server_probe (word) values ($1)", place: "a write"},
		{sql: "select word from server_revoked_probe where word = $1", place: "a revoked closed read"},
		{sql: "select word from open_revoked_probe where word = $1", place: "a revoked open read"},
		{sql: "select server_probe_word($1)", place: "a call", args: []any{"S1"}, kept: true},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	var closedPlaces []string
	var sawRevokedOpenRefusal bool
	for _, fault := range report.faults {
		switch {
		case fault.Closed && (fault.Table == "server_probe" || fault.Table == "server_revoked_probe"):
			closedPlaces = append(closedPlaces, fault.Place)
		case fault.Refused != nil && fault.Place == "a revoked open read" && store.ReadSQLState(fault.Refused).Is(pgerrcode.InsufficientPrivilege):
			sawRevokedOpenRefusal = true
		default:
			t.Errorf("the check answered %s, want only closed uses of server_probe/server_revoked_probe and 42501 refusal of open_revoked_probe", fault)
		}
	}
	slices.Sort(closedPlaces)
	if !slices.Equal(closedPlaces, []string{"a read", "a revoked closed read", "a write"}) {
		t.Errorf("the check named the closed uses at %q, want read, revoked closed read and write, and not the owner function call", closedPlaces)
	}
	if !sawRevokedOpenRefusal {
		t.Errorf("the check answered %v, want 42501 refusal on open_revoked_probe rather than treating it as CLOSED", report.faults)
	}
}

func TestTheIndexCheckProvesEachOfItsControlsOrNamesItNotApplicable(t *testing.T) {
	t.Parallel()
	ctx, conn := checkConnection(t)
	tx, catalog := prepared(t, ctx, conn)

	proved, notApplicable, err := proveControls(ctx, tx, catalog)
	if err != nil {
		t.Fatal(err)
	}

	if len(proved)+len(notApplicable) != 16 {
		t.Errorf("the check proved %q and left out %q, want its sixteen controls", proved, notApplicable)
	}
	if slices.Contains(catalog.policies, closedControlTable) && !slices.Contains(proved, functionControl) {
		t.Errorf("the check proved %q, want %q by its plan alone", proved, functionControl)
	}
}

func dropPolicies(table string) string {
	return `do $$ declare name text; begin
		for name in select polname from pg_policy where polrelid = 'public.` + table + `'::regclass loop
			execute format('drop policy %I on public.` + table + `', name);
		end loop; end $$`
}

func TestTheIndexCheckJudgesNothingWhereAControlAnswersOtherwise(t *testing.T) {
	t.Parallel()
	ctx, conn := checkConnection(t, "drop index issues_search")

	report, err := checkStatements(ctx, conn, []requestStatement{{sql: "select key from issues where key = $1", place: "a sound read"}}, nil)

	if err == nil || !strings.Contains(err.Error(), "4 text search, a GIN index: must be LOST") {
		t.Errorf("the check answered %v, want the control that lost its index", err)
	}
	if len(report.faults) != 0 {
		t.Errorf("the check judged %v, want nothing judged", report.faults)
	}
}

func TestTheIndexCheckNamesAControlThatIsNotApplicable(t *testing.T) {
	t.Parallel()
	read := []requestStatement{{sql: "select key from issues where key = $1", place: "a sound read"}}
	t.Run("no policy on one table of the controls", func(t *testing.T) {
		t.Parallel()
		ctx, conn := checkConnection(t, append(laterTablesClosed(), dropPolicies("graph_tuples"))...)
		report, err := checkStatements(ctx, conn, read, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(report.notApplicable) != 3 || slices.ContainsFunc(report.notApplicable, func(line string) bool {
			return !strings.Contains(line, "not applicable here: no policy on graph_tuples")
		}) {
			t.Errorf("the check names %q, want the three controls of graph_tuples", report.notApplicable)
		}
		if len(report.faults) != 0 {
			t.Errorf("the check answered %v, want no fault of the sound read", report.faults)
		}
	})
	t.Run("no policy on any", func(t *testing.T) {
		t.Parallel()
		ctx, conn := checkConnection(t, dropPolicies("graph_tuples"), dropPolicies("issues"), dropPolicies(closedControlTable))
		if _, err := checkStatements(ctx, conn, read, nil); err == nil || !strings.Contains(err.Error(), "proves nothing") {
			t.Errorf("the check answered %v, want a failure: no control proves it", err)
		}
	})
}

func TestAFunctionReachesATableThatALiteralNamesOnlyWhereItBuildsSQL(t *testing.T) {
	t.Parallel()
	catalog := checkCatalog{
		protected: map[string]tableRows{"asks": {}, "issues": {}},
		bodies: map[string]catalogBody{
			"names_it":        {Text: `select to_regclass('asks'), to_regprocedure('reads_it(text, text[])')`},
			"reads_it":        {Text: `select i.key from public.issues i where i.key = $1`},
			"names_and_reads": {Text: `select to_regclass('asks') from public.asks a where a.state = 'open'`},
			"calls_a_reader":  {Text: `select to_regclass('asks'), public.reads_it($1)`},
			"builds_it":       {Text: `begin execute format('select from %i', 'asks'); end`},
			"calls_a_builder": {Text: `select public.builds_any('asks')`},
			"builds_any":      {Text: `begin execute format('select from %i', $1); end`},
		},
	}
	for function, want := range map[string]struct {
		tables  []string
		dynamic bool
	}{
		"names_it":        {nil, false},
		"reads_it":        {[]string{"issues"}, false},
		"names_and_reads": {[]string{"asks"}, false},
		"calls_a_reader":  {[]string{"issues"}, false},
		"builds_it":       {[]string{"asks"}, true},
		"calls_a_builder": {[]string{"asks"}, true},
	} {
		if tables, dynamic := catalog.reachedFrom(function); !slices.Equal(tables, want.tables) || dynamic != want.dynamic {
			t.Errorf("%s reaches %v and builds SQL %t, want %v and %t", function, tables, dynamic, want.tables, want.dynamic)
		}
	}
}
