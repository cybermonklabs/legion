package capabilitycensus

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strconv"
	"strings"
)

type span struct {
	from, to token.Pos
}

func (s span) holds(at token.Pos) bool {
	return at >= s.from && at < s.to
}

type binding struct {
	judge   *node
	key     string
	own     span
	reached map[string]bool
	drops   map[string][]string
	write   []span
	paired  bool
}

type judgeBranch struct {
	key   string
	span  span
	judge *node
}

func (w *walk) skippedAt(n *node, at token.Pos) bool {
	return slices.ContainsFunc(w.skips[n], func(each span) bool { return each.holds(at) })
}

func (r *run) bindings(declared, handler *node, cut bool) ([]binding, string) {
	branches := r.c.judgeBranches(declared)
	if len(branches) < 2 {
		if called := r.c.judgeCalls(declared); len(called) > 1 {
			return nil, "the census finds no branch of its body that returns each of the " + strconv.Itoa(len(called)) + " judges it calls (" +
				strings.Join(called, ", ") + ")"
		}
		return nil, ""
	}
	written, paired := r.c.writeBranches(handler, branches)
	var bindings []binding
	for index, each := range branches {
		var others, writes []span
		for other, held := range branches {
			if other == index {
				continue
			}
			others = append(others, held.span)
			if write, ok := written[held.key]; ok && paired && write != written[each.key] && !slices.Contains(writes, write) {
				writes = append(writes, write)
			}
		}
		w := r.walkFrom("")
		w.judging, w.origins, w.cut = true, []*node{declared}, cut
		w.skips = map[*node][]span{declared: others}
		w.walk(declared)
		carried := w.carried()
		bindings = append(bindings, binding{judge: each.judge, key: each.key, own: written[each.key], reached: carried.names, drops: carried.dropped,
			write: writes, paired: paired})
	}
	if !paired {
		return bindings, "the census cannot pair its judges with branches of the write"
	}
	for _, called := range r.c.judgeCalls(declared) {
		if !slices.ContainsFunc(branches, func(each judgeBranch) bool { return each.judge.name == called }) {
			return bindings, "it calls " + called + " outside the branches the census pairs with the write"
		}
	}
	return bindings, ""
}

func (c *checker) judgeBranches(declared *node) []judgeBranch {
	if declared == nil || !declared.api || declared.body == nil || declared.object == nil {
		return nil
	}
	info := c.pass.TypesInfo
	decoded := c.decoded(declared)
	var returns []*ast.ReturnStmt
	judges := map[*ast.ReturnStmt]*node{}
	ast.Inspect(declared.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			if judge := c.subJudge(declared, x); judge != nil {
				returns = append(returns, x)
				judges[x] = judge
			}
		}
		return true
	})
	if len(returns) < 2 {
		return nil
	}
	var branches []judgeBranch
	for _, each := range returns {
		held := judgeBranch{judge: judges[each], span: span{from: each.Pos(), to: each.End()}}
		for index, statement := range declared.body.List {
			if each.Pos() < statement.Pos() || each.End() > statement.End() {
				continue
			}
			switch x := statement.(type) {
			case *ast.TypeSwitchStmt:
				for _, clause := range x.Body.List {
					if clause.Pos() <= each.Pos() && each.End() <= clause.End() && decoded(switchedValue(x), x.Pos()) {
						held.key, held.span = caseKey(info, clause.(*ast.CaseClause)), span{from: clause.Pos(), to: clause.End()}
					}
				}
			case *ast.IfStmt:
				if then, _ := ifTest(info, x, decoded); then != "" && x.Body.Pos() <= each.Pos() && each.End() <= x.Body.End() {
					held.key, held.span = then, span{from: x.Body.Pos(), to: x.Body.End()}
				}
			case *ast.ReturnStmt:
				if before := precedingIf(info, declared.body.List[:index], returns, decoded); before != nil {
					_, otherwise := ifTest(info, before, decoded)
					held.key, held.span = otherwise, span{from: before.End(), to: declared.body.End()}
				}
			}
		}
		branches = append(branches, held)
	}
	return branches
}

func (c *checker) subJudge(declared *node, ret *ast.ReturnStmt) *node {
	var call *ast.CallExpr
	switch len(ret.Results) {
	case 1:
		call, _ = ast.Unparen(ret.Results[0]).(*ast.CallExpr)
	case 2:
		if c.pass.TypesInfo.Types[ret.Results[0]].IsNil() {
			call, _ = ast.Unparen(ret.Results[1]).(*ast.CallExpr)
		}
	}
	if call == nil {
		return nil
	}
	fn := calledIn(c.pass.TypesInfo, call)
	if fn == nil || fn == declared.object || !c.judgeOf(declared, fn, len(ret.Results) == 2) {
		return nil
	}
	return c.byObject[fn.Origin()]
}

func (c *checker) judgeOf(declared *node, fn *types.Func, refusal bool) bool {
	recv, own := fn.Signature().Recv(), declared.object.Signature().Recv()
	if recv == nil || own == nil || !types.Identical(recv.Type(), own.Type()) {
		return false
	}
	results := fn.Signature().Results()
	if refusal {
		return results.Len() == 1 && types.Identical(results.At(0).Type(), types.Universe.Lookup("error").Type())
	}
	return types.Identical(results, declared.object.Signature().Results())
}

func (c *checker) judgeCalls(declared *node) []string {
	if declared == nil || !declared.api || declared.body == nil || declared.object == nil {
		return nil
	}
	var called []string
	ast.Inspect(declared.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			if judge := c.subJudge(declared, x); judge != nil && !slices.Contains(called, judge.name) {
				called = append(called, judge.name)
			}
		case *ast.CallExpr:
			if fn := calledIn(c.pass.TypesInfo, x); fn != nil && fn != declared.object && c.judgeOf(declared, fn, false) {
				if judge := c.byObject[fn.Origin()]; judge != nil && !slices.Contains(called, judge.name) {
					called = append(called, judge.name)
				}
			}
		}
		return true
	})
	slices.Sort(called)
	return called
}

func (c *checker) writeBranches(handler *node, branches []judgeBranch) (map[string]span, bool) {
	if handler == nil || !handler.api || handler.body == nil {
		return nil, false
	}
	info := c.pass.TypesInfo
	decoded := c.decoded(handler)
	written := map[string]span{}
	for _, statement := range handler.body.List {
		switch x := statement.(type) {
		case *ast.TypeSwitchStmt:
			if !decoded(switchedValue(x), x.Pos()) {
				continue
			}
			for _, clause := range x.Body.List {
				written[caseKey(info, clause.(*ast.CaseClause))] = span{from: clause.Pos(), to: clause.End()}
			}
		case *ast.SwitchStmt:
			if x.Tag != nil || len(x.Body.List) != 2 {
				continue
			}
			var tested, otherwise string
			var at, rest span
			for _, clause := range x.Body.List {
				clause := clause.(*ast.CaseClause)
				switch {
				case len(clause.List) == 0:
					rest = span{from: clause.Pos(), to: clause.End()}
				case len(clause.List) == 1:
					tested, otherwise = nilTest(info, clause.List[0], decoded, x.Pos())
					at = span{from: clause.Pos(), to: clause.End()}
				}
			}
			if tested != "" && rest.to != 0 {
				written[tested], written[otherwise] = at, rest
			}
		case *ast.IfStmt:
			if then, otherwise := ifTest(info, x, decoded); then != "" {
				if _, held := written[then]; !held {
					written[then] = span{from: x.Body.Pos(), to: x.Body.End()}
					written[otherwise] = span{from: x.End(), to: handler.body.End()}
				}
			}
		}
	}
	for _, each := range branches {
		if _, ok := written[each.key]; each.key == "" || !ok {
			return written, false
		}
	}
	return written, true
}

func ifTest(info *types.Info, statement *ast.IfStmt, decoded func(ast.Expr, token.Pos) bool) (string, string) {
	if statement.Else != nil || len(statement.Body.List) == 0 {
		return "", ""
	}
	if _, returns := statement.Body.List[len(statement.Body.List)-1].(*ast.ReturnStmt); !returns {
		return "", ""
	}
	if call, ok := ast.Unparen(statement.Cond).(*ast.CallExpr); ok {
		selector, method := ast.Unparen(call.Fun).(*ast.SelectorExpr)
		if fn := calledIn(info, call); fn != nil && method && fn.Signature().Recv() != nil && decoded(selector.X, statement.Pos()) {
			return "if " + fn.FullName() + " then", "if " + fn.FullName() + " else"
		}
		return "", ""
	}
	return nilTest(info, statement.Cond, decoded, statement.Pos())
}

func nilTest(info *types.Info, condition ast.Expr, decoded func(ast.Expr, token.Pos) bool, at token.Pos) (string, string) {
	binary, ok := ast.Unparen(condition).(*ast.BinaryExpr)
	if !ok || (binary.Op != token.NEQ && binary.Op != token.EQL) {
		return "", ""
	}
	tested := binary.X
	if info.Types[binary.X].IsNil() {
		tested = binary.Y
	} else if !info.Types[binary.Y].IsNil() {
		return "", ""
	}
	selector, ok := ast.Unparen(tested).(*ast.SelectorExpr)
	if !ok || !decoded(selector.X, at) {
		return "", ""
	}
	selection := info.Selections[selector]
	if selection == nil || selection.Kind() != types.FieldVal {
		return "", ""
	}
	field := types.TypeString(selection.Recv(), nil) + "." + selection.Obj().Name()
	if binary.Op == token.NEQ {
		return field + " != nil", field + " == nil"
	}
	return field + " == nil", field + " != nil"
}

func precedingIf(info *types.Info, statements []ast.Stmt, returns []*ast.ReturnStmt, decoded func(ast.Expr, token.Pos) bool) *ast.IfStmt {
	for index := len(statements) - 1; index >= 0; index-- {
		x, ok := statements[index].(*ast.IfStmt)
		if !ok {
			continue
		}
		if then, _ := ifTest(info, x, decoded); then != "" && slices.ContainsFunc(returns, func(each *ast.ReturnStmt) bool {
			return x.Body.Pos() <= each.Pos() && each.End() <= x.Body.End()
		}) {
			return x
		}
	}
	return nil
}

func switchedValue(statement *ast.TypeSwitchStmt) ast.Expr {
	var value ast.Expr
	switch x := statement.Assign.(type) {
	case *ast.AssignStmt:
		if len(x.Rhs) == 1 {
			value = x.Rhs[0]
		}
	case *ast.ExprStmt:
		value = x.X
	}
	if assertion, ok := ast.Unparen(value).(*ast.TypeAssertExpr); ok {
		return assertion.X
	}
	return nil
}

func (c *checker) decoded(fn *node) func(ast.Expr, token.Pos) bool {
	info := c.pass.TypesInfo
	params := map[*types.Var]bool{}
	if fn != nil && fn.object != nil {
		for each := range fn.object.Signature().Params().Variables() {
			params[each] = true
		}
	}
	fromInput := func(expr ast.Expr) bool {
		found := false
		ast.Inspect(expr, func(visited ast.Node) bool {
			if ident, ok := visited.(*ast.Ident); ok && params[asVar(info.Uses[ident])] {
				found = true
			}
			return !found
		})
		return found
	}
	return func(expr ast.Expr, at token.Pos) bool {
		if expr == nil || fn == nil || fn.body == nil {
			return false
		}
		ident, ok := ast.Unparen(expr).(*ast.Ident)
		if !ok {
			return fromInput(expr)
		}
		variable := asVar(info.Uses[ident])
		if variable == nil || params[variable] {
			return variable != nil
		}
		defined, clean := 0, true
		ast.Inspect(fn.body, func(visited ast.Node) bool {
			switch x := visited.(type) {
			case *ast.AssignStmt:
				for index, target := range x.Lhs {
					if handedVar(info, target) != variable {
						continue
					}
					if name, ok := ast.Unparen(target).(*ast.Ident); ok && info.ObjectOf(name) == variable {
						defined++
						clean = clean && x.Tok == token.DEFINE && (len(x.Rhs) == len(x.Lhs) && fromInput(x.Rhs[index]) || len(x.Rhs) == 1 && fromInput(x.Rhs[0]))
						continue
					}
					clean = clean && target.Pos() > at
				}
			case *ast.IncDecStmt:
				clean = clean && (handedVar(info, x.X) != variable || x.Pos() > at)
			case *ast.UnaryExpr:
				clean = clean && (x.Op != token.AND || handedVar(info, x.X) != variable || x.Pos() > at)
			case *ast.ValueSpec:
				for _, name := range x.Names {
					if info.Defs[name] == variable {
						defined, clean = defined+1, false
					}
				}
			}
			return true
		})
		return defined == 1 && clean
	}
}

func caseKey(info *types.Info, clause *ast.CaseClause) string {
	if len(clause.List) == 0 {
		return "case default"
	}
	var names []string
	for _, each := range clause.List {
		names = append(names, types.TypeString(info.TypeOf(each), nil))
	}
	slices.Sort(names)
	return "case " + strings.Join(names, ", ")
}
