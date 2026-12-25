package capabilitycensus

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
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

func (r *run) bindings(declared, handler *node, cut bool) []binding {
	branches := r.c.judgeBranches(declared)
	if len(branches) < 2 {
		return nil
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
		bindings = append(bindings, binding{judge: each.judge, reached: carried.names, drops: carried.dropped, write: writes, paired: paired})
	}
	return bindings
}

func (r *run) bindingRules(route string, handler *node, held binding) []rule {
	w := r.walkFrom(route)
	w.origins = []*node{handler}
	w.skips = map[*node][]span{handler: held.write}
	w.walk(handler)
	w.answers = true
	return w.rules(fromHandler, []*node{handler})
}

func (c *checker) judgeBranches(declared *node) []judgeBranch {
	if declared == nil || !declared.api || declared.body == nil || declared.object == nil {
		return nil
	}
	info := c.pass.TypesInfo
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
					if clause.Pos() <= each.Pos() && each.End() <= clause.End() {
						held.key, held.span = caseKey(info, clause.(*ast.CaseClause)), span{from: clause.Pos(), to: clause.End()}
					}
				}
			case *ast.IfStmt:
				if method := ifMethod(info, x); method != "" && x.Body.Pos() <= each.Pos() && each.End() <= x.Body.End() {
					held.key, held.span = method+" then", span{from: x.Body.Pos(), to: x.Body.End()}
				}
			case *ast.ReturnStmt:
				if before := precedingIf(info, declared.body.List[:index], returns); before != nil {
					held.key, held.span = ifMethod(info, before)+" else", span{from: before.End(), to: declared.body.End()}
				}
			}
		}
		branches = append(branches, held)
	}
	return branches
}

func (c *checker) subJudge(declared *node, ret *ast.ReturnStmt) *node {
	if len(ret.Results) != 1 {
		return nil
	}
	call, ok := ast.Unparen(ret.Results[0]).(*ast.CallExpr)
	if !ok {
		return nil
	}
	fn := calledIn(c.pass.TypesInfo, call)
	if fn == nil || fn == declared.object {
		return nil
	}
	recv, own := fn.Signature().Recv(), declared.object.Signature().Recv()
	if recv == nil || own == nil || !types.Identical(recv.Type(), own.Type()) ||
		!types.Identical(fn.Signature().Results(), declared.object.Signature().Results()) {
		return nil
	}
	return c.byObject[fn.Origin()]
}

func (c *checker) writeBranches(handler *node, branches []judgeBranch) (map[string]span, bool) {
	if handler == nil || !handler.api || handler.body == nil {
		return nil, false
	}
	info := c.pass.TypesInfo
	written := map[string]span{}
	for _, statement := range handler.body.List {
		switch x := statement.(type) {
		case *ast.TypeSwitchStmt:
			for _, clause := range x.Body.List {
				written[caseKey(info, clause.(*ast.CaseClause))] = span{from: clause.Pos(), to: clause.End()}
			}
		case *ast.IfStmt:
			if method := ifMethod(info, x); method != "" {
				if _, held := written[method+" then"]; !held {
					written[method+" then"] = span{from: x.Body.Pos(), to: x.Body.End()}
					written[method+" else"] = span{from: x.End(), to: handler.body.End()}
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

func ifMethod(info *types.Info, statement *ast.IfStmt) string {
	call, ok := ast.Unparen(statement.Cond).(*ast.CallExpr)
	if !ok || statement.Else != nil || len(statement.Body.List) == 0 {
		return ""
	}
	if _, returns := statement.Body.List[len(statement.Body.List)-1].(*ast.ReturnStmt); !returns {
		return ""
	}
	fn := calledIn(info, call)
	if fn == nil {
		return ""
	}
	return "if " + fn.FullName()
}

func precedingIf(info *types.Info, statements []ast.Stmt, returns []*ast.ReturnStmt) *ast.IfStmt {
	for index := len(statements) - 1; index >= 0; index-- {
		x, ok := statements[index].(*ast.IfStmt)
		if ok && ifMethod(info, x) != "" && slices.ContainsFunc(returns, func(each *ast.ReturnStmt) bool {
			return x.Body.Pos() <= each.Pos() && each.End() <= x.Body.End()
		}) {
			return x
		}
	}
	return nil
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
