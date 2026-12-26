package graphmigrationtest

import (
	"slices"
	"strings"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// GraphSchemaKind names a form of DDL on graph_nodes or graph_tuples that writes no row.
type GraphSchemaKind string

const (
	GraphSchemaRowSecurity     GraphSchemaKind = "row security"
	GraphSchemaPolicy          GraphSchemaKind = "policy"
	GraphSchemaColumn          GraphSchemaKind = "column"
	GraphSchemaTrigger         GraphSchemaKind = "trigger"
	GraphSchemaIndex           GraphSchemaKind = "index"
	GraphSchemaConcurrentIndex GraphSchemaKind = "concurrent index"
)

// GraphSchemaForm is one statement, or one command of an ALTER TABLE, of that DDL.
type GraphSchemaForm struct {
	Table string
	Kind  GraphSchemaKind
}

// GraphSchemaForms names each statement m runs directly, in a DO block or in the body of a function
// it defines that the graph migration reader reads as schema on graph_nodes or graph_tuples
// (graphSchemaForms), as the reader admits them in each of those places, for the store's observer
// of a file with no matrix row; nil where m does not parse.
func GraphSchemaForms(m pgmigrate.Migration) []GraphSchemaForm {
	statements, ok := graphStatements(m.SQL)
	if !ok {
		return nil
	}
	definitions := graphDefinitions(statements, true)
	added := graphAddedColumns(statements)
	schema := graphSchemaOf(definitions, hiddenGraphWriters(definitions, added, true), added).withTriggers(statements)
	var forms []GraphSchemaForm
	readBodies(statements, func(s sqlStatement) {
		forms = append(forms, graphSchemaForms(s, schema)...)
	})
	return forms
}

func readBodies(statements []sqlStatement, read func(sqlStatement)) {
	for _, s := range statements {
		if s.node == "DoStmt" || s.node == "CreateFunctionStmt" {
			bodies, _ := executableBodies(s)
			readBodies(bodies, read)
			continue
		}
		read(s)
	}
}

type graphSchema struct {
	functions map[string]sqlStatement
	triggers  map[graphTrigger]bool
	graphColumns
}

type graphTrigger struct{ table, name string }

type graphColumns struct {
	added         map[string]map[string]bool
	qualifiedOnly bool
}

func graphSchemaOf(definitions []graphDefinition, hidden map[string]bool, columns graphColumns) graphSchema {
	functions := map[string]sqlStatement{}
	for _, definition := range definitions {
		function := definition.statement.tree.GetCreateFunctionStmt()
		returns := names(function.GetReturnType().GetNames())
		if len(returns) == 2 && returns[0] == "pg_catalog" {
			returns = returns[1:]
		}
		trigger := len(function.GetParameters()) == 0 && len(returns) == 1 && returns[0] == "trigger" && !function.GetReturnType().GetSetof()
		if trigger && !hidden[definition.name[len(definition.name)-1]] {
			functions[qualifiedFunction(definition.name)] = definition.statement
		}
	}
	return graphSchema{functions: functions, graphColumns: columns}
}

func (schema graphSchema) withTriggers(statements []sqlStatement) graphSchema {
	schema.triggers = map[graphTrigger]bool{}
	for _, s := range statements {
		if s.node != "CreateTrigStmt" || graphSchemaForms(s, schema) == nil {
			continue
		}
		trigger := s.tree.GetCreateTrigStmt()
		schema.triggers[graphTrigger{trigger.GetRelation().GetRelname(), trigger.GetTrigname()}] = true
	}
	return schema
}

func graphAddedColumns(statements []sqlStatement) graphColumns {
	columns := graphColumns{added: map[string]map[string]bool{}, qualifiedOnly: setsSearchPath(statements)}
	readBodies(statements, func(s sqlStatement) {
		alter := s.tree.GetAlterTableStmt()
		table := alter.GetRelation().GetRelname()
		if s.node != "AlterTableStmt" || (table != "graph_nodes" && table != "graph_tuples") {
			return
		}
		for _, raw := range alter.GetCmds() {
			command := raw.GetAlterTableCmd()
			if def := command.GetDef().GetColumnDef(); command.GetSubtype() == pg_query.AlterTableType_AT_AddColumn && rowlessColumn(def, columns.qualifiedOnly) {
				if columns.added[table] == nil {
					columns.added[table] = map[string]bool{}
				}
				columns.added[table][def.GetColname()] = true
			}
		}
	})
	return columns
}

func setsSearchPath(statements []sqlStatement) bool {
	found := false
	look := func(s sqlStatement) {
		if s.tree == nil {
			return
		}
		walk(s.tree.ProtoReflect(), func(m protoreflect.Message) {
			switch n := m.Interface().(type) {
			case *pg_query.VariableSetStmt:
				found = found || strings.EqualFold(n.GetName(), "search_path")
			case *pg_query.FuncCall:
				if parts := names(n.GetFuncname()); len(parts) > 0 && strings.EqualFold(parts[len(parts)-1], "set_config") && len(n.GetArgs()) > 0 {
					setting, _ := bareString(n.GetArgs()[0])
					found = found || strings.EqualFold(setting, "search_path")
				}
			}
		})
	}
	for _, s := range statements {
		look(s)
	}
	readBodies(statements, look)
	return found
}

func qualifiedFunction(parts []string) string {
	if len(parts) == 1 {
		return "public." + parts[0]
	}
	return strings.Join(parts, ".")
}

func graphSchemaForms(s sqlStatement, schema graphSchema) []GraphSchemaForm {
	var table string
	var kinds []GraphSchemaKind
	switch s.node {
	case "AlterTableStmt":
		alter := s.tree.GetAlterTableStmt()
		table = alter.GetRelation().GetRelname()
		for _, raw := range alter.GetCmds() {
			command := raw.GetAlterTableCmd()
			switch command.GetSubtype() {
			case pg_query.AlterTableType_AT_EnableRowSecurity, pg_query.AlterTableType_AT_ForceRowSecurity:
				kinds = append(kinds, GraphSchemaRowSecurity)
			case pg_query.AlterTableType_AT_AddColumn:
				if !rowlessColumn(command.GetDef().GetColumnDef(), schema.qualifiedOnly) {
					return nil
				}
				kinds = append(kinds, GraphSchemaColumn)
			case pg_query.AlterTableType_AT_EnableAlwaysTrig:
				if !schema.triggers[graphTrigger{table, command.GetName()}] {
					return nil
				}
				kinds = append(kinds, GraphSchemaTrigger)
			default:
				return nil
			}
		}
	case "CreatePolicyStmt":
		table, kinds = s.tree.GetCreatePolicyStmt().GetTable().GetRelname(), []GraphSchemaKind{GraphSchemaPolicy}
	case "AlterPolicyStmt":
		table, kinds = s.tree.GetAlterPolicyStmt().GetTable().GetRelname(), []GraphSchemaKind{GraphSchemaPolicy}
	case "RenameStmt":
		if rename := s.tree.GetRenameStmt(); rename.GetRenameType() == pg_query.ObjectType_OBJECT_POLICY {
			table, kinds = rename.GetRelation().GetRelname(), []GraphSchemaKind{GraphSchemaPolicy}
		}
	case "DropStmt":
		if drop := s.tree.GetDropStmt(); drop.GetRemoveType() == pg_query.ObjectType_OBJECT_POLICY && len(drop.GetObjects()) == 1 {
			if parts := names(drop.GetObjects()[0].GetList().GetItems()); len(parts) > 1 {
				table, kinds = parts[len(parts)-2], []GraphSchemaKind{GraphSchemaPolicy}
			}
		}
	case "CreateTrigStmt":
		trigger := s.tree.GetCreateTrigStmt()
		function, defined := schema.functions[qualifiedFunction(names(trigger.GetFuncname()))]
		on := trigger.GetRelation().GetRelname()
		rowBefore := trigger.GetRow() && trigger.GetTiming()&(triggerTypeBefore|triggerTypeInstead) != 0
		keeps := !rowBefore || (trigger.GetEvents()&^(triggerEventInsert|triggerEventUpdate) == 0 && beforeTriggerKeepsRows(function, schema.added[on]))
		if defined && !trigger.GetReplace() && keeps {
			table, kinds = on, []GraphSchemaKind{GraphSchemaTrigger}
		}
	case "IndexStmt":
		index := s.tree.GetIndexStmt()
		kind := GraphSchemaIndex
		if index.GetConcurrent() {
			kind = GraphSchemaConcurrentIndex
		}
		table, kinds = index.GetRelation().GetRelname(), []GraphSchemaKind{kind}
	}
	if table != "graph_nodes" && table != "graph_tuples" {
		return nil
	}
	forms := make([]GraphSchemaForm, len(kinds))
	for i, kind := range kinds {
		forms[i] = GraphSchemaForm{Table: table, Kind: kind}
	}
	return forms
}

const (
	triggerTypeBefore  = 1 << 1
	triggerTypeInstead = 1 << 6
	triggerEventInsert = 1 << 2
	triggerEventUpdate = 1 << 4
)

func beforeTriggerKeepsRows(function sqlStatement, added map[string]bool) bool {
	if functionLanguage(function.tree.GetCreateFunctionStmt()) != "plpgsql" {
		return false
	}
	parsed, failure := plpgsqlFunction(function.text)
	if failure != "" {
		return false
	}
	functions, _ := parsed.([]any)
	if len(functions) != 1 {
		return false
	}
	tree, _ := functions[0].(map[string]any)["PLpgSQL_function"].(map[string]any)
	datums, _ := tree["datums"].([]any)
	newVarno, ok := tree["new_varno"].(float64)
	if !ok {
		return false
	}
	keepsNew := func(varno float64) bool {
		if varno == newVarno || varno < 0 || int(varno) >= len(datums) {
			return false
		}
		datum, _ := datums[int(varno)].(map[string]any)
		field, isField := datum["PLpgSQL_recfield"].(map[string]any)
		if !isField {
			return true
		}
		parent, _ := field["recparentno"].(float64)
		name, _ := field["fieldname"].(string)
		return parent != newVarno || added[name]
	}
	for number, value := range datums {
		if float64(number) == newVarno || float64(number) == old(tree) {
			continue
		}
		datum, _ := value.(map[string]any)
		for _, kind := range []string{"PLpgSQL_var", "PLpgSQL_rec", "PLpgSQL_row"} {
			declared, _ := datum[kind].(map[string]any)
			if name, _ := declared["refname"].(string); strings.EqualFold(name, "new") || strings.EqualFold(name, "old") {
				return false
			}
		}
	}
	var keeps func(any) bool
	keeps = func(value any) bool {
		switch node := value.(type) {
		case []any:
			return !slices.ContainsFunc(node, func(child any) bool { return !keeps(child) })
		case map[string]any:
			for key, child := range node {
				if strings.HasPrefix(key, "PLpgSQL_stmt_") {
					fields, _ := child.(map[string]any)
					switch key {
					case "PLpgSQL_stmt_return":
						if strings.ToLower(strings.TrimSpace(plpgsqlQuery(fields["expr"]))) != "new" {
							return false
						}
					case "PLpgSQL_stmt_assign":
						varno, ok := fields["varno"].(float64)
						if !ok || !keepsNew(varno) {
							return false
						}
					case "PLpgSQL_stmt_execsql":
						if into, _ := fields["into"].(bool); into {
							return false
						}
					case "PLpgSQL_stmt_block", "PLpgSQL_stmt_if", "PLpgSQL_stmt_case", "PLpgSQL_stmt_raise", "PLpgSQL_stmt_perform":
					default:
						return false
					}
				}
				if !keeps(child) {
					return false
				}
			}
		}
		return true
	}
	return keeps(tree["action"])
}

func old(tree map[string]any) float64 {
	number, ok := tree["old_varno"].(float64)
	if !ok {
		return -1
	}
	return number
}

func plpgsqlQuery(value any) string {
	node, _ := value.(map[string]any)
	expr, _ := node["PLpgSQL_expr"].(map[string]any)
	query, _ := expr["query"].(string)
	return query
}

func rowlessColumn(def *pg_query.ColumnDef, qualifiedOnly bool) bool {
	if !addedColumnFields.admits(def.ProtoReflect()) {
		return false
	}
	typeName := def.GetTypeName()
	parts := names(typeName.GetNames())
	switch {
	case len(parts) == 2 && parts[0] == "pg_catalog":
		parts = parts[1:]
	case qualifiedOnly:
		return false
	}
	if !typeNameFields.admits(typeName.ProtoReflect()) || len(typeName.GetArrayBounds()) > 1 || len(parts) != 1 || !slices.Contains(builtinColumnTypes, parts[0]) {
		return false
	}
	for _, raw := range def.GetConstraints() {
		constraint := raw.GetConstraint()
		if !addedConstraintFields.admits(constraint.ProtoReflect()) {
			return false
		}
		switch constraint.GetContype() {
		case pg_query.ConstrType_CONSTR_NULL, pg_query.ConstrType_CONSTR_NOTNULL:
			if constraint.GetRawExpr() != nil {
				return false
			}
		case pg_query.ConstrType_CONSTR_DEFAULT:
			if !constantDefault(constraint.GetRawExpr()) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

var builtinColumnTypes = []string{"text", "int2", "int4", "int8", "bool", "timestamptz", "uuid", "jsonb"}

func constantDefault(expr *pg_query.Node) bool {
	if cast := expr.GetTypeCast(); cast != nil {
		return keyCastFields.admits(cast.ProtoReflect()) && constantDefault(cast.GetArg())
	}
	return constant(expr)
}
