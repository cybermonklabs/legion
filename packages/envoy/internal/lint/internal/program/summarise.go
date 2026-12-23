package program

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/types/objectpath"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

const (
	// docsPackage is the document service's package, which declares the copy lock's statement
	// (copyLockConstant).
	docsPackage      = report.ModulePath + "/internal/dispatch/docs"
	copyLockConstant = "projectCopiesLock"
	// graphstorePackage is the package of the store's writers (graphstoretest.WriteFunctions).
	graphstorePackage = report.ModulePath + "/internal/dispatch/graphstore"
	// DecisionBlockRefusal over a call of DecisionBlockCheck is the shared check of a body's
	// decision block, each named as a Func's Name names a function: its package's name, then its
	// own. The summaries keep both functions, so a rule can tell one gone.
	DecisionBlockRefusal = "api.blockBoundError"
	DecisionBlockCheck   = "itemblocks.Check"
)

// Each pattern writes the space between two words of SQL as \s+, so this package's own source
// folds to no statement a rule refuses; a statement's text has its whitespace collapsed, so \s+
// matches the one space it holds.
var (
	pendingRowWrite = regexp.MustCompile(`\b(?:insert\s+into|delete\s+from|update)\s+doc_settlements_pending\b`)
	// EventInsertStatement is an insert into the table events (EventInsert). A name that events.
	// qualifies, such as events.legion_schema_versions, is a table of a schema or a database named
	// events (the ClickHouse event store's, internal/dispatch/telemetry), not the event log, so the
	// match stops at the dot.
	EventInsertStatement = regexp.MustCompile(`\binsert\s+into\s+events\b(?:[^.]|$)`)
)

// AdvisoryLockWord is the word every statement that takes an advisory lock holds (AdvisoryLock):
// the summaries keep the text of those statements alone.
const AdvisoryLockWord = "pg_advisory"

// rawQueryReads are the reads of the raw query, by the path of the package that declares the
// field or method read and its name: the URL's Query method and RawQuery field, and the
// http.Request's FormValue, Form and ParseForm, each of which fills or reads r.Form from the
// URL's query as well as the body.
var rawQueryReads = []string{"net/url.Query", "net/url.RawQuery", "net/http.FormValue", "net/http.Form", "net/http.ParseForm"}

// poolStatementMethods are the methods of a pool or a connection that run a statement or begin a
// transaction.
var poolStatementMethods = []string{"Begin", "BeginFunc", "BeginTx", "CopyFrom", "Exec", "Query", "QueryRow", "SendBatch"}

// storeWriters are graphstore's writers, which a write of graph_nodes and graph_tuples from
// outside graphstore goes through.
var storeWriters = graphstoretest.WriteFunctions()

// builder summarises one pass's package.
type builder struct {
	pass    *analysis.Pass
	fold    *sqltext.Result
	pkg     *Package
	sources []*ast.File
	// live is each function of the closure that holds a call or an effect; carriers each one's
	// parameters whose value may be the SQL of a statement it sends (Function.Carries).
	live     map[Ref]bool
	carriers map[Ref][]int
	nodes    []*node
	declared map[*types.Func]*node
	literals map[*ast.FuncLit]*node
	files    map[string]int
	places   map[*token.File]int // each file's place in Files, -1 outside the module directory
	refs     map[Ref]int
	strs     map[string]int
	ifaces   map[string]int
	encoder  *objectpath.Encoder
	fields   map[*types.Package]map[*types.Var]string
	writers  map[*types.TypeName]bool
	// params is each parameter of each body, defs each value written to each variable, and
	// callOf each call of each body, which the flows read (indexFlows).
	params map[*types.Var]paramOf
	defs   map[*types.Var][]def
	callOf map[*ast.CallExpr]*call
}

// writer is whether typeName's pointer's method set is a response writer's: it holds methods
// Header, Write and WriteHeader, the methods of net/http's ResponseWriter.
func (b *builder) writer(typeName *types.TypeName) bool {
	if is, ok := b.writers[typeName]; ok {
		return is
	}
	set := types.NewMethodSet(types.NewPointer(typeName.Type()))
	is := true
	for _, method := range []string{"Header", "Write", "WriteHeader"} {
		if set.Lookup(nil, method) == nil {
			is = false
		}
	}
	b.writers[typeName] = is
	return is
}

// node is one function body of the package's non-test files.
type node struct {
	object    *types.Func // nil for a literal
	body      *ast.BlockStmt
	params    *ast.FieldList
	at        token.Pos
	name      string // a declared function's Function.Name
	receiver  string
	declaring *node // a literal's declared function; nil for a literal of a package-level declaration
	calls     []*call
	// assigned is each parameter of a declared function its body assigns or takes the address of
	// (Function.Assigned), and uses how it uses each of its parameters of a function type.
	assigned map[int]bool
	uses     []parameterUse
	// carries is each parameter whose value may be the SQL of a statement the body sends
	// (Function.Carries).
	carries map[int]bool
	// interfaceMethods is the method of each of function.Interfaces, which record names in Strings.
	interfaceMethods []string
	// effects is whether the body holds an effect a rule reads; handler and check whether it
	// serves a route or is one of the checks a rule names; live whether it holds an effect or a
	// call that can run one; recorded whether the summary keeps it, and index its place there.
	effects, handler, check, live, recorded bool
	index                                   int
	function                                Function
	// returns, returnCalls, fills, fieldWrites, contextResults, begins and contextFields are the
	// body's flows (indexFlows, readFlows) until record writes them.
	returns        []target
	returnCalls    []*call
	fills          []fillOf
	fieldWrites    []fieldWrite
	contextResults []*origin
	begins         []beginOf
	contextFields  []contextFieldOf
}

// call is one call of a function's own body.
type call struct {
	expr     *ast.CallExpr
	node     *node // the body whose call it is
	flags    Flags
	first    int    // the order the path walk first reads it in; -1 where it reads it not
	after    bitset // the first of each call that can come before it
	names    target
	variable *types.Var
	passed   []target
	passedAt []int
	// handed is each variable or field of a function type the call is passed, and handedAt the
	// argument that passes each; field the struct field a method call selects its receiver from.
	handed   []*types.Var
	handedAt []int
	field    *types.Var
	live     bool
	index    int // its place in the function's recorded Calls
	// returning is each argument of a function type that is a call (indexFlows), and contexts
	// where each context argument comes from (readCallContexts).
	returning []argCall
	contexts  []contextArg
}

// target is a function a call names or a value is: one of the package's bodies, a function of
// another package (or one of this package's that has no body), or an interface method. via is,
// for an interface method selected on a value of another interface type than the one that
// declares it (an interface that embeds it), that value's type, which the call is resolved at.
type target struct {
	node  *node
	fn    *types.Func
	iface *types.Func
	via   types.Type
}

// summarise builds the summary of the pass's package from its non-test files, or nil where it has
// none.
func summarise(pass *analysis.Pass, closure map[string]*Package) *Package {
	b := &builder{
		pass:     pass,
		fold:     pass.ResultOf[sqltext.Analyzer].(*sqltext.Result),
		pkg:      &Package{Path: pass.Pkg.Path(), Name: pass.Pkg.Name()},
		live:     map[Ref]bool{},
		carriers: map[Ref][]int{},
		declared: map[*types.Func]*node{},
		literals: map[*ast.FuncLit]*node{},
		files:    map[string]int{},
		places:   map[*token.File]int{},
		refs:     map[Ref]int{},
		strs:     map[string]int{},
		ifaces:   map[string]int{},
		encoder:  new(objectpath.Encoder),
		fields:   map[*types.Package]map[*types.Var]string{},
		writers:  map[*types.TypeName]bool{},
		params:   map[*types.Var]paramOf{},
		defs:     map[*types.Var][]def{},
		callOf:   map[*ast.CallExpr]*call{},
	}
	for _, file := range pass.Files {
		name := pass.Fset.File(file.Pos()).Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		if _, ok := report.SiteOf(pass, file.Package); ok {
			b.sources = append(b.sources, file)
		}
	}
	if len(b.sources) == 0 {
		return nil
	}
	for _, pkg := range closure {
		for index := range pkg.Functions {
			fn := &pkg.Functions[index]
			if fn.Name == "" {
				continue
			}
			ref := Ref{Path: pkg.Path, Name: fn.Name}
			b.live[ref] = holds(fn)
			if len(fn.Carries) > 0 {
				b.carriers[ref] = fn.Carries
			}
		}
	}
	b.declare()
	b.pkg.Declared = len(b.nodes)
	first := slices.MinFunc(b.sources, func(x, y *ast.File) int {
		return strings.Compare(pass.Fset.File(x.Pos()).Name(), pass.Fset.File(y.Pos()).Name())
	})
	b.pkg.Clause = b.pos(first.Package)
	for _, n := range b.nodes {
		n.assigned = b.assignedParameters(n)
	}
	for _, n := range b.nodes {
		b.collectCalls(n)
	}
	b.indexFlows()
	for _, n := range b.nodes {
		b.readFlows(n)
		b.readEffects(n)
		n.uses = b.parameterUses(n)
	}
	b.markCarriers()
	b.markHandlers()
	b.keep()
	b.readCallContexts()
	b.record()
	b.recordBodies()
	return b.pkg
}

// holds is whether fn holds a call, an effect or a flow: whether a call of it can run something a
// rule reads, or return what a rule follows.
func holds(fn *Function) bool {
	return len(fn.Calls) > 0 || len(fn.Statements) > 0 || len(fn.Pools) > 0 || len(fn.Interfaces) > 0 || len(fn.RawQueries) > 0 ||
		len(fn.Builds) > 0 || len(fn.Projections) > 0 || len(fn.RuntimeWrites) > 0 || len(fn.StoreWrites) > 0 ||
		len(fn.DecisionChecks) > 0 || len(fn.Returns) > 0 || len(fn.Fills) > 0 || len(fn.ContextResults) > 0 ||
		len(fn.Begins) > 0 || len(fn.ContextFields) > 0
}

// declare adds a node for every function and method with a body and every function literal of
// the non-test files, a literal after the declaration that holds it.
func (b *builder) declare() {
	for _, file := range b.sources {
		for _, declared := range file.Decls {
			switch decl := declared.(type) {
			case *ast.GenDecl:
				b.addLiterals(decl, nil)
			case *ast.FuncDecl:
				if decl.Body == nil {
					continue
				}
				object, ok := b.pass.TypesInfo.Defs[decl.Name].(*types.Func)
				if !ok {
					continue
				}
				n := &node{object: object, body: decl.Body, params: decl.Type.Params, at: decl.Pos(), name: functionName(object), receiver: receiverOf(decl)}
				b.nodes = append(b.nodes, n)
				b.declared[object] = n
				b.addLiterals(decl.Body, n)
			}
		}
	}
}

// addLiterals adds a node for every function literal under root, which declaring's body holds.
func (b *builder) addLiterals(root ast.Node, declaring *node) {
	ast.Inspect(root, func(visited ast.Node) bool {
		if lit, ok := visited.(*ast.FuncLit); ok {
			n := &node{body: lit.Body, params: lit.Type.Params, at: lit.Pos(), declaring: declaring}
			b.nodes = append(b.nodes, n)
			b.literals[lit] = n
		}
		return true
	})
}

// functionName is a function's name in its package as astread.FuncName names its declaration:
// "F", or "Recv.M" for a method, Recv its receiver's base type. It reads the function's type, so a
// callee of another package, whose declaration the pass does not hold, is named so too.
func functionName(fn *types.Func) string {
	if receiver := fn.Signature().Recv(); receiver != nil {
		recv := receiver.Type()
		if pointer, ok := recv.(*types.Pointer); ok {
			recv = pointer.Elem()
		}
		if named, ok := recv.(*types.Named); ok {
			return named.Obj().Name() + "." + fn.Name()
		}
	}
	return fn.Name()
}

// guardName is a function's name in the rules' messages and censuses: its package's name, then
// functionName ("docs.Service.SettleCopiesOf").
func guardName(fn *types.Func) string {
	if fn.Pkg() == nil {
		return functionName(fn)
	}
	return fn.Pkg().Name() + "." + functionName(fn)
}

// receiverOf is a method's receiver as Function.Receiver gives it: its base type's name
// (astread.Receiver), with a '*' before it for a pointer receiver; empty for a function.
func receiverOf(decl *ast.FuncDecl) string {
	name, pointer, ok := astread.Receiver(decl)
	if ok && pointer {
		return "*" + name
	}
	return name
}

// collectCalls reads every call of n's own body, a go or a defer statement's marked, and what
// each names and is passed.
func (b *builder) collectCalls(n *node) {
	var visit func(root ast.Node, flags Flags)
	visit = func(root ast.Node, flags Flags) {
		ast.Inspect(root, func(visited ast.Node) bool {
			switch x := visited.(type) {
			case *ast.FuncLit:
				return false
			case *ast.GoStmt:
				visit(x.Call, flags|InGo)
				return false
			case *ast.DeferStmt:
				visit(x.Call, flags|InDefer)
				return false
			case *ast.CallExpr:
				c := &call{expr: x, flags: flags, first: -1, node: n}
				b.resolveCall(c)
				n.calls = append(n.calls, c)
				b.callOf[x] = c
			}
			return true
		})
	}
	visit(n.body, 0)
}

// resolveCall reads what c names, as the type checker says: a function or method, a variable or
// field it runs, or a literal it calls in place; each function passed to it, and each variable or
// field of a function type it is handed; and the struct field a method call's receiver is.
func (b *builder) resolveCall(c *call) {
	info := b.pass.TypesInfo
	fun := withoutInstance(c.expr.Fun)
	var object types.Object
	var selection *types.Selection
	switch f := fun.(type) {
	case *ast.FuncLit:
		if lit := b.literals[f]; lit != nil {
			c.names = target{node: lit}
		}
	case *ast.Ident:
		object = info.Uses[f]
	case *ast.SelectorExpr:
		if selected, ok := info.Selections[f]; ok {
			object, selection = selected.Obj(), selected
			if selected.Kind() == types.MethodVal {
				c.field = b.fieldOf(f.X)
			}
		} else {
			object = info.Uses[f.Sel]
		}
	}
	switch object := object.(type) {
	case *types.Func:
		c.names = b.selected(object, selection)
	case *types.Var:
		c.variable = object.Origin()
	}
	for at, argument := range c.expr.Args {
		for _, passed := range b.functionValue(argument) {
			c.passed = append(c.passed, passed)
			c.passedAt = append(c.passedAt, at)
		}
		if variable := b.functionVariable(argument); variable != nil {
			c.handed = append(c.handed, variable)
			c.handedAt = append(c.handedAt, at)
		}
	}
}

// withoutInstance is expression without the type arguments it is instantiated with
// (send[T], send[A, B]): the function it names.
func withoutInstance(expression ast.Expr) ast.Expr {
	expression = ast.Unparen(expression)
	switch generic := expression.(type) {
	case *ast.IndexExpr:
		return ast.Unparen(generic.X)
	case *ast.IndexListExpr:
		return ast.Unparen(generic.X)
	}
	return expression
}

// fieldOf is the struct field expression selects, nil where it selects none.
func (b *builder) fieldOf(expression ast.Expr) *types.Var {
	selector, ok := ast.Unparen(expression).(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	selection, ok := b.pass.TypesInfo.Selections[selector]
	if !ok || selection.Kind() != types.FieldVal {
		return nil
	}
	field, _ := selection.Obj().(*types.Var)
	return field
}

// functionVariable is the variable or field of a function type value names, nil where it names
// none: a call it is passed to is handed every function the closure stores in it.
func (b *builder) functionVariable(value ast.Expr) *types.Var {
	info := b.pass.TypesInfo
	var object types.Object
	switch v := withoutInstance(value).(type) {
	case *ast.Ident:
		object = info.Uses[v]
	case *ast.SelectorExpr:
		if selection, ok := info.Selections[v]; ok {
			object = selection.Obj()
		} else {
			object = info.Uses[v.Sel]
		}
	}
	variable, ok := object.(*types.Var)
	if !ok {
		return nil
	}
	if _, isFunction := variable.Type().Underlying().(*types.Signature); !isFunction {
		return nil
	}
	return variable.Origin()
}

// targetOf is what a call of fn runs: an interface method, one of the package's bodies, or a
// function of another package.
func (b *builder) targetOf(fn *types.Func) target {
	fn = fn.Origin()
	if receiver := fn.Signature().Recv(); receiver != nil && types.IsInterface(receiver.Type()) {
		return target{iface: fn}
	}
	if n := b.declared[fn]; n != nil {
		return target{node: n}
	}
	return target{fn: fn}
}

// selected is what a call of fn runs where selection, when not nil, selects it on a value or a
// type (targetOf): an interface method resolves at the interface type of that value, where that
// is an interface that embeds the one that declares the method, so a call reaches the types that
// implement the interface it is made through. Selected on a value of any other type (a struct
// that embeds the interface, a type parameter), it resolves at the interface that declares it.
func (b *builder) selected(fn *types.Func, selection *types.Selection) target {
	t := b.targetOf(fn)
	if t.iface == nil || selection == nil {
		return t
	}
	recv := selection.Recv()
	if _, parameter := recv.(*types.TypeParam); parameter || !types.IsInterface(recv) || types.Identical(recv, t.iface.Signature().Recv().Type()) {
		return t
	}
	t.via = recv
	return t
}

// functionValue is what calling value would run: a function literal, or a function or method
// named as a value, instantiated or not.
func (b *builder) functionValue(value ast.Expr) []target {
	info := b.pass.TypesInfo
	switch v := withoutInstance(value).(type) {
	case *ast.FuncLit:
		if lit := b.literals[v]; lit != nil {
			return []target{{node: lit}}
		}
	case *ast.Ident:
		if fn, ok := info.Uses[v].(*types.Func); ok {
			return []target{b.targetOf(fn)}
		}
	case *ast.SelectorExpr:
		if selection, ok := info.Selections[v]; ok {
			if fn, ok := selection.Obj().(*types.Func); ok && selection.Kind() != types.FieldVal {
				return []target{b.selected(fn, selection)}
			}
		} else if fn, ok := info.Uses[v.Sel].(*types.Func); ok {
			return []target{b.targetOf(fn)}
		}
	}
	return nil
}

// calledFunction is the function or method call names, as the type information resolves its
// function expression; nil for a call through a value, a conversion or a builtin.
func (b *builder) calledFunction(c *ast.CallExpr) *types.Func {
	var object types.Object
	switch fun := ast.Unparen(c.Fun).(type) {
	case *ast.Ident:
		object = b.pass.TypesInfo.Uses[fun]
	case *ast.SelectorExpr:
		if selection, ok := b.pass.TypesInfo.Selections[fun]; ok {
			object = selection.Obj()
		} else {
			object = b.pass.TypesInfo.Uses[fun.Sel]
		}
	}
	fn, _ := object.(*types.Func)
	return fn
}

// calledName is the name of the function call names, as guardName gives it (calledFunctionName):
// empty for none, or for one of no package.
func (b *builder) calledName(c *ast.CallExpr) string {
	if fn := b.calledFunction(c); fn != nil && fn.Pkg() != nil {
		return guardName(fn)
	}
	return ""
}

// readEffects reads what n's own body does that a rule reads: the statements of its SQL, its
// pool calls, its reads of the raw query, the types it builds, its writes of a projected table,
// its calls of graphstore's writers, and the checks it calls.
func (b *builder) readEffects(n *node) {
	fn := &n.function
	ast.Inspect(n.body, func(visited ast.Node) bool {
		if _, ok := visited.(*ast.FuncLit); ok {
			return false
		}
		expression, ok := visited.(ast.Expr)
		if !ok {
			return true
		}
		text, ok := b.fold.Text(expression)
		if !ok {
			return true
		}
		statement := sqltext.Collapse(text)
		var kinds StatementKind
		held := ""
		if strings.Contains(statement, AdvisoryLockWord) {
			kinds |= AdvisoryLock
			held = statement
		}
		if pendingRowWrite.MatchString(statement) {
			kinds |= PendingRow
		}
		if EventInsertStatement.MatchString(statement) {
			kinds |= EventInsert
		}
		if kinds != 0 {
			fn.Statements = append(fn.Statements, Statement{At: b.pos(expression.Pos()), Kinds: kinds, Text: held})
		}
		return false
	})
	// The scan of projected-table writes read the bodies of declared functions, a literal's
	// with them, and no package-level declaration.
	projections := n.object != nil || n.declaring != nil
	inner := map[*ast.BinaryExpr]bool{}
	// cleared is each selector that is the whole left side of a plain assignment of the universe's
	// nil (r.Form = nil): it empties what it selects and reads nothing of it, where an index of it
	// on the left (r.Form["key"] = nil) or a read on the right still reads it.
	cleared := map[*ast.SelectorExpr]bool{}
	ast.Inspect(n.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.AssignStmt:
			if x.Tok == token.ASSIGN && len(x.Lhs) == len(x.Rhs) {
				for index, left := range x.Lhs {
					selector, isSelector := left.(*ast.SelectorExpr)
					value, isName := ast.Unparen(x.Rhs[index]).(*ast.Ident)
					if isSelector && isName && b.pass.TypesInfo.Uses[value] == types.Universe.Lookup("nil") {
						cleared[selector] = true
					}
				}
			}
		case *ast.SelectorExpr:
			if selection, ok := b.pass.TypesInfo.Selections[x]; ok && !cleared[x] && selection.Obj().Pkg() != nil &&
				slices.Contains(rawQueryReads, selection.Obj().Pkg().Path()+"."+selection.Obj().Name()) {
				fn.RawQueries = append(fn.RawQueries, Selector{At: b.pos(x.Pos()), Name: x.Sel.Name})
			}
		case *ast.CompositeLit:
			if name, ok := x.Type.(*ast.Ident); ok {
				if typeName, ok := b.pass.TypesInfo.Uses[name].(*types.TypeName); ok && typeName.Pkg() == b.pass.Pkg &&
					b.writer(typeName) {
					fn.Builds = append(fn.Builds, Selector{At: b.pos(x.Pos()), Name: typeName.Name()})
				}
			}
		case *ast.BasicLit:
			if projections {
				if _, text, ok := stringLiteral(x); ok && ProjectionWriteHead.MatchString(text) {
					fn.Projections = append(fn.Projections, Literal{At: b.pos(x.Pos()), Text: text, Raw: strings.HasPrefix(x.Value, "`")})
				}
			}
		case *ast.BinaryExpr:
			if projections && x.Op == token.ADD && !inner[x] {
				fn.RuntimeWrites = append(fn.RuntimeWrites, b.concatenatedTableWrites(concatenation(x, inner))...)
			}
		}
		return true
	})
	for _, c := range n.calls {
		b.readCall(n, c, projections)
	}
	n.effects = holds(fn) || n.flows()
	if n.object != nil {
		switch guardName(n.object) {
		case DecisionBlockRefusal, DecisionBlockCheck:
			n.check = true
		}
	}
}

// readCall reads the effects of one call: a pool statement, a statement sent through an
// interface that may hold a pool, a call of a store writer, of a check, or of fmt.Sprintf with a
// write whose table a verb names.
func (b *builder) readCall(n *node, c *call, projections bool) {
	fn := &n.function
	if pool, ok := b.poolCall(n, c.expr); ok {
		fn.Pools = append(fn.Pools, pool)
	}
	if statement, ok := b.interfaceStatement(n, c.expr); ok {
		fn.Interfaces = append(fn.Interfaces, statement)
	}
	called := b.calledFunction(c.expr)
	if called == nil || called.Pkg() == nil {
		return
	}
	if called.Signature().Recv() == nil {
		switch {
		case called.Pkg().Path() == graphstorePackage && slices.Contains(storeWriters, called.Name()):
			fn.StoreWrites = append(fn.StoreWrites, Selector{At: b.pos(c.expr.Pos()), Name: called.Name()})
		case projections && called.Pkg().Path() == "fmt" && called.Name() == "Sprintf":
			fn.RuntimeWrites = append(fn.RuntimeWrites, b.formattedTableWrites(c.expr)...)
		}
	}
	if guardName(called) == DecisionBlockRefusal {
		checked := false
		for _, argument := range c.expr.Args {
			ast.Inspect(argument, func(visited ast.Node) bool {
				inner, ok := visited.(*ast.CallExpr)
				if !ok || b.calledName(inner) != DecisionBlockCheck {
					return !checked
				}
				checked = true
				return false
			})
		}
		if checked {
			fn.DecisionChecks = append(fn.DecisionChecks, b.pos(c.expr.Pos()))
		}
	}
}

// poolCall reads a call of a statement method on a named type that is no interface, a method
// that takes a context.Context first as each method of a pool and a connection does (a URL's
// Query method is none).
func (b *builder) poolCall(n *node, c *ast.CallExpr) (Pool, bool) {
	selector, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr)
	if !ok {
		return Pool{}, false
	}
	selection, ok := b.pass.TypesInfo.Selections[selector]
	if !ok {
		return Pool{}, false
	}
	method, ok := selection.Obj().(*types.Func)
	if !ok || method.Signature().Recv() == nil || !slices.Contains(poolStatementMethods, method.Name()) {
		return Pool{}, false
	}
	if params := method.Signature().Params(); params.Len() == 0 || types.TypeString(params.At(0).Type(), nil) != "context.Context" {
		return Pool{}, false
	}
	recv := method.Signature().Recv().Type()
	if pointer, isPointer := recv.(*types.Pointer); isPointer {
		recv = pointer.Elem()
	}
	named, ok := recv.(*types.Named)
	if !ok || named.Obj().Pkg() == nil || types.IsInterface(named) {
		return Pool{}, false
	}
	pool := Pool{At: b.pos(c.Pos()), Receiver: named.Obj().Pkg().Path() + "." + named.Obj().Name(), Method: method.Name()}
	switch method.Name() {
	case "Begin", "BeginTx", "BeginFunc":
		pool.ReadOnly = readOnly(c)
	case "Exec", "Query", "QueryRow":
		if len(c.Args) >= 2 {
			pool.SQL = b.sql(n, c.Args[1])
		}
	}
	return pool, true
}

// sql is the statement expression names: one of n's parameters, where n is a declared function
// whose body never assigns it, or its folded text.
func (b *builder) sql(n *node, expression ast.Expr) *SQL {
	if index, ok := b.parameter(n, expression); ok && !n.assigned[index] {
		return &SQL{Param: index}
	}
	text, known := b.fold.Text(expression)
	return &SQL{Param: -1, Text: sqltext.Collapse(text), Known: known}
}

// readOnly reports whether a BeginTx call opens a read-only transaction: an argument names
// ReadOnly.
func readOnly(c *ast.CallExpr) bool {
	read := false
	for _, argument := range c.Args {
		ast.Inspect(argument, func(visited ast.Node) bool {
			if selector, ok := visited.(*ast.SelectorExpr); ok && selector.Sel.Name == "ReadOnly" {
				read = true
			}
			return !read
		})
	}
	return read
}

// markHandlers marks each function that serves a route of package api, on api's pass: a method,
// or the function literal a Recovery binding's writer factory returns.
func (b *builder) markHandlers() {
	read, ok := b.pass.ResultOf[routes.Analyzer].(*routes.Result)
	if !ok {
		return
	}
	for _, declared := range read.Declared {
		var n *node
		switch {
		case declared.Literal != nil:
			n = b.literals[declared.Literal]
		case declared.Handler != nil:
			n = b.declared[declared.Handler.Origin()]
		}
		if n != nil {
			n.handler = true
		}
	}
}

// keep decides what the summary keeps: every function that holds an effect or a call that can
// run one (a call of an interface method, through a variable or a field, or of a function that
// holds one, here or in a package the closure holds), every route handler and every check a rule
// names, and the declared function whose body holds a literal it keeps.
func (b *builder) keep() {
	for _, n := range b.nodes {
		n.live = n.effects
	}
	// What a call names beside the package's own bodies, an interface method, a variable or a
	// function of another package, is live or not from the start; only the bodies turn live as
	// the loop below goes on, so a call that is not live yet is read again through them alone.
	for _, n := range b.nodes {
		for _, c := range n.calls {
			c.live = b.callLive(c)
		}
	}
	for changed := true; changed; {
		changed = false
		for _, n := range b.nodes {
			for _, c := range n.calls {
				if !c.live && bodyLive(c) {
					c.live = true
				}
			}
			if !n.live && (slices.ContainsFunc(n.calls, func(c *call) bool { return c.live }) || slices.ContainsFunc(n.returns, b.targetLive)) {
				n.live, changed = true, true
			}
		}
	}
	for _, n := range b.nodes {
		n.recorded = n.live || n.handler || n.check
	}
	for _, n := range b.nodes {
		if n.recorded && n.declaring != nil {
			n.declaring.recorded = true
		}
	}
}

// bodyLive is whether a body of the package that c names or is passed is live: the part of
// callLive that can change while keep runs.
func bodyLive(c *call) bool {
	return c.names.node != nil && c.names.node.live ||
		slices.ContainsFunc(c.passed, func(t target) bool { return t.node != nil && t.node.live })
}

// callLive is whether c can run something a rule reads: an interface method, a variable or
// field it runs or is handed, or a function or a passed function that holds an effect or such a
// call.
func (b *builder) callLive(c *call) bool {
	return c.variable != nil || len(c.handed) > 0 || b.targetLive(c.names) || slices.ContainsFunc(c.passed, b.targetLive)
}

// targetLive is whether t can run something a rule reads.
func (b *builder) targetLive(t target) bool {
	switch {
	case t.iface != nil:
		return true
	case t.node != nil:
		return t.node.live
	case t.fn != nil && t.fn.Pkg() != nil:
		return b.live[Ref{Path: t.fn.Pkg().Path(), Name: functionName(t.fn)}]
	}
	return false
}

// record writes the summary of every function it keeps, the method sets, the stores, the
// imports and the copy lock.
func (b *builder) record() {
	for _, n := range b.nodes {
		if n.recorded {
			n.index = len(b.pkg.Functions)
			b.pkg.Functions = append(b.pkg.Functions, Function{})
		}
	}
	for _, n := range b.nodes {
		if !n.recorded {
			continue
		}
		fn := n.function
		fn.Name, fn.Receiver, fn.At = n.name, n.receiver, b.pos(n.at)
		if n.declaring != nil {
			fn.Declaring = n.declaring.index + 1
		}
		// The path walk's order is read only by the calls the summary keeps.
		walkPaths(n)
		fn.Calls = b.recordCalls(n)
		b.recordFlows(n, &fn)
		for index := range fn.Interfaces {
			fn.Interfaces[index].Method = b.str(n.interfaceMethods[index])
		}
		fn.Assigned = slices.Sorted(maps.Keys(n.assigned))
		fn.Carries = slices.Sorted(maps.Keys(n.carries))
		fn.Uses = recordUses(n.uses)
		b.pkg.Functions[n.index] = fn
	}
	b.recordTypes()
	b.recordStores()
	for _, file := range b.sources {
		for _, spec := range file.Imports {
			if path, err := strconv.Unquote(spec.Path.Value); err == nil && report.InModule(path) {
				b.pkg.Imports = append(b.pkg.Imports, Import{Path: path, At: b.pos(spec.Pos())})
			}
		}
	}
	if b.pass.Pkg.Path() == docsPackage {
		if lock, ok := b.pass.Pkg.Scope().Lookup(copyLockConstant).(*types.Const); ok && b.inSource(lock.Pos()) &&
			lock.Val().Kind() == constant.String {
			b.pkg.CopyLock = sqltext.Collapse(constant.StringVal(lock.Val()))
			b.pkg.CopyLockAt = b.pos(lock.Pos())
		}
	}
}

// recordCalls writes each call of n that can run something a rule reads, in the path walk's
// order, the calls it does not read after them.
func (b *builder) recordCalls(n *node) []Call {
	var kept []*call
	for _, c := range n.calls {
		c.index = -1
		if c.live {
			kept = append(kept, c)
		}
	}
	slices.SortStableFunc(kept, func(x, y *call) int {
		switch {
		case x.first >= 0 && y.first >= 0:
			return x.first - y.first
		case x.first >= 0:
			return -1
		case y.first >= 0:
			return 1
		}
		return 0
	})
	byFirst := map[int]int{}
	for index, c := range kept {
		c.index = index
		if c.first >= 0 {
			byFirst[c.first] = index
		}
	}
	calls := make([]Call, len(kept))
	for index, c := range kept {
		record := Call{At: b.pos(c.expr.Pos()), Flags: c.flags, Arity: len(c.expr.Args)}
		if c.first < 0 {
			record.Flags |= Unordered
		}
		record.Names, _ = b.value(c.names)
		if c.variable != nil {
			record.Var = b.str(b.varKey(c.variable)) + 1
		}
		if c.field != nil {
			record.Field = b.str(b.varKey(c.field.Origin())) + 1
		}
		if record.Names.Func == 0 && record.Names.Interface == 0 {
			record.Expr = types.ExprString(c.expr.Fun)
		}
		for at, passed := range c.passed {
			if b.targetLive(passed) {
				if value, ok := b.value(passed); ok {
					record.Passed = append(record.Passed, value)
					record.PassedAt = append(record.PassedAt, c.passedAt[at])
				}
			}
		}
		for at, handed := range c.handed {
			record.Handed = append(record.Handed, b.str(b.varKey(handed))+1)
			record.HandedAt = append(record.HandedAt, c.handedAt[at])
		}
		var before []int
		for first := range c.after.all() {
			if at, ok := byFirst[first]; ok {
				before = append(before, at)
			}
		}
		slices.Sort(before)
		record.After = runs(before)
		if b.readsArguments(c) {
			record.Flags |= ReadArgs
			for at, argument := range c.expr.Args {
				if !isString(b.pass.TypesInfo.TypeOf(argument)) {
					continue
				}
				text, known := b.fold.Text(argument)
				param := -1
				if index, ok := b.parameter(n, argument); ok && !n.assigned[index] {
					param = index
				}
				record.Args = append(record.Args, Arg{Index: at, Text: sqltext.Collapse(text), Known: known, Param: param})
			}
		}
		for at, argument := range c.expr.Args {
			typ := b.staticType(argument)
			switch {
			case typ == nil:
			case runsInside(typ):
				record.Inside = append(record.Inside, at)
			case mayHoldPool(typ):
				if index, ok := b.parameter(n, argument); ok && !n.assigned[index] {
					record.Holds = append(record.Holds, Held{Arg: at, Param: index})
				}
			}
		}
		b.recordCallFlows(c, &record)
		calls[index] = record
	}
	return calls
}

// readsArguments is whether c's string arguments may be the SQL of a statement it runs: a call of
// a function that carries one of its arguments (Function.Carries), or that is passed such a
// function, which a rule may take it to run with those arguments; a call of a method of an
// interface of the module (whose implementations a root resolves); or a call through a variable
// or field.
func (b *builder) readsArguments(c *call) bool {
	return c.variable != nil || b.moduleInterface(c.names) || len(b.carried(c.names)) > 0 ||
		slices.ContainsFunc(c.passed, func(t target) bool { return len(b.carried(t)) > 0 })
}

// isString is whether t is a string type.
func isString(t types.Type) bool {
	basic, ok := t.Underlying().(*types.Basic)
	return ok && basic.Info()&types.IsString != 0
}

// runs writes sorted, distinct indices as runs [from, to).
func runs(indices []int) []int {
	var out []int
	for _, index := range indices {
		if len(out) > 0 && out[len(out)-1] == index {
			out[len(out)-1]++
			continue
		}
		out = append(out, index, index+1)
	}
	return out
}

// value writes t as a Value: a body the summary keeps by its place in Functions, any other
// function by a Ref, an interface method by its interface and its place there. ok is false for a
// literal the summary does not keep.
func (b *builder) value(t target) (Value, bool) {
	switch {
	case t.node != nil && t.node.recorded:
		return Value{Func: t.node.index + 1}, true
	case t.node != nil && t.node.object != nil:
		return Value{Func: -(b.ref(Ref{Path: b.pkg.Path, Name: t.node.name}) + 1)}, true
	case t.fn != nil && t.fn.Pkg() != nil:
		return Value{Func: -(b.ref(Ref{Path: t.fn.Pkg().Path(), Name: functionName(t.fn)}) + 1)}, true
	case t.iface != nil:
		return b.interfaceMethod(t), true
	}
	return Value{}, false
}

// ref is the index of ref in Refs, added once.
func (b *builder) ref(ref Ref) int {
	if index, ok := b.refs[ref]; ok {
		return index
	}
	b.refs[ref] = len(b.pkg.Refs)
	b.pkg.Refs = append(b.pkg.Refs, ref)
	return b.refs[ref]
}

// str is the index of s in Strings, added once.
func (b *builder) str(s string) int {
	if index, ok := b.strs[s]; ok {
		return index
	}
	b.strs[s] = len(b.pkg.Strings)
	b.pkg.Strings = append(b.pkg.Strings, s)
	return b.strs[s]
}

// pos names p, a position in one of the package's non-test files. A file's place in Files is read
// once, through report.SiteOf, and every other position in it from its line table.
func (b *builder) pos(p token.Pos) Pos {
	file := b.pass.Fset.File(p)
	if file == nil {
		return Pos{File: -1}
	}
	index, seen := b.places[file]
	if !seen {
		index = -1
		if site, ok := report.SiteOf(b.pass, p); ok {
			if known, ok := b.files[site.Path]; ok {
				index = known
			} else {
				index = len(b.pkg.Files)
				b.files[site.Path] = index
				b.pkg.Files = append(b.pkg.Files, site.Path)
			}
		}
		b.places[file] = index
	}
	if index < 0 {
		return Pos{File: -1}
	}
	position := file.PositionFor(p, false)
	return Pos{File: index, Line: position.Line, Column: position.Column}
}

// inSource is whether p is in one of the package's non-test files.
func (b *builder) inSource(p token.Pos) bool {
	file := b.pass.Fset.File(p)
	return file != nil && strings.HasSuffix(file.Name(), ".go") && !strings.HasSuffix(file.Name(), "_test.go")
}

// interfaceMethod writes t, an interface method, as a Value of the interface it resolves at: the
// interface type it is selected on (t.via), or the one that declares it. It adds that interface to
// Interfaces once.
func (b *builder) interfaceMethod(t target) Value {
	fn, recv := t.iface, t.via
	if recv == nil {
		recv = fn.Signature().Recv().Type()
	}
	key := types.TypeString(recv, nil)
	index, ok := b.ifaces[key]
	if !ok {
		iface := Interface{Key: key}
		if named, isNamed := recv.(*types.Named); isNamed {
			iface.Name = named.Obj().Name()
			if named.Obj().Pkg() != nil {
				iface.Name = named.Obj().Pkg().Name() + "." + iface.Name
			}
		}
		if underlying, isInterface := recv.Underlying().(*types.Interface); isInterface {
			for i := range underlying.NumMethods() {
				method := underlying.Method(i)
				iface.Methods = append(iface.Methods, Method{ID: method.Id(), Sig: b.str(signature(method.Signature()))})
			}
		}
		index = len(b.pkg.Interfaces)
		b.ifaces[key] = index
		b.pkg.Interfaces = append(b.pkg.Interfaces, iface)
	}
	method := slices.IndexFunc(b.pkg.Interfaces[index].Methods, func(m Method) bool { return m.ID == fn.Id() })
	return Value{Interface: index + 1, Method: method}
}

// signature is a method's signature without its receiver and its parameters' names, as
// types.Identical compares two.
func signature(sig *types.Signature) string {
	var text strings.Builder
	tuple := func(vars *types.Tuple, variadic bool) {
		for i := range vars.Len() {
			if i > 0 {
				text.WriteString(", ")
			}
			t := vars.At(i).Type()
			if variadic && i == vars.Len()-1 {
				if slice, ok := t.(*types.Slice); ok {
					text.WriteString("...")
					t = slice.Elem()
				}
			}
			text.WriteString(types.TypeString(t, nil))
		}
	}
	text.WriteString("func(")
	tuple(sig.Params(), sig.Variadic())
	text.WriteString(")")
	if sig.Results().Len() > 0 {
		text.WriteString(" (")
		tuple(sig.Results(), false)
		text.WriteString(")")
	}
	return text.String()
}

// recordTypes writes the method set of each named type an interface method call may run a method
// of, where it holds a method a call can run something through: each package-level named type of
// the non-test files that is no interface and has no type parameter, and each instance of a
// generic named type of the module (instances).
func (b *builder) recordTypes() {
	scope := b.pass.Pkg.Scope()
	for _, name := range scope.Names() {
		typeName, ok := scope.Lookup(name).(*types.TypeName)
		if !ok || typeName.IsAlias() || !b.inSource(typeName.Pos()) {
			continue
		}
		named, ok := typeName.Type().(*types.Named)
		if !ok || named.TypeParams().Len() > 0 || types.IsInterface(named) {
			continue
		}
		b.recordType(name, named)
	}
	byName := func(pkg *types.Package) string {
		if pkg == b.pass.Pkg {
			return ""
		}
		return pkg.Name()
	}
	for _, instance := range b.instances() {
		b.recordType(types.TypeString(instance, byName), instance)
	}
}

// recordType writes named's pointer's method set as a Type called name, where it holds a method
// a call can run something through. Each method is matched by its signature as named
// instantiates it, and runs the function its generic declaration's body is.
func (b *builder) recordType(name string, named *types.Named) {
	set := types.NewMethodSet(types.NewPointer(named))
	recorded := Type{Name: name}
	runs := false
	for selection := range set.Methods() {
		method, ok := selection.Obj().(*types.Func)
		if !ok {
			continue
		}
		if origin := method.Origin(); origin.Pkg() == b.pass.Pkg && !b.inSource(origin.Pos()) {
			// A method a test file declares is no method of the program.
			continue
		}
		entry := Method{ID: method.Id(), Sig: b.str(signature(method.Signature()))}
		if t := b.targetOf(method); t.iface == nil && b.targetLive(t) {
			if value, ok := b.value(t); ok {
				entry.Func = value.Func
				runs = true
			}
		}
		recorded.Methods = append(recorded.Methods, entry)
	}
	if runs {
		b.pkg.Types = append(b.pkg.Types, recorded)
	}
}

// instances is each instance of a generic named type of the module that is no interface and that
// an expression of the package's non-test files holds, as itself or as its pointer, sorted by
// types.TypeString: a generic declaration has a method set an interface can hold only once it is
// instantiated, so the instances the source makes are its candidates for an interface call.
func (b *builder) instances() []*types.Named {
	found := map[string]*types.Named{}
	for expression, held := range b.pass.TypesInfo.Types {
		if !b.inSource(expression.Pos()) {
			continue
		}
		t := held.Type
		if pointer, ok := t.(*types.Pointer); ok {
			t = pointer.Elem()
		}
		named, ok := t.(*types.Named)
		if !ok || named.TypeArgs().Len() == 0 || types.IsInterface(named) || named.Obj().Pkg() == nil || !report.InModule(named.Obj().Pkg().Path()) {
			continue
		}
		found[types.TypeString(named, nil)] = named
	}
	instances := make([]*types.Named, 0, len(found))
	for _, key := range slices.Sorted(maps.Keys(found)) {
		instances = append(instances, found[key])
	}
	return instances
}

// recordStores writes each function the non-test files store in a variable or a struct field:
// assigned, declared with one, or written into a composite literal; and each call a body stores
// the result of in a variable or field of a function type.
func (b *builder) recordStores() {
	stored := map[string][]Value{}
	calls := map[string][]CallRef{}
	var keys []string
	store := func(target types.Object, value ast.Expr) {
		variable, ok := target.(*types.Var)
		if !ok {
			return
		}
		var values []Value
		for _, t := range b.functionValue(value) {
			if b.targetLive(t) {
				if v, ok := b.value(t); ok {
					values = append(values, v)
				}
			}
		}
		var called []CallRef
		if inner, ok := ast.Unparen(value).(*ast.CallExpr); ok && isFunction(variable.Type()) {
			if c := b.callOf[inner]; c != nil && c.index >= 0 && c.node.recorded {
				called = append(called, CallRef{Func: c.node.index + 1, Call: c.index})
			}
		}
		if len(values) == 0 && len(called) == 0 {
			return
		}
		key := b.varKey(variable.Origin())
		if _, held := stored[key]; !held {
			keys = append(keys, key)
		}
		stored[key] = append(stored[key], values...)
		calls[key] = append(calls[key], called...)
	}
	info := b.pass.TypesInfo
	for _, file := range b.sources {
		ast.Inspect(file, func(visited ast.Node) bool {
			switch n := visited.(type) {
			case *ast.AssignStmt:
				if len(n.Lhs) != len(n.Rhs) {
					break
				}
				for index, value := range n.Rhs {
					switch target := ast.Unparen(n.Lhs[index]).(type) {
					case *ast.Ident:
						store(info.ObjectOf(target), value)
					case *ast.SelectorExpr:
						if selection, ok := info.Selections[target]; ok {
							store(selection.Obj(), value)
						} else {
							store(info.Uses[target.Sel], value)
						}
					}
				}
			case *ast.ValueSpec:
				for index, value := range n.Values {
					if index < len(n.Names) {
						store(info.Defs[n.Names[index]], value)
					}
				}
			case *ast.KeyValueExpr:
				if key, ok := n.Key.(*ast.Ident); ok {
					store(info.Uses[key], n.Value)
				}
			}
			return true
		})
	}
	slices.Sort(keys)
	for _, key := range keys {
		b.pkg.Stores = append(b.pkg.Stores, Store{Var: b.str(key), Values: stored[key], Calls: calls[key]})
	}
}

// varKey names a variable or a struct field the same way in every pass that can name it: a
// package-level variable by its package's path and its name, a field of a package-level named
// type (or of a package-level variable of a struct type) by that name and the fields that lead
// to it, any other through objectpath; and a variable no other package can name (a local, a field
// of a local type) by its package and its place.
func (b *builder) varKey(v *types.Var) string {
	if v.Pkg() == nil {
		return v.Name()
	}
	path := v.Pkg().Path()
	if v.Parent() == v.Pkg().Scope() {
		return path + "." + v.Name()
	}
	if v.IsField() {
		if name, ok := b.fieldNames(v.Pkg())[v]; ok {
			return path + "." + name
		}
	}
	if encoded, err := b.encoder.For(v); err == nil {
		return path + "#" + string(encoded)
	}
	if p := b.pos(v.Pos()); p.File >= 0 && v.Pkg() == b.pass.Pkg {
		return fmt.Sprintf("%s@%s:%d:%d.%s", path, b.pkg.Files[p.File], p.Line, p.Column, v.Name())
	}
	return path + "@" + v.Name()
}

// fieldNames names each field of pkg's package-level named struct types, and of its package-level
// variables of a struct type, by the name of the type or variable and the fields that lead to it
// through struct types that are no named types.
func (b *builder) fieldNames(pkg *types.Package) map[*types.Var]string {
	if names, ok := b.fields[pkg]; ok {
		return names
	}
	names := map[*types.Var]string{}
	var walk func(t types.Type, prefix string)
	walk = func(t types.Type, prefix string) {
		structure, ok := t.(*types.Struct)
		if !ok {
			return
		}
		for field := range structure.Fields() {
			name := prefix + "." + field.Name()
			if _, held := names[field]; !held {
				names[field] = name
			}
			walk(field.Type(), name)
		}
	}
	scope := pkg.Scope()
	for _, name := range scope.Names() {
		switch object := scope.Lookup(name).(type) {
		case *types.TypeName:
			if named, ok := object.Type().(*types.Named); ok && !object.IsAlias() {
				walk(named.Underlying(), name)
			}
		case *types.Var:
			walk(object.Type(), name)
		}
	}
	b.fields[pkg] = names
	return names
}
