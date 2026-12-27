package instrument

import (
	"fmt"
	"go/types"
	"maps"
	"slices"
	"strings"

	register "github.com/sjawhar/envoy/internal/storesites"
)

type requestCaller struct {
	position register.GeneratedPosition
	method   string
}

// recorderName is the recorder's import in every generated file that calls it. Package variables
// that hold the recorder's functions would not do: an initializer that reached one would wait for
// it, and so run after product variables that the original package initializes later.
const recorderName = "storeauditRecorder"

func hook(name string) string { return recorderName + "." + name }

// adapters is the file that a rewritten package gains.
type adapters struct {
	pkg        *sourcePackage
	path       string
	body       strings.Builder
	line       int
	values     int
	written    map[string]bool
	aliases    map[string]bool
	helpers    map[string]bool
	imports    map[string]string
	callers    []requestCaller
	promotions []string
}

func newAdapters(pkg *sourcePackage) *adapters {
	path := AdapterFile
	if pkg.dir != "." {
		path = pkg.dir + "/" + AdapterFile
	}
	return &adapters{pkg: pkg, path: path, line: 1, written: map[string]bool{}, aliases: map[string]bool{}, helpers: map[string]bool{}, imports: map[string]string{}}
}

func (a *adapters) token() string { return a.alias("Token") }

func (a *adapters) alias(name string) string {
	a.aliases[name] = true
	return "storeaudit" + name
}

func (a *adapters) helper(name string) string {
	a.helpers[name] = true
	switch name {
	case "Reserve":
		a.token()
	case "Operands":
		a.alias("Conn")
		a.helper("Subject")
	case "Subject":
		a.alias("Msg")
	}
	return "storeaudit" + name
}

func (a *adapters) native(t types.Type) string {
	switch text := types.TypeString(types.Unalias(t), func(pkg *types.Package) string { return pkg.Path() }); text {
	case "context.Context":
		return a.alias("Context")
	case "time.Duration":
		return a.alias("Duration")
	case "*" + natsGo + ".Msg":
		return "*" + a.alias("Msg")
	default:
		return text
	}
}

func (a *adapters) parameters(fn *types.Func) []string {
	var out []string
	for parameter := range fn.Signature().Params().Variables() {
		out = append(out, a.native(parameter.Type()))
	}
	return out
}

func (a *adapters) results(fn *types.Func) string {
	var out []string
	for result := range fn.Signature().Results().Variables() {
		out = append(out, a.native(result.Type()))
	}
	if len(out) == 1 {
		return out[0]
	}
	return "(" + strings.Join(out, ", ") + ")"
}

// receiver is the type a publication's receiver is passed as. An interface keeps its own dispatch
// at the call, after the operands.
func (a *adapters) receiver(fn *types.Func) string {
	if !abstract(fn) {
		return "*" + a.alias("Conn")
	}
	return fmt.Sprintf("interface{ %s(%s) %s }", fn.Name(), strings.Join(a.parameters(fn), ", "), a.results(fn))
}

// relay is the start of a wrapper whose target may call recover. In a panic it defers the target
// directly and raises the same value again. A nil recover can also mean a legacy nil panic, which
// the recorder judges.
func (a *adapters) relay(id, creation, call, anchor string) []string {
	return []string{
		"if storeauditRecovered := recover(); storeauditRecovered != nil {",
		fmt.Sprintf("storeauditRelayed := %s(%q, %s);", a.helper("Reserve"), id, creation),
		"defer storeauditRelayed.finish();",
		"defer " + call + ";",
		"defer storeauditRelayed.begin();",
		"panic" + anchor + "(storeauditRecovered)",
		"};",
		hook("RelayNilRecover") + "();",
	}
}

const relayRaises = 5

func (a *adapters) write(text string) int {
	line := a.line
	a.body.WriteString(text + "\n")
	a.line++
	return line
}

func (a *adapters) at(line int) register.GeneratedPosition {
	return register.GeneratedPosition{File: generatedPath(a.path), Line: line}
}

// publication registers the native publication that the next call makes. The subject goes by its
// address, so the value is the one the native method receives. A path leads to the connection from
// a receiver that is not one itself, and is nil where the receiver is a capture.
func (a *adapters) publication(known *publication, receiver, path, subject, anchor string) string {
	switch {
	case path == "" && !known.dispatched:
		return fmt.Sprintf("defer %s%s(%s(%s, %s, %q))();", hook("NativePublication"), anchor, a.helper("Operands"), receiver, subject, known.method)
	case path != "nil" && known.dispatched:
		receiver, path = capture(receiver, path, known), "nil"
	}
	return fmt.Sprintf("defer %s%s(%s, %s, %s(%s), %q)();", hook("NativePromotedPublication"), anchor, receiver, path, a.helper("Subject"), subject, known.method)
}

// value writes the wrapper of one callable value and returns its name. Its type parameters take
// the parameter and result types from the original value, so none has to be named here. A
// publisher's wrapper takes its connection too: the original method value and a capture where
// promoted is set, and else the receiver.
func (a *adapters) value(g *generator, held *value, origin register.GeneratedOrigin, promoted bool) string {
	a.values++
	name, signature := fmt.Sprintf("storeauditValue%d", a.values), held.signature
	bound := held.publication != nil && !held.publication.expression
	var generic, taken, declared, passed, returned []string
	for i, parameter := range slices.Collect(signature.Params().Variables()) {
		argument, t := fmt.Sprintf("storeauditArgument%d", i), fmt.Sprintf("A%d", i)
		if bound {
			t = a.native(parameter.Type())
		}
		generic = append(generic, t)
		if signature.Variadic() && i == signature.Params().Len()-1 {
			t, passed = "..."+t, append(passed, argument+"...")
		} else {
			passed = append(passed, argument)
		}
		taken, declared = append(taken, t), append(declared, argument+" "+t)
	}
	for i := range signature.Results().Len() {
		returned = append(returned, fmt.Sprintf("R%d", i))
	}
	results := "(" + strings.Join(returned, ", ") + ")"
	call := "target(" + strings.Join(passed, ", ") + ")"
	if bound {
		results = a.results(held.fn)
		shape := fmt.Sprintf("func(%s) %s", strings.Join(taken, ", "), results)
		receiver, path := "receiver", ""
		if promoted {
			receiver, path = "endpoint", "nil"
			a.write(fmt.Sprintf("func %s(creation %s, target %s, endpoint any) %s {", name, a.token(), shape, shape))
		} else {
			a.write(fmt.Sprintf("func %s(creation %s, receiver %s) %s {", name, a.token(), a.receiver(held.fn), shape))
			a.write("target := receiver." + held.fn.Name())
			if held.publication.dispatched {
				a.write("endpoint := " + capture("receiver", "", held.publication))
				receiver, path = "endpoint", "nil"
			}
		}
		a.write(fmt.Sprintf("return func(%s) %s {", strings.Join(declared, ", "), results))
		a.apply(g, held, origin, "creation", receiver, path, call)
		a.write("}")
		a.write("}")
		return name
	}
	constraint := fmt.Sprintf("F ~func(%s) %s", strings.Join(taken, ", "), results)
	if names := append(generic, returned...); len(names) > 0 {
		constraint += ", " + strings.Join(names, ", ") + " any"
	}
	a.write(fmt.Sprintf("func %s[%s](creation %s, target F) F {", name, constraint, a.token()))
	a.write("if target == nil {")
	a.write("return nil")
	a.write("}")
	a.write(fmt.Sprintf("return F(func(%s) %s {", strings.Join(declared, ", "), results))
	path := ""
	if held.publication != nil {
		path = held.publication.path
	}
	a.apply(g, held, origin, "creation", "storeauditArgument0", path, call)
	a.write("})")
	a.write("}")
	return name
}

func (a *adapters) qualify(pkg *types.Package) string {
	if pkg == a.pkg.types {
		return ""
	}
	if a.imports[pkg.Path()] == "" {
		a.imports[pkg.Path()] = fmt.Sprintf("storeauditImport%d", len(a.imports))
	}
	return a.imports[pkg.Path()]
}

// spell writes a type of the package's own declarations as its sources can.
func (a *adapters) spell(t types.Type) string {
	return types.TypeString(t, func(pkg *types.Package) string {
		if pkg == a.pkg.types {
			return ""
		}
		if a.imports[pkg.Path()] == "" {
			a.imports[pkg.Path()] = fmt.Sprintf("storeauditImport%d", len(a.imports))
		}
		return a.imports[pkg.Path()]
	})
}

// beside starts a declaration next to a generic function or method, with its receiver, its type
// parameters and its signature after leading, and returns the declaration's name and the call that
// passes everything on. Every type keeps the name that only this package may be able to give it. A
// generic method satisfies no interface, and the compiler leaves it out of the methods it records
// for a type, so one more changes nothing that the program can observe.
func (a *adapters) beside(g *generator, fn *types.Func, kind, leading string) (name, call string) {
	signature := fn.Signature()
	var parameters, arguments, declared, passed, returned []string
	if leading != "" {
		declared = append(declared, leading)
	}
	for i, parameter := range slices.Collect(signature.TypeParams().TypeParams()) {
		name := parameter.Obj().Name()
		if name == "_" {
			name = fmt.Sprintf("storeauditType%d", i)
		}
		parameters, arguments = append(parameters, name+" "+a.spell(parameter.Constraint())), append(arguments, name)
	}
	for i, parameter := range slices.Collect(signature.Params().Variables()) {
		argument := fmt.Sprintf("storeauditArgument%d", i)
		if signature.Variadic() && i == signature.Params().Len()-1 {
			declared = append(declared, argument+" ..."+a.spell(parameter.Type().(*types.Slice).Elem()))
			passed = append(passed, argument+"...")
			continue
		}
		declared, passed = append(declared, argument+" "+a.spell(parameter.Type())), append(passed, argument)
	}
	for result := range signature.Results().Variables() {
		returned = append(returned, a.spell(result.Type()))
	}
	receiver, called := "", fn.Name()
	if holder := signature.Recv(); holder != nil {
		receiver, called = "(storeauditReceiver "+a.spell(holder.Type())+") ", "storeauditReceiver."+called
	}
	name = g.export(kind)
	a.write(fmt.Sprintf("func %s%s[%s](%s) (%s) {", receiver, name, strings.Join(parameters, ", "), strings.Join(declared, ", "), strings.Join(returned, ", ")))
	return name, called + "[" + strings.Join(arguments, ", ") + "](" + strings.Join(passed, ", ") + ")"
}

// generic writes the wrapper of a generic value beside its function. It passes no creation: the
// index never names a generic value as a helper's request, because the store of one is unknown
// until its call.
func (a *adapters) generic(g *generator, held *value, origin register.GeneratedOrigin) string {
	name, call := a.beside(g, held.fn, "Value", "")
	a.apply(g, held, origin, a.token()+"{}", "", "", call)
	a.write("}")
	return name
}

// launcher writes a function beside app's generic target that a goroutine starts in its place.
func (a *adapters) launcher(g *generator, own *callable, app *application, row register.GeneratedApplication) string {
	name, call := a.beside(g, app.target, "Launch", "storeauditLaunched "+a.token())
	entered := fmt.Sprintf("defer storeauditLaunched.Adopt()(); defer %s(%q, %s{})()", hook("Invoke"), originID(app.source), a.token())
	enters, made, _ := a.perform(nil, entered, call, app.target.Signature().Results().Len() > 0)
	a.write("}")
	entry := g.stand(own.pkg, a.at(enters), g.stood(app), row.Signature)
	g.apply(own.pkg, g.inward(app, entry, a.at(made)), app.target)
	return name
}

// parameter names a function that gives its argument the type of one parameter of the function
// before it, as the call that the argument stood in did.
func (a *adapters) parameter(signature *types.Signature, index int) string {
	count := signature.Params().Len()
	index = min(index, count-1)
	name := fmt.Sprintf("storeauditParameter%dOf%dTo%d", index, count, signature.Results().Len())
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
	a.write(fmt.Sprintf("func %s[%s any](_ func(%s) (%s), argument A%d) A%d { return argument }", name,
		strings.Join(append(generic, returned...), ", "), strings.Join(taken, ", "), strings.Join(returned, ", "), index, index))
	return name
}

// expression writes a function that applies a promoted method expression in app's place and
// registers the publication. The original loads the connection when the method runs, so this one
// does too, for a deferred call as well.
func (a *adapters) expression(g *generator, own *callable, app *application, relay bool) string {
	a.values++
	name, known, results := fmt.Sprintf("storeauditPublication%d", a.values), app.publication, a.results(app.target)
	taken, declared, passed := []string{"T"}, []string{"storeauditReceiver T"}, []string{"storeauditReceiver"}
	for i, parameter := range a.parameters(app.target) {
		argument := fmt.Sprintf("storeauditArgument%d", i)
		taken, declared, passed = append(taken, parameter), append(declared, argument+" "+parameter), append(passed, argument)
	}
	shape := fmt.Sprintf("func(%s) %s", strings.Join(taken, ", "), results)
	call := "target(" + strings.Join(passed, ", ") + ")"
	a.write(fmt.Sprintf("func %s[T any](creation %s, target %s) %s {", name, a.token(), shape, shape))
	a.write(fmt.Sprintf("return func(%s) %s {", strings.Join(declared, ", "), results))
	var relayed []string
	if relay {
		relayed = a.relay(originID(app.source), "creation", call, "")
	}
	entered := a.publication(known, "storeauditReceiver", known.path, fmt.Sprintf("&storeauditArgument%d", known.subject), "")
	enters, made, raised := a.perform(relayed, entered, call, true)
	a.write("}")
	a.write("}")
	row := g.inward(app, g.stand(own.pkg, a.at(enters), g.stood(app), signatureText(app.signature)), a.at(made))
	g.apply(own.pkg, row, app.target)
	g.park(own, app, row.Position)
	if relay {
		row.Position = a.at(raised)
		g.apply(own.pkg, row, app.target)
	}
	return name
}

// perform writes the statements of a wrapper that call its target, and returns the lines of the
// records, of the call and of the panic that a relay raises again.
func (a *adapters) perform(relay []string, entered, call string, returns bool) (enters, made, raised int) {
	raised = a.line + relayRaises
	for _, line := range relay {
		a.write(line)
	}
	enters = a.write(entered)
	if returns {
		call = "return " + call
	}
	return enters, a.write(call), raised
}

// apply writes the statements of a value's wrapper that call its target, and their map rows.
func (a *adapters) apply(g *generator, held *value, origin register.GeneratedOrigin, creation, receiver, path, call string) {
	var relay []string
	if origin.Relay {
		relay = a.relay(originID(held.source), creation, call, "")
	}
	entered := fmt.Sprintf("defer %s(%q, %s)()", hook("Invoke"), originID(held.source), creation)
	if known := held.publication; known != nil {
		subject := known.subject
		if known.expression {
			subject++
		}
		entered += "; " + a.publication(known, receiver, path, fmt.Sprintf("&storeauditArgument%d", subject), "")
	}
	enters, made, raised := a.perform(relay, entered, call, held.signature.Results().Len() > 0)
	in := held.in.pkg
	row := register.GeneratedApplication{Source: held.source, Position: a.at(made), Target: origin.Target, Signature: origin.Signature,
		Entry: g.stand(in, a.at(enters), origin.Target, origin.Signature), Kind: register.ApplicationDirect}
	if abstract(held.fn) {
		row.Kind = register.ApplicationInterface
	}
	g.apply(in, row, held.fn)
	if origin.Relay {
		row.Position = a.at(raised)
		g.apply(in, row, held.fn)
	}
}

var helperSources = map[string]string{
	"TypeOf": `func storeauditTypeOf(witness any) storeauditTypes.Type {
	return storeauditTypes.TypeOf(witness).Elem()
}

func storeauditPointerTo(receiver storeauditTypes.Type) storeauditTypes.Type {
	return storeauditTypes.PointerTo(receiver)
}
`,
	"Reserve": `type storeauditReservation struct {
	origin   string
	creation storeauditToken
	end      func()
}

func storeauditReserve(origin string, creation storeauditToken) *storeauditReservation {
	return &storeauditReservation{origin: origin, creation: creation}
}

func (reservation *storeauditReservation) begin() {
	reservation.end = storeauditRecorder.Invoke(reservation.origin, reservation.creation)
}

func (reservation *storeauditReservation) finish() {
	if reservation.end != nil {
		reservation.end()
	}
}
`,
	"Operands": `func storeauditOperands(receiver, operand any, method string) (*storeauditConn, string, string) {
	connection, _ := receiver.(*storeauditConn)
	return connection, storeauditSubject(operand), method
}
`,
	"Subject": `func storeauditSubject(operand any) string {
	switch operand := operand.(type) {
	case *string:
		return *operand
	case **storeauditMsg:
		if *operand != nil {
			return (*operand).Subject
		}
	}
	return ""
}
`,
	"Hold": `func storeauditHold[T any](holder *any, receiver T) T {
	*holder = receiver
	return receiver
}
`,
	"Check": `func storeauditCheck(receiver any) {
	if receiver == nil {
		var missing *int
		_ = *missing
	}
}
`,
	"LaunchNil": `func storeauditLaunchNil() {
	var function func()
	go function()
}
`,
}

var aliasSources = map[string]string{
	"Token":    "storeauditRecorder.Token",
	"Context":  "storeauditContexts.Context",
	"Duration": "storeauditTimes.Duration",
	"Msg":      "storeauditRecorder.Message",
	"Conn":     "storeauditRecorder.Connection",
}

// render writes the file for a pre-link identity. The wrappers' lines start at 1 under the file's
// generated name; the code before them keeps the file's own name, so the two never share a line.
func (a *adapters) render(recorder, prelink string) []byte {
	var out strings.Builder
	out.WriteString("// Code generated by the store audit's instrumenter. DO NOT EDIT.\n\n")
	fmt.Fprintf(&out, "package %s\n\nimport (\n", a.pkg.types.Name())
	if a.helpers["TypeOf"] {
		out.WriteString("\tstoreauditTypes \"reflect\"\n")
	}
	if a.aliases["Context"] {
		out.WriteString("\tstoreauditContexts \"context\"\n")
	}
	if a.aliases["Duration"] {
		out.WriteString("\tstoreauditTimes \"time\"\n")
	}
	for _, path := range slices.Sorted(maps.Keys(a.imports)) {
		fmt.Fprintf(&out, "\t%s %q\n", a.imports[path], path)
	}
	fmt.Fprintf(&out, "\n\t%s %q\n)\n\n", recorderName, recorder)
	for _, name := range slices.Sorted(maps.Keys(a.aliases)) {
		fmt.Fprintf(&out, "type storeaudit%s = %s\n\n", name, aliasSources[name])
	}
	fmt.Fprintf(&out, "var _ = storeauditRecorder.RegisterSourceMap(storeauditRecorder.Binding{Prelink: %q}, []storeauditRecorder.RequestCaller{", prelink)
	for _, caller := range a.callers {
		fmt.Fprintf(&out, "\n\t{File: %q, Line: %d, Method: %q},", caller.position.File, caller.position.Line, caller.method)
	}
	if len(a.callers) > 0 {
		out.WriteString("\n")
	}
	out.WriteString("})\n\n")
	for _, name := range slices.Sorted(maps.Keys(a.helpers)) {
		out.WriteString(helperSources[name] + "\n")
	}
	if len(a.promotions) > 0 {
		out.WriteString("func storeauditRegisterPromotions() bool {\n")
		for _, statement := range a.promotions {
			out.WriteString("\t" + statement + "\n")
		}
		out.WriteString("\treturn true\n}\n\nvar _ = storeauditRegisterPromotions()\n\n")
	}
	if a.body.Len() > 0 {
		fmt.Fprintf(&out, "//line %s:1\n%s", generatedPath(a.path), a.body.String())
	}
	return []byte(out.String())
}
