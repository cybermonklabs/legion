package capabilitycensus

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"net/http"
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
	// fieldWrites are each write package api makes of an error field of its own struct types, and
	// fieldOpen the fields it writes in a form the census does not read (fields.go).
	fieldWrites map[*types.Var][]fieldWrite
	fieldOpen   map[*types.Var]bool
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
	r.readLayers(files)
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
	for _, file := range files {
		packageLevel := 0
		literals := func(root ast.Node, declaring *node) {
			ordinal := 0
			ast.Inspect(root, func(visited ast.Node) bool {
				lit, ok := visited.(*ast.FuncLit)
				if !ok {
					return true
				}
				site, _ := report.SiteOf(r.pass, lit.Pos())
				n := &node{api: true, lit: lit, body: lit.Body, at: lit.Pos(), declaring: declaring}
				if declaring != nil {
					ordinal++
					n.name = literalName(ordinal, declaring.name)
				} else {
					packageLevel++
					n.name = literalName(packageLevel, packageWhere(r.pass.Pkg.Name(), site.Path))
				}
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
// names it by: its place among the literals of where (program.Function.Ordinal), the function that
// declares it, or the file of a package-level declaration (packageWhere), as "the function literal
// #2 in api.server.writeComment". It holds no line, so an edit above the literal leaves each entry
// that names it standing, while a literal added or removed before it in where moves it to another
// place, as a rename would.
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

// readCalls reads the calls each function's own body makes and the literals the walk enters with
// it, a go statement's and an asynchronous call's among them, which the walk reads as the caller's
// own work: an api function's from its syntax, any other's from its summary.
func (r *reader) readCalls(n *node) {
	if n.api {
		r.readOwnCalls(n)
		return
	}
	if n.fn == nil {
		return
	}
	for _, site := range n.fn.Calls {
		c := &call{site: site, goes: site.Call.Flags&program.InGo != 0}
		for callee := range site.Targets() {
			if each := r.nodes[callee]; each != nil && !each.renders && r.rowCallee(site, each) {
				c.callees = append(c.callees, each)
			}
		}
		r.hookCallees(c)
		r.readImplements(c)
		n.calls = append(n.calls, c)
	}
	for _, fn := range r.held[n.fn] {
		n.literals = append(n.literals, r.nodes[fn])
	}
}

// hookCallees adds to c's callees each function the hooks of a call of a method that
// program's hookErrors names run (CallSite.Hooks), which the call runs inside the method.
func (r *reader) hookCallees(c *call) {
	for _, hook := range c.site.Hooks {
		for _, fn := range hook.Funcs {
			if each := r.nodes[fn]; each != nil && !each.renders && !slices.Contains(c.callees, each) {
				c.callees = append(c.callees, each)
			}
		}
	}
}

// rowCallee reports whether callee is a function a call site may run: any, but for a call of
// pgx.Row's or pgx.CollectableRow's Scan through the interface, which runs only the Scan of a type
// a function of the program hands on as one of those (rowTypes), the only types a row the call
// reads can be.
func (r *reader) rowCallee(site *program.CallSite, callee *node) bool {
	if site.Callee.Path != pgxPath || (site.Callee.Name != "Row.Scan" && site.Callee.Name != "CollectableRow.Scan") {
		return true
	}
	var receiver string
	switch {
	case callee.object != nil:
		if recv := callee.object.Signature().Recv(); recv != nil {
			if named := namedOf(recv.Type()); named != nil {
				receiver = objectKey(named.Obj())
			}
		}
	case callee.fn != nil:
		receiver = callee.fn.Package.Path + "." + strings.TrimPrefix(callee.fn.Function.Receiver, "*")
	}
	return r.rowTypes[receiver]
}

// readOwnCalls reads an api function's calls from its syntax, a range statement's call of the
// func value it ranges over among them (rangeCall), each matched to the call the summary keeps at
// its place, and the literals its body declares that the walk enters with it.
func (r *reader) readOwnCalls(n *node) {
	var sites map[report.Site][]*program.CallSite
	if n.fn != nil {
		sites = map[report.Site][]*program.CallSite{}
		for _, site := range n.fn.Calls {
			sites[site.Site()] = append(sites[site.Site()], site)
		}
	}
	goes := map[*ast.CallExpr]bool{}
	ast.Inspect(n.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			if lit := r.byLit[x]; lit != nil {
				n.literals = append(n.literals, lit)
			}
			return false
		case *ast.GoStmt:
			goes[x.Call] = true
		case *ast.CallExpr:
			c := r.callOf(x, sites)
			c.goes = goes[x]
			n.calls = append(n.calls, c)
		case *ast.RangeStmt:
			if made := r.rangeCall(x); made != nil {
				n.calls = append(n.calls, r.callOf(made, sites))
			}
		}
		return true
	})
}

// callOf is c with the functions it may run: those of the call the summary keeps at its place, but
// a method that renders or unwraps a value, which answers for no refusal, and a function a call of
// pgx is passed, which the sink follows into its returns where a collector calls it back
// (calledBack) and no walk enters. A call of ruleAtCallOf runs ruleAtCallOf alone.
func (r *reader) callOf(c *ast.CallExpr, sites map[report.Site][]*program.CallSite) *call {
	fn := r.calledFunc(c)
	each := &call{expr: c, called: fn}
	if site, arity, ok := r.callPlace(c); ok {
		name := ""
		if fn != nil {
			name = r.siteName(fn)
		}
		for _, held := range sites[site] {
			if held.Name == name && held.Call.Arity == arity {
				each.site = held
				break
			}
		}
	}
	if fn != nil && program.Rendering(fn) {
		return each
	}
	if each.site == nil {
		return each
	}
	if fn != nil && funcName(fn) == ruleAtCallOfName {
		each.atCall = true
		for _, callee := range each.site.Named {
			each.callees = append(each.callees, r.nodes[callee])
		}
		return each
	}
	targets := each.site.Targets()
	if each.collects() {
		targets = each.site.Runs()
	}
	for callee := range targets {
		if node := r.nodes[callee]; node != nil && !node.renders && r.rowCallee(each.site, node) {
			each.callees = append(each.callees, node)
		}
	}
	r.hookCallees(each)
	r.readImplements(each)
	return each
}

// rangeCall is the call x, a range statement of package api's syntax over a func value, makes of
// that value (program.RangeCall), made once; nil for a range over any other value.
func (r *reader) rangeCall(x *ast.RangeStmt) *ast.CallExpr {
	if made, ok := r.ranged[x]; ok {
		return made
	}
	made := program.RangeCall(r.pass.TypesInfo, x)
	r.ranged[x] = made
	if made != nil {
		r.rangeOf[made] = x
	}
	return made
}

// callPlace is where the summary keeps c, a call of package api's syntax, and how many arguments
// it passes there: a range statement's call (rangeCall) at its range keyword, with the loop body
// as its one argument.
func (r *reader) callPlace(c *ast.CallExpr) (report.Site, int, bool) {
	at, arity := c.Pos(), len(c.Args)
	if ranged := r.rangeOf[c]; ranged != nil {
		at, arity = ranged.Range, 1
	}
	site, ok := report.SiteOf(r.pass, at)
	return site, arity, ok
}

// collects reports whether c is a call of pgx, whose callees are the functions it runs, and none it
// is passed, which its collector calls back and no walk enters (calledBack).
func (c *call) collects() bool {
	return c != nil && c.site != nil && c.site.Callee.Path == pgxPath
}

// siteName is fn as a call site of the summary names what it calls (program.CallSite.Name):
// funcName, but for a function or a concrete method of a package outside the program, which no
// summary carries the name of, by its package's path, and for a method an interface literal
// declares, which no type names, by its own name alone.
func (r *reader) siteName(fn *types.Func) string {
	name := funcName(fn)
	if recv := fn.Signature().Recv(); recv != nil && types.IsInterface(recv.Type()) {
		if namedOf(recv.Type()) == nil {
			return fn.Name()
		}
		return name
	}
	if r.prog.Package(fn.Pkg().Path()) != nil {
		return name
	}
	return fn.Pkg().Path() + strings.TrimPrefix(name, fn.Pkg().Name())
}

// readMappings reads which error types and package-level errors writeHandlerError and the
// forwarding writers map to a 4xx code: each branch of theirs, and of the helpers of package api
// they call, that tests an error with errors.As or errors.Is, directly or through a helper
// (refusalWords[T], widerThanParentWords, docs.IsTooLarge), maps what it tests to the codes it
// writes, read in the branch and in the helpers it calls (editPreconditionBody,
// preconditionBody). It keeps each such mapping of an error declared outside the module, and each
// branch that maps by a test it cannot read, for the census table to name (mappingFaults).
func (r *reader) readMappings() {
	mappers := map[*node]bool{}
	for _, name := range r.errorWriters {
		for _, writer := range r.named[name] {
			if !writer.api {
				continue
			}
			mappers[writer] = true
			for _, c := range writer.calls {
				if helper := r.helper(c.expr); helper != nil && helper.api {
					mappers[helper] = true
				}
			}
		}
	}
	for mapper := range mappers {
		ast.Inspect(mapper.body, func(visited ast.Node) bool {
			switch x := visited.(type) {
			case *ast.IfStmt:
				tests := r.errorTests(x.Init, 0, nil)
				r.mapBranch(mapper, x.Pos(), append(tests, r.errorTests(x.Cond, 0, nil)...), x.Body)
			case *ast.SwitchStmt:
				for _, clause := range x.Body.List {
					var tests []tested
					for _, expression := range clause.(*ast.CaseClause).List {
						if x.Tag != nil {
							tests = append(tests, r.caseTests(x.Tag, expression)...)
							continue
						}
						tests = append(tests, r.errorTests(expression, 0, nil)...)
					}
					r.mapBranch(mapper, clause.Pos(), tests, &ast.BlockStmt{List: clause.(*ast.CaseClause).Body})
				}
			case *ast.TypeSwitchStmt:
				onError := r.switchesOnError(x)
				for _, clause := range x.Body.List {
					var tests []tested
					for _, expression := range clause.(*ast.CaseClause).List {
						name := r.typeName(expression)
						switch {
						case name != nil && !(onError && types.IsInterface(name.Type())):
							tests = append(tests, tested{name: objectKey(name), isType: true})
						case onError && !r.pass.TypesInfo.Types[expression].IsNil():
							tests = append(tests, tested{unread: "a type switch case " + types.ExprString(expression)})
						}
					}
					r.mapBranch(mapper, clause.Pos(), tests, &ast.BlockStmt{List: clause.(*ast.CaseClause).Body})
				}
			}
			return true
		})
	}
}

// tested is a type or a package-level variable an error is tested for, by "<path>.<name>"; or,
// where unread is set, a test the census cannot read, as the source writes it.
type tested struct {
	name   string
	isType bool
	unread string
}

// mapBranch maps each error tests names to the refusal codes body, a branch of in's at at,
// writes; the codes it maps pgx.ErrNoRows to are notFound. A mapping of an error declared outside
// the module, and a branch with a test the census cannot read, are kept for mappingFaults.
func (r *reader) mapBranch(in *node, at token.Pos, tests []tested, body ast.Node) {
	if len(tests) == 0 {
		return
	}
	var codes []code
	for _, each := range r.branchCodes(in, body, 0, map[*node]bool{}) {
		if each.refuses() && !slices.Contains(codes, each) {
			codes = append(codes, each)
		}
	}
	if len(codes) == 0 {
		return
	}
	var unread []string
	for _, test := range tests {
		switch {
		case test.unread != "":
			unread = append(unread, test.unread)
			continue
		case test.isType:
			r.mappedTypes[test.name] = unionCodes(r.mappedTypes[test.name], codes)
		case test.name == notFoundName:
			r.notFound = unionCodes(r.notFound, codes)
		default:
			r.mappedVars[test.name] = unionCodes(r.mappedVars[test.name], codes)
		}
		if !report.InModule(packageOf(test.name)) {
			r.mappingReads = append(r.mappingReads, mappingRead{in: in, at: at, err: test.name, codes: codes})
		}
	}
	if len(unread) > 0 {
		r.mappingUnread = append(r.mappingUnread, mappingUnread{in: in, at: at, tests: slices.Compact(slices.Sorted(slices.Values(unread))), codes: codes})
	}
}

// errorTests is what root tests an error for: the type errors.As reads into or a type assertion
// asserts, the package-level error errors.Is or == compares with, and, for any other call, its
// type arguments, its package-level error arguments and the tests of the helper it calls, to two
// helpers deep. Each test of an error it cannot read is an unread test: errors.Is against any
// other value, errors.As into an interface or any other target, == or != between an error and any
// other value than nil, an assertion of an error to an interface; and a call given an error of a
// helper past that depth, of a method of an interface, through a func value, or of a function
// outside the module that answers a bool. In a helper's body, whose parameters are params, an
// errors.Is against a parameter, and an errors.As or an assertion into a type parameter, are read
// at each call of the helper, by the argument it passes there (targetParams) and by its type
// arguments.
func (r *reader) errorTests(root ast.Node, depth int, params []*types.Var) []tested {
	if root == nil {
		return nil
	}
	info := r.pass.TypesInfo
	var tests []tested
	unread := func(expression ast.Expr, why string) {
		tests = append(tests, tested{unread: types.ExprString(expression) + why})
	}
	ast.Inspect(root, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.BinaryExpr:
			if x.Op != token.EQL && x.Op != token.NEQ {
				return true
			}
			named := false
			for _, operand := range []ast.Expr{x.X, x.Y} {
				if variable := r.objectVar(operand); packageLevel(variable) && isErrorType(variable.Type()) {
					tests = append(tests, tested{name: objectKey(variable)})
					named = true
				}
			}
			if !named && r.comparesError(x) {
				unread(x, "")
			}
			return true
		case *ast.TypeAssertExpr:
			if x.Type == nil || !r.errorValue(x.X) || typeParameter(info.TypeOf(x.Type)) {
				return true
			}
			if name := r.typeName(x.Type); name != nil && !types.IsInterface(name.Type()) {
				if key := objectKey(name); key != apiErrorName {
					tests = append(tests, tested{name: key, isType: true})
				}
			} else {
				unread(x, ", an assertion to an interface")
			}
			return true
		}
		c, ok := visited.(*ast.CallExpr)
		if !ok {
			return true
		}
		fn := r.calledFunc(c)
		switch {
		case fn != nil && fn.Pkg().Path() == "errors" && fn.Name() == "As" && len(c.Args) == 2:
			var variable *types.Var
			if target, ok := ast.Unparen(c.Args[1]).(*ast.UnaryExpr); ok && target.Op == token.AND {
				variable = r.objectVar(target.X)
			}
			key := ""
			if variable != nil && !types.IsInterface(variable.Type()) {
				key = namedKey(variable.Type())
			}
			switch {
			case variable != nil && typeParameter(variable.Type()):
			case key == "":
				unread(c, ", errors.As into an interface or a target the census cannot name")
			case key != apiErrorName:
				tests = append(tests, tested{name: key, isType: true})
			}
		case fn != nil && fn.Pkg().Path() == "errors" && fn.Name() == "Is" && len(c.Args) == 2:
			variable := r.objectVar(c.Args[1])
			switch {
			case packageLevel(variable):
				tests = append(tests, tested{name: objectKey(variable)})
			case variable != nil && slices.Contains(params, variable), info.Types[c.Args[1]].IsNil():
			default:
				unread(c, ", errors.Is against no package-level error")
			}
		default:
			var arguments []ast.Expr
			switch generic := ast.Unparen(c.Fun).(type) {
			case *ast.IndexExpr:
				arguments = []ast.Expr{generic.Index}
			case *ast.IndexListExpr:
				arguments = generic.Indices
			}
			for _, argument := range arguments {
				if name := r.typeName(argument); name != nil {
					tests = append(tests, tested{name: objectKey(name), isType: true})
				}
			}
			for _, argument := range c.Args {
				if variable := r.objectVar(argument); packageLevel(variable) && isErrorType(variable.Type()) && objectKey(variable) != notFoundName {
					tests = append(tests, tested{name: objectKey(variable)})
				}
			}
			given := slices.ContainsFunc(c.Args, r.errorValue)
			switch {
			case fn == nil:
				if given && r.callsValue(c) {
					unread(c, ", a call through a func value")
				}
			case program.Rendering(fn):
			case fn.Signature().Recv() != nil && types.IsInterface(fn.Signature().Recv().Type()):
				if given {
					unread(c, ", a method of an interface")
				}
			case !report.InModule(fn.Pkg().Path()):
				if given && answersBool(fn) {
					unread(c, ", a function outside the module")
				}
			case depth < 2:
				if helper := r.helper(c); helper != nil {
					tests = append(tests, r.helperTests(helper, depth+1)...)
					for _, index := range r.targetParams(helper) {
						if index >= len(c.Args) {
							continue
						}
						variable := r.objectVar(c.Args[index])
						if !packageLevel(variable) && !info.Types[c.Args[index]].IsNil() {
							unread(c.Args[index], ", the error "+helper.name+" tests with errors.Is")
						}
					}
				}
			case given:
				unread(c, ", a helper past the census's depth of two calls")
			}
		}
		return true
	})
	return tests
}

// helperTests is errorTests of helper's whole body: package api's from its syntax, any other's
// from the summaries of it and of the literals it declares, where a call given an error that
// resolves to no one function of the module, or one past the census's depth, is an unread test.
func (r *reader) helperTests(helper *node, depth int) []tested {
	if helper.api {
		return r.errorTests(helper.body, depth, helper.params)
	}
	var tests []tested
	for _, held := range r.bodyOf(helper) {
		for _, site := range held.Function.Census {
			name := held.Package.Strings[site.Name]
			switch {
			case site.Kind == program.TestsType && name != apiErrorName:
				tests = append(tests, tested{name: name, isType: true})
			case site.Kind == program.TestsVar && name != notFoundName:
				tests = append(tests, tested{name: name})
			}
		}
		for _, site := range held.Calls {
			callee := r.summaryHelper(site)
			switch {
			case len(site.Call.Errors) == 0:
				if callee != nil && depth < 2 {
					tests = append(tests, r.helperTests(callee, depth+1)...)
				}
			case callee == nil && (site.Call.Var > 0 || len(site.Named) > 1):
				tests = append(tests, tested{unread: "a call of " + calledText(site) + " in " + helper.name + ", which runs no one function of the module"})
			case callee != nil && depth < 2:
				tests = append(tests, r.helperTests(callee, depth+1)...)
			case callee != nil:
				tests = append(tests, tested{unread: "a call of " + callee.name + " in " + helper.name + ", a helper past the census's depth of two calls"})
			}
		}
	}
	return tests
}

// bodyOf is the summary of n, a function of another package, and of each literal it declares: what
// its whole body holds.
func (r *reader) bodyOf(n *node) []*program.Func {
	if n.fn == nil {
		return nil
	}
	return append([]*program.Func{n.fn}, r.declares[n.fn]...)
}

// helper is the body a call runs as a helper: the function or concrete method it names, and none
// for an interface method or a method that renders a value, whose implementations map nothing of
// the writer's.
func (r *reader) helper(c *ast.CallExpr) *node {
	fn := r.calledFunc(c)
	if fn == nil || program.Rendering(fn) {
		return nil
	}
	if receiver := fn.Signature().Recv(); receiver != nil && types.IsInterface(receiver.Type()) {
		return nil
	}
	return r.nodeOf(fn)
}

// summaryHelper is helper for a call of another package's function, read from its summary.
func (r *reader) summaryHelper(site *program.CallSite) *node {
	if site.Call.Names.Func == 0 || site.Call.Var > 0 || len(site.Named) != 1 {
		return nil
	}
	callee := r.nodes[site.Named[0]]
	if callee == nil || callee.renders {
		return nil
	}
	return callee
}

// branchCodes is every code body, a branch of in's, names, and the helpers it calls name, but a
// function that writes a status or a code it is given (forwards), whose refusal is the code its
// argument names, read as sink.go reads it, and the error writers, which write every code.
func (r *reader) branchCodes(in *node, body ast.Node, depth int, seen map[*node]bool) []code {
	var codes []code
	ast.Inspect(body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.Ident:
			if variable, ok := r.pass.TypesInfo.Uses[x].(*types.Var); ok {
				if each, ok := r.codeOf(variable); ok {
					codes = append(codes, each)
				}
			}
		case *ast.CallExpr:
			helper := r.helper(x)
			if helper != nil && len(r.forwards[helper]) > 0 {
				for _, f := range r.forwards[helper] {
					written, passed := r.passedArgs(in, x.Args, f)
					codes = append(codes, written...)
					if len(passed) > 0 {
						codes = append(codes, unreadable)
					}
				}
				return true
			}
			if depth >= 2 || slices.Contains(r.errorWriters, r.calledName(x)) {
				return true
			}
			if helper != nil && !seen[helper] {
				seen[helper] = true
				codes = append(codes, r.helperCodes(helper, depth+1, seen)...)
			}
		}
		return true
	})
	return codes
}

// helperCodes is branchCodes of helper's whole body: package api's from its syntax, any other's
// from the codes its summaries name.
func (r *reader) helperCodes(helper *node, depth int, seen map[*node]bool) []code {
	if helper.api {
		return r.branchCodes(helper, helper.body, depth, seen)
	}
	var codes []code
	for _, held := range r.bodyOf(helper) {
		for _, site := range held.Function.Census {
			if site.Kind != program.NamesCode {
				continue
			}
			if each, ok := r.codes[held.Package.Strings[site.Name]]; ok {
				codes = append(codes, each)
			}
		}
		if depth >= 2 {
			continue
		}
		for _, site := range held.Calls {
			if callee := r.summaryHelper(site); callee != nil && !seen[callee] && !slices.Contains(r.errorWriters, callee.name) {
				seen[callee] = true
				codes = append(codes, r.helperCodes(callee, depth+1, seen)...)
			}
		}
	}
	return codes
}

// readReads marks each function that reaches a read of the stored rows, through the program, and
// where each api body calls one.
func (r *reader) readReads() {
	callers := map[*node][]*node{}
	var queue []*node
	for _, n := range r.all {
		for _, c := range n.calls {
			for _, callee := range c.callees {
				callers[callee] = append(callers[callee], n)
			}
		}
		if r.readsItself(n) {
			n.reads = true
			queue = append(queue, n)
		}
	}
	for len(queue) > 0 {
		reached := queue[0]
		queue = queue[1:]
		for _, caller := range callers[reached] {
			if !caller.reads {
				caller.reads = true
				queue = append(queue, caller)
			}
		}
	}
	for _, n := range r.all {
		if !n.api {
			continue
		}
		n.readLocals = map[*types.Var]token.Pos{}
		for _, c := range n.calls {
			if r.reaches(c) {
				n.readAt = append(n.readAt, c.expr.Pos())
			}
		}
		ast.Inspect(n.body, func(visited ast.Node) bool {
			var targets, values []ast.Expr
			switch x := visited.(type) {
			case *ast.FuncLit:
				return false
			case *ast.AssignStmt:
				targets, values = x.Lhs, x.Rhs
			case *ast.ValueSpec:
				for _, name := range x.Names {
					targets = append(targets, name)
				}
				values = x.Values
			default:
				return true
			}
			if !slices.ContainsFunc(values, func(value ast.Expr) bool { return r.readsIn(n, value) }) {
				return true
			}
			for _, target := range targets {
				ident, ok := target.(*ast.Ident)
				if !ok {
					continue
				}
				variable, _ := r.pass.TypesInfo.Defs[ident].(*types.Var)
				if variable == nil {
					variable, _ = r.pass.TypesInfo.Uses[ident].(*types.Var)
				}
				if variable == nil || packageLevel(variable) || isErrorType(variable.Type()) {
					continue
				}
				if at, seen := n.readLocals[variable]; !seen || ident.Pos() < at {
					n.readLocals[variable] = ident.Pos()
				}
			}
			return true
		})
	}
}

// readsItself reports whether n's own body reads the stored rows.
func (r *reader) readsItself(n *node) bool {
	if n.api {
		return slices.ContainsFunc(n.calls, func(c *call) bool { return r.readCall(c.expr) })
	}
	if n.fn == nil {
		return false
	}
	return slices.ContainsFunc(n.fn.Function.Census, func(site program.CensusSite) bool {
		return site.Kind == program.ReadsRows && slices.Contains(readReceivers, n.fn.Package.Strings[site.Name])
	})
}

// readCall reports whether c reads the stored rows itself.
func (r *reader) readCall(c *ast.CallExpr) bool {
	fn := r.calledFunc(c)
	if fn == nil || fn.Signature().Recv() == nil {
		return false
	}
	switch fn.Name() {
	case "Query", "QueryRow", "SendBatch":
		return slices.Contains(readReceivers, namedKey(fn.Signature().Recv().Type()))
	}
	return false
}

func (r *reader) reaches(c *call) bool {
	if c.expr != nil && r.readCall(c.expr) {
		return true
	}
	return slices.ContainsFunc(c.callees, func(callee *node) bool { return callee.reads })
}

// readsIn reports whether expression, of n's body, holds a call that reaches a read of the
// stored rows.
func (r *reader) readsIn(n *node, expression ast.Expr) bool {
	found := false
	ast.Inspect(expression, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CallExpr:
			if c := n.callAt(x); c != nil && r.reaches(c) {
				found = true
			}
		}
		return !found
	})
	return found
}

// callAt is n's call of expression.
func (n *node) callAt(expression *ast.CallExpr) *call {
	for _, c := range n.calls {
		if c.expr == expression {
			return c
		}
	}
	return nil
}

func (r *reader) readShape(n *node) {
	if !n.api {
		return
	}
	for _, kind := range n.paramTypes {
		if kind == nil {
			continue
		}
		key := namedKey(kind)
		n.takesStore = n.takesStore || slices.Contains(storeParameters, key)
		n.takesWriter = n.takesWriter || key == "net/http.ResponseWriter"
		n.takesRow = n.takesRow || isRowType(kind)
	}
	for _, c := range n.calls {
		n.callsAccess = n.callsAccess || r.accessPredicate(c.expr) != ""
	}
	if n.object != nil {
		n.renders = program.Rendering(n.object)
		if n.renders && n.object.Name() == "Unwrap" {
			n.unwraps = namedKey(n.object.Signature().Recv().Type())
		}
	}
}

func (r *reader) accessPredicate(c *ast.CallExpr) string {
	fn := r.calledFunc(c)
	if fn == nil {
		return ""
	}
	if name := funcName(fn); slices.Contains(program.AccessPredicates, name) {
		return name
	}
	return ""
}

// readRefusals reads the refusals each body makes. A constructor is found only once the
// constructors it returns are, and a type whose Unwrap returns a refusal, or whose Is or As matches
// a mapped error (mapMatches), is mapped as that refusal only once the refusal is read, so the
// bodies are read again until neither changes.
func (r *reader) readRefusals(files []*ast.File) {
	for _, name := range r.fixedWriters() {
		for _, n := range r.named[name] {
			if n.api {
				n.inherits = true
			}
		}
	}
	r.readMatchers()
	for {
		r.refusalVars = maps.Clone(r.mappedVars)
		if len(r.notFound) > 0 {
			r.refusalVars[notFoundName] = r.notFound
		}
		r.readRefusalVars(files)
		for _, n := range r.all {
			n.refusals = r.madeBy(n)
		}
		changed := false
		for _, n := range r.all {
			if !n.inherits && n.api && r.constructs(n) {
				n.inherits, changed = true, true
			}
			if n.unwraps == "" {
				continue
			}
			for _, refusal := range n.refusals {
				for _, each := range refusal.codes {
					if !slices.Contains(r.mappedTypes[n.unwraps], each) {
						r.mappedTypes[n.unwraps] = append(r.mappedTypes[n.unwraps], each)
						changed = true
					}
				}
			}
		}
		changed = r.mapMatches() || changed
		if !changed {
			return
		}
	}
}

// fixedWriters is fixedWriters and each writer of handlerErrorWriters that takes no error.
func (r *reader) fixedWriters() []string {
	writers := slices.Clone(fixedWriters)
	for _, name := range r.errorWriters {
		for _, writer := range r.named[name] {
			if writer.api && !slices.ContainsFunc(writer.paramTypes, isErrorType) {
				writers = append(writers, name)
			}
		}
	}
	return writers
}

// readRefusalVars adds each package-level error of the module whose initializer makes a refusal or
// holds an error that makes one, pgx.ErrNoRows among them: package api's read from its syntax, any
// other package's from its declared value (Package.Sentinels), read again while one is added, so
// an alias of another such error is one wherever it is declared.
func (r *reader) readRefusalVars(files []*ast.File) {
	for changed := true; changed; {
		changed = false
		add := func(key string, codes []code, noRows bool) {
			if merged := unionCodes(slices.Clone(r.refusalVars[key]), codes); len(merged) > len(r.refusalVars[key]) {
				r.refusalVars[key], changed = merged, true
			}
			if noRows && len(codes) > 0 && !r.noRowsHeld[key] {
				r.noRowsHeld[key], changed = true, true
			}
		}
		for _, file := range files {
			for _, declared := range file.Decls {
				general, ok := declared.(*ast.GenDecl)
				if !ok || general.Tok != token.VAR {
					continue
				}
				for _, spec := range general.Specs {
					value, ok := spec.(*ast.ValueSpec)
					if !ok || len(value.Names) != len(value.Values) {
						continue
					}
					for index, name := range value.Names {
						variable, ok := r.pass.TypesInfo.Defs[name].(*types.Var)
						if !ok {
							continue
						}
						var codes []code
						noRows := false
						for _, refusal := range r.madeIn(nil, value.Values[index]) {
							codes = unionCodes(codes, refusal.codes)
							noRows = noRows || refusal.read
						}
						add(objectKey(variable), codes, noRows)
					}
				}
			}
		}
		for name, held := range r.sentinels {
			if packageOf(name) != apiPath {
				codes, noRows := r.declaredCodes(held.pkg, held.from)
				add(name, codes, noRows)
			}
		}
	}
}

// madeBy is every refusal n's own body makes: an api function's read from its syntax, any other's
// from its summary, where a value of a type a writer maps, a conversion to one, and a use of a
// package-level error a writer maps are its refusals; and each refusal it makes at a sink
// (sinkMade).
func (r *reader) madeBy(n *node) []made {
	if n.api {
		return append(r.madeIn(n, n.body), r.sinkMade(n)...)
	}
	if n.fn == nil {
		return nil
	}
	var refusals []made
	for _, site := range n.fn.Function.Census {
		name := n.fn.Package.Strings[site.Name]
		var codes []code
		read := false
		switch site.Kind {
		case program.ErrorLiteral, program.ErrorConversion:
			codes = r.mappedTypes[name]
		case program.ErrorVar:
			if !r.readsNotFound(n, name) {
				codes, read = r.refusalVars[name], r.holdsNoRows(name)
			}
		}
		var kept []code
		for _, each := range codes {
			if each.refuses() && !slices.Contains(kept, each) {
				kept = append(kept, each)
			}
		}
		if len(kept) > 0 {
			refusals = append(refusals, made{codes: kept, param: -1, read: read})
		}
	}
	return append(refusals, r.sinkMade(n)...)
}

// codeRef is what the census reads off a code expression: its codes, the index of the parameter
// that holds it, or skip for a code read off the value a constructor returned in the same
// function, which that constructor's refusal already holds; read marks the not-found of a value
// use of pgx.ErrNoRows, or of an error that holds it, a stored row's rule wherever it is made.
type codeRef struct {
	codes []code
	param int
	skip  bool
	read  bool
}

func (c codeRef) withStatus(status int) codeRef {
	codes := make([]code, len(c.codes))
	for index, each := range c.codes {
		if each.key() != "" {
			each.status = status
		}
		codes[index] = each
	}
	c.codes = codes
	return c
}

// madeIn is every refusal root makes, in n's own body (nil for a package-level initializer of
// package api).
func (r *reader) madeIn(n *node, root ast.Node) []made {
	info := r.pass.TypesInfo
	excluded := map[*ast.Ident]bool{}
	exclude := func(expression ast.Expr) {
		switch e := ast.Unparen(expression).(type) {
		case *ast.Ident:
			excluded[e] = true
		case *ast.SelectorExpr:
			excluded[e.Sel] = true
		case *ast.UnaryExpr:
			if ident, ok := ast.Unparen(e.X).(*ast.Ident); ok {
				excluded[ident] = true
			}
		}
	}
	ast.Inspect(root, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.BinaryExpr:
			if x.Op == token.EQL || x.Op == token.NEQ {
				exclude(x.X)
				exclude(x.Y)
			}
		case *ast.CaseClause:
			for _, expression := range x.List {
				exclude(expression)
			}
		case *ast.CallExpr:
			fn := r.calledFunc(x)
			if fn != nil && fn.Pkg().Path() == "errors" && (fn.Name() == "Is" || fn.Name() == "As") {
				for _, argument := range x.Args {
					exclude(argument)
				}
			}
			for _, argument := range program.Printed(info, x, fn) {
				exclude(argument)
			}
		}
		return true
	})
	var refusals []made
	record := func(at token.Pos, ref codeRef) {
		if ref.skip {
			return
		}
		var codes []code
		for _, each := range ref.codes {
			if each.refuses() && !slices.Contains(codes, each) {
				codes = append(codes, each)
			}
		}
		if len(codes) > 0 || ref.param >= 0 {
			refusals = append(refusals, made{at: at, codes: codes, param: ref.param, read: ref.read})
		}
	}
	ast.Inspect(root, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CompositeLit:
			if ref, ok := r.literalRefusal(n, x); ok {
				record(x.Pos(), ref)
			}
		case *ast.UnaryExpr:
			// The address of a local of an error type is a value of that type made here, as program.Sink
			// reads it: a mapped type's refusal, and an apiError copy's code is one the census cannot read.
			if ident, ok := ast.Unparen(x.X).(*ast.Ident); ok && x.Op == token.AND && !excluded[ident] {
				if variable, ok := info.Uses[ident].(*types.Var); ok && !packageLevel(variable) {
					if named := namedOf(variable.Type()); named != nil && types.Identical(variable.Type(), named) {
						if codes, mapped := r.mappedTypes[objectKey(named.Obj())]; mapped {
							record(x.Pos(), codeRef{codes: codes, param: -1})
						} else if objectKey(named.Obj()) == apiErrorName {
							record(x.Pos(), codeRef{codes: []code{unreadable}, param: -1})
						}
					}
				}
			}
		case *ast.Ident:
			if variable, ok := info.Uses[x].(*types.Var); ok && !excluded[x] {
				if key := objectKey(variable); packageLevel(variable) && !r.readsNotFound(n, key) {
					if codes, refusal := r.refusalVars[key]; refusal {
						record(x.Pos(), codeRef{codes: codes, param: -1, read: r.holdsNoRows(key)})
					}
				}
			}
		case *ast.CallExpr:
			fn := r.calledFunc(x)
			if fn == nil {
				if name := r.typeName(x.Fun); name != nil {
					if codes, ok := r.mappedTypes[objectKey(name)]; ok {
						record(x.Pos(), codeRef{codes: codes, param: -1})
					}
				}
				return true
			}
			if predicate := r.accessPredicate(x); predicate != "" {
				record(x.Pos(), codeRef{codes: []code{{access: predicate, status: http.StatusNotFound}}, param: -1})
				return true
			}
			if callee := r.byObject[fn.Origin()]; callee != nil && callee.inherits {
				for _, inherited := range callee.refusals {
					if inherited.param < 0 {
						record(x.Pos(), codeRef{codes: inherited.codes, param: -1, read: inherited.read && !inherited.sink})
					} else if inherited.param < len(x.Args) {
						record(x.Pos(), r.classify(n, x.Args[inherited.param]))
					}
				}
			}
		}
		return true
	})
	return refusals
}

// literalRefusal reads a composite literal: an apiError with a code, or a value of a type a writer
// maps.
func (r *reader) literalRefusal(n *node, literal *ast.CompositeLit) (codeRef, bool) {
	if literal.Type == nil {
		return codeRef{}, false
	}
	name := r.typeName(literal.Type)
	if name == nil {
		return codeRef{}, false
	}
	if objectKey(name) == apiErrorName {
		for _, element := range literal.Elts {
			pair, ok := element.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			if key, isIdent := pair.Key.(*ast.Ident); isIdent && key.Name == "code" {
				return r.classify(n, pair.Value), true
			}
		}
		return codeRef{}, false
	}
	if codes, ok := r.mappedTypes[objectKey(name)]; ok {
		return codeRef{codes: codes, param: -1}, true
	}
	return codeRef{}, false
}

// classify reads a code expression of n's body (nil for a package-level initializer): a code of
// apicode, a parameter of n, the code of a value a constructor returned in n, or one it cannot
// read.
func (r *reader) classify(n *node, expression ast.Expr) codeRef {
	if variable := r.objectVar(expression); variable != nil {
		if each, ok := r.codeOf(variable); ok {
			return codeRef{codes: []code{each}, param: -1}
		}
		if n != nil {
			if index := slices.Index(n.params, variable); index >= 0 {
				return codeRef{param: index}
			}
		}
	}
	if selector, ok := ast.Unparen(expression).(*ast.SelectorExpr); ok && n != nil && n.api {
		if base := r.objectVar(selector.X); base != nil && r.constructed(n, base) {
			return codeRef{skip: true, param: -1}
		}
	}
	return codeRef{codes: []code{unreadable}, param: -1}
}

// constructed reports whether n's own body assigns local from a call of a constructor.
func (r *reader) constructed(n *node, local *types.Var) bool {
	found := false
	ast.Inspect(n.body, func(visited ast.Node) bool {
		assign, ok := visited.(*ast.AssignStmt)
		if !ok || len(assign.Lhs) != len(assign.Rhs) {
			return !found
		}
		for index, target := range assign.Lhs {
			ident, ok := target.(*ast.Ident)
			if !ok || (r.pass.TypesInfo.Defs[ident] != local && r.pass.TypesInfo.Uses[ident] != local) {
				continue
			}
			if c, ok := ast.Unparen(assign.Rhs[index]).(*ast.CallExpr); ok {
				if fn := r.calledFunc(c); fn != nil {
					if callee := r.byObject[fn.Origin()]; callee != nil && callee.inherits {
						found = true
					}
				}
			}
		}
		return !found
	})
	return found
}

// constructs reports whether n makes a refusal and returns one on every path: its error result is
// a refusal at each of its returns.
func (r *reader) constructs(n *node) bool {
	if n.object == nil || len(n.refusals) == 0 {
		return false
	}
	results := n.object.Signature().Results()
	errorAt := -1
	for index := range results.Len() {
		if isErrorType(results.At(index).Type()) {
			errorAt = index
		}
	}
	if errorAt < 0 {
		return false
	}
	returns, every := 0, true
	ast.Inspect(n.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			returns++
			if len(x.Results) != results.Len() || !r.refusalExpression(n, x.Results[errorAt]) {
				every = false
			}
		}
		return every
	})
	return every && returns > 0
}

func (r *reader) refusalExpression(n *node, expression ast.Expr) bool {
	switch e := ast.Unparen(expression).(type) {
	case *ast.UnaryExpr:
		return e.Op == token.AND && r.refusalExpression(n, e.X)
	case *ast.CompositeLit:
		ref, ok := r.literalRefusal(n, e)
		return ok && !ref.skip && (ref.param >= 0 || slices.ContainsFunc(ref.codes, code.refuses))
	case *ast.CallExpr:
		fn := r.calledFunc(e)
		if fn == nil {
			name := r.typeName(e.Fun)
			if name == nil {
				return false
			}
			_, mapped := r.mappedTypes[objectKey(name)]
			return mapped
		}
		callee := r.byObject[fn.Origin()]
		return callee != nil && callee.inherits
	case *ast.Ident, *ast.SelectorExpr:
		variable := r.objectVar(e)
		if !packageLevel(variable) {
			return false
		}
		_, refusal := r.refusalVars[objectKey(variable)]
		return refusal
	}
	return false
}
