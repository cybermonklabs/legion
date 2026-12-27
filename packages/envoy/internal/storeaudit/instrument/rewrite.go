package instrument

import (
	"fmt"
	"go/ast"
	"go/scanner"
	"go/token"
	"go/types"
	"strings"

	register "github.com/sjawhar/envoy/internal/storesites"
)

type inPackage[T any] struct {
	pkg string
	row T
}

type generator struct {
	census       *census
	adapters     map[*sourcePackage]*adapters
	relays       *adapters
	entered      map[*callable]bool
	entries      []inPackage[register.GeneratedEntry]
	applications []inPackage[register.GeneratedApplication]
	origins      []inPackage[register.GeneratedOrigin]
	dispatched   map[string]bool
	exported     int
	held         int
}

func newGenerator(c *census) *generator {
	g := &generator{census: c, adapters: map[*sourcePackage]*adapters{}, relays: newRelays(), entered: map[*callable]bool{}, dispatched: map[string]bool{}}
	for _, pkg := range c.program.packages {
		if pkg.path != c.recorder() {
			g.adapters[pkg] = newAdapters(pkg)
		}
	}
	return g
}

func (g *generator) export(kind string) string {
	g.exported++
	return fmt.Sprintf("%s%s%d", freshExported, kind, g.exported)
}

func place(origin register.Origin) string {
	return fmt.Sprintf("%s:%d:%d", origin.Path, origin.Line, origin.Column)
}

func (g *generator) entry(own *callable) string {
	own = own.owner()
	g.entered[own] = true
	return "entry:" + place(own.source.Origin)
}

func (g *generator) target(app *application) register.Source {
	switch {
	case app.literal != nil:
		return app.literal.source
	case app.target != nil:
		return g.census.definition(app.target)
	}
	return register.Source{}
}

func dispatch(app *application) register.ApplicationKind {
	switch {
	case app.literal != nil:
		return register.ApplicationDirect
	case app.target == nil:
		return register.ApplicationValue
	case abstract(app.target):
		return register.ApplicationInterface
	}
	return register.ApplicationDirect
}

func (g *generator) apply(pkg *sourcePackage, row register.GeneratedApplication, target *types.Func) {
	row.ID = fmt.Sprintf("application:%s:%d", strings.TrimPrefix(row.Position.File, PositionRoot), row.Position.Line)
	if target != nil && abstract(target) {
		g.dispatched[row.ID] = true
	}
	g.applications = append(g.applications, inPackage[register.GeneratedApplication]{pkg.path, row})
}

func originID(source register.Source) string { return "origin:" + place(source.Origin) }

func (g *generator) origin(pkg *sourcePackage, row register.GeneratedOrigin) {
	row.ID = originID(row.Source)
	g.origins = append(g.origins, inPackage[register.GeneratedOrigin]{pkg.path, row})
}

func (g *generator) stand(pkg *sourcePackage, position register.GeneratedPosition, source register.Source, signature string) string {
	id := fmt.Sprintf("adapter-entry:%s:%d", strings.TrimPrefix(position.File, PositionRoot), position.Line)
	g.entries = append(g.entries, inPackage[register.GeneratedEntry]{pkg.path, register.GeneratedEntry{ID: id, Source: source, Position: position, Signature: signature}})
	return id
}

func (g *generator) stood(app *application) register.Source {
	if target := g.target(app); target != (register.Source{}) {
		return target
	}
	return app.source
}

func at(file *sourceFile, line int) register.GeneratedPosition {
	return register.GeneratedPosition{File: generatedPath(file.path), Line: line}
}

func (g *generator) site(own *callable, app *application, line int) register.GeneratedApplication {
	return register.GeneratedApplication{Source: app.source, Entry: g.entry(own), Position: at(own.file, line), Target: g.target(app),
		Signature: signatureText(app.signature), Kind: app.kind}
}

func (g *generator) inward(app *application, entry string, position register.GeneratedPosition) register.GeneratedApplication {
	return register.GeneratedApplication{Source: app.source, Entry: entry, Position: position, Target: g.target(app),
		Signature: signatureText(app.signature), Kind: dispatch(app)}
}

func (g *generator) refuse(own *callable, pos token.Pos, form string) error {
	return fmt.Errorf("instrument: %s has no lowering at %s in %s", form, g.census.program.position(pos), own.source.Function)
}

func (g *generator) rewrite(own *callable) error {
	g.activate(own)
	for _, app := range own.calls {
		if app.mapped {
			g.call(own, app)
		}
	}
	for _, held := range own.values {
		if !held.boundary() {
			continue
		}
		if err := g.wrap(own, held); err != nil {
			return err
		}
	}
	return nil
}

func (g *generator) activate(own *callable) {
	if own.body == nil || !own.enters && !own.creates {
		return
	}
	file, held := own.file, g.adapters[own.pkg]
	line, anchor := file.anchor()
	own.line = line
	prologue := ""
	if own.creates {
		created, creation := file.anchor()
		row := register.GeneratedOrigin{Source: own.source, Entry: g.entry(own.outer), Target: own.source,
			Signature: signatureText(own.signature), Kind: register.ApplicationCallback, Reason: reasonLiteral}
		g.origin(own.pkg, row)
		g.apply(own.pkg, register.GeneratedApplication{Source: row.Source, Entry: row.Entry, Position: at(file, created),
			Target: row.Target, Signature: row.Signature, Kind: row.Kind}, nil)
		parameters := file.text(own.literal.Type.Params.Pos(), own.literal.Type.End())
		file.before(own.literal, "func("+fresh+"Creation "+held.hook("Token")+") func"+parameters+" { return ")
		file.after(own.literal, " }("+held.hook("Capture")+creation+"())")
		prologue = fmt.Sprintf(" defer %s%s(%q, %sCreation)();", held.hook("Invoke"), anchor, originID(own.source), fresh)
	}
	if own.enters {
		prologue += fmt.Sprintf(" defer %s%s(%q)();", held.hook("Enter"), anchor, g.entry(own))
	}
	file.within(own.body, prologue+" ")
}

func (g *generator) call(own *callable, app *application) {
	file := own.file
	switch app.statement.(type) {
	case *ast.GoStmt:
		if app.literal == nil || app.literal.adopts == nil {
			g.launch(own, app)
		}
		return
	case *ast.DeferStmt:
		g.reserve(own, app)
		return
	}
	if app.publication != nil {
		g.publish(own, app)
		return
	}
	line, anchor := file.anchor()
	if app.loop != nil {
		file.replace(app.loop.For, app.loop.For+token.Pos(len("for")), anchor+"for")
	} else {
		file.replace(app.call.Lparen, app.call.Lparen+1, anchor+"(")
		selector, _ := callee(app.call.Fun).(*ast.SelectorExpr)
		if selection := own.pkg.info.Selections[selector]; selection != nil && selection.Kind() == types.MethodExpr {
			start := selector.X.End()
			data := file.data[file.offset(start):file.offset(selector.Sel.Pos())]
			tokens := token.NewFileSet().AddFile("", -1, len(data))
			var scan scanner.Scanner
			scan.Init(tokens, data, nil, 0)
			pos, _, _ := scan.Scan()
			dot := start + token.Pos(tokens.Offset(pos))
			file.replace(dot, dot+1, anchor+".")
		}
	}
	g.apply(own.pkg, g.site(own, app, line), app.target)
}

func (g *generator) reserve(own *callable, app *application) {
	file, held := own.file, g.adapters[own.pkg]
	line, anchor := file.anchor()
	row := g.site(own, app, line)
	g.apply(own.pkg, row, app.target)
	g.origin(own.pkg, register.GeneratedOrigin{Source: app.source, Entry: row.Entry, Target: row.Target,
		Signature: row.Signature, Kind: register.ApplicationDefer, Reason: reasonDeferred})
	reserved, published := fresh+"Reserved", fresh+"Published"
	reservation := fmt.Sprintf("%[1]s := %[2]s(%[3]q, %[4]s%[5]s()); defer %[1]s.Finish(); ", reserved, held.support("Reserve"), originID(app.source), held.hook("Capture"), anchor)
	if app.publication == nil {
		file.before(app.statement, "{ "+reservation)
		file.after(app.statement, "; defer "+reserved+".Begin() }")
		return
	}
	operands := g.bind(own, app)
	recorded, registered := file.anchor()
	made, inner := file.anchor()
	entry := g.stand(own.pkg, at(file, recorded), g.stood(app), row.Signature)
	g.apply(own.pkg, g.inward(app, entry, at(file, made)), app.target)
	record := held.publication(app.publication, operands.receiver, operands.path, operands.subject, registered)
	g.spill(own, app, operands, reservation+published+" := func() {}; defer func() { "+published+"() }(); defer "+operands.call(inner)+
		"; defer func() { "+published+" = "+record+" }(); defer "+reserved+".Begin()")
}

func (g *generator) wrap(own *callable, value *value) error {
	file, held := own.file, g.adapters[own.pkg]
	if _, generic := own.pkg.info.Instances[value.ident]; generic {
		name, err := g.generic(own, value)
		if err != nil {
			return err
		}
		file.replace(value.ident.Pos(), value.ident.End(), name)
		return nil
	}
	row, err := g.transport(own, value)
	if err != nil {
		return err
	}
	creation := held.hook("Token") + "{}"
	if value.creates {
		line, anchor := file.anchor()
		g.apply(own.pkg, register.GeneratedApplication{Source: row.Source, Entry: row.Entry, Position: at(file, line),
			Target: row.Target, Signature: row.Signature, Kind: row.Kind}, nil)
		creation = held.hook("Capture") + anchor + "()"
	}
	if value.publication != nil && !value.publication.expression {
		prefix, suffix, named := receiver(own.pkg.types, own.pkg.info.Selections[value.selector])
		opened := held.value(g, value, row, !named) + "(" + creation + ", "
		if named {
			file.open(value.expr, value.selector.X.Pos(), opened+prefix)
			file.replace(value.selector.X.End(), value.expr.End(), suffix+")")
			return nil
		}
		shape := "func(" + strings.Join(held.parameters(value.fn), ", ") + ") " + held.results(value.fn)
		captured, opening, closing := g.holder(own, value.selector.X, value.publication, shape)
		file.before(value.expr, opening+opened)
		file.after(value.expr, ", "+captured+")"+closing)
		return nil
	}
	file.before(value.expr, held.value(g, value, row, false)+"("+creation+", ")
	file.after(value.expr, ")")
	return nil
}

func (g *generator) transport(own *callable, value *value) (register.GeneratedOrigin, error) {
	relay, reason, err := g.census.relay(value.fn)
	if err != nil {
		return register.GeneratedOrigin{}, err
	}
	row := register.GeneratedOrigin{Source: value.source, Entry: g.entry(own), Target: g.census.definition(value.fn),
		Signature: signatureText(value.signature), Kind: register.ApplicationValue, Relay: relay, Reason: reason}
	g.origin(own.pkg, row)
	return row, nil
}

func (g *generator) generic(own *callable, value *value) (string, error) {
	declaring := g.adapters[g.census.program.byPath[value.fn.Pkg().Path()]]
	if declaring == nil {
		return "", g.refuse(own, value.expr.Pos(), "a generic value that no package of the module declares")
	}
	row, err := g.transport(own, value)
	if err != nil {
		return "", err
	}
	return declaring.generic(g, value, row), nil
}
