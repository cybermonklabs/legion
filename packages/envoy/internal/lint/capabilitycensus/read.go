package capabilitycensus

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"path"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

// The packages and functions the census reads a refusal by, named as the program names them.
const (
	apiPath   = routes.APIPackage
	codePath  = program.CodePackage
	modelPath = report.ModulePath + "/internal/dispatch/model"
	storePath = report.ModulePath + "/internal/dispatch/store"
	pgxPath   = "github.com/jackc/pgx/v5"

	routeLayersName      = "api.server.routeLayers"
	judgeStepName        = "api.server.judgeStep"
	ruleAtCallOfName     = "api.ruleAtCallOf"
	judgeDeclarationName = "api.declareCapabilityJudge"
	writerListName       = "handlerErrorWriters"
	handlerErrorName     = "api.server.writeHandlerError"
	apiErrorName         = apiPath + ".apiError"
	notFoundName         = "github.com/jackc/pgx/v5.ErrNoRows"
	writeJSONName        = "api.WriteJSON"
	goingRoutesName      = "api.goingToolRoutesV2"
	// unreadRoutes is the subject of a fault of a route declaration the census reads no route off.
	unreadRoutes = "routes"
	// errgroupPath is the package whose Group runs each function its Go is given on a goroutine
	// its caller waits for (Wait), whose error the caller answers only through Wait's result: a
	// judge's walk counts that function only where the caller carries Wait's result (unread.go).
	errgroupPath = "golang.org/x/sync/errgroup"

	fromHandler = "its handler"
	fromLayers  = "routeLayers"
)

// fixedWriters write one refusal of their own on every call, so the function that calls one makes
// that refusal. handlerErrorWriters' writers that take no error join them.
var fixedWriters = []string{"api.refuseMissingScope"}

// rowTypes are the types of package model a read of the stored rows returns: a function that takes
// one decides on what a read loaded.
var rowTypes = []string{
	"Artifact", "ArtifactReview", "Ask", "Comment", "Handoff", "Issue", "IssueClaim", "Message",
	"Project", "SpecCheckResult", "Version",
}

// storeParameters are the parameter types a function reads the stored rows through.
var storeParameters = []string{apiPath + ".queryer", storePath + ".Queryer", "github.com/jackc/pgx/v5.Tx"}

// readReceivers are the types whose Query, QueryRow and SendBatch read the stored rows.
var readReceivers = program.DatabaseReceivers

// code is one code a refusal answers, as apicode declares it: its /api/v2 and /api/v1 names and
// its status; access names the access predicate whose false the write answers not found (404). A
// status written with no code (WriteJSON's) has no name.
type code struct {
	v2, v1 string
	status int
	access string
}

// unreadable is a code held in a local or a field, whose status the census cannot read.
var unreadable = code{}

func (c code) key() string {
	switch {
	case c.access != "":
		return c.access
	case c.v2 != "":
		return c.v2
	case c.v1 == "" && c.status != 0:
		return strconv.Itoa(c.status)
	}
	return c.v1
}

func (c code) String() string {
	switch {
	case c.access != "":
		return "404 (" + c.access + ")"
	case c.key() == "":
		return "a code it cannot read"
	case c.status == 0:
		return c.key() + " (status from its call)"
	case c.v2 == "" && c.v1 == "":
		return strconv.Itoa(c.status) + " (no code)"
	}
	return strconv.Itoa(c.status) + " " + c.key()
}

// refuses reports whether a code is a refusal: a 4xx, or one whose status the census cannot read.
func (c code) refuses() bool {
	return c.status == 0 || (c.status >= 400 && c.status < 500)
}

// redirects reports whether a code is a 3xx, which a status written on a write route refuses with,
// since a write that goes through answers a 2xx.
func (c code) redirects() bool {
	return c.status >= 300 && c.status < 400
}

func unionCodes(codes, more []code) []code {
	for _, each := range more {
		if !slices.Contains(codes, each) {
			codes = append(codes, each)
		}
	}
	return codes
}

func sortedCodes(codes []code) []code {
	return slices.SortedFunc(slices.Values(codes), func(x, y code) int {
		if x.status != y.status {
			return x.status - y.status
		}
		return strings.Compare(x.key(), y.key())
	})
}

// node is one function the walk can run: a function of package api, read from the pass's own
// syntax, with its summary where the program keeps it; or a function of another package, read from
// its summary alone.
type node struct {
	name string
	fn   *program.Func
	api  bool
	// object, lit, body and at are an api function's syntax: object for a declared one, lit for a
	// literal.
	object *types.Func
	lit    *ast.FuncLit
	body   *ast.BlockStmt
	at     token.Pos
	// declaring is the declared function of package api that holds a literal.
	declaring  *node
	params     []*types.Var
	paramTypes []types.Type
	calls      []*call
	literals   []*node
	// values are the values of the writes of each error field n's own body reads, made in other
	// functions: the origins the read carries, which a walk runs with n (fields.go).
	values   []fieldValue
	refusals []made
	// inherits marks a constructor (a refusal returned on every path) or a fixed writer: the
	// function that calls one makes its refusal, and it decides nothing itself.
	inherits bool
	// reads marks a function that reaches a read of the stored rows; readAt is where its own body
	// calls one that does, and readLocals the locals such a call assigns, by where.
	reads                                          bool
	readAt                                         []token.Pos
	readLocals                                     map[*types.Var]token.Pos
	takesStore, takesRow, takesWriter, callsAccess bool
	renders                                        bool
	unwraps                                        string
}

// call is one call a function's own body makes on its own goroutine and the functions it may run.
// A ruleAtCallOf call runs ruleAtCallOf alone: the rule it names counts as reached and is not
// entered.
type call struct {
	expr    *ast.CallExpr
	called  *types.Func
	site    *program.CallSite
	callees []*node
	atCall  bool
	// walk is what a walk enters at the call (readFuncCallees): its callees, but through a func
	// value only what the value can be on the route's own path, and each function the call passes
	// as an argument; startup is, for a parameter held where the value is read, each call of its
	// function and what it passes there, entered at this call where no route walks that call's
	// function; implements is, for a call of a method of an interface declared outside the
	// module, the types whose method each callee is, which a walk enters only once it admits one
	// (walk.admits).
	walk       []*node
	startup    []passedAt
	implements map[*node][]string
	// goes marks the call of a go statement: its function's result reaches no caller, so a judge's
	// walk counts nothing it runs (walk.callees).
	goes bool
}

// passedAt is a call of a function whose parameter holds a func value read elsewhere, by the
// function whose body makes the call, and the functions it passes there; scoped marks a parameter
// stored only into fields of types Census.RequestScoped names (requestScoped).
type passedAt struct {
	caller *node
	fns    []*node
	scoped bool
}

// made is one refusal a function's own body makes: its codes, or the index of the function's
// parameter that holds the code, read at each call site; sink marks one made at a sink (sink.go),
// read one that is a not-found, a pgx read's or a value use of pgx.ErrNoRows or of an error that
// holds it, a stored row's rule wherever it is made, cut the routes on which a route stop the
// error ran through holds it, and by, for a read's not-found, the function that hands the writer
// its error, without which a route's walk does not answer it.
type made struct {
	at         token.Pos
	codes      []code
	param      int
	sink, read bool
	cut        []string
	by         *node
}

func (n *node) readBefore(at token.Pos) bool {
	return slices.ContainsFunc(n.readAt, func(read token.Pos) bool { return read < at })
}

// exported reports whether another package names n: an exported function, or an exported method
// of an exported type.
func (n *node) exported() bool {
	name := n.name[strings.Index(n.name, ".")+1:]
	if _, literal := literalIn(n.name); literal {
		return false
	}
	for part := range strings.SplitSeq(name, ".") {
		if !token.IsExported(part) {
			return false
		}
	}
	return true
}

// reader reads the program as the census does, the same for every set of stops.
type reader struct {
	pass  *analysis.Pass
	prog  *program.Program
	nodes map[*program.Func]*node
	// api are package api's functions, by declaration, by literal and by site.
	byObject map[*types.Func]*node
	byLit    map[*ast.FuncLit]*node
	// ranged is the call each range statement of package api's syntax makes of the func value it
	// ranges over (rangeCall), and rangeOf the statement of each such call.
	ranged  map[*ast.RangeStmt]*ast.CallExpr
	rangeOf map[*ast.CallExpr]*ast.RangeStmt
	all     []*node
	named   map[string][]*node
	codes   map[string]code
	// held are the literals each function of the program holds in its own body (Func.Within), and
	// declares each declared function's literals at any depth (Func.Declaring).
	held, declares map[*program.Func][]*program.Func
	// mappedTypes and mappedVars are the error types and package-level errors that
	// writeHandlerError or a forwarding writer maps to a 4xx code, by "<path>.<name>";
	// refusalVars adds the package-level errors of package api whose initializer makes a refusal.
	mappedTypes  map[string][]code
	mappedVars   map[string][]code
	refusalVars  map[string][]code
	errorWriters []string
	// fieldWrites are each write package api makes of an error field of its own struct types,
	// fieldOpen the fields it writes in a form the census does not read, and exportedFields the
	// fields of its exported struct types, which another package can write (fields.go).
	fieldWrites    map[*types.Var][]fieldWrite
	fieldOpen      map[*types.Var]bool
	exportedFields map[*types.Var]bool
	// tests are the tests of an error each function's own body makes, as callerTests reads them.
	tests    map[*node][]callerTest
	problems []finding
	// sinkTable is what the census table says of the sinks; sinks, statuses, forwards,
	// errorForwards and errorLeaves are each function's reading of them (sink.go): its body as
	// program.Sink reads it, its WritesStatus sites, the statuses and codes its parameters hold that
	// it writes, the values its parameters bring that it hands a writer, and what each call hands a
	// writer, followed. notFound is each code a writer answers pgx.ErrNoRows with, and noRows each
	// package-level error a writer answers as it answers pgx.ErrNoRows.
	sinkTable     sinkTable
	sinks         map[*node]*program.Sink
	statuses      map[*node][]statusSite
	forwards      map[*node][]forward
	errorForwards map[*node][]value
	errorLeaves   map[*call][]value
	notFound      []code
	noRows        map[string]bool
	// replayed are the fields a ResponseWriter wrapper replays a status in, and replayStores each
	// store to one of another value than a constant below 400, by where (readReplayed);
	// statusFollowing is each call a status is followed into the returns of, along the current path.
	replayed        map[string]bool
	replayStores    map[token.Pos]bool
	statusFollowing map[*call]bool
	// walkStopped names each function of a walk stop, and routeStopped the routes each function of
	// a route stop is stopped on: an error such a function returns is the stop's, and the follow
	// ends there (follow).
	walkStopped  map[string]bool
	routeStopped map[string][]string
	// answered is each pgx read of one row of each function whose error the follow reaches from an
	// error writer (readAnswered), and sameReadBy each such read a same-read stop holds.
	answered   map[*node][]answeredRead
	sameReadBy map[*node][]answeredRead
	// The forms that carry no error a writer maps (readOutside): excluded is each package outside
	// the module the forms do not read, assigners the functions that change each package-level
	// variable, sentinels where each sentinel's declared value comes from, moduleTypes the module's
	// named types, and moduleContext whether a type of a package of the program's non-test files
	// implements context.Context with an Err of its own (Package.Contexts).
	excluded      map[string]bool
	assigners     map[string][]*node
	sentinels     map[string]sentinel
	moduleTypes   map[string]*types.Named
	moduleContext bool
	// rowTypes is each type of the module a function of the program hands on as a pgx.Row or a
	// pgx.CollectableRow (Package.Rows): the only types whose Scan a call through those interfaces
	// runs (rowCallees).
	rowTypes map[string]bool
	// oneRow is Census.OneRow and sameRead Census.SameRead: the statements whose read's not-found
	// is the database's own; built is Census.Built, and code the program's code its stops hash,
	// once read (builtPinned).
	oneRow   map[string]map[string]OneRowStop
	sameRead map[string]map[string]SameReadStop
	built    map[string]map[string]string
	code     *builtCode
	// keyer names the variables and fields a func value is held in (program.Keyer); callers is
	// each call of each function (callersOf); taken the functions the program takes as values
	// (takenAsValue); interfaces the values each interface of the module can hold
	// (outsideInterface); convertedRun the methods code outside the module can call (neverRuns).
	keyer        *program.Keyer
	callers      map[*node][]caller
	taken        map[string]bool
	interfaces   *interfaceValues
	convertedRun map[*program.Func]bool
	// funcsRead is what each func value of a call can be, returnsRead each function's returns
	// followed, and handedRead what each call hands a writer through each value a parameter of
	// its callee forwards, once each (callFuncs, argumentFuncs, returnLeaves, handed).
	funcsRead   map[funcsKey]funcs
	returnsRead map[followKey][]value
	handedRead  map[handedKey][]value
	// returnsReading is the depth of each function whose returns are being read (returnLeaves),
	// and returnsGuess what each gave the last time it was read while a read further out that it
	// leads back to was not done; returnsLow is the lowest depth a read led back to, and
	// returnsGrew whether a read gave other leaves than its guess.
	returnsReading map[followKey]int
	returnsGuess   map[followKey][]value
	returnsLow     int
	returnsGrew    bool
	// matches is whether each named type decides a match (decidesMatch), read once; matchers what
	// each error type's own Is or As method matches (readMatchers).
	matches  map[*types.Named]bool
	matchers map[*node]*matcher
	// production is each package path of the production closure (productionPath); attributed
	// whether each held parameter is attributable, read once; and converted each module type a
	// declared function converts to an interface (program.Package.Converted), by the function,
	// with the function nil for a package-level declaration and one no summary keeps.
	production map[string]bool
	attributed map[paramKey]bool
	converted  map[*program.Func][]string
	// declared is each module type a package-level declaration, or a function no summary keeps,
	// converts, by its package's path.
	declared map[string][]string
	// layerTable is routeLayerTable read row by row, with the calls its rows settle (readLayers).
	layerTable layerTable
	// seams is Census.Seams; seamsMet each seam a walk read a stored value of (storedFuncs),
	// seamStored each one a non-test file writes anything but a setter's parameter in, and
	// seamSetters, by seam, each function that sets it and that a function of the program calls;
	// mainWired is Census.DepsFields, and mainMet each entry beyond package api's Deps a walk read a
	// stored value of;
	// implementers is Census.Implementers, and implementersMet each entry a call a walk met names;
	// callbacks is Census.Callbacks; storedNames each variable's or field's key as the census names
	// it (storedName); batchCallbacks is Census.BatchCallbacks, and batchMet each entry a call of
	// the program runs through (storedFuncs); requestScopedTypes is Census.RequestScoped, and
	// paramStores each variable or field key a parameter of the program is stored into, read once
	// (requestScoped).
	seams              map[string]string
	seamsMet           map[string]bool
	seamStored         map[string]bool
	seamSetters        map[string]map[*node]bool
	mainWired          map[string]string
	mainMet            map[string]bool
	implementers       map[string][]string
	implementersMet    map[string]bool
	callbacks          map[string]Callback
	storedNames        map[string]string
	batchCallbacks     map[string]string
	batchMet           map[string]bool
	requestScopedTypes map[string]string
	paramStores        map[paramKey][]string
	// mappingReads is each 4xx mapping readMappings reads of an error declared outside the module,
	// and mappingUnread each branch it reads that maps by a test it cannot read (mappings.go).
	mappingReads  []mappingRead
	mappingUnread []mappingUnread
	// notFoundReads is Census.NotFoundReads, and noRowsRead each function whose value use of
	// pgx.ErrNoRows it held as a read's own not-found; noRowsHeld is each package-level error
	// whose initializer holds pgx.ErrNoRows (readRefusalVars).
	notFoundReads map[string]string
	noRowsRead    map[*node]bool
	noRowsHeld    map[string]bool
}

func newReader(pass *analysis.Pass, prog *program.Program, files []*ast.File, table Census) *reader {
	r := &reader{
		pass: pass, prog: prog, nodes: map[*program.Func]*node{}, byObject: map[*types.Func]*node{},
		byLit: map[*ast.FuncLit]*node{}, named: map[string][]*node{}, codes: map[string]code{},
		ranged: map[*ast.RangeStmt]*ast.CallExpr{}, rangeOf: map[*ast.CallExpr]*ast.RangeStmt{},
		held: map[*program.Func][]*program.Func{}, declares: map[*program.Func][]*program.Func{},
		mappedTypes: map[string][]code{}, mappedVars: map[string][]code{}, refusalVars: map[string][]code{}, tests: map[*node][]callerTest{},
		sinkTable: sinkTable{answerers: table.StatusAnswerers, readers: table.StatusReaders, noStatus: table.NoStatus, serveHTTP: table.ServeHTTP},
		sinks:     map[*node]*program.Sink{}, statuses: map[*node][]statusSite{}, forwards: map[*node][]forward{},
		errorForwards: map[*node][]value{}, errorLeaves: map[*call][]value{}, answered: map[*node][]answeredRead{}, sameReadBy: map[*node][]answeredRead{},
		statusFollowing: map[*call]bool{}, walkStopped: map[string]bool{}, routeStopped: map[string][]string{},
		oneRow: table.OneRow, sameRead: table.SameRead, built: table.Built, keyer: program.NewKeyer(),
		funcsRead: map[funcsKey]funcs{}, returnsRead: map[followKey][]value{}, handedRead: map[handedKey][]value{},
		returnsReading: map[followKey]int{}, returnsGuess: map[followKey][]value{}, matches: map[*types.Named]bool{},
		attributed: map[paramKey]bool{}, converted: map[*program.Func][]string{}, declared: map[string][]string{},
		seams: table.Seams, seamsMet: map[string]bool{}, seamStored: map[string]bool{}, seamSetters: map[string]map[*node]bool{},
		mainWired: table.DepsFields, mainMet: map[string]bool{}, storedNames: map[string]string{},
		batchCallbacks: table.BatchCallbacks, batchMet: map[string]bool{}, requestScopedTypes: table.RequestScoped,
		implementers: table.Implementers, implementersMet: map[string]bool{}, callbacks: table.Callbacks,
		notFoundReads: table.NotFoundReads, noRowsRead: map[*node]bool{}, noRowsHeld: map[string]bool{},
	}
	for _, pkg := range prog.Packages {
		for _, each := range pkg.Converted {
			if fn := prog.Function(pkg, each.Func); fn != nil {
				r.converted[fn] = append(r.converted[fn], pkg.Strings[each.Type])
			} else {
				r.declared[pkg.Path] = append(r.declared[pkg.Path], pkg.Strings[each.Type])
			}
		}
	}
	for name := range table.Walk {
		r.walkStopped[name] = true
	}
	for route, stops := range table.Routes {
		for name := range stops {
			r.routeStopped[name] = append(r.routeStopped[name], route)
		}
	}
	for _, fn := range prog.Functions {
		if fn.Within != nil {
			r.held[fn.Within] = append(r.held[fn.Within], fn)
		}
		if fn.Declaring != nil {
			r.declares[fn.Declaring] = append(r.declares[fn.Declaring], fn)
		}
	}
	r.rowTypes = map[string]bool{}
	for _, pkg := range prog.Packages {
		for _, each := range pkg.Rows {
			r.rowTypes[pkg.Strings[each]] = true
		}
	}
	r.declare(files)
	r.readFieldWrites(files)
	r.readCodes()
	r.readErrorWriters(files)
	for _, n := range r.all {
		r.readCalls(n)
	}
	r.readLayers(files, table)
	r.readFuncCallees()
	r.readReplayed(files)
	r.readForwards()
	r.readErrorForwards()
	r.readMappings()
	r.readNoRows(files)
	r.readOutside()
	r.readAnswered()
	r.readReads()
	for _, n := range r.all {
		r.readShape(n)
	}
	r.readRefusals(files)
	return r
}

func (r *reader) add(n *node) {
	r.all = append(r.all, n)
	r.named[n.name] = append(r.named[n.name], n)
}

// declare makes a node of each function and literal of package api's files and of each function
// of the program, a function of api one node with its summary.
func (r *reader) declare(files []*ast.File) {
	bySite := map[report.Site]*node{}
	ordinals := program.LiteralOrdinals(files)
	for _, file := range files {
		literals := func(root ast.Node, declaring *node) {
			ast.Inspect(root, func(visited ast.Node) bool {
				lit, ok := visited.(*ast.FuncLit)
				if !ok {
					return true
				}
				site, _ := report.SiteOf(r.pass, lit.Pos())
				n := &node{api: true, lit: lit, body: lit.Body, at: lit.Pos(), declaring: declaring}
				where := packageWhere(r.pass.Pkg.Name(), site.Path)
				if declaring != nil {
					where = declaring.name
				}
				n.name = literalName(ordinals[lit], where)
				if signature, ok := r.pass.TypesInfo.TypeOf(lit).(*types.Signature); ok {
					n.params, n.paramTypes = parameters(signature)
				}
				r.byLit[lit] = n
				bySite[site] = n
				r.add(n)
				return true
			})
		}
		for _, declared := range file.Decls {
			switch decl := declared.(type) {
			case *ast.GenDecl:
				literals(decl, nil)
			case *ast.FuncDecl:
				object, ok := r.pass.TypesInfo.Defs[decl.Name].(*types.Func)
				if !ok || decl.Body == nil {
					continue
				}
				site, _ := report.SiteOf(r.pass, decl.Pos())
				n := &node{name: funcName(object), api: true, object: object, body: decl.Body, at: decl.Pos()}
				n.params, n.paramTypes = parameters(object.Signature())
				r.byObject[object] = n
				bySite[site] = n
				r.add(n)
				literals(decl.Body, n)
			}
		}
	}
	for _, fn := range r.prog.Functions {
		if fn.Package.Path == apiPath {
			if n := bySite[fn.Package.Site(fn.Function.At)]; n != nil {
				n.fn = fn
				r.nodes[fn] = n
				continue
			}
		}
		n := &node{name: censusName(fn), fn: fn}
		n.renders = fn.Function.Shape&program.Renders != 0
		n.takesWriter = fn.Function.Shape&program.TakesWriter != 0
		if fn.Function.Unwraps > 0 {
			n.unwraps = fn.Package.Strings[fn.Function.Unwraps-1]
		}
		r.nodes[fn] = n
		r.add(n)
	}
}

// literalPrefix begins the census's name of every function literal (literalName).
const literalPrefix = "the function literal #"

// literalName is the census's name of a function literal, which each entry and pin of the census
// names it by: its place among the literals of where (program.LiteralOrdinals, which numbers the
// summaries' literals too), the function that declares it, or the file of a package-level
// declaration (packageWhere), as "the function literal #2 in api.server.writeComment". It holds no
// line, so an edit above the literal leaves each entry that names it standing, while a literal
// added or removed before it in where moves it to another place, as a rename would.
func literalName(ordinal int, where string) string {
	return literalPrefix + strconv.Itoa(ordinal) + " in " + where
}

// packageWhere is where a literal of a package-level declaration of package pkg in file is
// numbered, "rows.go of package api": its file, so a literal added to another file of the
// package moves none of the file's.
func packageWhere(pkg, file string) string {
	return path.Base(file) + " of package " + pkg
}

// literalIn is where of a literal's name (literalName); ok is false for any other name.
func literalIn(name string) (where string, ok bool) {
	rest, ok := strings.CutPrefix(name, literalPrefix)
	if !ok {
		return "", false
	}
	_, where, ok = strings.Cut(rest, " in ")
	return where, ok
}

// censusName is fn's name as the census writes it: Func.Name for a declared function, and
// literalName for a literal, whose Func.Name holds its line.
func censusName(fn *program.Func) string {
	if fn.Function.Name != "" {
		return fn.Name
	}
	where := packageWhere(fn.Package.Name, fn.Package.Site(fn.Function.At).Path)
	if fn.Declaring != nil {
		where = fn.Declaring.Name
	}
	return literalName(fn.Function.Ordinal, where)
}

func parameters(signature *types.Signature) ([]*types.Var, []types.Type) {
	var params []*types.Var
	var kinds []types.Type
	for param := range signature.Params().Variables() {
		params = append(params, param)
		kinds = append(kinds, param.Type())
	}
	return params, kinds
}

// funcName is a function's name as the program names it: "<package name>.<name>", a method's
// "<package name>.<receiver type>.<name>".
func funcName(fn *types.Func) string {
	name := fn.Name()
	if receiver := fn.Signature().Recv(); receiver != nil {
		if named := namedOf(receiver.Type()); named != nil {
			name = named.Obj().Name() + "." + name
		}
	}
	if fn.Pkg() == nil {
		return name
	}
	return fn.Pkg().Name() + "." + name
}

// namedOf is the named type t is or points to.
func namedOf(t types.Type) *types.Named {
	if pointer, ok := t.(*types.Pointer); ok {
		t = pointer.Elem()
	}
	if named, ok := t.(*types.Named); ok {
		return named.Origin()
	}
	return nil
}

// namedKey names the named type t is or points to by its package path and name.
func namedKey(t types.Type) string {
	named := namedOf(t)
	if named == nil || named.Obj().Pkg() == nil {
		return ""
	}
	return named.Obj().Pkg().Path() + "." + named.Obj().Name()
}

func objectKey(object types.Object) string {
	if object == nil || object.Pkg() == nil {
		return ""
	}
	return object.Pkg().Path() + "." + object.Name()
}

func isRowType(t types.Type) bool {
	for {
		switch inner := t.(type) {
		case *types.Pointer:
			t = inner.Elem()
			continue
		case *types.Slice:
			t = inner.Elem()
			continue
		}
		break
	}
	named, ok := t.(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == modelPath &&
		slices.Contains(rowTypes, named.Obj().Name())
}

var errorInterface = types.Universe.Lookup("error").Type().Underlying().(*types.Interface)

func isErrorType(t types.Type) bool {
	return t != nil && types.Implements(t, errorInterface)
}

func packageLevel(variable *types.Var) bool {
	return variable != nil && variable.Pkg() != nil && variable.Parent() == variable.Pkg().Scope()
}

// calledFunc is the function or method call names, instantiated or not, nil for a call through a
// value or a conversion.
func (r *reader) calledFunc(c *ast.CallExpr) *types.Func {
	info := r.pass.TypesInfo
	fun := ast.Unparen(c.Fun)
	switch generic := fun.(type) {
	case *ast.IndexExpr:
		fun = ast.Unparen(generic.X)
	case *ast.IndexListExpr:
		fun = ast.Unparen(generic.X)
	}
	var object types.Object
	switch fun := fun.(type) {
	case *ast.Ident:
		object = info.Uses[fun]
	case *ast.SelectorExpr:
		if selection, ok := info.Selections[fun]; ok {
			object = selection.Obj()
		} else {
			object = info.Uses[fun.Sel]
		}
	}
	fn, _ := object.(*types.Func)
	if fn == nil || fn.Pkg() == nil {
		return nil
	}
	return fn
}

func (r *reader) calledName(c *ast.CallExpr) string {
	if fn := r.calledFunc(c); fn != nil {
		return funcName(fn)
	}
	return ""
}

// objectVar is the variable an identifier or a qualified or selected name denotes.
func (r *reader) objectVar(expression ast.Expr) *types.Var {
	switch e := ast.Unparen(expression).(type) {
	case *ast.Ident:
		variable, _ := r.pass.TypesInfo.Uses[e].(*types.Var)
		return variable
	case *ast.SelectorExpr:
		variable, _ := r.pass.TypesInfo.Uses[e.Sel].(*types.Var)
		return variable
	}
	return nil
}

// typeName is the named type a type expression names.
func (r *reader) typeName(expression ast.Expr) *types.TypeName {
	value, ok := r.pass.TypesInfo.Types[expression]
	if !ok || !value.IsType() {
		return nil
	}
	if named := namedOf(value.Type); named != nil {
		return named.Obj()
	}
	return nil
}

func (r *reader) intConstant(expression ast.Expr) int {
	value := r.pass.TypesInfo.Types[expression].Value
	if value == nil || value.Kind() != constant.Int {
		return 0
	}
	number, _ := constant.Int64Val(value)
	return int(number)
}

// functionValue is the node a function value names: a literal, or a function or method named
// in place, instantiated or not; nil for a variable or any other value.
func (r *reader) functionValue(value ast.Expr) *node {
	expression := ast.Unparen(value)
	switch generic := expression.(type) {
	case *ast.IndexExpr:
		expression = ast.Unparen(generic.X)
	case *ast.IndexListExpr:
		expression = ast.Unparen(generic.X)
	}
	if lit, ok := expression.(*ast.FuncLit); ok {
		return r.byLit[lit]
	}
	if fn := r.valueFunc(expression); fn != nil {
		return r.nodeOf(fn)
	}
	return nil
}

// valueFunc is the function or method a function value names in place, instantiated or not; nil
// for a literal, a variable or any other value.
func (r *reader) valueFunc(value ast.Expr) *types.Func {
	expression := ast.Unparen(value)
	switch generic := expression.(type) {
	case *ast.IndexExpr:
		expression = ast.Unparen(generic.X)
	case *ast.IndexListExpr:
		expression = ast.Unparen(generic.X)
	}
	var object types.Object
	switch e := expression.(type) {
	case *ast.Ident:
		object = r.pass.TypesInfo.Uses[e]
	case *ast.SelectorExpr:
		if selection, ok := r.pass.TypesInfo.Selections[e]; ok {
			if selection.Kind() == types.FieldVal {
				return nil
			}
			object = selection.Obj()
		} else {
			object = r.pass.TypesInfo.Uses[e.Sel]
		}
	}
	fn, _ := object.(*types.Func)
	return fn
}

// nodeOf is the node of a declared function: package api's from its syntax, any other's from the
// summary; a function of another package the summary does not keep, which runs no refusal, is a
// node of its name alone.
func (r *reader) nodeOf(fn *types.Func) *node {
	fn = fn.Origin()
	if n := r.byObject[fn]; n != nil {
		return n
	}
	if fn.Pkg() == nil {
		return nil
	}
	name := funcName(fn)
	if found := r.prog.Func(fn.Pkg().Path(), name[strings.Index(name, ".")+1:]); found != nil {
		return r.nodes[found]
	}
	if held := r.named[name]; len(held) > 0 {
		return held[0]
	}
	n := &node{name: name, renders: program.Rendering(fn)}
	for param := range fn.Signature().Params().Variables() {
		if namedKey(param.Type()) == "net/http.ResponseWriter" {
			n.takesWriter = true
		}
	}
	r.add(n)
	return n
}

// readCodes reads each code apicode declares, with its names and its status.
func (r *reader) readCodes() {
	if pkg := r.prog.Package(codePath); pkg != nil {
		for _, declared := range pkg.Codes {
			arg := func(index int) string {
				if index < len(declared.Args) {
					return declared.Args[index]
				}
				return ""
			}
			status := func(index int) int {
				number, _ := strconv.Atoi(arg(index))
				return number
			}
			var each code
			switch declared.Form {
			case "both":
				each = code{v2: arg(0), v1: arg(0), status: status(1)}
			case "renamed":
				each = code{v2: arg(2), v1: arg(0), status: status(1)}
			case "v2Only":
				each = code{v2: arg(0), status: status(1)}
			case "v1Only":
				each = code{v1: arg(0), status: status(1)}
			case "statusFromCall":
				each = code{v2: arg(0), v1: arg(0)}
			default:
				continue
			}
			r.codes[codePath+"."+declared.Var] = each
		}
	}
	if len(r.codes) == 0 {
		r.problems = append(r.problems, finding{check: checkInput, subject: "apicode",
			message: "the census reads no code off package apicode: point it at the functions that declare a code (both, renamed, v2Only, v1Only, statusFromCall)"})
	}
}

func (r *reader) codeOf(variable *types.Var) (code, bool) {
	if variable == nil {
		return code{}, false
	}
	each, ok := r.codes[objectKey(variable)]
	return each, ok
}

// readErrorWriters reads writeHandlerError and its forwarding writers off the list that registers
// them (handlerErrorWriters), so a writer added there is a writer here.
func (r *reader) readErrorWriters(files []*ast.File) {
	for _, file := range files {
		for _, declared := range file.Decls {
			fn, ok := declared.(*ast.FuncDecl)
			if !ok || fn.Body == nil || !mentions(fn.Body, writerListName) {
				continue
			}
			ast.Inspect(fn.Body, func(visited ast.Node) bool {
				literal, ok := visited.(*ast.CompositeLit)
				if !ok {
					return true
				}
				if _, list := literal.Type.(*ast.ArrayType); !list {
					return true
				}
				for _, element := range literal.Elts {
					if writer := r.functionValue(element); writer != nil {
						r.errorWriters = append(r.errorWriters, writer.name)
					}
				}
				return false
			})
		}
	}
	if !slices.Contains(r.errorWriters, handlerErrorName) {
		r.problems = append(r.problems, finding{check: checkInput, subject: "api." + writerListName,
			message: "the census reads no " + handlerErrorName + " off the list " + writerListName + ": point it at the list that names writeHandlerError and its forwarding writers"})
	}
}

func mentions(root ast.Node, name string) bool {
	found := false
	ast.Inspect(root, func(visited ast.Node) bool {
		if ident, ok := visited.(*ast.Ident); ok && ident.Name == name {
			found = true
		}
		return !found
	})
	return found
}
