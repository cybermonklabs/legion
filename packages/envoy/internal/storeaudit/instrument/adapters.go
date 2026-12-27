package instrument

import (
	"fmt"
	"go/ast"
	"go/types"
	"maps"
	"slices"
	"strings"

	register "github.com/sjawhar/envoy/internal/storesites"
)

const (
	fresh         = "\x00"
	freshExported = "\x00\x00"
)

const recorderName = fresh + "Recorder"

type scope string

const (
	imported scope = recorderName + "."
	hosted   scope = ""
)

func (s scope) hook(name string) string { return string(s) + name }

func (s scope) support(name string) string { return string(s) + freshExported + name }

func (s scope) native(t types.Type) string {
	switch text := types.TypeString(types.Unalias(t), func(pkg *types.Package) string { return pkg.Path() }); text {
	case "context.Context":
		return s.support("Context")
	case "time.Duration":
		return s.support("Duration")
	case "*" + natsGo + ".Msg":
		return "*" + s.hook("Message")
	case "[]byte", "[]uint8":
		return s.support("Bytes")
	case "string":
		return s.support("String")
	case "error":
		return s.support("Error")
	default:
		return text
	}
}

func (s scope) parameters(fn *types.Func) []string {
	var out []string
	for parameter := range fn.Signature().Params().Variables() {
		out = append(out, s.native(parameter.Type()))
	}
	return out
}

func (s scope) results(fn *types.Func) string {
	var out []string
	for result := range fn.Signature().Results().Variables() {
		out = append(out, s.native(result.Type()))
	}
	if len(out) == 1 {
		return out[0]
	}
	return "(" + strings.Join(out, ", ") + ")"
}

func (s scope) receiver(fn *types.Func) string {
	if !abstract(fn) {
		return "*" + s.hook("Connection")
	}
	return fmt.Sprintf("interface{ %s(%s) %s }", fn.Name(), strings.Join(s.parameters(fn), ", "), s.results(fn))
}

func (s scope) fields(path string) string { return "[]" + s.support("Int") + "{" + path + "}" }

func (s scope) capture(holder, path string, known *publication) string {
	if known.dispatched {
		return fmt.Sprintf("%s(%s, %s, %q)", s.hook("CaptureDispatchedReceiver"), holder, s.fields(path), known.method)
	}
	return fmt.Sprintf("%s(%s, %s)", s.hook("CapturePromotedReceiver"), holder, s.fields(path))
}

const captured = "captured"

func (s scope) publication(known *publication, receiver, path, subject, anchor string) string {
	switch {
	case path == "" && !known.dispatched:
		return fmt.Sprintf("%s%s(%s(%s, %s, %q))", s.hook("NativePublication"), anchor, s.support("Operands"), receiver, subject, known.method)
	case path != captured && known.dispatched:
		receiver, path = s.capture(receiver, path, known), captured
	}
	if path == captured {
		path = ""
	}
	return fmt.Sprintf("%s%s(%s, %s, %s(%s), %q)", s.hook("NativePromotedPublication"), anchor, receiver, s.fields(path), s.support("Subject"), subject, known.method)
}

func argument(i int) string { return fmt.Sprintf("%sArgument%d", fresh, i) }

type wrapper struct {
	generic, defined, function, literal, passed string
}

func (s scope) wrapper(held *value, bound bool) wrapper {
	var generic, taken, declared, passed, returned []string
	signature := held.signature
	for i, parameter := range slices.Collect(signature.Params().Variables()) {
		t := fmt.Sprintf("A%d", i)
		if bound {
			t = s.native(parameter.Type())
		}
		generic = append(generic, t)
		if signature.Variadic() && i == signature.Params().Len()-1 {
			t, passed = "..."+t, append(passed, argument(i)+"...")
		} else {
			passed = append(passed, argument(i))
		}
		taken, declared = append(taken, t), append(declared, argument(i)+" "+t)
	}
	for i := range signature.Results().Len() {
		returned = append(returned, fmt.Sprintf("R%d", i))
	}
	results := "(" + strings.Join(returned, ", ") + ")"
	if bound {
		results = s.results(held.fn)
	}
	out := wrapper{
		function: "func(" + strings.Join(taken, ", ") + ") " + results,
		literal:  "func(" + strings.Join(declared, ", ") + ") " + results,
		passed:   strings.Join(passed, ", "),
	}
	out.defined = out.function
	if !bound {
		out.generic, out.defined = "[F ~"+out.function, "F"
		if names := append(generic, returned...); len(names) > 0 {
			out.generic += ", " + strings.Join(names, ", ") + " interface{}"
		}
		out.generic += "]"
	}
	return out
}

type adapters struct {
	scope
	pkg        *sourcePackage
	path       string
	body       strings.Builder
	line       int
	values     int
	written    map[string]bool
	imports    map[string]string
	promotions []string
}

func newAdapters(pkg *sourcePackage) *adapters {
	path := AdapterFile
	if pkg.dir != "." {
		path = pkg.dir + "/" + AdapterFile
	}
	return &adapters{scope: imported, pkg: pkg, path: path, line: 1, written: map[string]bool{}, imports: map[string]string{}}
}

func newRelays() *adapters { return &adapters{scope: hosted, path: BindingFile, line: 1} }

func (a *adapters) write(text string) int {
	line := a.line
	a.body.WriteString(text + "\n")
	a.line += strings.Count(text, "\n") + 1
	return line
}

func (a *adapters) at(line int) register.GeneratedPosition {
	return register.GeneratedPosition{File: generatedPath(a.path), Line: line}
}

func (g *generator) adapt(held *value, origin register.GeneratedOrigin, entered register.GeneratedPosition, calls ...register.GeneratedPosition) {
	in := held.in.pkg
	row := register.GeneratedApplication{Source: held.source, Target: origin.Target, Signature: origin.Signature,
		Entry: g.stand(in, entered, origin.Target, origin.Signature), Kind: register.ApplicationDirect}
	if abstract(held.fn) {
		row.Kind = register.ApplicationInterface
	}
	for _, position := range calls {
		row.Position = position
		g.apply(in, row, held.fn)
	}
}

func (a *adapters) relays(origin, creation, call, publication, raise string) (entered, raised int) {
	recovered, relayed, published := fresh+"Recovered", fresh+"Relayed", fresh+"Published"
	entered = a.write(fmt.Sprintf("if %s := recover(); %s(%s) {", recovered, a.support("Panicking"), recovered))
	a.write(fmt.Sprintf("%s := %s(%q, %s)", relayed, a.support("Reserve"), origin, creation))
	a.write("defer " + relayed + ".Finish()")
	if publication != "" {
		a.write("var " + published + " func()")
		a.write("defer func() { " + published + "() }()")
	}
	a.write("defer " + call)
	if publication != "" {
		entered = a.write("defer func() { " + published + " = " + publication + " }()")
	}
	a.write("defer " + relayed + ".Begin()")
	raised = a.write(raise + "(" + recovered + ")")
	a.write("}")
	a.write(a.hook("RelayNilRecover") + "()")
	return entered, raised
}

func (a *adapters) perform(entered, call string, returns bool) (enters, made int) {
	enters = a.write(entered)
	return enters, a.write(returning(call, returns))
}

func returning(call string, returns bool) string {
	if returns {
		return "return " + call
	}
	return call
}

func (a *adapters) relay(g *generator, held *value, origin register.GeneratedOrigin, bound bool, receiver, path string) string {
	name, spelled, known := g.export("Relay"), a.wrapper(held, bound), held.publication
	taken, opening, closing, publication := "target "+spelled.defined, "F(", ")", ""
	if bound {
		taken, opening, closing = taken+", "+receiver+" interface{}", "", ""
	}
	if known != nil {
		publication = a.publication(known, receiver, path, "&"+argument(known.operand()), "")
	}
	a.write(fmt.Sprintf("func %s%s(creation Token, %s, direct %s) %s {", name, spelled.generic, taken, spelled.function, spelled.defined))
	a.write("return " + opening + spelled.literal + " {")
	entered, raised := a.relays(originID(held.source), "creation", "target("+spelled.passed+")", publication, "panic")
	made := a.write(returning("direct("+spelled.passed+")", held.signature.Results().Len() > 0))
	a.write("}" + closing)
	a.write("}")
	g.adapt(held, origin, a.at(entered), a.at(made), a.at(raised))
	return name
}

func (a *adapters) raise(g *generator) (string, register.GeneratedPosition) {
	name := g.export("Raise")
	return name, a.at(a.write("func " + name + "(recovered interface{}) { panic(recovered) }"))
}

func (a *adapters) value(g *generator, held *value, origin register.GeneratedOrigin, promoted bool) string {
	a.values++
	name, known := fmt.Sprintf("%sValue%d", fresh, a.values), held.publication
	bound := known != nil && !known.expression
	spelled := a.wrapper(held, bound)
	taken, receiver, path := "target "+spelled.defined, "", ""
	switch {
	case bound && promoted:
		taken, receiver, path = taken+", endpoint interface{}", "endpoint", captured
	case bound:
		taken, receiver = "receiver "+a.receiver(held.fn), "receiver"
	case known != nil:
		receiver, path = argument(0), known.path
	}
	a.write(fmt.Sprintf("func %s%s(creation %s, %s) %s {", name, spelled.generic, a.hook("Token"), taken, spelled.defined))
	if bound && !promoted {
		a.write("target := receiver." + held.fn.Name())
		if known.dispatched {
			a.write("endpoint := " + a.capture("receiver", "", known))
			receiver, path = "endpoint", captured
		}
	}
	opening, closing := "F(", ")"
	if bound {
		opening, closing = "", ""
	}
	if origin.Relay {
		opening, closing = a.hook(g.relays.relay(g, held, origin, bound, receiver, path))+"(creation, target, ", ")"
		if bound {
			opening += receiver + ", "
		}
	}
	entered := fmt.Sprintf("defer %s(%q, creation)()", a.hook("Invoke"), originID(held.source))
	if known != nil {
		entered += "; defer " + a.publication(known, receiver, path, "&"+argument(known.operand()), "") + "()"
	}
	a.write("return " + opening + spelled.literal + " {")
	enters, made := a.perform(entered, "target("+spelled.passed+")", held.signature.Results().Len() > 0)
	a.write("}" + closing)
	a.write("}")
	g.adapt(held, origin, a.at(enters), a.at(made))
	return name
}

func (a *adapters) qualify(pkg *types.Package) string {
	if pkg == a.pkg.types {
		return ""
	}
	if a.imports[pkg.Path()] == "" {
		a.imports[pkg.Path()] = fmt.Sprintf("%sImport%d", fresh, len(a.imports))
	}
	return a.imports[pkg.Path()]
}

func (a *adapters) spell(t types.Type) string { return types.TypeString(t, a.qualify) }

func (a *adapters) respell(file *sourceFile, expr ast.Expr, renamed map[types.Object]string) string {
	var out strings.Builder
	at, selected := expr.Pos(), map[*ast.Ident]bool{}
	ast.Inspect(expr, func(node ast.Node) bool {
		if selector, ok := node.(*ast.SelectorExpr); ok {
			selected[selector.Sel] = true
		}
		name, ok := node.(*ast.Ident)
		if !ok {
			return true
		}
		object := a.pkg.info.Uses[name]
		text := renamed[object]
		if used, ok := object.(*types.PkgName); ok {
			text = a.qualify(used.Imported())
		} else if object != nil && object.Pkg() != nil && object.Pkg() != a.pkg.types && !selected[name] {
			text = a.qualify(object.Pkg()) + "." + name.Name
		}
		if text != "" {
			out.WriteString(file.text(at, name.Pos()) + text)
			at = name.End()
		}
		return true
	})
	return out.String() + file.text(at, expr.End())
}

func (a *adapters) beside(g *generator, fn *types.Func, kind, results string) (name, call string) {
	own := g.census.byFunc[fn]
	declaration, renamed := own.decl, map[types.Object]string{}
	var parameters, arguments, declared, passed, returned []string
	for _, field := range declaration.Type.TypeParams.List {
		for _, name := range field.Names {
			arguments = append(arguments, fmt.Sprintf("%sType%d", fresh, len(arguments)))
			renamed[a.pkg.info.Defs[name]] = arguments[len(arguments)-1]
		}
	}
	for _, field := range declaration.Type.TypeParams.List {
		for range field.Names {
			parameters = append(parameters, arguments[len(parameters)]+" "+a.respell(own.file, field.Type, renamed))
		}
	}
	for _, field := range declaration.Type.Params.List {
		for range max(len(field.Names), 1) {
			declared = append(declared, argument(len(passed))+" "+a.respell(own.file, field.Type, renamed))
			passed = append(passed, argument(len(passed)))
		}
	}
	if fn.Signature().Variadic() {
		passed[len(passed)-1] += "..."
	}
	if results == "" {
		if declaration.Type.Results != nil {
			for _, field := range declaration.Type.Results.List {
				for range max(len(field.Names), 1) {
					returned = append(returned, a.respell(own.file, field.Type, renamed))
				}
			}
		}
		results = "(" + strings.Join(returned, ", ") + ")"
	}
	receiver, called := "", fn.Name()
	if declaration.Recv != nil {
		receiver, called = "("+fresh+"Receiver "+a.respell(own.file, declaration.Recv.List[0].Type, renamed)+") ", fresh+"Receiver."+called
	}
	name = g.export(kind)
	a.write(fmt.Sprintf("func %s%s[%s](%s) %s {", receiver, name, strings.Join(parameters, ", "), strings.Join(declared, ", "), results))
	return name, called + "[" + strings.Join(arguments, ", ") + "](" + strings.Join(passed, ", ") + ")"
}

func (a *adapters) generic(g *generator, held *value, origin register.GeneratedOrigin) string {
	name, call := a.beside(g, held.fn, "Value", "")
	if origin.Relay {
		raise, raised := g.relays.raise(g)
		entered, relayed := a.relays(originID(held.source), a.hook("Token")+"{}", call, "", a.hook(raise))
		g.adapt(held, origin, a.at(entered), a.at(relayed), raised)
	}
	enters, made := a.perform(fmt.Sprintf("defer %s(%q, %s{})()", a.hook("Invoke"), originID(held.source), a.hook("Token")), call, held.signature.Results().Len() > 0)
	a.write("}")
	g.adapt(held, origin, a.at(enters), a.at(made))
	return name
}

func (a *adapters) launcher(g *generator, own *callable, app *application, row register.GeneratedApplication) string {
	launched := fresh + "Launched"
	name, call := a.beside(g, app.target, "Launch", "func("+a.hook("Token")+")")
	a.write("return func(" + launched + " " + a.hook("Token") + ") {")
	enters, made := a.perform(fmt.Sprintf("defer %[1]s.Adopt()(); defer %[2]s(%[3]q, %[1]s)()", launched, a.hook("Invoke"), originID(app.source)), call, false)
	a.write("}")
	a.write("}")
	entry := g.stand(own.pkg, a.at(enters), g.stood(app), row.Signature)
	g.apply(own.pkg, g.inward(app, entry, a.at(made)), app.target)
	return name
}

func (a *adapters) parameter(signature *types.Signature, index int) string {
	count := signature.Params().Len()
	index = min(index, count-1)
	name := fmt.Sprintf("%sParameter%dOf%dTo%d", fresh, index, count, signature.Results().Len())
	if signature.Variadic() {
		name += "Variadic"
	}
	if a.written[name] {
		return name
	}
	a.written[name] = true
	var generic, taken, returned []string
	for i := range count {
		t := fmt.Sprintf("A%d", i)
		generic = append(generic, t)
		if signature.Variadic() && i == count-1 {
			t = "..." + t
		}
		taken = append(taken, t)
	}
	for i := range signature.Results().Len() {
		returned = append(returned, fmt.Sprintf("R%d", i))
	}
	a.write(fmt.Sprintf("func %s[%s interface{}](_ func(%s) (%s), argument A%d) A%d { return argument }", name,
		strings.Join(append(generic, returned...), ", "), strings.Join(taken, ", "), strings.Join(returned, ", "), index, index))
	return name
}

func (a *adapters) expression(g *generator, own *callable, app *application) string {
	a.values++
	name, known, results := fmt.Sprintf("%sPublication%d", fresh, a.values), app.publication, a.results(app.target)
	taken, declared, passed := []string{"T"}, []string{argument(0) + " T"}, []string{argument(0)}
	for i, parameter := range a.parameters(app.target) {
		taken, declared, passed = append(taken, parameter), append(declared, argument(i+1)+" "+parameter), append(passed, argument(i+1))
	}
	shape := fmt.Sprintf("func(%s) %s", strings.Join(taken, ", "), results)
	a.write(fmt.Sprintf("func %s[T interface{}](target %s) %s {", name, shape, shape))
	a.write(fmt.Sprintf("return func(%s) %s {", strings.Join(declared, ", "), results))
	enters, made := a.perform("defer "+a.publication(known, argument(0), known.path, "&"+argument(known.operand()), "")+"()", "target("+strings.Join(passed, ", ")+")", true)
	a.write("}")
	a.write("}")
	row := g.inward(app, g.stand(own.pkg, a.at(enters), g.stood(app), signatureText(app.signature)), a.at(made))
	g.apply(own.pkg, row, app.target)
	return name
}

func (a *adapters) render(names *strings.Replacer, recorder, prelink string) []byte {
	var out strings.Builder
	out.WriteString("// Code generated by the store audit's instrumenter. DO NOT EDIT.\n\n")
	fmt.Fprintf(&out, "package %s\n\nimport (\n", a.pkg.types.Name())
	for _, path := range slices.Sorted(maps.Keys(a.imports)) {
		fmt.Fprintf(&out, "\t%s %q\n", a.imports[path], path)
	}
	fmt.Fprintf(&out, "\n\t%s %q\n)\n\n", recorderName, recorder)
	fmt.Fprintf(&out, "var _ = %s(%s{Prelink: %q})\n\n", a.hook("RegisterSourceMap"), a.hook("Binding"), prelink)
	if len(a.promotions) > 0 {
		fmt.Fprintf(&out, "func %s() (registered struct{}) {\n", registerPromotions)
		for _, statement := range a.promotions {
			out.WriteString("\t" + statement + "\n")
		}
		fmt.Fprintf(&out, "\treturn registered\n}\n\nvar _ = %s()\n\n", registerPromotions)
	}
	if a.body.Len() > 0 {
		fmt.Fprintf(&out, "//line %s:1\n%s", generatedPath(a.path), a.body.String())
	}
	return []byte(names.Replace(out.String()))
}

func (a *adapters) renderBinding(names *strings.Replacer, prelink string) []byte {
	var out strings.Builder
	fmt.Fprintf(&out, "// Code generated by the store audit's instrumenter. DO NOT EDIT.\n\n//go:build %s\n\npackage siterecord\n\n", buildTag)
	fmt.Fprintf(&out, "import (\n\t\"context\"\n\t\"reflect\"\n\t\"time\"\n)\n\nfunc init() { Prelink = %q }\n\n", prelink)
	out.WriteString(strings.ReplaceAll(supportSource, "Support", freshExported))
	if a.body.Len() > 0 {
		fmt.Fprintf(&out, "\n//line %s:1\n%s", generatedPath(a.path), a.body.String())
	}
	return []byte(names.Replace(out.String()))
}

const supportSource = `type (
	SupportBytes    = []byte
	SupportContext  = context.Context
	SupportDuration = time.Duration
	SupportError    = error
	SupportInt      = int
	SupportString   = string
)

type SupportReservation struct {
	origin   string
	creation Token
	end      func()
}

func SupportReserve(origin string, creation Token) *SupportReservation {
	return &SupportReservation{origin: origin, creation: creation}
}

func (reservation *SupportReservation) Begin() {
	reservation.end = Invoke(reservation.origin, reservation.creation)
}

func (reservation *SupportReservation) Finish() {
	if reservation.end != nil {
		reservation.end()
	}
}

func SupportPanicking(recovered any) bool { return recovered != nil }

func SupportOperands(receiver, operand any, method string) (*Connection, string, string) {
	connection, _ := receiver.(*Connection)
	return connection, SupportSubject(operand), method
}

func SupportSubject(operand any) string {
	switch operand := operand.(type) {
	case *string:
		return *operand
	case **Message:
		if *operand != nil {
			return (*operand).Subject
		}
	}
	return ""
}

func SupportHold[T any](holder *any, receiver T) T {
	*holder = receiver
	return receiver
}

func SupportCheck(receiver any) {
	if receiver == nil {
		var missing *int
		_ = *missing
	}
}

func SupportLaunchable(function any) {
	if reflect.ValueOf(function).IsNil() {
		var missing func()
		go missing()
	}
}

func SupportTypeOf(witness any) reflect.Type { return reflect.TypeOf(witness).Elem() }

func SupportFunctionType(function any) reflect.Type { return reflect.TypeOf(function) }

func SupportPointerTo(receiver reflect.Type) reflect.Type { return reflect.PointerTo(receiver) }
`
