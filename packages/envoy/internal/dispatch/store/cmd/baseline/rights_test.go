package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func rightsSet(reader string) (set crafted, repeated, dumped []guard) {
	set = editedFixtureFile().with(crafted{
		"0001_objects.up.sql": "create table t (id integer primary key, c text, note text, secret text);\n" +
			"create function f() returns integer language sql as $$ select 1 $$;\n" +
			"create sequence q;\n" +
			"revoke execute on function f() from public;\n",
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
	})
	return set, []guard{
		{file: "0003_role.up.sql", statements: []string{"do $$", "alter default privileges"}, role: reader},
		{file: "0003_role.up.sql", statements: []string{"revoke all on all tables", "revoke all on all sequences"}},
		{file: "0004_setting.up.sql", statements: []string{"do $$"}},
	}, []guard{{file: "0005_blocks.up.sql", statements: []string{"do $closed$"}}}
}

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
	reader := "baseline_reader_" + strings.ToLower(rand.Text()[:12])
	t.Cleanup(func() { execOn(t, server, "drop role if exists "+reader) })
	set, declared, dumped := rightsSet(reader)
	const cut = 5
	repo := newScratchRepo(t)
	commit := repo.commit(set)
	repo.setMain(commit)
	text, err := cutBaseline(ctx, &testLog{t: t}, cutInputs{server: server, repo: repo.dir, from: commit, release: commit, cut: cut, version: cutVersion, guards: declared, dumped: dumped})
	if err != nil {
		t.Fatalf("cut: %v", err)
	}
	name, source := baselineName(cutVersion), set.load(t)
	execOn(t, server, "drop role "+reader)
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
		o, err := compareHistory(ctx, &testLog{t: t}, a1.URL(), migrated(t, server, set).URL(), b.URL(), nil, source, migration(t, set.with(crafted{name: baseline}).load(t), name))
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
		o, err := compareUpgrade(ctx, &testLog{t: t}, a2.URL(), released, nil, fresh.URL(), migrated(t, server, head).URL(), source, migration(t, head.load(t), name), head.load(t))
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

	for _, form := range []string{"", "in schema public "} {
		planted := func(files crafted) string {
			database := testDatabase(t, server)
			execOn(t, database.URL(), "alter default privileges "+form+"grant select on tables to "+reader)
			execOn(t, database.URL(), "alter default privileges "+form+"grant usage on sequences to "+reader)
			if err := migrateWithTexts(t, database.URL(), files); err != nil {
				t.Fatal(err)
			}
			return database.URL()
		}
		findings, err := compareSchemas(ctx, &testLog{t: t}, "the files", planted(set), "the baseline", planted(set.with(crafted{name: text})))
		if err != nil {
			t.Fatal(err)
		}
		if len(findings) > 0 {
			t.Errorf("after `alter default privileges %sgrant` to the role, the baseline leaves it other rights than the files:%s", form, findingsOf(findings))
		}
	}

	repeated, err := guardStatements(source, cut, declared)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range append(repeated, "") {
		held := strings.Replace(text, statement+";\n", "", 1)
		if statement == "" {
			held = text
		}
		findings := checkCoverage(source, migration(t, set.with(crafted{name: held}).load(t), name), declared)
		if statement == "" && len(findings) > 0 {
			t.Errorf("the proof refuses a baseline that repeats each declared statement:%s", findingsOf(findings))
		}
		if statement != "" && !hasFinding(findings, "coverage", statement) {
			t.Errorf("the proof takes a baseline without %q; findings:%s", statement, findingsOf(findings))
		}
	}

	setting, err := guardStatements(source, cut, declared[2:])
	if err != nil {
		t.Fatal(err)
	}
	grant := fmt.Sprintf("GRANT SELECT(c) ON TABLE public.t TO %s;\n", reader)
	for _, row := range []struct {
		name, from, to, check string
		words                 []string
	}{
		{"a revoke is missing", "REVOKE ALL ON FUNCTION public.f() FROM PUBLIC;\n", "", "schema", []string{"FUNCTION public.f()"}},
		{"a grant is missing", grant, "", "schema", []string{"SELECT(c)"}},
		{"a grant of a block with quoted names is missing", fmt.Sprintf("GRANT SELECT(note) ON TABLE public.t TO %s;\n", reader), "", "schema", []string{"SELECT(note)"}},
		{"a grant is one too many", grant, grant + strings.Replace(grant, "(c)", "(secret)", 1), "schema", []string{"SELECT(secret)"}},
		{"a role setting is missing", setting[0] + ";\n", "", "settings", []string{"statement_timeout=30s"}},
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

func TestTheCutLeavesTheRunnersGrantsToTheRunner(t *testing.T) {
	t.Parallel()
	server := testServer(t)
	execOn(t, server, `do $$ begin create role dispatch_reader nologin; exception when duplicate_object or unique_violation then null; end $$`)
	set := refusalSet(t)
	repo := newScratchRepo(t)
	commit := repo.commit(set)
	repo.setMain(commit)
	text, err := cutBaseline(context.Background(), &testLog{t: t}, cutInputs{server: server, repo: repo.dir, from: commit, release: commit, cut: 1, version: cutVersion})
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
		return refuseUnknownKinds([]pgmigrate.Migration{{Version: 1, Name: file, SQL: statement + ";\n"}}, 1, declared, []string{"reader"})
	}
	for _, statement := range []string{
		"alter table t add constraint c_not_null not null c not valid",
		"create function g() returns integer language sql begin atomic select 1; end",
		"alter function g() rename to h",
		"grant select (c) on t to reader",
		"grant usage on schema public to reader",
		"revoke execute on function f() from public",
		"do $$ begin if to_regrole('reader') is not null then grant select (id, c) on public.t to reader; end if; end $$",
		`do $$ begin grant select ("id", "c") on "public"."t" to reader; end $$`,
	} {
		if err := refusal(statement); err != nil {
			t.Errorf("the cut refuses %q: %v", statement, err)
		}
	}
	for _, statement := range []string{
		"create collation german (locale = 'de_DE')",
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
		"grant select on all tables in schema public to reader",
		"grant select on t to public",
		"grant select on t to current_user",
		"grant usage on schema public to public",
		"grant execute on function f() to public",
		"grant execute on function f() to reader",
		"grant usage on type ty to public",
		"revoke select on t from public",
		"revoke usage on type ty from public",
		"revoke execute on function f() from reader",
		"revoke execute on function f() from public, reader",
		"revoke execute on all functions in schema public from public",
		"do $$ begin revoke select on t from reader; end $$",
		"do $$ begin grant select on t to reader; end $$",
		"do $$ begin grant select (c) on t to other; end $$",
		"do $$ begin grant select (c) on t to reader, public; end $$",
		"do $$ begin grant select (version) on public.schema_migrations to reader; end $$",
		`do $$ begin grant select ("version") on "public"."schema_migrations" to reader; end $$`,
		`do $$ begin grant select ("c") on "public"."t" to other; end $$`,
		"do $$ begin grant update on public.schema_migrations to public; end $$",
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
		if err := refusal(statement); err == nil || !strings.Contains(err.Error(), file+": "+statement) {
			t.Errorf("the cut takes %q, or names it wrongly: %v", statement, err)
		}
		if err := refusal(statement, statement); err != nil {
			t.Errorf("the cut refuses %q, which guards declares: %v", statement, err)
		}
	}
}
