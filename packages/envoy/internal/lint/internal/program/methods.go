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
	if receiver := method.Signature().Recv().Type(); !types.IsInterface(receiver) {
		found.pool = namedPath(receiver)
		found.name = found.pool + "." + method.Name()
		return found, slices.Contains(PoolStatementReceivers, found.pool)
	}
	found.name = types.TypeString(selection.Recv(), nil) + "." + method.Name()
	found.statement = found.statement && mayHoldPool(selection.Recv()) &&
		parameters.Len() > 1 && types.Identical(parameters.At(1).Type(), types.Typ[types.String])
	return found, found.statement || found.begin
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
	receiver, args := selector.X, b.arguments(c)
	if b.pass.TypesInfo.Selections[selector].Kind() == types.MethodExpr {
		if len(c.Args) == 0 {
			return
		}
		receiver = c.Args[0]
	}
	if method.pool == "" && runsInside(b.pass.TypesInfo.TypeOf(receiver)) {
		return
	}
	if method.begin && len(args) > 0 {
		n.begins = append(n.begins, beginOf{at: c.Pos(), origins: b.contextOrigins(n, args[0], map[*types.Var]bool{})})
	}
	if method.pool != "" {
		pool := Pool{At: b.pos(c.Pos()), Receiver: method.pool, Method: selector.Sel.Name}
		if method.statement && len(args) > 1 {
			pool.SQL = b.sql(n, args[1])
		}
		if !method.statement {
			pool.ReadOnly = readOnly(c)
		}
		n.function.Pools = append(n.function.Pools, pool)
		return
	}
	if method.statement && len(args) > 1 {
		statement := InterfaceStatement{At: b.pos(c.Pos()), Receiver: -1, SQL: *b.sql(n, args[1])}
		if index, ok := b.parameter(n, receiver); ok && !n.assigned[index] {
			statement.Receiver = index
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
