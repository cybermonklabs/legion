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

// The entries of the census table's carry part past their sites. An entry's reason holds only for
// the code it was read against, so each entry of Translations, Results, Joins, Contexts, Rewrites
// and CarryHelpers pins its function's code (Translation.Code, ResultCarry.Code, CarryEntry.Code),
// and a function whose code hashes otherwise fails each entry of it until the entry is read again.
// A translation whose reason leaves the error its site drops to a later call names that call's
// function (Translation.Later), and holds only where the call is made: in each function on a
// judge's walk, each call that carries of the entry's function is followed by a call of the later
// function as the next call the function makes, in the statement list that holds it or one that
// holds that list, in a statement after the call's and outside any branch of that statement, so on
// every path to the function's return; with the same receiver and arguments, as the source writes
// them and naming the same variables, none of which the function writes between the two calls
// (varWrites: an assignment, a step, the taking of its address or a write through it); with no
// return of no error and no jump past the later call between them; and with its result carried,
// returned at once or held to a check further on (program's heldError). The census reads that in
// package api's syntax alone. With no call between the two, nothing the judge runs can change
// what the later call reads; what the write runs between its own two calls is what the entry's
// reason reads, and Translation.Holds pins it, with the code of each function that makes both
// calls (holdFaults).

// laterFaults keeps, for each call that carries of a function walked reaches, and that runs the
// function of a translation naming a later call, the fault of a caller that does not make the later
// call next as laterAnswers says, at the entry's function; it marks the entry promised, and the
// caller judged where it makes it. walked is the walk's spread from its origins.
func (r *run) laterFaults(walked spread) {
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
	for _, n := range slices.SortedFunc(maps.Keys(walked.reached), func(x, y *node) int { return strings.Compare(x.name, y.name) }) {
		for _, c := range n.calls {
			targets, carried := walked.runs[c]
			if !carried {
				continue
			}
			for _, key := range keys {
				at := slices.IndexFunc(targets, func(callee *node) bool { return callee.name == key.Function })
				if at < 0 {
					continue
				}
				r.carry.promised[key] = true
				later := r.carry.translations[key].Later
				why := r.laterAnswers(n, c, later)
				if why == "" {
					if r.carry.judged[key] == nil {
						r.carry.judged[key] = map[*node]bool{}
					}
					r.carry.judged[key][n] = true
					continue
				}
				r.carry.faults = append(r.carry.faults, r.c.findingAt(targets[at], checkCarry, fmt.Sprintf("Census.Translations leaves the error its site "+
					"%q #%d drops to a later call of %s (Translation.Later), and no call of %s answers for the call of it that %s carries at %s, since %s: "+
					"make the next call after that call a call of %s, in the block that holds it or one that holds that block and outside any branch, with "+
					"the same arguments and none of them written between, and carry its result, at once or held to a check further on, or answer the "+
					"error at the site", key.Form, key.Ordinal, later, later, n.name, r.callPlace(n, c), why, later)))
			}
		}
	}
}

// laterAnswers is "" where n, which makes c on a judge's walk, makes as its next call a call of
// later that answers for the error c's callee drops (laterMeets); otherwise it says why it does
// not. The next call is the first call of n's own body, a conversion apart, after c (nextCall);
// a call that takes c's result runs after c too, and so comes first.
func (r *run) laterAnswers(n *node, c *call, later string) string {
	if !n.api || c.expr == nil {
		return "it is of another package than api, in whose syntax alone the census reads a later call"
	}
	first := pathTo(n.body, c.expr)
	if outer := enclosingCall(first); outer != nil {
		return fmt.Sprintf("its call of %s at %s, which takes that call's result, runs next", types.ExprString(outer.Fun), r.c.place(outer.Pos()))
	}
	next := r.nextCall(n, c.expr.End())
	if next == nil {
		return "it makes no call after that call"
	}
	each := n.callAt(next)
	if each == nil || r.c.calledName(next) != later {
		return fmt.Sprintf("the next call it makes after that call is %s at %s, not a call of %s", types.ExprString(next.Fun), r.c.place(next.Pos()), later)
	}
	return r.laterMeets(n, c, each, later, first)
}

// laterMeets is "" where each, a call of later that n makes next after c, answers for the error c's
// callee drops: it is in a later statement of a statement list that holds c (first, the nodes from
// n's body down to c), outside any branch of that statement (laterBlock); it passes the same
// receiver and arguments, naming the same variables, none of which makes a call or is written
// between the statement that holds c and the one that holds each (varWrites); no return of no
// error and no jump past it lies between them (laterSkip); and n carries its result. Otherwise it
// says why it does not.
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
	for _, operand := range now {
		if made := r.firstCall(operand); made != nil {
			return fmt.Sprintf("its call of %s passes %s, whose call of %s at %s runs between the two calls", place, types.ExprString(operand), types.ExprString(made.Fun), r.c.place(made.Pos()))
		}
	}
	from, to := innermostStmt(first).Pos(), innermostStmt(second).Pos()
	for _, operand := range was {
		for _, variable := range operandVars(info, operand) {
			for _, write := range r.c.varWrites(n, variable) {
				if from <= write.at && write.at < to {
					return fmt.Sprintf("it writes %s at %s, between that call and its call of %s", variable.Name(), r.c.place(write.at), place)
				}
			}
		}
	}
	if skip := laterSkip(info, n.body, c.expr.End(), each.expr); skip != nil {
		return fmt.Sprintf("at %s, between that call and its call of %s, it can return no error or jump past that call", r.c.place(skip.Pos()), place)
	}
	if carries, why := r.carries(n, each); !carries {
		return "it does not carry the result of its call of " + place + ": " + why
	}
	return ""
}

// nextCall is the first call of n's own body, outside its function literals and a conversion
// apart, that begins at or after after; nil for none.
func (r *run) nextCall(n *node, after token.Pos) *ast.CallExpr {
	var next *ast.CallExpr
	ast.Inspect(n.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CallExpr:
			if !r.conversion(x) && x.Pos() >= after && (next == nil || x.Pos() < next.Pos()) {
				next = x
			}
		}
		return true
	})
	return next
}

// firstCall is the first call expression holds, outside its function literals and a conversion
// apart; nil for none.
func (r *run) firstCall(expression ast.Expr) *ast.CallExpr {
	var first *ast.CallExpr
	ast.Inspect(expression, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CallExpr:
			if first == nil && !r.conversion(x) {
				first = x
			}
		}
		return first == nil
	})
	return first
}

// conversion reports whether call converts its operand to a type.
func (r *run) conversion(call *ast.CallExpr) bool {
	value, ok := r.c.pass.TypesInfo.Types[call.Fun]
	return ok && value.IsType()
}

// enclosingCall is the innermost call that path, the nodes from a function's body down to a call,
// holds that call in, within the statement that holds it; nil for none.
func enclosingCall(path []ast.Node) *ast.CallExpr {
	for index := len(path) - 2; index >= 0; index-- {
		switch x := path[index].(type) {
		case *ast.CallExpr:
			return x
		case ast.Stmt:
			return nil
		}
	}
	return nil
}

// innermostStmt is the innermost statement of path, the nodes from a function's body down to a
// call, that holds the call.
func innermostStmt(path []ast.Node) ast.Node {
	for index := len(path) - 1; index >= 0; index-- {
		if statement, ok := path[index].(ast.Stmt); ok {
			return statement
		}
	}
	return path[0]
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

// holdFaults is, for each translation that names a later call the program holds, the fault of
// each function whose code its reason reads that Translation.Holds does not pin as that code
// hashes now (entryCode), and of each pin of Holds that names none of them, each at the entry's
// function. Its reason reads each function of a judge's walk whose call of the entry's function
// the later call answers (carrying.judged), and, on the routes' write walks, each function that
// makes a call of the entry's function and then one of the later function, with each function the
// write hands a value of the later call's operands between the two (writeHolds).
func (r *run) holdFaults() []finding {
	code := newBuiltCode(r.c.prog)
	var faults []finding
	for _, key := range slices.SortedFunc(maps.Keys(r.carry.translations), compareSites) {
		entry := r.carry.translations[key]
		named := r.c.named[key.Function]
		if entry.Later == "" || len(r.c.named[entry.Later]) == 0 || len(named) == 0 {
			continue
		}
		held := r.writeHolds(key.Function, entry.Later)
		maps.Copy(held, r.carry.judged[key])
		now := map[string][]string{}
		for n := range held {
			if hash := r.entryCode(code, n); hash != "" && !slices.Contains(now[n.name], hash) {
				now[n.name] = append(now[n.name], hash)
			}
		}
		site := fmt.Sprintf("the entry of Census.Translations at its site %q #%d", key.Form, key.Ordinal)
		for _, name := range slices.Sorted(maps.Keys(now)) {
			pin, pinned := entry.Holds[name]
			if pinned && slices.Contains(now[name], pin) {
				continue
			}
			was := "pins no code of " + name
			if pinned {
				was = "pins the code of " + name + " as " + pin
			}
			faults = append(faults, r.c.findingAt(named[0], checkCarry, fmt.Sprintf("%s %s in Holds, whose code its reason reads, as a function that makes "+
				"both its call and its later call or one a write hands a value of the later call's operands between them (Translation.Holds), and that "+
				"code now hashes to %s: read the entry's "+
				"reason again against that code, and pin its hash in Holds (capabilitycensus.Stops) where the reason holds for it, or take the entry out",
				site, was, strings.Join(now[name], " or "))))
		}
		for _, name := range slices.Sorted(maps.Keys(entry.Holds)) {
			if _, read := now[name]; !read {
				faults = append(faults, r.c.findingAt(named[0], checkCarry, fmt.Sprintf("%s pins the code of %s in Holds, which neither makes both its call and "+
					"its later call nor is handed a value of the later call's operands between them on a write: take the pin out", site, name)))
			}
		}
	}
	return faults
}

// writeHolds is, on each write walk of the run (a route's, routeLayers'), each function of package
// api the walk runs that makes a call of function and after it a call of later, and each function
// the walk runs from the calls it makes between each such call of function and the first call of
// later after it, later's arguments included, that is handed a value of later's operands there:
// an operand that is no interface, or a value a local takes from one (taken). A function of package
// api so handed is followed into each call of its own body handed what its parameters and receiver
// are handed, or a value a local takes from that, and into each function literal of its own that
// names such a value. The program's summary keeps how a body hands on a parameter for a func value
// alone (program.ParameterUse), so a function of another package so handed is followed into each
// function the walk reaches from it, as far as the walk goes, a function it stops at included.
func (r *run) writeHolds(function, later string) map[*node]bool {
	held := map[*node]bool{}
	info := r.c.pass.TypesInfo
	type pair struct {
		first, second *call
	}
	writers := map[*node][]pair{}
	for _, n := range r.c.all {
		if !n.api {
			continue
		}
		for _, first := range n.calls {
			if first.expr == nil || r.c.calledName(first.expr) != function {
				continue
			}
			var second *call
			for _, each := range n.calls {
				if each.expr != nil && each.expr.Pos() > first.expr.End() && (second == nil || each.expr.Pos() < second.expr.Pos()) &&
					r.c.calledName(each.expr) == later {
					second = each
				}
			}
			if second != nil {
				writers[n] = append(writers[n], pair{first, second})
			}
		}
	}
	if len(writers) == 0 {
		return held
	}
	walks := slices.Collect(maps.Values(r.walks))
	if r.layers != nil {
		walks = append(walks, r.layers)
	}
	for _, w := range walks {
		var from map[*node][]edge
		for writer, pairs := range writers {
			if !w.visited[writer] {
				continue
			}
			if from == nil {
				from = map[*node][]edge{}
				for _, each := range w.edges {
					from[each.caller] = append(from[each.caller], each)
				}
			}
			held[writer] = true
			values := map[*node]map[*types.Var]bool{}
			whole := map[*node]bool{}
			var queue []*node
			add := func(n *node, handed map[*types.Var]bool) {
				held[n] = true
				if !n.api || n.body == nil {
					if !whole[n] {
						whole[n] = true
						queue = append(queue, n)
					}
					return
				}
				if values[n] == nil {
					values[n] = map[*types.Var]bool{}
					queue = append(queue, n)
				}
				for variable := range handed {
					if !values[n][variable] {
						values[n][variable] = true
						queue = append(queue, n)
					}
				}
			}
			for _, between := range pairs {
				seeds := map[*types.Var]bool{}
				for _, operand := range operands(info, between.second.expr) {
					if _, isInterface := info.TypeOf(operand).Underlying().(*types.Interface); !isInterface {
						for _, variable := range operandVars(info, operand) {
							seeds[variable] = true
						}
					}
				}
				taken := r.taken(writer, seeds)
				for _, each := range from[writer] {
					at := each.call.expr
					if at != nil && each.call != between.second && at.Pos() > between.first.expr.End() && at.End() <= between.second.expr.End() {
						if handed, ok := r.handedTo(each, taken); ok {
							add(each.callee, handed)
						}
					}
				}
			}
			for len(queue) > 0 {
				n := queue[0]
				queue = queue[1:]
				if whole[n] {
					var reached []*node
					for _, each := range from[n] {
						reached = append(reached, each.callee)
					}
					for _, literal := range n.literals {
						if w.visited[literal] {
							reached = append(reached, literal)
						}
					}
					for _, each := range reached {
						if held[each] = true; !whole[each] {
							whole[each] = true
							queue = append(queue, each)
						}
					}
					continue
				}
				taken := r.taken(n, values[n])
				for _, each := range from[n] {
					if handed, ok := r.handedTo(each, taken); ok {
						add(each.callee, handed)
					}
				}
				for _, literal := range n.literals {
					if w.visited[literal] && slices.ContainsFunc(slices.Collect(maps.Keys(taken)), func(variable *types.Var) bool { return namesVar(info, literal.body, variable) }) {
						add(literal, taken)
					}
				}
			}
		}
	}
	return held
}

// taken is seeds, variables of n's, with each variable n's own body gives a value naming one of
// them, in turn: by an assignment, a declaration or a range over one.
func (r *run) taken(n *node, seeds map[*types.Var]bool) map[*types.Var]bool {
	info := r.c.pass.TypesInfo
	taken := maps.Clone(seeds)
	if taken == nil {
		taken = map[*types.Var]bool{}
	}
	names := func(expressions ...ast.Expr) bool {
		return slices.ContainsFunc(expressions, func(expression ast.Expr) bool {
			return expression != nil && slices.ContainsFunc(operandVars(info, expression), func(variable *types.Var) bool { return taken[variable] })
		})
	}
	mark := func(targets ...ast.Expr) bool {
		grew := false
		for _, target := range targets {
			if ident, ok := ast.Unparen(target).(*ast.Ident); ok {
				if variable, ok := info.ObjectOf(ident).(*types.Var); ok && !taken[variable] {
					taken[variable], grew = true, true
				}
			}
		}
		return grew
	}
	for grew := true; grew; {
		grew = false
		ast.Inspect(n.body, func(visited ast.Node) bool {
			switch x := visited.(type) {
			case *ast.AssignStmt:
				if names(x.Rhs...) && mark(x.Lhs...) {
					grew = true
				}
			case *ast.ValueSpec:
				declared := make([]ast.Expr, len(x.Names))
				for index, name := range x.Names {
					declared[index] = name
				}
				if names(x.Values...) && mark(declared...) {
					grew = true
				}
			case *ast.RangeStmt:
				if names(x.X) && mark(x.Key, x.Value) {
					grew = true
				}
			}
			return true
		})
	}
	return taken
}

// handedTo is what each, an edge of a write walk, hands its callee of taken, variables of its
// caller: the callee's parameters, and its receiver, whose arguments name one of taken; ok where
// one does. A callee of another package, or one whose parameters the census does not hold, is
// handed none of them by name, and ok all the same.
func (r *run) handedTo(each edge, taken map[*types.Var]bool) (map[*types.Var]bool, bool) {
	info := r.c.pass.TypesInfo
	at := each.call.expr
	if at == nil || len(taken) == 0 {
		return nil, false
	}
	names := func(expression ast.Expr) bool {
		return slices.ContainsFunc(operandVars(info, expression), func(variable *types.Var) bool { return taken[variable] })
	}
	handed := map[*types.Var]bool{}
	ok := false
	callee := each.callee
	if selector, isSelector := ast.Unparen(at.Fun).(*ast.SelectorExpr); isSelector && names(selector.X) {
		ok = true
		if callee.object != nil && callee.object.Signature().Recv() != nil {
			handed[callee.object.Signature().Recv()] = true
		}
	}
	for index, argument := range at.Args {
		if !names(argument) {
			continue
		}
		ok = true
		if len(callee.params) > 0 {
			handed[callee.params[min(index, len(callee.params)-1)]] = true
		}
	}
	return handed, ok
}

// pinFaults is the fault of each entry of Translations, Results, Joins, Contexts, Rewrites and
// CarryHelpers whose code pin is not the hash of its function's code now (entryCode), at the
// function; an entry whose function the program does not hold is its other fault alone
// (carryFaults).
func (r *run) pinFaults() []finding {
	code := newBuiltCode(r.c.prog)
	var faults []finding
	fault := func(table, entry, function string, named []*node, pin string) {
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
		pinned := "pins no code of " + function
		if pin != "" {
			pinned = "pins the code of " + function + " as " + pin
		}
		faults = append(faults, r.c.findingAt(named[0], checkCarry, fmt.Sprintf("the entry of Census.%s %s %s, and that code now hashes to %s: "+
			"read the entry's reason again against that code, and pin its hash there (capabilitycensus.Stops) where the reason holds for it, or take the "+
			"entry out", table, entry, pinned, orNone(now))))
	}
	site := func(table string, key SiteKey, pin string) {
		fault(table, fmt.Sprintf("at its site %q #%d", key.Form, key.Ordinal), key.Function, r.c.named[key.Function], pin)
	}
	for _, key := range slices.SortedFunc(maps.Keys(r.carry.translations), compareSites) {
		site("Translations", key, r.carry.translations[key].Code)
	}
	for _, key := range slices.SortedFunc(maps.Keys(r.carry.results), compareSites) {
		site("Results", key, r.carry.results[key].Code)
	}
	for _, key := range slices.SortedFunc(maps.Keys(r.carry.joins), compareSites) {
		site("Joins", key, r.carry.joins[key].Code)
	}
	for _, key := range slices.SortedFunc(maps.Keys(r.carry.rewrites), compareSites) {
		site("Rewrites", key, r.carry.rewrites[key].Code)
	}
	for _, name := range slices.Sorted(maps.Keys(r.carry.contexts)) {
		fault("Contexts", "of it", name, r.c.named[name], r.carry.contexts[name].Code)
	}
	for _, name := range slices.Sorted(maps.Keys(r.carry.helpers)) {
		if helper := r.helperNode(name); helper != nil {
			fault("CarryHelpers", "of "+name, name, []*node{helper}, r.carry.helpers[name].Code)
		}
	}
	return faults
}

// entryCode is the hash of n's code that an entry of the census table's carry part pins: a
// declared function's declaration printed with no comments, as declarationHash prints one, which
// the program keeps (program.Package.Texts and Hashes); a literal's own code (literalCode).
func (r *run) entryCode(code *builtCode, n *node) string {
	if hash := r.c.literalCode(n); hash != "" {
		return hash
	}
	if fn := code.funcs[textName(n)]; fn != nil {
		return fn.Code
	}
	return code.hashes[textName(n)]
}
