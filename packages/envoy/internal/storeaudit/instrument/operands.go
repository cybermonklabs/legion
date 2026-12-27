package instrument

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"
)

type bound struct {
	callee                  string
	arguments               []string
	receiver, path, subject string

	operand        ast.Expr
	name           string
	prefix, suffix string
	first          bool

	names, values []string
	results       bool
	late          string
	typed         string
}

func (b *bound) call(anchor string) string {
	return b.callee + anchor + "(" + strings.Join(b.arguments, ", ") + ")"
}

func (b *bound) hold(name, value string) {
	b.names, b.values = append(b.names, name), append(b.values, value)
}

func (g *generator) bind(own *callable, app *application) *bound {
	info, call, file, held := own.pkg.info, app.call, own.file, g.adapters[own.pkg]
	out := &bound{typed: file.text(call.Fun.Pos(), call.Fun.End())}
	selector, _ := callee(call.Fun).(*ast.SelectorExpr)
	selection := info.Selections[selector]
	results := several(info, call)
	method, named := selection != nil && selection.Kind() == types.MethodVal, false
	if method {
		out.prefix, out.suffix, named = receiver(own.pkg.types, selection)
	}
	function, selected := fresh+"Function", ""
	switch {
	case method && named:
		out.operand, out.name, out.receiver = selector.X, fresh+"Receiver", fresh+"Receiver"
		out.callee = out.name + "." + selector.Sel.Name
		switch fun := ast.Unparen(call.Fun).(type) {
		case *ast.IndexExpr:
			out.callee += file.text(fun.Lbrack, fun.End())
		case *ast.IndexListExpr:
			out.callee += file.text(fun.Lbrack, fun.End())
		}
		selected = out.callee
	case method && app.publication != nil:
		out.callee, out.receiver, out.path = function, fresh+"Endpoint", captured
		addressed := address(info, selector.X)
		holder := addressed + file.text(selector.X.Pos(), selector.X.End())
		if applies(selector.X) {
			holder, selected = fresh+"Holder", fresh+"Holder."+selector.Sel.Name
			out.operand, out.name, out.prefix, out.first = selector.X, holder, addressed, true
			if results == nil {
				out.hold(out.callee, selected)
			} else {
				out.late = out.callee + " := " + selected + "; "
			}
		} else {
			out.operand, out.name = call.Fun, out.callee
		}
		out.late += out.receiver + " := " + held.capture(holder, app.publication.path, app.publication) + "; "
	case app.target != nil && !method:
		out.callee = out.typed
	default:
		out.operand, out.name, out.callee, selected = call.Fun, function, function, function
	}

	if out.operand != nil && !out.first {
		text := file.text(out.operand.Pos(), out.operand.End())
		switch moves := applies(out.operand); {
		case results != nil && !moves:
			out.late = out.name + " := " + out.prefix + text + out.suffix + "; " + out.late
			out.operand = nil
		case results != nil, moves && slices.ContainsFunc(call.Args, func(argument ast.Expr) bool { return contextual(info, argument) }):
			out.first = true
		}
	}
	if out.first {
		out.typed = selected
	}

	if results != nil {
		out.results = true
		for i := range results.Len() {
			out.arguments = append(out.arguments, argument(i))
		}
	} else {
		for i, passed := range call.Args {
			text, typed := file.text(passed.Pos(), passed.End()), info.Types[passed]
			subject := app.publication != nil && i == app.publication.operand()
			if !subject && (typed.Value != nil || typed.IsNil()) {
				out.arguments = append(out.arguments, text)
				out.hold("_", "struct{}{}")
				continue
			}
			if typed.IsNil() {
				text = "[1]*" + held.hook("Message") + "{}[0]"
			}
			out.arguments = append(out.arguments, argument(i))
			out.hold(argument(i), text)
		}
	}
	if call.Ellipsis.IsValid() {
		out.arguments[len(out.arguments)-1] += "..."
	}
	if known := app.publication; known != nil {
		out.subject = "&" + out.arguments[known.operand()]
		if known.expression {
			out.receiver, out.path = out.arguments[0], known.path
		}
	}
	return out
}

func callee(fun ast.Expr) ast.Expr {
	switch fun := ast.Unparen(fun).(type) {
	case *ast.IndexExpr:
		return callee(fun.X)
	case *ast.IndexListExpr:
		return callee(fun.X)
	default:
		return fun
	}
}

func several(info *types.Info, call *ast.CallExpr) *types.Tuple {
	if len(call.Args) != 1 {
		return nil
	}
	results, _ := info.TypeOf(call.Args[0]).(*types.Tuple)
	return results
}

func applies(expr ast.Expr) bool {
	found := false
	ast.Inspect(expr, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.FuncLit, *ast.CompositeLit, *ast.CallExpr:
			found = true
		case *ast.UnaryExpr:
			found = found || node.Op == token.ARROW
		}
		return !found
	})
	return found
}

func infers(info *types.Info, expr ast.Expr) bool {
	expr = ast.Unparen(expr)
	written := 0
	switch explicit := expr.(type) {
	case *ast.IndexExpr:
		written = 1
	case *ast.IndexListExpr:
		written = len(explicit.Indices)
	}
	instance, generic := info.Instances[calledName(expr)]
	return generic && instance.TypeArgs.Len() != written
}

func contextual(info *types.Info, argument ast.Expr) bool {
	return infers(info, argument) || info.Types[argument].Value == nil && untyped(info, argument)
}

func untyped(info *types.Info, expr ast.Expr) bool {
	constant := func(name *ast.Ident) bool {
		held, ok := info.Uses[name].(*types.Const)
		if !ok {
			return false
		}
		basic, ok := held.Type().(*types.Basic)
		return ok && basic.Info()&types.IsUntyped != 0
	}
	switch expr := ast.Unparen(expr).(type) {
	case *ast.BasicLit:
		return true
	case *ast.Ident:
		return constant(expr)
	case *ast.SelectorExpr:
		return constant(expr.Sel)
	case *ast.UnaryExpr:
		return expr.Op != token.AND && expr.Op != token.ARROW && untyped(info, expr.X)
	case *ast.BinaryExpr:
		switch expr.Op {
		case token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ:
			return true
		case token.SHL, token.SHR:
			return untyped(info, expr.X)
		}
		return untyped(info, expr.X) && untyped(info, expr.Y)
	}
	return false
}

func receiver(in *types.Package, selection *types.Selection) (prefix, suffix string, named bool) {
	held := selection.Recv()
	index := selection.Index()
	for _, i := range index[:len(index)-1] {
		if pointer, points := held.Underlying().(*types.Pointer); points {
			held = pointer.Elem()
		}
		field := held.Underlying().(*types.Struct).Field(i)
		if !field.Exported() && field.Pkg() != in {
			return "", "", false
		}
		held = field.Type()
		suffix += "." + field.Name()
	}
	method := selection.Obj().(*types.Func)
	if abstract(method) {
		return "", suffix, true
	}
	_, wants := types.Unalias(method.Signature().Recv().Type()).(*types.Pointer)
	_, points := types.Unalias(held).(*types.Pointer)
	switch {
	case wants && !points:
		return "(&", suffix + ")", true
	case points && !wants:
		return "(*", suffix + ")", true
	}
	return "", suffix, true
}

func address(info *types.Info, operand ast.Expr) string {
	typed := info.Types[operand]
	if _, points := typed.Type.Underlying().(*types.Pointer); !points && typed.Addressable() {
		return "&"
	}
	return ""
}

func fieldPath(selection *types.Selection) string {
	index := selection.Index()
	var fields []string
	for _, i := range index[:len(index)-1] {
		fields = append(fields, fmt.Sprint(i))
	}
	return strings.Join(fields, ", ")
}
