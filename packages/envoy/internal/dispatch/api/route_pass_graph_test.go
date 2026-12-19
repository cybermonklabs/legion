//go:build !race

// The route pass's graph: this package and the server command loaded from source with the declared
// go (golang.org/x/tools/go/packages), built to SSA, and the walk of one GET route's handler over
// it, which answers that route's reading (routePass.row). It declares no test: the ledger and the
// test that judges each reading are route_pass_test.go's, which is the only caller of loadRoutePass
// and row. The build tag is that file's, for the same reason.

package api

import (
	"fmt"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
	"github.com/sjawhar/envoy/testcheckout"
)

// routePassViewerSinks are the functions a handler that holds its answer to its caller's viewer
// reaches: the viewer's resolution, the credential's cover, the viewer as a statement's argument,
// and the person rule's SQL. Every exported function of access whose name ends in Clause is one
// too (routePass.sinkFunctions); access.ProjectClause stands here so that enumeration is shown to
// find it. They are written as values so that a rename fails the build rather than blind the
// pass.
var routePassViewerSinks = []any{
	access.Resolve,
	access.RecordedViewer,
	access.CredentialCovers,
	access.VisibilityArgument,
	access.ProjectClause,
	accessrule.PersonSeesProjectSQL,
}

// routePassTable is a table name a statement's text reads or writes, after from, join, update or
// into, schema-qualified or not.
var routePassTable = regexp.MustCompile(`(?i)\b(?:from|join|update|into)\s+(?:only\s+)?(?:public\.)?"?([a-z_][a-z0-9_]*)`)

// routePassFromList is a from list of several tables, each with an alias of its own:
// `from user_agent_reply_read r, messages m`, whose later names routePassTable does not reach.
var routePassFromList = regexp.MustCompile(`(?i)\bfrom\s+((?:public\.)?"?[a-z_][a-z0-9_]*"?(?:\s+(?:as\s+)?[a-z_][a-z0-9_]*)?(?:\s*,\s*(?:public\.)?"?[a-z_][a-z0-9_]*"?(?:\s+(?:as\s+)?[a-z_][a-z0-9_]*)?)+)`)

// routePassBuiltName is a place a statement takes a table name at run time: from, join, update or
// into, then whitespace, then a format verb or the constant's end (`"from %s"`, `"from "+items`).
// Prose has the same shape (`"... (cut from "+n`, `"read %s from %s"`), so routePassBuildsName
// counts one only where the text before the keyword is a statement's (routePassSQLBefore).
var routePassBuiltName = regexp.MustCompile(`(?i)\b(from|join|update|into)\s+(?:%(?:\[\d+\])?[a-z]|\z)`)

// routePassSQLBefore is what makes the text before such a keyword a statement's: a cast, a
// parameter, a qualified name, a closing parenthesis, or a word of SQL that prose does not put
// before "from".
var routePassSQLBefore = regexp.MustCompile(`(?i)::|\$\d|\w\.\w|\)|\b(?:select|insert|delete|returning|lateral|distinct|coalesce|join|left|right|inner|outer|cross|union|where|as|order|group|values|case|when|then)\b`)

// routePassJoinAlias is a constant that holds one alias and nothing else before a join
// (`"r join "+tables.blocks`).
var routePassJoinAlias = regexp.MustCompile(`(?i)^\s*[a-z_][a-z0-9_]*\s+$`)

// routePassRowLock is a row lock (`for update`, `for no key update`), whose update names no table.
var routePassRowLock = regexp.MustCompile(`(?i)\bfor\s+(?:no\s+key\s+)?update\b`)

// routePassBuildsName reports whether text, a string constant, takes a table name at run time: a
// built-name place (routePassBuiltName) that starts the constant, that follows one alias before a
// join, or that has a statement's text before it.
func routePassBuildsName(text string) bool {
	text = routePassRowLock.ReplaceAllStringFunc(text, func(lock string) string { return strings.Repeat(" ", len(lock)) })
	for _, at := range routePassBuiltName.FindAllStringSubmatchIndex(text, -1) {
		before := text[:at[0]]
		switch {
		case strings.TrimSpace(before) == "",
			strings.EqualFold(text[at[2]:at[3]], "join") && routePassJoinAlias.MatchString(before),
			routePassSQLBefore.MatchString(before):
			return true
		}
	}
	return false
}

// routePass is this package's program in SSA form, and what the walk of each handler reads off
// it, each function's and each package-level variable's part computed once. One goroutine walks
// it.
type routePass struct {
	prog   *ssa.Program
	api    *ssa.Package
	server *types.Named
	sinks  map[*ssa.Function]string
	// stops are the functions no walk enters (routePassBoundaries, and the caller's resolution).
	stops map[*ssa.Function]bool
	// stored is, by where a function value is kept, each function value the module's code stores
	// there (routePass.indexStores): a package-level variable, a local variable, a struct field
	// (by the field's origin), or else any place of a type (by that type).
	stored map[any][]ssa.Value
	// closures is, by the function a closure runs, each place the module's code makes one.
	closures map[*ssa.Function][]*ssa.MakeClosure
	// dispatches is each function of routePassDispatches, with the routes it serves.
	dispatches map[*ssa.Function][]string
	// implementers is, by method name, each type of the module whose method set holds a method of
	// that name, read once, for the calls of a method of an interface the module declares.
	implementers map[string][]types.Type
	// implementations is each such method's implementations, by the interface's method.
	implementations map[*types.Func][]*ssa.Function
	// invokeOf is invokeReads's answer, by the interface's method; invokeBusy holds the methods
	// whose answer is being computed, and invokeAssumed says a computation read one of those as
	// reading nothing, which invokeReads's fixpoint then settles.
	invokeOf      map[*types.Func]*routePassInvokeReads
	invokeBusy    map[*types.Func]bool
	invokeAssumed bool
	// genericMethods holds the name of each method of a generic type of the module, whose
	// implementations the pass does not read.
	genericMethods map[string]bool

	nodes   map[*ssa.Function]*routePassNode
	globals map[*ssa.Global]*routePassNode
	inits   map[*ssa.Package]map[*ssa.Global][]ssa.Instruction
}

// routePassDispatches is each method of *server that serves other routes through a mux, with the
// routes it serves: the mux hands each request to a handler a field holds, which no static call
// reaches. A read of several records answers each of its members as that member's single read
// answers it (referenceReadsMux).
var routePassDispatches = map[string][]string{
	"referenceRead": referenceReadRoutes,
}

// routePassBoundaries are the functions besides the caller's resolution that no walk enters, each
// written as a value so that a rename fails the build: the rewrite of a caller's statement to read
// its own tables at a past cut (asof.Bind, asof.Shadows), whose text holds the shadow definition of
// every shadowed table, not of the ones the caller names. What a cut adds to a caller's own reading
// is added instead by routePassShadowReads, table by table.
var routePassBoundaries = []any{
	asof.Bind,
	asof.Shadows,
}

// routePassShadowReads is each classed table besides table that the as-of shadow of table reads:
// a statement that names table at a cut reads them too, since asof.Bind puts that shadow in front
// of it (asof/shadows.go). It is empty for a table no shadow covers.
func routePassShadowReads(table string) []string {
	var reads []string
	for _, match := range routePassTable.FindAllStringSubmatch(asof.Shadows(asof.Cut{}, table), -1) {
		name := strings.ToLower(match[1])
		if _, classed := store.RowSecurityClasses[name]; classed && name != table && !slices.Contains(reads, name) {
			reads = append(reads, name)
		}
	}
	slices.Sort(reads)
	return reads
}

// routePassDispatchers are the functions of net/http that hand a request to a handler a value
// holds: a call of one is a dispatch the walk cannot follow. http.ServeMux holds its handlers as
// http.Handler values its Handle takes, which no function value's trace reaches.
var routePassDispatchers = map[string]bool{
	"(*net/http.ServeMux).ServeHTTP": true,
}

// routePassNode is one function's part of a walk, or one package-level variable's: the functions
// it calls or takes as a value, the viewer sinks among them, the classed tables its string
// constants name, the package-level variables it reads, and the calls it makes that the walk
// cannot follow. A variable's part is what its package's initializer does to compute its value
// (routePass.globalNode).
type routePassNode struct {
	next       []*ssa.Function
	sinks      []string
	tables     []string
	globals    []*ssa.Global
	unresolved []string
	// invokes is each call of a method of an interface the module declares, which the walk
	// resolves for itself (routePass.invokeReads): a node holds no answer of invokeReads's, whose
	// own walks would otherwise cache an answer that is still being computed.
	invokes []routePassInvoke
}

// routePassInvoke is one call of a method of an interface the module declares: the method, and
// where the call is.
type routePassInvoke struct {
	method *types.Func
	at     string
}

// routePassInvokeReads is what a call of a method of an interface the module declares reads: the
// classed tables the implementations the program holds read, each with the implementation that
// reads it; the calls those implementations leave unfollowed; and why the implementations cannot
// be read, where they cannot.
type routePassInvokeReads struct {
	tables     map[string]string
	unresolved []string
	why        string
}

// size is how much reads holds, which only grows from one pass of invokeReads's fixpoint to the
// next.
func (reads *routePassInvokeReads) size() int {
	size := len(reads.tables) + len(reads.unresolved)
	if reads.why != "" {
		size++
	}
	return size
}

// routePassModulePrefix is the import path prefix of the module's packages: the walk follows calls
// within them and no further.
const routePassModulePrefix = "github.com/sjawhar/envoy/"

// routePassServerCommand is the server command, from this package's directory: it wires the
// implementations of the interfaces the handlers call (Deps), so loading it puts them in the
// program the pass reads.
const routePassServerCommand = "../../../cmd/dispatch"

// loadRoutePass loads this package, the server command that wires its dependencies (so the
// implementations of the interfaces it calls are in the program), and every package they import,
// from source with the declared go, in the checkout's directory of this package (testcheckout),
// and builds the module's packages to SSA.
func loadRoutePass(t *testing.T) *routePass {
	t.Helper()
	config := &packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedImports |
			packages.NeedDeps | packages.NeedTypes | packages.NeedTypesSizes | packages.NeedSyntax | packages.NeedTypesInfo,
		Dir: testcheckout.Dir(t),
		Env: append(os.Environ(), "CGO_ENABLED=0"),
	}
	loaded, err := packages.Load(config, ".", routePassServerCommand)
	if err != nil {
		t.Fatal(err)
	}
	var faults []string
	packages.Visit(loaded, nil, func(pkg *packages.Package) {
		for _, fault := range pkg.Errors {
			faults = append(faults, pkg.PkgPath+": "+fault.Error())
		}
	})
	if len(faults) > 0 {
		t.Fatalf("the route pass could not type-check the source it reads:\n%s", strings.Join(faults, "\n"))
	}
	if len(loaded) != 2 {
		t.Fatalf("the route pass loaded %d packages for this directory and %s, not 2", len(loaded), routePassServerCommand)
	}
	prog, initial := ssautil.AllPackages(loaded, 0)
	var wait sync.WaitGroup
	for _, pkg := range prog.AllPackages() {
		if strings.HasPrefix(pkg.Pkg.Path()+"/", routePassModulePrefix) {
			wait.Go(pkg.Build)
		}
	}
	wait.Wait()
	api := initial[0]
	if loaded[1].PkgPath == reflect.TypeFor[server]().PkgPath() {
		api = initial[1]
	}
	pass := &routePass{
		prog:            prog,
		api:             api,
		stops:           map[*ssa.Function]bool{},
		stored:          map[any][]ssa.Value{},
		closures:        map[*ssa.Function][]*ssa.MakeClosure{},
		dispatches:      map[*ssa.Function][]string{},
		implementations: map[*types.Func][]*ssa.Function{},
		invokeOf:        map[*types.Func]*routePassInvokeReads{},
		invokeBusy:      map[*types.Func]bool{},
		nodes:           map[*ssa.Function]*routePassNode{},
		globals:         map[*ssa.Global]*routePassNode{},
		inits:           map[*ssa.Package]map[*ssa.Global][]ssa.Instruction{},
	}
	named, ok := pass.api.Pkg.Scope().Lookup("server").Type().(*types.Named)
	if !ok {
		t.Fatal("the route pass finds no type server in the package it loaded")
	}
	pass.server = named
	pass.indexStores()
	pass.sinks = pass.sinkFunctions(t)
	callerResolution, err := pass.method("optionalActor")
	if err != nil {
		t.Fatal(err)
	}
	pass.stops[callerResolution] = true
	for _, value := range routePassBoundaries {
		pass.stops[pass.packageFunc(t, value)] = true
	}
	// The expansion a cut adds has to find a shadow's own reads: the shadow of issues reads events.
	if reads := routePassShadowReads("issues"); !slices.Contains(reads, "events") {
		t.Fatalf("the as-of shadow of issues reads %v, which does not hold events; routePassShadowReads reads no shadow", reads)
	}
	// The built-name rule reads the module's own constants: statements that take a table name at
	// run time (refs/closure.go, api/references.go, api/events.go), and prose and a row lock that
	// do not (githubreads.Cause, delivery.go's query key, comment_delivery.go).
	for text, builds := range map[string]bool{
		" as visible from ": true,
		" r left join ":     true,
		"\n\t\tselect deleted_at is not null from ": true,
		"select '%s'::text, id::text from %s\n":     true,
		" … (cut from ":                             false,
		"from":                                      false,
		"select delivery from comment_mentions where comment_id = $1 and target = $2 for update": false,
	} {
		if routePassBuildsName(text) != builds {
			t.Fatalf("routePassBuildsName(%q) answers %v, not %v", text, !builds, builds)
		}
	}
	for name, routes := range routePassDispatches {
		fn, err := pass.method(name)
		if err != nil {
			t.Fatal(err)
		}
		if len(pass.node(fn).unresolved) == 0 {
			t.Fatalf("(*server).%s makes no dispatch the walk cannot follow; routePassDispatches names it as the dispatch of %v", name, routes)
		}
		pass.dispatches[fn] = routes
	}
	return pass
}

// packageFunc is the SSA function of value, a package-level function the test names as a value.
func (pass *routePass) packageFunc(t *testing.T, value any) *ssa.Function {
	t.Helper()
	full := runtime.FuncForPC(reflect.ValueOf(value).Pointer()).Name()
	dot := strings.LastIndex(full, ".")
	pkg := pass.prog.ImportedPackage(full[:dot])
	if pkg == nil || pkg.Func(full[dot+1:]) == nil {
		t.Fatalf("the route pass finds no %s in the program it loaded", full)
	}
	return pkg.Func(full[dot+1:])
}

// sinkFunctions is each viewer sink of the program, by its function: those routePassViewerSinks
// names, and every exported package-level function of access whose name ends in Clause.
func (pass *routePass) sinkFunctions(t *testing.T) map[*ssa.Function]string {
	t.Helper()
	sinks := map[*ssa.Function]string{}
	var accessPkg *ssa.Package
	for _, value := range routePassViewerSinks {
		fn := pass.packageFunc(t, value)
		sinks[fn] = fn.Pkg.Pkg.Name() + "." + fn.Name()
		if fn.Name() == "ProjectClause" {
			accessPkg = fn.Pkg
		}
	}
	clauses := 0
	for name, member := range accessPkg.Members {
		fn, ok := member.(*ssa.Function)
		if ok && fn.Signature.Recv() == nil && token.IsExported(name) && strings.HasSuffix(name, "Clause") {
			sinks[fn] = "access." + name
			clauses++
		}
	}
	if clauses < 2 {
		t.Fatalf("the route pass finds %d exported Clause functions in access; its enumeration reads none but the one it names", clauses)
	}
	return sinks
}

// row is route as the pass reads it.
func (pass *routePass) row(route apiRoute) (routePassRow, error) {
	handler, err := pass.handlerOf(route)
	if err != nil {
		return routePassRow{}, err
	}
	row := routePassRow{pattern: route.Pattern, handler: handler.String(), tables: map[string]string{}, sinks: map[string]string{}}
	row.unresolved, row.composes = pass.walk(handler, row.tables, row.sinks)
	// A statement that names a shadowed table reads, at a cut, what that table's shadow reads.
	for _, table := range slices.Sorted(maps.Keys(row.tables)) {
		for _, shadowed := range routePassShadowReads(table) {
			if _, held := row.tables[shadowed]; !held {
				row.tables[shadowed] = "the as-of shadow of " + table
			}
		}
	}
	row.checked, row.vacuous, row.why = routePassVerdict(route, row.tables, row.sinks)
	return row, nil
}

// routePassVerdict is whether route, whose handler reads tables and reaches sinks, is checked,
// whether only because it reads no table of a class other than N or only tables that have their
// live policy, and why.
func routePassVerdict(route apiRoute, tables, sinks map[string]string) (checked, vacuous bool, why string) {
	var notLive []string
	readsProjectRows := false
	for name := range tables {
		classed := store.RowSecurityClasses[name]
		if classed.Class == store.RowSecurityNone {
			continue
		}
		readsProjectRows = true
		if classed.Live == nil {
			notLive = append(notLive, name)
		}
	}
	slices.Sort(notLive)
	switch {
	case len(sinks) > 0:
		return true, false, "reaches " + strings.Join(slices.Sorted(maps.Keys(sinks)), " ")
	case routePassDocumentGate(route):
		return true, false, "passes withinSeenDocument"
	case route.Sight == sightPath:
		return true, false, "is classed sightPath"
	case !readsProjectRows:
		return true, true, "reads no table of a class other than N"
	case len(notLive) == 0:
		return true, true, "reads only tables that have their live policy"
	}
	return false, false, "reads " + strings.Join(notLive, " ") + ", which have no live policy, and reaches no check"
}

// routePassDocumentGate reports whether withinSeenDocument holds route: it answers the handler it
// is handed unchanged on every other route.
func routePassDocumentGate(route apiRoute) bool {
	handler := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	held := (&server{}).withinSeenDocument(route, handler)
	return reflect.ValueOf(held).Pointer() != reflect.ValueOf(handler).Pointer()
}

// handlerOf is the SSA function of the method of *server that serves route: a route file's
// declaration names it as a method expression, (*server).getIssue, and a row binds it as a method
// value, s.getIssueV2, whose function the runtime names with the suffix -fm.
func (pass *routePass) handlerOf(route apiRoute) (*ssa.Function, error) {
	name := route.Method + " " + route.Pattern
	var handler any = route.Handler
	if !route.columns {
		declaration, ok := declaredRoute(name)
		if !ok {
			return nil, fmt.Errorf("%s: no route file declares it", name)
		}
		handler = declaration.Handler
	}
	fn := runtime.FuncForPC(reflect.ValueOf(handler).Pointer())
	if fn == nil {
		return nil, fmt.Errorf("%s: the runtime names no function for its handler", name)
	}
	prefix := reflect.TypeFor[server]().PkgPath() + ".(*server)."
	method, ok := strings.CutPrefix(fn.Name(), prefix)
	if !ok {
		return nil, fmt.Errorf("%s: its handler %s is no method of *server", name, fn.Name())
	}
	ssaFn, err := pass.method(strings.TrimSuffix(method, "-fm"))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return ssaFn, nil
}

// method is the SSA function of the method of *server named name.
func (pass *routePass) method(name string) (*ssa.Function, error) {
	object, _, _ := types.LookupFieldOrMethod(types.NewPointer(pass.server), false, pass.api.Pkg, name)
	declared, ok := object.(*types.Func)
	if !ok {
		return nil, fmt.Errorf("the loaded package has no method (*server).%s", name)
	}
	fn := pass.prog.FuncValue(declared)
	if fn == nil || len(fn.Blocks) == 0 {
		return nil, fmt.Errorf("(*server).%s has no SSA body", name)
	}
	return fn, nil
}

// walk follows root through every function it calls statically or takes as a value (a method
// value, a closure, a function handed to another, a function value resolved to the functions it
// may hold), within the module's packages, and through every package-level variable such a
// function reads, and records each classed table a string constant names and each viewer sink
// reached, with the function that names or reaches it. It does not walk into a sink, whose own
// statements are the check, nor into the boundaries (routePass.stops). It answers each call it
// could not follow (routePass.call), and each route a dispatch it reaches serves
// (routePassDispatches), whose call it does not count as unfollowed.
func (pass *routePass) walk(root *ssa.Function, tables, sinks map[string]string) (unresolved, composes []string) {
	seenFns := map[*ssa.Function]bool{root: true}
	for fn := range pass.stops {
		seenFns[fn] = true
	}
	seenGlobals := map[*ssa.Global]bool{}
	type step struct {
		node *routePassNode
		fn   *ssa.Function
		at   string
	}
	queue := []step{{pass.node(root), root, root.String()}}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		for _, table := range current.node.tables {
			if _, held := tables[table]; !held {
				tables[table] = current.at
			}
		}
		for _, sink := range current.node.sinks {
			if _, held := sinks[sink]; !held {
				sinks[sink] = current.at
			}
		}
		if routes, dispatch := pass.dispatches[current.fn]; dispatch {
			composes = append(composes, routes...)
			// Only the mux call is the dispatch; what else its node leaves unfollowed is the
			// route's own.
			for _, entry := range current.node.unresolved {
				if !strings.HasPrefix(entry, "(*net/http.ServeMux).ServeHTTP") {
					unresolved = append(unresolved, entry)
				}
			}
		} else {
			unresolved = append(unresolved, current.node.unresolved...)
		}
		for _, invoke := range current.node.invokes {
			reads := pass.invokeReads(invoke.method)
			for _, table := range slices.Sorted(maps.Keys(reads.tables)) {
				if _, held := tables[table]; !held {
					tables[table] = invoke.at + ", in " + reads.tables[table]
				}
			}
			if reads.why != "" {
				unresolved = append(unresolved, invoke.at+", "+reads.why)
			}
			unresolved = append(unresolved, reads.unresolved...)
		}
		for _, fn := range current.node.next {
			if !seenFns[fn] {
				seenFns[fn] = true
				queue = append(queue, step{pass.node(fn), fn, fn.String()})
			}
		}
		for _, global := range current.node.globals {
			if !seenGlobals[global] {
				seenGlobals[global] = true
				queue = append(queue, step{pass.globalNode(global), nil, global.String()})
			}
		}
	}
	return unresolved, composes
}

// follows reports whether the walk reads fn's body: a function of the module's packages, or a
// wrapper the builder made (a bound method, a thunk, an instance of a generic function), whose
// package it leaves unset.
func routePassFollows(fn *ssa.Function) bool {
	if fn.Pkg == nil {
		return fn.Synthetic != ""
	}
	return strings.HasPrefix(fn.Pkg.Pkg.Path()+"/", routePassModulePrefix)
}

// node is fn's part of a walk, computed once.
func (pass *routePass) node(fn *ssa.Function) *routePassNode {
	if node, ok := pass.nodes[fn]; ok {
		return node
	}
	node := &routePassNode{}
	pass.nodes[fn] = node
	if routePassFollows(fn) {
		if len(fn.Blocks) == 0 && fn.Origin() != nil {
			node.next = append(node.next, fn.Origin())
		}
		var instructions []ssa.Instruction
		for _, block := range fn.Blocks {
			instructions = append(instructions, block.Instrs...)
		}
		pass.read(node, instructions)
	}
	return node
}

// read adds to node what instructions call, take as a value, name in a string constant and read
// of a package-level variable.
func (pass *routePass) read(node *routePassNode, instructions []ssa.Instruction) {
	var operands []*ssa.Value
	tables := map[string]bool{}
	for _, instruction := range instructions {
		if call, ok := instruction.(ssa.CallInstruction); ok {
			pass.call(node, call)
			// A function value handed to a call is resolved where it is handed, so a callee that
			// calls its parameter, inside the module or past it, calls what the walk reached.
			for _, argument := range call.Common().Args {
				if routePassFuncValue(argument) {
					pass.reachValue(node, instruction, argument)
				}
			}
		}
		operands = instruction.Operands(operands[:0])
		for _, operand := range operands {
			switch value := (*operand).(type) {
			case *ssa.Function:
				pass.reach(node, value)
			case *ssa.Const:
				if value.Value != nil && value.Value.Kind() == constant.String {
					text := constant.StringVal(value.Value)
					names := []string{}
					for _, match := range routePassTable.FindAllStringSubmatch(text, -1) {
						names = append(names, match[1])
					}
					for _, match := range routePassFromList.FindAllStringSubmatch(text, -1) {
						for _, listed := range strings.Split(match[1], ",") {
							names = append(names, strings.Fields(strings.TrimPrefix(strings.TrimSpace(listed), "public."))[0])
						}
					}
					// A name the statement does not hold is a read the walk cannot see.
					if routePassBuildsName(text) {
						node.unresolved = append(node.unresolved,
							pass.site(instruction, "a table name built at run time in "+strconv.Quote(routePassTrim(text))))
					}
					for _, name := range names {
						name = strings.ToLower(strings.Trim(name, `"`))
						if _, classed := store.RowSecurityClasses[name]; classed && !tables[name] {
							tables[name] = true
							node.tables = append(node.tables, name)
						}
					}
				}
			case *ssa.Global:
				if value.Pkg != nil && strings.HasPrefix(value.Pkg.Pkg.Path()+"/", routePassModulePrefix) && !slices.Contains(node.globals, value) {
					node.globals = append(node.globals, value)
				}
			}
		}
	}
}

// reach adds fn to node: as a sink where it is one, else as a function the walk goes on to.
func (pass *routePass) reach(node *routePassNode, fn *ssa.Function) {
	if sink, ok := pass.sinks[fn]; ok {
		if !slices.Contains(node.sinks, sink) {
			node.sinks = append(node.sinks, sink)
		}
		return
	}
	if !slices.Contains(node.next, fn) {
		node.next = append(node.next, fn)
	}
}

// call adds to node what one call reaches. A static call reaches its callee, and a call of one of
// routePassDispatchers is a dispatch the walk cannot follow. A call of http.Handler's ServeHTTP is
// a dispatch the walk cannot follow. A call of a method of the answer writer the router hands the
// handler (a value read from the handler's http.ResponseWriter) is the router's, as the caller's
// resolution is, and the walk does not follow it. A call of a method of another interface the
// module declares reads what every implementation the program holds reads, and leaves what they
// leave unfollowed (routePass.invokeReads); its implementations' viewer sinks are not the route's,
// since the walk cannot tell which implementation the call reaches. A call of another interface's
// method goes past the module, into the standard library's or a dependency's types, and is no
// read. A call of a function value reaches every function the value may hold (routePass.resolve),
// and is a call the walk cannot follow where the value cannot be traced.
func (pass *routePass) call(node *routePassNode, call ssa.CallInstruction) {
	common := call.Common()
	switch {
	case common.StaticCallee() != nil:
		callee := common.StaticCallee()
		pass.reach(node, callee)
		if routePassDispatchers[callee.String()] {
			node.unresolved = append(node.unresolved, pass.site(call, callee.String()))
		}
	case common.IsInvoke():
		method := common.Method
		switch {
		case method.FullName() == "(net/http.Handler).ServeHTTP":
			node.unresolved = append(node.unresolved, pass.site(call, method.FullName()))
		case routePassAnswerWriter(common.Value, map[ssa.Value]bool{}):
		case routePassModuleInterface(method) || routePassModuleInterfaceValue(common.Value):
			// Its answer is the walk's, not the node's: invokeReads walks implementations itself,
			// and a node that kept its answer would keep one that was still being computed.
			node.invokes = append(node.invokes, routePassInvoke{method: method, at: pass.site(call, method.FullName())})
		}
	default:
		pass.reachValue(node, call, common.Value)
	}
}

// reachValue adds to node every function value may hold, and the call at as one the walk cannot
// follow where value cannot be traced.
func (pass *routePass) reachValue(node *routePassNode, at ssa.Instruction, value ssa.Value) {
	fns, why := pass.resolve(value, map[ssa.Value]bool{})
	for _, fn := range fns {
		pass.reach(node, fn)
	}
	if why != "" {
		node.unresolved = append(node.unresolved, pass.site(at, "a "+value.Type().String()+" "+why))
	}
}

// invokeReads is what a call of method, a method of an interface the module declares, reads: the
// union of what the implementations the program holds read and leave unfollowed, so a store the
// server command wires behind an interface (cmd/dispatch's mergeBotRecords behind the merge-bot
// reports) is read as the call's. An interface no type of the program implements has its
// implementations outside what the pass loads, and one a generic type of the module may implement
// has implementations the pass does not read; either is a call the walk cannot follow.
//
// A computation that meets a method whose own answer is still being computed reads it as nothing
// and marks the answers assumed. The outermost call then recomputes every answer, pass after pass,
// and stops after a pass that changes none: an answer only grows as the answers it reads grow, so
// the passes end, and once a pass changes nothing, every assumption it made of a method's answer
// is that answer. A method whose own implementation calls it (refs.taggedQueryer.Query calls
// store.Queryer.Query) marks an assumption on every pass, which is why the passes stop on no
// change, not on no assumption.
func (pass *routePass) invokeReads(method *types.Func) *routePassInvokeReads {
	if pass.invokeBusy[method] {
		pass.invokeAssumed = true
		return &routePassInvokeReads{}
	}
	if reads, ok := pass.invokeOf[method]; ok {
		return reads
	}
	outermost := len(pass.invokeBusy) == 0
	pass.readInvoke(method)
	if outermost && pass.invokeAssumed {
		for changed := true; changed; {
			changed = false
			for _, other := range slices.SortedFunc(maps.Keys(pass.invokeOf), func(a, b *types.Func) int {
				return strings.Compare(a.FullName(), b.FullName())
			}) {
				before := pass.invokeOf[other].size()
				if pass.readInvoke(other).size() != before {
					changed = true
				}
			}
		}
		pass.invokeAssumed = false
	}
	return pass.invokeOf[method]
}

// readInvoke computes invokeReads's answer for method and records it joined to the answer it had,
// so an answer never shrinks from one pass of the fixpoint to the next.
func (pass *routePass) readInvoke(method *types.Func) *routePassInvokeReads {
	pass.invokeBusy[method] = true
	defer delete(pass.invokeBusy, method)
	reads := &routePassInvokeReads{tables: map[string]string{}}
	unresolved := map[string]bool{}
	if before, ok := pass.invokeOf[method]; ok {
		maps.Copy(reads.tables, before.tables)
		for _, entry := range before.unresolved {
			unresolved[entry] = true
		}
		reads.why = before.why
	}
	implementations := pass.implementationsOf(method)
	switch {
	case pass.genericMethods[method.Name()]:
		reads.why = "which a generic type of the module may implement, whose implementations the pass does not read"
	case len(implementations) == 0:
		reads.why = "which no type the pass loads implements"
	}
	for _, fn := range implementations {
		tables, sinks := map[string]string{}, map[string]string{}
		left, _ := pass.walk(fn, tables, sinks)
		for _, table := range slices.Sorted(maps.Keys(tables)) {
			if _, held := reads.tables[table]; !held {
				reads.tables[table] = fn.String()
			}
		}
		for _, entry := range left {
			unresolved[entry] = true
		}
	}
	reads.unresolved = slices.Sorted(maps.Keys(unresolved))
	pass.invokeOf[method] = reads
	return reads
}

// routePassAnswerWriter reports whether value is read from an http.ResponseWriter: the writer
// the router hands the handler, or a value asserted from it.
func routePassAnswerWriter(value ssa.Value, seen map[ssa.Value]bool) bool {
	if seen[value] {
		return false
	}
	seen[value] = true
	if named, ok := types.Unalias(value.Type()).(*types.Named); ok && named.Obj().Pkg() != nil &&
		named.Obj().Pkg().Path() == "net/http" && named.Obj().Name() == "ResponseWriter" {
		return true
	}
	switch value := value.(type) {
	case *ssa.TypeAssert:
		return routePassAnswerWriter(value.X, seen)
	case *ssa.Extract:
		return routePassAnswerWriter(value.Tuple, seen)
	case *ssa.ChangeInterface:
		return routePassAnswerWriter(value.X, seen)
	case *ssa.Phi:
		for _, edge := range value.Edges {
			if !routePassAnswerWriter(edge, seen) {
				return false
			}
		}
		return len(value.Edges) > 0
	}
	return false
}

// site names a call the walk cannot follow: what it calls, the function that makes it, and where.
func (pass *routePass) site(at ssa.Instruction, what string) string {
	position := pass.prog.Fset.Position(at.Pos())
	return fmt.Sprintf("%s in %s (%s:%d)", what, at.Parent().String(), filepath.Base(position.Filename), position.Line)
}

// routePassModuleInterface reports whether method is a method of an interface a package of the
// module declares.
func routePassModuleInterface(method *types.Func) bool {
	signature, ok := method.Type().(*types.Signature)
	if !ok || signature.Recv() == nil {
		return false
	}
	if named, ok := types.Unalias(signature.Recv().Type()).(*types.Named); ok && named.Obj().Pkg() != nil {
		return strings.HasPrefix(named.Obj().Pkg().Path()+"/", routePassModulePrefix)
	}
	return method.Pkg() != nil && strings.HasPrefix(method.Pkg().Path()+"/", routePassModulePrefix)
}

// routePassModuleInterfaceValue reports whether value's own type is an interface a package of the
// module declares: a call of a method promoted from an interface it embeds is that interface's
// call, whatever package declares the method.
func routePassModuleInterfaceValue(value ssa.Value) bool {
	named, ok := types.Unalias(value.Type()).(*types.Named)
	return ok && types.IsInterface(named) && named.Obj().Pkg() != nil &&
		strings.HasPrefix(named.Obj().Pkg().Path()+"/", routePassModulePrefix)
}

// implementationsOf is each method of a type of the module that implements the interface method
// belongs to, for method.
func (pass *routePass) implementationsOf(method *types.Func) []*ssa.Function {
	if fns, ok := pass.implementations[method]; ok {
		return fns
	}
	if pass.implementers == nil {
		pass.implementers = map[string][]types.Type{}
		pass.genericMethods = map[string]bool{}
		packages := pass.prog.AllPackages()
		slices.SortFunc(packages, func(a, b *ssa.Package) int { return strings.Compare(a.Pkg.Path(), b.Pkg.Path()) })
		for _, pkg := range packages {
			if !strings.HasPrefix(pkg.Pkg.Path()+"/", routePassModulePrefix) {
				continue
			}
			for _, name := range slices.Sorted(maps.Keys(pkg.Members)) {
				declared, ok := pkg.Members[name].(*ssa.Type)
				if !ok {
					continue
				}
				named, ok := declared.Type().(*types.Named)
				if !ok || types.IsInterface(named) {
					continue
				}
				if named.TypeParams().Len() > 0 {
					// A generic type is instantiated per call site, so the pass reads no
					// implementation of its methods.
					for index := range named.NumMethods() {
						pass.genericMethods[named.Method(index).Name()] = true
					}
					continue
				}
				for _, typ := range []types.Type{named, types.NewPointer(named)} {
					set := pass.prog.MethodSets.MethodSet(typ)
					for index := range set.Len() {
						method := set.At(index).Obj().Name()
						pass.implementers[method] = append(pass.implementers[method], typ)
					}
				}
			}
		}
	}
	var fns []*ssa.Function
	iface, ok := method.Type().(*types.Signature).Recv().Type().Underlying().(*types.Interface)
	if ok {
		for _, typ := range pass.implementers[method.Name()] {
			if !types.Implements(typ, iface) {
				continue
			}
			if selection := pass.prog.MethodSets.MethodSet(typ).Lookup(method.Pkg(), method.Name()); selection != nil {
				if fn := pass.prog.MethodValue(selection); fn != nil {
					fns = append(fns, fn)
				}
			}
		}
	}
	slices.SortFunc(fns, func(a, b *ssa.Function) int { return strings.Compare(a.String(), b.String()) })
	pass.implementations[method] = fns
	return fns
}

// routePassTrim is text in one line, shortened for a message.
func routePassTrim(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	if len(text) > 120 {
		return text[:120] + "..."
	}
	return text
}
