package program

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

func (s *Sink) endsNoRows(variable *types.Var, use ast.Node) bool {
	held := s.assignmentsOf(variable)
	if held.unread {
		return false
	}
	single := len(held.values) == 1
	if slices.Contains(s.params, variable) {
		single = len(held.values) == 0
	}
	var path []ast.Node
	ast.Inspect(s.body, func(visited ast.Node) bool {
		if visited == nil || len(path) > 0 && path[len(path)-1] == use {
			return false
		}
		if visited.Pos() > use.Pos() || visited.End() < use.End() {
			return false
		}
		path = append(path, visited)
		return visited != use
	})
	for depth, enclosing := range path {
		var list []ast.Stmt
		switch block := enclosing.(type) {
		case *ast.BlockStmt:
			list = block.List
		case *ast.CaseClause:
			if depth+1 < len(path) && depth >= 2 && s.caseExcludesNoRows(path[depth-2], block, variable) && (single || !s.assignedBefore(variable, block, use.Pos())) {
				return true
			}
			list = block.Body
		case *ast.CommClause:
			list = block.Body
		case *ast.IfStmt:
			if depth+1 < len(path) && block.Else != nil && path[depth+1] == block.Else && s.testsNoRows(block.Cond, variable) &&
				(single || !s.assignedBefore(variable, block.Else, block.Else.End())) {
				return true
			}
			if depth+1 < len(path) && path[depth+1] == block.Body && s.excludesNoRows(block.Cond, variable) && !s.assignedBefore(variable, block.Body, use.Pos()) {
				return true
			}
			continue
		default:
			continue
		}
		if depth+1 >= len(path) {
			continue
		}
		for index, statement := range list {
			if statement == path[depth+1] {
				break
			}
			if s.leavesOnNoRows(statement, variable) &&
				(single || !slices.ContainsFunc(list[index+1:], func(each ast.Stmt) bool { return s.assignedBefore(variable, each, each.End()) })) {
				return true
			}
		}
	}
	return false
}

func (s *Sink) caseExcludesNoRows(statement ast.Node, clause *ast.CaseClause, variable *types.Var) bool {
	switched, ok := statement.(*ast.SwitchStmt)
	if !ok || switched.Tag != nil {
		return false
	}
	if len(clause.List) == 1 && s.excludesNoRows(clause.List[0], variable) {
		return true
	}
	for _, each := range switched.Body.List {
		earlier := each.(*ast.CaseClause)
		if earlier == clause {
			break
		}
		if len(earlier.List) == 1 && s.testsNoRows(earlier.List[0], variable) {
			return true
		}
	}
	return false
}

func (s *Sink) assignedBefore(variable *types.Var, body ast.Node, before token.Pos) bool {
	found := false
	target := func(expression ast.Expr) {
		if ident, ok := ast.Unparen(expression).(*ast.Ident); ok && ident.Pos() < before && s.info.ObjectOf(ident) == variable {
			found = true
		}
	}
	ast.Inspect(body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.AssignStmt:
			for _, each := range x.Lhs {
				target(each)
			}
		case *ast.IncDecStmt:
			target(x.X)
		case *ast.UnaryExpr:
			if x.Op == token.AND {
				target(x.X)
			}
		case *ast.RangeStmt:
			if x.Key != nil {
				target(x.Key)
			}
			if x.Value != nil {
				target(x.Value)
			}
		}
		return !found
	})
	return found
}

func (s *Sink) leavesOnNoRows(statement ast.Stmt, variable *types.Var) bool {
	branch, ok := statement.(*ast.IfStmt)
	if !ok || branch.Else != nil || len(branch.Body.List) == 0 || !s.testsNoRows(branch.Cond, variable) {
		return false
	}
	switch last := branch.Body.List[len(branch.Body.List)-1].(type) {
	case *ast.ReturnStmt, *ast.BranchStmt:
		return true
	case *ast.ExprStmt:
		if c, ok := last.X.(*ast.CallExpr); ok {
			if ident, ok := ast.Unparen(c.Fun).(*ast.Ident); ok && ident.Name == "panic" {
				return true
			}
		}
	}
	return false
}

func (s *Sink) testsNoRows(condition ast.Expr, variable *types.Var) bool {
	return s.testsNoRowsIn(condition, variable, map[*types.Func]bool{})
}

func (s *Sink) testsNoRowsIn(condition ast.Expr, variable *types.Var, seen map[*types.Func]bool) bool {
	switch x := ast.Unparen(condition).(type) {
	case *ast.BinaryExpr:
		return x.Op == token.LOR && (s.testsNoRowsIn(x.X, variable, seen) || s.testsNoRowsIn(x.Y, variable, seen))
	case *ast.CallExpr:
		fn := calledFunc(s.info, x)
		if errorsTest(fn) == "Is" {
			if len(x.Args) != 2 {
				return false
			}
			if ident, ok := ast.Unparen(x.Args[0]).(*ast.Ident); !ok || s.info.Uses[ident] != variable {
				return false
			}
			sentinel := s.objectVar(x.Args[1])
			return sentinel != nil && packageLevel(sentinel) && objectName(sentinel) == pgxPath+".ErrNoRows"
		}
		if fn == nil || s.bodies == nil || seen[fn] {
			return false
		}
		seen[fn] = true
		body := s.bodies(fn)
		if body == nil || len(body.List) != 1 {
			return false
		}
		returned, ok := body.List[0].(*ast.ReturnStmt)
		if !ok || len(returned.Results) != 1 {
			return false
		}
		for index, argument := range x.Args {
			if ident, ok := ast.Unparen(argument).(*ast.Ident); ok && s.info.Uses[ident] == variable && index < fn.Signature().Params().Len() &&
				s.testsNoRowsIn(returned.Results[0], fn.Signature().Params().At(index), seen) {
				return true
			}
		}
	}
	return false
}

// ReadBodies lets the sink read the body of each function of its package, which body answers (nil
// for one it does not hold), so a test of pgx.ErrNoRows through a helper counts (testsNoRows).
func (s *Sink) ReadBodies(body func(*types.Func) *ast.BlockStmt) {
	s.bodies = body
}

func (s *Sink) excludesNoRows(condition ast.Expr, variable *types.Var) bool {
	switch x := ast.Unparen(condition).(type) {
	case *ast.UnaryExpr:
		return x.Op == token.NOT && s.testsNoRows(x.X, variable)
	case *ast.BinaryExpr:
		return x.Op == token.LAND && (s.excludesNoRows(x.X, variable) || s.excludesNoRows(x.Y, variable))
	}
	return false
}

func pgxType(t types.Type, names ...string) bool {
	name, found := strings.CutPrefix(namedName(t), pgxPath+".")
	return found && slices.Contains(names, name)
}

func (s *Sink) collected(c *ast.CallExpr, fn *types.Func) (Origin, bool) {
	if fn.Pkg().Path() != pgxPath || fn.Signature().Recv() != nil || len(c.Args) < 2 {
		return Origin{}, false
	}
	own := Origin{Kind: ReadDatabase}
	switch fn.Name() {
	case "CollectOneRow", "CollectExactlyOneRow":
		own = Origin{Kind: ReadNotFound, At: c.Pos()}
	case "CollectRows", "BeginTxFunc":
	case "ForEachRow":
		elements, ok := s.literalElements(c.Args[1])
		if !ok || slices.ContainsFunc(elements, func(element ast.Expr) bool { return !Inert(s.info.TypeOf(element)) }) {
			return s.unreadOf(c), true
		}
	default:
		return Origin{}, false
	}
	return either([]Origin{own, s.callback(c, len(c.Args)-1)}), true
}

var guardedReads = map[string]guardedParams{
	report.ModulePath + "/internal/dispatch/store.LockOwnerAndRead":  {statement: 3, dest: 5},
	report.ModulePath + "/internal/dispatch/store.LockOwnersAndRead": {statement: 3, dest: 5},
}

var guardedScanners = map[string]bool{report.ModulePath + "/internal/dispatch/store.guardedRead": true}

type guardedParams struct {
	statement, dest int
}

func (s *Sink) guardedRead(c *ast.CallExpr, fn *types.Func, read guardedParams, index int) Origin {
	own := Origin{Kind: ReadResult, Value: index, Call: c}
	if s.handsOn(c, fn, read) {
		return own
	}
	destinations := c.Args[min(read.dest, len(c.Args)):]
	inert, variadic := s.scanDestinations(&ast.CallExpr{Args: destinations, Ellipsis: c.Ellipsis})
	if !inert || variadic > 0 {
		return either([]Origin{own, s.unreadOf(c)})
	}
	if one, pin := s.rowPin(c); !one {
		return either([]Origin{{Kind: ReadNotFound, Name: pin, At: c.Pos()}, own})
	}
	return own
}

func (s *Sink) handsOn(c *ast.CallExpr, fn *types.Func, read guardedParams) bool {
	if read.statement >= len(c.Args) {
		return false
	}
	statement, ok := ast.Unparen(c.Args[read.statement]).(*ast.Ident)
	if !ok {
		return false
	}
	variable, _ := s.info.Uses[statement].(*types.Var)
	for name, caller := range guardedReads {
		owner, _ := fn.Pkg().Scope().Lookup(name[strings.LastIndexByte(name, '.')+1:]).(*types.Func)
		if owner != nil && owner.FullName() == name && caller.statement < owner.Signature().Params().Len() &&
			variable == owner.Signature().Params().At(caller.statement) && slices.Contains(s.params, variable) && s.unassigned(caller.statement) {
			return true
		}
	}
	return false
}

func (s *Sink) guardedStatement(c *ast.CallExpr) bool {
	fn := calledFunc(s.info, c)
	if fn == nil {
		return false
	}
	read, ok := guardedReads[fn.FullName()]
	return ok && !s.handsOn(c, fn, read)
}

func (s *Sink) oneRow(c *ast.CallExpr, fn *types.Func, index int) (Origin, bool) {
	selector, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr)
	if !ok || fn.Name() != "Scan" || fn.Signature().Recv() == nil {
		return Origin{}, false
	}
	if s.recv != nil && guardedScanners[namedName(s.recv.Type())] && s.rowRead(selector.X) {
		return Origin{Kind: ReadDatabase}, true
	}
	inert, variadic := s.scanDestinations(c)
	if !inert {
		return Origin{}, false
	}
	param := s.rowParam(selector.X)
	if variadic > 0 && param < 0 {
		return Origin{}, false
	}
	if s.rowRead(selector.X) {
		return s.readOf(selector.X, c), true
	}
	if reads := s.rowReadsOf(selector.X); len(reads) > 0 {
		either := Origin{Kind: ReadEither}
		for _, read := range reads {
			either.Of = append(either.Of, s.readOf(read, c))
		}
		return either, true
	}
	if !pgxType(s.info.TypeOf(selector.X), "Row") {
		return Origin{}, false
	}
	if param >= 0 {
		return Origin{Kind: ReadRowParam, Value: param, At: c.Pos(), Variadic: variadic}, true
	}
	return Origin{Kind: ReadUnread, Name: "row " + types.ExprString(selector.X)}, true
}

func (s *Sink) readOf(row ast.Expr, scan *ast.CallExpr) Origin {
	if one, pin := s.rowPin(row); !one {
		return Origin{Kind: ReadNotFound, Name: pin, At: scan.Pos()}
	}
	return Origin{Kind: ReadDatabase}
}

func (s *Sink) rowReadsOf(expression ast.Expr) []ast.Expr {
	variable := s.localOf(expression)
	if variable == nil {
		return nil
	}
	held := s.assignmentsOf(variable)
	if held.unread {
		return nil
	}
	var reads []ast.Expr
	for _, each := range held.values {
		switch {
		case each.zero:
		case each.value != nil && s.rowRead(each.value):
			reads = append(reads, each.value)
		default:
			return nil
		}
	}
	if len(reads) < 2 {
		return nil
	}
	return reads
}

func (s *Sink) rowRead(expression ast.Expr) bool {
	read := s.answeredBy(expression)
	if read == nil || read.Name() != "QueryRow" || read.Signature().Recv() == nil {
		return false
	}
	query, _ := ast.Unparen(s.statementOf(expression).Fun).(*ast.SelectorExpr)
	return query != nil && (s.onDatabase(query.X, read) || pgxType(s.info.TypeOf(query.X), "BatchResults"))
}

func (s *Sink) rowParam(expression ast.Expr) int {
	ident, ok := ast.Unparen(expression).(*ast.Ident)
	if !ok {
		return -1
	}
	variable, ok := s.info.Uses[ident].(*types.Var)
	if !ok || !pgxType(variable.Type(), "Row") {
		return -1
	}
	index := slices.Index(s.params, variable)
	if index < 0 {
		return -1
	}
	if held := s.assignmentsOf(variable); held.unread || len(held.values) > 0 {
		return -1
	}
	return index
}

// RowOrigin is where expression, a pgx.Row a call is given, comes from: read where a QueryRow on a
// DatabaseReceivers type or a pgx.BatchResults answers it, always where that QueryRow's statement
// answers exactly one row, and else hash, what a stop of the calling function pins that statement
// by (rowPin); and param the index of the function's own pgx.Row parameter it is, which the body
// never assigns, or -1. Each Scan the census follows the row to takes the stop.
func (s *Sink) RowOrigin(expression ast.Expr) (read, always bool, param int, hash string) {
	read = s.rowRead(expression)
	if read {
		always, hash = s.rowPin(expression)
	}
	return read, always, s.rowParam(expression), hash
}

func (s *Sink) rowPin(expression ast.Expr) (one bool, pin string) {
	one, statement := s.rowStatement(expression)
	pin = statement.Hash
	if !one && pin == "" {
		if c := s.statementOf(expression); c != nil {
			pin = s.builtName(c)
		}
	}
	return one, pin
}

func (s *Sink) inertDestinations(c *ast.CallExpr) bool {
	inert, variadic := s.scanDestinations(c)
	return inert && variadic == 0
}

func (s *Sink) scanDestinations(c *ast.CallExpr) (inert bool, variadic int) {
	if !c.Ellipsis.IsValid() {
		return !slices.ContainsFunc(c.Args, func(destination ast.Expr) bool { return !Inert(s.info.TypeOf(destination)) }), 0
	}
	if len(c.Args) != 1 {
		return false, 0
	}
	if s.VariadicParam(c.Args[0]) >= 0 {
		return true, 0
	}
	return s.builtDestinations(c.Args[0], map[*types.Var]bool{})
}

func (s *Sink) builtDestinations(expression ast.Expr, seen map[*types.Var]bool) (inert bool, variadic int) {
	expression = ast.Unparen(expression)
	if elements, ok := s.literalElements(expression); ok {
		return !slices.ContainsFunc(elements, func(element ast.Expr) bool { return !s.localAddress(element) }), 0
	}
	if variable := s.localOf(expression); variable != nil {
		if seen[variable] {
			return true, 0
		}
		seen[variable] = true
		held := s.assignmentsOf(variable)
		if held.unread {
			return false, 0
		}
		for _, each := range held.values {
			if each.zero {
				continue
			}
			if each.value == nil {
				return false, 0
			}
			ok, from := s.builtDestinations(each.value, seen)
			if !ok {
				return false, 0
			}
			variadic = max(variadic, from)
		}
		return true, variadic
	}
	c, ok := expression.(*ast.CallExpr)
	if !ok {
		return false, 0
	}
	switch s.builtin(c) {
	case "make":
		return true, 0
	case "append":
		if len(c.Args) == 0 {
			return false, 0
		}
		inert, variadic = s.builtDestinations(c.Args[0], seen)
		rest := c.Args[1:]
		switch {
		case !inert:
			return false, 0
		case c.Ellipsis.IsValid() && len(rest) == 1:
			if index := s.VariadicParam(rest[0]); index >= 0 {
				return true, index + 1
			}
			more, from := s.builtDestinations(rest[0], seen)
			return more, max(variadic, from)
		}
		return !slices.ContainsFunc(rest, func(element ast.Expr) bool { return !s.localAddress(element) }), variadic
	}
	return s.methodDestinations(c), 0
}

func (s *Sink) builtin(c *ast.CallExpr) string {
	ident, ok := ast.Unparen(c.Fun).(*ast.Ident)
	if !ok {
		return ""
	}
	if called, ok := s.info.Uses[ident].(*types.Builtin); ok {
		return called.Name()
	}
	return ""
}

func (s *Sink) localAddress(element ast.Expr) bool {
	root, ok := s.addressRoot(element)
	return ok && s.localOf(root) != nil
}

func (s *Sink) addressRoot(element ast.Expr) (*ast.Ident, bool) {
	unary, ok := ast.Unparen(element).(*ast.UnaryExpr)
	if !ok || unary.Op != token.AND || !Inert(s.info.TypeOf(element)) {
		return nil, false
	}
	x := ast.Unparen(unary.X)
	for {
		selector, ok := x.(*ast.SelectorExpr)
		if !ok {
			break
		}
		if selection, ok := s.info.Selections[selector]; !ok || selection.Kind() != types.FieldVal {
			return nil, false
		}
		x = ast.Unparen(selector.X)
	}
	ident, ok := x.(*ast.Ident)
	return ident, ok
}

func (s *Sink) methodDestinations(c *ast.CallExpr) bool {
	selector, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr)
	if !ok || s.bodies == nil || len(c.Args) > 0 {
		return false
	}
	fn, ok := s.info.Uses[selector.Sel].(*types.Func)
	if !ok || fn.Signature().Recv() == nil {
		return false
	}
	receiver := ast.Unparen(selector.X)
	if unary, ok := receiver.(*ast.UnaryExpr); ok && unary.Op == token.AND {
		receiver = ast.Unparen(unary.X)
	}
	body := s.bodies(fn)
	if s.localOf(receiver) == nil || body == nil {
		return false
	}
	returns, fields := 0, true
	ast.Inspect(body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			returns++
			elements, ok := []ast.Expr(nil), len(x.Results) == 1
			if ok {
				elements, ok = s.literalElements(x.Results[0])
			}
			fields = fields && ok && !slices.ContainsFunc(elements, func(element ast.Expr) bool {
				root, ok := s.addressRoot(element)
				return !ok || s.info.Uses[root] != fn.Signature().Recv()
			})
		}
		return true
	})
	return returns > 0 && fields
}

// InertVariadic reports whether each argument c gives its callee's variadic parameter is of an
// inert type, or, where c spreads a slice, whether the body builds that slice of the addresses of
// inert locals (builtDestinations), or spreads its own variadic parameter, alone or appended; false
// where the callee takes no variadic parameter. forwards is the index+1 of the body's own variadic
// parameter the spread takes, whose arguments each call of the body gives in turn; 0 for none.
func (s *Sink) InertVariadic(c *ast.CallExpr) (inert bool, forwards int) {
	fn := calledFunc(s.info, c)
	if fn == nil || !fn.Signature().Variadic() {
		return false, 0
	}
	first := fn.Signature().Params().Len() - 1
	if len(c.Args) < first {
		return false, 0
	}
	rest := c.Args[first:]
	if c.Ellipsis.IsValid() {
		if len(rest) != 1 {
			return false, 0
		}
		if index := s.VariadicParam(rest[0]); index >= 0 {
			return true, index + 1
		}
		return s.builtDestinations(rest[0], map[*types.Var]bool{})
	}
	return !slices.ContainsFunc(rest, func(argument ast.Expr) bool { return !Inert(s.info.TypeOf(argument)) }), 0
}

func (s *Sink) databaseError(c *ast.CallExpr, fn *types.Func) bool {
	selector, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr)
	if !ok || fn.Signature().Recv() == nil {
		return false
	}
	receiver := s.info.TypeOf(selector.X)
	switch {
	case pgxType(receiver, "BatchResults"):
		return fn.Name() == "Exec" || fn.Name() == "Query" || fn.Name() == "Close"
	case slices.Contains(databaseStatements, fn.Name()):
		return s.onDatabase(selector.X, fn)
	case fn.Name() != "Scan" && fn.Name() != "Err", fn.Name() == "Scan" && !s.inertDestinations(c):
		return false
	case pgxType(receiver, "Rows", "CollectableRow"):
		return true
	}
	query := s.statementOf(selector.X)
	read := s.answeredBy(selector.X)
	return read != nil && read.Name() == "Query" && s.onDatabase(ast.Unparen(query.Fun).(*ast.SelectorExpr).X, read)
}

func (s *Sink) onDatabase(x ast.Expr, fn *types.Func) bool {
	return databaseReceiver(fn.Signature().Recv().Type()) || databaseReceiver(s.info.TypeOf(x))
}

func databaseReceiver(t types.Type) bool {
	return slices.Contains(DatabaseReceivers, namedName(t)) || queryerShaped(t)
}

func queryerShaped(t types.Type) bool {
	named, ok := types.Unalias(t).(*types.Named)
	if !ok || named.Obj().Pkg() == nil || !report.InModule(named.Obj().Pkg().Path()) {
		return false
	}
	iface, ok := named.Underlying().(*types.Interface)
	if !ok || iface.NumMethods() != 2 {
		return false
	}
	for index := range iface.NumMethods() {
		method := iface.Method(index)
		sig := method.Signature()
		params, results := sig.Params(), sig.Results()
		if !sig.Variadic() || params.Len() != 3 || types.TypeString(params.At(0).Type(), nil) != "context.Context" ||
			!types.Identical(params.At(1).Type(), types.Typ[types.String]) || !types.Identical(params.At(2).Type(), types.NewSlice(types.NewInterfaceType(nil, nil))) {
			return false
		}
		switch method.Name() {
		case "Query":
			if results.Len() != 2 || !pgxType(results.At(0).Type(), "Rows") || !types.Identical(results.At(1).Type(), errorType) {
				return false
			}
		case "QueryRow":
			if results.Len() != 1 || !pgxType(results.At(0).Type(), "Row") {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func (s *Sink) answeredBy(expression ast.Expr) *types.Func {
	c := s.statementOf(expression)
	if c == nil {
		return nil
	}
	if _, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr); !ok {
		return nil
	}
	return calledFunc(s.info, c)
}

func (s *Sink) statementOf(expression ast.Expr) *ast.CallExpr {
	expression = ast.Unparen(expression)
	if ident, ok := expression.(*ast.Ident); ok {
		variable, ok := s.info.Uses[ident].(*types.Var)
		if !ok || packageLevel(variable) {
			return nil
		}
		held := s.assignmentsOf(variable)
		if held.unread || len(held.values) != 1 {
			return nil
		}
		if held.values[0].call != nil {
			return held.values[0].call
		}
		expression = ast.Unparen(held.values[0].value)
	}
	c, _ := expression.(*ast.CallExpr)
	return c
}

// DatabaseReceivers are the types whose statement methods read and write the stored rows, by
// "<path>.<name>": the server's queryers, the store's pool, and pgx's connections, pools and
// transactions. The capability census reads their Query, QueryRow and SendBatch as reads of the
// stored rows, and the error of a statement method of one as the database's own (ReadDatabase).
// The summary reads so too a named interface of the module whose methods are store.Queryer's,
// Query and QueryRow with pgx's signatures, which holds every value store.Queryer holds and no
// other.
var DatabaseReceivers = []string{
	report.ModulePath + "/internal/dispatch/api.queryer", report.ModulePath + "/internal/dispatch/store.Queryer",
	report.ModulePath + "/internal/dispatch/store.Pool",
	pgxPath + ".Tx", pgxPath + ".Conn", pgxPath + "/pgxpool.Pool", pgxPath + "/pgxpool.Conn", pgxPath + "/pgxpool.Tx",
}

var databaseStatements = []string{"Begin", "BeginCurrent", "BeginTx", "Commit", "CopyFrom", "Exec", "Query", "Rollback", "SendBatch"}

const pgxPath = "github.com/jackc/pgx/v5"
