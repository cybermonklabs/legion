package catalogstore

import (
	"fmt"

	pg "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqltree"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type body struct {
	writes   map[string]struct{}
	calls    map[sqltree.FunctionName]struct{}
	notifies map[string]struct{}
}

func readBody(language, definition string) (body, error) {
	b := body{map[string]struct{}{}, map[sqltree.FunctionName]struct{}{}, map[string]struct{}{}}
	if language == "plpgsql" {
		return b, sqltree.WalkPLpgSQL(definition, b.readSQL)
	}
	tree, err := pgquery.Parse(definition)
	if err != nil {
		return b, err
	}
	if len(tree.Stmts) != 1 || tree.Stmts[0].Stmt.GetCreateFunctionStmt() == nil {
		return b, fmt.Errorf("expected one CREATE FUNCTION with a SQL body")
	}
	return b, sqltree.WalkBody(tree.Stmts[0].Stmt, definition, b.readSQL, b.walkSQL)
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
	return sqltree.Walk(tree, b.readSQLNode)
}

func (b body) readSQLNode(tree protoreflect.Message) error {
	node := tree.Interface()
	targets, readable := sqltree.WriteTargets(node)
	if !readable {
		return fmt.Errorf("%s", sqltree.TruncateCascade)
	}
	for _, rel := range targets {
		if rel == nil {
			return fmt.Errorf("cannot read SQL statement %T", node)
		}
		b.writes[sqltree.RelationName(rel)] = struct{}{}
	}
	switch n := node.(type) {
	case *pg.NotifyStmt:
		b.notifies[n.Conditionname] = struct{}{}
	case *pg.FuncCall:
		return b.call(n)
	case *pg.ExecuteStmt, *pg.DoStmt:
		return fmt.Errorf("cannot read SQL statement %T", n)
	}
	return nil
}

func (b body) call(fn *pg.FuncCall) error {
	call, ok := sqltree.CallName(fn)
	if !ok {
		return fmt.Errorf("cannot resolve function at SQL offset %d", fn.Location)
	}
	b.calls[call] = struct{}{}
	if call.Name == "pg_notify" && (call.Schema == "" || call.Schema == "pg_catalog") {
		for i, arg := range fn.Args {
			if named := arg.GetNamedArgExpr(); named != nil {
				if named.Name != "channel" {
					continue
				}
				arg = named.Arg
			} else if i != 0 {
				continue
			}
			if value, ok := sqltree.ConstantString(arg); ok {
				b.notifies[value] = struct{}{}
				return nil
			}
			break
		}
		return fmt.Errorf("pg_notify channel is not a constant string")
	}
	return nil
}
