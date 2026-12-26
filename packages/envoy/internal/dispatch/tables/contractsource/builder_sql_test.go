package contractsource

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables/sqltree"
)

func builderSQLText(text string) BuilderFragment {
	return BuilderFragment{Kind: builderText, Text: text}
}

func builderSQLConcat(parts ...BuilderFragment) BuilderFragment {
	return BuilderFragment{Kind: builderConcat, Parts: parts}
}

func builderSQLAlternatives(identity string, texts ...string) BuilderFragment {
	parts := make([]BuilderFragment, len(texts))
	for index, text := range texts {
		parts[index] = builderSQLText(text)
	}
	return BuilderFragment{Kind: builderChoice, Identity: identity, Parts: parts}
}

func builderFragmentDependencies(fragment BuilderFragment) ([]Dependency, []string) {
	query, err := builderSQL(fragment, nil)
	if err != nil {
		return nil, []string{err.Error()}
	}
	dependencies := map[string]Dependency{}
	for _, statement := range query.Stmts {
		uses, err := sqltree.RelationUses(statement.Stmt.ProtoReflect())
		if err != nil {
			return nil, []string{err.Error()}
		}
		for _, use := range uses {
			prior := dependencies[use.Table]
			prior.Table = use.Table
			prior.AllColumns = prior.AllColumns || use.AllColumns
			prior.Columns = sortedUnique(append(prior.Columns, use.Columns...))
			dependencies[use.Table] = prior
		}
	}
	var result []Dependency
	for _, dependency := range dependencies {
		if dependency.AllColumns {
			dependency.Columns = nil
		}
		result = append(result, dependency)
	}
	slices.SortFunc(result, func(a, b Dependency) int { return strings.Compare(a.Table, b.Table) })
	return result, nil
}

func requireBuilderSQLDependencies(t *testing.T, fragment BuilderFragment, want []Dependency) {
	t.Helper()
	got, unknown := builderFragmentDependencies(fragment)
	if len(unknown) != 0 {
		t.Fatalf("symbolic SQL remains unresolved: %v", unknown)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("dependencies = %+v; want %+v", got, want)
	}
}

func TestBuilderSQLIndependentChoices(t *testing.T) {
	parts := []BuilderFragment{builderSQLText("select ")}
	for index := range 12 {
		if index != 0 {
			parts = append(parts, builderSQLText(", "))
		}
		parts = append(parts, builderSQLText(fmt.Sprintf("a%d.", index)), builderSQLAlternatives(fmt.Sprintf("column%d", index), "id", "label"))
	}
	parts = append(parts, builderSQLText(" from "))
	var want []Dependency
	for index := range 12 {
		if index != 0 {
			parts = append(parts, builderSQLText(" cross join "))
		}
		left, right := fmt.Sprintf("entries_%02d", index), fmt.Sprintf("other_%02d", index)
		parts = append(parts, builderSQLAlternatives(fmt.Sprintf("table%d", index), left, right), builderSQLText(fmt.Sprintf(" a%d", index)))
		want = append(want, Dependency{Table: left, Columns: []string{"id", "label"}}, Dependency{Table: right, Columns: []string{"id", "label"}})
	}
	slices.SortFunc(want, func(a, b Dependency) int { return strings.Compare(a.Table, b.Table) })
	requireBuilderSQLDependencies(t, builderSQLConcat(parts...), want)
}

func TestBuilderSQLJointTableAndColumn(t *testing.T) {
	requireBuilderSQLDependencies(t, builderSQLConcat(
		builderSQLText("select "), builderSQLAlternatives("column", "id", "label"),
		builderSQLText(" from "), builderSQLAlternatives("table", "other", "entries"),
	), []Dependency{{Table: "entries", Columns: []string{"id", "label"}}, {Table: "other", Columns: []string{"id", "label"}}})
}

func TestBuilderSQLRepeatedChoiceIdentityKeepsJointUses(t *testing.T) {
	requireBuilderSQLDependencies(t, builderSQLConcat(
		builderSQLText("select "), builderSQLAlternatives("correlated", "id", "label"),
		builderSQLText(" from "), builderSQLAlternatives("correlated", "entries", "other"),
	), []Dependency{{Table: "entries", Columns: []string{"id", "label"}}, {Table: "other", Columns: []string{"id", "label"}}})
}

func TestBuilderSQLRecursiveLiteralUsesSharedScopes(t *testing.T) {
	requireBuilderSQLDependencies(t, builderSQLText("with recursive selected(id) as (select id from entries union all select e.id from selected s join other e on e.parent_id=s.id) select * from selected"),
		[]Dependency{{Table: "entries", Columns: []string{"id"}}, {Table: "other", Columns: []string{"id", "parent_id"}}})
}

func TestBuilderSQLCTEShadowIntersection(t *testing.T) {
	for _, row := range []struct {
		name   string
		prefix BuilderFragment
		want   []Dependency
	}{
		{"optional", builderSQLAlternatives("prefix", "", "with entries as (select 1 as label) "), []Dependency{{Table: "entries", Columns: []string{"label"}}}},
		{"required", builderSQLAlternatives("prefix", "with entries as (select id as label from other) ", "with entries as (select label from other) "), []Dependency{{Table: "other", Columns: []string{"id", "label"}}}},
		{"different_names", builderSQLAlternatives("prefix", "with entries as (select id as label from other) ", "with selected as (select id from other) "), []Dependency{{Table: "entries", Columns: []string{"label"}}, {Table: "other", Columns: []string{"id"}}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			requireBuilderSQLDependencies(t, builderSQLConcat(row.prefix, builderSQLText("select label from entries")), row.want)
		})
	}
}

func TestBuilderSQLCTEBodyDoesNotGainLaterShadow(t *testing.T) {
	requireBuilderSQLDependencies(t, builderSQLConcat(
		builderSQLAlternatives("prefix",
			"with before as (select label from entries), entries as (select id as label from other) ",
			"with entries as (select id as label from other) "),
		builderSQLText("select label from entries"),
	), []Dependency{{Table: "entries", Columns: []string{"label"}}, {Table: "other", Columns: []string{"id"}}})
}

func TestBuilderSQLCTEAlternativesKeepLexicalOrder(t *testing.T) {
	requireBuilderSQLDependencies(t, builderSQLConcat(
		builderSQLAlternatives("prefix",
			"with before as (select label from entries), entries as (select id as label from other) ",
			"with entries as (select id as label from other), before as (select label from entries) "),
		builderSQLText("select label from before"),
	), []Dependency{{Table: "entries", Columns: []string{"label"}}, {Table: "other", Columns: []string{"id"}}})
}

func TestBuilderSQLRequiredCTEOutputIntersection(t *testing.T) {
	requireBuilderSQLDependencies(t, builderSQLConcat(
		builderSQLText("select p.key from projects p where exists ("),
		builderSQLAlternatives("local", "with entries as (select o.id as name from other o) ", "with entries as (select o.id from other o) "),
		builderSQLText("select name from entries)"),
	), []Dependency{{Table: "other", Columns: []string{"id"}}, {Table: "projects", Columns: []string{"key", "name"}}})
}

func TestBuilderSQLQueryOutputIntersection(t *testing.T) {
	requireBuilderSQLDependencies(t, builderSQLConcat(
		builderSQLText("select p.key from projects p where exists (select name from ("),
		builderSQLAlternatives("local", "select o.id as name from other o", "select e.id from entries e"),
		builderSQLText(") d)"),
	), []Dependency{{Table: "entries", Columns: []string{"id"}}, {Table: "other", Columns: []string{"id"}}, {Table: "projects", Columns: []string{"key", "name"}}})
}

func TestBuilderSQLAlternativeStarDoesNotInventDefiniteOutputs(t *testing.T) {
	requireBuilderSQLDependencies(t, builderSQLConcat(
		builderSQLText("select p.key from projects p where exists (select name from ("),
		builderSQLAlternatives("local", "select * from (select o.id as name from other o) n", "select e.id from entries e"),
		builderSQLText(") d)"),
	), []Dependency{{Table: "entries", Columns: []string{"id"}}, {Table: "other", Columns: []string{"id"}}, {Table: "projects", Columns: []string{"key", "name"}}})
}

func TestBuilderSQLComposesQueriesPredicatesAndCTEs(t *testing.T) {
	query := BuilderFragment{Kind: builderChoice, Identity: "query", Parts: []BuilderFragment{
		builderSQLConcat(builderSQLText("select e.id from entries e where "), builderSQLAlternatives("predicate", "e.label <> ''", "e.status = 'open'")),
		builderSQLText("select o.id from other o"),
	}}
	requireBuilderSQLDependencies(t, builderSQLConcat(
		builderSQLText("with "),
		builderSQLAlternatives("definition", "selected as (select key from projects),", "selected as (select title as key from issues),"),
		builderSQLText(" candidates as ("), query, builderSQLText(") select candidates.id from candidates cross join selected"),
	), []Dependency{
		{Table: "entries", Columns: []string{"id", "label", "status"}},
		{Table: "issues", Columns: []string{"title"}},
		{Table: "other", Columns: []string{"id"}},
		{Table: "projects", Columns: []string{"key"}},
	})
}

func TestBuilderSQLComposesOptionalPredicatesAndUnionArms(t *testing.T) {
	requireBuilderSQLDependencies(t, builderSQLConcat(
		builderSQLText("select e.id from entries e where true"),
		builderSQLAlternatives("filter", "", " and e.label <> ''"),
		builderSQLAlternatives("arm", "", " union all select key from projects"),
	), []Dependency{{Table: "entries", Columns: []string{"id", "label"}}, {Table: "projects", Columns: []string{"key"}}})
}

func TestBuilderSQLWholeRowAndSelectiveColumns(t *testing.T) {
	for _, row := range []struct {
		name     string
		fragment BuilderFragment
		want     []Dependency
	}{
		{"qualified_whole_row", builderSQLConcat(builderSQLText("select "), builderSQLAlternatives("row", "e.*", "e.id"), builderSQLText(" from entries e")), []Dependency{{Table: "entries", AllColumns: true}}},
		{"row_value", builderSQLText("select e from entries e"), []Dependency{{Table: "entries", AllColumns: true}}},
		{"columnless_write", builderSQLText("insert into entries select id, label from other"), []Dependency{{Table: "entries", AllColumns: true}, {Table: "other", Columns: []string{"id", "label"}}}},
		{"scoped_unused_column", builderSQLConcat(builderSQLText("select a.name, p.key from artifacts a join projects p on p.key=a.project_key where "), builderSQLAlternatives("filter", "a.name <> ''", "p.key <> ''")), []Dependency{{Table: "artifacts", Columns: []string{"name", "project_key"}}, {Table: "projects", Columns: []string{"key"}}}},
		{"nested_cte_scope", builderSQLConcat(builderSQLText("select p.key from projects p where exists ("), builderSQLAlternatives("local", "with projects as (select e.id from entries e) select * from projects", "select o.id from other o"), builderSQLText(")")), []Dependency{{Table: "entries", Columns: []string{"id"}}, {Table: "other", Columns: []string{"id"}}, {Table: "projects", Columns: []string{"key"}}}},
	} {
		t.Run(row.name, func(t *testing.T) { requireBuilderSQLDependencies(t, row.fragment, row.want) })
	}
}

func TestBuilderSQLLexicalBoundaryRefusals(t *testing.T) {
	for _, row := range []struct{ name, before, left, right, after string }{
		{"token", "select id from ent", "ries", "ry", ""},
		{"quote", "select '", "id", "label", "' from entries"},
		{"quoted_identifier", "select \"", "id", "label", "\" from entries"},
		{"line_comment", "select id from entries ", "-- hidden", "", " where label <> ''"},
		{"split_line_comment", "select id from entries -", "- hidden\n", "", ""},
		{"block_comment", "select id from entries /", "* hidden */", "", ""},
		{"parenthesis", "select ", "(id", "label", " from entries"},
		{"empty_token_join", "select id from ent", "", " ", "ries"},
		{"incomplete_quote", "select ", "'id", "label", " from entries"},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, unknown := builderFragmentDependencies(builderSQLConcat(builderSQLText(row.before), builderSQLAlternatives("choice", row.left, row.right), builderSQLText(row.after)))
			if len(unknown) == 0 {
				t.Fatal("unsafe lexical composition acquired resolved dependencies")
			}
		})
	}
}

func TestBuilderSQLUnknownAndUnsupportedContextsRefuse(t *testing.T) {
	for _, kind := range []builderFragmentKind{builderUnknown, builderParamHole, builderScalarHole, builderIdentifierHole} {
		_, unknown := builderFragmentDependencies(builderSQLConcat(builderSQLText("select id from "), BuilderFragment{Kind: kind, Identity: "external"}))
		if len(unknown) == 0 {
			t.Fatalf("unresolved fragment kind %d acquired SQL provenance", kind)
		}
	}
	for _, fragment := range []BuilderFragment{
		{Kind: builderText, Text: "select id from entries", Unknown: []string{"external cache write"}},
		builderSQLConcat(builderSQLText("select e.id from entries "), builderSQLAlternatives("alias", "e", "other")),
		builderSQLConcat(builderSQLText("select "), builderSQLAlternatives("function", "query_to_xml", "lower"), builderSQLText("('select label from entries')")),
		builderSQLConcat(builderSQLText("select id from entries order by id "), builderSQLAlternatives("direction", "asc", "desc")),
		builderSQLConcat(builderSQLText("select id from entries where kind in ("), builderSQLAlternatives("list", "'issue',,", "'document',"), builderSQLText("'ask')")),
		builderSQLConcat(builderSQLText("with recursive "), builderSQLAlternatives("definitions", "selected as (select id from entries),,", "selected as (select id from other),"), builderSQLText(" q as (select 1) select * from selected")),
		builderSQLConcat(builderSQLText("select e.id from entries e "), builderSQLAlternatives("join", "", "join projects p on")),
		builderSQLConcat(builderSQLText("select id from entries where kind in ("), builderSQLAlternatives("list", "", "'issue', 'document'"), builderSQLText(")")),
		builderSQLConcat(builderSQLText("select d.id from "), builderSQLAlternatives("relation", "(select id from entries) d", "(select id from other) d")),
		builderSQLText("execute saved_query"),
		builderSQLText("call public.run_query()"),
		builderSQLText("select query_to_xml('select label from entries', true, false, '')"),
	} {
		_, unknown := builderFragmentDependencies(fragment)
		if len(unknown) == 0 {
			t.Fatalf("unsupported composition acquired resolved dependencies: %+v", fragment)
		}
	}
}

func TestBuilderSQLChoiceIdentityMismatchRefuses(t *testing.T) {
	_, unknown := builderFragmentDependencies(builderSQLConcat(
		builderSQLText("select "), builderSQLAlternatives("same", "id", "label"),
		builderSQLText(" from "), builderSQLAlternatives("same", "entries", "other", "third"),
	))
	if len(unknown) == 0 {
		t.Fatal("inconsistent correlated alternatives acquired resolved dependencies")
	}
}

func TestBuilderSQLLiteralListUnits(t *testing.T) {
	for _, row := range []struct{ name, before, left, right, after string }{
		{"required_list", "s.kind in (", "'issue', 'document'", "'ask'", ")"},
		{"trailing_element", "s.kind in (", "", "'issue', ", "'ask')"},
		{"leading_element", "s.kind in ('ask'", "", ", 'issue', 'document'", ")"},
		{"required_single", "s.kind in (", "'issue'", "'document'", ")"},
	} {
		t.Run(row.name, func(t *testing.T) {
			requireBuilderSQLDependencies(t, builderSQLConcat(
				builderSQLText("select s.id from search_items s where "+row.before),
				builderSQLAlternatives("kinds", row.left, row.right), builderSQLText(row.after),
			), []Dependency{{Table: "search_items", Columns: []string{"id", "kind"}}})
		})
	}
	requireBuilderSQLDependencies(t, builderSQLConcat(
		builderSQLText("select id from entries where kind in ("), builderSQLAlternatives("list", "'issue',", "'document',"), builderSQLText("'ask')"),
	), []Dependency{{Table: "entries", Columns: []string{"id", "kind"}}})
}

func TestBuilderSQLLiteralListInvalidEmptyAndSeparatorsRefuse(t *testing.T) {
	for _, row := range []struct{ before, left, right, after string }{
		{"(", "", "'issue'", ")"},
		{"(", "", "'issue',", ")"},
		{"('ask',", "", "'issue'", ")"},
		{"(", "'issue',,", "'document',", "'ask')"},
		{"('ask'", "", ", 'issue',", ")"},
		{"('ask'", "", ", s.name", ")"},
	} {
		_, unknown := builderFragmentDependencies(builderSQLConcat(
			builderSQLText("select s.id from search_items s where s.kind in "+row.before),
			builderSQLAlternatives("kinds", row.left, row.right), builderSQLText(row.after),
		))
		if len(unknown) == 0 {
			t.Fatalf("invalid list acquired resolved dependencies: %+v", row)
		}
	}
}

func TestBuilderSQLConditionalJoinUnits(t *testing.T) {
	for _, row := range []struct {
		name, left, right string
		want              []Dependency
	}{
		{"optional", "", " join artifacts ar on ar.id=l.artifact_id", []Dependency{{Table: "artifacts", Columns: []string{"id"}}, {Table: "ranked_legs", Columns: []string{"artifact_id", "id"}}}},
		{"alternatives", " join artifacts ar on ar.id=l.artifact_id", " join projects p on p.key=l.project_key", []Dependency{{Table: "artifacts", Columns: []string{"id"}}, {Table: "projects", Columns: []string{"key"}}, {Table: "ranked_legs", Columns: []string{"artifact_id", "id", "project_key"}}}},
		{"legacy_optional", "", "join projects p on p.key=e.project_key", []Dependency{{Table: "entries", Columns: []string{"id", "project_key"}}, {Table: "projects", Columns: []string{"key"}}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			prefix := "select l.id from ranked_legs l"
			if row.name == "legacy_optional" {
				prefix = "select e.id from entries e "
			}
			requireBuilderSQLDependencies(t, builderSQLConcat(builderSQLText(prefix), builderSQLAlternatives("join", row.left, row.right)), row.want)
		})
	}
}

func TestBuilderSQLConditionalJoinKeepsLateralAndWholeRowUses(t *testing.T) {
	requireBuilderSQLDependencies(t, builderSQLConcat(
		builderSQLText("select l.*, n.id from ranked_legs l"),
		builderSQLAlternatives("join", "", " join artifacts ar on ar.id=l.artifact_id"),
		builderSQLText(" cross join lateral (select e.id from embeddings e where e.id=l.id) n"),
	), []Dependency{{Table: "artifacts", Columns: []string{"id"}}, {Table: "embeddings", Columns: []string{"id"}}, {Table: "ranked_legs", AllColumns: true}})
}

func TestBuilderSQLRecursiveDefinitionUnits(t *testing.T) {
	for _, row := range []struct {
		name, left, right string
		want              []Dependency
	}{
		{"required_forward_visibility", "selected as (select s.id from later s),", "selected as (select o.id from other o),", []Dependency{{Table: "entries", Columns: []string{"id"}}, {Table: "other", Columns: []string{"id"}}}},
		{"optional_does_not_hide_base", "", "selected as (select o.id from other o),", []Dependency{{Table: "entries", Columns: []string{"id"}}, {Table: "other", Columns: []string{"id"}}, {Table: "selected", Columns: []string{"id"}}}},
		{"legacy_required", "selected as (select id from entries),", "selected as (select id from other),", []Dependency{{Table: "entries", Columns: []string{"id"}}, {Table: "other", Columns: []string{"id"}}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			tail := " later as (select e.id from entries e) select s.id from selected s"
			if row.name == "legacy_required" {
				tail = " q as (select 1) select * from selected"
			}
			requireBuilderSQLDependencies(t, builderSQLConcat(
				builderSQLText("with recursive "), builderSQLAlternatives("definitions", row.left, row.right),
				builderSQLText(tail),
			), row.want)
		})
	}
}

func TestBuilderSQLRecursiveDefinitionKeepsNestedScopeAndJoin(t *testing.T) {
	definition := BuilderFragment{Kind: builderChoice, Identity: "definition", Parts: []BuilderFragment{
		builderSQLConcat(
			builderSQLText("selected as (with recursive walk(id) as (select l.id from ranked_legs l"),
			builderSQLAlternatives("join", "", " join artifacts ar on ar.id=l.artifact_id"),
			builderSQLText(" union all select e.id from walk w join embeddings e on e.parent_id=w.id) select w.id from walk w),"),
		),
		builderSQLText("selected as (select o.id from other o),"),
	}}
	requireBuilderSQLDependencies(t, builderSQLConcat(builderSQLText("with recursive "), definition, builderSQLText(" done as (select 1) select s.id from selected s")),
		[]Dependency{{Table: "artifacts", Columns: []string{"id"}}, {Table: "embeddings", Columns: []string{"id", "parent_id"}}, {Table: "other", Columns: []string{"id"}}, {Table: "ranked_legs", Columns: []string{"artifact_id", "id"}}})
}

func TestBuilderSQLDefinitionSeparatorsNeedRequiredAnchor(t *testing.T) {
	for _, fragment := range []BuilderFragment{
		builderSQLConcat(builderSQLText("with "), builderSQLAlternatives("definition", "", "selected as (select e.id from entries e)"), builderSQLText(" select s.id from selected s")),
		builderSQLConcat(builderSQLText("with recursive "), builderSQLAlternatives("definition", "", "selected as (select e.id from entries e),"), builderSQLText(" select s.id from selected s")),
		builderSQLConcat(builderSQLAlternatives("first", "", "select e.id from entries e"), builderSQLAlternatives("tail", "", " union all select p.key from projects p")),
	} {
		_, unknown := builderFragmentDependencies(fragment)
		if len(unknown) == 0 {
			t.Fatalf("unproved nonempty sequence acquired resolved dependencies: %+v", fragment)
		}
	}
}

func TestBuilderSQLSharedGuardEnclosesDefinitionAndUse(t *testing.T) {
	requireBuilderSQLDependencies(t, builderSQLConcat(
		builderSQLText("select p.key from projects p where exists ("),
		builderSQLAlternatives("shared", "with recursive selected as (select e.id from entries e) select s.id from selected s", "select o.id from other o"),
		builderSQLText(")"),
	), []Dependency{{Table: "entries", Columns: []string{"id"}}, {Table: "other", Columns: []string{"id"}}, {Table: "projects", Columns: []string{"key"}}})
	requireBuilderSQLDependencies(t, builderSQLConcat(
		builderSQLAlternatives("definition", "", "with recursive selected as (select e.id from entries e) "),
		builderSQLText("select s.id from selected s"),
	), []Dependency{{Table: "entries", Columns: []string{"id"}}, {Table: "selected", Columns: []string{"id"}}})
}

func TestBuilderSQLLiteralListIndependentOptionalElements(t *testing.T) {
	parts := []BuilderFragment{builderSQLText("select s.id from search_items s where s.kind in ('issue'")}
	for index := range 24 {
		parts = append(parts, builderSQLAlternatives(fmt.Sprintf("kind%d", index), "", fmt.Sprintf(", 'kind%d'", index)))
	}
	parts = append(parts, builderSQLText(")"))
	requireBuilderSQLDependencies(t, builderSQLConcat(parts...), []Dependency{{Table: "search_items", Columns: []string{"id", "kind"}}})
}

func TestBuilderSQLLiteralListPredicateUnits(t *testing.T) {
	kinds := builderSQLConcat(builderSQLText("(s.kind in ("), builderSQLAlternatives("kinds", "'issue'", "'document'"), builderSQLText(")) is true and "))
	prefix := BuilderFragment{Kind: builderChoice, Identity: "filter", Parts: []BuilderFragment{builderSQLText(""), kinds}}
	requireBuilderSQLDependencies(t, builderSQLConcat(
		builderSQLText("select s.id from search_items s where "), prefix, builderSQLText("s.name <> ''"),
	), []Dependency{{Table: "search_items", Columns: []string{"id", "kind", "name"}}})
	requireBuilderSQLDependencies(t, builderSQLConcat(
		builderSQLText("select s.id from search_items s where true"),
		BuilderFragment{Kind: builderChoice, Identity: "filter", Parts: []BuilderFragment{
			builderSQLText(""),
			builderSQLConcat(builderSQLText(" and s.kind in ("), builderSQLAlternatives("kinds", "'issue', 'document'", "'ask'"), builderSQLText(")")),
		}},
	), []Dependency{{Table: "search_items", Columns: []string{"id", "kind"}}})
}

func TestBuilderSQLConditionalJoinScopeFalsifiers(t *testing.T) {
	for _, fragment := range []BuilderFragment{
		builderSQLConcat(builderSQLText("select p.key from projects p where exists (select e.id from entries e"), builderSQLAlternatives("join", "", " join artifacts p on p.id=e.artifact_id"), builderSQLText(" where p.key<> '')")),
		builderSQLConcat(builderSQLText("with selected as (select a.id from artifacts a) select e.id from entries e"), builderSQLAlternatives("join", "", " join selected s on s.id=e.artifact_id")),
		builderSQLConcat(builderSQLText("select e.id from entries e"), builderSQLAlternatives("join", "", " join artifacts ar on ar.id=e.artifact_id"), builderSQLText(" and e.label<>''")),
		builderSQLConcat(builderSQLText("select e.id from entries e"), builderSQLAlternatives("join", "", " join artifacts ar using (id)")),
		builderSQLConcat(builderSQLText("select e.id from entries e"), builderSQLAlternatives("join", "", " join (select a.id from artifacts a) ar on ar.id=e.artifact_id")),
	} {
		_, unknown := builderFragmentDependencies(fragment)
		if len(unknown) == 0 {
			t.Fatalf("unsupported JOIN scope acquired resolved dependencies: %+v", fragment)
		}
	}
}

func TestBuilderSQLRecursiveOptionalDefinitionSiblingUsesBase(t *testing.T) {
	requireBuilderSQLDependencies(t, builderSQLConcat(
		builderSQLText("with recursive "),
		builderSQLAlternatives("definition", "", "selected as (select o.id from other o),"),
		builderSQLText(" before as (select s.id from selected s) select b.id from before b"),
	), []Dependency{{Table: "other", Columns: []string{"id"}}, {Table: "selected", Columns: []string{"id"}}})
}

func TestBuilderSQLUnqualifiedLocalColumnsRemainConservative(t *testing.T) {
	requireBuilderSQLDependencies(t, builderSQLConcat(
		builderSQLText("select p.key from projects p where exists ("),
		builderSQLAlternatives("local", "select id from entries", "select id from other"),
		builderSQLText(")"),
	), []Dependency{{Table: "entries", Columns: []string{"id"}}, {Table: "other", Columns: []string{"id"}}, {Table: "projects", Columns: []string{"id", "key"}}})
}

func TestBuilderSQLRequiredQueryAndIndependentUnionTails(t *testing.T) {
	parts := []BuilderFragment{builderSQLText("select e.id from entries e")}
	want := []Dependency{{Table: "entries", Columns: []string{"id"}}}
	for index := range 24 {
		table := fmt.Sprintf("candidate_%02d", index)
		parts = append(parts, builderSQLAlternatives(fmt.Sprintf("tail%d", index), "", " union all select c.label from "+table+" c"))
		want = append(want, Dependency{Table: table, Columns: []string{"label"}})
	}
	slices.SortFunc(want, func(a, b Dependency) int { return strings.Compare(a.Table, b.Table) })
	requireBuilderSQLDependencies(t, builderSQLConcat(parts...), want)
}

func TestBuilderSQLRecursiveRequiredCTEAndIndependentGroups(t *testing.T) {
	parts := []BuilderFragment{builderSQLText("with recursive ")}
	want := []Dependency{{Table: "entries", Columns: []string{"id"}}}
	for index := range 24 {
		table := fmt.Sprintf("candidate_%02d", index)
		definition := fmt.Sprintf("c%d as (select c.label from %s c), d%d as (select label from c%d),", index, table, index, index)
		parts = append(parts, builderSQLAlternatives(fmt.Sprintf("group%d", index), "", definition))
		want = append(want, Dependency{Table: table, Columns: []string{"label"}})
	}
	parts = append(parts, builderSQLText(" required as (select e.id from entries e) select r.id from required r"))
	slices.SortFunc(want, func(a, b Dependency) int { return strings.Compare(a.Table, b.Table) })
	requireBuilderSQLDependencies(t, builderSQLConcat(parts...), want)
}

func TestBuilderSQLRecursiveDefinitionOutputIntersection(t *testing.T) {
	requireBuilderSQLDependencies(t, builderSQLConcat(
		builderSQLText("select p.key from projects p where exists (with recursive "),
		builderSQLAlternatives("definition", "selected as (select o.id as name from other o),", "selected as (select e.id from entries e),"),
		builderSQLText(" done as (select 1) select name from selected)"),
	), []Dependency{{Table: "entries", Columns: []string{"id"}}, {Table: "other", Columns: []string{"id"}}, {Table: "projects", Columns: []string{"key", "name"}}})
}

func TestBuilderSQLRecursiveAndNonrecursiveSiblingVisibility(t *testing.T) {
	for _, recursive := range []bool{false, true} {
		prefix := "with "
		want := []Dependency{{Table: "entries", Columns: []string{"id"}}, {Table: "other", Columns: []string{"id"}}}
		if recursive {
			prefix += "recursive "
		} else {
			want = append(want, Dependency{Table: "later", Columns: []string{"id"}})
		}
		slices.SortFunc(want, func(a, b Dependency) int { return strings.Compare(a.Table, b.Table) })
		requireBuilderSQLDependencies(t, builderSQLConcat(
			builderSQLText(prefix),
			builderSQLAlternatives("definition", "selected as (select s.id from later s),", "selected as (select o.id from other o),"),
			builderSQLText(" later as (select e.id from entries e) select s.id from selected s"),
		), want)
	}
}

func TestBuilderSQLSourceOwnJoinFitsEnclosingCTEsAndSiblingAlias(t *testing.T) {
	ownJoin := builderSQLAlternatives("own", "", "\n    join artifacts ar on ar.id = l.artifact_id")
	requireBuilderSQLDependencies(t, builderSQLConcat(
		builderSQLText("with recursive ranked_legs as (select e.id, e.artifact_id from entries e), own_fit as (with recursive walk(id) as (select l.id from ranked_legs l"),
		ownJoin,
		builderSQLText(" union all select l.id from walk w join ranked_legs l on l.id=w.id"),
		ownJoin,
		builderSQLText(") select w.id from walk w), own_rows as (select l.id, n.id as window_id from own_fit l"),
		ownJoin,
		builderSQLText(" cross join lateral (select c.id from embeddings c where c.id=ar.ref_key) n), snippets as (select ar.name from artifacts ar) select r.id from own_rows r"),
	), []Dependency{{Table: "artifacts", Columns: []string{"id", "name", "ref_key"}}, {Table: "embeddings", Columns: []string{"id"}}, {Table: "entries", Columns: []string{"artifact_id", "id"}}})
}
