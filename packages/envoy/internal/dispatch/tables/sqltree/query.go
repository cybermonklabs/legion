package sqltree

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// ConstantString returns the text of an expression that is a constant, a cast of one to text, or
// constants joined with ||.
func ConstantString(n *pg.Node) (string, bool) {
	if s := n.GetAConst().GetSval(); s != nil {
		return s.Sval, true
	}
	if op := n.GetAExpr(); op != nil && op.Kind == pg.A_Expr_Kind_AEXPR_OP && len(op.Name) == 1 && op.Name[0].GetString_().GetSval() == "||" {
		left, leftOK := ConstantString(op.Lexpr)
		right, rightOK := ConstantString(op.Rexpr)
		if leftOK && rightOK {
			return left + right, true
		}
	}
	if cast := n.GetTypeCast(); cast != nil && len(cast.TypeName.Typmods) == 0 && len(cast.TypeName.ArrayBounds) == 0 && isType(cast.TypeName, "text") {
		return ConstantString(cast.Arg)
	}
	return "", false
}

var formatArgument = regexp.MustCompile(`%([0-9]+\$)?[-0-9*]*[sIL%]`)

// ConstantQuery returns the SQL of an expression that runs as a query: constant text, or a format
// call whose constant template names each of its tables.
func ConstantQuery(value *pg.Node) (string, error) {
	if text, ok := ConstantString(value); ok {
		return text, nil
	}
	name, ok := FunctionName{}, false
	call := value.GetFuncCall()
	if call != nil {
		name, ok = CallName(call)
	}
	if !ok || name.Name != "format" || name.Schema != "" && name.Schema != "pg_catalog" || len(call.Args) == 0 {
		return "", errors.New("needs constant text or a constant format template with a fixed table")
	}
	template, ok := ConstantString(call.Args[0])
	if !ok {
		return "", errors.New("format template is not constant")
	}
	sample := formatArgument.ReplaceAllStringFunc(template, func(argument string) string {
		switch argument[len(argument)-1] {
		case '%':
			return "%"
		case 'I':
			return "__owner_format_identifier__"
		case 'L':
			return "'1'"
		default:
			return "1"
		}
	})
	parsed, err := pgquery.Parse(sample)
	if err != nil {
		return "", fmt.Errorf("template has no readable fixed table: %w", err)
	}
	err = Walk(parsed.ProtoReflect(), func(node protoreflect.Message) error {
		if relation, ok := node.Interface().(*pg.RangeVar); ok &&
			(strings.Contains(relation.Relname, "__owner_format_identifier__") || strings.Contains(relation.Schemaname, "__owner_format_identifier__")) {
			return errors.New("format template takes its table from a placeholder")
		}
		return nil
	})
	return sample, err
}

// TextParameter is a parameter of a statement whose text PostgreSQL reads as SQL or as the name of
// a table, with the byte offset of its $ sign. Query marks the text that runs.
type TextParameter struct {
	Number, Offset int
	Query          bool
}

// TextParameters lists the parameters of a statement that name a table or hold a query.
func TextParameters(sql string) ([]TextParameter, error) {
	parsed, err := pgquery.Parse(sql)
	if err != nil {
		return nil, err
	}
	var parameters []TextParameter
	add := func(node *pg.Node, query bool) {
		if cast := node.GetTypeCast(); cast != nil && isType(cast.TypeName, "text") {
			node = cast.Arg
		}
		if parameter := node.GetParamRef(); parameter != nil {
			parameters = append(parameters, TextParameter{int(parameter.Number), int(parameter.Location), query})
		}
	}
	err = Walk(parsed.ProtoReflect(), func(node protoreflect.Message) error {
		switch n := node.Interface().(type) {
		case *pg.TypeCast:
			if isType(n.TypeName, "regclass") {
				add(n.Arg, false)
			}
		case *pg.FuncCall:
			if name, ok := CallName(n); ok && name.Name == "ts_stat" && len(n.Args) != 0 {
				add(n.Args[0], true)
				if call := n.Args[0].GetFuncCall(); call != nil && len(call.Args) != 0 {
					add(call.Args[0], true)
				}
			}
		}
		return nil
	})
	return parameters, err
}

func isType(name *pg.TypeName, want string) bool {
	if name == nil || len(name.Names) == 0 {
		return false
	}
	last := len(name.Names) - 1
	return name.Names[last].GetString_().GetSval() == want && (last == 0 || last == 1 && name.Names[0].GetString_().GetSval() == "pg_catalog")
}
