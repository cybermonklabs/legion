package instrument

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"
)

// bound is what a call applies and passes, under the names that generated statements give its
// operands. The compiler evaluates the right side of one assignment in the order it evaluates the
// operands of a call, so one assignment binds them all unless a name has to exist before that.
type bound struct {
	callee    string
	arguments []string
	// receiver, path and subject are what a publication's registration takes.
	receiver, path, subject string

	// operand is the receiver or the function value, bound to name. first gives it an assignment of
	// its own, before the arguments.
	operand        ast.Expr
	name           string
	prefix, suffix string
	first          bool

	// names and values follow the operand; the arguments are the last of them. An argument under
	// the blank name stays in the call.
	names, values []string
	// results is the one call whose several results are the arguments.
	results string
	// late binds what the original evaluates after the arguments.
	late string
	// typed names a function of the callee's type, for the arguments that take their type from it.
	typed string
}

func (b *bound) call(anchor string) string {
	return b.callee + anchor + "(" + strings.Join(b.arguments, ", ") + ")"
}

func (b *bound) hold(name, value string) {
	b.names, b.values = append(b.names, name), append(b.values, value)
}

func assign(names []string) string { return strings.Join(names, ", ") + " := " }

// assignments binds the operands where generated code repeats their text.
func (b *bound) assignments(file *sourceFile) string {
	var names, values []string
	text := ""
	if b.operand != nil {
		value := b.prefix + file.text(b.operand.Pos(), b.operand.End()) + b.suffix
		if b.first {
			text = b.name + " := " + value + "; "
		} else {
			names, values = append(names, b.name), append(values, value)
		}
	}
	for i, name := range b.names {
		if name != "_" {
			names, values = append(names, name), append(values, b.values[i])
		}
	}
	if b.results != "" {
		text += assign(b.arguments) + b.results + "; "
	} else if len(names) > 0 {
		text += assign(names) + strings.Join(values, ", ") + "; "
	}
	return text + b.late
}

func (g *generator) bind(own *callable, app *application) *bound {
	info, call, file := own.pkg.info, app.call, own.file
	out := &bound{receiver: "nil", typed: file.text(call.Fun.Pos(), call.Fun.End())}
	selector, _ := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	selection := info.Selections[selector]
	results := several(info, call)
	method, named := selection != nil && selection.Kind() == types.MethodVal, false
	if method {
		out.prefix, out.suffix, named = receiver(own.pkg.types, selection)
	}
	selected := ""
	switch {
	case method && named:
		out.operand, out.name, out.receiver = selector.X, "storeauditReceiver", "storeauditReceiver"
		out.callee = out.name + "." + selector.Sel.Name
		selected = out.callee
	case method && app.publication != nil:
		out.callee, out.receiver, out.path = "storeauditFunction", "storeauditEndpoint", "nil"
		addressed := address(info, selector.X)
		holder := addressed + file.text(selector.X.Pos(), selector.X.End())
		if applies(selector.X) {
			holder, selected = "storeauditHolder", "storeauditHolder."+selector.Sel.Name
			out.operand, out.name, out.prefix, out.first = selector.X, holder, addressed, true
			if results == nil {
				out.hold(out.callee, selected)
			} else {
				out.late = out.callee + " := " + selected + "; "
			}
		} else {
			out.operand, out.name = call.Fun, out.callee
		}
		out.late += out.receiver + " := " + capture(holder, app.publication.path, app.publication) + "; "
	case app.target != nil && !method:
		out.callee = out.typed
	default:
		out.operand, out.name, out.callee, selected = call.Fun, "storeauditFunction", "storeauditFunction", "storeauditFunction"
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

	subject := -1
	if known := app.publication; known != nil {
		subject = known.subject
		if known.expression {
			subject++
		}
	}
	if results != nil {
		out.results = file.text(call.Args[0].Pos(), call.Args[0].End())
		for i := range results.Len() {
			out.arguments = append(out.arguments, fmt.Sprintf("storeauditArgument%d", i))
		}
	} else {
		for i, argument := range call.Args {
			name, text, typed := fmt.Sprintf("storeauditArgument%d", i), file.text(argument.Pos(), argument.End()), info.Types[argument]
			if i != subject && (typed.Value != nil || typed.IsNil()) {
				out.arguments = append(out.arguments, text)
				out.hold("_", "struct{}{}")
				continue
			}
			if typed.IsNil() {
				text = "(*" + g.adapters[own.pkg].alias("Msg") + ")(nil)"
			}
			out.arguments = append(out.arguments, name)
			out.hold(name, text)
		}
	}
	if call.Ellipsis.IsValid() {
		out.arguments[len(out.arguments)-1] += "..."
	}
	if known := app.publication; known != nil {
		out.subject = "&" + out.arguments[subject]
		if known.expression {
			out.receiver, out.path = out.arguments[0], known.path
		}
	}
	return out
}

// several is the results of the one call whose results are all of call's arguments.
func several(info *types.Info, call *ast.CallExpr) *types.Tuple {
	if len(call.Args) != 1 {
		return nil
	}
	results, _ := info.TypeOf(call.Args[0]).(*types.Tuple)
	return results
}

// applies says evaluating expr makes a call or receives from a channel, or that its text can hold
// edits of its own. Generated code evaluates such an operand once, in its place.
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

// infers says expr is a generic function or method that leaves type arguments to its context.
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

// contextual says argument takes its type from the parameter: a generic function that leaves type
// arguments to it, or an untyped value that is no constant. A variable would give it another type,
// or none.
func contextual(info *types.Info, argument ast.Expr) bool {
	return infers(info, argument) || info.Types[argument].Value == nil && untyped(info, argument)
}

// untyped says expr has no type of its own: a comparison, or an operation on such operands. The
// typechecker records the type that the context gave it, so the expression alone shows this.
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

// receiver is what turns the operand of a method value into the receiver that the method takes,
// which the language evaluates and copies at the call: the embedded fields that promote the
// method, and the address of the operand or the value it points to. named is false where another
// package keeps one of those fields unexported. A shorter path past such a field could name a field
// that hides the promoted one.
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

// address is the operator that hands on the variable operand names and not a copy of it: a
// connection that its holder embeds by value has no other identity.
func address(info *types.Info, operand ast.Expr) string {
	typed := info.Types[operand]
	if _, points := typed.Type.Underlying().(*types.Pointer); !points && typed.Addressable() {
		return "&"
	}
	return ""
}

func capture(holder, path string, known *publication) string {
	if path == "" {
		path = "nil"
	}
	if known.dispatched {
		return fmt.Sprintf("%s(%s, %s, %q)", hook("CaptureDispatchedReceiver"), holder, path, known.method)
	}
	return fmt.Sprintf("%s(%s, %s)", hook("CapturePromotedReceiver"), holder, path)
}

// fieldPath is the embedded fields that promote selection's method, or nothing where there is none.
func fieldPath(selection *types.Selection) string {
	index := selection.Index()
	if len(index) < 2 {
		return ""
	}
	var fields []string
	for _, i := range index[:len(index)-1] {
		fields = append(fields, fmt.Sprint(i))
	}
	return "[]int{" + strings.Join(fields, ", ") + "}"
}
