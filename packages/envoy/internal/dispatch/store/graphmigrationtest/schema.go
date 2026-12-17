package graphmigrationtest

import (
	"slices"
	"strings"

	pg_query "github.com/pganalyze/pg_query_go/v6"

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
	schema := graphSchemaOf(definitions, hiddenGraphWriters(definitions, added, true), added)
	var forms []GraphSchemaForm
	readBodies(statements, func(s sqlStatement) {
		forms = append(forms, graphSchemaForms(s, schema)...)
	})
	return forms
}

// readBodies calls read with each statement of statements but a DO block and a function
// definition, and, for those, with each statement of their executable bodies, at any depth.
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

// graphSchema is what a file's own statements say about its schema forms: the functions it
// defines outside its hidden writers, by their whole names (qualifiedFunction), which a trigger
// on a graph data table may execute, and the columns it adds to each graph data table with a
// rowless ADD COLUMN (graphAddedColumns), the only columns a BEFORE trigger's function may fill
// (beforeTriggerKeepsRows).
type graphSchema struct {
	functions map[string]sqlStatement
	added     map[string]map[string]bool
}

// graphSchemaOf builds a file's graphSchema from its definitions, leaving out hidden and every
// definition PostgreSQL would not bind a trigger to: one with parameters, or one that returns
// anything but trigger. A trigger of a hidden writer stays a graph write, which callOfHiddenWriter
// also finds, and so does a trigger that names a function the file defines only with parameters,
// which binds to a zero-argument function of that name defined elsewhere.
func graphSchemaOf(definitions []graphDefinition, hidden map[string]bool, added map[string]map[string]bool) graphSchema {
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
	return graphSchema{functions: functions, added: added}
}

// graphAddedColumns maps graph_nodes and graph_tuples to the columns statements add to each with
// a rowless ADD COLUMN (rowlessColumn), directly, in a DO block or in a defined function's body.
func graphAddedColumns(statements []sqlStatement) map[string]map[string]bool {
	added := map[string]map[string]bool{}
	readBodies(statements, func(s sqlStatement) {
		alter := s.tree.GetAlterTableStmt()
		table := alter.GetRelation().GetRelname()
		if s.node != "AlterTableStmt" || (table != "graph_nodes" && table != "graph_tuples") {
			return
		}
		for _, raw := range alter.GetCmds() {
			command := raw.GetAlterTableCmd()
			if def := command.GetDef().GetColumnDef(); command.GetSubtype() == pg_query.AlterTableType_AT_AddColumn && rowlessColumn(def) {
				if added[table] == nil {
					added[table] = map[string]bool{}
				}
				added[table][def.GetColname()] = true
			}
		}
	})
	return added
}

// qualifiedFunction joins a function name's parts, reading an unqualified name as public's, the
// schema the migrations run in. A trigger is schema only for a function of the same whole name, so
// a trigger that executes another schema's function of a defined name stays a graph write.
func qualifiedFunction(parts []string) string {
	if len(parts) == 1 {
		return "public." + parts[0]
	}
	return strings.Join(parts, ".")
}

// graphSchemaForms reads s as DDL on graph_nodes or graph_tuples that writes no row of the table,
// one form for each statement or command of an ALTER TABLE: ENABLE or FORCE ROW LEVEL SECURITY;
// CREATE, ALTER (its RENAME included) or DROP POLICY; ADD COLUMN of a column that writes no value
// (rowlessColumn); CREATE TRIGGER, not OR REPLACE, that executes a function of schema, where a
// BEFORE trigger's function also keeps every row (beforeTriggerKeepsRows); CREATE INDEX,
// concurrent or not. It is nil for any other statement, for another table, and for an ALTER TABLE
// with any other command, such as one that rewrites the table.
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
				if !rowlessColumn(command.GetDef().GetColumnDef()) {
					return nil
				}
				kinds = append(kinds, GraphSchemaColumn)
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
		before := trigger.GetTiming()&(triggerTypeBefore|triggerTypeInstead) != 0
		if defined && !trigger.GetReplace() && (!before || beforeTriggerKeepsRows(function, schema.added[on])) {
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

// The timing bits of CreateTrigStmt.timing, PostgreSQL's TRIGGER_TYPE_BEFORE and
// TRIGGER_TYPE_INSTEAD (catalog/pg_trigger.h); an AFTER trigger sets neither.
const (
	triggerTypeBefore  = 1 << 1
	triggerTypeInstead = 1 << 6
)

// beforeTriggerKeepsRows says whether function, the function a BEFORE trigger executes, hands back
// every row as it came but for the columns in added: it is PL/pgSQL, every RETURN returns new, it
// assigns no field of new but one of added and never new itself, it selects into nothing, and it
// holds no statement outside blocks, IF, CASE, RAISE, PERFORM, assignments, returns and SQL. A
// BEFORE trigger that returns null drops the row a later write sends, and one that assigns a key
// rewrites it, which no graph transaction records, as a rule that does the same is refused.
func beforeTriggerKeepsRows(function sqlStatement, added map[string]bool) bool {
	if functionLanguage(function.tree.GetCreateFunctionStmt()) != "plpgsql" {
		return false
	}
	parsed, failure := plpgsqlFunction(function.text)
	if failure != "" {
		return false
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
						target, _, _ := strings.Cut(plpgsqlQuery(fields["expr"]), ":=")
						target = strings.ToLower(strings.Join(strings.Fields(target), ""))
						column, field := strings.CutPrefix(target, "new.")
						if target == "new" || (field && !added[strings.Trim(column, `"`)]) {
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
	return keeps(parsed)
}

// plpgsqlQuery is the SQL text of a PL/pgSQL expression node, "" where value is none.
func plpgsqlQuery(value any) string {
	node, _ := value.(map[string]any)
	expr, _ := node["PLpgSQL_expr"].(map[string]any)
	query, _ := expr["query"].(string)
	return query
}

// rowlessColumn says whether ADD COLUMN of def writes no value into any row: def sets no field
// outside addedColumnFields, its type is one of builtinColumnTypes or a one-dimensional array of
// one, and its only constraints are NULL, NOT NULL and a DEFAULT of a constant or a cast of one.
// The reader has no catalog, so any other type may be a domain, whose own default or check
// PostgreSQL applies to every row, or a serial, which it expands into a nextval() default. A
// volatile or computed default, an identity, a generated column, a reference and a check are
// outside the form.
func rowlessColumn(def *pg_query.ColumnDef) bool {
	if !addedColumnFields.admits(def.ProtoReflect()) {
		return false
	}
	typeName := def.GetTypeName()
	parts := names(typeName.GetNames())
	if len(parts) == 2 && parts[0] == "pg_catalog" {
		parts = parts[1:]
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

// builtinColumnTypes is each type, by its pg_catalog name, a rowless ADD COLUMN may add: text,
// smallint, integer, bigint, boolean, timestamptz, uuid and jsonb.
var builtinColumnTypes = []string{"text", "int2", "int4", "int8", "bool", "timestamptz", "uuid", "jsonb"}

// constantDefault says whether a column default is a constant or a cast of one: a value every
// existing row reads the same, so adding the column changes no row's data.
func constantDefault(expr *pg_query.Node) bool {
	if cast := expr.GetTypeCast(); cast != nil {
		return keyCastFields.admits(cast.ProtoReflect()) && constantDefault(cast.GetArg())
	}
	return constant(expr)
}
