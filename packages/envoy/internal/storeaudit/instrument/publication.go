package instrument

import (
	"fmt"
	"go/ast"
	"strings"
)

func (g *generator) publish(own *callable, app *application) {
	file, held, call, info := own.file, g.adapters[own.pkg], app.call, own.pkg.info
	known := app.publication
	if known.expression && known.path != "" {
		g.publishExpression(own, app)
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
		arguments, declared = append(arguments, argument(i)), append(declared, argument(i)+" "+parameter)
	}
	operands := &bound{arguments: arguments, receiver: fresh + "Receiver", callee: fresh + "Receiver." + app.target.Name(), subject: "&" + arguments[known.subject]}
	from, taken := operands.receiver+" "+held.receiver(app.target), strings.Join(declared, ", ")
	if !named {
		operands.receiver, operands.path, operands.callee = fresh+"Endpoint", captured, fresh+"Function"
		from = operands.callee + " func(" + strings.Join(parameters, ", ") + ") " + results
	}

	recorded, registered := file.anchor()
	made, inner := file.anchor()
	entry := g.stand(own.pkg, at(file, recorded), g.stood(app), signatureText(app.signature))
	g.apply(own.pkg, g.inward(app, entry, at(file, made)), app.target)
	body := " { defer " + held.publication(known, operands.receiver, operands.path, operands.subject, registered) + "(); return " + operands.call(inner) + " }"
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

func (g *generator) applied(own *callable, app *application) string {
	line, anchor := own.file.anchor()
	g.apply(own.pkg, g.site(own, app, line), app.target)
	return anchor
}

func (g *generator) publishPromoted(own *callable, app *application, from, taken, rest, applied string) {
	file, call := own.file, app.call
	results := g.adapters[own.pkg].results(app.target)
	selector := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	const to = fresh + "Endpoint interface{}"
	endpoint, opening, closing := g.holder(own, selector.X, app.publication, results)
	switch {
	case several(own.pkg.info, call) == nil:
		file.before(call, opening+"func("+from+", "+taken+", "+to+") "+rest+applied+"(")
		file.replace(call.Lparen, call.Lparen+1, ", ")
		file.replace(call.Args[len(call.Args)-1].End(), call.Rparen+1, ", "+endpoint+")"+closing)
	case applies(selector.X):
		file.before(call, opening+"func("+from+", "+to+") func("+taken+") "+results+" { return func("+taken+") "+rest+" }(")
		file.replace(call.Lparen, call.Lparen+1, ", "+endpoint+")"+applied+"(")
		file.after(call, closing)
	default:
		file.open(call, call.Lparen+1, "func("+taken+") func("+from+", "+to+") "+results+" { return func("+from+", "+to+") "+rest+" }(")
		file.after(call, applied+"("+file.text(call.Fun.Pos(), call.Fun.End())+", "+endpoint+")")
	}
}

func (g *generator) holder(own *callable, operand ast.Expr, known *publication, result string) (endpoint, opening, closing string) {
	file, held, addressed := own.file, g.adapters[own.pkg], address(own.pkg.info, operand)
	if !applies(operand) {
		return held.capture(addressed+file.text(operand.Pos(), operand.End()), known.path, known), "", ""
	}
	g.held++
	name := fmt.Sprintf("%sHolder%d", fresh, g.held)
	declared := "var " + name + " interface{}; "
	if body := own.owner().body; body != nil {
		file.within(body, " "+declared)
	} else {
		opening, closing = "func() "+result+" { "+declared+"return ", " }()"
	}
	file.before(operand, held.support("Hold")+"(&"+name+", "+addressed)
	file.after(operand, ")")
	return held.capture(name, known.path, known), opening, closing
}

func (g *generator) publishExpression(own *callable, app *application) {
	file, call := own.file, app.call
	file.before(call.Fun, g.adapters[own.pkg].expression(g, own, app)+"(")
	file.after(call.Fun, ")")
	file.replace(call.Lparen, call.Lparen+1, g.applied(own, app)+"(")
}
