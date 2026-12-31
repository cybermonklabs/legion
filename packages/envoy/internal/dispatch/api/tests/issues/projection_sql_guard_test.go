//go:build testhooks

package issues_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/eventidtest"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus/censustest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

var anchorKeysOutsideTheTuple = []string{"block_id", "orphaned", "quote"}

type sqlProjectionFinding struct {
	table  string
	clause string
	held   bool
}

type sqlDynamicAccount struct {
	kind    string
	command string
	operand string
}

type sqlProjectionReport struct {
	writes          []sqlProjectionFinding
	dynamicResolved []sqlDynamicAccount
	unresolved      []string
}

func inspectSQLForProjectionWrites(sql string) (sqlProjectionReport, error) {
	return inspectProjectionSQL(sql, eventidtest.Walk)
}

func inspectProjectionSQL(sql string, walk func(string, eventidtest.Visitor) error) (sqlProjectionReport, error) {
	columns := censustest.ProjectedColumns()
	var out sqlProjectionReport
	err := walk(sql, eventidtest.Visitor{
		SQLNodes: map[string]func(json.RawMessage) error{
			"InsertStmt": func(body json.RawMessage) error {
				if table, ok := projectedTargetRelation(body, "relation", columns); ok {
					out.writes = append(out.writes, sqlProjectionFinding{table: table, clause: "insert into " + table, held: true})
				}
				return nil
			},
			"DeleteStmt": func(body json.RawMessage) error {
				if table, ok := projectedTargetRelation(body, "relation", columns); ok {
					out.writes = append(out.writes, sqlProjectionFinding{table: table, clause: "delete from " + table, held: true})
				}
				return nil
			},
			"TruncateStmt": func(body json.RawMessage) error {
				fields, ok := eventidtest.ObjectFields(body)
				if !ok {
					return nil
				}
				relations, _ := eventidtest.RawList(fields["relations"])
				for _, rel := range relations {
					if table, ok := projectedRangeVar(rel, columns); ok {
						out.writes = append(out.writes, sqlProjectionFinding{table: table, clause: "truncate " + table, held: true})
					}
				}
				return nil
			},
			"CopyStmt": func(body json.RawMessage) error {
				fields, ok := eventidtest.ObjectFields(body)
				if !ok || string(fields["is_from"]) != "true" {
					return nil
				}
				if table, ok := projectedRangeVar(fields["relation"], columns); ok {
					out.writes = append(out.writes, sqlProjectionFinding{table: table, clause: "copy " + table + " from", held: true})
				}
				return nil
			},
			"UpdateStmt": func(body json.RawMessage) error {
				fields, ok := eventidtest.ObjectFields(body)
				if !ok {
					return nil
				}
				if table, ok := projectedRangeVar(fields["relation"], columns); ok {
					clause, held := classifyUpdateTargets(table, fields["relation"], fields["targetList"], columns)
					out.writes = append(out.writes, sqlProjectionFinding{table: table, clause: clause, held: held})
				}
				return nil
			},
			"MergeStmt": func(body json.RawMessage) error {
				fields, ok := eventidtest.ObjectFields(body)
				if !ok {
					return nil
				}
				table, ok := projectedRangeVar(fields["relation"], columns)
				if !ok {
					return nil
				}
				clauses, ok := eventidtest.RawList(fields["mergeWhenClauses"])
				if !ok || len(clauses) == 0 {
					out.writes = append(out.writes, sqlProjectionFinding{table: table, clause: "merge into " + table + " with unreadable actions", held: true})
					return nil
				}
				for _, item := range clauses {
					clauseBody, ok := eventidtest.NamedNode(item, "MergeWhenClause")
					if !ok {
						out.writes = append(out.writes, sqlProjectionFinding{table: table, clause: "merge into " + table + " with unreadable clause", held: true})
						continue
					}
					action, ok := eventidtest.ObjectFields(clauseBody)
					if !ok {
						out.writes = append(out.writes, sqlProjectionFinding{table: table, clause: "merge into " + table + " with unreadable clause", held: true})
						continue
					}
					switch eventidtest.RawString(action["commandType"]) {
					case "CMD_INSERT":
						out.writes = append(out.writes, sqlProjectionFinding{table: table, clause: "merge insert into " + table, held: true})
					case "CMD_DELETE":
						out.writes = append(out.writes, sqlProjectionFinding{table: table, clause: "merge delete from " + table, held: true})
					case "CMD_UPDATE":
						clause, held := classifyUpdateTargets(table, fields["relation"], action["targetList"], columns)
						out.writes = append(out.writes, sqlProjectionFinding{table: table, clause: "merge " + clause, held: held})
					case "CMD_NOTHING":
					default:
						out.writes = append(out.writes, sqlProjectionFinding{table: table, clause: "merge into " + table + " with unrecognized action", held: true})
					}
				}
				return nil
			},
		},
		DynamicSQL: func(event eventidtest.DynamicEvent) error {
			if account, ok := matchVerifiedTextTreeDDL(event); ok {
				out.dynamicResolved = append(out.dynamicResolved, account)
				return nil
			}
			detail := event.Reason
			if event.Query != "" {
				detail += ": " + compactSQL(event.Query)
			} else if event.Statement != "" {
				detail += ": " + compactSQL(event.Statement)
			}
			out.unresolved = append(out.unresolved, detail)
			return nil
		},
	})
	return out, err
}

func projectedTargetRelation(body json.RawMessage, field string, columns map[string]map[string]string) (string, bool) {
	fields, ok := eventidtest.ObjectFields(body)
	if !ok {
		return "", false
	}
	return projectedRangeVar(fields[field], columns)
}

func projectedRangeVar(raw json.RawMessage, columns map[string]map[string]string) (string, bool) {
	rel, ok := eventidtest.RelationFields(raw)
	if !ok {
		return "", false
	}
	schema := eventidtest.RawString(rel["schemaname"])
	if schema != "" && schema != "public" {
		return "", false
	}
	name := eventidtest.RawString(rel["relname"])
	if _, ok := columns[name]; !ok {
		return "", false
	}
	return name, true
}

func classifyUpdateTargets(table string, relation, raw json.RawMessage, columns map[string]map[string]string) (string, bool) {
	qualifier := table
	if rel, ok := eventidtest.RelationFields(relation); ok {
		if alias, ok := eventidtest.ObjectFields(rel["alias"]); ok {
			qualifier = eventidtest.RawString(alias["aliasname"])
		}
	}
	targets, ok := eventidtest.RawList(raw)
	if !ok || len(targets) == 0 {
		return "update " + table + ", whose set list the parser could not read", true
	}
	tableCols := columns[table]
	named := make([]string, 0, len(targets))
	held := false
	for _, item := range targets {
		body, ok := eventidtest.NamedNode(item, "ResTarget")
		if !ok {
			named = append(named, "unreadable target")
			held = true
			continue
		}
		tf, ok := eventidtest.ObjectFields(body)
		if !ok {
			named = append(named, "unreadable target")
			held = true
			continue
		}
		col := eventidtest.RawString(tf["name"])
		if col == "" {
			named = append(named, "unnamed target")
			held = true
			continue
		}
		_, hasIndirection := tf["indirection"]
		_, isMultiAssign := eventidtest.NamedNode(tf["val"], "MultiAssignRef")
		states, projected := tableCols[col]
		switch {
		case table == "comments" && col == "anchor" && !hasIndirection && !isMultiAssign:
			write, projects := classifyAnchorValue(tf["val"], tableCols["anchor"], qualifier)
			named = append(named, write)
			held = held || projects
		case projected:
			named = append(named, col+" ("+states+")")
			held = true
		default:
			named = append(named, col)
		}
	}
	return "update " + table + " setting " + strings.Join(named, ", "), held
}

func classifyAnchorValue(val json.RawMessage, states, qualifier string) (string, bool) {
	keys, ok := anchorJSONBSetKeys(val, qualifier)
	if !ok || len(keys) == 0 {
		return "anchor (" + states + ")", true
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	named := "the anchor's " + strings.Join(keys, " and ") + " key"
	if len(keys) > 1 {
		named += "s"
	}
	for _, key := range keys {
		if !slices.Contains(anchorKeysOutsideTheTuple, key) {
			return named + " (" + states + ")", true
		}
	}
	return named, false
}

func anchorJSONBSetKeys(val json.RawMessage, qualifier string) ([]string, bool) {
	if isAnchorColumnRef(val, qualifier) {
		return []string{}, true
	}
	call, ok := eventidtest.NamedNode(val, "FuncCall")
	if !ok {
		return nil, false
	}
	fields, ok := eventidtest.ObjectFields(call)
	if !ok {
		return nil, false
	}
	for field := range fields {
		switch field {
		case "funcname", "args", "funcformat", "location":
		default:
			return nil, false
		}
	}
	if !funcNameMatches(fields["funcname"], "jsonb_set") {
		return nil, false
	}
	args, ok := eventidtest.RawList(fields["args"])
	if !ok || (len(args) != 3 && len(args) != 4) {
		return nil, false
	}
	key, ok := singleAnchorKeyPath(args[1])
	if !ok {
		return nil, false
	}
	inner, ok := anchorJSONBSetKeys(args[0], qualifier)
	if !ok {
		return nil, false
	}
	return append(inner, key), true
}

func isAnchorColumnRef(val json.RawMessage, qualifier string) bool {
	ref, ok := eventidtest.NamedNode(val, "ColumnRef")
	if !ok {
		return false
	}
	fields, ok := eventidtest.ObjectFields(ref)
	if !ok {
		return false
	}
	parts, ok := eventidtest.RawList(fields["fields"])
	if !ok || len(parts) == 0 || len(parts) > 2 {
		return false
	}
	return eventidtest.RawStringValue(parts[len(parts)-1]) == "anchor" &&
		(len(parts) == 1 || eventidtest.RawStringValue(parts[0]) == qualifier)
}

func singleAnchorKeyPath(val json.RawMessage) (string, bool) {
	if cast, ok := eventidtest.NamedNode(val, "TypeCast"); ok {
		cf, ok := eventidtest.ObjectFields(cast)
		if !ok {
			return "", false
		}
		val = cf["arg"]
	}
	if arr, ok := eventidtest.NamedNode(val, "A_ArrayExpr"); ok {
		af, ok := eventidtest.ObjectFields(arr)
		if !ok {
			return "", false
		}
		elems, ok := eventidtest.RawList(af["elements"])
		if !ok || len(elems) != 1 {
			return "", false
		}
		key, ok := eventidtest.PlainStringConstant(elems[0])
		if !ok || !isSimpleIdentifierKey(key) {
			return "", false
		}
		return key, true
	}
	text, ok := eventidtest.PlainStringConstant(val)
	if !ok || !strings.HasPrefix(text, "{") || !strings.HasSuffix(text, "}") {
		return "", false
	}
	key := text[1 : len(text)-1]
	if !isSimpleIdentifierKey(key) {
		return "", false
	}
	return key, true
}

func isSimpleIdentifierKey(key string) bool {
	if key == "" {
		return false
	}
	for i := range len(key) {
		c := key[i]
		if (c >= 'a' && c <= 'z') || c == '_' || (i > 0 && c >= '0' && c <= '9') {
			continue
		}
		return false
	}
	return true
}

func funcNameMatches(raw json.RawMessage, want string) bool {
	parts, ok := eventidtest.RawList(raw)
	if !ok {
		return false
	}
	switch len(parts) {
	case 1:
		return eventidtest.RawStringValue(parts[0]) == want
	case 2:
		return eventidtest.RawStringValue(parts[0]) == "pg_catalog" && eventidtest.RawStringValue(parts[1]) == want
	default:
		return false
	}
}

func matchVerifiedTextTreeDDL(event eventidtest.DynamicEvent) (sqlDynamicAccount, bool) {
	if event.Reason != "execute" || !event.Execute || len(event.Expr) == 0 || len(event.PLpgSQLTree) == 0 {
		return sqlDynamicAccount{}, false
	}
	template, args, ok := eventidtest.FormatCall(event.Expr)
	if !ok || len(args) != 1 {
		return sqlDynamicAccount{}, false
	}
	varName, ok := singleUnqualifiedColumnRef(args[0])
	if !ok {
		return sqlDynamicAccount{}, false
	}
	switch template {
	case "drop table public.%I":
		if !hasVerifiedLeftoverTableOperand(event.PLpgSQLTree, varName) {
			return sqlDynamicAccount{}, false
		}
		return sqlDynamicAccount{
			kind:    "ddl_drop_text_trees_leftover",
			command: compactSQL(template),
			operand: varName + " from pg_class where relname = 'text_trees_legacy' or relname ~ '^text_trees_v[0-9]+$'",
		}, true
	case "alter table public.text_trees add constraint text_trees_legacy_versions %s not valid",
		"alter table public.text_trees add constraint text_trees_legacy_versions %s":
		if !hasVerifiedConstraintDefOperand(event.PLpgSQLTree, varName) {
			return sqlDynamicAccount{}, false
		}
		return sqlDynamicAccount{
			kind:    "ddl_alter_text_trees_constraint",
			command: compactSQL(template),
			operand: varName + " from pg_get_constraintdef on text_trees[_legacy] or integer format('CHECK (version < %s)', ...)",
		}, true
	default:
		return sqlDynamicAccount{}, false
	}
}

func singleUnqualifiedColumnRef(raw json.RawMessage) (string, bool) {
	ref, ok := eventidtest.NamedNode(raw, "ColumnRef")
	if !ok {
		return "", false
	}
	fields, ok := eventidtest.ObjectFields(ref)
	if !ok {
		return "", false
	}
	parts, ok := eventidtest.RawList(fields["fields"])
	if !ok || len(parts) != 1 {
		return "", false
	}
	name := eventidtest.RawStringValue(parts[0])
	if name == "" {
		return "", false
	}
	return name, true
}

var textTreeOperandQueries = map[string][]string{
	"leftover": {`select c.relname from pg_class c
		where c.relnamespace = 'public'::regnamespace and c.relkind = 'r'
		and (c.relname = 'text_trees_legacy' or c.relname ~ '^text_trees_v[0-9]+$')
		and not exists (select from pg_inherits i where i.inhrelid = c.oid)`},
	"checked": {`select pg_get_constraintdef(oid) from pg_constraint
		where conrelid = 'public.text_trees'::regclass and conname = 'text_trees_legacy_versions' and convalidated`},
	"bound": {
		`select pg_get_constraintdef(c.oid) from pg_constraint c
			where c.conrelid = to_regclass('public.text_trees_legacy') and c.conname = 'text_trees_legacy_versions'`,
		`select format('CHECK (version < %s)', coalesce(greatest(
			(select max(version) from public.text_trees),
			(select max(version) from public.text_tree_builds)), 0) + 1)`,
	},
}

func hasVerifiedLeftoverTableOperand(tree json.RawMessage, name string) bool {
	return name == "leftover" && verifiedTextTreeOperand(tree, name)
}

func hasVerifiedConstraintDefOperand(tree json.RawMessage, name string) bool {
	return (name == "checked" || name == "bound") && verifiedTextTreeOperand(tree, name)
}

func verifiedTextTreeOperand(tree json.RawMessage, name string) bool {
	var functions []struct {
		Function struct {
			Datums []map[string]json.RawMessage `json:"datums"`
			Action json.RawMessage              `json:"action"`
		} `json:"PLpgSQL_function"`
	}
	if err := json.Unmarshal(tree, &functions); err != nil || len(functions) != 1 {
		return false
	}
	dno := -1
	for index, datum := range functions[0].Function.Datums {
		for kind, raw := range datum {
			fields, _ := eventidtest.ObjectFields(raw)
			if eventidtest.RawString(fields["refname"]) != name {
				continue
			}
			typ, _ := eventidtest.ObjectFields(fields["datatype"])
			declared, _ := eventidtest.ObjectFields(typ["PLpgSQL_type"])
			if dno != -1 || kind != "PLpgSQL_var" ||
				eventidtest.RawString(declared["typname"]) != "text" ||
				rawIntField(fields["lineno"]) <= 0 ||
				(len(fields["default_val"]) != 0 && string(fields["default_val"]) != "null") {
				return false
			}
			dno = index
		}
	}
	if dno < 0 {
		return false
	}
	want := textTreeOperandQueries[name]
	seen := make([]bool, len(want))
	valid := true
	walkPLNodes(functions[0].Function.Action, func(kind string, body json.RawMessage) {
		if !strings.HasPrefix(kind, "PLpgSQL_stmt_") {
			return
		}
		fields, _ := eventidtest.ObjectFields(body)
		query := ""
		switch kind {
		case "PLpgSQL_stmt_block", "PLpgSQL_stmt_if", "PLpgSQL_stmt_return":
		case "PLpgSQL_stmt_execsql":
			if targetVarMatches(fields["target"], dno, name) {
				query = plExprQuery(fields["sqlstmt"])
			}
		case "PLpgSQL_stmt_fors":
			if targetVarMatches(fields["var"], dno, name) {
				query = plExprQuery(fields["query"])
			}
		case "PLpgSQL_stmt_dynexecute":
			if string(fields["into"]) == "true" || len(fields["target"]) != 0 {
				valid = false
			}
		default:
			valid = false
		}
		if query == "" {
			return
		}
		matched := false
		for index, expected := range want {
			if sameSQLTree(query, expected) && !seen[index] {
				seen[index], matched = true, true
				break
			}
		}
		if !matched {
			valid = false
		}
	})
	return valid && !slices.Contains(seen, false)
}

func sameSQLTree(left, right string) bool {
	tree := func(sql string) (string, bool) {
		var roots []json.RawMessage
		current := ""
		err := eventidtest.Walk(sql, eventidtest.Visitor{
			SQLNode: func(kind string, body json.RawMessage, statement string, _ int) error {
				if current != statement {
					current = statement
					root, _ := json.Marshal(map[string]json.RawMessage{kind: body})
					roots = append(roots, root)
				}
				return nil
			},
		})
		var value any
		if err != nil || len(roots) != 1 || json.Unmarshal(roots[0], &value) != nil {
			return "", false
		}
		var strip func(any)
		strip = func(value any) {
			switch value := value.(type) {
			case map[string]any:
				delete(value, "location")
				for _, child := range value {
					strip(child)
				}
			case []any:
				for _, child := range value {
					strip(child)
				}
			}
		}
		strip(value)
		canonical, err := json.Marshal(value)
		return string(canonical), err == nil
	}
	a, okA := tree(left)
	b, okB := tree(right)
	return okA && okB && a == b
}

func targetVarMatches(raw json.RawMessage, dno int, varName string) bool {
	if len(raw) == 0 || string(raw) == "null" {
		return false
	}
	if v, ok := eventidtest.NamedNode(raw, "PLpgSQL_var"); ok {
		vf, ok := eventidtest.ObjectFields(v)
		return ok && eventidtest.RawString(vf["refname"]) == varName
	}
	if row, ok := eventidtest.NamedNode(raw, "PLpgSQL_row"); ok {
		rf, ok := eventidtest.ObjectFields(row)
		if !ok {
			return false
		}
		fields, _ := eventidtest.RawList(rf["fields"])
		for _, f := range fields {
			if ff, ok := eventidtest.ObjectFields(f); ok && rawIntField(ff["varno"]) == dno {
				return true
			}
		}
	}
	return false
}

func plExprQuery(raw json.RawMessage) string {
	expr, ok := eventidtest.NamedNode(raw, "PLpgSQL_expr")
	if !ok {
		return ""
	}
	ef, ok := eventidtest.ObjectFields(expr)
	if !ok {
		return ""
	}
	return eventidtest.RawString(ef["query"])
}

func rawIntField(raw json.RawMessage) int {
	var n int
	_ = json.Unmarshal(raw, &n)
	return n
}

func walkPLNodes(raw json.RawMessage, fn func(kind string, body json.RawMessage)) {
	if obj, ok := eventidtest.ObjectFields(raw); ok {
		for kind, body := range obj {
			fn(kind, body)
			walkPLNodes(body, fn)
		}
		return
	}
	if list, ok := eventidtest.RawList(raw); ok {
		for _, item := range list {
			walkPLNodes(item, fn)
		}
	}
}

func compactSQL(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

var (
	runsTextAsSQL    = regexp.MustCompile(`(?i)\bexecute\b|dblink|ts_stat|ts_rewrite|query_to_xml`)
	languageWord     = regexp.MustCompile(`(?i)\blanguage\b`)
	readableLanguage = regexp.MustCompile(`\b[lL][aA][nN][gG][uU][aA][gG][eE]\s+(?:[pP][lL][pP][gG])?[sS][qQ][lL](?:[\s;]|$)`)
	hidesText        = regexp.MustCompile(`\\|[uU]&|'(?:[ \t\f\v]|--[^\n\r]*)*[\n\r](?:[ \t\f\v\n\r]|--[^\n\r]*[\n\r])*'`)
)

// couldWriteAProjection says whether sql needs the parser to clear it. A statement that writes a
// projected table names it, unless it runs from text: through EXECUTE, a function that takes SQL
// text, or a routine in a language the parser does not read. A name shows in the source only where
// no escape and no string continued on another line hides it, so a text that holds either goes to
// the parser too. A trigger's EXECUTE FUNCTION clause runs no text and still goes to the parser:
// PL/pgSQL can run a variable named function, so the two words do not tell them apart.
func couldWriteAProjection(sql string) bool {
	lower := strings.ToLower(sql)
	for table := range censustest.ProjectedColumns() {
		if strings.Contains(lower, table) {
			return true
		}
	}
	languages := len(languageWord.FindAllStringIndex(sql, -1))
	return runsTextAsSQL.MatchString(sql) || hidesText.MatchString(sql) ||
		languages != len(readableLanguage.FindAllStringIndex(sql, -1))
}

type sqlInspection struct {
	report sqlProjectionReport
	err    error
}

func inspectEachSQL(t *testing.T, texts []string) func(sql string) (sqlProjectionReport, error) {
	t.Helper()
	distinct := slices.Compact(slices.Sorted(slices.Values(texts)))
	inspections := make([]sqlInspection, len(distinct))
	testwait.Returns(t, "PostgreSQL's parser to read each SQL text", func() {
		var parses eventidtest.ParseCache
		for i, sql := range distinct {
			inspections[i].report, inspections[i].err = inspectProjectionSQL(sql, parses.Walk)
		}
	})
	return func(sql string) (sqlProjectionReport, error) {
		i, found := slices.BinarySearch(distinct, sql)
		if !found {
			return sqlProjectionReport{}, errors.New("this text was not given to the parser")
		}
		return inspections[i].report, inspections[i].err
	}
}

var migrationsReadByHand = map[string]string{
	"20261230134816_delivery_freshness_error_text.down.sql": "daa0dbd41f8c520e3b9e5183c256734920733da3a4e4f1c76786a39b07dbc6b2",
	"20261230134816_delivery_freshness_error_text.up.sql":   "079a78b33f7a18ecc487371c3a029d916da28edcb154aaaca128f1b1eb85781a",
}

func unresolvedDynamicSQL(name, sql string, report sqlProjectionReport) []string {
	sum := sha256.Sum256([]byte(sql))
	if migrationsReadByHand[name] == hex.EncodeToString(sum[:]) {
		return nil
	}
	return report.unresolved
}

func requireNoMigrationWritesAProjection(t *testing.T) {
	t.Helper()
	migrations := store.Migrations()
	entries, err := fs.ReadDir(migrations, "migrations")
	if err != nil {
		t.Fatalf("read the migrations: %v", err)
	}
	read, upCount, downCount := 0, 0, 0
	expectedDynamic := []string{
		"20261221081301_text_trees_legacy_validate.down.sql: alter table public.text_trees add constraint text_trees_legacy_versions %s not valid",
		"20261221081302_text_trees_partitioned.down.sql: alter table public.text_trees add constraint text_trees_legacy_versions %s",
		"20261221081302_text_trees_partitioned.down.sql: drop table public.%I",
	}
	var actualDynamic []string
	var dynamicInventory []string
	type migration struct{ name, sql string }
	var suspects []migration
	var texts []string
	for _, entry := range entries {
		if entry.IsDir() {
			t.Errorf("unexpected subdirectory in migrations: %s", entry.Name())
			continue
		}
		if !strings.HasSuffix(entry.Name(), ".sql") {
			t.Errorf("unexpected non-SQL file in migrations: %s", entry.Name())
			continue
		}
		body, err := fs.ReadFile(migrations, "migrations/"+entry.Name())
		if err != nil {
			t.Fatalf("read migration %s: %v", entry.Name(), err)
		}
		if strings.TrimSpace(string(body)) == "" {
			t.Errorf("migration %s is empty", entry.Name())
		}
		read++
		if strings.HasSuffix(entry.Name(), ".up.sql") {
			upCount++
		} else if strings.HasSuffix(entry.Name(), ".down.sql") {
			downCount++
		}
		if couldWriteAProjection(string(body)) {
			suspects = append(suspects, migration{entry.Name(), string(body)})
			texts = append(texts, string(body))
		}
	}
	inspect := inspectEachSQL(t, texts)
	for _, suspect := range suspects {
		name := suspect.name
		report, err := inspect(suspect.sql)
		if err != nil {
			t.Errorf("migration %s failed PostgreSQL parse: %v", name, err)
			continue
		}
		for _, write := range report.writes {
			if !write.held {
				t.Logf("migration %s: %s: no column it sets is one a tuple projects", name, write.clause)
				continue
			}
			t.Errorf("migration %s writes %s: %s", name, write.table, write.clause)
		}
		for _, dyn := range report.dynamicResolved {
			dynamicInventory = append(dynamicInventory, fmt.Sprintf("%s: %s (%s; %s)", name, dyn.kind, dyn.command, dyn.operand))
			actualDynamic = append(actualDynamic, name+": "+dyn.command)
		}
		for _, unresolved := range unresolvedDynamicSQL(name, suspect.sql, report) {
			t.Errorf("migration %s holds unresolved dynamic SQL: %s", name, unresolved)
		}
	}
	if read == 0 || upCount == 0 || downCount == 0 {
		t.Fatalf("incomplete migration inventory: read=%d up=%d down=%d", read, upCount, downCount)
	}
	slices.Sort(actualDynamic)
	if !slices.Equal(actualDynamic, expectedDynamic) {
		t.Errorf("dynamic migration commands = %v, want the three verified DDL sites %v", actualDynamic, expectedDynamic)
	}
	t.Logf("%d migrations read (%d up, %d down), %d of them parsed, %d dynamic DDL commands verified and accounted for:\n  %s",
		read, upCount, downCount, len(suspects), len(dynamicInventory), strings.Join(dynamicInventory, "\n  "))
}

type catalogRoutine struct {
	label    string
	language string
	prokind  string
	extname  string
	probin   string
	prosrc   string
	defSQL   string
}

func requireNoStoredFunctionWritesAProjection(t *testing.T, ctx context.Context, run *projectionRun) {
	t.Helper()
	routines, err := readCatalogRoutines(ctx, run, `
		select
			p.oid::regprocedure::text,
			l.lanname,
			p.prokind::text,
			coalesce(e.extname, ''),
			coalesce(p.probin, ''),
			coalesce(p.prosrc, ''),
			case when p.prokind in ('f', 'p') and l.lanname in ('sql', 'plpgsql')
				then pg_get_functiondef(p.oid) else '' end
		from pg_proc p
		join pg_namespace n on n.oid = p.pronamespace
		join pg_language l on l.oid = p.prolang
		left join pg_depend d on d.classid = 'pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e'
		left join pg_extension e on e.oid = d.refobjid
		where n.nspname = current_schema()
		order by 1
	`)
	if err != nil {
		t.Fatalf("read stored routines of current_schema(): %v", err)
	}
	if len(routines) == 0 {
		t.Fatal("no stored function was read, so nothing was checked")
	}
	triggers, err := readCatalogRoutines(ctx, run, `
		select
			c.relname || '.' || t.tgname
				|| case when t.tgdeferrable then ' (deferrable constraint trigger)' else '' end
				|| ' -> ' || pn.nspname || '.' || p.oid::regprocedure::text,
			l.lanname,
			p.prokind::text,
			coalesce(e.extname, ''),
			coalesce(p.probin, ''),
			coalesce(p.prosrc, ''),
			case when p.prokind in ('f', 'p') and l.lanname in ('sql', 'plpgsql')
				then pg_get_functiondef(p.oid) else '' end
		from pg_trigger t
		join pg_class c on c.oid = t.tgrelid
		join pg_namespace n on n.oid = c.relnamespace
		join pg_proc p on p.oid = t.tgfoid
		join pg_namespace pn on pn.oid = p.pronamespace
		join pg_language l on l.oid = p.prolang
		left join pg_depend d on d.classid = 'pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e'
		left join pg_extension e on e.oid = d.refobjid
		where not t.tgisinternal and n.nspname = current_schema()
		order by 1
	`)
	if err != nil {
		t.Fatalf("read non-internal triggers of current_schema(): %v", err)
	}
	if len(triggers) == 0 {
		t.Fatal("no trigger was read, so nothing was checked")
	}
	sqlChecked := 0
	extC := map[string]int{}
	extInternalAgg := map[string]int{}
	var dynamicInventory []string
	var definitions []string
	for _, r := range slices.Concat(routines, triggers) {
		if strings.TrimSpace(r.defSQL) != "" {
			definitions = append(definitions, r.defSQL)
		}
	}
	inspect := inspectEachSQL(t, definitions)
	checkRoutine := func(kind string, r catalogRoutine) {
		switch {
		case r.language == "sql" || r.language == "plpgsql":
			if r.prokind != "f" && r.prokind != "p" {
				t.Errorf("%s %s has language %s with unexpected prokind %q", kind, r.label, r.language, r.prokind)
				return
			}
			if strings.TrimSpace(r.defSQL) == "" {
				t.Errorf("%s %s has empty pg_get_functiondef output", kind, r.label)
				return
			}
			sqlChecked++
			report, err := inspect(r.defSQL)
			if err != nil {
				t.Errorf("%s %s failed PostgreSQL parse: %v", kind, r.label, err)
				return
			}
			for _, write := range report.writes {
				if !write.held {
					t.Logf("%s %s: %s: no column it sets is one a tuple projects", kind, r.label, write.clause)
					continue
				}
				t.Errorf("%s %s writes %s: %s", kind, r.label, write.table, write.clause)
			}
			for _, dyn := range report.dynamicResolved {
				dynamicInventory = append(dynamicInventory, fmt.Sprintf("%s %s: %s (%s)", kind, r.label, dyn.kind, dyn.command))
				t.Errorf("%s %s unexpectedly holds dynamic DDL: %s", kind, r.label, dyn.command)
			}
			for _, unresolved := range report.unresolved {
				t.Errorf("%s %s holds unresolved dynamic SQL: %s", kind, r.label, unresolved)
			}
		case r.language == "c" && r.extname != "" && r.probin != "" && r.prosrc != "":
			extC[r.extname]++
		case r.language == "internal" && r.extname != "" && r.prokind == "a" && r.prosrc == "aggregate_dummy":
			extInternalAgg[r.extname]++
		default:
			t.Errorf("%s %s has unverified non-SQL implementation: lang=%q prokind=%q ext=%q probin=%q",
				kind, r.label, r.language, r.prokind, r.extname, r.probin)
		}
	}
	for _, r := range routines {
		checkRoutine("stored function", r)
	}
	routineSQLChecked := sqlChecked
	if sqlChecked == 0 {
		t.Fatal("no SQL or PL/pgSQL stored function was read, so nothing was checked")
	}
	for _, tr := range triggers {
		checkRoutine("trigger", tr)
	}
	t.Logf("%d total schema routines (%d SQL/PLpgSQL checked, extension C entry points=%v, extension internal aggregates=%v), %d non-internal triggers (%d SQL/PLpgSQL) checked, %d dynamic commands accounted",
		len(routines), routineSQLChecked, extC, extInternalAgg, len(triggers), sqlChecked-routineSQLChecked, len(dynamicInventory))
}

func readCatalogRoutines(ctx context.Context, run *projectionRun, query string) ([]catalogRoutine, error) {
	rows, err := run.database.Pool.Query(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []catalogRoutine
	for rows.Next() {
		var r catalogRoutine
		if err := rows.Scan(&r.label, &r.language, &r.prokind, &r.extname, &r.probin, &r.prosrc, &r.defSQL); err != nil {
			return nil, err
		}
		list = append(list, r)
	}
	return list, rows.Err()
}

// TestSQLProjectionGuardTakesAMigrationReadByHandInItsExactTextAlone: both files run the definition that
// delivery_settings_changed() has in the catalog, with a body that stands in the file, and that body writes no projected
// table. The guard can't read a definition from the catalog, so it holds each file to the text that was read.
func TestSQLProjectionGuardTakesAMigrationReadByHandInItsExactTextAlone(t *testing.T) {
	t.Parallel()
	for name := range migrationsReadByHand {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			body, err := fs.ReadFile(store.Migrations(), "migrations/"+name)
			if err != nil {
				t.Fatal(err)
			}
			read := string(body)
			changed := strings.Replace(read, "  return null;", "  delete from comments;\n  return null;", 1)
			if changed == read {
				t.Fatal("the control puts no other text into the block")
			}
			for _, text := range []struct {
				sql        string
				unresolved int
			}{{read, 0}, {changed, 1}} {
				report, err := inspectSQLForProjectionWrites(text.sql)
				if err != nil {
					t.Fatal(err)
				}
				if got := unresolvedDynamicSQL(name, text.sql, report); len(got) != text.unresolved {
					t.Errorf("unresolved dynamic SQL %v, want %d for\n%s", got, text.unresolved, text.sql)
				}
			}
		})
	}
}
