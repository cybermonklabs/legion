package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
)

const (
	dumpBegins = "--\n-- PostgreSQL database dump\n--\n\n"
	dumpEnds   = "--\n-- PostgreSQL database dump complete\n--\n\n"
)

func TestTheCopiedStatementsStandOutsideTheDump(t *testing.T) {
	t.Parallel()
	text := "SET LOCAL check_function_bodies = false;\n" +
		"do $$ begin perform 1; end $$;\n" +
		dumpBegins + "create table a (id integer);\n" +
		dumpBegins + "insert into a values (1);\n" +
		dumpEnds + "select made_between_the_sections();\n" +
		dumpBegins + "create index a_id on a (id);\n" +
		dumpEnds + "REVOKE ALL ON FUNCTION public.f() FROM app;\n"
	want := []string{"do $$ begin perform 1; end $$", "select made_between_the_sections()", "REVOKE ALL ON FUNCTION public.f() FROM app"}
	if got := copiedStatements(text); !slices.Equal(got, want) {
		t.Errorf("the copied statements are %q; want %q", got, want)
	}
}

func TestTheCopiedStatementsLeaveOutWhatACutWritesAnewAndWhatTheRightsShow(t *testing.T) {
	t.Parallel()
	for _, statement := range []string{
		"SET LOCAL check_function_bodies = false",
		"UPDATE public.t SET at = now() WHERE id IN ('1'::integer)",
		"GRANT SELECT(id, c) ON TABLE public.t TO reader",
		"GRANT USAGE ON SCHEMA public TO reader",
		"GRANT ALL ON FUNCTION public.f() TO app",
		"REVOKE ALL ON FUNCTION public.f() FROM PUBLIC",
		"REVOKE ALL ON public.t FROM public, app",
		"REVOKE ALL ON t, u FROM app",
		"REVOKE select (c) ON public.t FROM app",
		"REVOKE ALL ON SEQUENCE public.q FROM app",
	} {
		if got := copiedStatements(statement + ";\n"); len(got) > 0 {
			t.Errorf("the proof asks a newer baseline for %q", statement)
		}
	}
	for _, statement := range []string{
		"revoke all on all tables in schema public from reader",
		"grant select on all tables in schema public to app",
		"alter default privileges revoke all on tables from reader",
		"REVOKE ALL ON FUNCTION public.f() FROM app",
		"REVOKE ALL ON FUNCTION public.f() FROM public, app",
		"REVOKE ALL ON public.schema_migrations FROM app",
		"REVOKE ALL ON index_build_declarations FROM app",
		"REVOKE ALL ON public.t, public.schema_migrations FROM app",
		"REVOKE ALL ON other.t FROM app",
		"REVOKE GRANT OPTION FOR ALL ON public.t FROM app",
		"REVOKE USAGE ON SCHEMA public FROM app",
		"SET LOCAL search_path = pg_catalog",
		"alter table t add constraint c_not_null not null c not valid",
	} {
		if got := copiedStatements(statement + ";\n"); !slices.Equal(got, []string{statement}) {
			t.Errorf("the proof asks a newer baseline for %q where the one before it holds %q", got, statement)
		}
	}
}

func TestTheRepeatsOfALateFileAreAskedOfTheNewerFilesAlone(t *testing.T) {
	t.Parallel()
	const role, late, again = "0001_role.up.sql", "0002_late.up.sql", "0003_again.up.sql"
	const older, newer = 20261201000000, cutVersion
	const revoke = "REVOKE ALL ON FUNCTION f() FROM app"
	files := crafted{
		role:  "do $$ begin create role app nologin; end $$;\n",
		late:  "create function f() returns integer language sql as $$ select 1 $$;\n" + revoke + ";\n",
		again: "drop function if exists f();\ncreate function f() returns integer language sql as $$ select 2 $$;\n",
	}
	making := "do $$ begin create role app nologin; end $$;\n"
	lists := declarations{guards: []guard{{file: role, statements: []string{"do $$"}, role: "app"}}}
	set := files.with(crafted{baselineName(older): baselineOver(t, files, role, again) + making})
	source := set.load(t)
	for name, of := range map[string][]pgmigrate.Migration{"with its covered files": source, "without its covered files": withoutCoveredFiles(source)} {
		for _, row := range []struct {
			text  string
			lacks bool
		}{{making, true}, {making + revoke + ";\n", false}} {
			made := migration(t, set.with(crafted{baselineName(newer): baselineOver(t, files, role, late, again) + row.text}).load(t), baselineName(newer))
			findings := checkCoverage(&testLog{t: t}, of, made, lists)
			if !row.lacks && len(findings) > 0 {
				t.Errorf("a source set %s: the proof refuses a baseline that repeats the late revoke:%s", name, findingsOf(findings))
			}
			if row.lacks && (len(findings) != 1 || !hasFinding(findings, "coverage", revoke, late, "guards", "TestEachDeclaredStatementStandsInItsFileAndTheCutNeedsIt", "declaredForNothing")) {
				t.Errorf("a source set %s: the proof finds:%s\nwant one finding that names %q, its file and where to declare it", name, findingsOf(findings), revoke)
			}
		}
	}
}

func TestTheRepeatsOfTheNewestBaselineAreAskedOfTheNewOne(t *testing.T) {
	t.Parallel()
	const covered, added, afterTheCut = "0001_f.up.sql", "0002_added.up.sql", "0003_after_the_cut.up.sql"
	const older, newer = 20261201000000, cutVersion
	const revoke = "REVOKE ALL ON FUNCTION public.f() FROM app"
	const functions = "create function f() returns integer language sql as $$ select 1 $$;\ncreate function g() returns integer language sql as $$ select 1 $$;\n"
	for _, row := range []struct {
		name, added, repeated, made string
		retired                     []string
		lacks, noted                bool
	}{
		{name: "the new baseline holds the statement", added: "select 1;\n", repeated: revoke, made: revoke},
		{name: "the new baseline lacks the statement", added: "select 1;\n", repeated: revoke, lacks: true},
		{name: "the new baseline holds other words", added: "select 1;\n", repeated: revoke, made: strings.ToLower(revoke), lacks: true},
		{name: "a person retired the statement", added: "select 1;\n", repeated: revoke, retired: []string{revoke}},
		{name: "a person retired the first words of the statement", added: "select 1;\n", repeated: revoke, retired: []string{"REVOKE ALL ON FUNCTION public.f()"}, lacks: true},
		{name: "a newer file names the function", added: "drop function F();\n", repeated: revoke, noted: true},
		{name: "a newer file names the function in a comment alone", added: "-- f() stays\nselect 1;\n", repeated: revoke, lacks: true},
		{name: "a newer file holds the function's name in longer words", added: "select f2(), g_f();\n", repeated: revoke, lacks: true},
		{name: "a newer file names one of two functions", added: "drop function f();\n", repeated: "REVOKE ALL ON FUNCTION public.f(), public.g() FROM app", lacks: true},
		{name: "a newer file names the word of another statement", added: "select f();\n", repeated: "do $$ begin perform f(); end $$", lacks: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			files := crafted{covered: functions, added: row.added, afterTheCut: "drop function f();\ndrop function g();\n"}
			source := files.with(crafted{baselineName(older): baselineOver(t, files, covered) + row.repeated + ";\n"})
			made := migration(t, source.with(crafted{baselineName(newer): baselineOver(t, files, covered, added) + row.made + ";\n"}).load(t), baselineName(newer))
			var log strings.Builder
			findings := checkRepeats(&log, source.load(t), made, declarations{retired: row.retired})
			if !row.lacks && len(findings) > 0 {
				t.Errorf("the proof finds:%s", findingsOf(findings))
			}
			if row.lacks && (len(findings) != 1 || !hasFinding(findings, "coverage", row.repeated, baselineName(older), "retired", choicesPath)) {
				t.Errorf("the proof finds:%s\nwant one finding that gives the whole statement and names the list retired", findingsOf(findings))
			}
			notes := notesIn(log.String())
			if row.noted && (len(notes) != 1 || !inOrder(notes[0], added, row.repeated, "pull request")) || !row.noted && len(notes) > 0 {
				t.Errorf("the proof prints %q; want one line about the revoke: %t", notes, row.noted)
			}
			if !strings.Contains(log.String(), "asked for 2 statements") {
				t.Errorf("the log does not count the 2 statements of the older baseline:\n%s", log.String())
			}
		})
	}
}

func notesIn(log string) []string {
	return slices.DeleteFunc(strings.Split(log, "\n"), func(line string) bool { return !strings.HasPrefix(line, "prove: ") })
}
