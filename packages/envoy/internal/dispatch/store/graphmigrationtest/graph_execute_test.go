package graphmigrationtest

import (
	"slices"
	"strings"
	"testing"
)

// An EXECUTE of format() with a literal template is read with an argument word in place of each
// %I, %s and, quoted, %L: admitted where that SQL writes no graph data and no argument stands where
// SQL names a relation, sequence or function, as the role_statement_timeout migrations of #6769,
// #6846, #6859 and #6931 do, below the foundation with no receipt and above it. A template naming
// an object by an argument, a template that does not parse with its arguments in place, a
// computed template and any other computed EXECUTE are refused with the static form to use; a
// template that writes graph data is refused as a literal EXECUTE that does is.
func TestTheGraphReaderReadsAnExecuteOfFormatWithALiteralTemplate(t *testing.T) {
	t.Parallel()
	do := func(statement string) string { return "do $$ begin " + statement + " end $$;" }
	function := func(statement string) string {
		return "create function format_probe(p_template text, p_value text) returns void language plpgsql as $$ begin " + statement + " end $$;"
	}
	const timeout = `execute format('alter role %I in database %I set statement_timeout = %L', current_user, current_database(), '30s');`
	for _, tc := range []struct {
		name, sql string
		// refusal is the refusal both version modes give, "" for none; writes marks a template
		// that writes graph data, refused as such.
		refusal string
		writes  bool
	}{
		{"a role timeout in DO", do(timeout), "", false},
		{"a role timeout in a function", function(timeout), "", false},
		{"a role reset", do(`execute pg_catalog.format('alter role %I reset statement_timeout', current_user);`), "", false},
		{"a column named by an argument", do(`execute format('select %I from public.issues limit 0', 'key');`), "", false},
		{"a doubled percent sign", do(`execute format('select 7 %% 3 as rest, %L as value', 'x');`), "", false},
		{"a table named by an argument", do(`execute format('delete from %I', 'graph_tuples');`), formatNamesObjectRefusal, false},
		{"a qualified table named by an argument", function(`execute format('select exists (select 1 from only public.%I where %I = $1)', p_template, p_value) using p_value;`), formatNamesObjectRefusal, false},
		{"a function named by an argument", do(`execute format('select %I()', 'graph_tx_seal');`), formatNamesObjectRefusal, false},
		{"a sequence named by an argument", do(`execute format('select nextval(%L)', 'graph_commit_position_seq');`), formatNamesObjectRefusal, false},
		{"a regclass named by an argument", do(`execute format('select %L::regclass', 'graph_tuples');`), formatNamesObjectRefusal, false},
		{"a subquery put in by %s", do(`execute format('select * from (%s) r', 'select 1');`), formatRawRefusal, false},
		{"a graph write hidden in a %s argument", `create function f() returns void language plpgsql as $$
declare tail text := '1; insert into graph_tuples (kind) values (''hidden'')';
begin execute format('select %s', tail); end $$;`, formatRawRefusal, false},
		{"a delete hidden in a %s argument in DO", `do $$ declare tail text := '1; delete from graph_tuples'; begin execute format('select %s', tail); end $$;`, formatRawRefusal, false},
		{"a column put in by %s", do(`execute format('select %s from public.issues limit 0', 'key');`), formatRawRefusal, false},
		{"a %I inside a string of the template", `create function f() returns void language plpgsql as $$
declare tail text := 'x''; insert into graph_tuples (kind) values (''hidden''); select ''';
begin execute format('select ''%I''', tail); end $$;`, formatTokenRefusal, false},
		{"a %L inside a dollar quote of the template", `do $$ declare tail text := '$q$; delete from graph_tuples; select $q$'; begin execute format('select $q$%L$q$', tail); end $$;`, formatTokenRefusal, false},
		{"a %I inside a quoted identifier of the template", do(`execute format('select 1 as "%I"', 'alias');`), formatTokenRefusal, false},
		{"a %L of a value", do(`execute format('select %L as value', 'x');`), "", false},
		{"a %I of a column", do(`execute format('select %I from public.issues limit 0', 'key');`), "", false},
		{"an unknown specifier", do(`execute format('select %d', 1);`), formatTemplateRefusal, false},
		{"a computed template", function(`execute format(p_template, p_value);`), computedExecuteRefusal, false},
		{"a SQL text another function makes", function(`execute public.format_probe_sql(p_template);`), computedExecuteRefusal, false},
		{"a concatenation", do(`execute 'delete from ' || 'graph_tuples';`), computedExecuteRefusal, false},
		{"a template that writes graph data", do(`execute format('delete from graph_tuples where kind = %L', 'x');`), "", true},
	} {
		below, above := guardRefusals(tc.sql)
		switch {
		case tc.writes:
			if !slices.ContainsFunc(above, func(refusal string) bool { return strings.HasSuffix(refusal, "body hides a graph/protocol writer") }) || len(below) == 0 {
				t.Errorf("%s: refusals below=%q above=%q; want a hidden graph writer above and a refusal below", tc.name, below, above)
			}
		case tc.refusal == "":
			if len(below) != 0 || len(above) != 0 {
				t.Errorf("%s: refusals below=%q above=%q; want none", tc.name, below, above)
			}
		default:
			want := "statement 1: " + tc.refusal
			if !slices.Contains(below, want) || !slices.Contains(above, want) {
				t.Errorf("%s: refusals below=%q above=%q; want %q in each", tc.name, below, above, want)
			}
		}
	}
}

// current_setting and set_config read a literal setting name; a computed name is refused with the
// fix, a literal setting name, in both version modes, as #8323's writer read mark first wrote it.
func TestTheGraphReaderRefusesAComputedSettingNameWithItsFix(t *testing.T) {
	t.Parallel()
	const computed = `create function read_mark(p_setting text) returns jsonb language plpgsql as $$ declare v_mark jsonb := nullif(current_setting(p_setting, true), '')::jsonb; begin return v_mark; end $$;`
	want := "statement 1: current_setting computes a setting name; pass the setting name as a literal"
	if below, above := guardRefusals(computed); !slices.Contains(below, want) || !slices.Contains(above, want) {
		t.Errorf("a computed setting name: refusals below=%q above=%q; want %q in each", below, above, want)
	}
	literal := strings.Replace(computed, "current_setting(p_setting, true)", "current_setting('dispatch.read_mark', true)", 1)
	if below, above := guardRefusals(literal); len(below) != 0 || len(above) != 0 {
		t.Errorf("control: a literal setting name: refusals below=%q above=%q; want none", below, above)
	}
}

// The arguments of an EXECUTE of format() run where the EXECUTE runs, so the reader reads each as
// ordinary SQL: a protocol call, the commit position sequence, the migration file setting and a
// statistics reset among them are refused in both version modes, on a branch the file does not
// take as on one it does (final review N1). A %L of a literal is admitted.
func TestTheGraphReaderReadsEveryFormatArgumentAsSQL(t *testing.T) {
	t.Parallel()
	do := func(statement string) string { return "do $$ begin " + statement + " end $$;" }
	// The migration file setting, quoted, as the marker fixture names it: no Go source names it
	// (TestNoGoSourceNamesTheMigrationFile).
	setting, _, _ := strings.Cut(strings.TrimPrefix(graphProtocolMarker, "select set_config("), ",")
	for _, argument := range []string{
		"public.graph_tx_seal()",
		"nextval('public.graph_commit_position_seq')",
		"set_config(" + setting + ", '20261217104957_other.up.sql', true)",
		"pg_stat_reset()",
	} {
		statement := "execute format('select %L', " + argument + ");"
		for _, sql := range []string{do(statement), do("if false then " + statement + " end if;")} {
			if below, above := guardRefusals(sql); len(below) == 0 || len(above) == 0 {
				t.Errorf("%s: refusals below=%q above=%q; want a refusal in each", sql, below, above)
			}
		}
	}
	if below, above := guardRefusals(do("execute format('select %L', 'a literal');")); len(below) != 0 || len(above) != 0 {
		t.Errorf("control: a %%L of a literal: refusals below=%q above=%q; want none", below, above)
	}
}
