package main

import (
	"context"
	"crypto/rand"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const firstCutVersion = 20261201000000

type secondCut struct {
	server string
	set    crafted
	lists  declarations
	source []pgmigrate.Migration
	text   string
}

func cutTwice(t *testing.T, repo *scratchRepo, server string, covered, later crafted, first, second declarations) secondCut {
	t.Helper()
	ctx := context.Background()
	from := repo.commit(covered)
	repo.setMain(from)
	older, err := cutBaseline(ctx, &testLog{t: t}, cutInputs{noWait: true, server: server, repo: repo.dir, from: from, release: from, cut: highestOf(t, covered), version: firstCutVersion, lists: first})
	if err != nil {
		t.Fatalf("the first cut: %v", err)
	}
	set := covered.with(later).with(crafted{baselineName(firstCutVersion): older})
	then := repo.commit(set)
	repo.setMain(then)
	text, err := cutBaseline(ctx, &testLog{t: t}, cutInputs{noWait: true, server: server, repo: repo.dir, from: then, release: from, cut: highestOf(t, covered.with(later)), version: cutVersion, lists: second})
	if err != nil {
		t.Fatalf("the second cut: %v", err)
	}
	return secondCut{server: server, set: set, lists: second, source: set.load(t), text: text}
}

func highestOf(t *testing.T, set crafted) int {
	t.Helper()
	files := set.load(t)
	return files[len(files)-1].Version
}

func (c secondCut) head(text string) crafted {
	return c.set.with(crafted{baselineName(cutVersion): text})
}

func (c secondCut) opened(t *testing.T, set crafted) testdb.Scratch {
	t.Helper()
	database := testDatabase(t, c.server)
	newest, _ := pgmigrate.NewestBaseline(c.head(c.text).load(t))
	if err := openNewObjects(context.Background(), database.URL(), openedGrantees(newest, c.lists.guards)); err != nil {
		t.Fatal(err)
	}
	if err := migrateWithTexts(t, database.URL(), set); err != nil {
		t.Fatalf("migrate a database whose new objects are open: %v", err)
	}
	return database
}

func (c secondCut) history(t *testing.T, a1, a2, b, b2 testdb.Scratch, text string, lists declarations) ([]finding, []string) {
	t.Helper()
	var log strings.Builder
	baseline := migration(t, c.head(text).load(t), baselineName(cutVersion))
	o, err := compareHistory(context.Background(), &log, a1.URL(), a2.URL(), b.URL(), b2.URL(), nil, withoutCoveredFiles(c.source), baseline, lists)
	t.Logf("the history half:\n%sfindings:%s", log.String(), findingsOf(o.findings))
	if err != nil {
		t.Fatalf("the history half has no answer: %v", err)
	}
	return o.findings, notesIn(log.String())
}

func (c secondCut) without(t *testing.T, lines ...string) string {
	t.Helper()
	text := c.text
	for _, line := range lines {
		text = strings.Replace(text, line, "", 1)
		if strings.Contains(text, line) || len(text) == len(c.text) {
			t.Fatalf("the baseline does not hold %q once", line)
		}
	}
	return text
}

func lineOf(t *testing.T, text string, words ...string) string {
	t.Helper()
	var found []string
	for line := range strings.Lines(text) {
		if !slices.ContainsFunc(words, func(word string) bool { return !strings.Contains(line, word) }) {
			found = append(found, line)
		}
	}
	if len(found) != 1 {
		t.Fatalf("the baseline has the lines %q with the words %q; want one", found, words)
	}
	return found[0]
}

func scratchRoles(t *testing.T, server string, names ...string) []string {
	t.Helper()
	roles := make([]string, len(names))
	for i, name := range names {
		roles[i] = "baseline_" + name + "_" + strings.ToLower(rand.Text()[:12])
	}
	t.Cleanup(func() { execOn(t, server, "drop role if exists "+strings.Join(roles, ", ")) })
	return roles
}

func TestTheProofFindsWhatASecondCutLoses(t *testing.T) {
	t.Parallel()
	server := testServer(t)
	roles := scratchRoles(t, server, "reader", "app")
	reader, app := roles[0], roles[1]
	covered, lists := rightsSet(reader, app)
	const refusal, late = "0008_refusal.up.sql", "0009_late.up.sql"
	covered[refusal] = "create function kept() returns integer language sql as $$ select 1 $$;\n" +
		"revoke execute on function kept() from public;\n" +
		"revoke execute on function kept() from " + app + ";\n" +
		"create function encoding_refuse() returns void language plpgsql as $$ begin if current_setting('server_encoding') <> 'UTF8' then raise exception 'not UTF8'; end if; end $$;\n" +
		"select encoding_refuse();\n" +
		"drop function encoding_refuse();\n" +
		"create sequence numbers;\n" +
		"revoke all on numbers from public, " + app + ";\n" +
		"create view shown as select id from t;\n" +
		"revoke all on shown from public, " + app + ";\n" +
		"create table parted (id integer primary key) partition by range (id);\n" +
		"revoke all on parted from public, " + app + ";\n" +
		"grant delete on t to " + reader + " with grant option;\n" +
		"create table remarked (id integer primary key, a text, b text);\n" +
		"comment on column remarked.a is 'the first text';\n" +
		"comment on column remarked.b is 'the text of a column that goes';\n"
	refusing := []string{"create function encoding_refuse()", "select encoding_refuse()", "drop function encoding_refuse()"}
	lists.guards = append(lists.guards, guard{file: refusal, statements: refusing})
	cut := cutTwice(t, newScratchRepo(t), server, covered, crafted{
		late: "create table late (id integer primary key);\n" +
			"create function late_g() returns integer language sql as $$ select g() $$;\n" +
			"revoke execute on function late_g() from public;\n" +
			"revoke execute on function late_g() from " + app + ";\n" +
			"comment on column remarked.a is 'the second text';\n" +
			"alter table remarked drop column b;\n",
	}, lists, lists)
	if count := strings.Count(cut.text, "COMMENT ON "); count != 1 || !strings.Contains(cut.text, "COMMENT ON COLUMN public.remarked.a IS 'the second text';\n") {
		t.Errorf("the second baseline holds %d comments; want the last text of the one column that is left", count)
	}

	a1, a2 := migrated(t, server, cut.set), cut.opened(t, cut.set)
	b, b2 := migrated(t, server, cut.head(cut.text)), cut.opened(t, cut.head(cut.text))
	if findings, notes := cut.history(t, a1, a2, b, b2, cut.text, lists); len(findings) > 0 || len(notes) > 0 {
		t.Fatalf("the proof refuses the whole second baseline, or prints %q:%s", notes, findingsOf(findings))
	}
	newerRunner := copyDatabase(t, server, b2)
	execOn(t, newerRunner.URL(), "grant select (version) on schema_migrations to "+reader)
	if findings, _ := cut.history(t, a1, a2, b, newerRunner, cut.text, lists); len(findings) > 0 {
		t.Errorf("the proof refuses a right that this build's runner gives on its own table:%s", findingsOf(findings))
	}

	statement := func(line string) string { return strings.TrimSuffix(line, ";\n") }
	onGrouped := lineOf(t, cut.text, "REVOKE", "grouped", app)
	onLater := lineOf(t, cut.text, "REVOKE", "later", "public", app)
	onEachKind := []string{lineOf(t, cut.text, "REVOKE", "numbers", app), lineOf(t, cut.text, "REVOKE", "shown", app), lineOf(t, cut.text, "REVOKE", "parted", app)}
	onAllTables := lineOf(t, cut.text, "revoke all on all tables", reader)
	onKept := lineOf(t, cut.text, "REVOKE", "kept()", app)
	onG := lineOf(t, cut.text, "REVOKE", " g()", app)
	onT := lineOf(t, cut.text, "GRANT SELECT(", "public.t ", reader)
	onDelete := lineOf(t, cut.text, "GRANT DELETE", "public.t ", reader)
	onLateG := lineOf(t, cut.text, "REVOKE", "late_g()", app)
	makes := "do $$ begin if to_regrole('" + reader + "') is null then create role " + reader + " nologin; end if; end $$;\n"
	sets := lineOf(t, cut.text, "set statement_timeout")
	refuses := []string{lineOf(t, cut.text, refusing[0]), lineOf(t, cut.text, refusing[1]), lineOf(t, cut.text, refusing[2])}
	retired := lists
	retired.retired = []string{statement(onKept)}

	for _, row := range []struct {
		name, text string
		lists      declarations
		want       []finding
		note       []string
	}{
		{name: "the revoke on a view", text: cut.without(t, onGrouped), lists: lists, want: []finding{{"rights", app + "|INSERT, SELECT|public.grouped"}}},
		{name: "the revokes on a sequence, a plain view and a partitioned table", text: cut.without(t, onEachKind...), lists: lists, want: []finding{
			{"rights", "PUBLIC|USAGE|public.numbers"}, {"rights", app + "|USAGE|public.numbers"},
			{"rights", "PUBLIC|SELECT|public.shown"}, {"rights", app + "|SELECT|public.shown"},
			{"rights", "PUBLIC|SELECT|public.parted"}, {"rights", app + "|SELECT|public.parted"},
		}},
		{name: "the word public in the revoke on a table", text: strings.Replace(cut.text, onLater, strings.Replace(onLater, "public, ", "", 1), 1), lists: lists, want: []finding{{"rights", "PUBLIC|SELECT|public.later"}}},
		{name: "the revoke on all tables", text: cut.without(t, onAllTables), lists: lists, want: []finding{
			{"coverage", statement(onAllTables)}, {"rights", reader + "|INSERT|public.t,"}, {"rights", reader + "|INSERT|public.grouped,"},
			{"rights", reader + "|INSERT|public.later,"}, {"rights", reader + "|INSERT|public.shown,"}, {"rights", reader + "|INSERT|public.parted,"}, {"rights", reader + "|INSERT|public.remarked,"},
		}},
		{name: "the revoke on a function that no newer file names", text: cut.without(t, onKept), lists: lists, want: []finding{{"coverage", statement(onKept)}}},
		{name: "the revoke on a function that the newer file names", text: cut.without(t, onG), lists: lists, note: []string{late, statement(onG)}},
		{name: "a column of a grant", text: strings.Replace(cut.text, onT, strings.Replace(onT, ", note", "", 1), 1), lists: lists, want: []finding{{"schema", "-GRANT SELECT(note)"}, {"rights", reader + "|SELECT (note)|public.t|does not give"}}},
		{name: "the option of a grant", text: strings.Replace(cut.text, onDelete, strings.Replace(onDelete, " WITH GRANT OPTION", "", 1), 1), lists: lists, want: []finding{{"schema", "-GRANT DELETE|WITH GRANT OPTION"}, {"rights", reader + "|DELETE WITH GRANT OPTION|public.t|does not give"}}},
		{name: "the block that makes a role", text: cut.without(t, makes), lists: lists, want: []finding{{"coverage", statement(makes)}}},
		{name: "the refusal", text: cut.without(t, refuses...), lists: lists, want: []finding{{"coverage", statement(refuses[0])}, {"coverage", statement(refuses[1])}, {"coverage", statement(refuses[2])}}},
		{name: "the block of a role's setting", text: cut.without(t, sets), lists: lists, want: []finding{{"coverage", statement(sets)}, {"settings", "statement_timeout|absent in B"}}},
		{name: "the statement of the late file", text: cut.without(t, onLateG), lists: lists, want: []finding{{"coverage", statement(onLateG) + "|" + late}}},
		{name: "a statement that a person retired while its function is left", text: cut.without(t, onKept), lists: retired, note: []string{"retired", "public.kept", statement(onKept)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if row.text == cut.text {
				t.Fatal("the copy lacks nothing")
			}
			head := cut.head(row.text)
			b, b2 := migrated(t, server, head), cut.opened(t, head)
			findings, notes := cut.history(t, a1, a2, b, b2, row.text, row.lists)
			for _, want := range row.want {
				if words := strings.Split(want.text, "|"); !hasFinding(findings, want.check, words...) {
					t.Errorf("the proof finds no %s with %q; findings:%s", want.check, words, findingsOf(findings))
				}
			}
			if len(findings) != len(row.want) {
				t.Errorf("the proof has %d findings; want %d:%s", len(findings), len(row.want), findingsOf(findings))
			}
			if row.note == nil {
				if len(notes) > 0 {
					t.Errorf("the proof prints %q for the reviewer", notes)
				}
				return
			}
			if len(notes) != 1 || !inOrder(notes[0], append(row.note, readsFile)...) {
				t.Errorf("the proof prints %q; want one line with %q and %s", notes, row.note, readsFile)
			}
			c := migrated(t, server, cut.set)
			released, err := readVersionRows(context.Background(), c.URL(), nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := migrateWithTexts(t, c.URL(), head); err != nil {
				t.Fatal(err)
			}
			var log strings.Builder
			loaded := head.load(t)
			o, err := compareUpgrade(context.Background(), &log, c.URL(), released, nil, b.URL(), migrated(t, server, head).URL(), loaded)
			if err != nil || len(o.findings) > 0 {
				t.Errorf("the upgrade half answers %v:%s", err, findingsOf(o.findings))
			}
			if notes := notesIn(log.String()); len(notes) > 0 {
				t.Errorf("the upgrade half prints %q a second time", notes)
			}
		})
	}
}

func TestTheProofFindsARevokeThatTheCutLost(t *testing.T) {
	t.Parallel()
	server := testServer(t)
	app := scratchRoles(t, server, "app")[0]
	const objects, later = "0002_objects.up.sql", "0003_later.up.sql"
	covered := crafted{
		"0001_role.up.sql": "do $$ begin if to_regrole('" + app + "') is null then create role " + app + " nologin; end if; end $$;\n",
		objects: "create table alone (id integer primary key);\n" +
			"revoke all on alone from " + app + ";\n" +
			"create function goes() returns integer language sql as $$ select 1 $$;\n" +
			"create function stays() returns integer language sql as $$ select 1 $$;\n" +
			"revoke execute on function goes(), stays() from " + app + ";\n" +
			"create function f(n integer) returns integer language sql as $$ select n $$;\n" +
			"revoke execute on function f(integer) from " + app + ";\n",
	}
	lists := declarations{guards: []guard{{file: "0001_role.up.sql", statements: []string{"do $$"}, role: app}}}
	retired := lists
	retired.retired = []string{"REVOKE execute ON FUNCTION goes(), stays() FROM " + app}
	inBoth := retired
	inBoth.dumped = []guard{{file: objects, statements: []string{"revoke execute on function goes(), stays()"}}}
	for name, row := range map[string]struct {
		later string
		lists declarations
		want  []string
		note  []string
	}{
		"a drop that a search path turns away from the table": {
			later: "set local search_path = pg_catalog;\ndrop table if exists alone;\n", lists: lists, want: []string{app, "public.alone"},
		},
		"a drop of one of two functions of one revoke, which a person retired": {
			later: "drop function goes();\n", lists: retired,
		},
		"a drop of a function with an argument type that does not exist": {
			later: "drop function if exists f(public.int4);\n", lists: lists, note: []string{later, "f(int) FROM " + app},
		},
		"a block drops one of two functions of one revoke, which a person put in both lists": {
			later: "do $$ begin drop function goes(); end $$;\n", lists: inBoth, note: []string{"retired", "are left: public.stays().", retired.retired[0]},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cut := cutTwice(t, newScratchRepo(t), server, covered, crafted{later: row.later}, lists, row.lists)
			a1, a2 := migrated(t, server, cut.set), cut.opened(t, cut.set)
			b, b2 := migrated(t, server, cut.head(cut.text)), cut.opened(t, cut.head(cut.text))
			findings, notes := cut.history(t, a1, a2, b, b2, cut.text, row.lists)
			if row.want != nil && (len(findings) != 1 || !hasFinding(findings, "rights", row.want...)) || row.want == nil && len(findings) > 0 {
				t.Errorf("the proof finds:%s\nwant one finding on the rights with %q", findingsOf(findings), row.want)
			}
			if row.note == nil && len(notes) > 0 || row.note != nil && (len(notes) != 1 || !inOrder(notes[0], row.note...)) {
				t.Errorf("the proof prints %q; want a line with %q", notes, row.note)
			}
		})
	}
}
