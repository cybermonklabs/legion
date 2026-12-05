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
	objects  map[sqltree.FunctionName][]*pg.RangeVar
}

func readBody(definition string) (body, error) {
	var b body
	tree, err := pgquery.Parse(definition)
	if err != nil {
		return b, err
	}
	if len(tree.Stmts) != 1 || tree.Stmts[0].Stmt.GetCreateFunctionStmt() == nil {
		return b, fmt.Errorf("expected one CREATE FUNCTION with a SQL body")
	}
	return readBodyFrom(tree.Stmts[0].Stmt, definition)
}

func readBodyFrom(stmt *pg.Node, source string) (body, error) {
	b := body{writes: map[string]struct{}{}, calls: map[sqltree.FunctionName]struct{}{}, notifies: map[string]struct{}{}}
	err := WalkBody(stmt, source, b.readSQL, b.walkSQL)
	return b, err
}

// SequenceCall is a direct nextval or setval call. A nil target cannot be attributed.
type SequenceCall struct {
	Function string
	Target   *pg.RangeVar
}

// ReadStoredSequenceCalls reads a migration's function definition with the same body walker
// as the catalog. The caller follows schema calls and resolves sequence ownership in its history.
func ReadStoredSequenceCalls(stmt *pg.Node, source string) ([]sqltree.FunctionName, []SequenceCall, error) {
	b, err := readBodyFrom(stmt, source)
	if err != nil {
		return nil, nil, err
	}
	calls := sortedCalls(b.calls)
	var sequences []SequenceCall
	for _, call := range calls {
		if sqltree.ObjectCall(call) == pg.ObjectType_OBJECT_SEQUENCE {
			for _, target := range b.objects[call] {
				sequences = append(sequences, SequenceCall{Function: call.Name, Target: target})
			}
		}
	}
	return calls, sequences, nil
}

func (b *body) readSQL(sql string) error {
	tree, err := pgquery.Parse(sql)
	if err != nil {
		return err
	}
	return b.walkSQL(tree.ProtoReflect())
}

// Walk protobuf message fields, not a hand-maintained list of expression positions.
// This visits nested queries, writable CTEs, defaults and subexpressions.
func (b *body) walkSQL(tree protoreflect.Message) error {
	return sqltree.Walk(tree, b.readSQLNode)
}

func (b *body) readSQLNode(tree protoreflect.Message) error {
	node := tree.Interface()
	if err := sqltree.CheckStoredStatement(node); err != nil {
		return err
	}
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
	}
	return nil
}

func (b *body) call(fn *pg.FuncCall) error {
	call, ok := sqltree.CallName(fn)
	if !ok {
		return fmt.Errorf("cannot resolve function at SQL offset %d", fn.Location)
	}
	b.calls[call] = struct{}{}
	if sqltree.ObjectCall(call) != pg.ObjectType_OBJECT_TYPE_UNDEFINED {
		if b.objects == nil {
			b.objects = make(map[sqltree.FunctionName][]*pg.RangeVar)
		}
		b.objects[call] = append(b.objects[call], sqltree.RelationArgument(fn))
	}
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
