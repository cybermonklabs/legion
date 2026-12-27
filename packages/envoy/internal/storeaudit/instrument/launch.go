package instrument

import (
	"fmt"
	"go/ast"
	"go/types"
	"slices"
	"strings"

	register "github.com/sjawhar/envoy/internal/storesites"
)

func (g *generator) launch(own *callable, app *application) {
	file, held := own.file, g.adapters[own.pkg]
	if g.inferredTogether(own, app.call) {
		g.launchBeside(own, app)
		return
	}
	operands := g.bind(own, app)
	parent, spawned := file.anchor()
	entered, invoked := file.anchor()
	made, inner := file.anchor()
	row := g.launched(own, app, parent)
	launcher := g.stand(own.pkg, at(file, entered), g.stood(app), row.Signature)
	g.apply(own.pkg, g.inward(app, launcher, at(file, made)), app.target)

	var started strings.Builder
	switch {
	case operands.receiver == fresh+"Receiver" && abstract(app.target):
		fmt.Fprintf(&started, "%s(%sReceiver); ", held.support("Check"), fresh)
	case app.target == nil && app.literal == nil:
		fmt.Fprintf(&started, "%s(%sFunction); ", held.support("Launchable"), fresh)
	}
	fmt.Fprintf(&started, "%[1]sLaunched := %[2]s%[3]s(); go func() { defer %[1]sLaunched.Adopt()(); defer %[4]s%[5]s(%[6]q, %[1]sLaunched)(); ",
		fresh, held.hook("Spawn"), spawned, held.hook("Invoke"), invoked, originID(app.source))
	if app.publication != nil {
		started.WriteString("defer " + held.publication(app.publication, operands.receiver, operands.path, operands.subject, file.directive(entered, 1)) + "(); ")
	}
	started.WriteString(operands.call(inner) + " }()")
	g.spill(own, app, operands, started.String())
}

func (g *generator) spill(own *callable, app *application, operands *bound, rest string) {
	file, held, call, info := own.file, g.adapters[own.pkg], app.call, own.pkg.info
	rest = operands.late + rest + " }"
	names, leading := operands.names, len(operands.names)-len(call.Args)
	if operands.results {
		names, leading = operands.arguments, 0
	}
	assignment := strings.Join(names, ", ") + " := "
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
			file.open(app.statement, app.statement.End(), "{ "+rest)
			return
		}
		file.open(app.statement, start, "{ "+assignment)
	case len(call.Args) == 0:
		file.open(app.statement, operand.Pos(), "{ "+operands.name+" := "+operands.prefix)
		file.replace(operand.End(), call.Rparen+1, operands.suffix+"; "+rest)
		return
	case operands.first:
		file.open(app.statement, operand.Pos(), "{ "+operands.name+" := "+operands.prefix)
		file.replace(operand.End(), start, operands.suffix+"; "+assignment)
	default:
		file.open(app.statement, operand.Pos(), "{ "+operands.name+", "+assignment+operands.prefix)
		file.replace(operand.End(), start, operands.suffix+", ")
	}
	if !operands.results {
		for i, passed := range call.Args {
			switch text := operands.values[leading+i]; {
			case text != file.text(passed.Pos(), passed.End()):
				file.replace(passed.Pos(), passed.End(), text)
			case contextual(info, passed):
				file.before(passed, held.parameter(app.signature, i)+"("+operands.typed+", ")
				file.after(passed, ")")
			}
		}
	}
	file.replace(call.Args[len(call.Args)-1].End(), call.Rparen+1, "; "+rest)
}

func (g *generator) launched(own *callable, app *application, line int) register.GeneratedApplication {
	row := g.site(own, app, line)
	g.apply(own.pkg, row, app.target)
	g.origin(own.pkg, register.GeneratedOrigin{Source: app.source, Entry: row.Entry, Target: row.Target,
		Signature: row.Signature, Kind: register.ApplicationGo, Reason: reasonLaunched})
	return row
}

func (g *generator) inferredTogether(own *callable, call *ast.CallExpr) bool {
	info := own.pkg.info
	if !infers(info, call.Fun) {
		return false
	}
	if selector, _ := callee(call.Fun).(*ast.SelectorExpr); info.Selections[selector] != nil && info.Selections[selector].Kind() == types.MethodVal {
		if _, _, named := receiver(own.pkg.types, info.Selections[selector]); !named {
			return true
		}
	}
	return several(info, call) == nil && slices.ContainsFunc(call.Args, func(passed ast.Expr) bool { return contextual(info, passed) })
}

func (g *generator) launchBeside(own *callable, app *application) {
	file, name := own.file, calledName(app.call.Fun)
	declaring := g.adapters[g.census.program.byPath[app.target.Pkg().Path()]]
	line, anchor := file.anchor()
	row := g.launched(own, app, line)
	file.replace(name.Pos(), name.End(), declaring.launcher(g, own, app, row))
	file.after(app.call, "("+g.adapters[own.pkg].hook("Spawn")+anchor+"())")
}
