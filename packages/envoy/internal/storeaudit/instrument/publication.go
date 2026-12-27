package instrument

import (
	"fmt"
	"go/ast"
	"slices"
	"strings"

	register "github.com/sjawhar/envoy/internal/storesites"
)

// park registers the position of a request call that a raw observation can precede, where the
// recorder proves a goroutine parked in the native wait.
func (g *generator) park(own *callable, app *application, position register.GeneratedPosition) {
	if own.owner().raw && app.publication.method == "RequestWithContext" {
		held := g.adapters[own.pkg]
		held.callers = append(held.callers, requestCaller{position, app.publication.method})
	}
}

// quiet says generated code can repeat the text of app's operands: none holds another mapped
// expression, whose recorded frame would move, and none takes its type from the parameter.
func (g *generator) quiet(own *callable, app *application) bool {
	inside := func(node ast.Node) bool { return app.call.Pos() <= node.Pos() && node.End() <= app.call.End() }
	for _, other := range own.calls {
		if other != app && other.mapped && other.call != nil && inside(other.call) {
			return false
		}
	}
	for _, held := range own.values {
		if held.boundary() && inside(held.expr) {
			return false
		}
	}
	for _, nested := range own.nested {
		if nested.literal != nil && inside(nested.literal) {
			return false
		}
	}
	return !slices.ContainsFunc(app.call.Args, func(argument ast.Expr) bool { return contextual(own.pkg.info, argument) })
}

// publish makes a direct native publication from a literal in the call's place, which records the
// operands that the native method receives.
func (g *generator) publish(own *callable, app *application) {
	file, held := own.file, g.adapters[own.pkg]
	operands := g.bind(own, app)
	outer, anchor := file.anchor()
	recorded, registered := file.anchor()
	made, inner := file.anchor()
	row := g.site(own, app, outer)
	g.apply(own.pkg, row, app.target)
	entry := g.stand(own.pkg, at(file, recorded), g.stood(app), row.Signature)
	g.apply(own.pkg, g.inward(app, entry, at(file, made)), app.target)
	g.park(own, app, at(file, made))
	file.open(app.call, app.call.End(), fmt.Sprintf("func() %s { %s%s return %s }%s()", held.results(app.target), operands.assignments(file),
		held.publication(app.publication, operands.receiver, operands.path, operands.subject, registered), operands.call(inner), anchor))
}

// publishApart passes the operands of a native publication to a literal, for a call that is
// deferred or whose operands have to stay in own's frame. The connection goes last where only a
// capture can identify it: the original loads it after the arguments too.
func (g *generator) publishApart(own *callable, app *application, relay bool) {
	file, held, call, info := own.file, g.adapters[own.pkg], app.call, own.pkg.info
	known := app.publication
	if known.expression && known.path != "" {
		g.publishExpression(own, app, relay)
		return
	}
	selector, named := ast.Unparen(call.Fun).(*ast.SelectorExpr), true
	prefix, suffix := "", ""
	if !known.expression {
		prefix, suffix, named = receiver(own.pkg.types, info.Selections[selector])
	}
	parameters, results := held.parameters(app.target), held.results(app.target)
	var arguments, declared []string
	for i, parameter := range parameters {
		name := fmt.Sprintf("storeauditArgument%d", i)
		arguments, declared = append(arguments, name), append(declared, name+" "+parameter)
	}
	operands := &bound{arguments: arguments, receiver: "storeauditReceiver", callee: "storeauditReceiver." + app.target.Name(), subject: "&" + arguments[known.subject]}
	from, taken := operands.receiver+" "+held.receiver(app.target), strings.Join(declared, ", ")
	if !named {
		operands.receiver, operands.path, operands.callee = "storeauditEndpoint", "nil", "storeauditFunction"
		from = "storeauditFunction func(" + strings.Join(parameters, ", ") + ") " + results
	}

	recorded, registered := file.anchor()
	made, inner := file.anchor()
	entry := g.stand(own.pkg, at(file, recorded), g.stood(app), signatureText(app.signature))
	inward := g.inward(app, entry, at(file, made))
	g.apply(own.pkg, inward, app.target)
	g.park(own, app, at(file, made))
	body := " { "
	if relay {
		again, raised := file.anchor()
		row := inward
		row.Position = at(file, again)
		g.apply(own.pkg, row, app.target)
		body += strings.Join(held.relay(originID(app.source), "storeauditReserved.creation", operands.call(""), raised), " ") + " "
	}
	body += held.publication(known, operands.receiver, operands.path, operands.subject, registered) + " return " + operands.call(inner) + " }"
	applied := g.applied(own, app)

	multiple := several(info, call) != nil
	switch {
	case known.expression:
		file.open(call, call.Lparen+1, "func("+from+", "+taken+") "+results+body+applied+"(")
	case !named:
		g.publishPromoted(own, app, from, taken, results+body, applied)
	case !multiple:
		file.open(call, selector.X.Pos(), "func("+from+", "+taken+") "+results+body+applied+"("+prefix)
		file.replace(selector.X.End(), call.Lparen+1, suffix+", ")
	case applies(selector.X):
		file.open(call, selector.X.Pos(), "func("+from+") func("+taken+") "+results+" { return func("+taken+") "+results+body+" }("+prefix)
		file.replace(selector.X.End(), call.Lparen+1, suffix+")"+applied+"(")
	default:
		file.open(call, call.Lparen+1, "func("+taken+") func("+from+") "+results+" { return func("+from+") "+results+body+" }(")
		file.after(call, applied+"("+prefix+file.text(selector.X.Pos(), selector.X.End())+suffix+")")
	}
}

// applied is the position of a publication's own call, which a deferred one has at its reservation.
func (g *generator) applied(own *callable, app *application) string {
	if app.statement != nil {
		return ""
	}
	line, anchor := own.file.anchor()
	g.apply(own.pkg, g.site(own, app, line), app.target)
	return anchor
}

// publishPromoted passes a literal the original method value and, last, the connection that it
// selects. rest is the literal's results and body.
func (g *generator) publishPromoted(own *callable, app *application, from, taken, rest, applied string) {
	file, call := own.file, app.call
	results := g.adapters[own.pkg].results(app.target)
	selector := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	const to = "storeauditEndpoint any"
	captured, opening, closing := g.holder(own, selector.X, app.publication, results)
	switch {
	case several(own.pkg.info, call) == nil:
		file.before(call, opening+"func("+from+", "+taken+", "+to+") "+rest+applied+"(")
		file.replace(call.Lparen, call.Lparen+1, ", ")
		file.replace(call.Args[len(call.Args)-1].End(), call.Rparen+1, ", "+captured+")"+closing)
	case applies(selector.X):
		file.before(call, opening+"func("+from+", "+to+") func("+taken+") "+results+" { return func("+taken+") "+rest+" }(")
		file.replace(call.Lparen, call.Lparen+1, ", "+captured+")"+applied+"(")
		file.after(call, closing)
	default:
		file.open(call, call.Lparen+1, "func("+taken+") func("+from+", "+to+") "+results+" { return func("+from+", "+to+") "+rest+" }(")
		file.after(call, applied+"("+file.text(call.Fun.Pos(), call.Fun.End())+", "+captured+")")
	}
}

func (g *generator) holder(own *callable, operand ast.Expr, known *publication, result string) (captured, opening, closing string) {
	file, addressed := own.file, address(own.pkg.info, operand)
	if !applies(operand) {
		return capture(addressed+file.text(operand.Pos(), operand.End()), known.path, known), "", ""
	}
	g.held++
	name := fmt.Sprintf("storeauditHolder%d", g.held)
	declared := "var " + name + " any; "
	if body := own.owner().body; body != nil {
		file.within(body, " "+declared)
	} else {
		opening, closing = "func() "+result+" { "+declared+"return ", " }()"
	}
	file.before(operand, g.adapters[own.pkg].helper("Hold")+"(&"+name+", "+addressed)
	file.after(operand, ")")
	return capture(name, known.path, known), opening, closing
}

// publishExpression applies a promoted method expression through a function that takes the
// receiver's type from it, which own's package may be unable to name.
func (g *generator) publishExpression(own *callable, app *application, relay bool) {
	file, held, call := own.file, g.adapters[own.pkg], app.call
	creation := held.token() + "{}"
	if relay {
		creation = "storeauditReserved.creation"
	}
	file.before(call.Fun, held.expression(g, own, app, relay)+"("+creation+", ")
	file.after(call.Fun, ")")
	if applied := g.applied(own, app); applied != "" {
		file.replace(call.Lparen, call.Lparen+1, applied+"(")
	}
}
