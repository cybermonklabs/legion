//go:build !race

// The route pass: a static reading of every GET route the router mounts, held to a ledger
// (testdata/route_pass.tsv). It loads this package from source with the declared go
// (golang.org/x/tools/go/packages), builds it and every package of the module it imports to SSA,
// and walks each route's handler. It runs in api_route_pass_test alone, in the plain build: the
// race build would slow the type checker several times over and the load holds the module's
// syntax, so the file carries `//go:build !race` and no race target compiles it.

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
	"strings"
	"sync"
	"testing"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/testcheckout"
)

// routePassLedger is the ledger the pass is held to: one row per GET route the router mounts, by
// its pattern, with the rows it reads as the route survey classed them (reads), whether the pass
// finds the route checked (checked), and the part of a checked route's answer a reviewed reading
// found leaking, with its evidence (leak).
const routePassLedger = "testdata/route_pass.tsv"

// routePassHeader is the ledger's first line.
const routePassHeader = "pattern\treads\tchecked\tleak"

// routePassReads are the classes a ledger row's reads may name: a project's rows (P), a session's
// or a person's own rows (S), a repository's (G), the rows of other routes a read of several
// records runs (M), and no project data (D).
var routePassReads = []string{"P", "S", "G", "M", "D"}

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
	store.PersonSeesProjectSQL,
}

// routePassTable is a table name a statement's text reads or writes, after from, join, update or
// into, schema-qualified or not.
var routePassTable = regexp.MustCompile(`(?i)\b(?:from|join|update|into)\s+(?:only\s+)?(?:public\.)?"?([a-z_][a-z0-9_]*)`)

// TestTheRoutePassPairIsTheLedgers computes, for each GET route, whether it is checked: its
// handler reaches a viewer sink (routePassViewerSinks), the route passes withinSeenDocument, it is
// classed sightPath, or every table of a class other than N its handler reads has its live policy
// (store.RowSecurityTable.Live), which a route that reads no such table meets. The walk does not
// enter the caller's resolution ((*server).optionalActor): it reads a credential's row
// (agent_tokens, class W), which authenticates the caller and is no project's row, and every
// authenticated route reaches it. A route that serves other routes through a mux
// (routePassDispatches) reads what they read and is checked only where each of them is. The test
// fails where a route's checked differs from the ledger's, where the count of routes that read
// project rows with no check rises past the ledger's, where a route and a ledger row do not pair
// up, where a route is checked because it reads no table (or only live ones) while its walk leaves
// a call it cannot resolve, and where a checked route that composes a leaking route names no leak;
// and it logs the pair: that count, and the checked routes whose ledger row names a leak over
// every checked route.
func TestTheRoutePassPairIsTheLedgers(t *testing.T) {
	t.Parallel()
	pass := loadRoutePass(t)
	ledger := readRoutePassLedger(t)

	var computed []routePassRow
	byName := map[string]*routePassRow{}
	var faults []string
	for _, route := range (&server{}).routes() {
		if route.Method != http.MethodGet {
			continue
		}
		row, err := pass.row(route)
		if err != nil {
			faults = append(faults, err.Error())
			continue
		}
		computed = append(computed, row)
	}
	for index := range computed {
		byName[http.MethodGet+" "+computed[index].pattern] = &computed[index]
	}
	// A route that serves other routes through a mux (routePassDispatches) answers each of them as
	// its single read answers it: it reads what they read, and it is checked only where each of them
	// is and its own handler is.
	for index := range computed {
		row := &computed[index]
		for _, name := range row.composes {
			child, mounted := byName[name]
			if !mounted {
				faults = append(faults, fmt.Sprintf("GET %s: it composes %s, which is no GET route the table mounts", row.pattern, name))
				continue
			}
			if len(child.composes) > 0 {
				faults = append(faults, fmt.Sprintf("GET %s: it composes %s, which composes routes in turn", row.pattern, name))
				continue
			}
			for table := range child.tables {
				if _, held := row.tables[table]; !held {
					row.tables[table] = name
				}
			}
			for sink := range child.sinks {
				if _, held := row.sinks[sink]; !held {
					row.sinks[sink] = name
				}
			}
			if !child.checked && row.checked {
				row.checked, row.why = false, "composes "+name+", which "+child.why
			}
		}
	}
	if len(faults) > 0 {
		t.Fatalf("the route pass cannot walk %d GET routes:\n%s", len(faults), strings.Join(faults, "\n"))
	}
	writeRoutePassComputed(t, computed)

	unchecked, checked, leaking := 0, 0, 0
	seen := map[string]bool{}
	for _, row := range computed {
		seen[row.pattern] = true
		held, ok := ledger[row.pattern]
		if row.checked {
			checked++
			if held.leak != "" {
				leaking++
			}
		} else {
			unchecked++
		}
		switch {
		case !ok:
			t.Errorf("GET %s is mounted and the ledger holds no row for it; the pass reads it checked=%s (%s)", row.pattern, yesNo(row.checked), row.why)
		case held.checked != row.checked:
			t.Errorf("GET %s: the ledger says checked=%s and the pass reads checked=%s (%s); tables %s; sinks %s",
				row.pattern, yesNo(held.checked), yesNo(row.checked), row.why, row.tableList(), row.sinkList())
		}
		if row.checked && row.vacuous && len(row.unresolved) > 0 {
			t.Errorf("GET %s %s, and its walk leaves %d call(s) it cannot resolve, any of which may read a project's rows: %s",
				row.pattern, row.why, len(row.unresolved), strings.Join(row.unresolved, "; "))
		}
		if row.checked && held.leak == "" {
			for _, name := range row.composes {
				if child := ledger[strings.TrimPrefix(name, http.MethodGet+" ")]; child.leak != "" {
					t.Errorf("GET %s composes %s, whose ledger row names a leak, and its own row names none", row.pattern, name)
				}
			}
		}
	}
	ledgerUnchecked := 0
	for pattern, held := range ledger {
		if !held.checked {
			ledgerUnchecked++
		}
		if !seen[pattern] {
			t.Errorf("the ledger holds a row for GET %s, which the router does not mount", pattern)
		}
	}
	t.Logf("route pass pair: GET routes reading project rows with no check: %d; checked routes leaking part of their answer: %d of %d",
		unchecked, leaking, checked)
	if unchecked > ledgerUnchecked {
		t.Errorf("GET routes reading project rows with no check rose from the ledger's %d to %d", ledgerUnchecked, unchecked)
	}
}

// routePassRow is one GET route as the pass reads it, or as the ledger holds it: its pattern,
// whether it is checked and why, the classed tables its handler reads, each with the function whose
// constant names it, and the viewer sinks it reaches, each with the function that reaches it.
type routePassRow struct {
	pattern string
	reads   string
	checked bool
	leak    string
	why     string
	handler string
	tables  map[string]string
	sinks   map[string]string
	// vacuous says the route is checked because it reads no table of a class other than N, or only
	// tables that have their live policy: a reading only a complete walk proves.
	vacuous bool
	// unresolved is each call the walk could not follow, with the function that makes it: a call
	// of a function value of unknown origin, or a dispatch through http.ServeMux, an
	// http.HandlerFunc or an http.Handler.
	unresolved []string
	// composes is each route, "GET <pattern>", the route serves through a mux (routePassDispatches).
	composes []string
}

func yesNo(value bool) string {
	if value {
		return "yes"
	}
	return "no"
}

// tableList is the row's tables, each with its class and the function whose constant names it.
func (row routePassRow) tableList() string {
	names := slices.Sorted(maps.Keys(row.tables))
	listed := make([]string, len(names))
	for index, name := range names {
		listed[index] = fmt.Sprintf("%s:%s<-%s", name, store.RowSecurityClasses[name].Class, row.tables[name])
	}
	return "[" + strings.Join(listed, " ") + "]"
}

// sinkList is the row's viewer sinks, each with the function that reaches it.
func (row routePassRow) sinkList() string {
	names := slices.Sorted(maps.Keys(row.sinks))
	listed := make([]string, len(names))
	for index, name := range names {
		listed[index] = name + "<-" + row.sinks[name]
	}
	return "[" + strings.Join(listed, " ") + "]"
}

// readRoutePassLedger reads the ledger, by pattern, failing on a malformed or repeated row.
func readRoutePassLedger(t *testing.T) map[string]routePassRow {
	t.Helper()
	text, err := os.ReadFile(routePassLedger)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(text), "\n"), "\n")
	if len(lines) == 0 || lines[0] != routePassHeader {
		t.Fatalf("%s: its first line is not %q", routePassLedger, routePassHeader)
	}
	ledger := map[string]routePassRow{}
	for number, line := range lines[1:] {
		fields := strings.Split(line, "\t")
		if len(fields) != 4 {
			t.Fatalf("%s:%d: %d fields, not 4", routePassLedger, number+2, len(fields))
		}
		row := routePassRow{pattern: fields[0], reads: fields[1], leak: fields[3]}
		switch fields[2] {
		case "yes":
			row.checked = true
		case "no":
		default:
			t.Fatalf("%s:%d: checked is %q, not yes or no", routePassLedger, number+2, fields[2])
		}
		if !slices.Contains(routePassReads, row.reads) {
			t.Fatalf("%s:%d: reads is %q, not one of %v", routePassLedger, number+2, row.reads, routePassReads)
		}
		if !row.checked && row.leak != "" {
			t.Fatalf("%s:%d: GET %s is unchecked and names a leak; a leak is a part of a checked route's answer", routePassLedger, number+2, row.pattern)
		}
		if _, repeated := ledger[row.pattern]; repeated {
			t.Fatalf("%s:%d: GET %s has a row already", routePassLedger, number+2, row.pattern)
		}
		ledger[row.pattern] = row
	}
	return ledger
}

// writeRoutePassComputed writes the rows the pass computed, with each row's handler, reason,
// tables and sinks, into the test's undeclared outputs, where a run's artifact keeps them for the
// change that moves a route to read.
func writeRoutePassComputed(t *testing.T, rows []routePassRow) {
	t.Helper()
	dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if dir == "" {
		return
	}
	var text strings.Builder
	text.WriteString("pattern\tchecked\twhy\thandler\ttables\tsinks\tcomposes\tunresolved\n")
	for _, row := range rows {
		fmt.Fprintf(&text, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", row.pattern, yesNo(row.checked), row.why, row.handler, row.tableList(), row.sinkList(),
			strings.Join(row.composes, " "), strings.Join(row.unresolved, "; "))
	}
	if err := os.WriteFile(filepath.Join(dir, "route_pass_computed.tsv"), []byte(text.String()), 0o644); err != nil {
		t.Fatal(err)
	}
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
	// dataFreeOf is dataFree's answer, by the interface's method.
	dataFreeOf map[*types.Func]string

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
// its own tables at a past cut (asof.Bind, asof.Shadows), whose shadow definitions name every table
// the cut can read, though the rewritten statement reads only the tables the caller's text names.
var routePassBoundaries = []any{
	asof.Bind,
	asof.Shadows,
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
		dataFreeOf:      map[*types.Func]string{},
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
		} else {
			unresolved = append(unresolved, current.node.unresolved...)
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
					for _, match := range routePassTable.FindAllStringSubmatch(constant.StringVal(value.Value), -1) {
						name := strings.ToLower(match[1])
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
// module declares is followed nowhere, since the walk cannot tell which implementation a call
// reaches, and adds nothing where every implementation the program holds reads no table outside
// class N and makes no call the walk cannot follow (routePass.dataFree); otherwise it is a call
// the walk cannot follow. A call of another interface's method goes past the module, into the
// standard library's or a dependency's types, and is no read. A call of a function value reaches
// every function the value may hold (routePass.resolve), and is a call the walk cannot follow
// where the value cannot be traced.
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
		case routePassModuleInterface(method):
			if why := pass.dataFree(method); why != "" {
				node.unresolved = append(node.unresolved, pass.site(call, method.FullName()+", "+why))
			}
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

// dataFree is why a call of method, a method of an interface the module declares, may read a
// project's rows, and empty where every implementation the program holds reads no table outside
// class N and leaves no call the walk cannot follow. An interface no type of the program implements
// has its implementations outside what the pass loads, which it cannot read.
func (pass *routePass) dataFree(method *types.Func) string {
	if why, ok := pass.dataFreeOf[method]; ok {
		return why
	}
	pass.dataFreeOf[method] = "" // a call of method within its own implementations adds nothing more
	why := ""
	implementations := pass.implementationsOf(method)
	if len(implementations) == 0 {
		why = "which no type the pass loads implements"
	}
	for _, fn := range implementations {
		tables, sinks := map[string]string{}, map[string]string{}
		unresolved, _ := pass.walk(fn, tables, sinks)
		var reads []string
		for table := range tables {
			if store.RowSecurityClasses[table].Class != store.RowSecurityNone {
				reads = append(reads, table)
			}
		}
		slices.Sort(reads)
		switch {
		case len(reads) > 0:
			why = "whose implementation " + fn.String() + " reads " + strings.Join(reads, " ")
		case len(unresolved) > 0:
			why = "whose implementation " + fn.String() + " leaves " + unresolved[0]
		}
		if why != "" {
			break
		}
	}
	pass.dataFreeOf[method] = why
	return why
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

// implementationsOf is each method of a type of the module that implements the interface method
// belongs to, for method.
func (pass *routePass) implementationsOf(method *types.Func) []*ssa.Function {
	if fns, ok := pass.implementations[method]; ok {
		return fns
	}
	if pass.implementers == nil {
		pass.implementers = map[string][]types.Type{}
		for _, pkg := range pass.prog.AllPackages() {
			if !strings.HasPrefix(pkg.Pkg.Path()+"/", routePassModulePrefix) {
				continue
			}
			for _, member := range pkg.Members {
				declared, ok := member.(*ssa.Type)
				if !ok {
					continue
				}
				named, ok := declared.Type().(*types.Named)
				if !ok || named.TypeParams().Len() > 0 || types.IsInterface(named) {
					continue
				}
				for _, typ := range []types.Type{named, types.NewPointer(named)} {
					set := pass.prog.MethodSets.MethodSet(typ)
					for index := range set.Len() {
						name := set.At(index).Obj().Name()
						pass.implementers[name] = append(pass.implementers[name], typ)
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
	pass.implementations[method] = fns
	return fns
}

// routePassFuncValue reports whether value is a function value.
func routePassFuncValue(value ssa.Value) bool {
	_, ok := value.Type().Underlying().(*types.Signature)
	return ok
}

// resolve is every function of the module value, a function value, may hold, and why it cannot
// be traced, empty where it can. It traces a value flow-insensitively, as a call graph's builder
// does for a function value:
//   - a function or a closure is itself; a builtin, a nil and a parameter hold no module function
//     the walk has not reached, since every function value handed to a call is resolved where it
//     is handed (routePass.read);
//   - a captured value is every value a closure of its function is made with, wherever the module
//     makes one (routePass.closures), so a closure reached through a place a field holds brings
//     what its maker captured;
//   - a value loaded from a place is every function value the module's code stores there
//     (routePass.stored): a package-level or local variable, a struct field, or a place of its
//     type, a slice's or a map's element among them;
//   - a value a call answers is every value the callee returns there, where the callee is the
//     module's, and nothing where it is past the module (context.WithCancel's CancelFunc), which
//     can hold only what the module handed it;
//   - anything else, a value asserted from an interface among them, cannot be traced.
func (pass *routePass) resolve(value ssa.Value, seen map[ssa.Value]bool) ([]*ssa.Function, string) {
	if seen[value] {
		return nil, ""
	}
	seen[value] = true
	switch value := value.(type) {
	case *ssa.Function:
		return []*ssa.Function{value}, ""
	case *ssa.MakeClosure:
		return []*ssa.Function{value.Fn.(*ssa.Function)}, ""
	case *ssa.Builtin, *ssa.Const, *ssa.Parameter:
		return nil, ""
	case *ssa.FreeVar:
		return pass.resolveAll(pass.bindings(value), seen)
	case *ssa.ChangeType:
		return pass.resolve(value.X, seen)
	case *ssa.Phi:
		return pass.resolveAll(value.Edges, seen)
	case *ssa.UnOp:
		if value.Op == token.MUL {
			return pass.resolveAll(pass.storedAt(value.X), seen)
		}
	case *ssa.Field:
		if field := routePassField(value.X.Type(), value.Field); field != nil {
			return pass.resolveAll(pass.stored[field], seen)
		}
	case *ssa.Index, *ssa.Lookup:
		return pass.resolveAll(pass.stored[routePassTypeKey(value.Type())], seen)
	case *ssa.Extract:
		return pass.resolveResult(value.Tuple, value.Index, seen)
	case *ssa.Call:
		return pass.resolveResult(value, 0, seen)
	}
	return nil, "whose value the pass cannot trace"
}

// resolveAll is resolve over values.
func (pass *routePass) resolveAll(values []ssa.Value, seen map[ssa.Value]bool) ([]*ssa.Function, string) {
	var fns []*ssa.Function
	for _, value := range values {
		resolved, why := pass.resolve(value, seen)
		if why != "" {
			return nil, why
		}
		fns = append(fns, resolved...)
	}
	return fns, ""
}

// resolveResult is resolve of the index-th value tuple answers: a call's result, or a map's.
func (pass *routePass) resolveResult(tuple ssa.Value, index int, seen map[ssa.Value]bool) ([]*ssa.Function, string) {
	switch tuple := tuple.(type) {
	case *ssa.Lookup:
		if mapping, ok := tuple.X.Type().Underlying().(*types.Map); ok {
			return pass.resolveAll(pass.stored[routePassTypeKey(mapping.Elem())], seen)
		}
		return nil, ""
	case *ssa.Call:
		var callees []*ssa.Function
		switch {
		case tuple.Call.StaticCallee() != nil:
			callees = []*ssa.Function{tuple.Call.StaticCallee()}
		case tuple.Call.IsInvoke():
			if !routePassModuleInterface(tuple.Call.Method) {
				return nil, ""
			}
			callees = pass.implementationsOf(tuple.Call.Method)
		default:
			resolved, why := pass.resolve(tuple.Call.Value, seen)
			if why != "" {
				return nil, why
			}
			callees = resolved
		}
		var results []ssa.Value
		for _, callee := range callees {
			if len(callee.Blocks) == 0 && callee.Origin() != nil {
				callee = callee.Origin()
			}
			if !routePassFollows(callee) {
				continue
			}
			for _, block := range callee.Blocks {
				if ret, ok := block.Instrs[len(block.Instrs)-1].(*ssa.Return); ok && index < len(ret.Results) {
					results = append(results, ret.Results[index])
				}
			}
		}
		return pass.resolveAll(results, seen)
	}
	return nil, "whose value the pass cannot trace"
}

// storedAt is every function value the module's code stores at addr.
func (pass *routePass) storedAt(addr ssa.Value) []ssa.Value {
	switch addr := addr.(type) {
	case *ssa.Global:
		return pass.stored[addr]
	case *ssa.Alloc:
		return pass.stored[addr]
	case *ssa.FieldAddr:
		if field := routePassField(addr.X.Type(), addr.Field); field != nil {
			return pass.stored[field]
		}
	case *ssa.FreeVar:
		// A captured variable: the place each closure of its function is made with.
		var values []ssa.Value
		for _, binding := range pass.bindings(addr) {
			values = append(values, pass.storedAt(binding)...)
		}
		return values
	}
	if pointer, ok := addr.Type().Underlying().(*types.Pointer); ok {
		return pass.stored[routePassTypeKey(pointer.Elem())]
	}
	return nil
}

// bindings is the value each closure of free's function is made with for free, wherever the
// module makes one.
func (pass *routePass) bindings(free *ssa.FreeVar) []ssa.Value {
	at := slices.Index(free.Parent().FreeVars, free)
	if at < 0 {
		return nil
	}
	var values []ssa.Value
	for _, closure := range pass.closures[free.Parent()] {
		values = append(values, closure.Bindings[at])
	}
	return values
}

// routePassField is the origin of the field-th field of the struct typ holds or points to, nil
// where it holds none.
func routePassField(typ types.Type, field int) *types.Var {
	if pointer, ok := typ.Underlying().(*types.Pointer); ok {
		typ = pointer.Elem()
	}
	structure, ok := typ.Underlying().(*types.Struct)
	if !ok || field >= structure.NumFields() {
		return nil
	}
	return structure.Field(field).Origin()
}

// routePassTypeKey is the key of every place of typ that is no variable and no field: a slice's,
// an array's or a map's element, or a place a pointer of no known origin points to.
func routePassTypeKey(typ types.Type) string {
	return "type " + types.TypeString(typ, nil)
}

// indexStores reads, once, every store of a function value in the module's code (routePass.stored)
// and every closure it makes (routePass.closures).
func (pass *routePass) indexStores() {
	for fn := range ssautil.AllFunctions(pass.prog) {
		if fn.Pkg == nil || !strings.HasPrefix(fn.Pkg.Pkg.Path()+"/", routePassModulePrefix) {
			continue
		}
		for _, block := range fn.Blocks {
			for _, instruction := range block.Instrs {
				switch instruction := instruction.(type) {
				case *ssa.MakeClosure:
					closure := instruction.Fn.(*ssa.Function)
					pass.closures[closure] = append(pass.closures[closure], instruction)
				case *ssa.Store:
					if !routePassFuncValue(instruction.Val) {
						continue
					}
					var key any
					switch addr := instruction.Addr.(type) {
					case *ssa.Global:
						key = addr
					case *ssa.Alloc:
						key = addr
					case *ssa.FieldAddr:
						if field := routePassField(addr.X.Type(), addr.Field); field != nil {
							key = field
						}
					}
					if key == nil {
						key = routePassTypeKey(instruction.Val.Type())
					}
					pass.stored[key] = append(pass.stored[key], instruction.Val)
				case *ssa.MapUpdate:
					if routePassFuncValue(instruction.Value) {
						key := routePassTypeKey(instruction.Value.Type())
						pass.stored[key] = append(pass.stored[key], instruction.Value)
					}
				}
			}
		}
	}
}

// globalNode is a package-level variable's part of a walk: what its package's initializer does to
// compute its value. That is every instruction of the package's init functions that stores into
// the variable, every instruction whose value such an instruction reads (back to the constants and
// calls a value is made of), and every instruction that fills an aggregate so made (a field or an
// element stored, a map entry set, a call handed it), so a statement assembled at initialization
// from constants and access clauses, `"select … from issues i where " + access.ProjectClause(…)`,
// and a table of statements, are read where a handler reads the variable.
func (pass *routePass) globalNode(global *ssa.Global) *routePassNode {
	if node, ok := pass.globals[global]; ok {
		return node
	}
	node := &routePassNode{}
	pass.globals[global] = node
	if global.Pkg != nil {
		users := pass.initUsers(global.Pkg)
		taken := map[ssa.Instruction]bool{}
		related := map[ssa.Value]bool{}
		var take func(ssa.Instruction)
		var relate func(ssa.Value)
		relate = func(value ssa.Value) {
			if value == nil || related[value] {
				return
			}
			related[value] = true
			if instruction, ok := value.(ssa.Instruction); ok {
				take(instruction)
			}
			var referrers []ssa.Instruction
			if other, ok := value.(*ssa.Global); ok {
				referrers = users[other]
			} else if refs := value.Referrers(); refs != nil {
				referrers = *refs
			}
			for _, referrer := range referrers {
				switch user := referrer.(type) {
				case *ssa.Store:
					if user.Addr == value {
						take(user)
					}
				case *ssa.MapUpdate:
					if user.Map == value {
						take(user)
					}
				case *ssa.FieldAddr, *ssa.IndexAddr, *ssa.Slice:
					take(referrer)
					relate(referrer.(ssa.Value))
				case ssa.CallInstruction:
					take(referrer)
				}
			}
		}
		take = func(instruction ssa.Instruction) {
			if taken[instruction] {
				return
			}
			taken[instruction] = true
			var operands []*ssa.Value
			for _, operand := range instruction.Operands(operands) {
				if *operand == nil {
					continue
				}
				if _, isGlobal := (*operand).(*ssa.Global); isGlobal && *operand != global {
					continue
				}
				relate(*operand)
			}
		}
		relate(global)
		instructions := make([]ssa.Instruction, 0, len(taken))
		for instruction := range taken {
			instructions = append(instructions, instruction)
		}
		pass.read(node, instructions)
		node.globals = slices.DeleteFunc(node.globals, func(other *ssa.Global) bool { return other == global })
		// A call the initializer makes runs once, before any request, so no request reads through it.
		node.unresolved = nil
	}
	return node
}

// initUsers is, for each package-level variable of pkg, the instructions of pkg's init functions
// that name it, read once per package.
func (pass *routePass) initUsers(pkg *ssa.Package) map[*ssa.Global][]ssa.Instruction {
	if users, ok := pass.inits[pkg]; ok {
		return users
	}
	users := map[*ssa.Global][]ssa.Instruction{}
	var operands []*ssa.Value
	for name, member := range pkg.Members {
		fn, ok := member.(*ssa.Function)
		if !ok || (name != "init" && !strings.HasPrefix(name, "init#")) {
			continue
		}
		for _, block := range fn.Blocks {
			for _, instruction := range block.Instrs {
				operands = instruction.Operands(operands[:0])
				for _, operand := range operands {
					if global, ok := (*operand).(*ssa.Global); ok {
						users[global] = append(users[global], instruction)
					}
				}
			}
		}
	}
	pass.inits[pkg] = users
	return users
}
