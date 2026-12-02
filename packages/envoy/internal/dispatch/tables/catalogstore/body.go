package catalogstore

import (
	"fmt"

	pg "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type callName struct{ schema, name string }

func (n callName) String() string {
	if n.schema == "" {
		return n.name
	}
	return n.schema + "." + n.name
}

type body struct {
	writes   map[string]struct{}
	calls    map[callName]struct{}
	notifies map[string]struct{}
}

func readBody(language, definition string) (body, error) {
	b := body{map[string]struct{}{}, map[callName]struct{}{}, map[string]struct{}{}}
	switch language {
	case "sql":
		return b, b.readSQLFunction(definition)
	case "plpgsql":
		return b, b.readPLpgSQL(definition)
	default:
		return b, fmt.Errorf("cannot read functions in language %s", language)
	}
}

func (b body) readSQLFunction(definition string) error {
	tree, err := pgquery.Parse(definition)
	if err != nil {
		return err
	}
	if len(tree.Stmts) == 1 {
		if fn := tree.Stmts[0].Stmt.GetCreateFunctionStmt(); fn != nil {
			// SQL-standard BEGIN ATOMIC and RETURN bodies are already parsed in the definition.
			if fn.SqlBody != nil {
				return b.walkSQL(fn.SqlBody.ProtoReflect())
			}
			for _, option := range fn.Options {
				if elem := option.GetDefElem(); elem.GetDefname() == "as" {
					if items := elem.Arg.GetList().GetItems(); len(items) == 1 && items[0].GetString_() != nil {
						return b.readSQL(items[0].GetString_().Sval)
					}
				}
			}
		}
	}
	return fmt.Errorf("expected one CREATE FUNCTION with a SQL body")
}

func (b body) readSQL(sql string) error {
	tree, err := pgquery.Parse(sql)
	if err != nil {
		return err
	}
	return b.walkSQL(tree.ProtoReflect())
}

// Walk protobuf message fields, not a hand-maintained list of expression positions.
// This visits nested queries, writable CTEs, defaults, subexpressions and CALL arguments.
func (b body) walkSQL(tree protoreflect.Message) error {
	switch n := tree.Interface().(type) {
	case *pg.InsertStmt:
		b.write(n.Relation)
	case *pg.UpdateStmt:
		b.write(n.Relation)
	case *pg.DeleteStmt:
		b.write(n.Relation)
	case *pg.MergeStmt:
		b.write(n.Relation)
	case *pg.CopyStmt:
		if n.IsFrom {
			b.write(n.Relation)
		}
	case *pg.TruncateStmt:
		for _, rel := range n.Relations {
			b.write(rel.GetRangeVar())
		}
	case *pg.NotifyStmt:
		b.notifies[n.Conditionname] = struct{}{}
	case *pg.FuncCall:
		if err := b.call(n); err != nil {
			return err
		}
	case *pg.ExecuteStmt, *pg.DoStmt:
		return fmt.Errorf("cannot read SQL statement %T", n)
	}
	var err error
	tree.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		if field.Message() == nil {
			return true
		}
		if field.IsList() {
			list := value.List()
			for i := range list.Len() {
				if err = b.walkSQL(list.Get(i).Message()); err != nil {
					return false
				}
			}
		} else {
			err = b.walkSQL(value.Message())
		}
		return err == nil
	})
	return err
}

func (b body) write(rel *pg.RangeVar) {
	name := rel.Relname
	if rel.Schemaname != "" && rel.Schemaname != "public" {
		name = rel.Schemaname + "." + name
	}
	if rel.Catalogname != "" {
		name = rel.Catalogname + "." + rel.Schemaname + "." + rel.Relname
	}
	b.writes[name] = struct{}{}
}

func (b body) call(fn *pg.FuncCall) error {
	var call callName
	switch len(fn.Funcname) {
	case 1:
		call.name = fn.Funcname[0].GetString_().GetSval()
	case 2:
		call.schema = fn.Funcname[0].GetString_().GetSval()
		call.name = fn.Funcname[1].GetString_().GetSval()
	default:
		return fmt.Errorf("cannot resolve function at SQL offset %d", fn.Location)
	}
	b.calls[call] = struct{}{}
	if call.name == "pg_notify" && (call.schema == "" || call.schema == "pg_catalog") {
		for i, arg := range fn.Args {
			if named := arg.GetNamedArgExpr(); named != nil {
				if named.Name != "channel" {
					continue
				}
				arg = named.Arg
			} else if i != 0 {
				continue
			}
			if value, ok := constantString(arg); ok {
				b.notifies[value] = struct{}{}
				return nil
			}
			break
		}
		return fmt.Errorf("pg_notify channel is not a constant string")
	}
	return nil
}

func constantString(n *pg.Node) (string, bool) {
	if s := n.GetAConst().GetSval(); s != nil {
		return s.Sval, true
	}
	if op := n.GetAExpr(); op != nil && op.Kind == pg.A_Expr_Kind_AEXPR_OP && len(op.Name) == 1 && op.Name[0].GetString_().GetSval() == "||" {
		left, leftOK := constantString(op.Lexpr)
		right, rightOK := constantString(op.Rexpr)
		if leftOK && rightOK {
			return left + right, true
		}
	}
	if cast := n.GetTypeCast(); cast != nil && len(cast.TypeName.Typmods) == 0 && len(cast.TypeName.ArrayBounds) == 0 {
		names := cast.TypeName.Names
		if len(names) == 1 && names[0].GetString_().GetSval() == "text" ||
			len(names) == 2 && names[0].GetString_().GetSval() == "pg_catalog" && names[1].GetString_().GetSval() == "text" {
			return constantString(cast.Arg)
		}
	}
	return "", false
}
