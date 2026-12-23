package program

import (
	"go/ast"
	"go/token"
	"go/types"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

const (
	docsPackage       = report.ModulePath + "/internal/dispatch/docs"
	copyLockConstant  = "projectCopiesLock"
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

var rawQueryReads = []string{"net/url.Query", "net/url.RawQuery", "net/http.FormValue", "net/http.Form", "net/http.ParseForm"}

var poolStatementMethods = []string{"Begin", "BeginCurrent", "BeginFunc", "BeginTx", "CopyFrom", "Exec", "Query", "QueryRow", "SendBatch"}

var storeWriters = graphstoretest.WriteFunctions()

type builder struct {
	pass     *analysis.Pass
	fold     *sqltext.Result
	pkg      *Package
	sources  []*ast.File
	live     map[Ref]bool
	carriers map[Ref][]int
	nodes    []*node
	declared map[*types.Func]*node
	literals map[*ast.FuncLit]*node
	files    map[string]int
	places   map[*token.File]int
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

type node struct {
	object                                  *types.Func
	lit                                     *ast.FuncLit
	body                                    *ast.BlockStmt
	at                                      token.Pos
	name                                    string
	receiver                                string
	declaring                               *node
	ordinal                                 int
	within                                  *node
	goes                                    bool
	sig                                     *types.Signature
	calls                                   []*call
	parents                                 map[ast.Node]ast.Node
	assigned                                map[int]bool
	uses                                    []parameterUse
	carries                                 map[int]bool
	interfaceMethods                        []string
	census                                  []censusSite
	unwraps                                 string
	leaves                                  []leaveSite
	statuses                                []StatusSite
	returns                                 []Returns
	funcReturns                             []Returns
	sink                                    *Sink
	assigns                                 []*types.Var
	keeping                                 *Keeping
	effects, handler, check, live, recorded bool
	index                                   int
	function                                Function
}

type call struct {
	expr         *ast.CallExpr
	flags        Flags
	first        int
	after        bitset
	names        target
	variable     *types.Var
	passed       []target
	passedAt     []int
	handed       []*types.Var
	handedAt     []int
	field        *types.Var
	throughValue bool
	ranges       *ast.RangeStmt
	live         bool
	index        int
}

type target struct {
	node   *node
	fn     *types.Func
	iface  *types.Func
	within *types.Named
}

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

func Holds(fn *Function) bool {
	return len(fn.Calls) > 0 || len(fn.Statements) > 0 || len(fn.Pools) > 0 || len(fn.Interfaces) > 0 || len(fn.RawQueries) > 0 ||
		len(fn.Builds) > 0 || len(fn.Projections) > 0 || len(fn.RuntimeWrites) > 0 || len(fn.StoreWrites) > 0 ||
		len(fn.DecisionChecks) > 0 || len(fn.Census) > 0 || fn.Shape&TakesCode != 0
}

// carriedLive is, for each function of pkg, a summary the closure carries, whether a call of it can
// run something a rule reads: it holds a call or an effect, it returns an error or a code
// (Returns) or a func value (FuncReturns) that is no nil and no value the census cannot follow,
// which a caller's read of the call's result follows into, as the summary of its own package
// counts it (readEffects), it writes a parameter into a variable or a field (a Store's Params),
// whose calls the census follows the parameter at (storedParamHolder), or it holds a literal that
// can, which the census walks with it, one of a go statement among them.
func carriedLive(pkg *Package) []bool {
	live := make([]bool, len(pkg.Functions))
	followed := func(each Returned) bool {
		return slices.ContainsFunc(each.From, func(read Read) bool { return read.Kind != ReadNil && read.Kind != ReadUnread })
	}
	for index := range pkg.Functions {
		fn := &pkg.Functions[index]
		live[index] = Holds(fn) || slices.ContainsFunc(fn.Returns, followed) || slices.ContainsFunc(fn.FuncReturns, followed)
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
	ordinals := LiteralOrdinals(b.sources)
	for _, n := range b.nodes {
		if n.lit != nil {
			n.ordinal = ordinals[n.lit]
		}
	}
}

// LiteralOrdinals is each function literal of files with its Function.Ordinal, the one numbering
// of literals the summary and the capability census share: its place among the literals of the
// declared function whose body holds it, at any depth, or, for a literal of a package-level
// declaration, among those of its file; counted from 1 in the source's order, an outer literal
// before those inside it.
func LiteralOrdinals(files []*ast.File) map[*ast.FuncLit]int {
	ordinals := map[*ast.FuncLit]int{}
	for _, file := range files {
		inFile := 0
		for _, declared := range file.Decls {
			inFunction := 0
			count := &inFile
			root := ast.Node(declared)
			if decl, ok := declared.(*ast.FuncDecl); ok {
				if decl.Body == nil {
					continue
				}
				count, root = &inFunction, decl.Body
			}
			ast.Inspect(root, func(visited ast.Node) bool {
				if lit, ok := visited.(*ast.FuncLit); ok {
					*count++
					ordinals[lit] = *count
				}
				return true
			})
		}
	}
	return ordinals
}

// LiteralCode is the hash of a function literal's code, printed with no comments (codeHash), the one
// hash of a literal the summary (Function.Code) and the capability census pin it by.
func LiteralCode(fset *token.FileSet, lit *ast.FuncLit) string {
	return codeHash(fset, lit)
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

func guardName(fn *types.Func) string {
	if fn.Pkg() == nil {
		return functionName(fn)
	}
	return fn.Pkg().Name() + "." + functionName(fn)
}

func receiverOf(decl *ast.FuncDecl) string {
	name, pointer, ok := astread.Receiver(decl)
	if ok && pointer {
		return "*" + name
	}
	return name
}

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

func (b *builder) keep() {
	for _, n := range b.nodes {
		n.live = n.effects
	}
	for _, n := range b.nodes {
		if holder := b.storedParamHolder(n); holder != nil {
			n.live, holder.live = true, true
		}
	}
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

func bodyLive(c *call) bool {
	return c.names.node != nil && c.names.node.live ||
		slices.ContainsFunc(c.passed, func(t target) bool { return t.node != nil && t.node.live })
}

func (b *builder) callLive(c *call) bool {
	return c.variable != nil || c.throughValue || len(c.handed) > 0 || b.targetLive(c.names) || slices.ContainsFunc(c.passed, b.targetLive) ||
		hooked(b.pass.TypesInfo, c.expr)
}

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
