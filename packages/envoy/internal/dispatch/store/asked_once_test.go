package store

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// askedAtEachRowKnown are the texts that may ask at each row, each with the bound of its rows.
var askedAtEachRowKnown = map[string]string{
	"function dispatch_search_coverage_facts()": "one row for each live agent session of the roster",
}

func visitSQL(message protoreflect.Message, above []protoreflect.Message, visit func(protoreflect.Message, []protoreflect.Message)) {
	visit(message, above)
	above = append(slices.Clip(above), message)
	message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		switch {
		case field.Message() == nil:
		case field.IsList():
			for i := range value.List().Len() {
				visitSQL(value.List().Get(i).Message(), above, visit)
			}
		default:
			visitSQL(value.Message(), above, visit)
		}
		return true
	})
}

// readsOneRow is whether a select reads no table, so that each of its columns is computed once.
func readsOneRow(read *pg_query.SelectStmt) bool {
	return read != nil && read.Op == pg_query.SetOperation_SETOP_NONE && len(read.ValuesLists) < 2 &&
		!slices.ContainsFunc(read.FromClause, func(from *pg_query.Node) bool {
			return !readsOneRow(from.GetRangeSubselect().GetSubquery().GetSelectStmt())
		})
}

// namesAnOuterRow is whether a select without a table names a column of a row: that row is then the outer query's.
func namesAnOuterRow(read *pg_query.SelectStmt) bool {
	named := false
	visitSQL(read.ProtoReflect(), nil, func(message protoreflect.Message, _ []protoreflect.Message) {
		column, ok := message.Interface().(*pg_query.ColumnRef)
		named = named || ok && len(column.Fields) > 1
	})
	return len(read.FromClause) == 0 && named
}

// askedAtEachRow returns the text around each call of a function of names that Postgres makes at each row that a
// statement of sql reads. A call in a scalar subquery of its own runs once. One in a subquery of FROM, or in a WITH that
// is named once and not materialized, does not: Postgres puts it into the outer query wherever that query uses it. The
// bare argument of unnest or generate_series counts too: Postgres runs it once more while it plans, to estimate the rows.
func askedAtEachRow(sql string, names []string) ([]string, error) {
	tree, err := pgquery.Parse(sql)
	if err != nil {
		return nil, err
	}
	uses := map[string]int{}
	visitSQL(tree.ProtoReflect(), nil, func(message protoreflect.Message, _ []protoreflect.Message) {
		if table, ok := message.Interface().(*pg_query.RangeVar); ok && table.Schemaname == "" {
			uses[table.Relname]++
		}
	})
	var atEachRow func(above []protoreflect.Message) bool
	usedAtEachRow := func(name string) bool {
		used := false
		visitSQL(tree.ProtoReflect(), nil, func(message protoreflect.Message, above []protoreflect.Message) {
			column, ok := message.Interface().(*pg_query.ColumnRef)
			used = used || ok && len(column.Fields) > 1 && column.Fields[0].GetString_().GetSval() == name && atEachRow(above)
		})
		return used
	}
	atEachRow = func(above []protoreflect.Message) bool {
		scanned, computed := false, (*pg_query.SelectStmt)(nil)
		for _, message := range slices.Backward(above) {
			switch holder := message.Interface().(type) {
			case *pg_query.FuncCall:
				if computed == nil && slices.Contains([]string{"unnest", "generate_series"}, holder.Funcname[len(holder.Funcname)-1].GetString_().GetSval()) {
					return true
				}
			case *pg_query.RangeFunction:
				scanned = true
			case *pg_query.UpdateStmt, *pg_query.DeleteStmt:
				return true
			case *pg_query.SelectStmt:
				if computed != nil && computed.Op == pg_query.SetOperation_SETOP_NONE && holder.Op != pg_query.SetOperation_SETOP_NONE {
					return false
				}
				if !readsOneRow(holder) && !scanned {
					return true
				}
				scanned, computed = false, holder
			case *pg_query.SubLink:
				if computed != nil && !namesAnOuterRow(computed) {
					return false
				}
			case *pg_query.RangeSubselect:
				if computed != nil && (computed.LimitCount != nil || computed.LimitOffset != nil) {
					return false
				}
				if usedAtEachRow(holder.Alias.GetAliasname()) {
					return true
				}
			case *pg_query.CommonTableExpr:
				inlined := holder.Ctematerialized == pg_query.CTEMaterialize_CTEMaterializeNever ||
					holder.Ctematerialized == pg_query.CTEMaterialize_CTEMaterializeDefault && uses[holder.Ctename] == 1
				if !inlined {
					return false
				}
				if usedAtEachRow(holder.Ctename) {
					return true
				}
			}
		}
		return false
	}
	var asked []string
	visitSQL(tree.ProtoReflect(), nil, func(message protoreflect.Message, above []protoreflect.Message) {
		call, ok := message.Interface().(*pg_query.FuncCall)
		if !ok || !slices.Contains(names, call.Funcname[len(call.Funcname)-1].GetString_().GetSval()) || !atEachRow(above) {
			return
		}
		at := int(call.Location)
		asked = append(asked, strings.Join(strings.Fields(sql[max(0, at-60):min(len(sql), at+60)]), " "))
	})
	return asked, nil
}

var (
	plpgsqlAssignment = regexp.MustCompile(`^\s*[\w."\[\]]+\s*:?=\s*`)
	plpgsqlRowType    = regexp.MustCompile(`[\w.]+%rowtype`)
)

// plpgsqlStatements returns the statements of a PL/pgSQL function, with each expression as a select of it.
func plpgsqlStatements(definition string) ([]string, error) {
	// The parser has no catalog, so it knows no column of a row type.
	tree, err := pgquery.ParsePlPgSqlToJSON(plpgsqlRowType.ReplaceAllString(definition, "record"))
	if err != nil {
		return nil, err
	}
	var parsed any
	if err := json.Unmarshal([]byte(tree), &parsed); err != nil {
		return nil, err
	}
	var statements []string
	var collect func(any)
	collect = func(value any) {
		switch value := value.(type) {
		case []any:
			for _, each := range value {
				collect(each)
			}
		case map[string]any:
			if query, ok := value["query"].(string); ok {
				if _, err := pgquery.Parse(query); err != nil {
					query = "select " + plpgsqlAssignment.ReplaceAllString(query, "")
				}
				statements = append(statements, query)
			}
			for _, each := range value {
				collect(each)
			}
		}
	}
	collect(parsed)
	return statements, nil
}

func TestPoliciesViewsAndFunctionsAskForTheViewerOnce(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	type asking struct{ Name, Kind, Text string }
	collect := func(query string) []asking {
		t.Helper()
		rows, err := database.Pool.Query(t.Context(), query)
		if err != nil {
			t.Fatal(err)
		}
		found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[asking])
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	// A function that runs as its owner is never inlined, and each of these reads a table of its own.
	var names []string
	for _, function := range collect(`select proname, '', '' from pg_proc where pronamespace = 'public'::regnamespace
			and prosecdef and pronargs = 0 and prorettype <> 'trigger'::regtype order by proname`) {
		names = append(names, function.Name)
	}
	if !slices.Contains(names, "dispatch_viewer_projects") || !slices.Contains(names, viewerClosedRepositories) {
		t.Fatalf("the functions to look for are %v, without those that this test is for", names)
	}
	known, judged := map[string]bool{}, map[string]int{}
	for _, held := range append(collect(`
			select 'policy ' || policyname || ' on ' || tablename, 'policy', 'select from checked where (' || coalesce(qual, 'true') || ') and (' || coalesce(with_check, 'true') || ')' from pg_policies
			union all select 'view ' || oid::regclass::text, 'view', pg_get_viewdef(oid) from pg_class
				where relkind in ('v', 'm') and relnamespace = 'public'::regnamespace
			union all select 'function ' || p.oid::regprocedure::text, l.lanname,
				case l.lanname when 'plpgsql' then pg_get_functiondef(p.oid) else coalesce(pg_get_function_sqlbody(p.oid), p.prosrc) end
				from pg_proc p join pg_language l on l.oid = p.prolang
				where p.pronamespace = 'public'::regnamespace and l.lanname in ('sql', 'plpgsql')
			order by 1`), asking{"pullRequestSightQuery", "owner read", pullRequestSightQuery()}) {
		if !slices.ContainsFunc(names, func(name string) bool { return strings.Contains(held.Text, name+"()") }) {
			continue
		}
		statements := []string{held.Text}
		if held.Kind == "plpgsql" {
			var err error
			if statements, err = plpgsqlStatements(held.Text); err != nil {
				t.Errorf("%s: %v", held.Name, err)
				continue
			}
		}
		judged[held.Kind]++
		for _, statement := range statements {
			asked, err := askedAtEachRow(statement, names)
			if err != nil {
				t.Errorf("%s: %v in %s", held.Name, err, statement)
			}
			if _, listed := askedAtEachRowKnown[held.Name]; listed && len(asked) > 0 {
				known[held.Name] = true
				continue
			}
			for _, call := range asked {
				t.Errorf("%s asks at each row it reads, or once more while it is planned, so write the call as (select …), here: %s", held.Name, call)
			}
		}
	}
	for name, bound := range askedAtEachRowKnown {
		if !known[name] {
			t.Errorf("%s (%s) no longer asks at each row, so take it from askedAtEachRowKnown", name, bound)
		}
	}
	for _, kind := range []string{"policy", "sql", "plpgsql", "owner read"} {
		if judged[kind] == 0 {
			t.Errorf("no %s that names one of the functions was read", kind)
		}
	}
	t.Logf("read %s", fmt.Sprint(judged))
}

func TestTheCallsThatPostgresMakesAtEachRowAreFound(t *testing.T) {
	t.Parallel()
	names := []string{"asked"}
	for _, test := range []struct {
		name, sql string
		calls     int
	}{
		{"a condition", "select from t where not (t.key = any(public.asked()))", 1},
		{"a column", "select t.key = any(asked()) from t", 1},
		{"a scalar subquery", "select from t where t.key = any((select asked())::text[])", 0},
		{"a scalar subquery that names the row", "select from t where (select t.key = any(asked()))", 1},
		{"no table", "select asked()", 0},
		{"a function scan", "select from asked() t(key)", 0},
		{"the bare argument of a function scan", "select from unnest(asked()) t(key)", 1},
		{"the bare argument in a column", "select from t where t.key in (select unnest(asked()))", 1},
		{"a scalar subquery as the argument of a function scan", "select from unnest((select asked())) t(key)", 0},
		{"a subquery of from", "select from t cross join (select asked() as keys) v where t.key = any(v.keys)", 1},
		{"a subquery of from that is held", "select from t cross join (select asked() as keys offset 0) v where t.key = any(v.keys)", 0},
		{"a subquery of from beside no table", "select v.keys from (select asked() as keys) v", 0},
		{"a subquery of from that a nested read uses", "select (select count(*) from t where t.key = any(v.keys)) from (select asked() as keys) v", 1},
		{"with, named once", "with v as (select asked() as keys) select from t cross join v where t.key = any(v.keys)", 1},
		{"with, named twice", "with v as (select asked() as keys) select from t, v join v again on true", 0},
		{"with, named once and materialized", "with v as materialized (select asked() as keys) select from t cross join v", 0},
		{"with, named twice and not materialized", "with v as not materialized (select asked() as keys) select from t, v join v again on true", 1},
		{"an arm of a union", "select key from t union all select asked()", 0},
		{"a condition in an arm of a union", "select key from t where key = any(asked()) union all select key from t", 1},
		{"an update", "update t set seen = true where key = any(asked())", 1},
		{"a delete", "delete from t where key = any((select asked())::text[])", 0},
	} {
		asked, err := askedAtEachRow(test.sql, names)
		if err != nil || len(asked) != test.calls {
			t.Errorf("%s: found %q (%v), want %d", test.name, asked, err, test.calls)
		}
	}
	statements, err := plpgsqlStatements(`create function public.held() returns boolean language plpgsql as $$
		declare found boolean;
		begin
			if exists (select from t where key = any(asked())) then return false; end if;
			found := asked() is null;
			return found;
		end $$`)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	for _, statement := range statements {
		asked, err := askedAtEachRow(statement, names)
		if err != nil {
			t.Errorf("%s: %v", statement, err)
		}
		calls += len(asked)
	}
	if calls != 1 {
		t.Errorf("found %d calls at each row in the PL/pgSQL statements %q, want the one of the first", calls, statements)
	}
}
