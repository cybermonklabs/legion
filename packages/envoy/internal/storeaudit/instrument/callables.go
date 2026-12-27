package instrument

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"

	"golang.org/x/tools/go/types/typeutil"

	lintsites "github.com/sjawhar/envoy/internal/lint/storesites"
	register "github.com/sjawhar/envoy/internal/storesites"
)

const (
	natsGo       = "github.com/nats-io/nats.go"
	packageLevel = "package-level"
)

// callable is one original function body: a declaration, a literal, the body of a loop over an
// iterator function, or a package's initializers.
type callable struct {
	pkg       *sourcePackage
	file      *sourceFile
	source    register.Source
	signature *types.Signature
	fn        *types.Func
	literal   *ast.FuncLit
	body      *ast.BlockStmt
	outer     *callable

	calls     []*application
	values    []*value
	nested    []*callable
	immediate bool
	adopts    types.Object

	reaches bool
	enters  bool
	raw     bool
	creates bool
	line    int
}

// owner is the callable whose activation runs c's statements: a loop body belongs to its function.
func (c *callable) owner() *callable {
	for c.body == nil && c.outer != nil {
		c = c.outer
	}
	return c
}

type application struct {
	call      *ast.CallExpr
	loop      *ast.RangeStmt
	body      *callable
	statement ast.Stmt
	in        *callable
	kind      register.ApplicationKind
	target    *types.Func
	literal   *callable
	signature *types.Signature
	source    register.Source

	native      bool
	publication *publication
	assigned    types.Object
	skipped     bool
	mapped      bool
}

type value struct {
	expr        ast.Expr
	ident       *ast.Ident
	selector    *ast.SelectorExpr
	in          *callable
	fn          *types.Func
	signature   *types.Signature
	source      register.Source
	native      bool
	publication *publication
	indexed     bool
	creates     bool
}

type publication struct {
	method     string
	subject    int
	expression bool
	path       string
	dispatched bool
}

// publications are the methods of *nats.Conn that publish, with the parameter that holds the
// subject or the message that names it.
var publications = map[string]publication{
	"Publish":               {method: "Publish", subject: 0},
	"PublishRequest":        {method: "PublishRequest", subject: 0},
	"PublishMsg":            {method: "PublishMsg", subject: 0},
	"Request":               {method: "Request", subject: 0},
	"RequestMsg":            {method: "RequestMsg", subject: 0},
	"RequestWithContext":    {method: "RequestWithContext", subject: 1},
	"RequestMsgWithContext": {method: "RequestMsgWithContext", subject: 1},
}

type census struct {
	program   *program
	config    Config
	methods   map[string]bool
	names     map[string]bool
	callables []*callable
	byFunc    map[*types.Func]*callable
	entries   map[register.Origin]bool
	sites     map[register.Origin]bool
	reachable *reachable
}

func newCensus(config Config, p *program) *census {
	c := &census{
		program: p, config: config, methods: map[string]bool{}, names: map[string]bool{}, byFunc: map[*types.Func]*callable{},
		entries: map[register.Origin]bool{}, sites: map[register.Origin]bool{},
		reachable: newReachable(),
	}
	for _, method := range register.Methods {
		c.methods[method.Call()] = true
		c.names[method.Name] = true
	}
	for name := range publications {
		c.names[name] = true
	}
	for _, entry := range config.Index.Entries {
		for _, origin := range entry.Origins {
			c.entries[origin.Origin] = true
		}
	}
	for _, site := range config.Index.Sites {
		c.sites[site.Origin] = true
	}
	return c
}

func (c *census) recorder() string { return c.config.ModulePath + "/internal/siterecord" }

// origin is the module-relative original position, which the register's index records too.
func (c *census) origin(pos token.Pos) register.Origin {
	at := c.program.position(pos)
	path, err := c.program.modulePath(at.Filename)
	if err != nil {
		return register.Origin{}
	}
	return register.Origin{Path: path, Line: at.Line, Column: at.Column}
}

func (c *census) definition(fn *types.Func) register.Source {
	fn = fn.Origin()
	source := register.Source{Function: lintsites.CallableName(fn)}
	if fn.Pkg() == nil {
		return source
	}
	source.Package = fn.Pkg().Path()
	if c.program.byPath[source.Package] != nil && source.Package != c.recorder() {
		source.Origin = c.origin(fn.Pos())
	}
	return source
}

func (c *census) read(pkg *sourcePackage) error {
	for _, file := range pkg.files {
		var initializers *callable
		for _, decl := range file.syntax.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				fn, ok := pkg.info.Defs[decl.Name].(*types.Func)
				if !ok || decl.Body == nil {
					continue
				}
				own := &callable{pkg: pkg, file: file, source: c.definition(fn), signature: fn.Signature(), fn: fn, body: decl.Body}
				c.byFunc[fn] = own
				c.callables = append(c.callables, own)
				if err := c.walk(own, decl.Body); err != nil {
					return err
				}
			case *ast.GenDecl:
				if decl.Tok != token.VAR {
					continue
				}
				if initializers == nil {
					initializers = &callable{pkg: pkg, file: file, signature: types.NewSignatureType(nil, nil, nil, nil, nil, false),
						source: register.Source{Package: pkg.path, Function: packageLevel, Origin: c.origin(decl.Pos())}}
					c.callables = append(c.callables, initializers)
				}
				if err := c.walk(initializers, decl); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// walk reads the applications and callable values that in's own statements hold, and starts a
// callable of its own at each literal and at each loop over an iterator function.
func (c *census) walk(in *callable, root ast.Node) error {
	info := in.pkg.info
	var failure error
	var visit func(ast.Node) bool
	inspect := func(node ast.Node) {
		if node != nil {
			ast.Inspect(node, func(n ast.Node) bool { return n != nil && failure == nil && visit(n) })
		}
	}
	statements := map[*ast.CallExpr]ast.Stmt{}
	called := map[*ast.Ident]bool{}
	selectors := map[*ast.Ident]*ast.SelectorExpr{}
	instances := map[ast.Expr]ast.Expr{}
	immediate := map[*ast.FuncLit]*application{}
	assigned := map[*ast.CallExpr]types.Object{}
	visit = func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.GoStmt:
			statements[node.Call] = node
		case *ast.DeferStmt:
			statements[node.Call] = node
		case *ast.AssignStmt:
			if len(node.Lhs) == 1 && len(node.Rhs) == 1 {
				name, named := node.Lhs[0].(*ast.Ident)
				call, applied := ast.Unparen(node.Rhs[0]).(*ast.CallExpr)
				if named && applied {
					object := info.Defs[name]
					if object == nil {
						object = info.Uses[name]
					}
					assigned[call] = object
				}
			}
		case *ast.CallExpr:
			if name := calledName(node.Fun); name != nil {
				called[name] = true
			}
			app := c.application(in, node, statements[node])
			if app == nil {
				return true
			}
			if app.kind == "" {
				failure = fmt.Errorf("instrument: %s calls a value with no function type at %s", in.source.Function, c.program.position(node.Lparen))
				return false
			}
			app.assigned = assigned[node]
			in.calls = append(in.calls, app)
			if literal, ok := ast.Unparen(node.Fun).(*ast.FuncLit); ok {
				immediate[literal] = app
			}
			if receiver := c.adopted(info, node); receiver != nil {
				in.owner().adopts = receiver
			}
		case *ast.RangeStmt:
			iterator := coreSignature(info.TypeOf(node.X))
			if iterator == nil || iterator.Params().Len() != 1 {
				return true
			}
			yield := coreSignature(iterator.Params().At(0).Type())
			if yield == nil {
				return true
			}
			body := &callable{pkg: in.pkg, file: in.file, signature: yield, outer: in,
				source: register.Source{Package: in.source.Package, Function: in.source.Function, Origin: c.origin(node.Body.Pos())}}
			loop := &application{loop: node, body: body, in: in, kind: register.ApplicationValue, signature: iterator,
				source: register.Source{Package: in.source.Package, Function: in.source.Function, Origin: c.origin(node.For)}}
			in.calls = append(in.calls, loop)
			in.nested = append(in.nested, body)
			c.callables = append(c.callables, body)
			inspect(node.Key)
			inspect(node.Value)
			inspect(node.X)
			if failure == nil {
				failure = c.walk(body, node.Body)
			}
			return false
		case *ast.FuncLit:
			literal := &callable{pkg: in.pkg, file: in.file, signature: coreSignature(info.TypeOf(node)), literal: node, body: node.Body, outer: in,
				source: register.Source{Package: in.source.Package, Function: in.source.Function, Origin: c.origin(node.Pos())}}
			if app := immediate[node]; app != nil {
				app.literal, literal.immediate = literal, true
			}
			in.nested = append(in.nested, literal)
			c.callables = append(c.callables, literal)
			failure = c.walk(literal, node.Body)
			return false
		case *ast.IndexExpr:
			instances[node.X] = node
		case *ast.IndexListExpr:
			instances[node.X] = node
		case *ast.SelectorExpr:
			selectors[node.Sel] = node
		case *ast.Ident:
			if called[node] {
				return true
			}
			var expr ast.Expr = node
			if selector := selectors[node]; selector != nil {
				expr = selector
			}
			if explicit := instances[expr]; explicit != nil {
				expr = explicit
			}
			if held := c.value(in, node, selectors[node], expr); held != nil {
				in.values = append(in.values, held)
			}
		}
		return true
	}
	inspect(root)
	return failure
}

// calledName is the identifier that names the callee of a call, through parentheses and explicit
// type arguments: that identifier is no callable value.
func calledName(fun ast.Expr) *ast.Ident {
	switch fun := ast.Unparen(fun).(type) {
	case *ast.Ident:
		return fun
	case *ast.SelectorExpr:
		return fun.Sel
	case *ast.IndexExpr:
		return calledName(fun.X)
	case *ast.IndexListExpr:
		return calledName(fun.X)
	}
	return nil
}

// adopted is the variable whose recorder token call adopts, for the goroutines that the module
// already hands their callers to.
func (c *census) adopted(info *types.Info, call *ast.CallExpr) types.Object {
	selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok || !c.recorderCall(info, call, "Adopt") {
		return nil
	}
	name, ok := ast.Unparen(selector.X).(*ast.Ident)
	if !ok {
		return nil
	}
	return info.Uses[name]
}

func (c *census) recorderCall(info *types.Info, call *ast.CallExpr, name string) bool {
	fn, ok := typeutil.Callee(info, call).(*types.Func)
	return ok && fn.Pkg() != nil && fn.Pkg().Path() == c.recorder() && fn.Name() == name
}

func (c *census) application(in *callable, call *ast.CallExpr, statement ast.Stmt) *application {
	info := in.pkg.info
	typed := info.Types[call.Fun]
	if typed.IsType() || typed.IsBuiltin() {
		return nil
	}
	app := &application{call: call, statement: statement, in: in, signature: coreSignature(info.TypeOf(call.Fun)),
		source: register.Source{Package: in.source.Package, Function: in.source.Function, Origin: c.origin(call.Lparen)}}
	if app.signature == nil {
		return app
	}
	fn, named := typeutil.Callee(info, call).(*types.Func)
	switch {
	case named:
		app.target = fn.Origin()
		app.kind = register.ApplicationDirect
		if abstract(app.target) {
			app.kind = register.ApplicationInterface
		}
		app.native = c.methods[app.target.FullName()]
		app.publication = c.publication(info, call.Fun, app.target)
	default:
		app.kind = register.ApplicationValue
		if _, literal := ast.Unparen(call.Fun).(*ast.FuncLit); literal {
			app.kind = register.ApplicationDirect
		}
	}
	if inner, ok := ast.Unparen(call.Fun).(*ast.CallExpr); ok {
		held, _ := typeutil.Callee(info, inner).(*types.Func)
		app.skipped = held != nil && held.Pkg() != nil && held.Pkg().Path() == c.recorder()
	}
	switch statement.(type) {
	case *ast.GoStmt:
		app.kind = register.ApplicationGo
	case *ast.DeferStmt:
		app.kind = register.ApplicationDefer
	}
	return app
}

func (c *census) value(in *callable, name *ast.Ident, selector *ast.SelectorExpr, expr ast.Expr) *value {
	fn, ok := in.pkg.info.Uses[name].(*types.Func)
	if !ok {
		return nil
	}
	held := &value{ident: name, selector: selector, in: in, fn: fn.Origin(), expr: expr,
		source: register.Source{Package: in.source.Package, Function: in.source.Function, Origin: c.origin(name.Pos())}}
	held.signature = coreSignature(in.pkg.info.TypeOf(expr))
	held.native = c.methods[held.fn.FullName()]
	held.publication = c.publication(in.pkg.info, expr, held.fn)
	held.indexed = c.sites[held.source.Origin]
	return held
}

// publication is the publishing method that expr names on a *nats.Conn, or on an interface that a
// *nats.Conn can hold. A method of the same name on another concrete type publishes nothing itself.
func (c *census) publication(info *types.Info, expr ast.Expr, fn *types.Func) *publication {
	known, ok := publications[fn.Name()]
	if !ok || fn.Signature().Recv() == nil {
		return nil
	}
	selector, ok := ast.Unparen(expr).(*ast.SelectorExpr)
	if !ok || !c.publishes(fn) {
		return nil
	}
	known.dispatched = abstract(fn)
	if selection := info.Selections[selector]; selection != nil {
		known.expression, known.path = selection.Kind() == types.MethodExpr, fieldPath(selection)
	}
	return &known
}

func (c *census) publishes(fn *types.Func) bool {
	if !abstract(fn) {
		return fn.FullName() == "(*"+natsGo+".Conn)."+fn.Name()
	}
	if c.program.nats == nil {
		return false
	}
	conn := c.program.nats.Scope().Lookup("Conn")
	object, _, _ := types.LookupFieldOrMethod(types.NewPointer(conn.Type()), true, nil, fn.Name())
	native, ok := object.(*types.Func)
	return ok && types.Identical(unnamed(native.Signature()), unnamed(fn.Signature()))
}

func abstract(fn *types.Func) bool {
	receiver := fn.Signature().Recv()
	if receiver == nil {
		return false
	}
	_, ok := receiver.Type().Underlying().(*types.Interface)
	return ok
}

// coreSignature is the function type a call through t applies, for a type parameter too.
func coreSignature(t types.Type) *types.Signature {
	if t == nil {
		return nil
	}
	switch under := t.Underlying().(type) {
	case *types.Signature:
		return under
	case *types.Interface:
		for embedded := range under.EmbeddedTypes() {
			if union, ok := embedded.(*types.Union); ok {
				for term := range union.Terms() {
					if signature := coreSignature(term.Type()); signature != nil {
						return signature
					}
				}
				continue
			}
			if signature := coreSignature(embedded); signature != nil {
				return signature
			}
		}
	}
	return nil
}

func unnamed(signature *types.Signature) *types.Signature {
	strip := func(tuple *types.Tuple) *types.Tuple {
		variables := make([]*types.Var, 0, tuple.Len())
		for variable := range tuple.Variables() {
			variables = append(variables, types.NewParam(token.NoPos, nil, "", variable.Type()))
		}
		return types.NewTuple(variables...)
	}
	return types.NewSignatureType(nil, nil, nil, strip(signature.Params()), strip(signature.Results()), signature.Variadic())
}

// signatureText is the underlying function type with full package paths, or nothing where a type
// parameter leaves it without one spelling.
func signatureText(signature *types.Signature) string {
	if signature == nil || parameterized(signature) {
		return ""
	}
	return types.TypeString(unnamed(signature), func(pkg *types.Package) string { return pkg.Path() })
}

func parameterized(t types.Type) bool {
	seen := map[types.Type]bool{}
	var visit func(types.Type) bool
	tuple := func(values *types.Tuple) bool {
		for variable := range values.Variables() {
			if visit(variable.Type()) {
				return true
			}
		}
		return false
	}
	visit = func(t types.Type) bool {
		t = types.Unalias(t)
		if seen[t] {
			return false
		}
		seen[t] = true
		switch t := t.(type) {
		case *types.TypeParam:
			return true
		case *types.Named:
			for argument := range t.TypeArgs().Types() {
				if visit(argument) {
					return true
				}
			}
		case *types.Pointer:
			return visit(t.Elem())
		case *types.Slice:
			return visit(t.Elem())
		case *types.Array:
			return visit(t.Elem())
		case *types.Chan:
			return visit(t.Elem())
		case *types.Map:
			return visit(t.Key()) || visit(t.Elem())
		case *types.Signature:
			return tuple(t.Params()) || tuple(t.Results())
		case *types.Struct:
			for field := range t.Fields() {
				if visit(field.Type()) {
					return true
				}
			}
		case *types.Interface:
			for method := range t.Methods() {
				if visit(method.Signature()) {
					return true
				}
			}
			for embedded := range t.EmbeddedTypes() {
				if visit(embedded) {
					return true
				}
			}
		case *types.Union:
			for term := range t.Terms() {
				if visit(term.Type()) {
					return true
				}
			}
		}
		return false
	}
	return visit(t)
}
