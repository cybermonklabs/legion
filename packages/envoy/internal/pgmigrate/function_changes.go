package pgmigrate

import (
	"fmt"

	"github.com/jackc/pgx/v5"
	pg_query "github.com/pganalyze/pg_query_go/v6"
)

// FunctionChange is one CREATE FUNCTION or CREATE PROCEDURE of a migration, or one DROP FUNCTION,
// DROP PROCEDURE or DROP ROUTINE of a name. Name is the name as the text writes it, its schema
// where it gives one, each part as the parser reads it. Arguments are the input argument types,
// each rendered as identifierName renders a name (typeText), which tell one overload from another;
// a drop that names no argument list has ArgumentsGiven false and drops every overload of its name.
// Definition is the statement's text for a definition and empty for a drop.
type FunctionChange struct {
	Name           pgx.Identifier
	Arguments      []string
	ArgumentsGiven bool
	Definition     string
}

// FunctionChanges reads the function definitions and drops of sql, in order, through the shared
// parseTree and parsedStatementsOf readers, without collecting treeNames. Text the parser or
// statement reader cannot read is refused, and a parser trap refuses every later text in this process.
func FunctionChanges(sql string) ([]FunctionChange, error) {
	var statements []statement
	ok := false
	if tree, err := parseTree(sql); err == nil {
		statements, ok = parsedStatementsOf(sql, tree)
	}
	if !ok {
		return nil, fmt.Errorf("read function definitions: cannot parse %q", firstLine(sql))
	}
	var changes []FunctionChange
	for _, s := range statements {
		if create := s.tree.GetCreateFunctionStmt(); create != nil {
			change := FunctionChange{Name: names(create.GetFuncname()), ArgumentsGiven: true, Definition: s.text}
			for _, node := range create.GetParameters() {
				parameter := node.GetFunctionParameter()
				switch parameter.GetMode() {
				case pg_query.FunctionParameterMode_FUNC_PARAM_OUT, pg_query.FunctionParameterMode_FUNC_PARAM_TABLE:
					continue
				}
				change.Arguments = append(change.Arguments, typeText(parameter.GetArgType()))
			}
			changes = append(changes, change)
			continue
		}
		drop := s.tree.GetDropStmt()
		if drop == nil {
			continue
		}
		switch drop.GetRemoveType() {
		case pg_query.ObjectType_OBJECT_FUNCTION, pg_query.ObjectType_OBJECT_PROCEDURE, pg_query.ObjectType_OBJECT_ROUTINE:
		default:
			continue
		}
		for _, object := range drop.GetObjects() {
			with := object.GetObjectWithArgs()
			change := FunctionChange{Name: names(with.GetObjname()), ArgumentsGiven: !with.GetArgsUnspecified()}
			for _, argument := range with.GetObjargs() {
				change.Arguments = append(change.Arguments, typeText(argument.GetTypeName()))
			}
			changes = append(changes, change)
		}
	}
	return changes, nil
}

// typeText is a type name as identifierName renders a name, each part apart, so a quoted name with
// a dot stays one part and never reads as a schema's type, with [] for an array.
func typeText(t *pg_query.TypeName) string {
	text := identifierName(names(t.GetNames()))
	if len(t.GetArrayBounds()) > 0 {
		text += "[]"
	}
	return text
}
