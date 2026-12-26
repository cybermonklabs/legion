package capabilitycensus

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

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
	goingRoutesName      = "goingtools.WritesV2"
	unreadRoutes         = "routes"
	errgroupPath         = "golang.org/x/sync/errgroup"

	fromHandler = "its handler"
	fromLayers  = "routeLayers"
)

var fixedWriters = []string{"api.refuseMissingScope"}

var rowTypes = []string{
	"Artifact", "ArtifactReview", "Ask", "Comment", "Handoff", "Issue", "IssueClaim", "Message",
	"Project", "SpecCheckResult", "Version",
}

var storeParameters = []string{apiPath + ".queryer", storePath + ".Queryer", "github.com/jackc/pgx/v5.Tx"}

var readReceivers = program.DatabaseReceivers

type code struct {
	v2, v1 string
	status int
	access string
}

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

func (c code) refuses() bool {
	return c.status == 0 || (c.status >= 400 && c.status < 500)
}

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

type node struct {
	name                                           string
	fn                                             *program.Func
	api                                            bool
	object                                         *types.Func
	lit                                            *ast.FuncLit
	body                                           *ast.BlockStmt
	at                                             token.Pos
	declaring                                      *node
	params                                         []*types.Var
	paramTypes                                     []types.Type
	calls                                          []*call
	literals                                       []*node
	values                                         []fieldValue
	refusals                                       []made
	inherits                                       bool
	reads                                          bool
	readAt                                         []token.Pos
	readLocals                                     map[*types.Var]token.Pos
	takesStore, takesRow, takesWriter, callsAccess bool
	renders                                        bool
	handedRenders                                  []*node
	unwraps                                        string
}

type call struct {
	expr          *ast.CallExpr
	called        *types.Func
	site          *program.CallSite
	callees       []*node
	atCall        bool
	walk          []*node
	startup       []passedAt
	implements    map[*node][]string
	goes          bool
	renders       []*node
	named         bool
	viewEdges     [viewCount][]*node
	edgesRead     bool
	unreadArgs    []int
	throughUnread bool
}

type passedAt struct {
	caller *node
	fns    []*node
	scoped bool
}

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

type reader struct {
	pass                 *analysis.Pass
	prog                 *program.Program
	nodes                map[*program.Func]*node
	byObject             map[*types.Func]*node
	byLit                map[*ast.FuncLit]*node
	ranged               map[*ast.RangeStmt]*ast.CallExpr
	rangeOf              map[*ast.CallExpr]*ast.RangeStmt
	all                  []*node
	named                map[string][]*node
	codes                map[string]code
	held, declares       map[*program.Func][]*program.Func
	mappedTypes          map[string][]code
	mappedVars           map[string][]code
	refusalVars          map[string][]code
	errorWriters         []string
	fieldWrites          map[*types.Var][]fieldWrite
	fieldOpen            map[*types.Var]bool
	exportedFields       map[*types.Var]bool
	tests                map[*node][]callerTest
	problems             []finding
	sinkTable            sinkTable
	sinks                map[*node]*program.Sink
	statuses             map[*node][]statusSite
	forwards             map[*node][]forward
	errorForwards        map[*node][]value
	errorLeaves          map[*call][]value
	notFound             []code
	noRows               map[string]bool
	replayed             map[string]bool
	replayStores         map[token.Pos]bool
	statusFollowing      map[*call]bool
	walkStopped          map[string]bool
	routeStopped         map[string][]string
	answered             map[*node][]answeredRead
	sameReadBy           map[*node][]answeredRead
	excluded             map[string]bool
	assigners            map[string][]*node
	sentinels            map[string]sentinel
	moduleTypes          map[string]*types.Named
	moduleContext        bool
	rowTypes             map[string]bool
	oneRow               map[string]map[string]OneRowStop
	sameRead             map[string]map[string]SameReadStop
	built                map[string]map[string]string
	code                 *builtCode
	collectionBoundaries map[string]CollectionBoundary
	keyer                *program.Keyer
	callers              map[*node][]caller
	reverse              map[*node][]caller
	renderers            map[string][]*node
	met                  map[*node]walkKind
	packages             map[string]string
	taken                map[string]bool
	interfaces           *interfaceValues
	convertedRun         map[*program.Func]bool
	funcsRead            map[funcsKey]funcs
	returnsRead          map[followKey][]value
	handedRead           map[handedKey][]value
	returnsReading       map[followKey]int
	returnsGuess         map[followKey][]value
	returnsLow           int
	returnsGrew          bool
	matches              map[*types.Named]bool
	matchers             map[*node]*matcher
	production           map[string]bool
	attributed           map[paramKey]bool
	converted            map[*program.Func][]string
	declared             map[string][]string
	layerTable           layerTable
	seams                map[string]string
	seamsMet             map[string]bool
	seamStored           map[string]bool
	seamSetters          map[string]map[*node]bool
	mainWired            map[string]string
	mainMet              map[string]bool
	implementers         map[string][]string
	implementersMet      map[string]bool
	callbacks            map[string]Callback
	storedNames          map[string]string
	batchCallbacks       map[string]string
	batchMet             map[string]bool
	requestScopedTypes   map[string]string
	paramStores          map[paramKey][]string
	mappingReads         []mappingRead
	mappingUnread        []mappingUnread
	notFoundReads        map[string]string
	noRowsRead           map[*node]bool
	noRowsHeld           map[string]bool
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
		collectionBoundaries: table.CollectionBoundaries,
		funcsRead:            map[funcsKey]funcs{}, returnsRead: map[followKey][]value{}, handedRead: map[handedKey][]value{},
		returnsReading: map[followKey]int{}, returnsGuess: map[followKey][]value{}, matches: map[*types.Named]bool{},
		attributed: map[paramKey]bool{}, converted: map[*program.Func][]string{}, declared: map[string][]string{},
		seams: table.Seams, seamsMet: map[string]bool{}, seamStored: map[string]bool{}, seamSetters: map[string]map[*node]bool{},
		mainWired: table.DepsFields, mainMet: map[string]bool{}, storedNames: map[string]string{},
		batchCallbacks: table.BatchCallbacks, batchMet: map[string]bool{}, requestScopedTypes: table.RequestScoped,
		implementers: table.Implementers, implementersMet: map[string]bool{}, callbacks: table.Callbacks,
		notFoundReads: table.NotFoundReads, noRowsRead: map[*node]bool{}, noRowsHeld: map[string]bool{}, packages: table.Packages,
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
		n := &node{name: r.programName(fn), fn: fn}
		n.renders = fn.Function.Shape&program.Renders != 0
		n.takesWriter = fn.Function.Shape&program.TakesWriter != 0
		if fn.Function.Unwraps > 0 {
			n.unwraps = fn.Package.Strings[fn.Function.Unwraps-1]
		}
		r.nodes[fn] = n
		r.add(n)
	}
}

const literalPrefix = "the function literal #"

func literalName(ordinal int, where string) string {
	return literalPrefix + strconv.Itoa(ordinal) + " in " + where
}

func packageWhere(pkg, file string) string {
	return path.Base(file) + " of package " + pkg
}

func literalIn(name string) (where string, ok bool) {
	rest, ok := strings.CutPrefix(name, literalPrefix)
	if !ok {
		return "", false
	}
	_, where, ok = strings.Cut(rest, " in ")
	return where, ok
}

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

func (r *reader) programName(fn *program.Func) string {
	if path, mapped := r.packages[fn.Package.Name]; !mapped || path == fn.Package.Path {
		return censusName(fn)
	}
	if fn.Function.Name != "" {
		return fn.Package.Path + "." + fn.Function.Name
	}
	where := packageWhere(fn.Package.Path, fn.Package.Site(fn.Function.At).Path)
	if fn.Declaring != nil {
		where = r.programName(fn.Declaring)
	}
	return literalName(fn.Function.Ordinal, where)
}

func (c *checker) packageFaults(table Census) []finding {
	paths := map[string][]string{}
	for _, pkg := range c.prog.Packages {
		if c.productionPath(pkg.Path) {
			paths[pkg.Name] = append(paths[pkg.Name], pkg.Path)
		}
	}
	var faults []finding
	for _, name := range slices.Sorted(maps.Keys(paths)) {
		if _, mapped := table.Packages[name]; len(paths[name]) > 1 && !mapped {
			faults = append(faults, finding{check: checkInput, subject: name, message: "package api's program holds more than one package of this " +
				"name (" + strings.Join(paths[name], ", ") + "), so a name of the census that begins with it can mean either: give the path it means " +
				"in Census.Packages"})
		}
	}
	for _, name := range slices.Sorted(maps.Keys(table.Packages)) {
		if !slices.Contains(paths[name], table.Packages[name]) {
			faults = append(faults, finding{check: checkStop, subject: name, message: "Census.Packages gives it the path " + table.Packages[name] +
				", which is no package of that name in package api's program: point it at the package the census's names mean, or take the entry off"})
		}
	}
	return faults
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

func namedOf(t types.Type) *types.Named {
	if pointer, ok := t.(*types.Pointer); ok {
		t = pointer.Elem()
	}
	if named, ok := t.(*types.Named); ok {
		return named.Origin()
	}
	return nil
}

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

func (r *reader) calledFunc(c *ast.CallExpr) *types.Func {
	return calledIn(r.pass.TypesInfo, c)
}

func calledIn(info *types.Info, c *ast.CallExpr) *types.Func {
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

func (r *reader) nodeOf(fn *types.Func) *node {
	fn = fn.Origin()
	if n := r.byObject[fn]; n != nil {
		return n
	}
	if fn.Pkg() == nil {
		return nil
	}
	name := funcName(fn)
	local := false
	if recv := fn.Signature().Recv(); recv != nil {
		if named := namedOf(recv.Type()); named != nil {
			local = named.Obj().Parent() != fn.Pkg().Scope()
		}
	}
	if !local {
		if found := r.prog.Func(fn.Pkg().Path(), name[strings.Index(name, ".")+1:]); found != nil {
			return r.nodes[found]
		}
	}
	n := &node{name: name, object: fn, renders: program.Rendering(fn)}
	if r.byObject == nil {
		r.byObject = map[*types.Func]*node{}
	}
	r.byObject[fn] = n
	for param := range fn.Signature().Params().Variables() {
		if namedKey(param.Type()) == "net/http.ResponseWriter" {
			n.takesWriter = true
		}
	}
	r.add(n)
	return n
}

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
