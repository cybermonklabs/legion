package capabilitycensus

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"
)

// The entries of Census.Translations and Census.Results past their sites. An entry's reason holds
// only for the code it was read against, so each pins its function's code (Translation.Code,
// ResultCarry.Code), and a function whose code hashes otherwise fails each entry of it until the
// entry is read again. A translation whose reason leaves the error its site drops to a later call
// names that call's function (Translation.Later), and holds only where the call is made: in each
// function on a judge's walk, each call that carries of the entry's function is followed by a call
// of the later function in the statement list that holds it or one that holds that list, in a
// statement after the call's and outside any branch of that statement, so on every path to the
// function's return; with the same receiver and arguments, as the source writes them and naming
// the same variables, none of which is assigned between the two calls; with no return of no error
// and no jump past the later call between them; and with its result carried. The census reads
// that in package api's syntax alone.

// laterFaults keeps, for each call that carries, of a function reached, and that runs the function
// of a translation naming a later call, the fault of a caller that makes no call after it that
// answers for it (laterAnswers), at the entry's function, and marks the entry promised. s is the
// walk's spread, reached what it reaches along edges that carry, and passed what each parameter is
// passed there.
func (r *run) laterFaults(s carrySpread, reached map[*node]bool, passed map[paramKey][]*node) {
	var keys []SiteKey
	for key, entry := range r.carry.translations {
		if entry.Later != "" && len(r.c.named[entry.Later]) > 0 {
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return
	}
	slices.SortFunc(keys, compareSites)
	for _, n := range slices.SortedFunc(maps.Keys(reached), func(x, y *node) int { return strings.Compare(x.name, y.name) }) {
		for _, c := range n.calls {
			targets := s.targets(n, c, r.runsOf(n, c), passed)
			for _, key := range keys {
				at := slices.IndexFunc(targets, func(callee *node) bool { return callee.name == key.Function })
				if at < 0 {
					continue
				}
				if carries, _ := r.carries(n, c); !carries {
					continue
				}
				r.carry.promised[key] = true
				later := r.carry.translations[key].Later
				if why := r.laterAnswers(n, c, later); why != "" {
					r.carry.faults = append(r.carry.faults, r.c.findingAt(targets[at], checkCarry, fmt.Sprintf("Census.Translations leaves the error its site "+
						"%q #%d drops to a later call of %s (Translation.Later), and no call of %s answers for the call of it that %s carries at %s, since %s: "+
						"call %s after that call, in the block that holds it or one that holds that block and outside any branch, with the same arguments, and "+
						"carry its result, or answer the error at the site", key.Form, key.Ordinal, later, later, n.name, r.callPlace(n, c), why, later)))
				}
			}
		}
	}
}

// laterAnswers is "" where n, which makes c on a judge's walk, makes after it a call of later that
// answers for the error c's callee drops (laterMeets); otherwise it says why none does.
func (r *run) laterAnswers(n *node, c *call, later string) string {
	if !n.api || c.expr == nil {
		return "it is of another package than api, in whose syntax alone the census reads a later call"
	}
	first := pathTo(n.body, c.expr)
	var whys []string
	for _, each := range n.calls {
		if each.expr == nil || each.expr.Pos() < c.expr.End() || r.c.calledName(each.expr) != later {
			continue
		}
		why := r.laterMeets(n, c, each, later, first)
		if why == "" {
			return ""
		}
		whys = append(whys, why)
	}
	if len(whys) == 0 {
		return "it makes no call of " + later + " after that call"
	}
	return strings.Join(whys, "; and ")
}

// laterMeets is "" where each, a call of later of n's after c, answers for the error c's callee
// drops: it is in a later statement of a statement list that holds c (first, the nodes from n's
// body down to c), outside any branch of that statement (laterBlock); it passes the same receiver
// and arguments, naming the same variables, none of which n writes between the two calls; no
// return of no error and no jump past it lies between them (laterSkip); and n carries its result.
// Otherwise it says why each does not.
func (r *run) laterMeets(n *node, c, each *call, later string, first []ast.Node) string {
	info := r.c.pass.TypesInfo
	place := later + " at " + r.callPlace(n, each)
	second := pathTo(n.body, each.expr)
	list, ok := laterBlock(second)
	if !ok || list+1 >= len(first) || first[list] != second[list] || second[list+1].Pos() < first[list+1].End() {
		return "its call of " + place + " is not in a later statement of a block that holds that call, outside any branch of that statement"
	}
	was, now := operands(info, c.expr), operands(info, each.expr)
	if !sameOperands(info, was, now) || c.expr.Ellipsis.IsValid() != each.expr.Ellipsis.IsValid() {
		return fmt.Sprintf("its call of %s passes (%s), not (%s) as that call does", place, exprsText(now), exprsText(was))
	}
	read := map[*types.Var]bool{}
	for _, operand := range was {
		for _, variable := range operandVars(info, operand) {
			read[variable] = true
		}
	}
	if assigned := assignedBetween(info, n.body, read, c.expr.End(), each.expr.Pos()); assigned != nil {
		return fmt.Sprintf("it writes %s at %s, between that call and its call of %s", types.ExprString(assigned), r.c.place(assigned.Pos()), place)
	}
	if skip := laterSkip(info, n.body, c.expr.End(), each.expr); skip != nil {
		return fmt.Sprintf("at %s, between that call and its call of %s, it can return no error or jump past that call", r.c.place(skip.Pos()), place)
	}
	if carries, why := r.carries(n, each); !carries {
		return "it does not carry the result of its call of " + place + ": " + why
	}
	return ""
}

// pathTo is the nodes from root down to target, root first; nil where root does not hold target.
func pathTo(root, target ast.Node) []ast.Node {
	var path, found []ast.Node
	ast.Inspect(root, func(visited ast.Node) bool {
		if visited == nil {
			path = path[:len(path)-1]
			return true
		}
		if found != nil || visited.Pos() > target.Pos() || visited.End() < target.End() {
			return false
		}
		path = append(path, visited)
		if visited == target {
			found = slices.Clone(path)
		}
		return true
	})
	return found
}

// laterBlock is the index in path, the nodes from a function's body down to a call, of the
// innermost statement list (a block, or a case's or a select case's statements) that holds the
// call; ok is false where the list's statement holds the call only in a branch of its own: an
// else, a case's list, a select case's communication, a loop's condition, post statement or
// range clause's assignment, the right operand of && or ||, a defer or a go statement, or a
// function literal.
func laterBlock(path []ast.Node) (list int, ok bool) {
	for index := len(path) - 2; index >= 0; index-- {
		child := path[index+1]
		switch parent := path[index].(type) {
		case *ast.BlockStmt:
			return index, true
		case *ast.CaseClause:
			return index, slices.ContainsFunc(parent.Body, func(stmt ast.Stmt) bool { return stmt == child })
		case *ast.CommClause:
			return index, slices.ContainsFunc(parent.Body, func(stmt ast.Stmt) bool { return stmt == child })
		case *ast.IfStmt:
			if child != parent.Init && child != parent.Cond {
				return index, false
			}
		case *ast.ForStmt:
			if child != parent.Init {
				return index, false
			}
		case *ast.RangeStmt:
			if child != parent.X {
				return index, false
			}
		case *ast.SwitchStmt:
			if child != parent.Init && child != parent.Tag {
				return index, false
			}
		case *ast.TypeSwitchStmt:
			if child != parent.Init && child != parent.Assign {
				return index, false
			}
		case *ast.BinaryExpr:
			if (parent.Op == token.LAND || parent.Op == token.LOR) && child == parent.Y {
				return index, false
			}
		case *ast.FuncLit, *ast.DeferStmt, *ast.GoStmt:
			return index, false
		}
	}
	return 0, false
}

// operands is a call's receiver, where it calls a method of a value, and its arguments.
func operands(info *types.Info, call *ast.CallExpr) []ast.Expr {
	var listed []ast.Expr
	if selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
		if selection := info.Selections[selector]; selection != nil && selection.Kind() == types.MethodVal {
			listed = append(listed, selector.X)
		}
	}
	return append(listed, call.Args...)
}

// sameOperands reports whether was and now are the same expressions as the source writes them,
// naming the same variables. An operand that holds a literal of a function or a composite type is
// never the same: types.ExprString leaves out its body or its elements.
func sameOperands(info *types.Info, was, now []ast.Expr) bool {
	return slices.EqualFunc(was, now, func(x, y ast.Expr) bool {
		return types.ExprString(x) == types.ExprString(y) && !holdsLiteral(x) && slices.Equal(operandVars(info, x), operandVars(info, y))
	})
}

// holdsLiteral reports whether expression holds a function literal or a composite literal.
func holdsLiteral(expression ast.Expr) bool {
	held := false
	ast.Inspect(expression, func(visited ast.Node) bool {
		switch visited.(type) {
		case *ast.FuncLit, *ast.CompositeLit:
			held = true
		}
		return !held
	})
	return held
}

// operandVars is each variable, other than a field, that expression names, in its order.
func operandVars(info *types.Info, expression ast.Expr) []*types.Var {
	var named []*types.Var
	ast.Inspect(expression, func(visited ast.Node) bool {
		if ident, ok := visited.(*ast.Ident); ok {
			if variable, ok := info.Uses[ident].(*types.Var); ok && !variable.IsField() {
				named = append(named, variable)
			}
		}
		return true
	})
	return named
}

// exprsText is expressions as the source writes them, joined by ", ".
func exprsText(expressions []ast.Expr) string {
	texts := make([]string, len(expressions))
	for index, expression := range expressions {
		texts[index] = types.ExprString(expression)
	}
	return strings.Join(texts, ", ")
}

// assignedBetween is the first expression of body between from and to that an assignment, an
// increment or a decrement, a range clause, an address or a call of a pointer method writes, whose
// variable (rootVar) read holds; nil for none.
func assignedBetween(info *types.Info, body *ast.BlockStmt, read map[*types.Var]bool, from, to token.Pos) ast.Expr {
	var found ast.Expr
	ast.Inspect(body, func(visited ast.Node) bool {
		if found != nil || visited == nil || visited.End() <= from || visited.Pos() >= to {
			return false
		}
		var written []ast.Expr
		switch x := visited.(type) {
		case *ast.AssignStmt:
			written = x.Lhs
		case *ast.IncDecStmt:
			written = []ast.Expr{x.X}
		case *ast.RangeStmt:
			if x.Tok == token.ASSIGN {
				written = []ast.Expr{x.Key, x.Value}
			}
		case *ast.UnaryExpr:
			if x.Op == token.AND {
				written = []ast.Expr{x.X}
			}
		case *ast.SelectorExpr:
			if pointerMethod(info, x) {
				written = []ast.Expr{x.X}
			}
		}
		for _, target := range written {
			if found == nil && target != nil && target.Pos() >= from && target.End() <= to && read[rootVar(info, target)] {
				found = target
			}
		}
		return found == nil
	})
	return found
}

// rootVar is the variable a write of target writes: the variable target names, or the one whose
// field, element or pointee it names; nil for none.
func rootVar(info *types.Info, target ast.Expr) *types.Var {
	for {
		switch x := ast.Unparen(target).(type) {
		case *ast.Ident:
			variable, _ := info.ObjectOf(x).(*types.Var)
			return variable
		case *ast.SelectorExpr:
			if variable, ok := info.Uses[x.Sel].(*types.Var); ok && !variable.IsField() {
				return variable
			}
			target = x.X
		case *ast.IndexExpr:
			target = x.X
		case *ast.IndexListExpr:
			target = x.X
		case *ast.StarExpr:
			target = x.X
		default:
			return nil
		}
	}
}

// pointerMethod reports whether selector names a method with a pointer receiver of a value that is
// no pointer, whose call takes the value's address.
func pointerMethod(info *types.Info, selector *ast.SelectorExpr) bool {
	selection := info.Selections[selector]
	if selection == nil || selection.Kind() != types.MethodVal {
		return false
	}
	method, ok := selection.Obj().(*types.Func)
	if !ok {
		return false
	}
	_, pointerReceiver := method.Signature().Recv().Type().(*types.Pointer)
	_, pointerValue := selection.Recv().Underlying().(*types.Pointer)
	return pointerReceiver && !pointerValue
}

// laterSkip is the first statement of body between from and later, outside a function literal,
// that can leave the function or go on past later: a return whose last result is nil, or that
// names none, a goto, and a break or a continue whose statement holds later (jumpsPast); nil for
// none.
func laterSkip(info *types.Info, body *ast.BlockStmt, from token.Pos, later *ast.CallExpr) ast.Stmt {
	var found ast.Stmt
	var held []ast.Node
	ast.Inspect(body, func(visited ast.Node) bool {
		if visited == nil {
			held = held[:len(held)-1]
			return true
		}
		if found != nil || visited.End() <= from || visited.Pos() >= later.Pos() {
			return false
		}
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			if x.Pos() >= from && (len(x.Results) == 0 || info.Types[x.Results[len(x.Results)-1]].IsNil()) {
				found = x
			}
			return false
		case *ast.BranchStmt:
			if x.Pos() >= from && jumpsPast(x, held, later) {
				found = x
			}
			return false
		}
		held = append(held, visited)
		return true
	})
	return found
}

// jumpsPast reports whether branch, a branch statement within held (its enclosing nodes,
// outermost first), can go on past later: a goto, and a break or a continue whose statement holds
// later.
func jumpsPast(branch *ast.BranchStmt, held []ast.Node, later *ast.CallExpr) bool {
	if branch.Tok == token.GOTO {
		return true
	}
	if branch.Tok != token.BREAK && branch.Tok != token.CONTINUE {
		return false
	}
	var target ast.Node
	for index := len(held) - 1; index >= 0 && target == nil; index-- {
		switch x := held[index].(type) {
		case *ast.LabeledStmt:
			if branch.Label != nil && x.Label.Name == branch.Label.Name {
				target = x.Stmt
			}
		case *ast.ForStmt, *ast.RangeStmt:
			if branch.Label == nil {
				target = x
			}
		case *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
			if branch.Label == nil && branch.Tok == token.BREAK {
				target = x
			}
		}
	}
	return target == nil || target.Pos() <= later.Pos() && later.End() <= target.End()
}

// laterEntryFaults is the fault of each translation whose later call (Translation.Later) names no
// function of the program, or that no call that carries on a judge's walk runs the function of
// (promised), at the entry's function.
func (r *run) laterEntryFaults() []finding {
	var faults []finding
	for _, key := range slices.SortedFunc(maps.Keys(r.carry.translations), compareSites) {
		later := r.carry.translations[key].Later
		var message string
		switch {
		case later == "":
			continue
		case len(r.c.named[later]) == 0:
			message = fmt.Sprintf("Census.Translations names %s as the later call that answers the error its site %q #%d drops (Translation.Later), and the "+
				"program holds no such function: point the entry at the function the callers call next, or take its Later out", later, key.Form, key.Ordinal)
		case !r.carry.promised[key]:
			message = fmt.Sprintf("Census.Translations leaves the error its site %q #%d drops to a later call of %s (Translation.Later), and no call that "+
				"carries on a judge's walk runs the function: take its Later out", key.Form, key.Ordinal, later)
		default:
			continue
		}
		if named := r.c.named[key.Function]; len(named) > 0 {
			faults = append(faults, r.c.findingAt(named[0], checkCarry, message))
			continue
		}
		faults = append(faults, r.c.staleAt(key.Function, checkCarry, message))
	}
	return faults
}

// pinFaults is the fault of each entry of Translations and Results whose code pin is not the hash
// of its function's code now (entryCode), at the function; an entry whose function the program
// does not hold is its site's fault alone (carryFaults).
func (r *run) pinFaults() []finding {
	code := newBuiltCode(r.c.prog)
	var faults []finding
	fault := func(table string, key SiteKey, pin string) {
		named := r.c.named[key.Function]
		if len(named) == 0 {
			return
		}
		var now []string
		for _, n := range named {
			if hash := r.entryCode(code, n); hash != "" && !slices.Contains(now, hash) {
				now = append(now, hash)
			}
		}
		if pin != "" && slices.Contains(now, pin) {
			return
		}
		pinned := "pins no code of " + key.Function
		if pin != "" {
			pinned = "pins the code of " + key.Function + " as " + pin
		}
		faults = append(faults, r.c.findingAt(named[0], checkCarry, fmt.Sprintf("the entry of Census.%s at its site %q #%d %s, and that code now hashes to %s: "+
			"read the entry's reason again against that code, and pin its hash there (capabilitycensus.Stops) where the reason holds for it, or take the "+
			"entry out", table, key.Form, key.Ordinal, pinned, orNone(now))))
	}
	for _, key := range slices.SortedFunc(maps.Keys(r.carry.translations), compareSites) {
		fault("Translations", key, r.carry.translations[key].Code)
	}
	for _, key := range slices.SortedFunc(maps.Keys(r.carry.results), compareSites) {
		fault("Results", key, r.carry.results[key].Code)
	}
	return faults
}

// entryCode is the hash of n's code that an entry of Translations or Results pins: a declared
// function's declaration printed with no comments, as declarationHash prints one, which the
// program keeps (program.Package.Texts and Hashes); a literal's own code (literalCode).
func (r *run) entryCode(code *builtCode, n *node) string {
	if hash := r.c.literalCode(n); hash != "" {
		return hash
	}
	if fn := code.funcs[textName(n)]; fn != nil {
		return fn.Code
	}
	return code.hashes[textName(n)]
}
