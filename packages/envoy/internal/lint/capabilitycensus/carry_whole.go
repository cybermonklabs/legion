package capabilitycensus

import (
	"fmt"
	"go/ast"
	"go/types"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

func (r *run) wholeHolds(code *builtCode, key SiteKey, entry Translation, held map[*node]bool, site string) (map[string]bool, []finding) {
	covered := map[string]bool{}
	var faults []finding
	named := r.c.named[key.Function]
	operands := map[string]bool{}
	pairs := r.laterPairs(key.Function, entry.Later)
	for _, writer := range slices.SortedFunc(maps.Keys(pairs), func(x, y *node) int { return strings.Compare(x.name, y.name) }) {
		for _, between := range pairs[writer] {
			maps.Copy(operands, r.holdTypesOf(between.second.expr).operands.types)
		}
	}
	reads := r.fieldReads(r.c.named[entry.Later])
	for _, name := range slices.Sorted(maps.Keys(entry.Whole)) {
		whole := entry.Whole[name]
		roots := r.c.named[name]
		if !slices.ContainsFunc(roots, func(n *node) bool { return held[n] }) {
			faults = append(faults, r.c.findingAt(named[0], checkCarry, fmt.Sprintf("%s holds the whole of %s in Whole, which neither makes both its call "+
				"and its later call, nor answers the later call at call time, nor is handed, between them on a write, a value that can share memory with "+
				"the later call's operands: take the whole hold out", site, name)))
			continue
		}
		beneath := r.writeBeneath(roots)
		covered[name] = true
		for n := range beneath {
			covered[n.name] = true
		}
		var own []string
		for _, n := range roots {
			if hash := r.entryCode(code, n); hash != "" && !slices.Contains(own, hash) {
				own = append(own, hash)
			}
		}
		lines := map[string]bool{}
		unread := map[string]bool{}
		for n := range beneath {
			lines[n.name+" "+r.entryCode(code, n)] = true
			if !n.api && n.fn != nil {
				unread[strings.TrimPrefix(n.fn.Package.Path, report.ModulePath+"/")] = true
			}
		}
		under := linesHash(lines)
		if !slices.Contains(own, whole.Code) || whole.Beneath != under {
			faults = append(faults, r.c.findingAt(named[0], checkCarry, fmt.Sprintf("%s holds the whole of %s in Whole, pinning its own code as %s and the "+
				"code of the %d functions beneath it as %s, and they now hash to %s and %s: read the reason again against that code, and pin both "+
				"hashes in Whole (capabilitycensus.Stops) where the reason holds for it, or take the whole hold out. The census checks the functions of "+
				"package api among them for writes into what the later call reads; it reads the code of %s only through the reason",
				site, name, orNone([]string{whole.Code}), len(beneath), orNone([]string{whole.Beneath}), orNone(own), under, orNone(slices.Sorted(maps.Keys(unread))))))
		}
		for _, write := range r.sharedWrites(roots, beneath, operands, reads) {
			faults = append(faults, r.c.findingAt(named[0], checkCarry, fmt.Sprintf("%s holds the whole of %s in Whole, and %s: the later call reads "+
				"what that write leaves, so no reason can hold it; take the whole hold out and pin each function in Holds, or make the write on a copy",
				site, name, write)))
		}
	}
	return covered, faults
}

func (r *run) writeBeneath(roots []*node) map[*node]bool {
	beneath := map[*node]bool{}
	for _, w := range r.writeWalks() {
		from := map[*node][]edge{}
		for _, each := range w.edges {
			from[each.caller] = append(from[each.caller], each)
		}
		var queue []*node
		for _, root := range roots {
			if w.visited[root] {
				queue = append(queue, root)
			}
		}
		for len(queue) > 0 {
			n := queue[0]
			queue = queue[1:]
			var next []*node
			for _, each := range from[n] {
				if !n.api || n.body == nil || each.call.expr == nil {
					next = append(next, each.callee)
				}
			}
			if n.api && n.body != nil {
				for _, at := range r.ownCalls(n) {
					next = append(next, r.calleesAt(n, at, from[n])...)
				}
			}
			for _, literal := range n.literals {
				if w.visited[literal] {
					next = append(next, literal)
				}
			}
			for _, callee := range next {
				if !slices.Contains(roots, callee) && !beneath[callee] {
					beneath[callee] = true
					queue = append(queue, callee)
				}
			}
		}
	}
	return beneath
}

// fieldReads is each field of package api's types that a function at or beneath later selects.
// Package api's unexported fields no other package can select, so a write that replaces one of
// them that none of these functions selects leaves nothing the later call reads.
func (r *run) fieldReads(later []*node) map[*types.Var]bool {
	info := r.c.pass.TypesInfo
	reads := map[*types.Var]bool{}
	nodes := slices.Clone(later)
	for n := range maps.Keys(r.writeBeneath(later)) {
		nodes = append(nodes, n)
	}
	for _, n := range nodes {
		if !n.api || n.body == nil {
			continue
		}
		ast.Inspect(n.body, func(visited ast.Node) bool {
			if selector, ok := visited.(*ast.SelectorExpr); ok {
				if selection, ok := info.Selections[selector]; ok && selection.Kind() == types.FieldVal {
					reads[selection.Obj().(*types.Var).Origin()] = true
				}
			}
			return true
		})
	}
	return reads
}

func (r *run) unreadField(target ast.Expr, reads map[*types.Var]bool) bool {
	selector, ok := ast.Unparen(target).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	selection, ok := r.c.pass.TypesInfo.Selections[selector]
	if !ok || selection.Kind() != types.FieldVal {
		return false
	}
	field := selection.Obj().(*types.Var).Origin()
	return field.Pkg() == r.c.pass.Pkg && !field.Exported() && !reads[field]
}

func (r *run) sharedWrites(roots []*node, beneath map[*node]bool, operands map[string]bool, reads map[*types.Var]bool) []string {
	info := r.c.pass.TypesInfo
	shared := map[*node]map[*types.Var]bool{}
	var queue []*node
	share := func(n *node, variable *types.Var) {
		if n == nil || !n.api || n.body == nil || variable == nil || shared[n][variable] {
			return
		}
		if shared[n] == nil {
			shared[n] = map[*types.Var]bool{}
			queue = append(queue, n)
		}
		shared[n][variable] = true
	}
	for _, root := range roots {
		if root.object == nil {
			continue
		}
		signature := root.object.Signature()
		if recv := signature.Recv(); recv != nil && sharesMemory(recv.Type(), operands) {
			share(root, recv)
		}
		for each := range signature.Params().Variables() {
			if sharesMemory(each.Type(), operands) {
				share(root, each)
			}
		}
	}
	var writes []string
	written := map[string]bool{}
	note := func(n *node, target ast.Expr) {
		site, _ := report.SiteOf(r.c.pass, target.Pos())
		text := fmt.Sprintf("%s writes into %s (%s:%d), which shares memory with what it is handed", n.function(), types.ExprString(target), site.Path, site.Line)
		if !written[text] {
			written[text] = true
			writes = append(writes, text)
		}
	}
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		held := shared[n]
		rooted := func(expr ast.Expr) bool {
			variable := rootVar(info, expr)
			return variable != nil && held[variable]
		}
		for changed := true; changed; {
			changed = false
			ast.Inspect(n.body, func(visited ast.Node) bool {
				switch x := visited.(type) {
				case *ast.FuncLit:
					return false
				case *ast.AssignStmt:
					for index, target := range x.Lhs {
						ident, ok := ast.Unparen(target).(*ast.Ident)
						if !ok || index >= len(x.Rhs) || !rooted(x.Rhs[index]) || !referencing(info.TypeOf(x.Rhs[index])) {
							continue
						}
						if variable, ok := info.ObjectOf(ident).(*types.Var); ok && !held[variable] {
							held[variable], changed = true, true
						}
					}
				case *ast.RangeStmt:
					if value, ok := x.Value.(*ast.Ident); ok && rooted(x.X) && referencing(info.TypeOf(value)) {
						if variable, ok := info.ObjectOf(value).(*types.Var); ok && !held[variable] {
							held[variable], changed = true, true
						}
					}
				}
				return true
			})
		}
		ast.Inspect(n.body, func(visited ast.Node) bool {
			switch x := visited.(type) {
			case *ast.FuncLit:
				return false
			case *ast.AssignStmt:
				for _, target := range x.Lhs {
					if _, ident := ast.Unparen(target).(*ast.Ident); !ident && rooted(target) && !r.unreadField(target, reads) {
						note(n, target)
					}
				}
			case *ast.IncDecStmt:
				if _, ident := ast.Unparen(x.X).(*ast.Ident); !ident && rooted(x.X) && !r.unreadField(x.X, reads) {
					note(n, x.X)
				}
			case *ast.CallExpr:
				if builtin, ok := info.Uses[identOf(x.Fun)].(*types.Builtin); ok {
					switch builtin.Name() {
					case "append", "copy", "clear", "delete":
						if len(x.Args) > 0 && rooted(x.Args[0]) {
							note(n, x.Args[0])
						}
					}
					return true
				}
				fn := calledIn(info, x)
				if fn == nil {
					return true
				}
				callee := r.c.byObject[fn.Origin()]
				if callee == nil || !beneath[callee] || callee.object == nil {
					return true
				}
				signature := callee.object.Signature()
				if selector, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr); ok && signature.Recv() != nil && rooted(selector.X) {
					share(callee, signature.Recv())
				}
				for index, argument := range x.Args {
					if index < signature.Params().Len() && rooted(argument) {
						share(callee, signature.Params().At(index))
					}
				}
			}
			return true
		})
		for _, literal := range n.literals {
			if beneath[literal] {
				for variable := range held {
					share(literal, variable)
				}
			}
		}
	}
	slices.Sort(writes)
	return writes
}

func sharesMemory(t types.Type, operands map[string]bool) bool {
	for key := range referentsOf(t).types {
		if operands[key] && strings.ContainsAny(key, ".[]*") {
			return true
		}
	}
	return false
}

func referencing(t types.Type) bool {
	return t != nil && !referentsOf(t).empty()
}

func rootVar(info *types.Info, expr ast.Expr) *types.Var {
	for {
		switch x := ast.Unparen(expr).(type) {
		case *ast.Ident:
			variable, _ := info.ObjectOf(x).(*types.Var)
			return variable
		case *ast.SelectorExpr:
			if selection, ok := info.Selections[x]; !ok || selection.Kind() != types.FieldVal {
				return nil
			}
			expr = x.X
		case *ast.IndexExpr:
			expr = x.X
		case *ast.StarExpr:
			expr = x.X
		case *ast.SliceExpr:
			expr = x.X
		case *ast.UnaryExpr:
			expr = x.X
		default:
			return nil
		}
	}
}
