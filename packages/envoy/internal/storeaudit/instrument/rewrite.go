package instrument

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"strings"

	register "github.com/sjawhar/envoy/internal/storesites"
)

// inPackage is a map row with the generated package that holds it: each root's map keeps the rows
// of its own closure.
type inPackage[T any] struct {
	pkg string
	row T
}

type generator struct {
	census       *census
	adapters     map[*sourcePackage]*adapters
	entered      map[*callable]bool
	entries      []inPackage[register.GeneratedEntry]
	applications []inPackage[register.GeneratedApplication]
	origins      []inPackage[register.GeneratedOrigin]
	dispatched   map[string]bool
	exported     int
	held         int
}

func newGenerator(c *census) *generator {
	g := &generator{census: c, adapters: map[*sourcePackage]*adapters{}, entered: map[*callable]bool{}, dispatched: map[string]bool{}}
	for _, pkg := range c.program.packages {
		if pkg.path != c.recorder() {
			g.adapters[pkg] = newAdapters(pkg)
		}
	}
	return g
}

// export makes a name that another package can use. It is unique in the module: two packages'
// names can meet through a dot import or an embedded field.
func (g *generator) export(kind string) string {
	g.exported++
	return fmt.Sprintf("Storeaudit%s%d", kind, g.exported)
}

func place(origin register.Origin) string {
	return fmt.Sprintf("%s:%d:%d", origin.Path, origin.Line, origin.Column)
}

// entry names the original activation that runs own's statements.
func (g *generator) entry(own *callable) string {
	own = own.owner()
	g.entered[own] = true
	return "entry:" + place(own.source.Origin)
}

// target is the original callable that app names, or nothing for a function value.
func (g *generator) target(app *application) register.Source {
	switch {
	case app.literal != nil:
		return app.literal.source
	case app.target != nil:
		return g.census.definition(app.target)
	}
	return register.Source{}
}

// dispatch is how app reaches its target, whatever statement starts it.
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

// stand adds the entry of generated code that takes an original callable's place in a call chain.
func (g *generator) stand(pkg *sourcePackage, position register.GeneratedPosition, source register.Source, signature string) string {
	id := fmt.Sprintf("adapter-entry:%s:%d", strings.TrimPrefix(position.File, PositionRoot), position.Line)
	g.entries = append(g.entries, inPackage[register.GeneratedEntry]{pkg.path, register.GeneratedEntry{ID: id, Source: source, Position: position, Signature: signature}})
	return id
}

// stood is the original callable that generated code stands for: app's target, or the call itself
// where only the execution knows the target.
func (g *generator) stood(app *application) register.Source {
	if target := g.target(app); target != (register.Source{}) {
		return target
	}
	return app.source
}

func at(file *sourceFile, line int) register.GeneratedPosition {
	return register.GeneratedPosition{File: generatedPath(file.path), Line: line}
}

// site is the map row of app at a line of its original file.
func (g *generator) site(own *callable, app *application, line int) register.GeneratedApplication {
	return register.GeneratedApplication{Source: app.source, Entry: g.entry(own), Position: at(own.file, line), Target: g.target(app),
		Signature: signatureText(app.signature), Kind: app.kind}
}

// inward is the map row of the original call that generated code makes in app's place.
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
		if !app.mapped {
			continue
		}
		if err := g.call(own, app); err != nil {
			return err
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

// activate starts own's body with the records its execution needs. A literal that holds a
// helper's request keeps its body where it is: a factory around it captures the creation.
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
		file.before(own.literal, "func(storeauditCreation "+held.token()+") func"+parameters+" { return ")
		file.after(own.literal, " }("+hook("Capture")+creation+"())")
		prologue = fmt.Sprintf(" defer %s%s(%q, storeauditCreation)();", hook("Invoke"), anchor, originID(own.source))
	}
	if own.enters {
		prologue += fmt.Sprintf(" defer %s%s(%q)();", hook("Enter"), anchor, g.entry(own))
	}
	file.within(own.body, prologue+" ")
}

func (g *generator) call(own *callable, app *application) error {
	file := own.file
	switch app.statement.(type) {
	case *ast.GoStmt:
		if app.literal == nil || app.literal.adopts == nil {
			g.launch(own, app)
		}
		return nil
	case *ast.DeferStmt:
		return g.reserve(own, app)
	}
	if app.publication != nil {
		if g.quiet(own, app) {
			g.publish(own, app)
		} else {
			g.publishApart(own, app, false)
		}
		return nil
	}
	line, anchor := file.anchor()
	if app.loop != nil {
		file.replace(app.loop.For, app.loop.For+token.Pos(len("for")), anchor+"for")
	} else {
		file.replace(app.call.Lparen, app.call.Lparen+1, anchor+"(")
	}
	g.apply(own.pkg, g.site(own, app, line), app.target)
	return nil
}

// reserve keeps a deferred call directly deferred between the start and the end of its own
// activation. Deferred calls run last to first.
func (g *generator) reserve(own *callable, app *application) error {
	file, held := own.file, g.adapters[own.pkg]
	relay, reason := false, reasonDeferred
	if app.publication != nil {
		var err error
		if relay, reason, err = g.census.relay(app.target); err != nil {
			return err
		}
	}
	line, anchor := file.anchor()
	row := g.site(own, app, line)
	g.apply(own.pkg, row, app.target)
	g.origin(own.pkg, register.GeneratedOrigin{Source: app.source, Entry: row.Entry, Target: row.Target,
		Signature: row.Signature, Kind: register.ApplicationDefer, Relay: relay, Reason: reason})
	file.before(app.statement, fmt.Sprintf("{ storeauditReserved := %s(%q, %s%s()); defer storeauditReserved.finish(); ",
		held.helper("Reserve"), originID(app.source), hook("Capture"), anchor))
	file.after(app.statement, "; defer storeauditReserved.begin() }")
	if app.publication != nil {
		g.publishApart(own, app, relay)
	}
	return nil
}

// wrap gives a store, helper or publisher value a wrapper of its own type at the expression that
// evaluates it, so each later call through any copy names that expression.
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
	creation := held.token() + "{}"
	if value.creates {
		line, anchor := file.anchor()
		g.apply(own.pkg, register.GeneratedApplication{Source: row.Source, Entry: row.Entry, Position: at(file, line),
			Target: row.Target, Signature: row.Signature, Kind: row.Kind}, nil)
		creation = hook("Capture") + anchor + "()"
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

// transport records the origin of a callable value and whether its wrapper relays a panic.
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

// generic writes the wrapper of a generic value in the package that declares its function, and
// returns the wrapper's name.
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
