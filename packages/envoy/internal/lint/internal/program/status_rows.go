package program

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// The database's errors as the sink reads them: a pgx read of one row, whose not-found is
// pgx.ErrNoRows, with the tests of pgx.ErrNoRows that leave it on a path (endsNoRows); the
// database's own error (ReadDatabase); and the destinations of a Scan, of which any but inert ones
// leave the read unread.

// endsNoRows reports whether use, a read of variable, follows on every path a test
// errors.Is(variable, pgx.ErrNoRows), alone in its if's condition, whose body leaves (a return, a
// branch, a panic) and that has no else, or lies in the else of such a test, or in the body of an
// if whose condition is, or holds as a conjunct of &&, !errors.Is(variable, pgx.ErrNoRows): the
// value there is no not-found. A case of a switch with no tag reads as such an if: its one
// expression as the condition, and each case before it as an if it lies in the else of. variable
// must hold the value the test read: it holds one value alone (a parameter the body never assigns,
// or a local it assigns once), or nothing after the test assigns it or takes its address: no
// statement after the test in its block, nor the else, nor the guarded body before the use. A
// shadow is another variable. An == test excludes nothing, since it does not unwrap.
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

// caseExcludesNoRows reports whether clause, a case of statement, holds no not-found of variable:
// statement is a switch with no tag, and clause's one expression excludes it (excludesNoRows), or
// a case before clause tests it alone (testsNoRows), so clause runs only where that test failed.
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

// assignedBefore reports whether body assigns variable, or takes its address, before the place
// before.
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

// leavesOnNoRows reports whether statement is an if with no else whose condition is
// errors.Is(variable, pgx.ErrNoRows) alone and whose body leaves.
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

// testsNoRows reports whether condition holds wherever variable is pgx.ErrNoRows by errors.Is:
// errors.Is(variable, pgx.ErrNoRows); a disjunction (||) one of whose operands does; or a call
// of a function of the package (ReadBodies) whose body is one return of such a test of the
// parameter the call hands variable to.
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

// excludesNoRows reports whether condition is !errors.Is(variable, pgx.ErrNoRows), or a
// conjunction of && that holds it as a conjunct, true only where variable is no not-found.
func (s *Sink) excludesNoRows(condition ast.Expr, variable *types.Var) bool {
	switch x := ast.Unparen(condition).(type) {
	case *ast.UnaryExpr:
		return x.Op == token.NOT && s.testsNoRows(x.X, variable)
	case *ast.BinaryExpr:
		return x.Op == token.LAND && (s.excludesNoRows(x.X, variable) || s.excludesNoRows(x.Y, variable))
	}
	return false
}

// pgxType reports whether t is one of pgx's types names names.
func pgxType(t types.Type, names ...string) bool {
	name, found := strings.CutPrefix(namedName(t), pgxPath+".")
	return found && slices.Contains(names, name)
}

// collected is the error of c, a call of fn, where fn is one of pgx's collectors or
// pgx.BeginTxFunc: the database's own (pgx.CollectRows, pgx.BeginTxFunc, and pgx.ForEachRow where
// its destinations are a literal of inert ones), or a read of one row (pgx.CollectOneRow,
// pgx.CollectExactlyOneRow), either way with the error of the function it calls back (callback);
// ok is false for any other call.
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

// guardedReads are the functions of the module that run the statement their caller gives them
// behind an owner lock they take first, and scan its one row into the destinations their caller
// gives them, answering Scan's error as it is: by FullName, the index of the statement parameter
// and of the variadic destinations (store/ownerlock.go). The row is scanned by a method of a
// guardedScanners type, whose Scan is the database's own error, since each call reads it.
var guardedReads = map[string]guardedParams{
	report.ModulePath + "/internal/dispatch/store.LockOwnerAndRead":  {statement: 3, dest: 5},
	report.ModulePath + "/internal/dispatch/store.LockOwnersAndRead": {statement: 3, dest: 5},
}

// guardedScanners are the types whose method scans the row of the statement one of guardedReads
// runs into the destinations its caller gave (store's guardedRead.scan).
var guardedScanners = map[string]bool{report.ModulePath + "/internal/dispatch/store.guardedRead": true}

// guardedParams are where a function of guardedReads takes its statement and its destinations.
type guardedParams struct {
	statement, dest int
}

// guardedRead is where result index of c, a call of a function of guardedReads, comes from: the
// function's own error (ReadResult), and the read of one row of the statement c gives it, read as
// a QueryRow's Scan is (readOf): the database's own where the statement answers exactly one row,
// and otherwise a read of one row (ReadNotFound) whose Name is what a stop pins the statement by
// (rowPin), at c. A call that hands on its own function's statement parameter (handsOn) leaves the
// row's not-found to that function's callers. Destinations of any but an inert type, as
// scanDestinations reads them, leave the read unread.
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

// handsOn reports whether c, a call of fn, a function of guardedReads, hands it the statement
// parameter of the body's own function, itself one of guardedReads, which never assigns it: the
// read is of the statement that function's callers give it.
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

// guardedStatement reports whether c is a read guardedRead reads as one of one row whose statement
// is c's own: a call of a function of guardedReads that hands on no statement parameter (handsOn).
// A stop pins its statement as a QueryRow's (RowStatements, Built).
func (s *Sink) guardedStatement(c *ast.CallExpr) bool {
	fn := calledFunc(s.info, c)
	if fn == nil {
		return false
	}
	read, ok := guardedReads[fn.FullName()]
	return ok && !s.handsOn(c, fn, read)
}

// oneRow is the error of c, a call of fn, where c is the Scan into inert destinations of a row
// (scanDestinations; a destination's own Scan error comes back wrapped): the database's own where
// a QueryRow on a DatabaseReceivers type or a pgx.BatchResults answers the row (rowRead) with a
// statement that answers exactly one row, and otherwise there a read of one row (ReadNotFound)
// whose Name is what a one-row stop pins its statement by (rowPin); for a local the body gives
// such a row on each path, the read of each (ReadEither), each pinned on its own; ReadRowParam where
// it is the function's own pgx.Row parameter, with the variadic parameter its destinations take
// from its callers; and unread for a pgx.Row of any other origin; ok is false for any other call,
// and for destinations of the function's variadic parameter where the row is not its parameter.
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

// readOf is the error of scan, a Scan of row, a row a QueryRow rowRead reads answers: the
// database's own where its statement answers exactly one row, and otherwise a read of one row
// (ReadNotFound) whose Name is what a stop pins its statement by (rowPin).
func (s *Sink) readOf(row ast.Expr, scan *ast.CallExpr) Origin {
	if one, pin := s.rowPin(row); !one {
		return Origin{Kind: ReadNotFound, Name: pin, At: scan.Pos()}
	}
	return Origin{Kind: ReadDatabase}
}

// rowReadsOf is each call that gives expression, a local of the body, its row where the body
// gives it no value but a row of a QueryRow rowRead reads, two of them at least, on its paths, and
// otherwise none: a declaration with no value leaves a nil row, whose Scan answers no error.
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

// rowRead reports whether expression is a row a QueryRow on a DatabaseReceivers type or a
// pgx.BatchResults answers: the call itself, or a local the body gives that row alone.
func (s *Sink) rowRead(expression ast.Expr) bool {
	read := s.answeredBy(expression)
	if read == nil || read.Name() != "QueryRow" || read.Signature().Recv() == nil {
		return false
	}
	query, _ := ast.Unparen(s.statementOf(expression).Fun).(*ast.SelectorExpr)
	return query != nil && (s.onDatabase(query.X, read) || pgxType(s.info.TypeOf(query.X), "BatchResults"))
}

// rowParam is the index of the function's own pgx.Row parameter expression names, which the body
// never assigns; -1 for any other expression.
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

// rowPin is rowStatement's reading of the statement of the QueryRow that answers expression, with
// pin the statement's hash, or "built <index>" for a statement that is no constant (Built), which
// a built-statement stop pins by the code that builds it.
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

// inertDestinations reports whether each destination of c, a Scan, is inert, taking none of its
// function's variadic parameter's arguments (scanDestinations).
func (s *Sink) inertDestinations(c *ast.CallExpr) bool {
	inert, variadic := s.scanDestinations(c)
	return inert && variadic == 0
}

// scanDestinations reads the destinations of c, a Scan: inert where each argument is of an inert
// type; where c spreads the function's own variadic parameter, as the module's implementations of
// pgx's rows do, since those are the destinations of the Scan that calls the implementation, which
// that Scan's own reading holds to inert ones; and where c spreads a slice the body builds
// (builtDestinations). variadic is the index+1 of the function's variadic parameter whose
// arguments that slice takes, inert only where each call gives inert ones, and 0 where it takes
// none.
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

// builtDestinations reads a slice of Scan destinations the body builds: a slice literal of the
// addresses of locals of inert types, or of their fields (localAddress); make's empty slice; an
// append of such addresses to such a slice, or of a spread of such a slice or of the function's own
// variadic parameter (variadic, its index+1); a local the body gives only such slices; and a call
// of a method of the package on a local receiver whose every return is a slice literal of the
// addresses of the receiver's fields of inert types (methodDestinations). Any other slice is not
// read.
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

// builtin is the name of the builtin function c calls; "" for any other call.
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

// localAddress reports whether element is the address of a local of the body of an inert type,
// or of a field of one.
func (s *Sink) localAddress(element ast.Expr) bool {
	root, ok := s.addressRoot(element)
	return ok && s.localOf(root) != nil
}

// addressRoot is the variable element, the address of a variable or of a field of one, takes the
// address in, where element's type is inert.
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

// methodDestinations reports whether c calls, with no argument, a method of the package on a
// local receiver or the address of one, whose every return is a slice literal of the addresses of
// its receiver's fields of inert types.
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

// databaseError reports whether c, a call of fn, answers the database's own error (ReadDatabase):
// a statement method on a DatabaseReceivers type; a pgx.BatchResults' Exec, Query and Close; and
// the Err, or the Scan into inert destinations, of a pgx.Rows, of a pgx.CollectableRow, or of the
// rows a Query on a DatabaseReceivers type answers. None of them answers pgx.ErrNoRows.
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

// onDatabase reports whether x, the receiver of a call of fn, is a DatabaseReceivers type's, by its
// own type or by the type that declares fn.
func (s *Sink) onDatabase(x ast.Expr, fn *types.Func) bool {
	return slices.Contains(DatabaseReceivers, namedName(fn.Signature().Recv().Type())) ||
		slices.Contains(DatabaseReceivers, namedName(s.info.TypeOf(x)))
}

// answeredBy is the method whose result expression is, called in place or held in a local the body
// gives that result alone; nil for any other expression.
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

// statementOf is the call expression is, or the call whose result a local the body gives one
// value alone holds.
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
var DatabaseReceivers = []string{
	report.ModulePath + "/internal/dispatch/api.queryer", report.ModulePath + "/internal/dispatch/store.Queryer",
	report.ModulePath + "/internal/dispatch/store.Pool",
	pgxPath + ".Tx", pgxPath + ".Conn", pgxPath + "/pgxpool.Pool", pgxPath + "/pgxpool.Conn", pgxPath + "/pgxpool.Tx",
}

// databaseStatements are the methods of a DatabaseReceivers type whose error is the database's own.
var databaseStatements = []string{"Begin", "BeginCurrent", "BeginTx", "Commit", "CopyFrom", "Exec", "Query", "Rollback", "SendBatch"}

// pgxPath is the path of pgx, whose reads of one row answer pgx.ErrNoRows where no row is found.
const pgxPath = "github.com/jackc/pgx/v5"
