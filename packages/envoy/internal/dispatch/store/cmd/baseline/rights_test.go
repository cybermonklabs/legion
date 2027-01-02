package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func rightsSet(reader, app string) (crafted, declarations) {
	set := editedFixtureFile().with(crafted{
		"0001_objects.up.sql": "create table t (id integer primary key, c text, note text, secret text);\n" +
			"create function f() returns integer language sql as $$ select 1 $$;\n" +
			"create sequence q;\n" +
			"create materialized view grouped as select id, c from t group by id;\n" +
			"create function counted() returns bigint language sql begin atomic select count(*) from (select id, c from t group by id) as g; end;\n" +
			"revoke execute on function counted() from public;\n" +
			"revoke execute on function f() from public;\n" +
			"create function fired() returns trigger language plpgsql as $$ begin return new; end $$;\n" +
			"revoke execute on function fired() from public;\n",
		"0002_where_the_role_exists.up.sql": "do $$ begin if to_regrole('" + reader + "') is not null then grant select (c) on t to " + reader + "; end if; end $$;\n",
		"0003_role.up.sql": "do $$ begin if to_regrole('" + reader + "') is null then create role " + reader + " nologin; end if; end $$;\n" +
			"revoke all on all tables in schema public from " + reader + ";\n" +
			"revoke all on all sequences in schema public from " + reader + ";\n" +
			"alter default privileges revoke all on tables from " + reader + ";\n" +
			"grant usage on schema public to " + reader + ";\ngrant select (id, c) on t to " + reader + ";\n",
		"0004_setting.up.sql": "do $$ begin execute format('alter role %I in database %I set statement_timeout = %L', current_user, current_database(), '30s'); end $$;\n",
		"0005_blocks.up.sql": "do $$ begin if to_regrole('" + reader + "') is not null then grant select (\"note\", \"secret\") on \"public\".\"t\" to " + reader + "; end if; end $$;\n" +
			"do $closed$ begin\n" +
			"  if has_function_privilege('public', 'f()', 'execute') then raise exception 'f() is open to PUBLIC'; end if;\n" +
			"  revoke select (secret) on t from " + reader + ";\n" +
			"end $closed$;\n",
		"0006_second_role.up.sql": "do $$ begin if to_regrole('" + app + "') is null then create role " + app + " nologin; end if; end $$;\n" +
			"grant select, insert on all tables in schema public to " + app + ";\n" +
			"grant usage on all sequences in schema public to " + app + ";\n" +
			"alter default privileges in schema public grant select, insert on tables to " + app + ";\n" +
			"alter default privileges in schema public grant usage on sequences to " + app + ";\n",
		"0007_rights_of_the_second_role.up.sql": "create table later (id integer primary key);\n" +
			"create function g() returns integer language sql as $$ select 1 $$;\n" +
			"revoke execute on function g() from public;\n" +
			"revoke execute on function g() from " + app + ";\n" +
			"do $judged$ begin\n" +
			"  if exists (select from pg_proc p cross join lateral aclexplode(coalesce(p.proacl, acldefault('f', p.proowner))) held\n" +
			"    where p.pronamespace = 'public'::regnamespace and p.prorettype = 'trigger'::regtype and held.grantee <> p.proowner) then\n" +
			"    raise exception 'a role may execute a trigger function: %', (select string_agg(p.proacl::text, ' ') from pg_proc p\n" +
			"      where p.pronamespace = 'public'::regnamespace and p.prorettype = 'trigger'::regtype);\n" +
			"  end if;\n" +
			"end $judged$;\n" +
			"grant execute on function f() to " + app + ";\n" +
			"grant execute on function counted() to " + app + ";\n" +
			"grant select on grouped to " + reader + ";\n" +
			"revoke select, insert on grouped from " + app + ";\n" +
			"revoke all on later from public, " + app + ";\ngrant select, insert on later to " + app + ";\n" +
			"alter table t enable row level security;\n" +
			"create policy seen on t to " + app + " using (id > 0) with check (id > 0);\n" +
			"create policy others on t to public using (current_user <> '" + app + "');\n",
	})
	return set, declarations{
		guards: []guard{
			{file: "0003_role.up.sql", statements: []string{"do $$", "alter default privileges"}, role: reader},
			{file: "0003_role.up.sql", statements: []string{"revoke all on all tables", "revoke all on all sequences"}},
			{file: "0004_setting.up.sql", statements: []string{"do $$"}},
			{file: "0006_second_role.up.sql", statements: []string{"do $$", "grant select, insert on all tables", "grant usage on all sequences"}, role: app},
			{file: "0006_second_role.up.sql", statements: []string{"alter default privileges in schema public grant select", "alter default privileges in schema public grant usage"}},
			{file: "0007_rights_of_the_second_role.up.sql", statements: []string{"do $judged$"}, afterRights: true},
		},
		dumped: []guard{{file: "0005_blocks.up.sql", statements: []string{"do $closed$"}}},
	}
}

var changedStatement = regexp.MustCompile(`(?m)^[-+][A-Z].*$`)

func requireReported(t *testing.T, reported, ran []string) {
	t.Helper()
	if !slices.Equal(slices.Sorted(slices.Values(reported)), slices.Sorted(slices.Values(ran))) {
		t.Errorf("the proof reports the checks %q and ran %q", reported, ran)
	}
}

func TestTheBaselineCarriesRightsAndRoleSettings(t *testing.T) {
	t.Parallel()
	server := testServer(t)
	ctx := context.Background()
	roles := scratchRoles(t, server, "reader", "app")
	reader, app := roles[0], roles[1]
	set, lists := rightsSet(reader, app)
	const cut = 7
	repo := newScratchRepo(t)
	commit := repo.commit(set)
	repo.setMain(commit)
	text, err := cutBaseline(ctx, &testLog{t: t}, cutInputs{noWait: true, server: server, repo: repo.dir, from: commit, release: commit, cut: cut, version: cutVersion, lists: lists})
	if err != nil {
		t.Fatalf("cut: %v", err)
	}
	if strings.Contains(text, "FOR ROLE") {
		t.Error("the baseline gives default rights for the role of the server it was cut on")
	}
	hidden := repo.commit(set.with(crafted{"0007_rights_of_the_second_role.up.sql": set["0007_rights_of_the_second_role.up.sql"] +
		"do $$ begin execute 'alter default priv' || 'ileges in schema public gr' || 'ant update on tables to " + app + "'; end $$;\n"}))
	repo.setMain(hidden)
	if _, err := cutBaseline(ctx, &testLog{t: t}, cutInputs{noWait: true, server: server, repo: repo.dir, from: hidden, release: hidden, cut: cut, version: cutVersion, lists: lists}); !errors.As(err, new(undecided)) ||
		!strings.Contains(err.Error(), app+"=arw/") || !strings.Contains(err.Error(), app+"=ar/") {
		t.Errorf("a cut whose files give a default right that no declared statement gives answers %v; want a refusal that names both", err)
	}
	name, source := baselineName(cutVersion), set.load(t)
	execOn(t, server, "drop role "+reader+", "+app)
	withoutTheRole := migrated(t, server, set.with(crafted{name: text}))
	withTheRole := migrated(t, server, set.with(crafted{name: text}))
	a1, a2 := migrated(t, server, set), migrated(t, server, set)
	released, err := readVersionRows(ctx, a2.URL(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrateWithTexts(t, a2.URL(), set.with(crafted{name: text})); err != nil {
		t.Fatal(err)
	}
	history := func(t *testing.T, b testdb.Scratch, baseline string) []finding {
		t.Helper()
		o, err := compareHistory(ctx, &testLog{t: t}, a1.URL(), migrated(t, server, set).URL(), b.URL(), b.URL(), nil, source, migration(t, set.with(crafted{name: baseline}).load(t), name), lists)
		if err != nil {
			t.Fatalf("the history half has no answer: %v", err)
		}
		if len(o.findings) == 0 {
			requireReported(t, historyChecks, o.ran)
		}
		return o.findings
	}
	upgrade := func(t *testing.T, fresh testdb.Scratch, baseline string) []finding {
		t.Helper()
		head := set.with(crafted{name: baseline})
		o, err := compareUpgrade(ctx, &testLog{t: t}, a2.URL(), released, nil, fresh.URL(), migrated(t, server, head).URL(), head.load(t))
		if err != nil {
			t.Fatalf("the upgrade half has no answer: %v", err)
		}
		if len(o.findings) == 0 {
			requireReported(t, upgradeChecks, o.ran)
		}
		return o.findings
	}
	for server, b := range map[string]testdb.Scratch{"without the role": withoutTheRole, "with the role": withTheRole} {
		if findings := append(history(t, b, text), upgrade(t, b, text)...); len(findings) > 0 {
			t.Errorf("the proof refuses the baseline on a server %s:%s", server, findingsOf(findings))
		}
	}

	olderRunner := migrated(t, server, set)
	execOn(t, olderRunner.URL(), "drop table index_build_declarations")
	onAllTables := "grant select, insert on all tables in schema public to " + app + ";\n"
	for _, row := range []struct {
		baseline string
		missing  bool
	}{{text, false}, {strings.Replace(text, onAllTables, "", 1), true}} {
		head := set.with(crafted{name: row.baseline})
		var log bytes.Buffer
		b := migrated(t, server, head)
		o, err := compareHistory(ctx, &log, olderRunner.URL(), a1.URL(), b.URL(), b.URL(), nil, source, migration(t, head.load(t), name), lists)
		if err != nil {
			t.Fatalf("the history half has no answer for a source whose runner makes no index_build_declarations: %v", err)
		}
		if named := hasFinding(o.findings, "version rights", "schema_migrations of "+app); named != row.missing || hasFinding(o.findings, "version rights", "index_build_declarations") || !row.missing && len(o.findings) > 0 {
			t.Errorf("against a source whose runner makes no index_build_declarations, a baseline that lacks the grant on all tables (%t) gives the findings:%s", row.missing, findingsOf(o.findings))
		}
		if want := "version rights: A1 has no index_build_declarations, so its rights are not compared"; !strings.Contains(log.String(), want) {
			t.Errorf("the log does not say %q", want)
		}
	}

	for _, row := range []struct {
		given, changed []string
	}{
		{given: []string{"grant select on tables to " + reader, "grant usage on sequences to " + reader}},
		{
			given:   []string{"in schema public grant select on tables to " + reader, "in schema public grant usage on sequences to " + reader},
			changed: []string{"-GRANT SELECT ON TABLE public.later TO " + reader + ";"},
		},
	} {
		planted := func(files crafted) string {
			database := testDatabase(t, server)
			for _, right := range row.given {
				execOn(t, database.URL(), "alter default privileges "+right)
			}
			if err := migrateWithTexts(t, database.URL(), files); err != nil {
				t.Fatal(err)
			}
			return database.URL()
		}
		findings, err := compareSchemas(ctx, &testLog{t: t}, "the files", planted(set), "the baseline", planted(set.with(crafted{name: text})))
		if err != nil {
			t.Fatal(err)
		}
		if changed := changedStatement.FindAllString(findingsOf(findings), -1); !slices.Equal(changed, row.changed) || row.changed == nil && len(findings) > 0 {
			t.Errorf("after the default rights %q, the baseline (+) and the files (-) differ in %q; want %q; findings:%s", row.given, changed, row.changed, findingsOf(findings))
		}
	}

	for name, files := range map[string]crafted{"the files": set, "the baseline": set.with(crafted{name: text})} {
		database := testDatabase(t, server)
		execOn(t, database.URL(), "alter default privileges grant execute on functions to "+app)
		if err := migrateWithTexts(t, database.URL(), files); err == nil || !strings.Contains(err.Error(), "a role may execute a trigger function") || !strings.Contains(err.Error(), app+"=X/") {
			t.Errorf("where a default right opens each function to %s, a database from %s answers %v; want the refusal of the block that looks for it", app, name, err)
		}
	}

	repeated, err := guardStatements(source, cut, lists.guards)
	if err != nil {
		t.Fatal(err)
	}
	revokes, err := plainRevokes(source, cut, nil, []string{reader, app})
	if err != nil {
		t.Fatal(err)
	}
	if len(revokes) != 3 {
		t.Errorf("the baseline repeats the plain revokes %q; want the 3 of %s", revokes, "0007_rights_of_the_second_role.up.sql")
	}
	for _, statement := range slices.Concat(repeated, statementsOf(revokes), []string{""}) {
		held := strings.Replace(text, statement+";\n", "", 1)
		if statement == "" {
			held = text
		}
		findings := checkCoverage(&testLog{t: t}, source, migration(t, set.with(crafted{name: held}).load(t), name), lists)
		if statement == "" && len(findings) > 0 {
			t.Errorf("the proof refuses a baseline that repeats each declared statement:%s", findingsOf(findings))
		}
		if statement != "" && !hasFinding(findings, "coverage", statement) {
			t.Errorf("the proof takes a baseline without %q; findings:%s", statement, findingsOf(findings))
		}
	}

	setting, err := guardStatements(source, cut, lists.guards[2:3])
	if err != nil {
		t.Fatal(err)
	}
	grant := func(columns string) string {
		return fmt.Sprintf("GRANT SELECT(%s) ON TABLE public.t TO %s;\n", columns, reader)
	}
	for _, row := range []struct {
		name, from, to, check string
		words                 []string
	}{
		{"a revoke is missing", "REVOKE ALL ON FUNCTION public.f() FROM PUBLIC;\n", "", "schema", []string{"FUNCTION public.f()"}},
		{"a grant is missing", grant("id, c, note"), grant("id, note"), "schema", []string{"SELECT(c)"}},
		{"a grant of a block with quoted names is missing", grant("id, c, note"), grant("id, c"), "schema", []string{"SELECT(note)"}},
		{"a grant is one too many", grant("id, c, note"), grant("id, c, note, secret"), "schema", []string{"SELECT(secret)"}},
		{"a role setting is missing", setting[0] + ";\n", "", "settings", []string{"statement_timeout=30s"}},
		{"a grant on a function is missing", "GRANT ALL ON FUNCTION public.f() TO " + app + ";\n", "", "schema", []string{"GRANT ALL ON FUNCTION public.f() TO " + app}},
		{"a grant by default rights is missing", "GRANT SELECT,INSERT ON TABLE public.later TO " + app + ";\n", "", "schema", []string{"GRANT SELECT,INSERT ON TABLE public.later TO " + app}},
		{"the rights on schema_migrations are missing", "grant select, insert on all tables in schema public to " + app + ";\n", "", "version rights", []string{"schema_migrations of " + app, "INSERT, SELECT"}},
		{"a right on a column of schema_migrations is one too many", "grant select, insert on all tables in schema public to " + app + ";\n", "grant select, insert on all tables in schema public to " + app + ";\ngrant update (version) on schema_migrations to " + app + ";\n", "version rights", []string{"schema_migrations", "version", app, "UPDATE"}},
		{"the rights on index_build_declarations are missing", "grant select, insert on all tables in schema public to " + app + ";\n", "grant select, insert on schema_migrations to " + app + ";\n", "version rights", []string{"index_build_declarations of " + app, "INSERT, SELECT"}},
		{"a revoke on a function that the dump writes late is missing", "REVOKE ALL ON FUNCTION public.counted() FROM PUBLIC;\n", "", "schema", []string{"REVOKE ALL ON FUNCTION public.counted() FROM PUBLIC"}},
		{"a grant on a view that the dump writes late is missing", "GRANT SELECT ON TABLE public.grouped TO " + reader + ";\n", "", "schema", []string{"GRANT SELECT ON TABLE public.grouped TO " + reader}},
		{"the default rights are missing", "alter default privileges in schema public grant select, insert on tables to " + app + ";\n", "", "schema", []string{"GRANT SELECT,INSERT ON TABLES"}},
		{"a right on a sequence is missing", "GRANT USAGE ON SEQUENCE public.q TO " + app + ";\n", "", "schema", []string{"GRANT USAGE ON SEQUENCE public.q TO " + app}},
		{"the default rights on sequences are missing", "alter default privileges in schema public grant usage on sequences to " + app + ";\n", "", "schema", []string{"GRANT USAGE ON SEQUENCES TO " + app}},
		{"a policy is missing", "CREATE POLICY seen ON public.t TO " + app + " USING ((id > 0)) WITH CHECK ((id > 0));\n", "", "schema", []string{"CREATE POLICY seen"}},
		{"row security is missing", "ALTER TABLE public.t ENABLE ROW LEVEL SECURITY;\n", "", "schema", []string{"ENABLE ROW LEVEL SECURITY"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if strings.Count(text, row.from) != 1 {
				t.Fatalf("the baseline holds %q %d times; want once", row.from, strings.Count(text, row.from))
			}
			doctored := strings.Replace(text, row.from, row.to, 1)
			b := migrated(t, server, set.with(crafted{name: doctored}))
			for half, findings := range map[string][]finding{"history": history(t, b, doctored), "upgrade": upgrade(t, b, doctored)} {
				if !hasFinding(findings, row.check, row.words...) {
					t.Errorf("the %s half finds no %s naming %q; findings:%s", half, row.check, row.words, findingsOf(findings))
				}
			}
		})
	}
}

func TestTheLineOfALeftFunctionGivesItsArgumentTypes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := testDatabase(t, testServer(t))
	execOn(t, database.URL(), "create type mood as enum ('a'); create table late (id integer primary key)")
	execOn(t, database.URL(), "create function g(a integer, b text[], c mood, out d integer) language sql as 'select 1'; create function g(a text) returns integer language sql as 'select 1'")
	for named, want := range map[string][]string{
		"g(text), g(integer, text[], mood)":                       {"public.g(text)", "public.g(int4, text[], mood)"},
		"g(a pg_catalog.int4, _text, public.mood, out d integer)": {"public.g(int4, _text, mood)"},
		"g(late.id%type, text[][], mood)":                         {"public.g(late.id%type, text[], mood)"},
		"g":                                                       {"public.g"},
		"g(), g(integer), g(text[]), g(integer, text, mood)":      nil,
	} {
		left, err := leftOf(ctx, database.URL(), "revoke execute on function "+named+" from pg_monitor", nil, nil)
		if err != nil || !slices.Equal(left, want) {
			t.Errorf("of %s the line names %q, %v; want %q", named, left, err, want)
		}
	}
}

func TestADeclaredRevokeIsLostForEachObjectThatIsLeftUntilAMigrationRepeatsIt(t *testing.T) {
	t.Parallel()
	server := testServer(t)
	ctx := context.Background()
	app := scratchRoles(t, server, "app")[0]
	const role, take = "0002_role.up.sql", "0003_revoke.up.sql"
	const onTables, onFunctions = "revoke select, insert on one, two", "revoke execute on function f(gone), g()"
	set := editedFixtureFile().with(crafted{
		"0001_objects.up.sql": "create table gone (id integer primary key);\n" +
			"create function f(a gone) returns integer language sql as $$ select 1 $$;\n" +
			"create function g() returns integer language sql as $$ select 1 $$;\n" +
			"create table one (id integer primary key);\ncreate table two (id integer primary key);\n",
		role:               "do $$ begin if to_regrole('" + app + "') is null then create role " + app + " nologin; end if; end $$;\n",
		take:               onTables + " from " + app + ";\n" + onFunctions + " from public, " + app + ";\n",
		"0004_gone.up.sql": "drop table gone cascade;\ndo $$ begin drop table one; end $$;\nalter table two rename to three;\n",
	})
	repo := newScratchRepo(t)
	commit := repo.commit(set)
	repo.setMain(commit)
	listsWith := func(declared ...string) declarations {
		return declarations{guards: []guard{{file: role, statements: []string{"do $$"}, role: app}}, dumped: []guard{{file: take, statements: declared}}}
	}
	cut := func(lists declarations) (crafted, []string) {
		var log strings.Builder
		text, err := cutBaseline(ctx, &log, cutInputs{noWait: true, server: server, repo: repo.dir, from: commit, release: commit, cut: 4, version: cutVersion, lists: lists})
		t.Logf("the cut:\n%s", log.String())
		if err != nil {
			t.Fatal(err)
		}
		return set.with(crafted{baselineName(cutVersion): text}), slices.DeleteFunc(strings.Split(log.String(), "\n"), func(line string) bool { return !strings.Contains(line, "dumpedBlocks") })
	}
	undeclared, named := cut(listsWith(onTables))
	if err := migrateWithTexts(t, testDatabase(t, server).URL(), undeclared); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Errorf("a baseline that repeats a REVOKE on a function that is gone answers %v; want that it does not exist", err)
	}
	if len(named) != 1 {
		t.Errorf("the cut names a declared REVOKE in %q; want one line", named)
	}
	lists := listsWith(onTables, onFunctions)
	head, named := cut(lists)
	if len(named) != 2 || !inOrder(named[0], take, "are left: public.three.", onTables) || !inOrder(named[1], take, "are left: public.g().", onFunctions) {
		t.Errorf("the cut names %q; want one line for each declared REVOKE, with the object that is left", named)
	}
	a1, a2, b := migrated(t, server, set), migrated(t, server, set), migrated(t, server, head)
	o, err := compareHistory(ctx, &testLog{t: t}, a1.URL(), a2.URL(), b.URL(), b.URL(), nil, set.load(t), migration(t, head.load(t), baselineName(cutVersion)), lists)
	if err != nil {
		t.Fatal(err)
	}
	if len(o.findings) > 0 {
		t.Errorf("the proof finds the lost REVOKE, and the printed text says that no proof shows it; findings:%s", findingsOf(o.findings))
	}
	for _, row := range []struct {
		name  string
		files crafted
		may   bool
	}{
		{"the files", set, false},
		{"the baseline", head, true},
		{"the baseline and a migration that repeats the REVOKE", head.with(crafted{"20261210000001_again.up.sql": "revoke execute on function g() from public, " + app + ";\n"}), false},
	} {
		database := testDatabase(t, server)
		execOn(t, database.URL(), "alter default privileges grant execute on functions to "+app)
		if err := migrateWithTexts(t, database.URL(), row.files); err != nil {
			t.Fatal(err)
		}
		conn, err := testdb.Connect(ctx, urlFlag, database.URL())
		if err != nil {
			t.Fatal(err)
		}
		var may bool
		if err := conn.QueryRow(ctx, "select has_function_privilege($1, 'g()', 'execute')", app).Scan(&may); err != nil {
			t.Fatal(err)
		}
		_ = conn.Close(ctx)
		if may != row.may {
			t.Errorf("after %s, the role may call g(): %t; want %t", row.name, may, row.may)
		}
	}
}

func TestTheCutNamesWhatIsLeftOfADeclaredRevokeOnEachKindOfObject(t *testing.T) {
	t.Parallel()
	server := testServer(t)
	ctx := context.Background()
	app := scratchRoles(t, server, "app")[0]
	const role, objects, take, later = "0001_role.up.sql", "0002_objects.up.sql", "0003_revoke.up.sql", "0004_later.up.sql"
	revokes := []struct{ statement, line string }{
		{"revoke usage on sequence counts, numbers from " + app, "are left: public.numbers."},
		{"revoke execute on function h(text), k() from public, " + app, "are left: public.k."},
		{"revoke usage on type colour, shade from public, " + app, "are left: public.tone."},
		{"revoke usage on domain amount, price from public, " + app, "are left: public.price."},
		{"revoke usage on schema old_s, new_s from " + app, "are left: new_s."},
		{"revoke usage on sequence twin from " + app, "are left: public.twin."},
		{"revoke usage on sequence pair from " + app, "are left: public.pair."},
		{"revoke usage on language plpgsql from " + app, "did not look"},
		{"revoke select on all tables in schema public from " + app, "did not look"},
		{"revoke pg_monitor from " + app, "did not look"},
		{"revoke select on gone, also_gone from " + app, ""},
		{"revoke usage on type again from " + app, ""},
		{"revoke usage on schema again_s from " + app, ""},
		{"revoke usage on type quiet from public", ""},
	}
	var taken strings.Builder
	var declared []string
	for _, revoke := range revokes {
		taken.WriteString(revoke.statement + ";\n")
		declared = append(declared, revoke.statement)
	}
	set := crafted{
		role: "do $$ begin if to_regrole('" + app + "') is null then create role " + app + " nologin; end if; end $$;\n",
		objects: "create sequence twin;\ncreate sequence pair;\ncreate table gone (id integer primary key);\ncreate table also_gone (id integer primary key);\ncreate sequence counts;\ncreate sequence numbers;\n" +
			"create function h(a integer) returns integer language sql as $$ select 1 $$;\ncreate function h(a text) returns integer language sql as $$ select 1 $$;\ncreate function k() returns integer language sql as $$ select 1 $$;\n" +
			"do $$ begin create type twin as enum ('a'); create type pair as enum ('a'); create type colour as enum ('a'); create type shade as enum ('a'); create type again as enum ('a'); create type quiet as enum ('a'); create domain amount as integer; create domain price as integer; " +
			"create schema old_s; create schema new_s; create schema again_s; end $$;\n",
		take: taken.String(),
		later: "do $$ begin drop table gone, also_gone; drop sequence counts; drop function h(text); drop type colour; drop domain amount; drop schema old_s; end $$;\n" +
			"drop type twin;\nalter type pair rename to other;\nalter type shade rename to tone;\ndrop type again;\ndrop schema again_s;\ndo $$ begin create type again as enum ('a'); create schema again_s; end $$;\n",
	}
	lists := declarations{guards: []guard{{file: role, statements: []string{"do $$"}, role: app}},
		dumped: []guard{{file: take, statements: declared}, {file: later, statements: []string{"alter type pair", "alter type shade"}}}}
	repo := newScratchRepo(t)
	commit := repo.commit(set)
	repo.setMain(commit)
	var log strings.Builder
	text, err := cutBaseline(ctx, &log, cutInputs{noWait: true, server: server, repo: repo.dir, from: commit, release: commit, cut: 4, version: cutVersion, lists: lists})
	t.Logf("the cut:\n%s", log.String())
	if err != nil {
		t.Fatal(err)
	}
	for _, revoke := range revokes {
		lines := slices.DeleteFunc(strings.Split(log.String(), "\n"), func(line string) bool { return !strings.Contains(line, "The REVOKE is: "+revoke.statement+".") })
		if revoke.line == "" && len(lines) > 0 || revoke.line != "" && (len(lines) != 1 || !inOrder(lines[0], take, revoke.line)) {
			t.Errorf("for %q the cut prints %q; want a line with %q", revoke.statement, lines, revoke.line)
		}
	}
	lineOf(t, text, "REVOKE ALL ON TYPE public.quiet FROM PUBLIC;")
	head := set.with(crafted{baselineName(cutVersion): text})
	a1, a2, b := migrated(t, server, set), migrated(t, server, set), migrated(t, server, head)
	o, err := compareHistory(ctx, &testLog{t: t}, a1.URL(), a2.URL(), b.URL(), b.URL(), nil, set.load(t), migration(t, head.load(t), baselineName(cutVersion)), lists)
	if err != nil || len(o.findings) > 0 {
		t.Errorf("the proof answers %v; findings:%s", err, findingsOf(o.findings))
	}
}

func TestTheCutLeavesTheRunnersGrantsToTheRunner(t *testing.T) {
	t.Parallel()
	server := testServer(t)
	execOn(t, server, `do $$ begin create role dispatch_reader nologin; exception when duplicate_object or unique_violation then null; end $$`)
	set := refusalSet(t)
	repo := newScratchRepo(t)
	commit := repo.commit(set)
	repo.setMain(commit)
	text, err := cutBaseline(context.Background(), &testLog{t: t}, cutInputs{noWait: true, server: server, repo: repo.dir, from: commit, release: commit, cut: 1, version: cutVersion})
	if err != nil {
		t.Fatalf("a cut on a server that has the read role: %v", err)
	}
	if strings.Contains(text, "dispatch_reader") {
		t.Error("the baseline of a set that gives the read role nothing names it")
	}
}

func TestTheCutTakesOnlyTheKindsOfStatementThatFilesHold(t *testing.T) {
	t.Parallel()
	const file = "0001_statement.up.sql"
	refusal := func(statement string, declared ...string) error {
		return refuseUnknownKinds([]pgmigrate.Migration{{Version: 1, Name: file, SQL: statement + ";\n"}}, 1, []guard{{file: file, statements: declared}}, []string{"reader"})
	}
	for _, statement := range []string{
		"alter table t add constraint c_not_null not null c not valid",
		"create function g() returns integer language sql begin atomic select 1; end",
		"alter function g() rename to h",
		"truncate public.t",
		"begin",
		"start transaction",
		"commit",
		"set constraints all immediate",
		"grant select (c) on t to reader",
		"grant usage on schema public to reader",
		"grant execute on function f() to reader",
		"create policy p on t to reader using (true)",
		"alter policy p on t to reader using (true)",
		"revoke execute on function f() from public",
		"revoke execute on function f from public",
		"revoke execute on function f() from public, reader",
		"revoke select on t from public",
		"revoke select (c) on t from reader",
		"comment on table t is 'a table'",
		"comment on column t.c is 'a column'",
		"comment on index t_c is 'an index'",
		"comment on constraint c_not_null on t is 'a constraint'",
		"comment on trigger trg on t is 'a trigger'",
		"comment on function f() is 'a function'",
		"comment on policy p on t is null",
		"do $$ begin if to_regrole('reader') is not null then grant select (id, c) on public.t to reader; end if; end $$",
		`do $$ begin grant select ("id", "c") on "public"."t" to reader; end $$`,
	} {
		if err := refusal(statement); err != nil {
			t.Errorf("the cut refuses %q: %v", statement, err)
		}
	}
	for _, statement := range []string{
		"create collation german (locale = 'de_DE')",
		"comment on extension vector is 'an extension'",
		"comment on role reader is 'a role'",
		"comment on database dispatch is 'a database'",
		"comment on tablespace pg_default is 'a tablespace'",
		"savepoint s",
		"release savepoint s",
		"rollback to savepoint s",
		"rollback",
		"create type ty as (a integer)",
		"create schema s",
		"alter default privileges revoke all on tables from reader",
		"alter role reader rename to other",
		"alter role current_user connection limit -1",
		"drop owned by reader",
		"reassign owned by reader to current_user",
		"grant pg_read_all_stats to reader",
		"grant set on parameter work_mem to reader",
		"grant create on tablespace pg_default to reader",
		"grant select on schema_migrations to reader",
		"grant select on index_build_declarations to reader",
		`grant select on "public"."index_build_declarations" to reader`,
		"grant select on information_schema.tables to reader",
		"grant usage on schema information_schema to reader",
		"grant execute on function information_schema._pg_truetypid(pg_attribute, pg_type) to reader",
		"do $$ begin grant select (table_name) on information_schema.tables to reader; end $$",
		"grant select on all tables in schema public to reader",
		"grant usage on all sequences in schema public to reader",
		"alter default privileges in schema public grant select on tables to reader",
		"grant select on t to public",
		"grant select on t to current_user",
		"grant usage on schema public to public",
		"grant execute on function f() to public",
		"grant execute on function f() to current_user",
		"grant execute on all functions in schema public to reader",
		"grant usage on type ty to public",
		"revoke usage on type ty from public",
		"revoke execute on function f from reader",
		"create function close_t() returns void language plpgsql as $$ begin revoke all on t from reader; end $$",
		"create or replace function close_t() returns void language sql as 'revoke all on t from reader'",
		"create or replace procedure close_t() language plpgsql as $$ begin revoke all on t from reader; end $$",
		"create function close_t() returns void language plpgsql as $$\nbegin\n  revoke all on t from reader;\nend\n$$",
		"create function close_t() returns void language plpgsql not strict as $$ begin revoke all on t from reader; end $$",
		"revoke select on t from other",
		"revoke select on t from current_user",
		"revoke select on t from public, other",
		"revoke select on t from reader cascade",
		"revoke grant option for select on t from reader",
		"revoke usage on sequence q from reader",
		"revoke select on schema_migrations from reader",
		"revoke select on information_schema.tables from public",
		"revoke execute on all functions in schema public from public",
		"do $$ begin revoke select on t from reader; end $$",
		"do $$ begin grant select on t to reader; end $$",
		"grant select (c) on t to other",
		"grant usage on schema public to other",
		"grant execute on function f() to other",
		"grant execute on function f() to reader, other",
		"do $$ begin grant select (c) on t to other; end $$",
		"do $$ begin grant select (version) on public.SCHEMA_MIGRATIONS to reader; end $$",
		"do $$ begin grant select (c) on t to reader, public; end $$",
		"do $$ begin grant select (version) on public.schema_migrations to reader; end $$",
		"do $$ begin grant select (version) on public.index_build_declarations to reader; end $$",
		"do $$ begin grant select (version) on public.INDEX_BUILD_DECLARATIONS to reader; end $$",
		`do $$ begin grant select ("version") on "public"."schema_migrations" to reader; end $$`,
		`do $$ begin grant select ("version") on "public"."index_build_declarations" to reader; end $$`,
		`do $$ begin grant select ("c") on "public"."t" to other; end $$`,
		"do $$ begin grant update on public.schema_migrations to public; end $$",
		"do $$ begin if to_regrole('ops') is not null then create policy p on t to ops using (true); end if; end $$",
		"do $$ begin if to_regrole('ops') is not null then alter table t enable row level security; end if; end $$",
		"do $$ begin grant execute on function f() to public; end $$",
		"do $$ begin grant usage on language sql to reader; end $$",
		"do $$ begin grant select on large object 1 to reader; end $$",
		"do $$ begin grant set on parameter work_mem to reader; end $$",
		"do $$ begin grant create on tablespace pg_default to reader; end $$",
		"do $$ begin grant pg_read_all_stats to reader; end $$",
		`do $$ begin grant "ops-read" to reader; end $$`,
		"do $$ begin execute format('grant connect on database %I to public', current_database()); end $$",
		"do $$ begin execute format('alter role %I set lock_timeout = 9000', current_user); end $$",
	} {
		if err := refusal(statement); !errors.As(err, new(undecided)) || !strings.Contains(err.Error(), file+": "+strings.Join(strings.Fields(statement), " ")) {
			t.Errorf("the cut takes %q, or names it wrongly: %v", statement, err)
		}
		if err := refusal(statement, statement); err != nil {
			t.Errorf("the cut refuses %q, which guards declares: %v", statement, err)
		}
	}
}

func TestEachDeclaredStatementStandsInItsFileAndTheCutNeedsIt(t *testing.T) {
	t.Parallel()
	const databaseGuard = "20261130131125_pull_request_texts.up.sql"
	judgesOfRights := []string{"20261229060001_check_scope_trigger_owners.up.sql", "20261230085001_delivery_trigger_owners.up.sql", "20261230112931_search_upkeep_function_owners.up.sql"}
	files := append([]string{
		databaseGuard,
		"20261224031500_role_statement_timeout.up.sql",
		"20261224052013_dispatch_reader_columns.up.sql",
		"20261225163000_request_roles.up.sql",
		"20261228210345_dispatch_reader_task_workflow_columns.up.sql",
		"20261229080210_content_row_security_functions.up.sql",
		"20261229080223_retained_document_revisions.up.sql",
		"20261229080400_open_role.up.sql",
		"20261229080403_role_for_build_step_two.up.sql",
		"20261230101500_dispatch_reader_replay_key_copies.up.sql",
		"20261230125920_one_process_maintenance.up.sql",
	}, judgesOfRights...)
	set, err := store.EmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	newest, _ := pgmigrate.NewestBaseline(set)
	declared := shipped.all()
	var roles []string
	for _, g := range declared {
		if !slices.Contains(files, g.file) {
			t.Errorf("%s declares a statement and this test does not list it", g.file)
		}
		if g.role != "" {
			roles = append(roles, g.role)
		}
	}
	_, _, last, _ := byPlace(set, math.MaxInt, guards)
	for _, judge := range judgesOfRights {
		if !slices.ContainsFunc(last, func(g guard) bool { return g.file == judge }) {
			t.Errorf("no baseline repeats the block of %s after its rights", judge)
		}
	}
	held := slices.DeleteFunc(slices.Clone(set), func(m pgmigrate.Migration) bool { return !slices.Contains(files, m.Name) })
	gone := slices.DeleteFunc(slices.Clone(files), func(file string) bool {
		return slices.ContainsFunc(held, func(m pgmigrate.Migration) bool { return m.Name == file })
	})
	for _, file := range gone {
		if !slices.ContainsFunc(newest.Baseline.Covers, func(c pgmigrate.Covered) bool { return c.Identity.Name == file }) {
			t.Errorf("the shipped set does not hold %s, and its newest baseline does not name it", file)
		}
	}
	if _, err := guardStatements(held, math.MaxInt, declared); err != nil {
		t.Error(err)
	}
	if err := refuseUnknownKinds(held, math.MaxInt, declared, roles); err != nil {
		t.Errorf("the cut refuses a file whose statements are declared: %v", err)
	}
	for _, needless := range declaredForNothing(held, declared, roles, append(gone, databaseGuard)...) {
		t.Errorf("the cut refuses nothing without the declaration of %s", needless)
	}
}

func declaredForNothing(held []pgmigrate.Migration, declared []guard, roles []string, unasked ...string) (needless []string) {
	for i, g := range declared {
		if slices.Contains(unasked, g.file) {
			continue
		}
		for j, leading := range g.statements {
			others := slices.Clone(declared)
			others[i].statements = slices.Delete(slices.Clone(g.statements), j, j+1)
			if _, err := decidedRevokes(held, math.MaxInt, others, roles); !errors.As(err, new(undecided)) || !strings.Contains(err.Error(), g.file) {
				needless = append(needless, g.file+": "+leading)
			}
		}
	}
	return needless
}

func TestTheCutNeedsTheDeclarationOfARevokeWhoseObjectABlockCanDrop(t *testing.T) {
	t.Parallel()
	const revoke = "revoke all on t from reader"
	take := pgmigrate.Migration{Version: 1, Name: "0001_revoke.up.sql", SQL: revoke + ";"}
	declared := []guard{{file: take.Name, statements: []string{revoke}}}
	for _, row := range []struct {
		name, block string
		needless    []string
	}{
		{"a block renames the table", "do $$ begin alter table t rename to s; alter table s rename to t; end $$;", nil},
		{"no block does", "select 1;", []string{take.Name + ": " + revoke}},
	} {
		held := []pgmigrate.Migration{take, {Version: 2, Name: "0002_block.up.sql", SQL: row.block}}
		if needless := declaredForNothing(held, declared, []string{"reader"}); !slices.Equal(needless, row.needless) {
			t.Errorf("%s: the cut refuses nothing without %q; want %q", row.name, needless, row.needless)
		}
	}
}
