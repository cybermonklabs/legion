package eventtypes

import (
	"cmp"
	"go/ast"
	"go/types"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// writes finds the types each package of the module gives the events it writes and carries them,
// with those of the packages its non-test files reach, to the packages that import it. It holds no
// rule and reports nothing, and stays out of lint.Analyzers: the multichecker runs it because
// Analyzer requires it, and its facts are no rows a test of Analyzer must match.
var writes = &analysis.Analyzer{
	Name:       "eventwrites",
	Doc:        "finds the types each package of the module gives the events it writes (model.Event's Type) and the values it cannot follow to their strings, for the eventtypes rule; it holds no rule and reports nothing",
	Run:        summarise,
	FactTypes:  []analysis.Fact{new(census), new(sinkParams), new(sinkVar)},
	ResultType: reflect.TypeFor[*census](),
}

// census is the package fact of each package of the module that is no main package: what it and
// each package its non-test files reach found, one Package each, sorted by path. It holds no map,
// so it encodes to the same bytes on every run. It is also the result of a pass, with the pass's
// own package in it.
type census struct {
	Packages []Package
}

func (*census) AFact() {}

// Package is what one package found in its non-test files.
type Package struct {
	Path string
	// Writes is each type the package gives an event, sorted.
	Writes []Write
	// Faults is each value an event's type is set from that the package's pass cannot follow,
	// sorted.
	Faults []Fault
	// Listed marks package internal/contracts where it declares DispatchEventTypes: List is each
	// type the list holds, in its order, ListAt the list's value, and Unread the first element the
	// rule cannot read as a string constant, or the value where it is no composite literal.
	Listed bool
	List   []string
	ListAt report.Site
	Unread string
	// Unstored is each exported field or package-level variable of the package the rule followed
	// and found no value the package stores in: a fault unless a package the server reaches stores
	// one (Stores), since only another package can.
	Unstored []Unstored
	// Stores is the Key of each sink of another package the package stores a value in, sorted.
	Stores []string
}

// Unstored is an exported field or variable no value the package stores in reaches, by its Key
// (sinkVar's), and the fault the rule reports where no package the server reaches stores in it.
type Unstored struct {
	Key   string
	Fault Fault
}

// Write is one type a package gives an event: Into is where the value becomes the event's type, or
// is handed to another package's sink, and From is where the string is written.
type Write struct {
	Type string
	Into report.Site
	From report.Site
}

// Fault is one value an event's type is set from that the rule cannot follow: At is the value,
// What says what it is, and Into is where the value it was followed from becomes an event's type,
// or is handed to another package's sink.
type Fault struct {
	At   report.Site
	What string
	Into report.Site
}

// sinkParams is the object fact of an exported function whose parameters the rule followed: a
// package that calls it follows the argument it passes each of them.
type sinkParams struct {
	Params []SinkParam
}

func (*sinkParams) AFact() {}

// SinkParam is one parameter of a sinkParams function, by its index, and where the value it was
// followed from becomes an event's type.
type SinkParam struct {
	Index int
	Into  report.Site
}

// sinkVar is the object fact of an exported field or package-level variable the rule followed: a
// package that stores a value in it follows that value. Into is where the value it was followed
// from becomes an event's type.
type sinkVar struct {
	Into report.Site
	// Key names the field or variable across packages: its declaration's site.
	Key string
}

func (*sinkVar) AFact() {}

func summarise(pass *analysis.Pass) (any, error) {
	result := &census{}
	if !report.InModule(pass.Pkg.Path()) {
		return result, nil
	}
	files := sourceFiles(pass)
	closure := carried(pass, files)
	if own := find(pass, files); own != nil {
		closure[own.Path] = *own
	}
	for _, path := range slices.Sorted(maps.Keys(closure)) {
		result.Packages = append(result.Packages, closure[path])
	}
	// No package imports a main package, a test's generated one among them, so its census serves
	// no pass and it exports none.
	if pass.Pkg.Name() != "main" && len(result.Packages) > 0 {
		pass.ExportPackageFact(&census{Packages: result.Packages})
	}
	return result, nil
}

// sourceFiles is each non-test file of the pass in the module's directory: a _test.go file adds
// nothing, since the rule judges the server's writes, and a file outside the module (a cgo
// output) holds none of them.
func sourceFiles(pass *analysis.Pass) []*ast.File {
	var files []*ast.File
	for _, file := range pass.Files {
		if strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			continue
		}
		if _, ok := report.SiteOf(pass, file.Package); ok {
			files = append(files, file)
		}
	}
	return files
}

// carried is what the facts of the packages files import carry, by path. A package fact reaches
// only the direct importers of its package, so each package carries its whole closure forward; and
// a pass whose files hold a test file (a package's test variant, cmd/dispatch's among them)
// imports packages its non-test files do not, so only an import a non-test file names counts.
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
		if !pass.ImportPackageFact(imported, &fact) { // control (k): every import counts, a test file's too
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

// find is what the pass's own package found in files, or nil where it found nothing; it exports
// the sink facts of the package's exported functions, fields and variables the rule followed.
func find(pass *analysis.Pass, files []*ast.File) *Package {
	tr := newTracer(pass, files)
	tr.followRoots()
	tr.exportSinks()
	pkg := &Package{Path: pass.Pkg.Path(), Writes: tr.found, Faults: tr.faults, Unstored: tr.unstoredSinks(), Stores: tr.stores}
	if pass.Pkg.Path() == contractsPackage {
		readList(pass, files, pkg)
	}
	if len(pkg.Writes) == 0 && len(pkg.Faults) == 0 && len(pkg.Unstored) == 0 && len(pkg.Stores) == 0 && !pkg.Listed {
		return nil
	}
	slices.SortFunc(pkg.Writes, func(a, b Write) int {
		return cmp.Or(compareSites(a.Into, b.Into), cmp.Compare(a.Type, b.Type), compareSites(a.From, b.From))
	})
	pkg.Writes = slices.Compact(pkg.Writes)
	slices.SortFunc(pkg.Faults, compareFaults)
	pkg.Faults = slices.Compact(pkg.Faults)
	slices.SortFunc(pkg.Unstored, func(a, b Unstored) int { return cmp.Or(cmp.Compare(a.Key, b.Key), compareFaults(a.Fault, b.Fault)) })
	pkg.Unstored = slices.CompactFunc(pkg.Unstored, func(a, b Unstored) bool { return a.Key == b.Key })
	slices.Sort(pkg.Stores)
	pkg.Stores = slices.Compact(pkg.Stores)
	return pkg
}

// compareFaults orders two faults by their place, what they say, and where they become a type.
func compareFaults(a, b Fault) int {
	return cmp.Or(compareSites(a.At, b.At), cmp.Compare(a.What, b.What), compareSites(a.Into, b.Into))
}

// compareSites orders two sites by file, line and column.
func compareSites(a, b report.Site) int {
	return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Line, b.Line), cmp.Compare(a.Column, b.Column))
}

// readList reads DispatchEventTypes, the list of package internal/contracts, into pkg: each of its
// elements a string constant, in their order.
func readList(pass *analysis.Pass, files []*ast.File, pkg *Package) {
	value := astread.Value(files, "DispatchEventTypes")
	if value == nil {
		return
	}
	pkg.Listed = true
	pkg.ListAt, _ = report.SiteOf(pass, value.Pos())
	literal, ok := value.(*ast.CompositeLit)
	if !ok {
		pkg.Unread = types.ExprString(value)
		return
	}
	for _, element := range literal.Elts {
		text, ok := astread.StringValue(pass, element)
		if !ok {
			pkg.Unread = types.ExprString(element)
			pkg.List = nil
			return
		}
		pkg.List = append(pkg.List, text)
	}
}
