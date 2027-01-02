//go:build testhooks

package store

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

// readLogins is one transaction on a database, with a read login and the logins that dump it: one as the deployment makes
// it, and one that still holds the role of the read login from an older run.
type readLogins struct {
	tx                    pgx.Tx
	reader, dump, oldDump string
}

func readLoginFile(t *testing.T, name string) string {
	t.Helper()
	paths, err := filepath.Glob("migrations/*_read_login_" + name + ".up.sql")
	if err != nil || len(paths) != 1 {
		t.Fatalf("the migration of the read login's %s: %q (%v), want one", name, paths, err)
	}
	file, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	return string(file)
}

// readLoginTx is a transaction on a plain connection, because those of the store refuse a block and a savepoint as text.
func readLoginTx(t *testing.T, database *Store) pgx.Tx {
	t.Helper()
	conn, err := database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Release)
	tx, err := conn.Conn().Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) })
	return tx
}

// openReadLogins makes the logins in its transaction. The role dispatch_dump_reader belongs to the whole server, so a
// second test that makes it waits until the first has rolled back.
func openReadLogins(t *testing.T, database *Store) readLogins {
	t.Helper()
	suffix := randomDatabaseSuffix(t)
	logins := readLogins{tx: readLoginTx(t, database), reader: "read_login_" + suffix, dump: "read_dump_" + suffix, oldDump: "read_old_dump_" + suffix}
	_, grants, found := strings.Cut(readLoginFile(t, "functions"), "\ndo $$")
	grants, _, closed := strings.Cut(grants, "$$;")
	if !found || !closed {
		t.Fatal("the migration of the functions gives no login the right to run them")
	}
	rankReadersExec(t, logins.tx, `set local lock_timeout = 0; set local statement_timeout = 0; create role dispatch_dump_reader nologin; do $$`+grants+`$$;
		create role `+logins.reader+` nologin; create role `+logins.dump+` nologin; create role `+logins.oldDump+` nologin;
		grant usage on schema public to `+logins.reader+`, `+logins.dump+`, `+logins.oldDump+`;
		grant select on all tables in schema public to dispatch_dump_reader;
		grant dispatch_reader, dispatch_row_limited to `+logins.reader+`;
		grant dispatch_dump_reader to `+logins.dump+`, `+logins.oldDump+`;
		grant dispatch_reader, dispatch_row_limited to `+logins.oldDump+`;
		grant `+logins.reader+`, `+logins.dump+`, `+logins.oldDump+` to current_user with set true, inherit false`)
	return logins
}

// as runs read as login, and as the tables' owner for an empty name. What it writes is undone.
func (l readLogins) as(t *testing.T, login string, read func(pgx.Tx)) {
	t.Helper()
	nested, err := l.tx.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = nested.Rollback(context.WithoutCancel(t.Context())) }()
	if login != "" {
		rankReadersExec(t, nested, `set local role `+login)
	}
	read(nested)
}

// refused is the error with which login may not run the statement, and nil where it may.
func (l readLogins) refused(t *testing.T, login, statement string) (err error) {
	t.Helper()
	l.as(t, login, func(tx pgx.Tx) { _, err = tx.Exec(t.Context(), statement) })
	if err != nil && !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
		t.Fatalf("%s as %q: %v", statement, login, err)
	}
	return err
}

// freshPlan makes PostgreSQL plan a statement again each time. A plan from a state before this one can show less than the
// rules do (TestAPlanFromBeforeTheRulesShowsNoHiddenRow).
const freshPlan = pgx.QueryExecModeSimpleProtocol

// rows are the words of the rows that login reads in each of the tables.
func (l readLogins) rows(t *testing.T, login string, tables []string) map[string][]string {
	t.Helper()
	reads := make([]string, len(tables))
	for i, table := range tables {
		reads[i] = `select ` + QuoteLiteral(table) + `, coalesce(read_login_row, '') from public.` + table
	}
	held := map[string][]string{}
	l.as(t, login, func(tx pgx.Tx) {
		rows, err := tx.Query(t.Context(), strings.Join(reads, " union all ")+` order by 1, 2`, freshPlan)
		if err != nil {
			t.Fatalf("read %d tables as %q: %v", len(tables), login, err)
		}
		var table, word string
		if _, err := pgx.ForEachRow(rows, []any{&table, &word}, func() error { held[table] = append(held[table], word); return nil }); err != nil {
			t.Fatalf("read %d tables as %q: %v", len(tables), login, err)
		}
	})
	return held
}

const tablesWithTheReadLoginsRule = `select c.relname::text from pg_class c join pg_policy rule on rule.polrelid = c.oid
	where c.relnamespace = 'public'::regnamespace and rule.polname = '` + readLoginPolicyName + `'`

// readLoginState is a state of the database, entered from the one before it.
type readLoginState struct {
	name, enter string
	// rules and closed are what the two functions say. hidden says whether readLoginPrivate is a private project.
	rules, closed, hidden bool
}

var readLoginStates = []readLoginState{
	{name: "nothing is private, the switch is off and nobody is limited"},
	{name: "the switch is on", enter: `update row_security_switch set turned_on_at = now()`, rules: true},
	{name: "the switch is off again", enter: `update row_security_switch set turned_on_at = null`},
	{name: "a person is limited", enter: `insert into people (email, member_kind) values ('limited@example.com', 'restricted')`, rules: true},
	{name: "nobody is limited again", enter: `delete from people where email = 'limited@example.com'`},
	{name: "a project is being made private", enter: `update project_privacy_preparations set state = 'preparing' where project_key = '` + readLoginPrivate + `'`, rules: true, closed: true},
	{name: "the project is private", enter: `update projects set visibility = 'private' where key = '` + readLoginPrivate + `'`, rules: true, closed: true, hidden: true},
}

func (s readLoginState) refuses(table string) bool {
	switch readLoginTables[rootOf(table)] {
	case readRulesOn:
		return s.rules
	case readClosedOn:
		return s.closed
	}
	return false
}

// rootOf is the table that the rules of a partition are taken from, and the table itself for any other.
func rootOf(table string) string { return cmp.Or(RowSecurityClasses[table].PartitionOf, table) }

func (s readLoginState) shows(table, word string) bool {
	if !s.rules || readLoginTables[rootOf(table)] != "" {
		return !s.refuses(table)
	}
	return word == "public" || !s.hidden && (word == "private" || word == "target")
}

// TestTheReadLoginsRowsInEachState writes rows into every table that has a rule (readLoginSeedSQL) and reads them in each
// state, one after the other: as the read login, as a login that dumps the database, and by the name of each partition.
func TestTheReadLoginsRowsInEachState(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, bareTablesSQL)
	logins := openReadLogins(t, database)
	rankReadersExec(t, logins.tx, RowSecurityClasses.readLoginSeedSQL())
	tables := readNames(t, logins.tx, tablesWithTheReadLoginsRule)
	owned := logins.rows(t, "", tables)
	for _, table := range tables {
		if len(owned[table]) == 0 {
			t.Errorf("%s holds no row, so this test shows nothing of it", table)
		}
	}
	for _, state := range readLoginStates {
		if state.enter != "" {
			rankReadersExec(t, logins.tx, state.enter)
		}
		var rules, closed bool
		logins.as(t, logins.reader, func(tx pgx.Tx) {
			if err := tx.QueryRow(t.Context(), `select public.dispatch_read_rules_on(), public.dispatch_read_closed_on()`).Scan(&rules, &closed); err != nil {
				t.Fatal(err)
			}
		})
		if rules != state.rules || closed != state.closed {
			t.Errorf("%s: the functions say %t and %t, want %t and %t", state.name, rules, closed, state.rules, state.closed)
		}
		var open []string
		for _, table := range tables {
			if !state.refuses(table) {
				open = append(open, table)
			} else if err := logins.refused(t, logins.reader, `select count(*) from public.`+table); err == nil || !strings.Contains(err.Error(), "may not read "+rootOf(table)+" now") {
				t.Errorf("%s: the read login counts the rows of %s (%v), want it refused by the table's name", state.name, table, err)
			}
		}
		for table, words := range logins.rows(t, logins.reader, open) {
			want := slices.DeleteFunc(slices.Clone(owned[table]), func(word string) bool { return !state.shows(table, word) })
			if !slices.Equal(words, want) {
				t.Errorf("%s: the read login reads the rows %q of %s, want %q of %q", state.name, words, table, want, owned[table])
			}
		}
		for _, dump := range []string{logins.dump, logins.oldDump} {
			if held := logins.rows(t, dump, tables); !maps.EqualFunc(held, owned, slices.Equal) {
				t.Errorf("%s: %s does not read every row of every table", state.name, dump)
			}
		}
	}
	rankReadersExec(t, logins.tx, withoutTheReadLoginsRules)
	if held := logins.rows(t, logins.reader, tables); !maps.EqualFunc(held, owned, slices.Equal) {
		t.Error("control: without its policies the read login does not read every row, so something else than they hid them")
	}
}

// TestEachViewAnswersTheReadLoginAsTodayOrRefusesIt: a view that joined a table whose rows are hidden would answer
// wrongly without a word.
func TestEachViewAnswersTheReadLoginAsTodayOrRefusesIt(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, bareTablesSQL)
	logins := openReadLogins(t, database)
	for _, key := range []string{readLoginPublic, readLoginPrivate} {
		rankReadersExec(t, logins.tx, readLoginInsertSQL("projects", "view", map[string]string{"key": QuoteLiteral(key), "visibility": "'public'"})+
			readLoginInsertSQL("project_privacy_preparations", "view", map[string]string{"project_key": QuoteLiteral(key)}))
	}
	rankReadersExec(t, logins.tx, readLoginViewRowsSQL)
	views := readNames(t, logins.tx, `select relname::text from pg_class where relnamespace = 'public'::regnamespace and relkind = 'v'`)
	answer := func(login, view string) (lines []string, err error) {
		t.Helper()
		columns := readNames(t, logins.tx, `select quote_ident(a.attname) from pg_attribute a where a.attrelid = 'public.`+view+`'::regclass and a.attnum > 0
			and has_column_privilege('`+logins.reader+`', a.attrelid, a.attnum, 'select')`)
		logins.as(t, login, func(tx pgx.Tx) {
			err = tx.QueryRow(t.Context(), `select coalesce(array_agg(line order by line), '{}') from (select row(`+strings.Join(columns, ", ")+`)::text as line from public.`+view+`) shown`, freshPlan).Scan(&lines)
		})
		if err != nil && !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			t.Fatalf("read %s as %q: %v", view, login, err)
		}
		return lines, err
	}
	today := map[string][]string{}
	for _, view := range views {
		lines, err := answer("", view)
		if err != nil || len(lines) == 0 {
			t.Errorf("%s shows its owner %d rows (%v), so this test shows nothing of it", view, len(lines), err)
		}
		today[view] = lines
	}
	wrong := func(state readLoginState) (views, refused []string) {
		t.Helper()
		for _, view := range slices.Sorted(maps.Keys(today)) {
			lines, err := answer(logins.reader, view)
			want := slices.DeleteFunc(slices.Clone(today[view]), func(line string) bool { return state.hidden && strings.Contains(line, readLoginPrivate) })
			switch {
			case err != nil:
				refused = append(refused, view)
			case !slices.Equal(lines, want):
				views = append(views, view)
			}
		}
		return views, refused
	}
	readable := []string{"ci_receipt_uncovered", "ci_repair_needs", "merge_window_current_file_lists", "pull_request_serving_window_checks"}
	for _, state := range readLoginStates {
		if state.enter != "" {
			rankReadersExec(t, logins.tx, state.enter)
		}
		views, refused := wrong(state)
		if len(views) != 0 {
			t.Errorf("%s: %q answer the read login otherwise than today, and do not refuse it", state.name, views)
		}
		if !state.rules && len(refused) != 0 {
			t.Errorf("%s: %q refuse the read login", state.name, refused)
		}
		for _, view := range readable {
			if slices.Contains(refused, view) != state.closed {
				t.Errorf("%s: %s refuses the read login: %t, want %t, as each table that it reads", state.name, view, !state.closed, state.closed)
			}
		}
	}
	rankReadersExec(t, logins.tx, `update projects set visibility = 'public'; update project_privacy_preparations set state = 'cancelled';
		update row_security_switch set turned_on_at = now(); alter policy `+readLoginPolicyName+` on public.merge_window_base_moves_owed using (false)`)
	if views, _ := wrong(readLoginStates[1]); !slices.Equal(views, []string{"merge_window_current_file_lists"}) {
		t.Errorf("control: with one table that is silently empty the test names %q, want the view that reads it", views)
	}
}

// TestTheReadLoginReadsNoRowThatNamesSomethingHidden writes public rows that name an issue, a project or an agent, and
// reads them while one of the two projects is private.
func TestTheReadLoginReadsNoRowThatNamesSomethingHidden(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, bareTablesSQL)
	logins := openReadLogins(t, database)
	rankReadersExec(t, logins.tx, readLoginInsertSQL("projects", "", map[string]string{"key": "'" + readLoginPublic + "'", "visibility": "'public'"})+
		readLoginInsertSQL("projects", "", map[string]string{"key": "'" + readLoginPrivate + "'", "visibility": "'private'"})+
		readLoginInsertSQL("agent_sessions", "", map[string]string{"id": "'public-agent'", "project_key": "'" + readLoginPublic + "'"})+
		readLoginInsertSQL("agent_sessions", "", map[string]string{"id": "'private-agent'", "project_key": "'" + readLoginPrivate + "'"})+
		readLoginInsertSQL("agent_sessions", "", map[string]string{"id": "'projectless-agent'", "project_key": "null", "owner": "'session:projectless-agent'"}))
	want, written := map[string][]string{}, map[string][]string{}
	write := func(table, what string, shown bool, held map[string]string) {
		t.Helper()
		values := maps.Clone(RowSecurityClasses.readLoginRowsOf(table)["public"])
		maps.Copy(values, held)
		rankReadersExec(t, logins.tx, readLoginInsertSQL(table, what, values))
		written[table] = append(written[table], what)
		if shown {
			want[table] = append(want[table], what)
		}
	}
	for table, columns := range readLoginIssues {
		for _, column := range columns {
			write(table, column+" of a private issue", false, map[string]string{column: "'" + readLoginPrivate + "-7'"})
			write(table, column+" of a public issue", true, map[string]string{column: "'" + readLoginPublic + "-7'"})
		}
	}
	for table, columns := range readLoginProjects {
		for _, column := range columns {
			value := func(key string) string {
				if strings.HasSuffix(column, "s") {
					return "array['" + key + "']"
				}
				return "'" + key + "'"
			}
			write(table, column+" of a private project", false, map[string]string{column: value(readLoginPrivate)})
			write(table, column+" of a public project", true, map[string]string{column: value(readLoginPublic)})
		}
	}
	agents := map[string]bool{"public-agent": true, "legion-daemon:" + readLoginPublic: true, "private-agent": false, "projectless-agent": false, "unknown-agent": false, "legion-daemon:" + readLoginPrivate: false}
	for agent, shown := range agents {
		for table, column := range readLoginAgents {
			write(table, "the agent "+agent, shown, map[string]string{column: "'" + agent + "'"})
		}
		for table, column := range readLoginAddresses {
			write(table, "a document of "+agent, shown, map[string]string{column: "'agent/" + agent + "/notes#b-1'"})
		}
		write("write_suggestions", "the agent "+agent, shown, map[string]string{"suggested_kind": "'session'", "suggested_id": "'" + agent + "'"})
		write("write_suggestions", "the page of "+agent, shown, map[string]string{"suggested_kind": "'page'", "suggested_id": "'session/" + agent + "'"})
	}
	for node, shown := range map[[2]string]bool{
		{"role", "legion-vellum-vellum-7-tester"}: false, {"role", "legion-public-public-7-tester"}: true, {"page", "role/legion-vellum-controller"}: false,
		{"lens", "l-1"}: false, {"risk", "r-1"}: false, {"block", "lens/l-1#b"}: false, {"issue", "I-1"}: true,
	} {
		write("write_suggestions", node[0]+" "+node[1], shown, map[string]string{"suggested_kind": "'" + node[0] + "'", "suggested_id": "'" + node[1] + "'"})
	}
	const server = `'{"kind":"system","id":"parent-status-rule"}'`
	posts := 0
	for _, post := range []struct {
		what, author, body string
		shown              bool
	}{
		{"Dispatch names a private issue", server, "Moved in the write that reopened " + readLoginPrivate + "-7 below it.", false},
		{"Dispatch names a public issue", server, "Moved in the write that reopened " + readLoginPublic + "-7 below it.", true},
		{"Dispatch names the role of a private issue", server, "Dispatch did not deliver an event to role `legion-vellum-vellum-7-tester`.", false},
		{"Dispatch names a document of a private project", server, "On the document dispatch://" + readLoginPrivate + "/artifact/notes.", false},
		{"Dispatch names a document of a hidden agent", server, "On the document dispatch://agent/private-agent/artifact/notes.", false},
		{"Dispatch names a document of a public agent", server, "On the document dispatch://agent/public-agent/artifact/notes.", true},
		{"the merge bot names a private issue", `'{"kind":"system","id":"merge-bot"}'`, "Left the staging with " + readLoginPrivate + "-7.", true},
		{"a person names a private issue", `'{"kind":"user","id":"carol"}'`, "See " + readLoginPrivate + "-7.", true},
	} {
		for _, kind := range []string{"comment", "message"} {
			posts++
			id := fmt.Sprintf("'00000000-0000-4000-8000-%012d'", posts)
			write(kind+"s", post.what, post.shown, map[string]string{"id": id, "author": post.author, "body": QuoteLiteral(post.body)})
			for table, names := range readLoginPostWords {
				for _, named := range names {
					switch {
					case named[0] != "":
						write(table, kind+": "+post.what, post.shown, map[string]string{named[0]: "'" + kind + "_block'", named[1]: "'" + kind + "/' || " + id + " || '#b-1'"})
					case named[1] == kind+"_id":
						write(table, kind+": "+post.what, post.shown, map[string]string{named[1]: id})
					}
				}
			}
		}
	}
	tables := slices.Sorted(maps.Keys(written))
	compare := func(what string, want map[string][]string) {
		t.Helper()
		held := logins.rows(t, logins.reader, tables)
		for _, table := range tables {
			got := slices.DeleteFunc(held[table], func(word string) bool { return word == "" })
			slices.Sort(got)
			if slices.Sort(want[table]); !slices.Equal(got, want[table]) {
				t.Errorf("%sthe read login reads %q of %s, want %q", what, got, table, want[table])
			}
		}
	}
	compare("", want)
	rankReadersExec(t, logins.tx, withoutTheReadLoginsRules)
	compare("control: without its policies ", written)
}

// TestTheReadLoginReadsTheDeploysOfAPublicProjectAlone writes the events as the server does, whose trigger gives them
// their keys.
func TestTheReadLoginReadsTheDeploysOfAPublicProjectAlone(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	changeRow(t, database, `insert into issues (key, project_key, number, title, rank, created_by) values
		('SEEDA-7', 'SEEDA', 7, 'public', '00000000000000000007', '{"kind":"user","id":"carol"}'), ('SEEDB-7', 'SEEDB', 7, 'private', '00000000000000000008', '{"kind":"user","id":"carol"}')`)
	changeRow(t, database, `insert into events (issue_key, project_key, seq, type, actor, payload, notify)
		select issue, project, 900 + row_number() over (), type, '{"kind":"user","id":"carol"}', '{}', false
		from unnest(array['deploy.written', 'deploy.recorded']) type cross join (values ('SEEDA-7', null), ('SEEDB-7', null), (null, 'SEEDA'), (null, 'SEEDB')) stands(issue, project)`)
	logins := openReadLogins(t, database)
	read := func(login string) (names []string) {
		logins.as(t, login, func(tx pgx.Tx) {
			if err := tx.QueryRow(t.Context(), `select array_agg(type || ' ' || coalesce(issue_key, project_key) order by type, issue_key, project_key) from events where type like 'deploy.%'`, freshPlan).Scan(&names); err != nil {
				t.Fatal(err)
			}
		})
		return names
	}
	all := read("")
	if got := read(logins.reader); len(all) != 8 || !slices.Equal(got, all) {
		t.Errorf("while nothing is private the read login reads %q, want the 8 of %q", got, all)
	}
	rankReadersExec(t, logins.tx, `update projects set visibility = 'private', owner = 'carol' where key = 'SEEDB'`)
	if got, want := read(logins.reader), []string{"deploy.recorded SEEDA-7", "deploy.recorded SEEDA", "deploy.written SEEDA-7", "deploy.written SEEDA"}; !slices.Equal(got, want) {
		t.Errorf("with SEEDB private the read login reads %q, want %q", got, want)
	}
}

// TestAPlanFromBeforeTheRulesShowsNoHiddenRow runs plans of each kind that PostgreSQL made while the rules were off, after
// a project turned private: none shows a row that is hidden now. A cursor keeps the rows of the moment that opened it.
func TestAPlanFromBeforeTheRulesShowsNoHiddenRow(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, bareTablesSQL)
	logins := openReadLogins(t, database)
	rankReadersExec(t, logins.tx, RowSecurityClasses.readLoginSeedSQL()+`
		create function public.read_login_counts() returns text language plpgsql as $$ begin return (select string_agg(read_login_row, ' ' order by read_login_row) from public.issues); end $$;
		set local plan_cache_mode = force_generic_plan`)
	tx := logins.tx
	as := func(login string) { t.Helper(); rankReadersExec(t, tx, `set local role `+login) }
	words := func(what, statement string) string {
		t.Helper()
		var answer string
		err := pgx.BeginFunc(t.Context(), tx, func(tx pgx.Tx) error {
			return tx.QueryRow(t.Context(), statement, freshPlan).Scan(&answer)
		})
		if ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			return "refused"
		}
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		return answer
	}
	const shown = `select coalesce(string_agg(read_login_row, ' ' order by read_login_row), '') from `
	plans := []struct {
		what, prepare, execute string
		before, after          string
	}{
		{"a prepared statement", `prepare judged as ` + shown + `public.issues`, `execute judged`, "private public unfilled", "public"},
		{"one with a parameter", `prepare judged_by(text) as ` + shown + `public.issues where coalesce(title, $1) = $1`, `execute judged_by('x')`, "private public unfilled", "public"},
		{"a function in PL/pgSQL", ``, `select coalesce(public.read_login_counts(), '')`, "private public unfilled", "public"},
		{"a view", `prepare through_a_view as select coalesce(string_agg(coalesce(project_key, ''), ' ' order by project_key), '') from public.answer_agreements_probe`, `execute through_a_view`, "PUBLIC VELLUM ", "PUBLIC"},
		{"a partition by its own name", `prepare of_a_partition as ` + shown + `public.text_trees_legacy`, `execute of_a_partition`, "any", "refused"},
		{"a closed table", `prepare closed as ` + shown + `public.ci_check_runs`, `execute closed`, "any", "refused"},
	}
	rankReadersExec(t, tx, `create view public.answer_agreements_probe with (security_invoker = true) as select project_key from public.issues; grant select on public.answer_agreements_probe to dispatch_reader`)
	as(logins.reader)
	for _, plan := range plans {
		if plan.prepare != "" {
			rankReadersExec(t, tx, plan.prepare)
		}
		for range 2 {
			if got := words(plan.what, plan.execute); got != plan.before {
				t.Errorf("while the rules are off %s shows %q, want %q", plan.what, got, plan.before)
			}
		}
	}
	rankReadersExec(t, tx, `set local min_parallel_table_scan_size = 0; set local parallel_setup_cost = 0; set local parallel_tuple_cost = 0; set local enable_indexscan = off; set local enable_indexonlyscan = off; set local enable_bitmapscan = off;
		prepare parallel as select count(*)::text from public.issues; declare earlier cursor for select read_login_row from public.issues order by 1`)
	if plan := explained(t, tx, `execute parallel`); !strings.Contains(plan, "Gather") {
		t.Errorf("the plan is not parallel, so this test shows nothing of one:\n%s", plan)
	}
	if got := words("a parallel plan", `execute parallel`); got != "3" {
		t.Errorf("while the rules are off a parallel plan counts %s rows, want 3", got)
	}
	rankReadersExec(t, tx, `reset role; update projects set visibility = 'private' where key = '`+readLoginPrivate+`'`)
	as(logins.reader)
	for _, plan := range plans {
		if got := words(plan.what, plan.execute); got != "" && got != plan.after {
			t.Errorf("%s from before the rules shows %q once they are on, want nothing or %q", plan.what, got, plan.after)
		}
	}
	if got := words("a parallel plan", `execute parallel`); got != "0" && got != "1" {
		t.Errorf("a parallel plan from before the rules counts %s rows once they are on, want none or the public one", got)
	}
	if got := readNames(t, tx, `fetch all from earlier`); !slices.Equal(got, []string{"private", "public", "unfilled"}) {
		t.Errorf("a cursor from before the rules shows %q, want the rows of the moment that opened it", got)
	}

	rankReadersExec(t, tx, `reset role; alter function public.dispatch_read_rules_planned() cost 100`)
	as(logins.reader)
	for _, plan := range plans {
		if got := words(plan.what, plan.execute); got != plan.after {
			t.Errorf("after the sentence that makes sessions plan anew %s shows %q, want %q", plan.what, got, plan.after)
		}
	}
	rankReadersExec(t, tx, `reset role; update projects set visibility = 'public'`)
	as(logins.reader)
	for _, plan := range plans {
		if got := words(plan.what, plan.execute); got != plan.before {
			t.Errorf("%s from while the rules were on shows %q once they are off, want %q", plan.what, got, plan.before)
		}
	}
}

func explained(t *testing.T, tx pgx.Tx, statement string) string {
	t.Helper()
	rows, err := tx.Query(t.Context(), `explain (costs off) `+statement, freshPlan)
	if err != nil {
		t.Fatalf("explain %s: %v", statement, err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("explain %s: %v", statement, err)
	}
	return strings.Join(lines, "\n")
}

// TestTheReadLoginsRulesCostAStatementNothingWhileTheyAreOff: a count of a table still reads an index alone, and each
// function is asked once for a statement and not once for a row.
func TestTheReadLoginsRulesCostAStatementNothingWhileTheyAreOff(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	changeRow(t, database, `insert into events (issue_key, seq, type, actor, payload, notify) select 'KEYCASE-1', 100 + n, 'issue.updated', '{"kind":"user","id":"carol"}', '{}', false from generate_series(1, 200) n`)
	logins := openReadLogins(t, database)
	rankReadersExec(t, logins.tx, `set local enable_seqscan = off; set local enable_bitmapscan = off; set local max_parallel_workers_per_gather = 0;
		create sequence asked; grant usage on sequence asked to public;
		create or replace function public.dispatch_read_rules_on() returns boolean language plpgsql stable parallel safe security definer as $$
		begin perform nextval('asked'); return exists (select from public.projects where visibility <> 'public'); end $$`)
	plan := func(table string) (plan string) {
		logins.as(t, logins.reader, func(tx pgx.Tx) { plan = explained(t, tx, `select count(*) from public.`+table) })
		return plan
	}
	for _, table := range []string{"events", "embeddings", "document_blocks", "graph_tuples"} {
		if got := plan(table); !strings.Contains(got, "Index Only Scan") {
			t.Errorf("while the rules are off a count of %s does not read an index alone:\n%s", table, got)
		}
	}
	asked := func() (times int) {
		logins.as(t, logins.reader, func(tx pgx.Tx) {
			var counted int
			if err := tx.QueryRow(t.Context(), `select count(*) from public.events`, freshPlan).Scan(&counted); err != nil || counted < 200 {
				t.Fatalf("the read login counts %d events (%v), want 200 at least", counted, err)
			}
		})
		if err := logins.tx.QueryRow(t.Context(), `select nextval('asked')`).Scan(&times); err != nil {
			t.Fatal(err)
		}
		return times
	}
	first := asked()
	if times := asked() - first - 1; times > 3 {
		t.Errorf("a count of 200 events asks %d times whether the rules are on, want once in the plan and once in the statement", times)
	}
	rankReadersExec(t, logins.tx, `update projects set visibility = 'private', owner = 'carol' where key = 'SEEDB'`)
	if got := plan("events"); strings.Contains(got, "Index Only Scan") {
		t.Errorf("control: while the rules are on a count of events reads an index alone, and so no key of a row:\n%s", got)
	}
}

// TestATableThatShowsEveryRowIsPlannedForARequestAsForItsOwner: PostgreSQL drops a condition that is always true before it
// plans, so the row security that such a table has for the read login alone costs a request no index.
func TestATableThatShowsEveryRowIsPlannedForARequestAsForItsOwner(t *testing.T) {
	t.Parallel()
	tx := readLoginTx(t, openTestStore(t))
	rankReadersExec(t, tx, `set local enable_seqscan = off; set local enable_bitmapscan = off`)
	rows, err := tx.Query(t.Context(), `select c.relname::text, array_agg(quote_ident(a.attname) order by key.place)
		from pg_policy rule join pg_class c on c.oid = rule.polrelid join pg_index i on i.indrelid = c.oid and i.indisprimary
			cross join unnest(i.indkey) with ordinality key(number, place) join pg_attribute a on a.attrelid = c.oid and a.attnum = key.number
		where rule.polname = $1 and not c.relispartition and has_table_privilege($2, c.oid, 'select') group by 1 order by 1`, EveryRowPolicy, RequestRole)
	if err != nil {
		t.Fatal(err)
	}
	reads := map[string]string{}
	var table string
	var key []string
	if _, err := pgx.ForEachRow(rows, []any{&table, &key}, func() error {
		for i, column := range key {
			key[i] = column + " = (select " + column + " from public." + table + " limit 1)"
		}
		reads[table] = "select * from public." + table + " where " + strings.Join(key, " and ")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(reads) < 50 {
		t.Fatalf("a request may read %d tables that show every row, so this test shows little", len(reads))
	}
	others := func() (names []string) {
		t.Helper()
		for _, table := range slices.Sorted(maps.Keys(reads)) {
			owner := explained(t, tx, reads[table])
			rankReadersExec(t, tx, `set local role `+RequestRole)
			request := explained(t, tx, reads[table])
			rankReadersExec(t, tx, `reset role`)
			if request != owner {
				names = append(names, table)
			}
		}
		return names
	}
	if names := others(); len(names) != 0 {
		t.Errorf("PostgreSQL plans a request on %q otherwise than for the owner of the table", names)
	}
	rankReadersExec(t, tx, `alter policy `+EveryRowPolicy+` on search_items_queue using (not public.dispatch_request_role())`)
	if names := others(); !slices.Equal(names, []string{"search_items_queue"}) {
		t.Errorf("control: with a condition on search_items_queue that is not always true the test names %q, want it", names)
	}
}

// TestAFaultCountsAsRulesThatAreOn: the login cannot tell a database that answers no from one that cannot say.
func TestAFaultCountsAsRulesThatAreOn(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	logins := openReadLogins(t, database)
	for _, fault := range []struct {
		name, make    string
		rules, closed bool
	}{
		{"no fault", ``, false, false},
		{"the question about projects fails", `create or replace function public.dispatch_privacy_active() returns boolean language plpgsql stable as $$ begin raise exception 'planted'; end $$`, true, true},
		{"the question about projects has no answer", `create or replace function public.dispatch_privacy_active() returns boolean language sql stable as $$ select null::boolean $$`, true, true},
		{"the switch has no row", `alter table row_security_switch disable trigger user; delete from row_security_switch`, true, false},
		{"the switch is gone", `alter table row_security_switch rename to row_security_switch_planted`, true, false},
		{"a person of an unknown kind", `alter table people drop constraint if exists people_member_kind_check; insert into people (email, member_kind) values ('planted@example.com', 'planted')`, true, false},
	} {
		logins.as(t, "", func(tx pgx.Tx) {
			if fault.make != "" {
				rankReadersExec(t, tx, fault.make)
			}
			rankReadersExec(t, tx, `set local role `+logins.reader)
			var rules, closed bool
			if err := tx.QueryRow(t.Context(), `select public.dispatch_read_rules_on(), public.dispatch_read_closed_on()`).Scan(&rules, &closed); err != nil || rules != fault.rules || closed != fault.closed {
				t.Errorf("%s: the functions say %t and %t (%v), want %t and %t", fault.name, rules, closed, err, fault.rules, fault.closed)
			}
		})
	}
}

// TestOnlyALoginThatTheRulesReachMayAskWhetherTheyAreOn reads the rights that the migration gives, with each role there
// and without it.
func TestOnlyALoginThatTheRulesReachMayAskWhetherTheyAreOn(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	logins := openReadLogins(t, database)
	for _, function := range []string{readRulesOn, readClosedOn} {
		if got := readNames(t, logins.tx, `select login from unnest(array['dispatch_app', 'dispatch_open', 'dispatch_row_limited', 'public', 'dispatch_reader', 'dispatch_dump_reader']) login
			where has_function_privilege(login, 'public.`+function+`()', 'execute')`); !slices.Equal(got, []string{"dispatch_dump_reader", "dispatch_reader"}) {
			t.Errorf("%q may run %s, want the read login and the dump alone", got, function)
		}
		if got := readNames(t, logins.tx, `select pg_get_function_identity_arguments(oid) || prosecdef || (proconfig @> array['search_path=pg_catalog, public, pg_temp']) || (proowner = (select relowner from pg_class where oid = 'public.projects'::regclass))
			from pg_proc where proname = '`+function+`'`); !slices.Equal(got, []string{"truetruetrue"}) {
			t.Errorf("%s is %q, want it without an argument, run as the owner of the tables, and with its search path", function, got)
		}
	}
	var made []string
	for _, function := range regexp.MustCompile(`create function public\.(\w+)\(`).FindAllStringSubmatch(readLoginFile(t, "functions"), -1) {
		made = append(made, QuoteLiteral(function[1]))
	}
	if owners := readNames(t, logins.tx, `select proname::text from pg_proc where pronamespace = 'public'::regnamespace and prosecdef and proname in (`+strings.Join(made, ", ")+`)`); !slices.Equal(owners, []string{readClosedOn, readRulesOn}) {
		t.Errorf("%q run with the rights of the owner, want the two that answer yes or no", owners)
	}
	_, grants, _ := strings.Cut(readLoginFile(t, "functions"), "\ndo $$")
	grants, _, _ = strings.Cut(grants, "$$;")
	for _, role := range []string{"dispatch_reader", "dispatch_dump_reader"} {
		grants = strings.ReplaceAll(grants, "'"+role+"'", "'no_"+role+"'")
	}
	rankReadersExec(t, logins.tx, `do $$`+grants+`$$`)
}

// readLoginFaults names each table whose rule for the read login is another than its class gives it, with the statements
// that give it the right one.
func readLoginFaults(t *testing.T, tx pgx.Tx) []string {
	t.Helper()
	type held struct {
		Name             string
		Rule             *string
		EveryRow, Judged bool
	}
	rows, err := tx.Query(t.Context(), `select c.relname::text,
			(select concat_ws(' ', rule.polpermissive, rule.polcmd, array(select role::regrole::text from unnest(rule.polroles) role order by 1), pg_get_expr(rule.polqual, rule.polrelid)) from pg_policy rule where rule.polrelid = c.oid and rule.polname = $1),
			exists (select from pg_policy rule where rule.polrelid = c.oid and rule.polname = $2),
			exists (select from pg_policy rule where rule.polrelid = c.oid and 'dispatch_app'::regrole = any(rule.polroles))
		from pg_class c where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p') order by 1`, readLoginPolicyName, EveryRowPolicy)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowToStructByPos[held])
	if err != nil {
		t.Fatal(err)
	}
	var faults []string
	for _, table := range tables {
		if _, classed := RowSecurityClasses[table.Name]; !classed {
			continue
		}
		policy, ruled, err := RowSecurityClasses.readLoginPolicy(table.Name)
		if err != nil {
			faults = append(faults, err.Error())
			continue
		}
		if table.EveryRow && table.Judged {
			faults = append(faults, fmt.Sprintf("%s has a policy for requests and shows them every row by %s: drop that one in the migration that gives it the other", table.Name, EveryRowPolicy))
		}
		relation := pgx.Identifier{"public", table.Name}.Sanitize()
		if !ruled {
			if table.Rule != nil {
				faults = append(faults, fmt.Sprintf("%s has a rule for the read login, and its class says that it holds nothing of a project, a person or an agent", table.Name))
			}
			continue
		}
		var want string
		if err := pgx.BeginFunc(t.Context(), tx, func(tx pgx.Tx) error {
			probe := policy
			probe.Name = "read_login_probe"
			if _, err := tx.Exec(t.Context(), probe.createSQL(relation)); err != nil {
				return err
			}
			if err := tx.QueryRow(t.Context(), `select concat_ws(' ', polpermissive, polcmd, array(select role::regrole::text from unnest(polroles) role order by 1), pg_get_expr(polqual, polrelid)) from pg_policy where polrelid = $1::regclass and polname = 'read_login_probe'`, relation).Scan(&want); err != nil {
				return err
			}
			_, err := tx.Exec(t.Context(), `drop policy read_login_probe on `+relation)
			return err
		}); err != nil {
			t.Fatalf("render the rule of %s: %v", table.Name, err)
		}
		if table.Rule == nil || *table.Rule != want {
			statements := "drop policy if exists " + readLoginPolicyName + " on " + relation + ";\n" + policy.createSQL(relation)
			if !table.EveryRow && !table.Judged {
				statements = "alter table only " + relation + " enable row level security;\ncreate policy " + EveryRowPolicy + " on " + relation + " using (true);\n" + statements
			}
			faults = append(faults, table.Name+" has not the rule for the read-only database login that its class gives it. "+
				"Paste these statements into your migration that makes or changes the table (README.md, \"A new table and the read login\"):\n"+statements)
		}
	}
	return faults
}

// TestEachTableHasTheReadLoginsRuleOfItsClass names a table without its rule, and prints the statements for its migration.
func TestEachTableHasTheReadLoginsRuleOfItsClass(t *testing.T) {
	t.Parallel()
	tx := readLoginTx(t, openTestStore(t))
	for _, fault := range readLoginFaults(t, tx) {
		t.Error(fault)
	}
	for _, control := range []struct{ change, table string }{
		{`drop policy ` + readLoginPolicyName + ` on public.issues`, "issues"},
		{`alter policy ` + readLoginPolicyName + ` on public.issues using (true)`, "issues"},
		{`drop policy ` + readLoginPolicyName + ` on public.refs; drop policy ` + EveryRowPolicy + ` on public.refs; alter table public.refs disable row level security`, "refs"},
		{`create policy ` + EveryRowPolicy + ` on public.issues using (true)`, "issues"},
	} {
		rankReadersExec(t, tx, `savepoint control; `+control.change)
		if faults := readLoginFaults(t, tx); len(faults) != 1 || !strings.HasPrefix(faults[0], control.table+" has ") {
			t.Errorf("control: after %s the test names %q, want %s alone", control.change, faults, control.table)
		}
		rankReadersExec(t, tx, `rollback to savepoint control`)
	}
}

// TestTheReadLoginsRuleBeginsAsProgramsExpectIt: a program outside this repository that has to see every row stops at a
// restrictive policy whose text it does not know. It compares what pg_policies prints with these two texts.
func TestTheReadLoginsRuleBeginsAsProgramsExpectIt(t *testing.T) {
	t.Parallel()
	tx := readLoginTx(t, openTestStore(t))
	rankReadersExec(t, tx, `set local search_path = public`)
	const judged = "(( SELECT dispatch_reads_every_row() AS dispatch_reads_every_row) OR (dispatch_read_rules_planned() AND "
	others := func() (names []string) {
		t.Helper()
		rows, err := tx.Query(t.Context(), `select tablename::text, qual from pg_policies where policyname = $1`, readLoginPolicyName)
		if err != nil {
			t.Fatal(err)
		}
		var table, text string
		if _, err := pgx.ForEachRow(rows, []any{&table, &text}, func() error {
			root := rootOf(table)
			asked := fmt.Sprintf("('%s'::text, %t)", root, readLoginTables[root] == readClosedOn)
			whole := "(dispatch_reads_table_planned" + asked + " AND ( SELECT dispatch_reads_table" + asked + " AS dispatch_reads_table))"
			if readLoginTables[root] == "" && !strings.HasPrefix(text, judged) || readLoginTables[root] != "" && text != whole {
				names = append(names, table)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		slices.Sort(names)
		return names
	}
	if names := others(); len(names) != 0 {
		t.Errorf("the rule of the read login has another text on %q: whoever runs a program that compares it has to change that program first", names)
	}
	rankReadersExec(t, tx, `alter policy `+readLoginPolicyName+` on messages using (not public.dispatch_read_rules_on()); alter policy `+readLoginPolicyName+` on refs using (not public.dispatch_read_rules_on())`)
	if names := others(); !slices.Equal(names, []string{"messages", "refs"}) {
		t.Errorf("control: with another text on messages and refs the test names %q", names)
	}
}

// TestTheListOfTheReadLoginsTablesAgreesWithTheirClasses: a table of content whose keys judge its rows has to leave the
// list. The server's own work stays on it, and so does the command bar, whose questions their askers keep to themselves.
func TestTheListOfTheReadLoginsTablesAgreesWithTheirClasses(t *testing.T) {
	t.Parallel()
	wrong := func(classes RowSecurityList) (names []string) {
		for name, function := range readLoginTables {
			table, found := classes[name]
			switch {
			case !found && !slices.Contains([]string{"pull_request_item_heads", "pull_request_items"}, name), table.View, table.Class == RowSecurityNone,
				function == readRulesOn && table.Class != RowSecurityServer && classes.judgedByKeys(name) && !strings.HasPrefix(name, "going_"):
				names = append(names, name)
			}
		}
		slices.Sort(names)
		return names
	}
	if names := wrong(RowSecurityClasses); len(names) != 0 {
		t.Errorf("readLoginTables names %q: a table that is gone, that holds nothing to hide, or whose own keys judge its rows. Take its line out, and give the table the rule that TestEachTableHasTheReadLoginsRuleOfItsClass prints", names)
	}
	if names := wrong(withKeys("graph_tuples")); !slices.Equal(names, []string{"graph_tuples"}) {
		t.Errorf("control: once graph_tuples has keys and an active class the test names %q, want it", names)
	}
}

func withKeys(names ...string) RowSecurityList {
	classes := maps.Clone(RowSecurityClasses)
	for _, name := range names {
		table := classes[name]
		table.Unkeyed, table.TargetOnly, table.Activated = false, false, true
		classes[name] = table
	}
	return classes
}

// TestTheReadLoginsRuleAsksForEachKeyOfARow: a column with the key of a project or an issue is a stored key of the row, or
// the rule asks for it.
func TestTheReadLoginsRuleAsksForEachKeyOfARow(t *testing.T) {
	t.Parallel()
	key := regexp.MustCompile(`(^|_)(projects?|issues?)(_keys?)?$|(^|_)(parent|root|target|from|to)_key$|(^|_)(branch|commit|only|title|trailer)_keys$`)
	tx := rankReadersTx(t, openTestStore(t))
	unasked := func() (names []string) {
		t.Helper()
		for _, name := range readNames(t, tx, `select c.relname || '.' || a.attname from pg_class c join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
				where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p') and a.atttypid in ('text'::regtype, 'text[]'::regtype, 'varchar'::regtype)`) {
			table, column, _ := strings.Cut(name, ".")
			if readLoginTables[table] != "" || !RowSecurityClasses.judgedByKeys(table) || !key.MatchString(column) || slices.Contains(readLoginIssues[table], column) || slices.Contains(readLoginProjects[table], column) ||
				slices.ContainsFunc(rowSecurityStoredColumns(RowSecurityClasses, table), func(stored RowSecurityColumn) bool { return stored.Name == column }) {
				continue
			}
			names = append(names, name)
		}
		return names
	}
	// It names the projects of the one who wrote, and a hidden writer does not hide what they wrote in a public project.
	known := []string{"delivery_intents.writer_projects"}
	if names := unasked(); !slices.Equal(names, known) {
		t.Errorf("no rule of the read login asks for %q, want %q alone: name the column in readLoginIssues or readLoginProjects", names, known)
	}
	rankReadersExec(t, tx, `alter table public.issues add column planted_issue_key text`)
	if names := unasked(); !slices.Contains(names, "issues.planted_issue_key") {
		t.Errorf("control: with a new column the test names %q, want issues.planted_issue_key among them", names)
	}
}

// TestTheGraphIsJudgedByTheReadLoginOnceItHasKeys renders the rules that the tables of the graph get when they leave
// readLoginTables.
func TestTheGraphIsJudgedByTheReadLoginOnceItHasKeys(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, bareTablesSQL)
	logins := openReadLogins(t, database)
	graph := []string{"graph_nodes", "graph_tuples"}
	classes := withKeys(graph...)
	for _, name := range graph {
		predicate, err := classes.readLoginPredicate(name)
		if err != nil {
			t.Fatal(err)
		}
		rankReadersExec(t, logins.tx, `delete from public.`+name+`; alter policy `+readLoginPolicyName+` on public.`+name+` using ((select public.dispatch_reads_every_row()) or (`+predicate+`))`)
	}
	public := "'" + readLoginPublic + "'"
	rankReadersExec(t, logins.tx, readLoginInsertSQL("projects", "", map[string]string{"key": public, "visibility": "'public'"})+readLoginInsertSQL("projects", "", map[string]string{"key": "'" + readLoginPrivate + "'", "visibility": "'private'"}))
	targets := func(name string) map[string]string {
		return map[string]string{classes[name].KeyColumn(): public, "target_project_keys": "'{}'", "target_owner_required": "false", "target_parties": "'{}'"}
	}
	node := func(word, kind, id, visibility string) {
		values := targets("graph_nodes")
		maps.Copy(values, map[string]string{"kind": QuoteLiteral(kind), "id": QuoteLiteral(id), "visibility": QuoteLiteral(visibility)})
		rankReadersExec(t, logins.tx, readLoginInsertSQL("graph_nodes", word, values))
	}
	tuple := func(word, kind, id, fact string) {
		values := targets("graph_tuples")
		maps.Copy(values, map[string]string{"from_kind": QuoteLiteral(kind), "from_id": QuoteLiteral(id), "kind": QuoteLiteral(fact), "to_kind": "'value'", "to_id": "'{}'"})
		rankReadersExec(t, logins.tx, readLoginInsertSQL("graph_tuples", word, values))
	}
	node("a public risk", "risk", "r-1", "project")
	node("a lens that its author keeps", "lens", "l-1", "author")
	node("a hidden agent", "session", "unknown-agent", "project")
	tuple("a fact of an issue", "issue", "PUBLIC-1", "title")
	tuple("an item that a run of the command bar read", "interaction", "i-1", "frame")
	tuple("a fact of a hidden agent", "session", "unknown-agent", "title")
	held := logins.rows(t, logins.reader, graph)
	if want := map[string][]string{"graph_nodes": {"a public risk"}, "graph_tuples": {"a fact of an issue"}}; !maps.EqualFunc(held, want, slices.Equal) {
		t.Errorf("the read login reads %q of the graph, want %q", held, want)
	}
}

// TestTheReadLoginReadsNoPrivateKeyInTheNamesOfTheDatabase reads the names, the bounds and the constraints of all tables,
// which PostgreSQL shows every login.
func TestTheReadLoginReadsNoPrivateKeyInTheNamesOfTheDatabase(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	ensure := func() {
		t.Helper()
		if err := database.EnsureMeaningVectorPartitions(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	ensure()
	if found := namesHoldingKey(t, database, "SEEDB"); len(found) == 0 {
		t.Error("control: while SEEDB is public no name holds its key, so this test shows nothing")
	}
	changeRow(t, database, `update projects set visibility = 'private', owner = 'carol' where key = 'SEEDB'`)
	ensure()
	if found := namesHoldingKey(t, database, "SEEDB"); len(found) != 0 {
		t.Errorf("the key of the private project stands in %q", found)
	}
	if found := namesHoldingKey(t, database, "SEEDA"); len(found) == 0 {
		t.Error("the key of the public project stands in no name any more")
	}
}
