package program

import (
	"cmp"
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
	"golang.org/x/tools/refactor/satisfy"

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
	// CodePackage is the package that declares each API code (Package.Codes), whose type Code a
	// refusal's code is.
	CodePackage = report.ModulePath + "/internal/dispatch/api/apicode"
)

// AccessPredicates are the functions that decide whether a caller reads a project, each named as
// a Func's Name names it: a write answers their false as not found, so the capability census reads
// a call of one as a refusal (CallsAccess), and the summaries keep each function that calls one.
var AccessPredicates = []string{"access.CredentialCovers", "api.viewerReads"}

// readMethods are the methods that read the stored rows on a receiver that holds them, which the
// capability census tells by the receiver's type (ReadsRows).
var readMethods = []string{"Query", "QueryRow", "SendBatch"}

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
var poolStatementMethods = []string{"Begin", "BeginCurrent", "BeginFunc", "BeginTx", "CopyFrom", "Exec", "Query", "QueryRow", "SendBatch"}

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
	keyer    *Keyer
	writers  map[*types.TypeName]bool
	// unkept is what each function of the closure no summary keeps runs outside the module
	// (Package.Unkept), and reached what each function of the package does (reaches).
	unkept  map[Ref][]outsideRef
	reached map[*node][]outsideRef
	// initial is the package's initialization (declareInit), nil where it makes no call.
	initial *node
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
	object    *types.Func  // nil for a literal
	lit       *ast.FuncLit // nil for a declared function
	body      *ast.BlockStmt
	at        token.Pos
	name      string // a declared function's Function.Name
	receiver  string
	declaring *node // a literal's declared function; nil for a literal of a package-level declaration
	ordinal   int   // a literal's Function.Ordinal
	// within is a literal's holder, the function whose own body holds it (Function.Within), and
	// goes whether a go statement of that body holds it; sig is the function's signature.
	within *node
	goes   bool
	sig    *types.Signature
	calls  []*call
	// parents is the parent of each syntax node of body, its literals' included (parentsOf).
	parents map[ast.Node]ast.Node
	// assigned is each parameter of a declared function its body assigns or takes the address of
	// (Function.Assigned), and uses how it uses each of its parameters of a function type.
	assigned map[int]bool
	uses     []parameterUse
	// carries is each parameter whose value may be the SQL of a statement the body sends
	// (Function.Carries).
	carries map[int]bool
	// interfaceMethods is the method of each of function.Interfaces, which record names in Strings.
	interfaceMethods []string
	// census is each of function.Census, and unwraps function.Unwraps, before record names them in
	// Strings; leaves each of its LeavesError sites likewise, statuses each of its WritesStatus
	// sites, returns function.Returns and funcReturns function.FuncReturns.
	census      []censusSite
	unwraps     string
	leaves      []leaveSite
	statuses    []StatusSite
	returns     []Returns
	funcReturns []Returns
	// sink is the body as Sink reads it (readStatus), and assigns the package-level variables the
	// body changes (Function.Assigns); keeping is the body as the carry rule reads it, for a body
	// the summary keeps (kept.go).
	sink    *Sink
	assigns []*types.Var
	keeping *Keeping
	// effects is whether the body holds an effect a rule reads, changes a package-level variable,
	// or returns an error or a code the capability census follows (an origin other than nil and
	// unread); handler and check whether it serves a route or is one of the checks a rule names;
	// live whether it holds an effect or a call that can run one; recorded whether the summary
	// keeps it, and index its place there.
	effects, handler, check, live, recorded bool
	index                                   int
	function                                Function
}

// call is one call of a function's own body.
type call struct {
	expr     *ast.CallExpr
	flags    Flags
	first    int    // the order the path walk first reads it in; -1 where it reads it not
	after    bitset // the first of each call that can come before it
	names    target
	variable *types.Var
	passed   []target
	passedAt []int
	// handed is each variable or field of a function type the call is passed, and handedAt the
	// argument that passes each; field the struct field a method call selects its receiver from.
	// throughValue marks a call through a func value no function, variable or field names: the
	// value a call or a conversion gives (f(x)(y)), an element of an element, what a type
	// assertion answers, or what a pointer holds where the pointer is no one variable.
	handed       []*types.Var
	handedAt     []int
	field        *types.Var
	throughValue bool
	// ranges is, for a range statement's call of the func value it ranges over (RangeCall), the
	// statement; nil for any other call.
	ranges *ast.RangeStmt
	live   bool
	index  int // its place in the function's recorded Calls
}

// target is a function a call names or a value is: one of the package's bodies, a function of
// another package (or one of this package's that has no body), or an interface method. within is,
// for an interface method, the named interface the call's operand has where that differs from the
// interface that declares the method, which it embeds: only a type implementing within runs it.
type target struct {
	node   *node
	fn     *types.Func
	iface  *types.Func
	within *types.Named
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
		keyer:    NewKeyer(),
		writers:  map[*types.TypeName]bool{},
		unkept:   unkeptIn(closure),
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
		live := carriedLive(pkg)
		for index := range pkg.Functions {
			fn := &pkg.Functions[index]
			if fn.Name == "" {
				continue
			}
			ref := Ref{Path: pkg.Path, Name: fn.Name}
			b.live[ref] = live[index]
			if len(fn.Carries) > 0 {
				b.carriers[ref] = fn.Carries
			}
		}
	}
	b.declare()
	b.pkg.Declared = len(b.nodes)
	b.declareInit()
	first := slices.MinFunc(b.sources, func(x, y *ast.File) int {
		return strings.Compare(pass.Fset.File(x.Pos()).Name(), pass.Fset.File(y.Pos()).Name())
	})
	b.pkg.Clause = b.pos(first.Package)
	for _, n := range b.nodes {
		n.assigned = b.assignedParameters(n)
	}
	for _, n := range b.nodes {
		b.collectCalls(n)
		if n == b.initial {
			// The initialization has no effect of its own, but its calls' arguments are read as any
			// body's are (recordCalls).
			n.sink = NewSink(b.pass.TypesInfo, n.body, n.sig)
			n.sink.ReadBodies(b.bodyOf)
		} else {
			b.readEffects(n)
		}
		n.uses = b.parameterUses(n)
	}
	b.markCarriers()
	b.markHandlers()
	b.keep()
	b.record()
	b.recordBodies()
	return b.pkg
}

// Holds is whether fn holds a call or an effect: whether a call of it can run something a rule
// reads, so a summary that carries fn keeps each call of it.
func Holds(fn *Function) bool {
	return len(fn.Calls) > 0 || len(fn.Statements) > 0 || len(fn.Pools) > 0 || len(fn.Interfaces) > 0 || len(fn.RawQueries) > 0 ||
		len(fn.Builds) > 0 || len(fn.Projections) > 0 || len(fn.RuntimeWrites) > 0 || len(fn.StoreWrites) > 0 ||
		len(fn.DecisionChecks) > 0 || len(fn.Census) > 0 || fn.Shape&TakesCode != 0
}

// carriedLive is, for each function of pkg, a summary the closure carries, whether a call of it can
// run something a rule reads: it holds a call or an effect, it returns a func value that is no nil
// and no value the census cannot follow (FuncReturns), which a caller's read of the call's result
// follows into, as the summary of its own package counts it (readEffects), it writes a parameter
// into a variable or a field (a Store's Params), whose calls the census follows the parameter at
// (storedParamHolder), or it holds a literal that can, which the census walks with it, one of a go
// statement among them.
func carriedLive(pkg *Package) []bool {
	live := make([]bool, len(pkg.Functions))
	for index := range pkg.Functions {
		fn := &pkg.Functions[index]
		live[index] = Holds(fn) || slices.ContainsFunc(fn.FuncReturns, func(each Returned) bool {
			return slices.ContainsFunc(each.From, func(read Read) bool { return read.Kind != ReadNil && read.Kind != ReadUnread })
		})
	}
	for _, store := range pkg.Stores {
		for _, param := range store.Params {
			if param.Func > 0 && param.Func <= len(live) {
				live[param.Func-1] = true
			}
		}
	}
	// A literal comes after its holder, so one pass from the last carries each literal's
	// liveness up its holders.
	for index := len(pkg.Functions) - 1; index >= 0; index-- {
		fn := &pkg.Functions[index]
		if live[index] && fn.Within > 0 && fn.Within <= len(live) {
			live[fn.Within-1] = true
		}
	}
	return live
}

// declare adds a node for every function and method with a body and every function literal of
// the non-test files, a literal after the declaration that holds it, and numbers the literals
// (Function.Ordinal).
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
				n := &node{object: object, body: decl.Body, at: decl.Pos(), name: functionName(object), receiver: receiverOf(decl), sig: object.Signature()}
				b.nodes = append(b.nodes, n)
				b.declared[object] = n
				b.addLiterals(decl.Body, n)
			}
		}
	}
	b.numberLiterals()
}

// numberLiterals gives each literal its Function.Ordinal, counting them in the order addLiterals
// adds them, the source's, an outer literal before those inside it.
func (b *builder) numberLiterals() {
	inFunction := map[*node]int{}
	inFile := map[*token.File]int{}
	for _, n := range b.nodes {
		switch {
		case n.lit == nil:
		case n.declaring != nil:
			inFunction[n.declaring]++
			n.ordinal = inFunction[n.declaring]
		default:
			file := b.pass.Fset.File(n.at)
			inFile[file]++
			n.ordinal = inFile[file]
		}
	}
}

// declareInit adds the package's initialization as one more node, after the bodies Declared
// counts: the calls each package-level variable's value makes outside a function literal, which
// run once as the package initializes, so a function only such a call names has a caller. It is
// named init, as Go's init functions are, and holds no effect, store or literal of its own: the
// package-level declarations' are read as they always are.
func (b *builder) declareInit() {
	var calls []ast.Stmt
	var at token.Pos
	for _, file := range b.sources {
		for _, declared := range file.Decls {
			general, ok := declared.(*ast.GenDecl)
			if !ok || general.Tok != token.VAR {
				continue
			}
			ast.Inspect(general, func(visited ast.Node) bool {
				switch x := visited.(type) {
				case *ast.FuncLit:
					return false
				case *ast.CallExpr:
					if !at.IsValid() {
						at = general.TokPos
					}
					calls = append(calls, &ast.ExprStmt{X: x})
					return false
				}
				return true
			})
		}
	}
	if len(calls) == 0 {
		return
	}
	// The body's braces both stand at the first such declaration's var keyword, where no variable
	// is declared, so the readings that tell a body's own locals by position find none in it.
	b.initial = &node{body: &ast.BlockStmt{Lbrace: at, List: calls, Rbrace: at}, at: at, name: "init", sig: types.NewSignatureType(nil, nil, nil, nil, nil, false)}
	b.nodes = append(b.nodes, b.initial)
}

// addLiterals adds a node for every function literal under root, which declaring's body holds: each
// with its holder, the literal or declaring whose own body holds it, and whether a go statement of
// that body holds it.
func (b *builder) addLiterals(root ast.Node, declaring *node) {
	var visit func(root ast.Node, within *node, goes bool)
	visit = func(root ast.Node, within *node, goes bool) {
		ast.Inspect(root, func(visited ast.Node) bool {
			switch x := visited.(type) {
			case *ast.FuncLit:
				n := &node{lit: x, body: x.Body, at: x.Pos(), declaring: declaring, within: within, goes: goes}
				n.sig, _ = b.pass.TypesInfo.TypeOf(x).(*types.Signature)
				b.nodes = append(b.nodes, n)
				b.literals[x] = n
				visit(x.Body, n, false)
				return false
			case *ast.GoStmt:
				visit(x.Call, within, true)
				return false
			}
			return true
		})
	}
	visit(root, declaring, false)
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

// collectCalls reads every call of n's own body, a go or a defer statement's marked and each call
// in os.Exit's arguments, and what each names and is passed.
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
				c := &call{expr: x, flags: flags, first: -1}
				b.resolveCall(n, c)
				n.calls = append(n.calls, c)
				if b.callsExit(x) {
					for _, argument := range x.Args {
						visit(argument, flags|InExit)
					}
					return false
				}
			case *ast.RangeStmt:
				if made := RangeCall(b.pass.TypesInfo, x); made != nil {
					c := &call{expr: made, flags: flags, first: -1, ranges: x}
					b.resolveCall(n, c)
					n.calls = append(n.calls, c)
				}
			}
			return true
		})
	}
	visit(n.body, 0)
}

// RangeCall is the call a range statement over a func value makes of that value, as a call
// through it with the loop body as its yield, which runs only what the body's own function runs:
// one argument, which its syntax holds none of, and its place the range keyword (Call.At); nil
// where the statement ranges over any other value.
func RangeCall(info *types.Info, x *ast.RangeStmt) *ast.CallExpr {
	if !isFuncType(info.TypeOf(x.X)) {
		return nil
	}
	return &ast.CallExpr{Fun: x.X, Lparen: x.X.End(), Rparen: x.X.End()}
}

// callsExit reports whether c calls os.Exit.
func (b *builder) callsExit(c *ast.CallExpr) bool {
	selector, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	fn, ok := b.pass.TypesInfo.Uses[selector.Sel].(*types.Func)
	return ok && fn.Pkg() != nil && fn.Pkg().Path() == "os" && fn.Name() == "Exit"
}

// resolveCall reads what c, a call of n's, names, as the type checker says: a function or method,
// a variable or field it runs, the variable or field of a sync/atomic.Pointer whose pointee it
// runs (Sink.pointees), or a literal it calls in place; each function passed to it, and each
// variable or field of a function type it is handed; and the struct field a method call's receiver
// is.
func (b *builder) resolveCall(n *node, c *call) {
	info := b.pass.TypesInfo
	fun := withoutInstance(c.expr.Fun)
	var object types.Object
	var operand types.Type
	switch f := fun.(type) {
	case *ast.FuncLit:
		if lit := b.literals[f]; lit != nil {
			c.names = target{node: lit}
		}
	case *ast.Ident:
		object = info.Uses[f]
	case *ast.SelectorExpr:
		if selection, ok := info.Selections[f]; ok {
			object = selection.Obj()
			if selection.Kind() == types.MethodVal {
				c.field = b.fieldOf(f.X)
				operand = selection.Recv()
			}
		} else {
			object = info.Uses[f.Sel]
		}
	case *ast.StarExpr:
		if origins := NewSink(info, n.body, n.sig).pointees(f.X, map[*types.Var]bool{}); len(origins) == 1 && origins[0].Kind == ReadStored {
			object = origins[0].Var
		}
	}
	switch object := object.(type) {
	case *types.Func:
		c.names = b.targetOf(object).through(operand)
	case *types.Var:
		c.variable = object.Origin()
	case nil:
		if value, ok := info.Types[c.expr.Fun]; ok && value.IsValue() && c.names == (target{}) {
			c.throughValue = true
		}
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

// through is t with the interface operand, a selected method's receiver, has: an interface method
// read where operand is a named interface other than the one that declares it, or an instance of
// it.
func (t target) through(operand types.Type) target {
	if t.iface == nil || operand == nil {
		return t
	}
	named, ok := types.Unalias(operand).(*types.Named)
	if !ok || !types.IsInterface(named) || types.Identical(named.Origin(), t.iface.Signature().Recv().Type()) {
		return t
	}
	t.within = named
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
				return []target{b.targetOf(fn).through(selection.Recv())}
			}
		} else if fn, ok := info.Uses[v.Sel].(*types.Func); ok {
			return []target{b.targetOf(fn)}
		}
	}
	return nil
}

// calledFunction is the function or method call names, as the type information resolves its
// function expression, instantiated or not; nil for a call through a value, a conversion or a
// builtin.
func (b *builder) calledFunction(c *ast.CallExpr) *types.Func {
	var object types.Object
	switch fun := withoutInstance(c.Fun).(type) {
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

// onceRuns is f where value is a call of sync.OnceFunc, sync.OnceValue or sync.OnceValues of f,
// whose result runs f; nil for any other value.
func (b *builder) onceRuns(value ast.Expr) ast.Expr {
	call, ok := ast.Unparen(value).(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return nil
	}
	fn := b.calledFunction(call)
	if fn == nil || fn.Pkg() == nil || fn.Pkg().Path() != "sync" {
		return nil
	}
	switch fn.Name() {
	case "OnceFunc", "OnceValue", "OnceValues":
		return call.Args[0]
	}
	return nil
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
	ast.Inspect(n.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.SelectorExpr:
			if selection, ok := b.pass.TypesInfo.Selections[x]; ok && selection.Obj().Pkg() != nil &&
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
	b.readCensus(n)
	b.readLeaves(n)
	b.readStatus(n)
	// An error read off a field is followed too: the capability census reads package api's fields.
	followed := func(each Returns) bool {
		return slices.ContainsFunc(each.From, func(origin Origin) bool {
			return origin.Kind != ReadNil && (origin.Kind != ReadUnread || origin.Var != nil)
		})
	}
	n.effects = Holds(fn) || len(n.census) > 0 || len(n.leaves) > 0 || len(n.statuses) > 0 || len(n.assigns) > 0 ||
		slices.ContainsFunc(n.returns, followed) || slices.ContainsFunc(n.funcReturns, followed)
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
	case "Begin", "BeginCurrent", "BeginTx", "BeginFunc":
		pool.ReadOnly = readOnly(c)
	case "Exec", "Query", "QueryRow":
		if len(c.Args) >= 2 {
			pool.SQL = b.sql(n, c.Args[1])
		}
	}
	return pool, true
}

// sql is the statement expression names: one of n's parameters, where n is a declared function
// whose body never assigns it, or its folded text, with the constants it may hold where the fold
// cannot read it.
func (b *builder) sql(n *node, expression ast.Expr) *SQL {
	if index, ok := b.parameter(n, expression); ok && !n.assigned[index] {
		return &SQL{Param: index}
	}
	text, known := b.fold.Text(expression)
	texts, vars := b.constantTexts(n, expression)
	return &SQL{Param: -1, Text: sqltext.Collapse(text), Known: known, Texts: texts, TextVars: vars}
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

// markHandlers marks each method that serves a route of package api, on api's pass.
func (b *builder) markHandlers() {
	read, ok := b.pass.ResultOf[routes.Analyzer].(*routes.Result)
	if !ok {
		return
	}
	for _, declared := range read.Declared {
		if declared.Handler == nil {
			continue
		}
		if n := b.declared[declared.Handler.Origin()]; n != nil {
			n.handler = true
		}
	}
}

// keep decides what the summary keeps: every function that holds an effect or a call that can
// run one (a call of an interface method, through a variable or a field, or of a function that
// holds one, here or in a package the closure holds), or a literal that can (which the census
// walks with it, one of a go statement among them), every route handler and every check a rule
// names, and the functions whose bodies hold a literal it keeps.
func (b *builder) keep() {
	for _, n := range b.nodes {
		n.live = n.effects
	}
	for _, n := range b.nodes {
		if holder := b.storedParamHolder(n); holder != nil {
			n.live, holder.live = true, true
		}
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
			if !n.live && slices.ContainsFunc(n.calls, func(c *call) bool { return c.live }) {
				n.live, changed = true, true
			}
			if n.live && n.within != nil && !n.within.live {
				n.within.live, changed = true, true
			}
		}
	}
	for _, n := range b.nodes {
		n.recorded = n.live || n.handler || n.check
	}
	for _, n := range b.nodes {
		if !n.recorded {
			continue
		}
		if n.declaring != nil {
			n.declaring.recorded = true
		}
		for holder := n.within; holder != nil && !holder.recorded; holder = holder.within {
			holder.recorded = true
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
// field it runs or is handed, a func value no function, variable or field names, a function or a
// passed function that holds an effect or such a call, or a method whose hooks run functions of
// the module (hookErrors).
func (b *builder) callLive(c *call) bool {
	return c.variable != nil || c.throughValue || len(c.handed) > 0 || b.targetLive(c.names) || slices.ContainsFunc(c.passed, b.targetLive) ||
		hooked(b.pass.TypesInfo, c.expr)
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
	// Every kept call is indexed before any read is written, since a read of a function's local
	// can name the call of a literal it holds (reads).
	kept := map[*node][]*call{}
	for _, n := range b.nodes {
		if n.recorded {
			// The path walk's order is read only by the calls the summary keeps.
			walkPaths(n)
			kept[n] = b.indexCalls(n)
		}
	}
	for _, n := range b.nodes {
		if !n.recorded {
			continue
		}
		fn := n.function
		fn.Name, fn.Receiver, fn.At, fn.Ordinal = n.name, n.receiver, b.pos(n.at), n.ordinal
		if n.declaring != nil {
			fn.Declaring = n.declaring.index + 1
		}
		if n.within != nil {
			fn.Within = n.within.index + 1
		}
		fn.Goes = n.goes
		if n.sig != nil {
			fn.Signed, fn.CarriesOut = true, CarriesOut(n.sig, b.pass.Pkg)
			if n.sig.Variadic() {
				fn.Variadic = n.sig.Params().Len()
			}
		}
		fn.Census = b.recordLeaves(n, b.recordCensus(n))
		if n.unwraps != "" {
			fn.Unwraps = b.str(n.unwraps) + 1
		}
		owner, outer := b.keptOwner(n)
		n.keeping = ReadKeeping(b.pass.TypesInfo, n.body, n.sig, owner, outer)
		fn.Calls = b.recordCalls(n, kept[n])
		for _, each := range n.keeping.Rewrites {
			fn.Rewrites = append(fn.Rewrites, Rewrite{At: b.pos(each.At), How: each.How, Name: each.Name, Defer: each.Defer, Ordinal: each.Ordinal})
		}
		for _, each := range n.keeping.Derives {
			fn.Derives = append(fn.Derives, Selector{At: b.pos(each.At), Name: each.Name})
		}
		fn.Census, fn.Returns = b.recordStatus(n, fn.Census)
		for _, each := range n.funcReturns {
			fn.FuncReturns = append(fn.FuncReturns, Returned{Result: each.Result, From: b.reads(n, each.From)})
		}
		fn.RowStatements = b.recordRowStatements(n)
		for _, variable := range n.assigns {
			fn.Assigns = append(fn.Assigns, b.str(objectName(variable)))
		}
		for index := range fn.Interfaces {
			fn.Interfaces[index].Method = b.str(n.interfaceMethods[index])
		}
		fn.Assigned = slices.Sorted(maps.Keys(n.assigned))
		fn.Carries = slices.Sorted(maps.Keys(n.carries))
		fn.Uses = recordUses(n.uses)
		if n.lit != nil && n.within != nil && n.within.recorded {
			fn.Value = recordValue(b.valueUses(n.within, n.lit, 0))
		}
		fn.Results = b.recordResults(n)
		fn.Outside = b.recordOutside(n)
		b.pkg.Functions[n.index] = fn
	}
	b.recordUnkept()
	b.recordTypes()
	b.recordStores()
	b.recordConversions()
	b.recordConverted()
	b.recordSentinels()
	b.recordContexts()
	b.recordRows()
	b.recordTexts()
	b.recordAssignedVars()
	b.recordFieldsAndMaps()
	b.recordCalledExported()
	for _, file := range b.sources {
		for _, spec := range file.Imports {
			if path, err := strconv.Unquote(spec.Path.Value); err == nil && report.InModule(path) {
				b.pkg.Imports = append(b.pkg.Imports, Import{Path: path, At: b.pos(spec.Pos())})
			}
		}
	}
	b.recordCodes()
	if b.pass.Pkg.Path() == docsPackage {
		if lock, ok := b.pass.Pkg.Scope().Lookup(copyLockConstant).(*types.Const); ok && b.inSource(lock.Pos()) &&
			lock.Val().Kind() == constant.String {
			b.pkg.CopyLock = sqltext.Collapse(constant.StringVal(lock.Val()))
			b.pkg.CopyLockAt = b.pos(lock.Pos())
		}
	}
}

// recordRowStatements is function.RowStatements: each statement of n's QueryRows that a stop can
// pin (Sink.RowStatements).
func (b *builder) recordRowStatements(n *node) []RowStatement {
	if n.sink == nil {
		return nil
	}
	var statements []RowStatement
	for _, each := range n.sink.RowStatements() {
		statements = append(statements, RowStatement{Hash: b.str(each.Hash), Insert: b.str(each.Insert), OneRow: each.OneRow})
	}
	return statements
}

// indexCalls gives each call of n that can run something a rule reads its place in the path
// walk's order, the calls it does not read after them, and -1 to every other call; it answers the
// calls it keeps in that order.
func (b *builder) indexCalls(n *node) []*call {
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
	for index, c := range kept {
		c.index = index
	}
	return kept
}

// recordCalls writes each call of n indexCalls keeps, in its order.
func (b *builder) recordCalls(n *node, kept []*call) []Call {
	byFirst := map[int]int{}
	for index, c := range kept {
		if c.first >= 0 {
			byFirst[c.first] = index
		}
	}
	calls := make([]Call, len(kept))
	for index, c := range kept {
		record := Call{At: b.pos(c.expr.Pos()), Flags: c.flags, Arity: len(c.expr.Args), Kept: b.kept(n.keeping.Calls[c.expr])}
		if c.ranges != nil {
			record.At, record.Arity = b.pos(c.ranges.Range), 1
			record.Funcs = append(record.Funcs, ArgFrom{Index: 0, From: []Read{{Kind: ReadInert, Name: b.str("")}}})
		}
		if c.first < 0 {
			record.Flags |= Unordered
		}
		record.Names, _ = b.value(c.names)
		if origin := ResultOrigin(b.pass.TypesInfo, n.body, c.expr); origin != nil {
			record.From, record.Reads = b.pos(origin.Pos()), true
		}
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
		record.Hooks = b.hooksOf(c.expr)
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
				texts, vars := b.constantTexts(n, argument)
				record.Args = append(record.Args, Arg{Index: at, Text: sqltext.Collapse(text), Known: known, Texts: texts, TextVars: vars, Param: param})
			}
		}
		if n.sink != nil {
			record.InertVariadic, record.ForwardsVariadic = n.sink.InertVariadic(c.expr)
		}
		for at, argument := range c.expr.Args {
			typ := b.staticType(argument)
			if pgxType(b.pass.TypesInfo.TypeOf(argument), "Row") && n.sink != nil {
				switch read, always, param, hash := n.sink.RowOrigin(argument); {
				case always:
					record.Rows = append(record.Rows, Held{Arg: at, Param: -2})
				case read:
					record.Rows = append(record.Rows, Held{Arg: at, Param: -1, Statement: b.str(hash)})
				case param >= 0:
					record.Rows = append(record.Rows, Held{Arg: at, Param: param})
				}
			}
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
		if signature, ok := callSignature(b.pass.TypesInfo, c.expr); ok && n.sink != nil {
			params := signature.Params()
			inner := n.sink.Spread(c.expr)
			for at, argument := range c.expr.Args {
				var param types.Type
				switch {
				case signature.Variadic() && at >= params.Len()-1 && c.expr.Ellipsis.IsValid():
					elem := params.At(params.Len() - 1).Type().(*types.Slice).Elem()
					if _, isFunc := elem.Underlying().(*types.Signature); isFunc {
						record.Funcs = append(record.Funcs, ArgFrom{Index: at, From: b.reads(n, n.sink.SpreadFuncs(argument))})
					}
				case signature.Variadic() && at >= params.Len()-1:
					param = params.At(params.Len() - 1).Type().(*types.Slice).Elem()
				case at < params.Len():
					param = params.At(at).Type()
				}
				if param == nil {
					continue
				}
				if types.Identical(param, errorType) && inner == nil {
					record.Errors = append(record.Errors, ArgFrom{Index: at, From: b.reads(n, n.sink.Origins(argument))})
				}
				if _, isFunc := param.Underlying().(*types.Signature); isFunc {
					record.Funcs = append(record.Funcs, ArgFrom{Index: at, From: b.reads(n, n.sink.FuncOrigins(argument))})
				}
			}
			if inner != nil {
				for at := range params.Len() {
					if types.Identical(params.At(at).Type(), errorType) {
						record.Errors = append(record.Errors, ArgFrom{Index: at, From: b.reads(n, n.sink.ResultOrigins(inner, at))})
					}
				}
			}
			if receiver := FuncReceiver(b.pass.TypesInfo, c.expr); receiver != nil {
				record.Funcs = append(record.Funcs, ArgFrom{Index: -1, From: b.reads(n, n.sink.FuncOrigins(receiver))})
			}
			if b.calledFunction(c.expr) == nil {
				record.Through = b.reads(n, n.sink.FuncOrigins(c.expr.Fun))
				record.Arguments = b.reads(n, n.sink.passed(c.expr, map[*types.Var]bool{}))
			}
		}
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
		return b.interfaceMethod(t.iface, t.within), true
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

// hooksOf is each hook of c, a call of a method hookErrors names, as the call records it
// (Call.Hooks), in hookErrors' order: the key of the field of the receiver's struct that holds
// it, or the method of the interface of the method's own package; Unread where the receiver's
// type has no such field or the package no such method. None for any other call.
func (b *builder) hooksOf(c *ast.CallExpr) []CallHook {
	fn := calledFunc(b.pass.TypesInfo, c)
	if fn == nil || len(hookErrors[fn.FullName()]) == 0 {
		return nil
	}
	recv := fn.Signature().Recv().Type()
	if pointer, ok := recv.(*types.Pointer); ok {
		recv = pointer.Elem()
	}
	structure, _ := recv.Underlying().(*types.Struct)
	var records []CallHook
	for _, hook := range hookErrors[fn.FullName()] {
		record := CallHook{Result: hook.Result, Unread: true}
		switch {
		case hook.Field != "" && structure != nil:
			for index := range structure.NumFields() {
				if field := structure.Field(index); field.Name() == hook.Field {
					record.Var, record.Unread = b.str(b.varKey(field.Origin()))+1, false
				}
			}
		case hook.Interface != "":
			if named, ok := fn.Pkg().Scope().Lookup(hook.Interface).(*types.TypeName); ok {
				if selection := types.NewMethodSet(named.Type()).Lookup(fn.Pkg(), hook.Method); selection != nil {
					if method, ok := selection.Obj().(*types.Func); ok {
						record.Names, record.Unread = b.interfaceMethod(method, nil), false
					}
				}
			}
		}
		records = append(records, record)
	}
	return records
}

// interfaceMethod writes the interface method fn as a Value, adding its interface to Interfaces
// once for each interface within, an embedding one the call's operand has, nil for none.
func (b *builder) interfaceMethod(fn *types.Func, within *types.Named) Value {
	index := b.interfaceIndex(fn.Signature().Recv().Type(), within)
	method := slices.IndexFunc(b.pkg.Interfaces[index].Methods, func(m Method) bool { return m.ID == fn.Id() })
	return Value{Interface: index + 1, Method: method}
}

// interfaceIndex is the place in Interfaces of the interface recv, read within within (nil for
// none), added once.
func (b *builder) interfaceIndex(recv types.Type, within *types.Named) int {
	key := types.TypeString(recv, nil)
	set := recv.Underlying()
	withinKey := ""
	if within != nil {
		withinKey, set = types.TypeString(within, nil), within.Underlying()
	}
	index, ok := b.ifaces[key+"\x00"+withinKey]
	if !ok {
		iface := Interface{Key: key, Within: withinKey}
		if named, isNamed := recv.(*types.Named); isNamed {
			iface.Name = named.Obj().Name()
			if named.Obj().Pkg() != nil {
				iface.Name = named.Obj().Pkg().Name() + "." + iface.Name
			}
		}
		if underlying, isInterface := set.(*types.Interface); isInterface {
			for i := range underlying.NumMethods() {
				method := underlying.Method(i)
				iface.Methods = append(iface.Methods, Method{ID: method.Id(), Sig: b.str(signature(method.Signature()))})
			}
		}
		index = len(b.pkg.Interfaces)
		b.ifaces[key+"\x00"+withinKey] = index
		b.pkg.Interfaces = append(b.pkg.Interfaces, iface)
	}
	return index
}

// argumentType writes the type of argument, a ReadArgument's (elements, a spread slice's
// elements), as a Read keeps it: Strings[name] the type, "<path>.<name>" for a named type of the
// module, and for an interface iface, the index + 1 in Interfaces of that interface. typed is
// false for an argument of a func type, which a Read keeps as the func value it is.
func (b *builder) argumentType(argument ast.Expr, elements bool) (name, iface int, typed bool) {
	t := b.pass.TypesInfo.TypeOf(argument)
	if slice, ok := t.Underlying().(*types.Slice); ok && elements {
		t = slice.Elem()
	}
	switch {
	case types.IsInterface(t):
		return b.str(types.TypeString(t, nil)), b.interfaceIndex(t, nil) + 1, true
	case ModuleMethods(t):
		return b.str(moduleTypeKey(t)), 0, true
	}
	return 0, 0, false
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

// recordTypes writes the method set of each package-level named type of the non-test files that
// is no interface and holds a method a call can run something through: in Types for one with no
// type parameter, and in Generics, by its origin, for one with type parameters, where a method
// whose signature names a type parameter has no Sig (Strings[Sig] is empty), since an
// instantiation can give it any.
func (b *builder) recordTypes() {
	scope := b.pass.Pkg.Scope()
	for _, name := range scope.Names() {
		typeName, ok := scope.Lookup(name).(*types.TypeName)
		if !ok || typeName.IsAlias() || !b.inSource(typeName.Pos()) {
			continue
		}
		named, ok := typeName.Type().(*types.Named)
		if !ok || types.IsInterface(named) {
			continue
		}
		generic := named.TypeParams().Len() > 0
		set := types.NewMethodSet(types.NewPointer(named))
		recorded := Type{Name: name}
		runs := false
		for selection := range set.Methods() {
			method, ok := selection.Obj().(*types.Func)
			if !ok {
				continue
			}
			method = method.Origin()
			if method.Pkg() == b.pass.Pkg && !b.inSource(method.Pos()) {
				// A method a test file declares is no method of the program.
				continue
			}
			sig := signature(method.Signature())
			if generic && namesTypeParam(method.Signature(), map[types.Type]bool{}) {
				sig = ""
			}
			entry := Method{ID: method.Id(), Sig: b.str(sig)}
			if recv := method.Signature().Recv(); recv != nil && types.IsInterface(recv.Type()) {
				entry.Promoted = types.TypeString(recv.Type(), nil)
			}
			if t := b.targetOf(method); t.iface == nil && b.targetLive(t) {
				if value, ok := b.value(t); ok {
					entry.Func = value.Func
					runs = true
				}
			}
			recorded.Methods = append(recorded.Methods, entry)
		}
		switch {
		case runs && generic:
			b.pkg.Generics = append(b.pkg.Generics, recorded)
		case runs:
			b.pkg.Types = append(b.pkg.Types, recorded)
		}
	}
}

// namesTypeParam reports whether t names a type parameter, in its parameters and results for a
// signature, through its elements, fields, methods and type arguments for any other type.
func namesTypeParam(t types.Type, seen map[types.Type]bool) bool {
	if t == nil || seen[t] {
		return false
	}
	seen[t] = true
	switch u := types.Unalias(t).(type) {
	case *types.TypeParam:
		return true
	case *types.Named:
		for argument := range u.TypeArgs().Types() {
			if namesTypeParam(argument, seen) {
				return true
			}
		}
		return false
	case *types.Signature:
		for variable := range u.Params().Variables() {
			if namesTypeParam(variable.Type(), seen) {
				return true
			}
		}
		for variable := range u.Results().Variables() {
			if namesTypeParam(variable.Type(), seen) {
				return true
			}
		}
		return false
	case *types.Pointer:
		return namesTypeParam(u.Elem(), seen)
	case *types.Slice:
		return namesTypeParam(u.Elem(), seen)
	case *types.Array:
		return namesTypeParam(u.Elem(), seen)
	case *types.Chan:
		return namesTypeParam(u.Elem(), seen)
	case *types.Map:
		return namesTypeParam(u.Key(), seen) || namesTypeParam(u.Elem(), seen)
	case *types.Struct:
		for field := range u.Fields() {
			if namesTypeParam(field.Type(), seen) {
				return true
			}
		}
	case *types.Interface:
		for method := range u.Methods() {
			if namesTypeParam(method.Type(), seen) {
				return true
			}
		}
	}
	return false
}

// recordStores writes what the non-test files write in each variable or struct field of a func
// type, or of a slice, an array or a map of them, at any depth, and each function they store in
// any other (Store): assigned, by one value or one of a multi-value assignment, declared with one,
// written into a struct literal, or appended, and the func types whose elements they write through
// a slice or a map that is no variable's or field's (OpenElements). A variable or a field of a
// nested type is open where a body hands one of its slices or maps on where those writes are not
// read (readStoreEscapes).
func (b *builder) recordStores() {
	table := &storeTable{stores: map[string]*storeWrites{}, open: map[string]bool{}, aliased: map[*types.Var]bool{}}
	for _, n := range b.nodes {
		if n != b.initial {
			b.readStores(n.body, n, table)
		}
	}
	var declarations []*ast.GenDecl
	for _, file := range b.sources {
		for _, declared := range file.Decls {
			if decl, ok := declared.(*ast.GenDecl); ok {
				b.readStores(decl, nil, table)
				declarations = append(declarations, decl)
			}
		}
	}
	for _, n := range b.nodes {
		if n.lit == nil && n != b.initial {
			b.readStoreEscapes(b.parentsOf(n), table)
		}
	}
	for _, decl := range declarations {
		b.readStoreEscapes(parentsIn(decl), table)
	}
	slices.Sort(table.keys)
	for _, key := range table.keys {
		each := table.stores[key]
		store := Store{Var: b.str(key), Values: each.values, Params: each.params, Results: each.results, Passed: each.passed, Inert: each.inert, Open: each.open, Map: each.mapped}
		for _, copied := range slices.Compact(slices.Sorted(slices.Values(each.copies))) {
			store.Copies = append(store.Copies, b.str(copied))
		}
		if each.elem != "" {
			store.Elem = b.str(each.elem) + 1
		}
		b.pkg.Stores = append(b.pkg.Stores, store)
	}
	for _, elem := range slices.Sorted(maps.Keys(table.open)) {
		b.pkg.OpenElements = append(b.pkg.OpenElements, b.str(elem))
	}
}

// recordConversions writes each conversion the non-test files make to a named interface of the
// module (Conversion): refactor/satisfy's constraints, and each type assertion and type switch
// case to one, whose value is the asserted value's.
func (b *builder) recordConversions() {
	info := b.pass.TypesInfo
	finder := satisfy.Finder{Result: map[satisfy.Constraint]bool{}}
	finder.Find(info, b.sources)
	held := map[Conversion]bool{}
	add := func(to, from types.Type) {
		key := ModuleInterface(to)
		if key == "" {
			return
		}
		conversion := Conversion{Interface: b.str(key)}
		switch {
		case types.IsInterface(from):
			if via := ModuleInterface(from); via != "" {
				conversion.From, conversion.Via = b.str(via), true
			} else {
				conversion.From, conversion.Outside = b.str(types.TypeString(from, nil)), true
			}
		case moduleImplementation(to.Underlying().(*types.Interface), from):
			conversion.From = b.str(types.TypeString(from, nil))
		default:
			conversion.From, conversion.Outside = b.str(types.TypeString(from, nil)), true
		}
		if !types.IsInterface(from) {
			conversion.Promoted = promotesInterface(to.Underlying().(*types.Interface), from)
		}
		if !held[conversion] {
			held[conversion] = true
			b.pkg.Conversions = append(b.pkg.Conversions, conversion)
		}
	}
	for constraint := range finder.Result {
		add(constraint.LHS, constraint.RHS)
	}
	for _, file := range b.sources {
		ast.Inspect(file, func(visited ast.Node) bool {
			switch x := visited.(type) {
			case *ast.TypeAssertExpr:
				if x.Type != nil {
					add(info.TypeOf(x.Type), info.TypeOf(x.X))
				}
			case *ast.TypeSwitchStmt:
				var asserted ast.Expr
				switch assign := x.Assign.(type) {
				case *ast.AssignStmt:
					asserted = assign.Rhs[0]
				case *ast.ExprStmt:
					asserted = assign.X
				}
				assertion, ok := asserted.(*ast.TypeAssertExpr)
				if !ok {
					break
				}
				for _, clause := range x.Body.List {
					for _, each := range clause.(*ast.CaseClause).List {
						if t := info.TypeOf(each); t != nil {
							add(t, info.TypeOf(assertion.X))
						}
					}
				}
			}
			return true
		})
	}
	slices.SortFunc(b.pkg.Conversions, func(x, y Conversion) int {
		return cmp.Or(strings.Compare(b.pkg.Strings[x.Interface], b.pkg.Strings[y.Interface]), strings.Compare(b.pkg.Strings[x.From], b.pkg.Strings[y.From]))
	})
}

// promotesInterface reports whether an interface that t, a type that is no interface, embeds
// answers a method of iface on t.
func promotesInterface(iface *types.Interface, t types.Type) bool {
	for method := range iface.Methods() {
		object, _, _ := types.LookupFieldOrMethod(t, true, method.Pkg(), method.Name())
		if fn, ok := object.(*types.Func); ok {
			if recv := fn.Signature().Recv(); recv != nil && types.IsInterface(recv.Type()) {
				return true
			}
		}
	}
	return false
}

// recordConverted writes each named type of the module each declaration of the non-test files
// converts to an interface, or gives a generic function or type as a type argument (Converted), by
// the declared function that holds it where a summary keeps that function.
func (b *builder) recordConverted() {
	info := b.pass.TypesInfo
	held := map[Converted]bool{}
	for _, file := range b.sources {
		for _, decl := range file.Decls {
			fn := 0
			if declared, ok := decl.(*ast.FuncDecl); ok {
				if object, ok := info.Defs[declared.Name].(*types.Func); ok {
					if n := b.declared[object]; n != nil && n.recorded {
						fn = n.index + 1
					}
				}
			}
			add := func(t types.Type) {
				if key := moduleTypeKey(t); key != "" {
					converted := Converted{Type: b.str(key), Func: fn}
					if !held[converted] {
						held[converted] = true
						b.pkg.Converted = append(b.pkg.Converted, converted)
					}
				}
			}
			finder := satisfy.Finder{Result: map[satisfy.Constraint]bool{}}
			finder.Find(info, []*ast.File{{Name: file.Name, Decls: []ast.Decl{decl}}})
			for constraint := range finder.Result {
				add(constraint.RHS)
			}
			ast.Inspect(decl, func(visited ast.Node) bool {
				if ident, ok := visited.(*ast.Ident); ok {
					if instance, ok := info.Instances[ident]; ok && instance.TypeArgs != nil {
						for index := range instance.TypeArgs.Len() {
							add(instance.TypeArgs.At(index))
						}
					}
				}
				return true
			})
		}
	}
	slices.SortFunc(b.pkg.Converted, func(x, y Converted) int {
		return cmp.Or(x.Func-y.Func, strings.Compare(b.pkg.Strings[x.Type], b.pkg.Strings[y.Type]))
	})
}

// moduleTypeKey is "<package path>.<type name>" for t, a named type of the module that is no
// interface, or a pointer to one, by its origin where it has type arguments; "" for any other type.
func moduleTypeKey(t types.Type) string {
	if pointer, ok := types.Unalias(t).(*types.Pointer); ok {
		t = pointer.Elem()
	}
	named, ok := types.Unalias(t).(*types.Named)
	if !ok || types.IsInterface(named) || named.Obj().Pkg() == nil || !report.InModule(named.Obj().Pkg().Path()) {
		return ""
	}
	return named.Obj().Pkg().Path() + "." + named.Origin().Obj().Name()
}

// moduleImplementation reports whether t, a type that is no interface, is a named type of the
// module with no type arguments, or a pointer to one, that declares each method of iface in the
// module, its own or promoted from a type of the module.
func moduleImplementation(iface *types.Interface, t types.Type) bool {
	named, ok := types.Unalias(t).(*types.Named)
	if pointer, isPointer := types.Unalias(t).(*types.Pointer); isPointer {
		named, ok = types.Unalias(pointer.Elem()).(*types.Named)
	}
	if !ok || named.TypeArgs().Len() > 0 || named.Obj().Pkg() == nil || !report.InModule(named.Obj().Pkg().Path()) {
		return false
	}
	for method := range iface.Methods() {
		object, _, _ := types.LookupFieldOrMethod(t, true, method.Pkg(), method.Name())
		fn, ok := object.(*types.Func)
		if !ok || fn.Pkg() == nil || !report.InModule(fn.Pkg().Path()) {
			return false
		}
	}
	return true
}

// callSignature is the signature of what c calls: a function, a method or a func value; ok is
// false for a conversion and a builtin.
func callSignature(info *types.Info, c *ast.CallExpr) (*types.Signature, bool) {
	value, ok := info.Types[c.Fun]
	if !ok || !value.IsValue() || value.IsBuiltin() {
		return nil, false
	}
	signature, ok := value.Type.Underlying().(*types.Signature)
	return signature, ok
}

// storeWrites is what the package writes in one variable or field (Store), elem the func type of
// its innermost elements, empty for a func.
type storeWrites struct {
	values  []Value
	params  []StoredParam
	results []StoredResult
	copies  []string
	passed  []Read
	inert   bool
	open    bool
	elem    string
	mapped  bool
}

// storeTable is what recordStores reads the package's writes into: each variable's or field's, by
// its key, the keys in the order first written, the func types written through a slice or a map
// that is no variable's or field's (OpenElements), and each local that shares its elements with
// another variable or field (alias).
type storeTable struct {
	stores  map[string]*storeWrites
	keys    []string
	open    map[string]bool
	aliased map[*types.Var]bool
}

// of is the writes of the variable or field key.
func (t *storeTable) of(key string) *storeWrites {
	if t.stores[key] == nil {
		t.stores[key] = &storeWrites{}
		t.keys = append(t.keys, key)
	}
	return t.stores[key]
}

// readStores reads the writes of root, the body of n or a package-level declaration (n nil), but
// its function literals', each of which is a node of its own (recordStores). A write of an element
// of a variable or a field of a nested slice or map type, at any depth (m.viewers[id][key] = f,
// m.viewers[id] = append(m.viewers[id], f)), is one of the variable or the field, as is a range's
// variable over its elements (alias).
func (b *builder) readStores(root ast.Node, n *node, table *storeTable) {
	info := b.pass.TypesInfo
	writes := func(variable *types.Var) *storeWrites {
		return table.of(b.varKey(variable.Origin()))
	}
	write := func(target ast.Expr, value ast.Expr) {
		if index, ok := ast.Unparen(target).(*ast.IndexExpr); ok {
			variable := storedRoot(info, index)
			var elem types.Type
			if variable != nil {
				elem = leafFunc(variable.Type())
			}
			switch {
			case elem != nil:
				each := writes(variable)
				each.elem, each.mapped = types.TypeString(elem, nil), isMap(variable.Type())
				switch {
				case value == nil:
					each.open = true
				case isFuncType(info.TypeOf(index)):
					b.storeFunc(each, value, n)
				default:
					b.storeElements(each, variable, value, n, table)
				}
			case variable == nil && leafFunc(info.TypeOf(index.X)) != nil:
				table.open[types.TypeString(leafFunc(info.TypeOf(index.X)), nil)] = true
			}
			return
		}
		variable := storeVar(info, target)
		if variable == nil {
			return
		}
		_, isFunc := variable.Type().Underlying().(*types.Signature)
		elem := leafFunc(variable.Type())
		switch {
		case value == nil && (isFunc || elem != nil):
			writes(variable).open = true
		case isFunc:
			b.storeFunc(writes(variable), value, n)
		case elem != nil:
			each := writes(variable)
			each.elem, each.mapped = types.TypeString(elem, nil), isMap(variable.Type())
			b.storeElements(each, variable, value, n, table)
		case value != nil:
			var values []Value
			for _, t := range b.functionValue(value) {
				if v, ok := b.value(t); ok && b.targetLive(t) {
					values = append(values, v)
				}
			}
			if len(values) > 0 {
				each := writes(variable)
				each.values = append(each.values, values...)
			}
		}
	}
	// tuple reads target, the index-th variable of a multi-value assignment of values: the element
	// a comma-ok index of a map gives a variable of a slice or a map of func values, a result of the
	// one call values holds (storeResult), or open.
	tuple := func(target ast.Expr, values []ast.Expr, index int) {
		call, isCall := ast.Unparen(values[0]).(*ast.CallExpr)
		_, isElement := ast.Unparen(target).(*ast.IndexExpr)
		variable := storeVar(info, target)
		if element, ok := ast.Unparen(values[0]).(*ast.IndexExpr); ok && len(values) == 1 && index == 0 && !isElement && variable != nil &&
			leafFunc(variable.Type()) != nil {
			write(target, element)
			return
		}
		if !isCall || len(values) != 1 || isElement || variable == nil {
			write(target, nil)
			return
		}
		if _, isFunc := variable.Type().Underlying().(*types.Signature); !isFunc {
			write(target, nil)
			return
		}
		if each := writes(variable); !b.storeResult(each, call, index, n) {
			each.open = true
		}
	}
	ast.Inspect(root, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.AssignStmt:
			for index, target := range x.Lhs {
				assigns := x.Tok == token.ASSIGN || x.Tok == token.DEFINE
				switch {
				case assigns && len(x.Lhs) == len(x.Rhs):
					write(target, x.Rhs[index])
				case assigns:
					tuple(target, x.Rhs, index)
				default:
					write(target, nil)
				}
			}
		case *ast.ValueSpec:
			for index, name := range x.Names {
				switch {
				case len(x.Values) == len(x.Names):
					write(name, x.Values[index])
				case len(x.Values) > 0:
					tuple(name, x.Values, index)
				}
			}
		case *ast.RangeStmt:
			if x.Tok == token.ASSIGN {
				for _, target := range []ast.Expr{x.Key, x.Value} {
					if target != nil {
						write(target, nil)
					}
				}
			}
			if x.Tok == token.DEFINE && x.Value != nil {
				if variable := storeVar(info, x.Value); variable != nil && leafFunc(variable.Type()) != nil {
					if root := storedRoot(info, x.X); root != nil && nested(root.Type()) {
						b.alias(table, variable, root)
					} else {
						writes(variable).open = true
					}
				}
			}
		case *ast.UnaryExpr:
			if x.Op == token.AND {
				write(x.X, nil)
			}
		case *ast.CompositeLit:
			structure, ok := info.TypeOf(x).Underlying().(*types.Struct)
			if !ok {
				break
			}
			for index, element := range x.Elts {
				field, value := (*types.Var)(nil), element
				if pair, ok := element.(*ast.KeyValueExpr); ok {
					key, _ := pair.Key.(*ast.Ident)
					if key != nil {
						field, _ = info.Uses[key].(*types.Var)
					}
					value = pair.Value
				} else if index < structure.NumFields() {
					field = structure.Field(index)
				}
				if field != nil {
					b.writeField(field, value, n, table)
				}
			}
		case *ast.CallExpr:
			if ident, ok := ast.Unparen(x.Fun).(*ast.Ident); ok && len(x.Args) == 2 {
				if builtin, ok := info.Uses[ident].(*types.Builtin); ok && builtin.Name() == "copy" {
					write(&ast.IndexExpr{X: x.Args[0]}, nil)
				}
			}
			if pointer, value, ok := atomicStore(info, x); ok {
				if variable := storeVar(info, pointer); variable != nil {
					if value == nil {
						writes(variable).open = true
					} else {
						b.storeFunc(writes(variable), value, n)
					}
				}
			}
			if key, value := contextStore(info, x); key != "" {
				if _, isFunc := info.TypeOf(value).Underlying().(*types.Signature); isFunc {
					b.storeFunc(table.of(key), value, n)
				}
			}
		}
		return true
	})
}

// writeField reads value written into field by a struct literal of root's (readStores).
func (b *builder) writeField(field *types.Var, value ast.Expr, n *node, table *storeTable) {
	_, isFunc := field.Type().Underlying().(*types.Signature)
	elem := leafFunc(field.Type())
	each := func() *storeWrites { return table.of(b.varKey(field.Origin())) }
	switch {
	case isFunc:
		b.storeFunc(each(), value, n)
	case elem != nil:
		held := each()
		held.elem, held.mapped = types.TypeString(elem, nil), isMap(field.Type())
		b.storeElements(held, field, value, n, table)
	default:
		var values []Value
		for _, t := range b.functionValue(value) {
			if v, ok := b.value(t); ok && b.targetLive(t) {
				values = append(values, v)
			}
		}
		if len(values) > 0 {
			held := each()
			held.values = append(held.values, values...)
		}
	}
}

// isMap reports whether a map holds t's func values at some depth (map[string][]func(),
// []map[string]func()), so that a read of one finds it by a key.
func isMap(t types.Type) bool {
	for t != nil && !isFuncType(t) {
		switch container := t.Underlying().(type) {
		case *types.Map:
			return true
		case *types.Slice:
			t = container.Elem()
		case *types.Array:
			t = container.Elem()
		default:
			return false
		}
	}
	return false
}

// storedParamHolder is the function whose parameter n's own body writes into a variable or a
// field of a func type, or of a slice, an array or a map of them at any depth, or into an element
// of one, into a sync/atomic.Pointer of a func type by its address, or under a context key
// (contextStore), which a Store keeps as one of its Params; nil where its body writes none. Both
// are kept, since the census follows the parameter at that function's calls.
func (b *builder) storedParamHolder(n *node) *node {
	info := b.pass.TypesInfo
	var holder *node
	param := func(value ast.Expr) {
		ident, ok := ast.Unparen(value).(*ast.Ident)
		if !ok || holder != nil {
			return
		}
		variable, ok := info.Uses[ident].(*types.Var)
		if !ok {
			return
		}
		for each := n; each != nil; each = each.within {
			if each.sig != nil && slices.Contains(slices.Collect(each.sig.Params().Variables()), variable) {
				holder = each
				return
			}
		}
	}
	held := func(target ast.Expr) bool {
		variable := storedRoot(info, target)
		if variable == nil {
			return false
		}
		_, isFunc := variable.Type().Underlying().(*types.Signature)
		return isFunc || leafFunc(variable.Type()) != nil
	}
	ast.Inspect(n.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.AssignStmt:
			if len(x.Lhs) != len(x.Rhs) {
				break
			}
			for index, target := range x.Lhs {
				if !held(target) {
					continue
				}
				value := x.Rhs[index]
				if c, ok := ast.Unparen(value).(*ast.CallExpr); ok && len(c.Args) > 1 {
					for _, element := range c.Args[1:] {
						param(element)
					}
				}
				param(value)
			}
		case *ast.KeyValueExpr:
			if key, ok := x.Key.(*ast.Ident); ok {
				if field, ok := info.Uses[key].(*types.Var); ok && field.IsField() {
					if _, isFunc := field.Type().Underlying().(*types.Signature); isFunc || leafFunc(field.Type()) != nil {
						param(x.Value)
					}
				}
			}
		case *ast.CallExpr:
			if pointer, value, ok := atomicStore(info, x); ok && value != nil && storeVar(info, pointer) != nil {
				param(value)
			}
			if key, value := contextStore(info, x); key != "" {
				param(value)
			}
		}
		return holder == nil
	})
	return holder
}

// storeFunc reads value, a func value n (nil for a package-level declaration) writes into a
// Store: a function it names, a literal the summary keeps none of by its literalRef, which no
// summary resolves, so it is inert, nil, a parameter of n or of a function whose body holds n,
// which that function never assigns, the function a call of sync.OnceFunc, OnceValue or OnceValues
// is given, whose result runs it (onceRuns), the result of a call of n's (storeResult), and any
// other value of n's body by where it comes from (storeOrigins); any other value is open.
func (b *builder) storeFunc(each *storeWrites, value ast.Expr, n *node) {
	if targets := b.functionValue(value); len(targets) > 0 {
		for _, t := range targets {
			if v, ok := b.value(t); ok {
				each.values = append(each.values, v)
			} else if ref, ok := b.literalRef(t); ok {
				each.values = append(each.values, Value{Func: -(b.ref(ref) + 1)})
			} else {
				each.inert = true
			}
		}
		return
	}
	if runs := b.onceRuns(value); runs != nil {
		b.storeFunc(each, runs, n)
		return
	}
	if call, ok := ast.Unparen(value).(*ast.CallExpr); ok && b.storeResult(each, call, 0, n) {
		return
	}
	if ident, ok := ast.Unparen(value).(*ast.Ident); ok {
		switch object := b.pass.TypesInfo.Uses[ident].(type) {
		case *types.Nil:
			return
		case *types.Var:
			for holder := n; holder != nil; holder = holder.within {
				if holder.sig == nil {
					continue
				}
				index := slices.Index(slices.Collect(holder.sig.Params().Variables()), object)
				if index < 0 {
					continue
				}
				if holder.recorded && holder.sink != nil && holder.sink.unassigned(index) {
					each.params = append(each.params, StoredParam{Func: holder.index + 1, Param: index})
					return
				}
				break
			}
		}
	}
	if n != nil && n.sink != nil {
		b.storeOrigins(each, n.sink.FuncOrigins(value), n)
		return
	}
	each.open = true
}

// storeOrigins adds to each what a func value n's body writes into a Store comes from
// (Sink.FuncOrigins): a function or a literal it names (storeFunc), nil, the result of a call of
// a function outside the module (outsideAnswer), the result of a call n keeps, one through a func
// value among them (storeResult), a parameter of n where the summary keeps n, a capture read in
// the function that declares it (Sink.Captured), and a func-typed variable or field it copies
// (Copies); any other origin, an element of a slice, an array or a map among them, is open.
func (b *builder) storeOrigins(each *storeWrites, origins []Origin, n *node) {
	for _, origin := range origins {
		switch origin.Kind {
		case ReadNil:
		case ReadFunc:
			b.storeFunc(each, origin.Expr, n)
		case ReadOutside:
			b.outsideAnswer(each, origin.Call, n)
		case ReadEither:
			b.storeOrigins(each, origin.Of, n)
		case ReadResult:
			if origin.Call == nil || !b.storeResult(each, origin.Call, origin.Value, n) {
				each.open = true
			}
		case ReadFuncCall:
			if origin.Call == nil || !b.storeResult(each, origin.Call, origin.Result, n) {
				each.open = true
			}
		case ReadParam:
			if origin.Value < 0 || !n.recorded {
				each.open = true
				continue
			}
			each.params = append(each.params, StoredParam{Func: n.index + 1, Param: origin.Value})
		case ReadCapture:
			declaring := n.within
			for declaring != nil && !declares(declaring.body, declaring.sig, origin.Var) {
				declaring = declaring.within
			}
			if declaring == nil || declaring.sink == nil {
				each.open = true
				continue
			}
			captured := declaring.sink.Captured
			if origin.Elements {
				captured = declaring.sink.CapturedElements
			}
			held, ok := captured(origin.Var, n.at)
			if !ok {
				each.open = true
				continue
			}
			b.storeOrigins(each, held, declaring)
		case ReadStored:
			// An element of a slice, an array or a map stays open: which element a read finds is
			// not read, and a missing key gives a nil the write did not choose. A context's value
			// under a key (no Var) holds what the key's stores hold.
			if origin.Var == nil {
				each.copies = append(each.copies, origin.Name)
			} else if _, isFunc := origin.Var.Type().Underlying().(*types.Signature); !isFunc {
				each.open = true
			} else if key := b.keyer.Key(origin.Var.Origin()); key != "" {
				each.copies = append(each.copies, key)
			} else {
				each.open = true
			}
		default:
			each.open = true
		}
	}
}

// storeResult adds result index of call, a call of n's body, or with n nil of a package-level
// declaration, which the package's initialization makes (declareInit), to what each holds
// (StoredResult), or where call calls a function outside the module, that function
// (outsideAnswer); false where n is no function the summary keeps, or the call no call it keeps:
// a conversion, a builtin, or a call of a function that runs nothing a rule reads.
func (b *builder) storeResult(each *storeWrites, call *ast.CallExpr, index int, n *node) bool {
	if n == nil {
		n = b.initial
	}
	if n == nil || !n.recorded {
		return false
	}
	if _, ok := callSignature(b.pass.TypesInfo, call); !ok {
		return false
	}
	if fn := b.calledFunction(call); fn != nil && fn.Pkg() != nil && !report.InModule(fn.Pkg().Path()) {
		b.outsideAnswer(each, call, n)
		return true
	}
	for _, c := range n.calls {
		if c.expr == call && c.index >= 0 {
			each.results = append(each.results, StoredResult{Func: n.index + 1, Call: c.index + 1, Result: index})
			return true
		}
	}
	return false
}

// outsideAnswer adds to each, as a Value of its Ref, the function outside the module whose call,
// one of n's body, answers a stored func value: the value runs that module's code, which runs no
// function of this one but what the call's arguments can run (Sink.passed): each argument of a
// func type is stored as the func value it is (a spread slice of them is open), and each of an
// interface type or of a named type of the module with methods is kept (Passed). The capability
// census's walk of the writes judges the value as that call (Program.StoredRefs). A call it cannot
// name marks each inert.
func (b *builder) outsideAnswer(each *storeWrites, call *ast.CallExpr, n *node) {
	if call == nil {
		each.inert = true
		return
	}
	fn := b.calledFunction(call)
	if fn == nil || fn.Pkg() == nil || report.InModule(fn.Pkg().Path()) {
		each.inert = true
		return
	}
	each.values = append(each.values, Value{Func: -(b.ref(Ref{Path: fn.Pkg().Path(), Name: functionName(fn)}) + 1)})
	if n.sink == nil {
		each.open = true
		return
	}
	for _, argument := range n.sink.passed(call, map[*types.Var]bool{}) {
		name, iface, typed := b.argumentType(argument.Expr, argument.Elements)
		switch {
		case typed:
			each.passed = append(each.passed, Read{Kind: ReadArgument, Value: argument.Value, Name: name, Interface: iface})
		case argument.Elements:
			each.open = true
		default:
			b.storeFunc(each, argument.Expr, n)
		}
	}
}

// storeElements reads value, a slice, an array or a map of func values, or of such containers at
// any depth, written into variable (storeElement for each element): a literal, an append to
// variable itself, to nil or to a literal, variable itself, a slicing of it or of one of its
// elements, a copy of it (copiedSlice), a make, whose elements are nil, or nil. Another variable
// or field, or a slice or a map one holds, shares its elements with variable where either is of a
// nested type (alias); any other value is open.
func (b *builder) storeElements(each *storeWrites, variable *types.Var, value ast.Expr, n *node, table *storeTable) {
	info := b.pass.TypesInfo
	if root := storedRoot(info, value); root != nil {
		switch {
		case root.Origin() == variable.Origin():
			return
		case leafFunc(root.Type()) != nil && (nested(variable.Type()) || nested(root.Type())):
			b.alias(table, variable, root)
			return
		}
	}
	switch x := ast.Unparen(value).(type) {
	case *ast.Ident:
		if _, isNil := info.Uses[x].(*types.Nil); isNil {
			return
		}
	case *ast.CompositeLit:
		for _, element := range x.Elts {
			if pair, ok := element.(*ast.KeyValueExpr); ok {
				element = pair.Value
			}
			b.storeElement(each, variable, element, n, table)
		}
		return
	case *ast.CallExpr:
		if copied := copiedSlice(info, x); copied != nil {
			b.storeElements(each, variable, copied, n, table)
			return
		}
		builtin, _ := ast.Unparen(x.Fun).(*ast.Ident)
		if builtin == nil || len(x.Args) == 0 {
			break
		}
		called, ok := info.Uses[builtin].(*types.Builtin)
		switch {
		case !ok:
		case called.Name() == "make":
			return
		case called.Name() == "append":
			b.storeElements(each, variable, x.Args[0], n, table)
			if x.Ellipsis.IsValid() {
				if len(x.Args) == 2 {
					b.storeElements(each, variable, x.Args[1], n, table)
				} else {
					each.open = true
				}
				return
			}
			for _, element := range x.Args[1:] {
				b.storeElement(each, variable, element, n, table)
			}
			return
		}
	}
	each.open = true
}

// storeElement reads element, one element of a slice, an array or a map written into variable: a
// func value (storeFunc), or a slice, an array or a map of them in turn (storeElements).
func (b *builder) storeElement(each *storeWrites, variable *types.Var, element ast.Expr, n *node, table *storeTable) {
	if isFuncType(b.pass.TypesInfo.TypeOf(element)) {
		b.storeFunc(each, element, n)
		return
	}
	b.storeElements(each, variable, element, n, table)
}

// alias records that variable and other, each a slice, an array or a map of func values or of
// such containers, one of a nested type, share elements from here on, as a local given a map a
// field holds shares it: each holds what the other holds, and readStoreEscapes holds a local of
// them to the uses whose writes readStores reads.
func (b *builder) alias(table *storeTable, variable, other *types.Var) {
	for _, pair := range [2][2]*types.Var{{variable, other}, {other, variable}} {
		each := table.of(b.varKey(pair[0].Origin()))
		each.elem, each.mapped = types.TypeString(leafFunc(pair[0].Type()), nil), isMap(pair[0].Type())
		each.copies = append(each.copies, b.varKey(pair[1].Origin()))
		if !pair[0].IsField() && !packageLevel(pair[0]) {
			table.aliased[pair[0]] = true
		}
	}
}

// readStoreEscapes opens, of the syntax under a body or a package-level declaration (parents),
// the Store of each variable or field of a nested type (nested) whose value, or a slice or a map
// one of its elements holds, and of each local that shares elements with another (alias), that
// the syntax hands on where a write of its elements is not one readStores reads (staysStored).
func (b *builder) readStoreEscapes(parents map[ast.Node]ast.Node, table *storeTable) {
	info := b.pass.TypesInfo
	for visited := range parents {
		e, ok := visited.(ast.Expr)
		if !ok {
			continue
		}
		var held *types.Var
		if ident, ok := e.(*ast.Ident); ok {
			variable, ok := info.Uses[ident].(*types.Var)
			if !ok {
				continue
			}
			if table.aliased[variable] {
				held = variable
			}
		}
		if root := storedRoot(info, e); held == nil && root != nil && nested(root.Type()) && leafFunc(info.TypeOf(e)) != nil {
			held = root
		}
		if held != nil && !b.staysStored(e, parents) {
			table.of(b.varKey(held.Origin())).open = true
		}
	}
}

// staysStored reports whether e, a slice or a map of func values or of such containers, is used
// where readStores reads each write of its elements: indexed, ranged over, sliced, compared, given
// to len, cap, delete, clear, copy or as the slice of an append whose result stays so, written,
// or assigned or declared to a variable or a field of such a type.
func (b *builder) staysStored(e ast.Expr, parents map[ast.Node]ast.Node) bool {
	info := b.pass.TypesInfo
	held := func(target ast.Expr) bool {
		if ident, ok := ast.Unparen(target).(*ast.Ident); ok && ident.Name == "_" {
			return true
		}
		return storedRoot(info, target) != nil && leafFunc(info.TypeOf(target)) != nil
	}
	switch parent := parents[e].(type) {
	case *ast.ParenExpr:
		return b.staysStored(parent, parents)
	case *ast.SliceExpr:
		return parent.X == e && b.staysStored(parent, parents)
	case *ast.SelectorExpr:
		return parent.Sel == e && b.staysStored(parent, parents)
	case *ast.IndexExpr, *ast.RangeStmt, *ast.BinaryExpr:
		return true
	case *ast.CallExpr:
		if value, ok := info.Types[parent.Fun]; ok && value.IsType() {
			return b.staysStored(parent, parents)
		}
		builtin, _ := ast.Unparen(parent.Fun).(*ast.Ident)
		if builtin == nil {
			return false
		}
		called, ok := info.Uses[builtin].(*types.Builtin)
		switch {
		case !ok:
			return false
		case called.Name() == "append":
			return b.staysStored(parent, parents)
		}
		return slices.Contains([]string{"len", "cap", "delete", "clear", "copy"}, called.Name())
	case *ast.AssignStmt:
		if slices.Contains(parent.Lhs, e) {
			return true
		}
		index := slices.Index(parent.Rhs, e)
		switch {
		case index >= 0 && len(parent.Lhs) == len(parent.Rhs):
			return held(parent.Lhs[index])
		case index == 0 && len(parent.Rhs) == 1:
			return held(parent.Lhs[0])
		}
	case *ast.ValueSpec:
		index := slices.Index(parent.Values, e)
		switch {
		case index >= 0 && len(parent.Names) == len(parent.Values):
			return held(parent.Names[index])
		case index == 0 && len(parent.Values) == 1:
			return held(parent.Names[0])
		}
	case *ast.KeyValueExpr:
		key, _ := parent.Key.(*ast.Ident)
		field, _ := info.Uses[key].(*types.Var)
		return parent.Key == e || field != nil && field.IsField() && leafFunc(field.Type()) != nil
	}
	return false
}

// storeVar is the variable or field expression names; nil for any other expression.
func storeVar(info *types.Info, expression ast.Expr) *types.Var {
	switch x := ast.Unparen(expression).(type) {
	case *ast.Ident:
		variable, _ := info.ObjectOf(x).(*types.Var)
		return variable
	case *ast.SelectorExpr:
		if selection, ok := info.Selections[x]; ok {
			variable, _ := selection.Obj().(*types.Var)
			return variable
		}
		variable, _ := info.Uses[x.Sel].(*types.Var)
		return variable
	}
	return nil
}

// funcElement is the element type of t, a slice, an array or a map of func values; nil for any
// other type.
func funcElement(t types.Type) types.Type {
	var elem types.Type
	switch container := t.Underlying().(type) {
	case *types.Slice:
		elem = container.Elem()
	case *types.Array:
		elem = container.Elem()
	case *types.Map:
		elem = container.Elem()
	default:
		return nil
	}
	if _, isFunc := elem.Underlying().(*types.Signature); !isFunc {
		return nil
	}
	return elem
}

// leafFunc is the func type of the innermost elements of t, a slice, an array or a map of func
// values or of such containers, at any depth; nil for any other type.
func leafFunc(t types.Type) types.Type {
	for t != nil {
		var elem types.Type
		switch container := t.Underlying().(type) {
		case *types.Slice:
			elem = container.Elem()
		case *types.Array:
			elem = container.Elem()
		case *types.Map:
			elem = container.Elem()
		default:
			return nil
		}
		if isFuncType(elem) {
			return elem
		}
		t = elem
	}
	return nil
}

// nested reports whether t is a slice, an array or a map of such containers of func values, at
// any depth (map[string][]func()).
func nested(t types.Type) bool {
	return leafFunc(t) != nil && funcElement(t) == nil
}

// storedRoot is the variable or field expression reaches through indexes and slicings
// (m.viewers[id] reaches viewers); nil for any other expression.
func storedRoot(info *types.Info, expression ast.Expr) *types.Var {
	for {
		switch x := ast.Unparen(expression).(type) {
		case *ast.IndexExpr:
			expression = x.X
		case *ast.SliceExpr:
			expression = x.X
		default:
			return storeVar(info, x)
		}
	}
}

// isFuncType reports whether t is a func type.
func isFuncType(t types.Type) bool {
	if t == nil {
		return false
	}
	_, isFunc := t.Underlying().(*types.Signature)
	return isFunc
}

// ContextKeySuffix ends the key of the values a context holds under one key type (contextKeyOf),
// which no variable's or field's key ends with.
const ContextKeySuffix = "{}"

// contextKeyOf is the key of the values a context.WithValue stores, and a Context.Value reads,
// under key, where key is the empty composite literal of a named struct type K (K{}): every value
// of K is that one key, so each store under K is a store of every read of K. It is "" for any
// other key, whose stores and reads the census cannot match.
func contextKeyOf(info *types.Info, key ast.Expr) string {
	literal, ok := ast.Unparen(key).(*ast.CompositeLit)
	if !ok || len(literal.Elts) > 0 {
		return ""
	}
	named, ok := types.Unalias(info.TypeOf(literal)).(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return ""
	}
	if _, isStruct := named.Underlying().(*types.Struct); !isStruct {
		return ""
	}
	return objectName(named.Obj()) + ContextKeySuffix
}

// contextStore reads c, a call of context.WithValue: the key contextKeyOf names, "" for any other
// call or key, and the value it stores there.
func contextStore(info *types.Info, c *ast.CallExpr) (key string, value ast.Expr) {
	fn := calledFunc(info, c)
	if fn == nil || fn.Pkg() == nil || fn.Pkg().Path() != "context" || fn.Name() != "WithValue" || len(c.Args) != 3 {
		return "", nil
	}
	return contextKeyOf(info, c.Args[1]), c.Args[2]
}

// contextLoad is the key contextKeyOf names of c, a call of context.Context's Value; "" for any
// other call or key.
func contextLoad(info *types.Info, c *ast.CallExpr) string {
	selector, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != "Value" || len(c.Args) != 1 {
		return ""
	}
	if method, ok := info.Uses[selector.Sel].(*types.Func); !ok || method.FullName() != "(context.Context).Value" {
		return ""
	}
	return contextKeyOf(info, c.Args[0])
}

// atomicFunc reports whether t is a sync/atomic.Pointer of a func type, which holds the func value
// its Store, Swap and CompareAndSwap are handed the address of, and whose Load answers that address.
func atomicFunc(t types.Type) bool {
	named, ok := types.Unalias(t).(*types.Named)
	if !ok || named.Obj().Pkg() == nil || named.Obj().Pkg().Path() != "sync/atomic" || named.Obj().Name() != "Pointer" || named.TypeArgs().Len() != 1 {
		return false
	}
	_, isFunc := named.TypeArgs().At(0).Underlying().(*types.Signature)
	return isFunc
}

// atomicStore reads c, a call that writes a sync/atomic.Pointer of a func type (atomicFunc): the
// pointer, and the func value it writes where c is handed that value's address, the nil it is
// handed where it is handed nil, which writes no function, and nil where it is handed any other
// pointer; ok is false for any other call.
func atomicStore(info *types.Info, c *ast.CallExpr) (pointer, value ast.Expr, ok bool) {
	selector, isSelector := ast.Unparen(c.Fun).(*ast.SelectorExpr)
	if !isSelector || !atomicFunc(info.TypeOf(selector.X)) {
		return nil, nil, false
	}
	at := -1
	switch selector.Sel.Name {
	case "Store", "Swap":
		at = 0
	case "CompareAndSwap":
		at = 1
	}
	if at < 0 || at >= len(c.Args) {
		return nil, nil, false
	}
	if address, isAddress := ast.Unparen(c.Args[at]).(*ast.UnaryExpr); isAddress && address.Op == token.AND {
		return selector.X, address.X, true
	}
	if info.Types[c.Args[at]].IsNil() {
		return selector.X, c.Args[at], true
	}
	return selector.X, nil, true
}

// atomicLoad is the sync/atomic.Pointer of a func type (atomicFunc) whose Load c is, nil for any
// other call.
func atomicLoad(info *types.Info, c *ast.CallExpr) ast.Expr {
	selector, isSelector := ast.Unparen(c.Fun).(*ast.SelectorExpr)
	if !isSelector || selector.Sel.Name != "Load" || len(c.Args) != 0 || !atomicFunc(info.TypeOf(selector.X)) {
		return nil
	}
	return selector.X
}

// varKey names a variable or a struct field the same way in every pass that can name it
// (Keyer.Key); and a variable no other package can name (a local, a field of a local type) by its
// package and its place.
func (b *builder) varKey(v *types.Var) string {
	if v.Pkg() == nil {
		return v.Name()
	}
	if key := b.keyer.Key(v); key != "" {
		return key
	}
	path := v.Pkg().Path()
	if p := b.pos(v.Pos()); p.File >= 0 && v.Pkg() == b.pass.Pkg {
		return fmt.Sprintf("%s@%s:%d:%d.%s", path, b.pkg.Files[p.File], p.Line, p.Column, v.Name())
	}
	return path + "@" + v.Name()
}

// Keyer names a variable or a struct field the same way in every pass that can name it (Key).
type Keyer struct {
	encoder *objectpath.Encoder
	fields  map[*types.Package]map[*types.Var]string
}

// NewKeyer is a Keyer with nothing read yet.
func NewKeyer() *Keyer {
	return &Keyer{encoder: new(objectpath.Encoder), fields: map[*types.Package]map[*types.Var]string{}}
}

// Key is v's key: a package-level variable by its package's path and its name, a field of a
// package-level named type (or of a package-level variable of a struct type) by that name and the
// fields that lead to it, and any other through objectpath; "" where none names it.
func (k *Keyer) Key(v *types.Var) string {
	if v.Pkg() == nil {
		return ""
	}
	path := v.Pkg().Path()
	if v.Parent() == v.Pkg().Scope() {
		return path + "." + v.Name()
	}
	if v.IsField() {
		if name, ok := k.fieldNames(v.Pkg())[v]; ok {
			return path + "." + name
		}
	}
	if encoded, err := k.encoder.For(v); err == nil {
		return path + "#" + string(encoded)
	}
	return ""
}

// fieldNames names each field of pkg's package-level named struct types, and of its package-level
// variables of a struct type, by the name of the type or variable and the fields that lead to it
// through struct types that are no named types.
func (k *Keyer) fieldNames(pkg *types.Package) map[*types.Var]string {
	if names, ok := k.fields[pkg]; ok {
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
	k.fields[pkg] = names
	return names
}
