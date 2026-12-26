// Package storesites holds the rule that internal/storesites/sites.json, the register of store
// call sites, names each call that sends a $JS.API.STREAM. request in a package cmd/listener or
// cmd/dispatch imports, and no other: the processes that may run with
// ENVOY_STREAMS_OPERATOR_MADE make no store while it is set, and the register's test and the audit
// target hold each site the register names to what the processes do, so a call the register lacks
// is one nothing holds.
//
// A site is a call, in a non-test file, that is one of these:
//
//   - a call of a method of storesites.Methods, resolved by its types (a call through
//     nats.JetStreamContext names the interface that declares the method), on the store its
//     argument names, or for a handle's method (a bucket's Status, a stream's Info, an object
//     store's Put) the store the handle was opened on, where the rule follows it to its open in the
//     same function. An object store's Get also follows an object's link into a bucket the server
//     names, a second site whose store folds to no constant;
//   - any other call, but one of the standard library's and of the recorder's (package
//     internal/siterecord), with an argument, a string or a nats.Msg, whose subject folds to a
//     string that starts $JS.API.STREAM.: a module interface's method and a nats.go request
//     alike. A known stream-API prefix with an unclassified verb is reported, because it
//     cannot be held to the register's verb table;
//   - a call of a helper: a module function one of whose sites takes its store, or its subject,
//     from a parameter. The helper's own call is then no site, and each call of the helper is,
//     on the store its argument gives. The register's helpers name a function whose calls the rule
//     cannot follow, an interface method say, with the parameter that names its store;
//   - a method of storesites.Methods, or a helper whose store a parameter names, taken as a
//     value: the call through the value sends the request, so the value is the site, on its
//     handle's store, on no store for a method that names none, and else on one that folds to no
//     constant.
//
// The rule folds a string through constants, concatenation, fmt.Sprintf with %s and %v, a
// conversion, the values a local variable takes in its function (a += over a range of a variadic
// parameter among them), a field of a value built in a literal, a local variable or the return of
// a function of the package (a configuration's Name or Bucket, a nats.Msg's Subject), a handle's
// Bucket(), the handle a table's method opens, and the result of a module function whose fact
// says what it returns over its parameters (bus.jsAPI). A site whose store folds to no constant,
// in a function no helper, is listed once for each store it can take.
//
// Interface declarations are checked against local implementations and direct imports. Typed
// assignments, ranges, arguments, type-parameter instantiations, returns and container elements
// also pair an interface with the actual implementation where they are wired, including
// instantiated generic types. Package facts carry interface method locations, even for unexported
// consumer interfaces, so a wiring package can name the helper without either side importing the other.
//
// A pass sees one package, so what each package holds is carried as facts, as eventtypes carries
// its census: the facts analyzer (storesitecalls) exports, for each package of the module, the
// sites, the helpers an interface hides and the functions the run's build leaves out, of the
// package and of each package its non-test files import, directly or through another; and an
// object fact for each exported helper, string builder and retained execution entry. Lowered
// execution definitions belong once to their lowering package; imported entries resolve them
// through the package closure. Runtime contributions retain their owning source until root
// assembly attaches them to obligations. The rule is judged in the passes of
// cmd/listener and cmd/dispatch over the packages their non-test files reach, so a package only a
// test imports is outside it, and a package is held from the change at which a binary first
// imports it. It reports, at the call, each site the register does not list, with the entry to
// add, each whose verbs differ from the entry's, and each whose store folds to no constant that
// the register lists under no store; at the interface's method, a helper an interface method
// reaches that the register's helpers do not name; and at the root's package clause, each entry
// of a package in the closure that no call matches. It never reads a line number.
//
// It judges only the files a build with no tag selects, so each tag set's run of
// //packages/envoy:code_rules_vet sees the same closure: a file only a tag compiles holds no site,
// and an entry whose function a file the run leaves out declares is not stale. It skips the
// recorder's package by its path: no call of it is a site, and no entry may name it.
package storesites

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	register "github.com/sjawhar/envoy/internal/storesites"
)

const (
	listenerRoot = report.ModulePath + "/cmd/listener"
	dispatchRoot = report.ModulePath + "/cmd/dispatch"
	// recorder is the site recorder's package, which the rule skips.
	recorder = report.ModulePath + "/internal/siterecord"
	// sitesFile names the register in each message.
	sitesFile = "internal/storesites/sites.json"
)

// roots are the binaries whose closures the register describes.
var roots = []string{listenerRoot, dispatchRoot}

// Analyzer is the rule over the register, internal/storesites/sites.json, and the two binaries.
var Analyzer = registered()

func registered() *analysis.Analyzer {
	list, err := register.Load()
	analyzer := newAnalyzer(list, roots)
	if err != nil {
		judge := analyzer.Run
		analyzer.Run = func(pass *analysis.Pass) (any, error) {
			if slices.Contains(roots, pass.Pkg.Path()) {
				report.Absence(pass, token.NoPos, "%s does not read: %v", sitesFile, err)
				return nil, nil
			}
			return judge(pass)
		}
	}
	return analyzer
}

// newAnalyzer is the rule over list, judged in the passes of roots.
func newAnalyzer(list register.List, roots []string) *analysis.Analyzer {
	calls := &analysis.Analyzer{
		Name:       "storesitecalls",
		Doc:        "finds the calls of each package of the module that send a $JS.API.STREAM. request, and the helpers that pass a store on, for the storesites rule; it holds no rule and reports nothing",
		Run:        func(pass *analysis.Pass) (any, error) { return summarise(pass, list), nil },
		FactTypes:  []analysis.Fact{new(census), new(funcFact)},
		ResultType: reflect.TypeFor[*census](),
	}
	return &analysis.Analyzer{
		Name:     "storesites",
		Doc:      "reports, in the passes of cmd/listener and cmd/dispatch, a call that sends a $JS.API.STREAM. request in a package either imports that internal/storesites/sites.json does not list, one whose verbs differ from its entry's, one whose store folds to no constant and that the register lists under no store, a helper an interface hides that the register's helpers do not name, and an entry of a package in the closure that no call matches",
		Requires: []*analysis.Analyzer{calls},
		Run: func(pass *analysis.Pass) (any, error) {
			if slices.Contains(roots, pass.Pkg.Path()) {
				judge(pass, list, pass.ResultOf[calls].(*census))
			}
			return nil, nil
		},
	}
}

// census is the package fact of each package of the module that is no main package: what it and
// each package its non-test files reach hold, one Package each, sorted by path. It is also the
// result of a pass, with the pass's own package in it.
type census struct {
	Packages []Package
}

func (*census) AFact() {}

// Package is what one package's judged files hold.
type Package struct {
	Path             string
	Sites            []Site
	Calls            []register.Call
	Hidden           []Hidden
	Unclassified     []Unclassified
	InterfaceMethods []methodSite
	Implementations  []executionImplementation
	ExecutionMethods []register.Source
	Execution        []executionFunction
	Contributions    []executionContribution
	// Unseen is each function a file the run leaves out declares, where a build with no tag
	// selects the file.
	Unseen []string
}

// Site is one site of a package, as the register keys it, and where it is.
type Site struct {
	Function string
	Call     string
	Store    string
	// Folded is false for a site whose store folds to no constant; its Ordinal then counts among
	// its function's calls of Call that fold to none.
	Folded      bool
	Ordinal     int
	Verbs       []register.Verb
	Role        register.Role
	NativeAPI   string
	NativeCalls []string
	At          report.Site
	Origin      register.Origin
	Runtime     []register.Location
}

// Hidden is an interface method whose calls the rule cannot follow: its implementation, Through,
// is a method of register.Methods or names its store by a parameter. Helper is the register's
// entry that names the interface method, where the rule can write one.
type Hidden struct {
	Call    string
	Through string
	Helper  *register.Helper
	At      report.Site
}

// Unclassified is a call with a stream-API subject whose verb the rule cannot read, as Subject
// shows it, so no entry of the register can hold it.
type Unclassified struct {
	Function string
	Call     string
	Subject  string
	At       report.Site
}

type executionContribution struct {
	Source    register.Source
	Locations []register.Location
}

func summarise(pass *analysis.Pass, list register.List) *census {
	result := &census{}
	if !report.InModule(pass.Pkg.Path()) {
		return result
	}
	files := judgedFiles(pass)
	closure := carried(pass, files)
	own := Package{Path: pass.Pkg.Path(), Unseen: unseen(pass)}
	if pass.Pkg.Path() != recorder {
		f := newFinder(pass, list, files, closure)
		own.ExecutionMethods = f.executionMethodSources()
		own.Implementations = f.executionInterfaceUses(files, closure)
		own.Sites, own.Unclassified = f.sites(files)
		own.InterfaceMethods = interfaceMethods(pass, files)
		own.Hidden = f.hidden(files, closure)
		f.exportFacts()
		own.Calls = f.callContexts
		own.Execution = f.executionDefinitions()
		own.Contributions = f.executionContributions()
	}
	closure[own.Path] = own
	for _, path := range slices.Sorted(maps.Keys(closure)) {
		result.Packages = append(result.Packages, closure[path])
	}
	// No package imports a main package, a test's generated one among them, so its census serves
	// no pass and it exports none.
	if pass.Pkg.Name() != "main" {
		pass.ExportPackageFact(result)
	}
	return result
}

// carried is what the facts of the packages files import carry, by path: only an import a judged
// file names counts, so a package only a test imports is outside the closure.
func carried(pass *analysis.Pass, files []*ast.File) map[string]Package {
	named := map[string]bool{}
	for _, file := range files {
		for _, spec := range file.Imports {
			if path, err := strconv.Unquote(spec.Path.Value); err == nil {
				named[path] = true
			}
		}
	}
	closure := map[string]Package{}
	for _, imported := range pass.Pkg.Imports() {
		var fact census
		if !named[imported.Path()] || !pass.ImportPackageFact(imported, &fact) {
			continue
		}
		for _, pkg := range fact.Packages {
			if _, held := closure[pkg.Path]; !held {
				closure[pkg.Path] = pkg
			}
		}
	}
	return closure
}

// sites is each site of files, keyed as the register keys it, and each call whose verb the rule
// cannot classify.
func (f *finder) sites(files []*ast.File) ([]Site, []Unclassified) {
	var all []found
	for _, fn := range slices.SortedFunc(maps.Keys(f.decls), func(a, b *types.Func) int { return cmp.Compare(a.Pos(), b.Pos()) }) {
		all = append(all, f.summarize(fn).sites...)
	}
	for _, file := range files {
		for _, decl := range file.Decls {
			if gen, ok := decl.(*ast.GenDecl); ok && gen.Tok == token.VAR {
				found, _ := newScope(f, gen, nil).read(gen, packageLevel)
				all = append(all, found...)
			}
		}
	}
	locations := f.runtimeLocations(files)
	slices.SortStableFunc(all, func(a, b found) int { return cmp.Compare(a.pos, b.pos) })
	var allocated []register.Obligation
	var positions []report.Site
	var unclassified []Unclassified
	for _, found := range all {
		at, _ := report.SiteOf(f.pass, found.pos)
		if found.unclassified != "" {
			unclassified = append(unclassified, Unclassified{Function: found.function, Call: found.call, Subject: found.unclassified, At: at})
			continue
		}
		origin := found.origin
		if !origin.IsValid() {
			origin = found.pos
		}
		source, _ := report.SiteOf(f.pass, origin)
		positions = append(positions, at)
		allocated = append(allocated, register.Obligation{
			Function: found.function, Call: found.call, Store: found.store, Folded: found.folded, Verbs: found.verbs, Role: found.role, NativeAPI: found.nativeAPI, NativeCalls: found.nativeCalls,
			Origin: register.Origin{Path: source.Path, Line: source.Line, Column: source.Column}, Runtime: locations[origin],
		})
	}
	register.Allocate(allocated)
	sites := make([]Site, len(allocated))
	for i, site := range allocated {
		sites[i] = Site{
			Function: site.Function, Call: site.Call, Store: site.Store, Folded: site.Folded, Ordinal: site.Ordinal, Verbs: site.Verbs, Role: site.Role, NativeAPI: site.NativeAPI, NativeCalls: site.NativeCalls,
			At: positions[i], Origin: site.Origin, Runtime: site.Runtime,
		}
	}
	return sites, unclassified
}

// exportFacts exports the fact of each exported function whose result the rule folds or that is
// a helper.
func (f *finder) exportFacts() {
	for _, fn := range slices.SortedFunc(maps.Keys(f.decls), func(a, b *types.Func) int { return cmp.Compare(a.Pos(), b.Pos()) }) {
		if !fn.Exported() {
			continue
		}
		sum := f.summarize(fn)
		execution := f.execution
		var fact *executionFact
		if execution != nil {
			if id := execution.objects[fn.Origin()]; id != "" {
				fact = execution.fact(id)
			}
		}
		if len(sum.returns) > 0 || len(sum.entries) > 0 || fact != nil {
			f.pass.ExportObjectFact(fn, &funcFact{Returns: sum.returns, Entries: sum.entries, Execution: fact})
		}
	}
}

func (f *finder) executionDefinitions() []executionFunction {
	var definitions []executionFunction
	if f.execution == nil {
		return nil
	}
	for _, id := range slices.Sorted(maps.Keys(f.execution.functions)) {
		if !f.importedExecution[id] {
			definitions = append(definitions, *f.execution.functions[id])
		}
	}
	return definitions
}

func (f *finder) executionContributions() []executionContribution {
	if f.execution == nil {
		return nil
	}
	var contributions []executionContribution
	for _, source := range slices.SortedFunc(maps.Keys(f.execution.contributions), executionInterfaceSourceCompare) {
		locations := slices.Clone(f.execution.contributions[source])
		slices.SortFunc(locations, func(a, b register.Location) int { return strings.Compare(executionKey(a), executionKey(b)) })
		contributions = append(contributions, executionContribution{Source: source, Locations: locations})
	}
	return contributions
}

func (f *finder) importExecution(e *ssaExecution, entry string) bool {
	if f.executionImports[entry] == nil {
		return false
	}
	var visit func(string)
	visit = func(id string) {
		if _, held := e.functions[id]; held {
			return
		}
		function := f.executionImports[id]
		if function == nil {
			return
		}
		copy := *function
		copy.Definitions = slices.Clone(function.Definitions)
		copy.Blocks = slices.Clone(function.Blocks)
		for i := range copy.Blocks {
			copy.Blocks[i].Instructions = slices.Clone(function.Blocks[i].Instructions)
			copy.Blocks[i].Predecessors = slices.Clone(function.Blocks[i].Predecessors)
			copy.Blocks[i].Successors = slices.Clone(function.Blocks[i].Successors)
		}
		e.functions[id] = &copy
		f.importedExecution[id] = true
		for _, definition := range function.Definitions {
			if definition.Op == "function" {
				visit(definition.Text)
			}
		}
		for _, block := range function.Blocks {
			for _, instruction := range block.Instructions {
				if instruction.Op == "closure" {
					visit(instruction.Text)
				}
			}
		}
	}
	visit(entry)
	return true
}

func (f *finder) hidden(files []*ast.File, closure map[string]Package) []Hidden {
	var out []Hidden
	candidates := namedTypes(f.pass.Pkg)
	scope := f.pass.Pkg.Scope()
	for _, name := range scope.Names() {
		typeName, ok := scope.Lookup(name).(*types.TypeName)
		if !ok || typeName.IsAlias() {
			continue
		}
		iface, ok := typeName.Type().Underlying().(*types.Interface)
		if !ok || !f.declaredIn(files, typeName.Pos()) {
			continue
		}
		for method := range iface.Methods() {
			call := method.FullName()
			if _, listed := f.helpers[call]; listed {
				continue
			}
			if through, helper, ok := f.implementedByHelper(typeName.Type(), iface, method, candidates); ok {
				at, _ := report.SiteOf(f.pass, method.Pos())
				out = append(out, Hidden{Call: call, Through: through, Helper: helper, At: at})
			}
		}
	}
	return f.hiddenUses(files, closure, out)
}

func (f *finder) declaredIn(files []*ast.File, pos token.Pos) bool {
	return slices.ContainsFunc(files, func(file *ast.File) bool { return file.FileStart <= pos && pos <= file.FileEnd })
}

// implementedByHelper is the first type of candidates that implements iface, other than named,
// whose method method is a method of register.Methods or a helper, by the full name of that
// method, with the register's helper entry that would name method where the rule can write it.
func (f *finder) implementedByHelper(named types.Type, iface *types.Interface, method *types.Func, candidates []types.Type) (string, *register.Helper, bool) {
	for _, candidate := range candidates {
		if types.Identical(candidate, named) {
			continue
		}
		for _, t := range []types.Type{candidate, types.NewPointer(candidate)} {
			if _, isInterface := candidate.Underlying().(*types.Interface); isInterface && t != candidate {
				continue
			}
			if !types.Implements(t, iface) {
				continue
			}
			if through, helper, ok := f.helperThrough(method, t); ok {
				return through, helper, true
			}
		}
	}
	return "", nil, false
}

func (f *finder) helperThrough(method *types.Func, implementationType types.Type) (string, *register.Helper, bool) {
	object, _, _ := types.LookupFieldOrMethod(implementationType, true, method.Pkg(), method.Name())
	implementation, ok := object.(*types.Func)
	if !ok {
		return "", nil, false
	}
	implementation = implementation.Origin()
	name := implementation.FullName()
	if m, ok := f.methods[name]; ok {
		return name, helperOfMethod(method.FullName(), m), true
	}
	if entries := f.entriesOf(implementation); storeHelper(entries) {
		return name, helperOfEntries(method.FullName(), entries), true
	}
	return "", nil, false
}

// namedTypes is each named type of pkg's scope and of the scopes of the packages it imports.
func namedTypes(pkg *types.Package) []types.Type {
	var out []types.Type
	for _, p := range append([]*types.Package{pkg}, pkg.Imports()...) {
		scope := p.Scope()
		for _, name := range scope.Names() {
			if typeName, ok := scope.Lookup(name).(*types.TypeName); ok && !typeName.IsAlias() {
				if named, ok := typeName.Type().(*types.Named); ok && named.TypeParams().Len() > 0 {
					continue
				}
				out = append(out, typeName.Type())
			}
		}
	}
	return out
}

func helperOfMethod(call string, m register.Method) *register.Helper {
	if m.Arg < 0 {
		return nil
	}
	return &register.Helper{Call: call, Param: m.Arg, Names: m.Form, Verbs: m.Verbs}
}

// helperOfEntries is the register's helper entry that names call, whose implementation's requests
// are entries, where one store entry is a parameter as a name or a configuration's field.
func helperOfEntries(call string, entries []Entry) *register.Helper {
	for _, entry := range entries {
		if entry.Subject {
			continue
		}
		t := entry.Template
		prefix := ""
		if len(t) == 2 && t[0].Kind == literal {
			prefix, t = t[0].Text, t[1:]
		}
		if len(t) != 1 || t[0].Kind != param {
			continue
		}
		var names register.Form
		switch {
		case prefix == "" && t[0].Path == "":
			names = register.FormStream
		case prefix == "KV_" && t[0].Path == "":
			names = register.FormBucket
		case prefix == "OBJ_" && t[0].Path == "":
			names = register.FormObject
		case prefix == "" && t[0].Path == "Name":
			names = register.FormStreamConfig
		case prefix == "KV_" && t[0].Path == "Bucket":
			names = register.FormBucketConfig
		case prefix == "OBJ_" && t[0].Path == "Bucket":
			names = register.FormObjectConfig
		default:
			continue
		}
		return &register.Helper{Call: call, Param: t[0].Param, Names: names, Verbs: entry.Verbs}
	}
	return nil
}

// judge holds the closure of a root's pass to list.
func judge(pass *analysis.Pass, list register.List, closure *census) {
	listed := map[string][]register.Site{}
	for _, site := range list.Sites {
		listed[site.Package] = append(listed[site.Package], site)
	}
	helpers := map[string]bool{}
	for _, helper := range list.Helpers {
		helpers[helper.Call] = true
	}
	for _, pkg := range closure.Packages {
		entries := listed[pkg.Path]
		matches, matched, assignments := register.Match(obligations(pkg.Sites), entries)
		for i, site := range pkg.Sites {
			if !site.Folded {
				continue
			}
			if len(matches[i]) == 0 {
				reportSite(pass, site.At, "%s %s calls %s on %s %s, which %s does not list: add %s",
					pkg.Path, site.Function, site.Call, site.Store, verbList(site.Verbs), sitesFile, entryOf(pkg.Path, site, site.Store))
				continue
			}
			checkVerbs(pass, pkg.Path, site, entries[matches[i][0]])
		}
		for i, site := range pkg.Sites {
			if site.Folded {
				continue
			}
			for _, index := range matches[i] {
				checkVerbs(pass, pkg.Path, site, entries[index])
			}
			if len(matches[i]) == 0 {
				var details strings.Builder
				for _, store := range slices.Sorted(maps.Keys(assignments[i])) {
					if assignments[i][store] == site.Ordinal {
						continue
					}
					suggestion := site
					suggestion.Ordinal = assignments[i][store]
					fmt.Fprintf(&details, "; if the unknown store is %s, its independent obligation uses %s",
						store, entryOf(pkg.Path, suggestion, store))
				}
				reportSite(pass, site.At, "%s %s calls %s on a store that folds to no constant %s: list it once for each store it can take, as %s, in %s, or take the store as a parameter of a helper%s",
					pkg.Path, site.Function, site.Call, verbList(site.Verbs), entryOf(pkg.Path, site, "<store>"), sitesFile, details.String())
			}
		}
		for index, entry := range entries {
			if !matched[index] && !slices.Contains(pkg.Unseen, entry.Function) {
				report.Absence(pass, token.NoPos, "%s lists %s, and no call of %s matches it any more: take it off the list, or give it the call's new key",
					sitesFile, entry.SiteKey, pkg.Path)
			}
		}
		for _, hidden := range pkg.Hidden {
			if helpers[hidden.Call] {
				continue
			}
			helpers[hidden.Call] = true
			if hidden.Helper == nil {
				reportSite(pass, hidden.At, "%s reaches %s, which sends a $JS.API.STREAM. request, and the rule follows no call through it: name the method's parameter that gives its store among the helpers of %s",
					hidden.Call, hidden.Through, sitesFile)
				continue
			}
			reportSite(pass, hidden.At, "%s reaches %s, which takes its store from its parameter %d, and the rule follows no call through it: list %s among the helpers of %s",
				hidden.Call, hidden.Through, hidden.Helper.Param, compact(hidden.Helper), sitesFile)
		}
		for _, call := range pkg.Unclassified {
			reportSite(pass, call.At, "%s %s calls %s with a stream-API subject whose verb the rule cannot classify: %s: use a supported literal verb or pass the verb as a helper parameter",
				pkg.Path, call.Function, call.Call, call.Subject)
		}
	}
}

// storeHelper is whether entries hold a request whose store a parameter names: a helper whose
// calls through an interface or a value pass a name the rule cannot read as a subject.
func storeHelper(entries []Entry) bool {
	return slices.ContainsFunc(entries, func(entry Entry) bool { return !entry.Subject })
}

func checkVerbs(pass *analysis.Pass, pkg string, site Site, entry register.Site) {
	if slices.Equal(site.Verbs, sortedVerbs(entry.Verbs)) {
		return
	}
	reportSite(pass, site.At, "%s %s calls %s on %s, which sends %s, and %s lists %s for %s: write the call's verbs",
		pkg, site.Function, site.Call, entry.Store, verbList(site.Verbs), sitesFile, verbList(entry.Verbs), entry.SiteKey)
}

func sortedVerbs(verbs []register.Verb) []register.Verb {
	out := slices.Clone(verbs)
	slices.Sort(out)
	return out
}

func verbList(verbs []register.Verb) string {
	words := make([]string, len(verbs))
	for index, verb := range verbs {
		words[index] = string(verb)
	}
	return "[" + strings.Join(words, " ") + "]"
}

// entryOf is the register's entry of site, on store, with no reach yet.
func entryOf(pkg string, site Site, store string) string {
	return compact(register.Site{
		SiteKey: register.SiteKey{Package: pkg, Function: site.Function, Call: site.Call, Store: store, Ordinal: site.Ordinal},
		Verbs:   site.Verbs,
		Reached: []register.Reach{},
	})
}

func compact(value any) string {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return fmt.Sprint(value)
	}
	return strings.TrimSpace(out.String())
}

// reportSite reports at site: at its own position where the site is in a file of the pass's
// package, which analysistest matches to the file's // want rows, at the site's file and line
// through report.At elsewhere, and at the package clause where neither can place it.
func reportSite(pass *analysis.Pass, site report.Site, format string, args ...any) {
	for _, file := range pass.Files {
		own, ok := report.SiteOf(pass, file.Package)
		if !ok || own.Path != site.Path {
			continue
		}
		lines := pass.Fset.File(file.Pos())
		if site.Line >= 1 && site.Line <= lines.LineCount() {
			report.Reportf(pass, lines.LineStart(site.Line)+token.Pos(max(site.Column-1, 0)), format, args...)
			return
		}
	}
	if err := report.At(pass, site, format, args...); err != nil {
		report.Absence(pass, token.NoPos, format, args...)
	}
}
