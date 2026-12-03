// Package storewriters holds the register of the writers of the graph store's tables,
// graph_nodes and graph_tuples: every function of a non-test file of the module that names one of
// graphstore's writers (graphstoretest.WriteFunctions), called or passed on as a value, is a site
// lockstep.StoreWriteCallSites lists (internal/dispatch/store/storetest/lockstep/sites.go), each
// listed site still names one, each names beside it a test of a package that declares it, and no
// file outside internal/dispatch/graphstore writes those tables with a statement of its own.
//
// A writer of the store takes the lock order written on api/inbox_read.go's
// markInboxReadThreads, and a test of its own package proves it: the test the register names beside
// the site runs the site's real code and holds each step in another transaction to read where the
// write waits. A site the register does not list has had nobody prove its steps; a listed site that
// names no writer any more keeps the register from naming the writers there are; a site whose
// driver names no test is one c-lock-order's run drives no test of. graphstore is the one place
// that writes those tables, so a statement elsewhere that writes them moves behind its writers.
//
// The rule reads the source as it is written. A writer is named through the name a file imports
// graphstore under (a selector whose left side is that name), or bare in a file of graphstore's own
// directory or a file that dot-imports it; the name after a dot is a field or a method of something
// else, never the store's function, and a comment that names a writer is no call. A site is a
// file, from internal/dispatch where it lives under it and from the module otherwise, a '#', and
// the function's own name, or "package-level declaration" for anything outside a function. A
// statement is read as package sqltext folds it, in any case, over any whitespace, and under the
// schema's name as well as bare.
//
// A driver is "<package dir>#<TestName>": the package's directory, named as a site's file is, and
// a test that a _test.go file of it, built with no build tag, declares (a function, not a method,
// whose one parameter is a *testing.T and which answers nothing). It is judged in the pass that
// holds the package's internal test files, which reads those files and each test file the run's
// tags leave out, whichever a build with no tag selects; an external test package's file is read
// only where the package has no internal test file. A malformed driver is reported at its entry in
// lockstep's pass, a stale entry by the pass of the site's package at the function's declaration,
// and a driver whose test is missing at the package clause of the first test file of its package.
// An entry whose file or package directory is gone is reported by this package's
// TestEveryEntryNamesAFileOfTheModule.
package storewriters

import (
	"bytes"
	"go/ast"
	"go/build"
	"go/constant"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// Analyzer reports each site that names a writer of the graph store and the register does not
// list, each listed site that names none, each driver that names no test its package declares, and
// each statement outside graphstore that writes the store's tables.
var Analyzer = &analysis.Analyzer{
	Name:     "storewriters",
	Doc:      "reports a function that names a writer of graphstore and lockstep.StoreWriteCallSites does not list, a listed site that names none, a driver of the register that names no test of its package, and a statement outside internal/dispatch/graphstore that writes graph_nodes or graph_tuples",
	Run:      run,
	Requires: []*analysis.Analyzer{sqltext.Analyzer},
}

const (
	// module is the prefix of every import path of this module.
	module = "github.com/sjawhar/envoy/"
	// graphstoreImportPath is the path a file outside the store's package names it by, and
	// graphstoreDirectory its directory within the module, where its writers are named bare.
	graphstoreImportPath = module + "internal/dispatch/graphstore"
	graphstoreDirectory  = "internal/dispatch/graphstore"
	// dispatchPrefix is the prefix a site's file and a driver's directory drop.
	dispatchPrefix = "internal/dispatch/"
	// lockstepPackage holds the register, and census is its variable.
	lockstepPackage = module + "internal/dispatch/store/storetest/lockstep"
	census          = "storeWriteCallSites"
	// packageLevel names a site outside any function.
	packageLevel = "package-level declaration"
)

// CallSites is the register of the store's writers, each site with its driver, read once.
var CallSites = lockstep.StoreWriteCallSites()

// writeFunctions are the writers of the store a site names.
var writeFunctions = graphstoretest.WriteFunctions()

// rawStoreWrite matches a statement that writes graph_nodes or graph_tuples itself: an insert, an
// update or a delete, over any whitespace, and under the schema's name as well as bare. Its words
// are apart by \s+, so this source folds to no such statement.
var rawStoreWrite = regexp.MustCompile(`(?is)\b(?:insert\s+into|update|delete\s+from)\s+(?:public\s*\.\s*)?graph_(?:nodes|tuples)\b`)

// lockStepDriver is a driver as the register names one: a package's directory, a '#', and the name
// of a test.
var lockStepDriver = regexp.MustCompile(`^([a-z0-9][a-z0-9_./-]*)#(Test\w*)$`)

// named is one name of a writer a site holds: where, and how a message shows it.
type named struct {
	at   token.Pos
	text string
}

func run(pass *analysis.Pass) (any, error) {
	within, ok := strings.CutPrefix(pass.Pkg.Path(), module)
	if !ok {
		return nil, nil
	}
	if pass.Pkg.Path() == lockstepPackage {
		judgeDrivers(pass)
	}
	folded := pass.ResultOf[sqltext.Analyzer].(*sqltext.Result)
	found := map[string][]named{}
	var order []string
	files := map[string]*ast.File{}
	for _, file := range folded.Files {
		if file.Test {
			continue
		}
		site, ok := report.SiteOf(pass, file.Syntax.Package)
		if !ok {
			continue
		}
		files[strings.TrimPrefix(site.Path, dispatchPrefix)] = file.Syntax
		for _, write := range writerSites(pass, site.Path, file.Syntax) {
			if _, seen := found[write.site]; !seen {
				order = append(order, write.site)
			}
			found[write.site] = append(found[write.site], write.named)
		}
		if strings.HasPrefix(site.Path, graphstoreDirectory+"/") {
			continue
		}
		// The file's statements come in the order of its declarations, each inside the one that
		// holds it, so a declaration's statements are the run that starts where the previous
		// declaration's ended and ends before its own end.
		statements, next := file.Statements(), 0
		for _, declaration := range file.Syntax.Decls {
			first := next
			for next < len(statements) && statements[next].Expr.Pos() < declaration.End() {
				next++
			}
			key := siteKey(site.Path, declarationName(declaration))
			var writes []string
			at := token.NoPos
			for _, statement := range statements[first:next] {
				for _, match := range rawStoreWrite.FindAllString(statement.Text, -1) {
					if at == token.NoPos {
						at = statement.Expr.Pos()
					}
					writes = append(writes, strings.ToLower(strings.Join(strings.Fields(match), " "))+" at "+site.Path+":"+strconv.Itoa(pass.Fset.PositionFor(statement.Expr.Pos(), false).Line))
				}
			}
			if at != token.NoPos {
				report.Reportf(pass, at, "%s writes the store with a statement of its own (%s): graphstore is the one place that writes graph_nodes and graph_tuples, so the statement moves behind one of its writers (graphstoretest.WriteFunctions) and the site calls that writer",
					key, strings.Join(writes, ", "))
			}
		}
	}
	for _, site := range order {
		if _, listed := CallSites[site]; listed {
			continue
		}
		var calls []string
		for _, call := range found[site] {
			calls = append(calls, call.text)
		}
		report.Reportf(pass, found[site][0].at, "%s writes the store (%s) and lockstep.StoreWriteCallSites does not list it: a new writer of graph_nodes and graph_tuples takes the lock order written on api/inbox_read.go's markInboxReadThreads, so a test of its own package drives its steps and then the site is listed in internal/dispatch/store/storetest/lockstep/sites.go beside that test",
			site, strings.Join(calls, ", "))
	}
	if len(files) > 0 {
		directory := strings.TrimPrefix(within, dispatchPrefix)
		for _, site := range slices.Sorted(maps.Keys(CallSites)) {
			file, function, _ := strings.Cut(site, "#")
			if path.Dir(file) != directory {
				continue
			}
			if _, ok := found[site]; ok {
				continue
			}
			report.Absence(pass, declarationOf(files[file], function), "lockstep.StoreWriteCallSites lists %s, and no file of the module holds a call of a store writer there any more: take it off the list, since the proofs of the writers rest on it naming the ones there are", site)
		}
	}
	judgeDriverTests(pass, within)
	return nil, nil
}

// writerName is one name of a writer of the store in a site.
type writerName struct {
	site  string
	named named
}

// writerSites is every name of a writer of the store in file, at relative within the module, each
// with its site. In the store's own package the writers are named bare; anywhere else through the
// name the file imports graphstore under, or bare where the file dot-imports it.
func writerSites(pass *analysis.Pass, relative string, file *ast.File) []writerName {
	bare := path.Dir(relative) == graphstoreDirectory && file.Name.Name == "graphstore"
	qualifier := ""
	for _, spec := range file.Imports {
		imported, err := strconv.Unquote(spec.Path.Value)
		if err != nil || imported != graphstoreImportPath {
			continue
		}
		switch {
		case spec.Name == nil:
			qualifier = "graphstore"
		case spec.Name.Name == ".":
			bare = true
		case spec.Name.Name != "_":
			qualifier = spec.Name.Name
		}
	}
	if !bare && qualifier == "" {
		return nil
	}
	var names []writerName
	for _, declaration := range file.Decls {
		site := siteKey(relative, declarationName(declaration))
		var body ast.Node = declaration
		if function, ok := declaration.(*ast.FuncDecl); ok {
			if function.Body == nil {
				continue
			}
			body = function.Body
		}
		record := func(name *ast.Ident) {
			names = append(names, writerName{site: site, named: named{at: name.Pos(),
				text: "graphstore." + name.Name + " at " + relative + ":" + strconv.Itoa(pass.Fset.PositionFor(name.Pos(), false).Line)}})
		}
		var visit func(node ast.Node) bool
		visit = func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.SelectorExpr:
				if x, ok := node.X.(*ast.Ident); ok && qualifier != "" && x.Name == qualifier && slices.Contains(writeFunctions, node.Sel.Name) {
					record(node.Sel)
					return false
				}
				// The name after a dot is a field or a method of something else, never the
				// store's own function, so only the expression before it is read on.
				ast.Inspect(node.X, visit)
				return false
			case *ast.Ident:
				if bare && slices.Contains(writeFunctions, node.Name) {
					record(node)
				}
			}
			return true
		}
		ast.Inspect(body, visit)
	}
	return names
}

// declarationName is the name a site gives declaration: a function's or a method's own name, or
// packageLevel.
func declarationName(declaration ast.Decl) string {
	if function, ok := declaration.(*ast.FuncDecl); ok {
		return function.Name.Name
	}
	return packageLevel
}

// siteKey names a site as the register names one: the file, from internal/dispatch where it lives
// under it and from the module otherwise, and the function.
func siteKey(relative, function string) string {
	return strings.TrimPrefix(relative, dispatchPrefix) + "#" + function
}

// declarationOf is where a stale entry is reported: the declaration of the function named
// function in file, else file's package clause, else nowhere (token.NoPos), for a file gone from
// its package.
func declarationOf(file *ast.File, function string) token.Pos {
	if file == nil {
		return token.NoPos
	}
	for _, declared := range file.Decls {
		if fn, ok := declared.(*ast.FuncDecl); ok && fn.Name.Name == function {
			return fn.Pos()
		}
	}
	return file.Package
}

// judgeDrivers reports, in lockstep's pass, each entry of the register whose driver is no
// "<package dir>#<TestName>", at the driver.
func judgeDrivers(pass *analysis.Pass) {
	for _, file := range pass.Files {
		if strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			continue
		}
		for _, declaration := range file.Decls {
			general, ok := declaration.(*ast.GenDecl)
			if !ok || general.Tok != token.VAR {
				continue
			}
			for _, spec := range general.Specs {
				value, ok := spec.(*ast.ValueSpec)
				if !ok || len(value.Names) != len(value.Values) {
					continue
				}
				for index, name := range value.Names {
					if name.Name == census {
						judgeEntries(pass, value.Values[index])
					}
				}
			}
		}
	}
}

// judgeEntries reports each entry of the register's literal whose driver is malformed, and a
// literal or an entry the rule cannot read.
func judgeEntries(pass *analysis.Pass, rows ast.Expr) {
	literal, ok := rows.(*ast.CompositeLit)
	if !ok {
		report.Reportf(pass, rows.Pos(), "%s is no composite literal, so the rule cannot read the drivers it names", census)
		return
	}
	for _, element := range literal.Elts {
		pair, ok := element.(*ast.KeyValueExpr)
		var site, driver constant.Value
		if ok {
			site, driver = pass.TypesInfo.Types[pair.Key].Value, pass.TypesInfo.Types[pair.Value].Value
		}
		if !ok || site == nil || driver == nil || site.Kind() != constant.String || driver.Kind() != constant.String {
			report.Reportf(pass, element.Pos(), "an entry of %s the rule cannot read as a site and its driver, each a string constant", census)
			continue
		}
		if !lockStepDriver.MatchString(constant.StringVal(driver)) {
			report.Reportf(pass, pair.Value.Pos(), "%s names %q beside %s, which is no test that drives its lock steps: name one as \"<package dir>#<TestName>\", the package's directory named as a site's file is (from internal/dispatch where it lives under it), and a test of that package that runs %s and holds each of its steps in another transaction to read where it waits",
				census, constant.StringVal(driver), constant.StringVal(site), constant.StringVal(site))
		}
	}
}

// judgeDriverTests reports each entry whose driver names this package's directory and a test no
// _test.go file of it declares that a build with no tag selects. It judges in the pass that holds
// the package's internal test files, and in an external test package's pass where the package
// under test holds none.
func judgeDriverTests(pass *analysis.Pass, within string) {
	var tests []*ast.File
	for _, file := range pass.Files {
		if strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			tests = append(tests, file)
		}
	}
	if len(tests) == 0 {
		return
	}
	if under, external := strings.CutSuffix(within, "_test"); external {
		if internalTests(pass, module+under) {
			return
		}
		within = under
	} else if !slices.ContainsFunc(tests, func(file *ast.File) bool { return !strings.HasSuffix(file.Name.Name, "_test") }) {
		return
	}
	var drivers []string
	for _, site := range slices.Sorted(maps.Keys(CallSites)) {
		match := lockStepDriver.FindStringSubmatch(CallSites[site])
		if match != nil && (within == dispatchPrefix+match[1] || within == match[1]) {
			drivers = append(drivers, site)
		}
	}
	if len(drivers) == 0 {
		return
	}
	first := tests[0]
	for _, file := range tests[1:] {
		if pass.Fset.File(file.Pos()).Name() < pass.Fset.File(first.Pos()).Name() {
			first = file
		}
	}
	declared := map[string]bool{}
	read := func(name string, file *ast.File) {
		built, err := builtWithNoTag(pass, name)
		if err != nil {
			report.Reportf(pass, first.Package, "the rule cannot read the build constraints of %s: %v", filepath.Base(name), err)
			return
		}
		if !built {
			return
		}
		for _, declaration := range file.Decls {
			if function, ok := declaration.(*ast.FuncDecl); ok && isTestFunction(function) {
				declared[function.Name.Name] = true
			}
		}
	}
	for _, file := range tests {
		read(pass.Fset.File(file.Pos()).Name(), file)
	}
	for _, name := range pass.IgnoredFiles {
		if !strings.HasSuffix(name, "_test.go") {
			continue
		}
		content, err := pass.ReadFile(name)
		if err != nil {
			report.Reportf(pass, first.Package, "the rule cannot read %s, a test file the run's build leaves out: %v", filepath.Base(name), err)
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, content, parser.SkipObjectResolution)
		if err != nil {
			report.Reportf(pass, first.Package, "the rule cannot parse %s, a test file the run's build leaves out: %v", filepath.Base(name), err)
			continue
		}
		read(name, file)
	}
	for _, site := range drivers {
		driver := CallSites[site]
		directory, test, _ := strings.Cut(driver, "#")
		if !declared[test] {
			report.Reportf(pass, first.Package, "lockstep.StoreWriteCallSites names %s as the test that drives the lock steps of %s, and no _test.go file of %s that `go test` builds with no build tag declares func %s(*testing.T): c-lock-order's run drives no test of %s until one does",
				driver, site, directory, test, site)
		}
	}
}

// internalTests is whether the package path, as the pass imports it, holds an object a _test.go
// file declares: the package's internal test files are in the build, and its own test pass judges
// its drivers.
func internalTests(pass *analysis.Pass, path string) bool {
	for _, imported := range pass.Pkg.Imports() {
		if imported.Path() != path {
			continue
		}
		scope := imported.Scope()
		return slices.ContainsFunc(scope.Names(), func(name string) bool {
			object := scope.Lookup(name)
			return object.Pos().IsValid() && strings.HasSuffix(pass.Fset.Position(object.Pos()).Filename, "_test.go")
		})
	}
	return false
}

// builtWithNoTag is whether a build with no build tag, for the GOOS and GOARCH of the run, selects
// the file named name, as go test builds a package with no -tags.
func builtWithNoTag(pass *analysis.Pass, name string) (bool, error) {
	context := build.Default
	context.BuildTags = nil
	context.OpenFile = func(path string) (io.ReadCloser, error) {
		content, err := pass.ReadFile(path)
		if err != nil {
			return nil, err
		}
		return io.NopCloser(bytes.NewReader(content)), nil
	}
	return context.MatchFile(filepath.Dir(name), filepath.Base(name))
}

// isTestFunction is whether function is one `go test` runs as a test: a function, not a method,
// whose one parameter is a *testing.T and which answers nothing.
func isTestFunction(function *ast.FuncDecl) bool {
	if function.Recv != nil || function.Type.Results != nil {
		return false
	}
	parameters := function.Type.Params.List
	if len(parameters) != 1 || len(parameters[0].Names) > 1 {
		return false
	}
	pointer, ok := parameters[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	named, ok := pointer.X.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	qualifier, ok := named.X.(*ast.Ident)
	return ok && qualifier.Name == "testing" && named.Sel.Name == "T"
}
