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

var writes = &analysis.Analyzer{
	Name:       "eventwrites",
	Doc:        "finds the types each package of the module gives the events it writes (model.Event's Type) and the values it cannot follow to their strings, for the eventtypes rule; it holds no rule and reports nothing",
	Run:        summarise,
	FactTypes:  []analysis.Fact{new(census), new(sinkParams), new(sinkVar)},
	ResultType: reflect.TypeFor[*census](),
}

type census struct {
	Packages []Package
}

func (*census) AFact() {}

// Package is what one package found in its non-test files.
type Package struct {
	Path     string
	Writes   []Write
	Faults   []Fault
	Listed   bool
	List     []string
	ListAt   report.Site
	Unread   string
	Unstored []Unstored
	Stores   []string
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

type sinkVar struct {
	Into report.Site
	Key  string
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
	if pass.Pkg.Name() != "main" && len(result.Packages) > 0 {
		pass.ExportPackageFact(&census{Packages: result.Packages})
	}
	return result, nil
}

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

func compareFaults(a, b Fault) int {
	return cmp.Or(compareSites(a.At, b.At), cmp.Compare(a.What, b.What), compareSites(a.Into, b.Into))
}

func compareSites(a, b report.Site) int {
	return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Line, b.Line), cmp.Compare(a.Column, b.Column))
}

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
