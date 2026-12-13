package store_test

//ci:reads packages/envoy/**/*.go !**/*_test.go `packages/envoy/internal/dispatch/sourcetest/source.go#ScanModuleSources` supplies the same module reader as API's row-project inventories
//ci:reads packages/envoy/**/*.sql `packages/envoy/internal/dispatch/sourcetest/sql.go#SQLFiles` reads the module's non-migration SQL

import (
	"context"
	"fmt"
	"go/ast"
	"io/fs"
	"iter"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	pg "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/sjawhar/envoy/internal/dispatch/sourcetest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var followedBaseColumns = map[string][]string{
	"issues":    {"key", "project_key"},
	"artifacts": {"issue_key", "project_key", "session_id", "slug", "ref_key"},
	"comments":  {"issue_key", "artifact_id"},
	"asks":      {"issue_key", "artifact_id"},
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
func sourceInventoryControls(t *testing.T, name string) []sourcetest.Statement {
	t.Helper()
	source := sourcetest.ParseFixture(t, filepath.Join("testdata", "rule_project", "source_controls.go.txt"))
	constants, err := sourcetest.StringConstants([]sourcetest.Source{source})
	if err != nil {
		t.Fatal(err)
	}
	var controls []sourcetest.Statement
	for _, statement := range sourcetest.GoStatements([]sourcetest.Source{source}, constants) {
		if statement.Function == name {
			controls = append(controls, statement)
		}
	}
	if len(controls) == 0 {
		t.Fatalf("no control %s", name)
	}
	return controls
}
func sourceInventoryControl(t *testing.T, name string, judge func(sourcetest.Statement) []string) {
	t.Helper()
	for _, statement := range sourceInventoryControls(t, name) {
		sourcetest.RequireControl(t, name, judge(statement))
	}
}
func sourceInventoryProblems(t *testing.T, problems []string) {
	t.Helper()
	slices.Sort(problems)
	for _, problem := range slices.Compact(problems) {
		t.Error(problem)
	}
}

// An older lookup definition may still serve during a roll.
// A projection or forwarding edge is safe only when its payload consumer is inspected too.
func lookupPayloadKeys(texts map[string]string) (keys, readers map[string]bool, err error) {
	type definition struct {
		site   string
		inputs []string
		body   *pg.Node
	}
	definitions := map[string][]definition{}
	for _, name := range slices.Sorted(maps.Keys(texts)) {
		text := texts[name]
		tree, err := sourcetest.ParseSQL(text)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: read lookup definitions: %w", name, err)
		}
		for _, raw := range tree.GetStmts() {
			fn := raw.GetStmt().GetCreateFunctionStmt()
			parts := fn.GetFuncname()
			if len(parts) == 0 {
				continue
			}
			lookup := parts[len(parts)-1].GetString_().GetSval()
			if !strings.HasPrefix(lookup, sourcetest.LookupPrefix) {
				continue
			}
			if fn.GetSqlBody() == nil {
				end := len(text)
				if raw.GetStmtLen() > 0 {
					end = int(raw.GetStmtLocation() + raw.GetStmtLen())
				}
				if strings.Contains(strings.ToLower(text[raw.GetStmtLocation():end]), "payload") {
					return nil, nil, fmt.Errorf("%s: %s names payload outside an SQL-standard body", name, lookup)
				}
				continue
			}
			var inputs []string
			for _, parameter := range fn.GetParameters() {
				switch parameter.GetFunctionParameter().GetMode() {
				case pg.FunctionParameterMode_FUNC_PARAM_OUT, pg.FunctionParameterMode_FUNC_PARAM_TABLE:
				default:
					inputs = append(inputs, parameter.GetFunctionParameter().GetName())
				}
			}
			definitions[lookup] = append(definitions[lookup], definition{site: name + " " + lookup, inputs: inputs, body: fn.GetSqlBody()})
		}
	}
	forwardsToPayload := func(call *pg.FuncCall, index int) bool {
		parts := call.GetFuncname()
		if call.GetFuncVariadic() || len(parts) == 0 || len(parts) > 2 || len(parts) == 2 && parts[0].GetString_().GetSval() != "public" {
			return false
		}
		callees := definitions[parts[len(parts)-1].GetString_().GetSval()]
		for _, callee := range callees {
			if index >= len(callee.inputs) || callee.inputs[index] != "payload" {
				return false
			}
		}
		return len(callees) > 0
	}
	keys, readers = map[string]bool{}, map[string]bool{}
	for _, lookup := range slices.Sorted(maps.Keys(definitions)) {
		for _, d := range definitions[lookup] {
			parameter := int32(slices.Index(d.inputs, "payload") + 1)
			if parameter > 0 {
				readers[lookup] = true
			}
			isPayload := func(node *pg.Node) bool {
				if reference := node.GetParamRef(); reference != nil {
					return parameter > 0 && reference.GetNumber() == parameter
				}
				fields := node.GetColumnRef().GetFields()
				return len(fields) > 0 && fields[len(fields)-1].GetString_().GetSval() == "payload"
			}
			traced := map[*pg.Node]bool{}
			aliases := map[string]bool{}
			touches := parameter > 0
			sourcetest.WalkSQL(d.body.ProtoReflect(), func(message protoreflect.Message) {
				node, ok := message.Interface().(*pg.Node)
				if !ok {
					return
				}
				switch {
				case node.GetAExpr() != nil:
					expression := node.GetAExpr()
					operator := expression.GetName()
					key := expression.GetRexpr().GetAConst().GetSval()
					if len(operator) == 1 && (operator[0].GetString_().GetSval() == "->" || operator[0].GetString_().GetSval() == "->>") &&
						isPayload(expression.GetLexpr()) && key != nil {
						traced[expression.GetLexpr()] = true
						keys[key.GetSval()] = true
					}
				case node.GetFuncCall() != nil:
					for index, argument := range node.GetFuncCall().GetArgs() {
						if isPayload(argument) && forwardsToPayload(node.GetFuncCall(), index) {
							traced[argument] = true
						}
					}
				case node.GetRangeSubselect() != nil:
					subquery := node.GetRangeSubselect()
					if alias := subquery.GetAlias().GetAliasname(); alias != "" {
						aliases[alias] = true
					}
					for _, target := range subquery.GetSubquery().GetSelectStmt().GetTargetList() {
						projected := target.GetResTarget()
						if isPayload(projected.GetVal()) && (projected.GetName() == "payload" || projected.GetName() == "" && projected.GetVal().GetColumnRef() != nil) {
							traced[projected.GetVal()] = true
						}
					}
				case node.GetRangeVar() != nil:
					relation := node.GetRangeVar()
					aliases[relation.GetRelname()] = true
					if alias := relation.GetAlias().GetAliasname(); alias != "" {
						aliases[alias] = true
					}
					touches = touches || relation.GetRelname() == "events"
				}
			})
			untraced, wholeRow := false, false
			sourcetest.WalkSQL(d.body.ProtoReflect(), func(message protoreflect.Message) {
				node, ok := message.Interface().(*pg.Node)
				if !ok {
					return
				}
				if isPayload(node) {
					touches = true
					untraced = untraced || !traced[node]
					return
				}
				fields := node.GetColumnRef().GetFields()
				if len(fields) > 0 && (fields[len(fields)-1].GetAStar() != nil || len(fields) == 1 && aliases[fields[0].GetString_().GetSval()]) {
					wholeRow = true
				}
			})
			if untraced || touches && wholeRow {
				return nil, nil, fmt.Errorf("%s uses a payload other than by a literal key or as a parsed lookup's payload argument", d.site)
			}
		}
	}
	return keys, readers, nil
}

var followedEventPayloadKeys = sync.OnceValues(func() (map[string]bool, error) {
	names, err := fs.Glob(store.Migrations(), "migrations/*.up.sql")
	if err != nil {
		return nil, err
	}
	texts := map[string]string{}
	for _, name := range names {
		body, err := fs.ReadFile(store.Migrations(), name)
		if err != nil {
			return nil, err
		}
		if text := string(body); strings.Contains(strings.ToLower(text), sourcetest.LookupPrefix) {
			texts[name] = text
		}
	}
	keys, readers, err := lookupPayloadKeys(texts)
	if err != nil {
		return nil, err
	}
	for _, lookup := range []string{"dispatch_rule_project_of_event_row", "dispatch_rule_project_of_event_source_row"} {
		if !readers[lookup] {
			return nil, fmt.Errorf("no payload dependency metadata for %s", lookup)
		}
	}
	return keys, nil
})

var plainPayloadPath = regexp.MustCompile(`^\{[a-z_][a-z0-9_]*(?:,[a-z0-9_]+)*\}$`)

func followedPayloadBuiltin(call *pg.FuncCall, name string) bool {
	parts := call.GetFuncname()
	return len(parts) == 1 && parts[0].GetString_().GetSval() == name ||
		len(parts) == 2 && parts[0].GetString_().GetSval() == "pg_catalog" && parts[1].GetString_().GetSval() == name
}

// The module scanner lowercases each statement, so a written key matches a followed key in any case.
func followsPayloadKey(followed map[string]bool, key string) bool {
	for name := range followed {
		if strings.EqualFold(name, key) {
			return true
		}
	}
	return false
}

func preservesPayloadSourceKeys(node *pg.Node, alias string, followed map[string]bool) bool {
	if fields := node.GetColumnRef().GetFields(); len(fields) > 0 {
		return len(fields) == 1 && fields[0].GetString_().GetSval() == "payload" ||
			len(fields) == 2 && fields[0].GetString_().GetSval() == alias && fields[1].GetString_().GetSval() == "payload"
	}
	if call := node.GetFuncCall(); followedPayloadBuiltin(call, "jsonb_set") && !call.GetFuncVariadic() {
		args := call.GetArgs()
		if len(args) != 3 && len(args) != 4 {
			return false
		}
		path := args[1].GetAConst().GetSval()
		if path == nil || !plainPayloadPath.MatchString(path.GetSval()) {
			return false
		}
		key, _, _ := strings.Cut(strings.TrimSuffix(strings.TrimPrefix(path.GetSval(), "{"), "}"), ",")
		return !followsPayloadKey(followed, key) && preservesPayloadSourceKeys(args[0], alias, followed)
	}
	if expression := node.GetAExpr(); expression != nil {
		operator := expression.GetName()
		object := expression.GetRexpr().GetFuncCall()
		if len(operator) != 1 || operator[0].GetString_().GetSval() != "||" ||
			!followedPayloadBuiltin(object, "jsonb_build_object") || object.GetFuncVariadic() ||
			len(object.GetArgs())%2 != 0 || !preservesPayloadSourceKeys(expression.GetLexpr(), alias, followed) {
			return false
		}
		for index := 0; index < len(object.GetArgs()); index += 2 {
			key := object.GetArgs()[index].GetAConst().GetSval()
			if key == nil || followsPayloadKey(followed, key.GetSval()) {
				return false
			}
		}
		return true
	}
	return false
}

func eventPayloadPreservesProjectSource(sql string, keys map[string]bool) bool {
	tree, err := sourcetest.ParseSQL(sql)
	if err != nil {
		return false
	}
	found := false
	for _, write := range sourcetest.Writes(tree) {
		if write.Kind != "update" || write.Table != "events" {
			continue
		}
		var relation *pg.RangeVar
		var targets []*pg.Node
		if update := write.Node.GetUpdateStmt(); update != nil {
			relation, targets = update.GetRelation(), update.GetTargetList()
		} else if insert := write.Node.GetInsertStmt(); insert != nil {
			relation, targets = insert.GetRelation(), insert.GetOnConflictClause().GetTargetList()
		}
		alias := relation.GetRelname()
		if relation.GetAlias() != nil {
			alias = relation.GetAlias().GetAliasname()
		}
		for _, target := range targets {
			assignment := target.GetResTarget()
			if assignment.GetName() != "payload" {
				continue
			}
			found = true
			if len(assignment.GetIndirection()) != 0 || !preservesPayloadSourceKeys(assignment.GetVal(), alias, keys) {
				return false
			}
		}
	}
	return found
}

func followedWriteProblems(s sourcetest.Statement) []string {
	updates, err := sourcetest.Updates(s.SQL)
	if err != nil {
		return []string{s.Site() + ": cannot lex an UPDATE string: " + err.Error()}
	}
	var problems []string
	payloadChecked, payloadPreserved := false, false
	for _, update := range updates {
		for _, column := range update.Columns {
			if slices.Contains(followedBaseColumns[update.Table], column) {
				if update.Table == "events" && column == "payload" {
					if !payloadChecked {
						payloadChecked = true
						keys, err := followedEventPayloadKeys()
						if err != nil {
							problems = append(problems, s.Site()+": cannot resolve followed payload paths: "+err.Error())
						} else {
							payloadPreserved = eventPayloadPreservesProjectSource(s.SQL, keys)
						}
					}
					if payloadPreserved {
						continue
					}
				}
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
		for _, name := range []string{
			"changesPublishedDocument", "changesMessageSource", "changesMessageSourceFallback",
			"changesUnknownPayloadPath", "changesUnknownPayloadKey", "replacesEventPayload",
			"copiesAnotherEventPayload", "changesPayloadAndOwner", "changesPayloadOnConflict",
		} {
			sourceInventoryControl(t, name, followedWriteProblems)
		}
		for _, name := range []string{"recordsReviewContentHashes", "recordsOpenedEventID"} {
			for _, statement := range sourceInventoryControls(t, name) {
				updates, err := sourcetest.Updates(statement.SQL)
				if err != nil || len(updates) != 1 || updates[0].Table != "events" || !slices.Contains(updates[0].Columns, "payload") {
					t.Fatalf("positive control %s has no readable events.payload update: updates=%v error=%v", name, updates, err)
				}
				sourceInventoryProblems(t, followedWriteProblems(statement))
			}
		}
		discovered, _, err := lookupPayloadKeys(map[string]string{"readsNewPayloadKey": sourceInventoryControls(t, "readsNewPayloadKey")[0].SQL})
		if err != nil || !discovered["owner_project"] {
			t.Fatalf("a lookup's direct events.payload key read was not discovered: keys=%v error=%v", discovered, err)
		}
		write := sourceInventoryControls(t, "writesNewPayloadKey")[0].SQL
		if !eventPayloadPreservesProjectSource(write, map[string]bool{}) || eventPayloadPreservesProjectSource(write, discovered) {
			t.Fatal("negative control writesNewPayloadKey is not refused by the key readsNewPayloadKey discovers")
		}
		if _, _, err := lookupPayloadKeys(map[string]string{"forwardsPayloadElsewhere": sourceInventoryControls(t, "forwardsPayloadElsewhere")[0].SQL}); err == nil {
			t.Fatal("negative control forwardsPayloadElsewhere was not refused")
		} else {
			t.Logf("negative control forwardsPayloadElsewhere refused: %v", err)
		}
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
