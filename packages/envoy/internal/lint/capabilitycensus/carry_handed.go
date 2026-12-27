package capabilitycensus

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

const handOffAdvice = ": hand it only ctx, values that hold no reference and values a builder named in Handed makes, or take the hold out of " +
	"Handed and pin in Holds each function the call reaches"

type handOff struct {
	run      *run
	builders map[string]string
}

func (r *run) handOffs(code *builtCode, key SiteKey, entry Translation, site string) (map[*ast.CallExpr]bool, []finding) {
	calls := map[*ast.CallExpr]bool{}
	if len(entry.Handed) == 0 {
		return calls, nil
	}
	named := r.c.named[key.Function]
	var findings []finding
	var faults []string
	for _, held := range slices.Sorted(maps.Keys(entry.Handed)) {
		if len(r.c.named[held]) == 0 {
			faults = append(faults, fmt.Sprintf("holds %s by its hand-off in Handed, which names no function", held))
		}
		for _, builder := range slices.Sorted(maps.Keys(entry.Handed[held].Builders)) {
			nodes := r.c.named[builder]
			if len(nodes) == 0 {
				faults = append(faults, fmt.Sprintf("names %s as a builder in Handed, which names no function", builder))
				continue
			}
			var now []string
			for _, n := range nodes {
				if hash := r.entryCode(code, n); hash != "" && !slices.Contains(now, hash) {
					now = append(now, hash)
				}
			}
			if pin := entry.Handed[held].Builders[builder]; !slices.Contains(now, pin) {
				findings = append(findings, r.c.findingAt(named[0], checkCarry, fmt.Sprintf("%s pins the code of %s as %s in Handed, and that code "+
					"now hashes to %s: read the hold's reason again against that code, and pin its hash in Builders (Stops in internal/dispatch/api/capability_census*.go) where "+
					"the reason holds for it, or take the builder out", site, builder, orNone([]string{pin}), orNone(now))))
			}
		}
	}
	pairs := r.laterPairs(key.Function, entry.Later)
	for _, writer := range slices.SortedFunc(maps.Keys(pairs), func(x, y *node) int { return strings.Compare(x.name, y.name) }) {
		for _, between := range pairs[writer] {
			for _, at := range r.ownCalls(writer) {
				if at == between.second.expr || at.Pos() <= between.first.expr.End() || at.End() > between.second.expr.End() {
					continue
				}
				held := r.c.calledName(at)
				hold, ok := entry.Handed[held]
				if !ok {
					continue
				}
				calls[at] = true
				check := handOff{run: r, builders: hold.Builders}
				for _, why := range check.operands(writer, at, between.second.expr) {
					site, _ := report.SiteOf(r.c.pass, at.Pos())
					faults = append(faults, fmt.Sprintf("holds the call of %s by its hand-off (Translation.Handed), and %s, at %s:%d, %s", held,
						writer.function(), site.Path, site.Line, why))
				}
			}
		}
	}
	for _, fault := range faults {
		findings = append(findings, r.c.findingAt(named[0], checkCarry, site+" "+fault+handOffAdvice))
	}
	return calls, findings
}

func (h handOff) operands(writer *node, at, later *ast.CallExpr) []string {
	info := h.run.c.pass.TypesInfo
	var faults []string
	if selector, ok := ast.Unparen(at.Fun).(*ast.SelectorExpr); ok {
		if selection := info.Selections[selector]; selection != nil && selection.Kind() == types.MethodVal {
			if why := h.receiver(selector.X, later); why != "" {
				faults = append(faults, why)
			}
		}
	}
	for _, argument := range at.Args {
		if why := h.argument(writer, argument, at); why != "" {
			faults = append(faults, why)
		}
	}
	return faults
}

func (h handOff) receiver(receiver ast.Expr, later *ast.CallExpr) string {
	info := h.run.c.pass.TypesInfo
	text := types.ExprString(receiver)
	variable := handedVar(info, receiver)
	for _, operand := range operands(info, later) {
		if variable != nil && handedVar(info, operand) == variable {
			return "hands it the receiver " + text + ", which the later call is handed too"
		}
		if holdsValue(info.TypeOf(operand), info.TypeOf(receiver), map[types.Type]bool{}) {
			return "hands it the receiver " + text + ", a value of a type the later call's operand " + types.ExprString(operand) + " can hold"
		}
	}
	return ""
}

func (h handOff) argument(writer *node, argument ast.Expr, at *ast.CallExpr) string {
	info := h.run.c.pass.TypesInfo
	t := info.TypeOf(argument)
	if t == nil || noHold(t) || referentsOf(t).empty() {
		return ""
	}
	text := types.ExprString(argument)
	var variable *types.Var
	if ident, ok := ast.Unparen(argument).(*ast.Ident); ok {
		variable, _ = info.Uses[ident].(*types.Var)
	}
	if variable == nil || writer.body == nil || variable.Pos() < writer.body.Pos() || variable.Pos() >= writer.body.End() {
		return "hands it " + text + ", which is neither ctx, nor a value that holds no reference, nor a value a builder named in Handed makes"
	}
	builder, result, defined, why := h.definedBy(writer, variable)
	if why != "" {
		return "hands it " + text + ", " + why
	}
	if why := h.usedBefore(writer, variable, defined, at); why != "" {
		return "hands it " + text + ", " + why
	}
	if why := h.made(builder, result); why != "" {
		return "hands it " + text + ", made by " + builder.function() + ", which " + why
	}
	return ""
}

func (h handOff) definedBy(writer *node, variable *types.Var) (*node, int, token.Pos, string) {
	info := h.run.c.pass.TypesInfo
	var builder *node
	result, count := -1, 0
	var defined token.Pos
	ast.Inspect(writer.body, func(visited ast.Node) bool {
		assign, ok := visited.(*ast.AssignStmt)
		if !ok {
			return true
		}
		for index, target := range assign.Lhs {
			if ident, ok := ast.Unparen(target).(*ast.Ident); !ok || info.ObjectOf(ident) != variable {
				continue
			}
			count++
			defined = assign.End()
			if assign.Tok != token.DEFINE || len(assign.Rhs) != 1 {
				continue
			}
			call, ok := ast.Unparen(assign.Rhs[0]).(*ast.CallExpr)
			if !ok {
				continue
			}
			name := h.run.c.calledName(call)
			if _, named := h.builders[name]; !named {
				continue
			}
			if fn := h.run.c.calledFunc(call); fn != nil {
				builder, result = h.run.c.nodeOf(fn), index
			}
		}
		return true
	})
	if count != 1 || builder == nil {
		return nil, 0, defined, "which the writer does not define once from a call of a builder named in Handed"
	}
	return builder, result, defined, ""
}

func (h handOff) usedBefore(writer *node, variable *types.Var, defined token.Pos, at *ast.CallExpr) string {
	info := h.run.c.pass.TypesInfo
	tested := map[*ast.Ident]bool{}
	ast.Inspect(writer.body, func(visited ast.Node) bool {
		if binary, ok := visited.(*ast.BinaryExpr); ok && (binary.Op == token.EQL || binary.Op == token.NEQ) {
			for _, side := range []ast.Expr{binary.X, binary.Y} {
				if ident, ok := ast.Unparen(side).(*ast.Ident); ok {
					tested[ident] = true
				}
			}
		}
		return true
	})
	var why string
	ast.Inspect(writer.body, func(visited ast.Node) bool {
		ident, ok := visited.(*ast.Ident)
		if !ok || why != "" || info.Uses[ident] != variable || ident.Pos() < defined || ident.Pos() >= at.Pos() || tested[ident] {
			return true
		}
		site, _ := report.SiteOf(h.run.c.pass, ident.Pos())
		why = "which it uses at " + site.Path + ":" + strconv.Itoa(site.Line) + ", between its build and the hand-off"
		return true
	})
	return why
}

func (h handOff) made(builder *node, result int) string {
	if !builder.api || builder.body == nil {
		return "the census cannot read"
	}
	var why string
	ast.Inspect(builder.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			if why == "" && result < len(x.Results) {
				why = h.madeIn(builder, x.Results[result], map[*types.Var]bool{})
			}
		}
		return why == ""
	})
	return why
}

func (h handOff) madeIn(builder *node, value ast.Expr, seen map[*types.Var]bool) string {
	info := h.run.c.pass.TypesInfo
	if t := info.TypeOf(value); t == nil || referentsOf(t).empty() || info.Types[value].IsNil() {
		return ""
	}
	unmade := func() string {
		site, _ := report.SiteOf(h.run.c.pass, value.Pos())
		return "returns " + types.ExprString(value) + " (" + site.Path + ":" + strconv.Itoa(site.Line) + "), which it does not make itself"
	}
	switch x := ast.Unparen(value).(type) {
	case *ast.CompositeLit:
		for _, element := range x.Elts {
			if pair, ok := element.(*ast.KeyValueExpr); ok {
				element = pair.Value
			}
			if why := h.madeIn(builder, element, seen); why != "" {
				return why
			}
		}
		return ""
	case *ast.UnaryExpr:
		if x.Op != token.AND {
			return unmade()
		}
		if literal, ok := ast.Unparen(x.X).(*ast.CompositeLit); ok {
			return h.madeIn(builder, literal, seen)
		}
		if ident, ok := ast.Unparen(x.X).(*ast.Ident); ok {
			return h.local(builder, ident, seen, unmade)
		}
	case *ast.CallExpr:
		if fn, ok := info.Uses[identOf(x.Fun)].(*types.Builtin); ok && len(x.Args) > 0 {
			switch fn.Name() {
			case "new":
				if referentsOf(info.TypeOf(x.Args[0])).empty() {
					return ""
				}
			case "make":
				if made, ok := info.TypeOf(x).Underlying().(*types.Slice); ok && referentsOf(made.Elem()).empty() {
					return ""
				}
			}
		}
	case *ast.Ident:
		return h.local(builder, x, seen, unmade)
	}
	return unmade()
}

func (h handOff) local(builder *node, ident *ast.Ident, seen map[*types.Var]bool, unmade func() string) string {
	info := h.run.c.pass.TypesInfo
	variable, _ := info.Uses[ident].(*types.Var)
	if variable == nil || variable.Pos() < builder.body.Pos() || variable.Pos() >= builder.body.End() {
		return unmade()
	}
	if seen[variable] {
		return ""
	}
	seen[variable] = true
	var why string
	at := func(node ast.Node, what string) {
		site, _ := report.SiteOf(h.run.c.pass, node.Pos())
		why = what + " (" + site.Path + ":" + strconv.Itoa(site.Line) + ") before it returns it"
	}
	ast.Inspect(builder.body, func(visited ast.Node) bool {
		if why != "" {
			return false
		}
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.AssignStmt:
			for index, target := range x.Lhs {
				if handedVar(info, target) != variable {
					continue
				}
				if len(x.Rhs) != len(x.Lhs) {
					at(target, "assigns "+types.ExprString(target)+" one of the results of "+types.ExprString(x.Rhs[0]))
					return false
				}
				if why = h.madeIn(builder, x.Rhs[index], seen); why != "" {
					return false
				}
			}
		case *ast.ValueSpec:
			for index, name := range x.Names {
				if info.Defs[name] != variable || len(x.Values) == 0 {
					continue
				}
				if len(x.Values) != len(x.Names) {
					at(name, "defines "+name.Name+" as one of the results of "+types.ExprString(x.Values[0]))
					return false
				}
				if why = h.madeIn(builder, x.Values[index], seen); why != "" {
					return false
				}
			}
		case *ast.RangeStmt:
			for _, each := range []ast.Expr{x.Key, x.Value} {
				if each != nil && handedVar(info, each) == variable {
					at(each, "takes "+types.ExprString(each)+" from what it ranges over")
					return false
				}
			}
		case *ast.CallExpr:
			if fn, ok := info.Uses[identOf(x.Fun)].(*types.Builtin); ok && (fn.Name() == "len" || fn.Name() == "cap") {
				return false
			}
			if selector, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr); ok && handedVar(info, selector.X) == variable {
				if selection := info.Selections[selector]; selection != nil && selection.Kind() == types.MethodVal {
					at(selector.X, "hands "+types.ExprString(selector.X)+" to a call as its receiver")
					return false
				}
			}
			for _, argument := range x.Args {
				if handedVar(info, argument) == variable {
					at(argument, "hands "+types.ExprString(argument)+" to a call")
					return false
				}
			}
		}
		return true
	})
	return why
}

func handedVar(info *types.Info, expr ast.Expr) *types.Var {
	for {
		switch x := ast.Unparen(expr).(type) {
		case *ast.Ident:
			variable, _ := info.ObjectOf(x).(*types.Var)
			return variable
		case *ast.SelectorExpr:
			if selection := info.Selections[x]; selection == nil || selection.Kind() != types.FieldVal {
				return nil
			}
			expr = x.X
		case *ast.IndexExpr:
			expr = x.X
		case *ast.StarExpr:
			expr = x.X
		case *ast.UnaryExpr:
			if x.Op != token.AND {
				return nil
			}
			expr = x.X
		default:
			return nil
		}
	}
}

func holdsValue(t, held types.Type, seen map[types.Type]bool) bool {
	if t == nil || held == nil || seen[t] {
		return false
	}
	seen[t] = true
	if types.Identical(t, held) {
		return true
	}
	switch u := t.Underlying().(type) {
	case *types.Pointer:
		return holdsValue(u.Elem(), held, seen)
	case *types.Slice:
		return holdsValue(u.Elem(), held, seen)
	case *types.Array:
		return holdsValue(u.Elem(), held, seen)
	case *types.Map:
		return holdsValue(u.Key(), held, seen) || holdsValue(u.Elem(), held, seen)
	case *types.Chan:
		return holdsValue(u.Elem(), held, seen)
	case *types.Struct:
		for field := range u.Fields() {
			if holdsValue(field.Type(), held, seen) {
				return true
			}
		}
	case *types.Interface:
		return types.Implements(held, u)
	}
	return false
}
