package capabilitycensus

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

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
				atCall := r.laterAtCall(key)
				answering, why := r.laterAnswers(n, c, later, atCall != "")
				if why == "" {
					if r.carry.judged[key] == nil {
						r.carry.judged[key] = map[*node]bool{}
					}
					r.carry.judged[key][n] = true
					for _, each := range answering {
						r.carry.judged[key][each] = true
					}
					continue
				}
				answer := fmt.Sprintf("make the next call after that call a call of %s, in the block that holds it or one that holds that block and outside "+
					"any branch, with the same arguments and none of them written between", later)
				if atCall != "" {
					answer = fmt.Sprintf("between a write's two calls %s, so make the next call after that call one that answers %s at call time "+
						"(a ruleAtCallOf that Census.AtCalls names it for), in the block that holds it or one that holds that block and outside any branch, "+
						"passing only that call's arguments and none of them written between", atCall, later)
				}
				r.carry.faults = append(r.carry.faults, r.c.findingAt(targets[at], checkCarry, fmt.Sprintf("Census.Translations leaves the error its site "+
					"%q #%d drops to a later call of %s (Translation.Later), and no call answers for the call of it that %s carries at %s, since %s: "+
					"%s, and carry its result, at once or held to a check further on, or answer the error at the site", key.Form, key.Ordinal, later,
					n.name, r.callPlace(n, c), why, answer)))
			}
		}
	}
}

func (r *run) laterAnswers(n *node, c *call, later string, atCall bool) (answering []*node, why string) {
	if !n.api || c.expr == nil {
		return nil, "it is of another package than api, in whose syntax alone the census reads a later call"
	}
	first := pathTo(n.body, c.expr)
	if outer := enclosingCall(first); outer != nil {
		return nil, fmt.Sprintf("its call of %s at %s, which takes that call's result, runs next", types.ExprString(outer.Fun), r.c.place(outer.Pos()))
	}
	next := r.nextCall(n, c.expr.End())
	if next == nil {
		return nil, "it makes no call after that call"
	}
	each := n.callAt(next)
	answers := r.c.calledName(next) == later
	want, place := "a call of "+later, later
	if atCall {
		if each != nil {
			answering = slices.DeleteFunc(slices.Clone(each.callees), func(callee *node) bool { return !r.answersAtCall(callee, later) })
		}
		answers, want, place = len(answering) > 0, "a call that answers "+later+" at call time", r.c.calledName(next)
	}
	if each == nil || !answers {
		return nil, fmt.Sprintf("the next call it makes after that call is %s at %s, not %s", types.ExprString(next.Fun), r.c.place(next.Pos()), want)
	}
	info := r.c.pass.TypesInfo
	place += " at " + r.callPlace(n, each)
	second := pathTo(n.body, each.expr)
	list, ok := laterBlock(second)
	if !ok || list+1 >= len(first) || first[list] != second[list] || second[list+1].Pos() < first[list+1].End() {
		return nil, "its call of " + place + " is not in a later statement of a block that holds that call, outside any branch of that statement"
	}
	was, now := operands(info, c.expr), operands(info, each.expr)
	switch {
	case atCall && slices.ContainsFunc(now, func(operand ast.Expr) bool {
		return !slices.ContainsFunc(was, func(passed ast.Expr) bool { return sameOperands(info, []ast.Expr{passed}, []ast.Expr{operand}) })
	}):
		return nil, fmt.Sprintf("its call of %s passes (%s), which that call's (%s) do not all hold", place, exprsText(now), exprsText(was))
	case !atCall && (!sameOperands(info, was, now) || c.expr.Ellipsis.IsValid() != each.expr.Ellipsis.IsValid()):
		return nil, fmt.Sprintf("its call of %s passes (%s), not (%s) as that call does", place, exprsText(now), exprsText(was))
	}
	for _, operand := range now {
		if made := r.firstCall(operand); made != nil {
			return nil, fmt.Sprintf("its call of %s passes %s, whose call of %s at %s runs between the two calls", place, types.ExprString(operand), types.ExprString(made.Fun), r.c.place(made.Pos()))
		}
	}
	from, to := innermostStmt(first).Pos(), innermostStmt(second).Pos()
	for _, operand := range was {
		for _, variable := range operandVars(info, operand) {
			for _, write := range r.c.varWrites(n, variable) {
				if from <= write.at && write.at < to {
					return nil, fmt.Sprintf("it writes %s at %s, between that call and its call of %s", variable.Name(), r.c.place(write.at), place)
				}
			}
		}
	}
	if skip := laterSkip(info, n.body, c.expr.End(), each.expr); skip != nil {
		return nil, fmt.Sprintf("at %s, between that call and its call of %s, it can return no error or jump past that call", r.c.place(skip.Pos()), place)
	}
	if carries, why := r.carries(n, each); !carries {
		return nil, "it does not carry the result of its call of " + place + ": " + why
	}
	return answering, ""
}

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

func (r *run) conversion(call *ast.CallExpr) bool {
	value, ok := r.c.pass.TypesInfo.Types[call.Fun]
	return ok && value.IsType()
}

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

func innermostStmt(path []ast.Node) ast.Node {
	for index := len(path) - 1; index >= 0; index-- {
		if statement, ok := path[index].(ast.Stmt); ok {
			return statement
		}
	}
	return path[0]
}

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

func operands(info *types.Info, call *ast.CallExpr) []ast.Expr {
	var listed []ast.Expr
	if selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
		if selection := info.Selections[selector]; selection != nil && selection.Kind() == types.MethodVal {
			listed = append(listed, selector.X)
		}
	}
	return append(listed, call.Args...)
}

func sameOperands(info *types.Info, was, now []ast.Expr) bool {
	return slices.EqualFunc(was, now, func(x, y ast.Expr) bool {
		return types.ExprString(x) == types.ExprString(y) && !holdsLiteral(x) && slices.Equal(operandVars(info, x), operandVars(info, y))
	})
}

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

func exprsText(expressions []ast.Expr) string {
	texts := make([]string, len(expressions))
	for index, expression := range expressions {
		texts[index] = types.ExprString(expression)
	}
	return strings.Join(texts, ", ")
}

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

func (r *run) holdFaults(code *builtCode) []finding {
	var faults []finding
	for _, key := range slices.SortedFunc(maps.Keys(r.carry.translations), compareSites) {
		entry := r.carry.translations[key]
		named := r.c.named[key.Function]
		if entry.Later == "" || len(r.c.named[entry.Later]) == 0 || len(named) == 0 {
			continue
		}
		site := fmt.Sprintf("the entry of Census.Translations at its site %q #%d", key.Form, key.Ordinal)
		handed, handFaults := r.handOffs(code, key, entry, site)
		faults = append(faults, handFaults...)
		held := r.writeHolds(key.Function, entry.Later, handed)
		maps.Copy(held, r.carry.judged[key])
		now := map[string][]string{}
		unpinnable := map[string]bool{}
		for n := range held {
			hash := r.sendingCode(code, n)
			if hash == "" {
				unpinnable[n.name] = true
			} else if !slices.Contains(now[n.name], hash) {
				now[n.name] = append(now[n.name], hash)
			}
			if _, found := now[n.name]; !found {
				now[n.name] = nil
			}
		}
		for _, name := range slices.Sorted(maps.Keys(now)) {
			if unpinnable[name] {
				faults = append(faults, r.c.findingAt(named[0], checkCarry, site+" cannot pin the required code of "+name+
					" in Holds, whose dependencies the census cannot pin: build those statements from constants, declarations nothing assigns and functions of the module"))
				continue
			}
			pin, pinned := entry.Holds[name]
			if pinned && slices.Contains(now[name], pin) {
				continue
			}
			was := "pins no code of " + name
			if pinned {
				was = "pins the code of " + name + " as " + pin
			}
			faults = append(faults, r.c.findingAt(named[0], checkCarry, fmt.Sprintf("%s %s in Holds, whose code its reason reads, as a function that makes "+
				"both its call and its later call, one that answers the later call at call time, or one a write hands, between them, a value that can share "+
				"memory with the later call's operands (Translation.Holds), and that code now hashes to %s: read the entry's reason again against that code, "+
				"and pin its hash in Holds (Stops in internal/dispatch/api/capability_census*.go) where the reason holds for it, or take the entry out", site, was, strings.Join(now[name], " or "))))
		}
		for _, name := range slices.Sorted(maps.Keys(entry.Holds)) {
			if _, read := now[name]; !read {
				faults = append(faults, r.c.findingAt(named[0], checkCarry, fmt.Sprintf("%s pins the code of %s in Holds, which neither makes both its call and "+
					"its later call, nor answers the later call at call time, nor is handed, between them on a write, a value that can share memory with the "+
					"later call's operands: take the pin out", site, name)))
			}
		}
	}
	return faults
}

func (r *run) pinFault(code *builtCode, check, entry, function string, named []*node, pin string) (finding, bool) {
	return r.pinFaultOf(func(n *node) string { return r.sendingCode(code, n) }, check, entry, function, named, pin)
}

func (r *run) pinFaultOf(codeOf func(*node) string, check, entry, function string, named []*node, pin string) (finding, bool) {
	var now []string
	for _, n := range named {
		if hash := codeOf(n); hash != "" && !slices.Contains(now, hash) {
			now = append(now, hash)
		}
	}
	if pin != "" && slices.Contains(now, pin) {
		return finding{}, false
	}
	pinned := "pins no code of " + function
	if pin != "" {
		pinned = "pins the code of " + function + " as " + pin
	}
	return r.c.findingAt(named[0], check, "the entry of Census."+entry+" "+pinned+", and that code now hashes to "+orNone(now)+": read the entry's "+
		"reason again against that code, and pin its hash there (Stops in internal/dispatch/api/capability_census*.go) where the reason holds for it, or take the entry out"), true
}

func (r *run) pinFaults(code *builtCode) []finding {
	var faults []finding
	fault := func(table, entry, function string, named []*node, pin string) {
		if len(named) == 0 {
			return
		}
		own := func(n *node) string { return r.entryCode(code, n) }
		if found, stale := r.pinFaultOf(own, checkCarry, table+" "+entry, function, named, pin); stale {
			faults = append(faults, found)
		}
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

func (r *run) entryCode(code *builtCode, n *node) string {
	return r.entryCodeWith(code, n, code.ownCode)
}

func (r *run) sendingCode(code *builtCode, n *node) string {
	return r.entryCodeWith(code, n, func(name string) string {
		if databaseMethod(name) {
			return code.declaredCode(name)
		}
		return code.sendingCode(name)
	})
}

func (r *run) entryCodeWith(code *builtCode, n *node, namedCode func(string) string) string {
	if n.lit != nil || n.fn != nil && n.fn.Function.Name == "" {
		return r.c.literalCode(n)
	}
	fn, name := n.object, textName(n)
	if name == "" {
		fn = r.c.declaredFunc(n.name)
		if fn == nil {
			return ""
		}
		name = program.TextName(fn)
	}
	if _, found := code.funcs[name]; found {
		return namedCode(name)
	}
	if _, found := code.hashes[name]; found {
		return namedCode(name)
	}
	if fn == nil || fn.Signature().Recv() == nil || !types.IsInterface(fn.Signature().Recv().Type()) {
		return ""
	}
	return linesHash(map[string]bool{"interface " + types.ObjectString(fn, nil): true})
}

func (c *checker) declaredFunc(name string) *types.Func {
	pkgName, member, _ := strings.Cut(name, ".")
	typeName, method, isMethod := strings.Cut(member, ".")
	seen := map[*types.Package]bool{}
	var found *types.Func
	ambiguous := false
	var search func(pkg *types.Package)
	search = func(pkg *types.Package) {
		if seen[pkg] {
			return
		}
		seen[pkg] = true
		if pkg.Name() == pkgName && report.InModule(pkg.Path()) {
			object := pkg.Scope().Lookup(typeName)
			if isMethod {
				declared, ok := object.(*types.TypeName)
				object = nil
				if ok {
					receiver := declared.Type()
					if !types.IsInterface(receiver) {
						receiver = types.NewPointer(receiver)
					}
					object, _, _ = types.LookupFieldOrMethod(receiver, true, pkg, method)
				}
			}
			if fn, ok := object.(*types.Func); ok {
				fn = fn.Origin()
				ambiguous = ambiguous || found != nil && program.TextName(found) != program.TextName(fn)
				found = fn
			}
		}
		for _, imported := range pkg.Imports() {
			search(imported)
		}
	}
	search(c.pass.Pkg)
	if ambiguous {
		return nil
	}
	return found
}
