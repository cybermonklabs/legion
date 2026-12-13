package store_test

//ci:reads packages/envoy/**/*.go !**/*_test.go `packages/envoy/internal/dispatch/sourcetest/source.go#ScanModuleSources` supplies the same module reader as API's row-project inventories
//ci:reads packages/envoy/**/*.sql `packages/envoy/internal/dispatch/sourcetest/sql.go#SQLFiles` reads the module's non-migration SQL

import (
	"context"
	"go/ast"
	"iter"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/sourcetest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var followedBaseColumns = map[string][]string{
	"issues":    {"key", "project_key"},
	"artifacts": {"issue_key", "project_key", "session_id", "slug", "ref_key"},
	"comments":  {"issue_key", "artifact_id"},
	"asks":      {"issue_key", "artifact_id", "block_artifact_id"},
	"messages":  {"issue_key", "source_project"}, "check_results": {"issue_key", "check_issue_key"},
	"events": {"project_key", "issue_key", "artifact_id", "type", "payload"}, "going_requests": {"project"},
	"document_blocks": {"artifact_id", "node_id"},
}

var sourceInventoryConstants = sync.OnceValues(func() (map[string]string, error) {
	sources, err := sourcetest.CachedModuleSources()
	if err != nil {
		return nil, err
	}
	return sourcetest.StringConstants(sources)
})

func sourceInventoryStatements(t *testing.T) iter.Seq[sourcetest.Statement] {
	t.Helper()
	constants, err := sourceInventoryConstants()
	if err != nil {
		t.Fatal(err)
	}
	return func(yield func(sourcetest.Statement) bool) {
		for _, source := range sourcetest.ModuleSources(t) {
			for _, statement := range sourcetest.GoStatements([]sourcetest.Source{source}, constants) {
				statement.Path = strings.TrimPrefix(filepath.ToSlash(statement.Path), sourcetest.ModuleRoot+"/")
				if !yield(statement) {
					return
				}
			}
		}
		for _, statement := range sourcetest.SQLFiles(t, sourcetest.ModuleRoot, false) {
			statement.Path = strings.TrimPrefix(filepath.ToSlash(statement.Path), sourcetest.ModuleRoot+"/")
			if !yield(statement) {
				return
			}
		}
	}
}
func sourceInventoryControl(t *testing.T, name string, judge func(sourcetest.Statement) []string) {
	t.Helper()
	source := sourcetest.ParseFixture(t, filepath.Join("testdata", "rule_project", "source_controls.go.txt"))
	constants, err := sourcetest.StringConstants([]sourcetest.Source{source})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, statement := range sourcetest.GoStatements([]sourcetest.Source{source}, constants) {
		if statement.Function == name {
			found = true
			sourcetest.RequireControl(t, name, judge(statement))
		}
	}
	if !found {
		t.Fatalf("no control %s", name)
	}
}
func sourceInventoryProblems(t *testing.T, problems []string) {
	t.Helper()
	slices.Sort(problems)
	for _, problem := range slices.Compact(problems) {
		t.Error(problem)
	}
}

func followedWriteProblems(s sourcetest.Statement) []string {
	updates, err := sourcetest.Updates(s.SQL)
	if err != nil {
		return []string{s.Site() + ": cannot lex an UPDATE string: " + err.Error()}
	}
	var problems []string
	for _, update := range updates {
		for _, column := range update.Columns {
			if slices.Contains(followedBaseColumns[update.Table], column) {
				problems = append(problems, s.Site()+": production update of followed column "+update.Table+"."+column)
			}
		}
		if update.Unknown && followedBaseColumns[update.Table] != nil && !(s.Path == "internal/dispatch/api/issue_patch.go" && s.Function == "writeIssue") {
			problems = append(problems, s.Site()+": unreadable SET target on followed table "+update.Table)
		}
	}
	return problems
}

// writeIssue alone builds SET targets through its local set closure and its sets slice. Read
// each append and every call's literal column; a new runtime target is not an exemption.
func dynamicIssueUpdateProblems(source sourcetest.Source, constants map[string]string) []string {
	var problems []string
	for _, declaration := range source.File.Decls {
		fn, ok := declaration.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "writeIssue" {
			continue
		}
		var setter *ast.FuncLit
		var parameter string
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			assignment, ok := node.(*ast.AssignStmt)
			if !ok || len(assignment.Lhs) != 1 || len(assignment.Rhs) != 1 {
				return true
			}
			name, ok := assignment.Lhs[0].(*ast.Ident)
			if !ok || name.Name != "set" {
				return true
			}
			setter, _ = assignment.Rhs[0].(*ast.FuncLit)
			if setter != nil && len(setter.Type.Params.List) > 0 && len(setter.Type.Params.List[0].Names) > 0 {
				parameter = setter.Type.Params.List[0].Names[0].Name
			}
			return true
		})
		if setter == nil || parameter == "" {
			return []string{source.Path + ": writeIssue's reviewed literal-target setter is missing"}
		}
		var targets []string
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			name, ok := call.Fun.(*ast.Ident)
			if !ok || name.Name != "set" {
				return true
			}
			if len(call.Args) == 0 {
				problems = append(problems, source.Path+": set has no column")
				return true
			}
			target, known := sourcetest.LiteralText(call.Args[0], source.File.Name.Name, constants)
			if !known {
				problems = append(problems, source.Path+": writeIssue has a nonliteral SET target")
			} else {
				targets = append(targets, target)
			}
			return true
		})
		check := func(expression ast.Expr, environment map[string]string) {
			text, known := sourcetest.LiteralText(expression, source.File.Name.Name, environment)
			if !known {
				problems = append(problems, source.Path+": a sets append has no readable target")
				return
			}
			problems = append(problems, followedWriteProblems(sourcetest.Statement{Path: source.Path, Function: "writeIssue SET append", SQL: "update issues set " + text})...)
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || len(call.Args) < 2 {
				return true
			}
			name, ok := call.Fun.(*ast.Ident)
			if !ok || name.Name != "append" {
				return true
			}
			list, ok := call.Args[0].(*ast.Ident)
			if !ok || list.Name != "sets" {
				return true
			}
			inSetter := call.Pos() >= setter.Pos() && call.End() <= setter.End()
			for _, expression := range call.Args[1:] {
				if inSetter {
					for _, target := range targets {
						environment := maps.Clone(constants)
						environment[source.File.Name.Name+"."+parameter] = target
						check(expression, environment)
					}
				} else {
					check(expression, constants)
				}
			}
			return true
		})
	}
	return problems
}

func copiedTablesForInventory(t *testing.T, database *store.Store) map[string]bool {
	t.Helper()
	class := map[string]bool{"priority_members": true, "issues": true}
	rows, err := database.Pool.Query(context.Background(), `select distinct tablename from pg_policies where schemaname='public' and tablename<>'pull_request_link_reads' and (coalesce(qual,'') ~ 'dispatch_(issue|artifact|ask|comment|message|event|going_request|embedding|node|tuple_end|ref|workflow|priority|check_result|pull_request|issue_or_document).*visible' or tablename='priority_members') union select c.relname::text from pg_class c join pg_attribute a on a.attrelid=c.oid where c.relnamespace='public'::regnamespace and not a.attisdropped and a.attname in ('rule_project','target_rule_project','from_rule_project','to_rule_project','rule_projects')`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			t.Fatal(err)
		}
		class[table] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return class
}

func TestEachRowHoldsTheProjectItsRuleReads(t *testing.T) {
	t.Parallel()
	t.Run("no_production_write_changes_a_followed_column", func(t *testing.T) {
		sourceInventoryControl(t, "changesBlockAddress", followedWriteProblems)
		constants, err := sourceInventoryConstants()
		if err != nil {
			t.Fatal(err)
		}
		control := sourcetest.ParseFixture(t, filepath.Join("testdata", "rule_project", "dynamic_followed_column.go.txt"))
		sourcetest.RequireControl(t, "followed column through writeIssue's setter", dynamicIssueUpdateProblems(control, constants))
		for _, source := range sourcetest.ModuleSources(t) {
			if strings.HasSuffix(source.Path, "/api/issue_patch.go") {
				sourceInventoryProblems(t, dynamicIssueUpdateProblems(source, constants))
			}
		}
		for statement := range sourceInventoryStatements(t) {
			sourceInventoryProblems(t, followedWriteProblems(statement))
		}
	})
	t.Run("every_copy_into_a_copied_table_names_its_columns", func(t *testing.T) {
		database := store.OpenMigratedForTest(t)
		class := copiedTablesForInventory(t, database)
		judge := func(s sourcetest.Statement) []string { return copyColumnProblems(s, class) }
		sourceInventoryControl(t, "copiesWithoutColumns", judge)
		for statement := range sourceInventoryStatements(t) {
			sourceInventoryProblems(t, judge(statement))
		}
		source := sourcetest.ParseFixture(t, filepath.Join("testdata", "rule_project", "copy_from.go.txt"))
		sourcetest.RequireControl(t, "CopyFrom with an empty column list", copyFromProblems(source, class))
		declarations := map[string]ast.Expr{}
		for _, file := range sourcetest.ModuleSources(t) {
			for _, decl := range file.File.Decls {
				general, ok := decl.(*ast.GenDecl)
				if !ok {
					continue
				}
				for _, spec := range general.Specs {
					value, ok := spec.(*ast.ValueSpec)
					if !ok || len(value.Values) != len(value.Names) {
						continue
					}
					for index, name := range value.Names {
						declarations[filepath.Dir(file.Path)+"."+name.Name] = value.Values[index]
					}
				}
			}
		}
		for _, source := range sourcetest.ModuleSources(t) {
			sourceInventoryProblems(t, copyFromProblems(source, class, declarations))
		}
	})
	t.Run("every_multi_row_write_of_a_cascade_table_is_ordered", func(t *testing.T) {
		database := store.OpenMigratedForTest(t)
		walk, inputs := sourcetest.RuleKeys(t, database.Pool)
		keys := sourcetest.PrimaryKeys(t, database.Pool)
		class := copiedTablesForInventory(t, database)
		var built []sourcetest.Statement
		reasons := map[string]string{}
		for _, statement := range store.RuleProjectRenameStatementsForTest() {
			step := sourcetest.Statement{Path: "internal/dispatch/store/repo_rename_pass.go", Function: "repoRenameLines", Value: statement.Table + " " + statement.Kind, SQL: statement.SQL}
			built = append(built, step)
			reasons[step.SQL] = statement.Reason
		}
		statements := func(yield func(sourcetest.Statement) bool) {
			for statement := range sourceInventoryStatements(t) {
				if !yield(statement) {
					return
				}
			}
			for _, statement := range built {
				if !yield(statement) {
					return
				}
			}
		}
		cascade, derivation := sourcetest.CascadeTables(t, database.Pool, statements)
		t.Logf("cascade tables derived from %s", derivation)
		tables := map[string]bool{}
		for table, why := range cascade {
			tables[table] = true
			t.Logf("cascade table %s: %s", table, why)
		}
		sourceInventoryControl(t, "unorderedOwedRows", func(s sourcetest.Statement) []string {
			return sourcetest.OrderedWriteProblems(s, tables, keys)
		})
		kinds := map[string]bool{}
		for _, step := range built {
			sourceInventoryProblems(t, followedWriteProblems(step))
			sourceInventoryProblems(t, sourcetest.WalkUpdateProblems(step, class, walk, inputs))
			problems := sourcetest.OrderedWriteProblems(step, tables, keys)
			reason := reasons[step.SQL]
			if !strings.HasPrefix(step.Value, "pull_request_reads_owed ") || reason == "" {
				sourceInventoryProblems(t, problems)
				continue
			}
			// Section 5 keeps the collisions delete and the nameWrite update of
			// pull_request_reads_owed as they are, for the reason the store gives each.
			kind := strings.TrimPrefix(step.Value, "pull_request_reads_owed ")
			if kinds[kind] || (kind != "delete" && kind != "update") {
				t.Errorf("unexpected reviewed owed rename step %s: %s", step.Value, step.SQL)
			}
			kinds[kind] = true
			t.Logf("reviewed rename exception %s (%s): %s; unordered as built: %v", step.Value, reason, step.SQL, problems)
		}
		if len(kinds) != 2 {
			t.Errorf("the reviewed owed rename steps are %v, want exactly collisions' delete and nameWrite's update", kinds)
		}
	})
}
func copyColumnProblems(s sourcetest.Statement, class map[string]bool) []string {
	if !regexp.MustCompile(`(?i)\bcopy\b`).MatchString(s.SQL) {
		return nil
	}
	tree, err := sourcetest.ParseSQL(s.SQL)
	if err != nil {
		return nil
	}
	var p []string
	for _, w := range sourcetest.Writes(tree) {
		if w.Kind == "copy" && class[w.Table] && len(w.Columns) == 0 {
			p = append(p, s.Site()+": COPY FROM "+w.Table+" names no columns")
		}
	}
	return p
}
func copyFromProblems(source sourcetest.Source, class map[string]bool, declarations ...map[string]ast.Expr) []string {
	var problems []string
	known := map[string]ast.Expr{}
	if len(declarations) > 0 {
		known = declarations[0]
	}
	var literalList func(ast.Expr, map[*ast.Object]bool) ([]string, bool)
	literalList = func(expression ast.Expr, active map[*ast.Object]bool) ([]string, bool) {
		switch expression := expression.(type) {
		case *ast.CompositeLit:
			var columns []string
			for _, element := range expression.Elts {
				literal, ok := element.(*ast.BasicLit)
				if !ok {
					return nil, false
				}
				column, err := strconv.Unquote(literal.Value)
				if err != nil || column == "" {
					return nil, false
				}
				columns = append(columns, column)
			}
			return columns, true
		case *ast.Ident:
			if expression.Name == "nil" {
				return nil, true
			}
			if expression.Obj == nil {
				if value := known[filepath.Dir(source.Path)+"."+expression.Name]; value != nil {
					return literalList(value, active)
				}
				return nil, false
			}
			if active[expression.Obj] {
				return nil, false
			}
			active[expression.Obj] = true
			defer delete(active, expression.Obj)
			switch declaration := expression.Obj.Decl.(type) {
			case *ast.ValueSpec:
				if len(declaration.Values) == 0 {
					return nil, true
				}
				for index, name := range declaration.Names {
					if name.Name == expression.Name && index < len(declaration.Values) {
						return literalList(declaration.Values[index], active)
					}
				}
			case *ast.AssignStmt:
				for index, left := range declaration.Lhs {
					if name, ok := left.(*ast.Ident); ok && name.Name == expression.Name && index < len(declaration.Rhs) {
						return literalList(declaration.Rhs[index], active)
					}
				}
			}
		case *ast.CallExpr:
			if fun, ok := expression.Fun.(*ast.SelectorExpr); ok && fun.Sel.Name == "Clone" && len(expression.Args) == 1 {
				return literalList(expression.Args[0], active)
			}
			if fun, ok := expression.Fun.(*ast.Ident); ok && fun.Name == "append" && len(expression.Args) > 0 {
				columns, ok := literalList(expression.Args[0], active)
				if !ok {
					return nil, false
				}
				for _, argument := range expression.Args[1:] {
					if expression.Ellipsis.IsValid() {
						more, ok := literalList(argument, active)
						if !ok {
							return nil, false
						}
						columns = append(columns, more...)
					} else {
						literal, ok := argument.(*ast.BasicLit)
						if !ok {
							return nil, false
						}
						column, err := strconv.Unquote(literal.Value)
						if err != nil || column == "" {
							return nil, false
						}
						columns = append(columns, column)
					}
				}
				return columns, true
			}
		}
		return nil, false
	}
	for _, declaration := range source.File.Decls {
		fn, ok := declaration.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			tableAt, columnsAt := -1, -1
			switch fun := call.Fun.(type) {
			case *ast.SelectorExpr:
				if fun.Sel.Name == "CopyFrom" {
					tableAt, columnsAt = 1, 2
				}
			case *ast.Ident:
				if source.File.Name.Name == "legionbench" && fun.Name == "copyRows" {
					tableAt, columnsAt = 2, 3
				}
			}
			if tableAt < 0 {
				return true
			}
			site := source.Path + " " + sourcetest.FunctionName(fn)
			if len(call.Args) <= columnsAt {
				problems = append(problems, site+": CopyFrom has no readable table/columns")
				return true
			}
			tableExpression := call.Args[tableAt]
			if composite, ok := tableExpression.(*ast.CompositeLit); ok && len(composite.Elts) > 0 {
				tableExpression = composite.Elts[len(composite.Elts)-1]
			}
			tableParameter, tableForwarded := tableExpression.(*ast.Ident)
			columnParameter, columnForwarded := call.Args[columnsAt].(*ast.Ident)
			forwarder := (fn.Name.Name == "CopyFrom" && strings.HasSuffix(source.Path, "/internal/dispatch/store/pool.go")) || (fn.Name.Name == "copyRows" && strings.HasSuffix(source.Path, "/internal/dispatch/legion/legionbench/infra.go"))
			if forwarder && tableForwarded && columnForwarded && tableParameter.Name == "table" && columnParameter.Name == "columns" {
				return true
			} // all callers, including copyRows, are read here
			literal, ok := tableExpression.(*ast.BasicLit)
			if !ok {
				problems = append(problems, site+": CopyFrom table is not a readable literal or the listed forwarding helper")
				return true
			}
			table, err := strconv.Unquote(literal.Value)
			if err != nil {
				problems = append(problems, site+": CopyFrom table is unreadable")
				return true
			}
			if !class[table] {
				return true
			}
			columns, known := literalList(call.Args[columnsAt], map[*ast.Object]bool{})
			if !known || len(columns) == 0 {
				problems = append(problems, site+": CopyFrom into "+table+" has an empty or nonliteral column list")
			}
			return true
		})
	}
	return problems
}

var memberWriterReasons = map[string]string{
	"priority_members_recompute":     "SECURITY DEFINER upkeep called by the issues/priority_tuples triggers and system FillPriorityMembers",
	"issues_priority_members_delete": "SECURITY DEFINER deferred trigger removing deleted issues' priority_members rows (20261206095646)",
	"issues_priority_members_fields": "SECURITY DEFINER deferred trigger updating issue status/project/close/claim fields on priority_members (20261206095646)",
	"issues_priority_members_pair":   "SECURITY DEFINER deferred trigger updating newest-event fields on priority_members (20261206095646)",
	"issues_priority_members_rank":   "SECURITY DEFINER deferred trigger updating issue rank on priority_members (20261206095646)",
}
var memberWrite = regexp.MustCompile(`(?i)\b(?:insert\s+into|update|delete\s+from|merge\s+into|copy)\s+(?:public\.)?priority_members\b|\btruncate(?:\s+table)?\s+(?:public\.)?priority_members\b`)

func memberStatementProblems(s sourcetest.Statement) []string {
	if memberWrite.MatchString(s.SQL) {
		return []string{s.Site() + ": request/module statement writes priority_members outside its listed system upkeep: " + s.SQL}
	}
	return nil
}

var memberGoWriterReasons = map[string]string{
	"internal/dispatch/store/priority_member_projects_fill.go writePriorityMemberProjectsBatch": "P15/P16 system-owner bounded drain and fill batch UPDATE on priority_members",
}

var memberDeclWriterReasons = map[string]string{
	"internal/dispatch/store/priority_members_fill.go PriorityMembersFieldsFill": "system-owner priority_members fields backfill CursorFill declaration",
	"internal/dispatch/store/priority_members_fill.go PriorityMembersOrderFill":  "system-owner priority_members order backfill CursorFill declaration",
}

func priorityMemberWriterInventory(t *testing.T) {
	t.Run("no_request_statement_writes_the_members", func(t *testing.T) {
		sourceInventoryControl(t, "handlerWritesMembers", memberStatementProblems)
		reachable := sourcetest.RequestFunctions(sourcetest.ModuleSources(t))
		if len(reachable) == 0 {
			t.Fatal("the source reader found no mounted request handler")
		}
		for statement := range sourceInventoryStatements(t) {
			if !memberWrite.MatchString(statement.SQL) {
				continue
			}
			request := reachable[filepath.ToSlash(filepath.Join(sourcetest.ModuleRoot, statement.Path))+" "+statement.Function]
			reason := ""
			if statement.Function != "" {
				reason = memberGoWriterReasons[statement.Path+" "+statement.Function]
			} else if statement.Value != "" {
				reason = memberDeclWriterReasons[statement.Path+" "+statement.Value]
			}
			if request || reason == "" {
				sourceInventoryProblems(t, memberStatementProblems(statement))
			} else {
				t.Logf("reviewed system member writer %s: %s", statement.Site(), reason)
			}
		}
		database := store.OpenMigratedForTest(t)
		rows, err := database.Pool.Query(context.Background(), `select p.proname::text, coalesce(pg_get_function_sqlbody(p.oid),p.prosrc), p.prosecdef, pg_get_userbyid(p.proowner)=current_user from pg_proc p where p.pronamespace='public'::regnamespace order by p.proname,p.oid`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		count := 0
		for rows.Next() {
			var name, body string
			var definer, owned bool
			if err := rows.Scan(&name, &body, &definer, &owned); err != nil {
				t.Fatal(err)
			}
			if !memberWrite.MatchString(body) {
				continue
			}
			count++
			reason := memberWriterReasons[name]
			if reason == "" || !definer || !owned {
				t.Errorf("%s: priority_members writer: reason=%q security_definer=%t migrating_owner=%t", name, reason, definer, owned)
			} else {
				t.Logf("reviewed member writer %s: %s", name, reason)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if count == 0 {
			t.Error("no newest function definition writes priority_members; the inventory saw no upkeep")
		}
	})
}
