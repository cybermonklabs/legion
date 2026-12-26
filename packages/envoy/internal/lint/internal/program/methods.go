package program

import (
	"go/ast"
	"go/types"
	"slices"

	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// PoolStatementReceivers are the types whose statement methods run SQL outside any transaction of
// the shared pool: the shared pool's own bare statements, and every pool or connection handed out
// beside it.
var PoolStatementReceivers = []string{
	SharedPool,
	"github.com/jackc/pgx/v5/pgxpool.Pool",
	"github.com/jackc/pgx/v5/pgxpool.Conn",
	"github.com/jackc/pgx/v5.Conn",
}

type databaseMethod struct {
	name      string
	pool      string
	statement bool
	begin     bool
}

func (b *builder) databaseMethod(selector *ast.SelectorExpr) (databaseMethod, bool) {
	selection, ok := b.pass.TypesInfo.Selections[selector]
	if !ok || selection.Kind() == types.FieldVal {
		return databaseMethod{}, false
	}
	method, ok := selection.Obj().(*types.Func)
	if !ok || !slices.Contains(poolStatementMethods, method.Name()) {
		return databaseMethod{}, false
	}
	parameters := method.Signature().Params()
	if parameters.Len() == 0 || !isContext(parameters.At(0).Type()) {
		return databaseMethod{}, false
	}
	found := databaseMethod{
		statement: slices.Contains(statementMethods, method.Name()),
		begin:     poolBegin(selection.Recv(), method.Name()),
	}
	receiver := method.Signature().Recv().Type()
	if !types.IsInterface(receiver) {
		found.pool = namedPath(receiver)
		found.name = found.pool + "." + method.Name()
		return found, slices.Contains(PoolStatementReceivers, found.pool)
	}
	found.name = types.TypeString(receiver, nil) + "." + method.Name()
	if types.IsInterface(selection.Recv()) {
		found.name = types.TypeString(selection.Recv(), nil) + "." + method.Name()
	}
	found.statement = found.statement && mayHoldPool(receiver) && !runsInside(selection.Recv()) &&
		parameters.Len() > 1 && types.Identical(parameters.At(1).Type(), types.Typ[types.String])
	return found, found.statement || found.begin
}

func (b *builder) invocationArgument(c *ast.CallExpr, index int) (ast.Expr, types.Type) {
	if len(c.Args) == 1 {
		if tuple, ok := b.pass.TypesInfo.TypeOf(c.Args[0]).(*types.Tuple); ok {
			if index < tuple.Len() {
				return nil, tuple.At(index).Type()
			}
			return nil, nil
		}
	}
	if index < len(c.Args) {
		argument := c.Args[index]
		return argument, b.pass.TypesInfo.TypeOf(argument)
	}
	return nil, nil
}

func (b *builder) readDatabaseCall(n *node, c *ast.CallExpr) {
	selector, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr)
	if !ok {
		return
	}
	method, ok := b.databaseMethod(selector)
	if !ok {
		return
	}
	receiver := selector.X
	receiverType := b.pass.TypesInfo.TypeOf(receiver)
	offset := 0
	if b.pass.TypesInfo.Selections[selector].Kind() == types.MethodExpr {
		receiver, receiverType = b.invocationArgument(c, 0)
		offset = 1
	}
	if method.pool == "" && receiverType != nil && runsInside(receiverType) {
		return
	}
	if method.begin {
		origins := []*origin{{kind: FromNothing, at: c.Pos(), in: n.declared(), what: "a database call's context the summary cannot read"}}
		if context, _ := b.invocationArgument(c, offset); context != nil {
			origins = b.contextOrigins(n, context, map[*types.Var]bool{})
		}
		n.begins = append(n.begins, beginOf{at: c.Pos(), origins: origins})
	}
	statementSQL := SQL{Param: -1}
	if method.statement {
		if argument, _ := b.invocationArgument(c, offset+1); argument != nil {
			statementSQL = *b.sql(n, argument)
		}
	}
	if method.pool != "" {
		pool := Pool{At: b.pos(c.Pos()), Receiver: method.pool, Method: selector.Sel.Name}
		if method.statement {
			pool.SQL = &statementSQL
		} else {
			pool.ReadOnly = readOnly(c)
		}
		n.function.Pools = append(n.function.Pools, pool)
		return
	}
	if method.statement {
		statement := InterfaceStatement{At: b.pos(c.Pos()), Receiver: -1, SQL: statementSQL}
		if receiver != nil {
			if index, ok := b.parameter(n, receiver); ok && !n.assigned[index] {
				statement.Receiver = index
			}
		}
		n.function.Interfaces = append(n.function.Interfaces, statement)
		n.interfaceMethods = append(n.interfaceMethods, method.name)
	}
}

func (b *builder) sql(n *node, expression ast.Expr) *SQL {
	if index, ok := b.parameter(n, expression); ok && !n.assigned[index] {
		return &SQL{Param: index}
	}
	text, known := b.fold.Text(expression)
	return &SQL{Param: -1, Text: sqltext.Collapse(text), Known: known}
}
