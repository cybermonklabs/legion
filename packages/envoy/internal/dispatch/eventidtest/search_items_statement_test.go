package eventidtest

import (
	"reflect"
	"strings"
	"testing"
)

func TestAnalyzeAcceptsOnlyNamedSearchStatementConsumers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, routine, statement string
		want                     FindingKind
	}{
		{"candidate query", "public.dispatch_search_items", `return query execute public.dispatch_search_items_statement(mode, index_name, false, true);`, ""},
		{"condition wrapper", "public.dispatch_search_condition_words", `for kind, item in execute 'select s.kind, s.item from (' || public.dispatch_search_items_statement('condition_words', '', false, false) || ') s' loop return next; end loop;`, ""},
		{"scored wrapper", "public.dispatch_search_builtin_candidates", `return query execute 'select s.kind, s.item from (' || public.dispatch_search_items_statement('condition', '', false, false) || ') s where s.kind <> ''''';`, ""},
		{"a draw in the scored wrapper", "public.dispatch_search_builtin_candidates", `return query execute 'select s.kind, s.item from (' || public.dispatch_search_items_statement('condition', '', false, false) || ') s where nextval(1) > 0';`, SequenceCall},
		{"a scored wrapper of open text", "public.dispatch_search_builtin_candidates", `return query execute 'select s.kind, s.item from (' || public.dispatch_search_items_statement('condition', '', false, false) || suffix;`, DynamicSQL},
		{"a scored wrapper that is no statement", "public.dispatch_search_builtin_candidates", `return query execute 'select s.kind, s.item from (' || public.dispatch_search_items_statement('condition', '', false, false) || ') s where';`, DynamicSQL},
		{"other consumer", "public.other_search", `return query execute public.dispatch_search_items_statement(mode, index_name, false, true);`, DynamicSQL},
		{"other schema", "other.dispatch_search_items", `return query execute public.dispatch_search_items_statement(mode, index_name, false, true);`, DynamicSQL},
		{"quoted other name", `public."DISPATCH_SEARCH_ITEMS"`, `return query execute public.dispatch_search_items_statement(mode, index_name, false, true);`, DynamicSQL},
		{"unqualified generator", "public.dispatch_search_items", `return query execute dispatch_search_items_statement(mode, index_name, false, true);`, DynamicSQL},
		{"other generator schema", "public.dispatch_search_items", `return query execute other.dispatch_search_items_statement(mode, index_name, false, true);`, DynamicSQL},
		{"other generator", "public.dispatch_search_items", `return query execute public.other_statement(mode, index_name, false, true);`, DynamicSQL},
		{"extra generated suffix", "public.dispatch_search_items", `return query execute public.dispatch_search_items_statement(mode, index_name, false, true) || suffix;`, DynamicSQL},
		{"changed select wrapper", "public.dispatch_search_condition_words", `for kind, item in execute 'select s.kind, s.item from (' || public.dispatch_search_items_statement('condition_words', '', false, false) || ') s where nextval(1) > 0' loop return next; end loop;`, DynamicSQL},
		{"wrapper in other consumer", "public.dispatch_search_items", `for kind, item in execute 'select s.kind, s.item from (' || public.dispatch_search_items_statement('condition_words', '', false, false) || ') s' loop return next; end loop;`, DynamicSQL},
		{"direct query in wrapper consumer", "public.dispatch_search_condition_words", `return query execute public.dispatch_search_items_statement(mode, index_name, false, true);`, DynamicSQL},
		{"generator arguments are read", "public.dispatch_search_items", `return query execute public.dispatch_search_items_statement(nextval(1)::text, index_name, false, true);`, SequenceCall},
		{"using expressions are read", "public.dispatch_search_items", `return query execute public.dispatch_search_items_statement(mode, index_name, false, true) using nextval(1);`, SequenceCall},
		{"other dynamic SQL stays refused", "public.dispatch_search_items", `return query execute suffix;`, DynamicSQL},
	} {
		t.Run(row.name, func(t *testing.T) {
			sql := "create function " + row.routine + "(mode text, index_name text, suffix text) returns table(kind text, item tid) language plpgsql as $$ begin " + row.statement + " end $$"
			analysis, err := Analyze(sql)
			if err != nil {
				t.Fatal(err)
			}
			if row.want == "" {
				if len(analysis.Findings) != 0 {
					t.Fatalf("findings = %#v, want none", analysis.Findings)
				}
				return
			}
			for _, finding := range analysis.Findings {
				if finding.Kind == row.want && !finding.Safe {
					return
				}
			}
			t.Fatalf("findings = %#v, want unsafe %s", analysis.Findings, row.want)
		})
	}
}

func TestSearchItemsStatementDomainReadsInstalledGuards(t *testing.T) {
	t.Parallel()
	const definition = `create function public.dispatch_search_items_statement(mode text, index_name text, by_items boolean, by_ids boolean)
returns text language plpgsql immutable as $$ begin
  if mode is null or mode not in ('body', 'keyed') then
    raise invalid_parameter_value using message = 'unsupported mode';
  end if;
  if mode = 'body' then
    if index_name is null or index_name not in ('first', 'second') then
      raise invalid_parameter_value using message = 'unsupported index';
    end if;
    return format('select %L', index_name);
  end if;
  return 'select 1';
end $$`
	for _, row := range []struct {
		name, source string
		modes        []string
		indexes      []string
		refuse       bool
	}{
		{"installed domain", definition, []string{"body", "keyed"}, []string{"first", "second"}, false},
		{"new mode enters enumeration", strings.Replace(definition, "('body', 'keyed')", "('body', 'keyed', 'draw')", 1), []string{"body", "keyed", "draw"}, []string{"first", "second"}, false},
		{"new index enters enumeration", strings.Replace(definition, "('first', 'second')", "('first', 'second', 'third')", 1), []string{"body", "keyed"}, []string{"first", "second", "third"}, false},
		{"open mode domain", strings.Replace(definition, "mode not in ('body', 'keyed')", "mode like 'private%'", 1), nil, nil, true},
		{"nonthrowing mode guard", strings.Replace(definition, "raise invalid_parameter_value using message = 'unsupported mode'", "raise notice 'unsupported mode'", 1), nil, nil, true},
		{"return before mode guard", strings.Replace(definition, "$$ begin", "$$ begin if mode = 'draw' then return 'select 2'; end if;", 1), nil, nil, true},
		{"unvalidated index use", strings.Replace(definition, "return 'select 1';", "return index_name;", 1), nil, nil, true},
		{"parameter reassignment", strings.Replace(definition, "return 'select 1';", "mode := index_name; return mode;", 1), nil, nil, true},
		{"open index domain", strings.Replace(definition, "index_name not in ('first', 'second')", "index_name like 'private%'", 1), nil, nil, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			modes, indexes, err := SearchItemsStatementDomain(row.source)
			if row.refuse {
				if err == nil {
					t.Fatalf("accepted an unproven domain: modes %v, indexes %v", modes, indexes)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(modes, row.modes) || !reflect.DeepEqual(indexes, row.indexes) {
				t.Fatalf("domain = %v, %v; want %v, %v", modes, indexes, row.modes, row.indexes)
			}
		})
	}
}
