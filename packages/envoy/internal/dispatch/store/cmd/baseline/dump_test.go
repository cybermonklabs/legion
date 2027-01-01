package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
)

func TestTheDumpCleanupPreservesSQLContent(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, kept string
	}{
		{"a multiline literal", "insert into t values ('first\nSET lock_timeout = 5;\nSELECT pg_catalog.set_config(''search_path'', '''', false);\n-- Dumped by pg_dump version kept\n\\restrict dispatchtest\nlast');\n"},
		{"an escaped literal", "insert into t values (E'it\\'s\nSET lock_timeout = 5;\nlast');\n"},
		{"a continued literal", "insert into t values ('first'\n'SET lock_timeout = 5;\nlast');\n"},
		{"a dollar quoted body", "create function f() returns void language plpgsql as $body$\nbegin\nSET lock_timeout = 5;\n-- Dumped by pg_dump version kept\n\\unrestrict dispatchtest\nend\n$body$;\n"},
		{"a quoted identifier", "create table \"first\nSET lock_timeout = 5;\n-- Dumped by pg_dump version kept\nlast\" (id integer);\n"},
		{"a nested block comment", "/* outer\nSET lock_timeout = 5;\n/* inner */\n-- Dumped from database version kept\n\\restrict dispatchtest\n*/\nselect 1;\n"},
		{"line comments", "-- Keep this comment.\n-- SET lock_timeout = 5;\nselect 1; -- Keep this too.\n"},
		{"a function setting", "create function f() returns integer\n    language sql\n    SET lock_timeout = '5s'\n    as $$select 1$$;\n"},
		{"a SQL standard body", "create function f() returns text language sql\nBEGIN ATOMIC\nSELECT CASE WHEN true THEN CASE WHEN false THEN 'no' ELSE 'yes' END ELSE 'no' END;\nSELECT pg_catalog.set_config('search_path', '', false);\nEND;\n"},
		{"a rule action", "create rule r as on delete to t do also (\nselect 1;\nSELECT pg_catalog.set_config('search_path', '', false);\n);\n"},
		{"a statement with an internal comment", "SET lock_timeout = /* Keep this comment. */ 5;\n"},
		{"a statement with a trailing comment", "select 1; -- Dumped by pg_dump version kept\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			dump := "-- Dumped from database version 18.7\n\\restrict dispatchtest\nSET lock_timeout = 0;\n" + row.kept + "SET lock_timeout = 0;\n\\unrestrict dispatchtest\n"
			got, err := withoutSessionLines(dump)
			if err != nil {
				t.Fatal(err)
			}
			if got != row.kept {
				t.Errorf("cleanup writes %q; want the unchanged SQL %q", got, row.kept)
			}
		})
	}
}

func TestTheDumpCleanupRemovesOnlyDumpSessionLines(t *testing.T) {
	t.Parallel()
	const sql = "-- PostgreSQL database dump\n\ncreate table t (id integer);\n\n-- PostgreSQL database dump complete\n"
	for _, line := range []string{
		"SET statement_timeout = 0;",
		"SET lock_timeout = 0;",
		"SET idle_in_transaction_session_timeout = 0;",
		"SET transaction_timeout = 0;",
		"SET client_encoding = 'UTF8';",
		"SET standard_conforming_strings = on;",
		"SELECT pg_catalog.set_config('search_path', '', false);",
		"SET check_function_bodies = false;",
		"SET xmloption = content;",
		"SET client_min_messages = warning;",
		"SET row_security = off;",
		"SET default_tablespace = '';",
		"SET default_table_access_method = heap;",
		"-- Dumped from database version 18.7",
		"-- Dumped by pg_dump version 18.7",
		"\\restrict dispatchtest",
		"\\unrestrict dispatchtest",
	} {
		t.Run(line, func(t *testing.T) {
			for _, dump := range []string{line + "\n" + sql, sql + line} {
				got, err := withoutSessionLines(dump)
				if err != nil {
					t.Fatal(err)
				}
				if got != sql {
					t.Errorf("cleanup writes %q; want %q", got, sql)
				}
			}
		})
	}
	for _, dump := range []string{"", sql, "SET LOCAL lock_timeout = '5s';\n", "SET search_path = public;\n"} {
		got, err := withoutSessionLines(dump)
		if err != nil || got != dump {
			t.Errorf("cleanup of %q writes %q, %v; want unchanged text", dump, got, err)
		}
	}
}

func TestTheDumpCleanupRefusesAnUnterminatedLiteral(t *testing.T) {
	t.Parallel()
	got, err := withoutSessionLines("SET lock_timeout = 0;\ninsert into t values ('unterminated\nSET lock_timeout = 5;\n")
	if err == nil || got != "" || !strings.Contains(err.Error(), "scan the dump's SQL") {
		t.Errorf("cleanup writes %q, %v; want a scan error and no SQL", got, err)
	}
}

func TestTheColumnGrantsOfOneTableAreOneStatement(t *testing.T) {
	t.Parallel()
	entry := func(name string, statements ...string) string {
		return "--\n-- Name: " + name + "; Type: ACL; Schema: public; Owner: -\n--\n\n" + strings.Join(statements, "\n") + "\n\n\n"
	}
	for _, row := range []struct {
		name string
		dump []string
		want []string
	}{
		{"columns of two tables", []string{
			entry("TABLE t", "GRANT INSERT ON TABLE public.t TO app;"),
			entry("COLUMN t.b", "GRANT SELECT(b) ON TABLE public.t TO reader;"),
			entry("COLUMN t.a", "GRANT SELECT(a) ON TABLE public.t TO reader;"),
			entry("COLUMN u.a", "GRANT SELECT(a) ON TABLE public.u TO reader;"),
			entry("COLUMN t.c", "GRANT SELECT(c) ON TABLE public.t TO reader;"),
		}, []string{
			"GRANT INSERT ON TABLE public.t TO app",
			"GRANT SELECT(b, a, c) ON TABLE public.t TO reader",
			"GRANT SELECT(a) ON TABLE public.u TO reader",
		}},
		{"two roles in each entry", []string{
			entry("COLUMN t.a", "GRANT SELECT(a) ON TABLE public.t TO app;", "GRANT SELECT(a) ON TABLE public.t TO reader;"),
			entry("COLUMN t.b", "GRANT SELECT(b) ON TABLE public.t TO app;", "GRANT SELECT(b) ON TABLE public.t TO reader;"),
		}, []string{
			"GRANT SELECT(a, b) ON TABLE public.t TO app",
			"GRANT SELECT(a, b) ON TABLE public.t TO reader",
		}},
		{"two rights, and a statement that gives both", []string{
			entry("COLUMN t.a", "GRANT SELECT(a) ON TABLE public.t TO app;"),
			entry("COLUMN t.b", "GRANT SELECT(b),UPDATE(b) ON TABLE public.t TO app;"),
			entry("COLUMN t.c", "GRANT UPDATE(c) ON TABLE public.t TO app;"),
			entry("COLUMN t.d", "GRANT SELECT(d) ON TABLE public.t TO app;"),
		}, []string{
			"GRANT SELECT(a, d) ON TABLE public.t TO app",
			"GRANT SELECT(b),UPDATE(b) ON TABLE public.t TO app",
			"GRANT UPDATE(c) ON TABLE public.t TO app",
		}},
		{"quoted names", []string{
			entry("COLUMN t.window", `GRANT SELECT("window") ON TABLE public.t TO reader;`),
			entry("COLUMN t.of), \"two;", `GRANT SELECT("of), ""two;") ON TABLE public.t TO reader;`),
			entry("COLUMN t.plain", "GRANT SELECT(plain) ON TABLE public.t TO reader;"),
		}, []string{`GRANT SELECT("window", "of), ""two;", plain) ON TABLE public.t TO reader`}},
		{"a grant that the role can pass on", []string{
			entry("COLUMN t.a", "GRANT SELECT(a) ON TABLE public.t TO reader;"),
			entry("COLUMN t.b", "GRANT SELECT(b) ON TABLE public.t TO reader WITH GRANT OPTION;"),
			entry("COLUMN t.c", "GRANT SELECT(c) ON TABLE public.t TO reader;"),
		}, []string{
			"GRANT SELECT(a, c) ON TABLE public.t TO reader",
			"GRANT SELECT(b) ON TABLE public.t TO reader WITH GRANT OPTION",
		}},
		{"a revoke between two grants", []string{
			entry("COLUMN t.a", "GRANT SELECT(a) ON TABLE public.t TO reader;"),
			entry("COLUMN t.b", "REVOKE SELECT(a) ON TABLE public.t FROM reader;", "GRANT SELECT(b) ON TABLE public.t TO reader;"),
			entry("COLUMN t.c", "GRANT SELECT(c) ON TABLE public.t TO reader;"),
		}, []string{
			"GRANT SELECT(a) ON TABLE public.t TO reader",
			"REVOKE SELECT(a) ON TABLE public.t FROM reader",
			"GRANT SELECT(b, c) ON TABLE public.t TO reader",
		}},
		{"no right", nil, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := pgmigrate.Statements(joinedRights(strings.Join(row.dump, ""))); !slices.Equal(got, row.want) {
				t.Errorf("the rights are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(row.want, "\n"))
			}
		})
	}
}
