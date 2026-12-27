package instrument

import (
	"fmt"
	"strings"

	register "github.com/sjawhar/envoy/internal/storesites"
)

// launch evaluates a go statement's operands in the parent, as the language does, and hands the
// parent's callers to the goroutine. Each operand keeps its place in the source, so the calls in it
// stay in own's frame.
func (g *generator) launch(own *callable, app *application) {
	file, held, call, info := own.file, g.adapters[own.pkg], app.call, own.pkg.info
	if infers(info, call.Fun) && several(info, call) == nil {
		for _, argument := range call.Args {
			if contextual(info, argument) {
				g.launchBeside(own, app)
				return
			}
		}
	}
	operands := g.bind(own, app)
	parent, spawned := file.anchor()
	entered, invoked := file.anchor()
	made, inner := file.anchor()
	row := g.launched(own, app, parent)
	launcher := g.stand(own.pkg, at(file, entered), g.stood(app), row.Signature)
	g.apply(own.pkg, g.inward(app, launcher, at(file, made)), app.target)

	var started strings.Builder
	started.WriteString(operands.late)
	switch {
	case operands.receiver == "storeauditReceiver" && abstract(app.target):
		fmt.Fprintf(&started, "%s(storeauditReceiver); ", held.helper("Check"))
	case app.target == nil && app.literal == nil:
		fmt.Fprintf(&started, "if storeauditFunction == nil { %s() }; ", held.helper("LaunchNil"))
	}
	fmt.Fprintf(&started, "storeauditLaunched := %s%s(); go func() { defer storeauditLaunched.Adopt()(); defer %s%s(%q, %s{})(); ",
		hook("Spawn"), spawned, hook("Invoke"), invoked, originID(app.source), held.token())
	if app.publication != nil {
		started.WriteString(held.publication(app.publication, operands.receiver, operands.path, operands.subject, file.directive(entered, 1)) + " ")
		g.park(own, app, at(file, made))
	}
	started.WriteString(operands.call(inner) + " }() }")

	names, leading := operands.names, len(operands.names)-len(call.Args)
	if operands.results != "" {
		names, leading = operands.arguments, 0
	}
	assignment := assign(names)
	for _, value := range operands.values[:leading] {
		assignment += value + ", "
	}
	start := call.Lparen + 1
	switch operand := operands.operand; {
	case operand == nil:
		moved := false
		for _, name := range names {
			moved = moved || name != "_"
		}
		if !moved {
			file.open(app.statement, app.statement.End(), "{ "+started.String())
			return
		}
		file.open(app.statement, start, "{ "+assignment)
	case len(call.Args) == 0:
		file.open(app.statement, operand.Pos(), "{ "+operands.name+" := "+operands.prefix)
		file.replace(operand.End(), call.Rparen+1, operands.suffix+"; "+started.String())
		return
	case operands.first:
		file.open(app.statement, operand.Pos(), "{ "+operands.name+" := "+operands.prefix)
		file.replace(operand.End(), start, operands.suffix+"; "+assignment)
	default:
		file.open(app.statement, operand.Pos(), "{ "+operands.name+", "+assignment+operands.prefix)
		file.replace(operand.End(), start, operands.suffix+", ")
	}
	if operands.results == "" {
		for i, argument := range call.Args {
			switch text := operands.values[leading+i]; {
			case text != file.text(argument.Pos(), argument.End()):
				file.replace(argument.Pos(), argument.End(), text)
			case contextual(info, argument):
				file.before(argument, held.parameter(app.signature, i)+"("+operands.typed+", ")
				file.after(argument, ")")
			}
		}
	}
	file.replace(call.Args[len(call.Args)-1].End(), call.Rparen+1, "; "+started.String())
}

// launched records the go statement as the application at line, and as the origin of the call that
// its goroutine makes.
func (g *generator) launched(own *callable, app *application, line int) register.GeneratedApplication {
	row := g.site(own, app, line)
	g.apply(own.pkg, row, app.target)
	g.origin(own.pkg, register.GeneratedOrigin{Source: app.source, Entry: row.Entry, Target: row.Target,
		Signature: row.Signature, Kind: register.ApplicationGo, Reason: reasonLaunched})
	return row
}

// launchBeside launches a generic function through a launcher that its own package declares with
// its type parameters. The callee and its arguments infer their types from each other there, so no
// variable can hold one of them first.
func (g *generator) launchBeside(own *callable, app *application) {
	file, name := own.file, calledName(app.call.Fun)
	declaring := g.adapters[g.census.program.byPath[app.target.Pkg().Path()]]
	line, anchor := file.anchor()
	row := g.launched(own, app, line)
	file.replace(name.Pos(), name.End(), declaring.launcher(g, own, app, row))
	file.replace(app.call.Lparen, app.call.Lparen+1, "("+hook("Spawn")+anchor+"(), ")
}
