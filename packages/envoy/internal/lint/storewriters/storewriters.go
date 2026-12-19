// Package storewriters holds the register of the writers of the graph store's tables,
// graph_nodes and graph_tuples: every function of a non-test file of the module that names one of
// graphstore's writers (graphstoretest.WriteFunctions), called or passed on as a value, is a site
// graphstoretest.StoreWriteCallSites lists (internal/dispatch/graphstore/graphstoretest/sites.go),
// each listed site still names one, each names beside it a test of a package that declares it, no
// non-test file outside the packages graphstore and graphseedtest writes those tables with a
// statement of its own, and each writer that takes a prior node row lock
// (graphstoretest.PlanBeforeWrite) calls what registers its graph transaction's plan before what
// locks or writes.
//
// A writer of the store takes the lock order written on api/inbox_read.go's
// markInboxReadThreads, and a test of its own package proves it: the test the register names beside
// the site runs the site's real code and holds each step in another transaction to read where the
// write waits. A site the register does not list has had nobody prove its steps; a listed site that
// names no writer any more keeps the register from naming the writers there are; a site whose
// driver names no test is one whose lock steps no test drives. graphstore is the one place
// that writes those tables, so a statement elsewhere that writes them moves behind its writers.
// graphseedtest, which no deployment builds, seeds for other packages' tests the rows those
// writers refuse, so its statements write them too; a package below graphstore's directory other
// than graphseedtest is held to the rule like any other.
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
// a test that a _test.go file of it, built with no build tag, declares as a function, not a
// method. It is judged in the pass that holds the package's internal test files, which reads those
// files and each test file the run's tags leave out, whichever a build with no tag selects; an
// external test package's file is read only where the package has no internal test file. A
// malformed driver is reported at its entry in graphstoretest's pass; a stale entry by the pass of
// the site's package, at the function's declaration, at its file's package clause where the
// function is gone, and at the package clause of the package's first file where the file is gone;
// and a driver whose test is missing at the package clause of the first test file of its package.
// This package's TestEveryEntryNamesAFileOfTheModule reports an entry whose file or package
// directory is gone too, so an entry of a package that is gone is reported.
//
// The rule reads a driver's test in the test files the build leaves out (pass.IgnoredFiles) too,
// and a vet result's cache key holds only the files the build compiles, so a warm GOCACHE hides a
// change to such a file: go vet reuses the package's result, and the rule does not read the changed
// file. A local run therefore uses an empty GOCACHE, as the Bazel test
// //packages/envoy:code_rules_vet does, with a GOCACHE of its own under its TEST_TMPDIR:
//
//	dir=$(mktemp -d) && go build -o "$dir/code-rules" ./cmd/code-rules && GOCACHE=$dir/cache go vet -vettool="$dir/code-rules" ./...; rc=$?; rm -rf -- "$dir"; [ "$rc" -eq 0 ]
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
	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// Analyzer reports each site of a non-test file that names a writer of the graph store and the
// register does not list, each listed site that names none, each driver that names no test its
// package declares, each statement of a non-test file outside graphstore and graphseedtest that
// writes the store's tables, and each prior-lock writer that does not register its plan before
// it writes.
var Analyzer = &analysis.Analyzer{
	Name:     "storewriters",
	Doc:      "reports a function of a non-test file that names a writer of graphstore and graphstoretest.StoreWriteCallSites does not list, a listed site that names none, a driver of the register that names no test of its package, a statement of a non-test file outside internal/dispatch/graphstore and internal/dispatch/graphstore/graphseedtest that writes graph_nodes or graph_tuples, and a site of graphstoretest.PlanBeforeWrite that does not call its plan's call before its write's",
	Run:      run,
	Requires: []*analysis.Analyzer{sqltext.Analyzer},
}

const (
	// module is the prefix of every import path of this module.
	module = report.ModulePath + "/"
	// graphstoreImportPath is the path a file outside the store's package names it by, and
	// graphstoreDirectory its directory within the module, where its writers are named bare.
	graphstoreImportPath = module + "internal/dispatch/graphstore"
	graphstoreDirectory  = "internal/dispatch/graphstore"
	// graphseedtestDirectory is the one package besides the store's own whose statements write
	// its tables: it seeds for other packages' tests the rows the store's writers refuse.
	graphseedtestDirectory = graphstoreDirectory + "/graphseedtest"
	// dispatchPrefix is the prefix a site's file and a driver's directory drop.
	dispatchPrefix = "internal/dispatch/"
	// registerPackage holds the register, and census is its variable.
	registerPackage = module + "internal/dispatch/graphstore/graphstoretest"
	census          = "storeWriteCallSites"
	// packageLevel names a site outside any function.
	packageLevel = "package-level declaration"
)

// CallSites is the register of the store's writers, each site with its driver, read once.
var CallSites = graphstoretest.StoreWriteCallSites()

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
	if pass.Pkg.Path() == registerPackage {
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
		if directory := path.Dir(site.Path); directory == graphstoreDirectory || directory == graphseedtestDirectory {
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
				// A declared name is no statement of its own: its value is, read where it is
				// written.
				if name, ok := statement.Expr.(*ast.Ident); ok && pass.TypesInfo.Defs[name] != nil {
					continue
				}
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
		report.Reportf(pass, found[site][0].at, "%s writes the store (%s) and graphstoretest.StoreWriteCallSites does not list it: a new writer of graph_nodes and graph_tuples takes the lock order written on api/inbox_read.go's markInboxReadThreads, so a test of its own package drives its steps and then the site is listed in internal/dispatch/graphstore/graphstoretest/sites.go beside that test",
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
			report.Absence(pass, astread.DeclarationOf(files[file], function), "graphstoretest.StoreWriteCallSites lists %s, and no file of the module holds a call of a store writer there any more: take it off the list, since the proofs of the writers rest on it naming the ones there are", site)
		}
		judgePlanOrder(pass, directory, files)
	}
	judgeDriverTests(pass, within)
	return nil, nil
}

// PlanOrder is the register of the store's prior-lock writers, each site with the call that
// registers its graph transaction's plan and the call that then locks or writes, read once.
var PlanOrder = graphstoretest.PlanBeforeWrite()

// judgePlanOrder reports each prior-lock site of this package's directory (PlanOrder) whose
// function does not call its plan's call before its write's: a graph transaction declares its
// whole plan on its first graph batch, so a write before the plan would lock outside it. The calls
// are read in source order, each by its function's own name or a selector's last name. A site
// whose function is gone is the stale entry's, which the register's own rule reports.
func judgePlanOrder(pass *analysis.Pass, directory string, files map[string]*ast.File) {
	for _, site := range slices.Sorted(maps.Keys(PlanOrder)) {
		file, function, _ := strings.Cut(site, "#")
		if path.Dir(file) != directory || files[file] == nil {
			continue
		}
		at := token.NoPos
		var calls []string
		for _, declaration := range files[file].Decls {
			fn, ok := declaration.(*ast.FuncDecl)
			if !ok || fn.Name.Name != function || fn.Body == nil {
				continue
			}
			at = fn.Name.Pos()
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok {
					switch name := call.Fun.(type) {
					case *ast.Ident:
						calls = append(calls, name.Name)
					case *ast.SelectorExpr:
						calls = append(calls, name.Sel.Name)
					}
				}
				return true
			})
		}
		if at == token.NoPos {
			continue
		}
		plan, write := PlanOrder[site][0], PlanOrder[site][1]
		if first, second := slices.Index(calls, plan), slices.Index(calls, write); first < 0 || second < 0 || first >= second {
			report.Reportf(pass, at, "%s takes a prior node row lock, so it registers its graph transaction's plan (%s) before it locks or writes (%s), and it does not (its calls in order: %s): graphstoretest.PlanBeforeWrite names the two calls",
				site, plan, write, strings.Join(calls, ", "))
		}
	}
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

// judgeDrivers reports, in graphstoretest's pass, each entry of the register whose driver is no
// "<package dir>#<TestName>", at the driver.
func judgeDrivers(pass *analysis.Pass) {
	var source []*ast.File
	for _, file := range pass.Files {
		if !strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			source = append(source, file)
		}
	}
	if rows := astread.Value(source, census); rows != nil {
		judgeEntries(pass, rows)
	}
}

// judgeEntries reports each entry of the register's literal whose driver is malformed, and a
// literal or an entry the rule cannot read.
func judgeEntries(pass *analysis.Pass, rows ast.Expr) {
	literal, ok := astread.Composite(pass, rows, census, "the drivers it names")
	if !ok {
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
	first := slices.MinFunc(tests, func(a, b *ast.File) int {
		return strings.Compare(pass.Fset.File(a.Pos()).Name(), pass.Fset.File(b.Pos()).Name())
	})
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
			report.Reportf(pass, first.Package, "graphstoretest.StoreWriteCallSites names %s as the test that drives the lock steps of %s, and no _test.go file of %s that `go test` builds with no build tag declares func %s(*testing.T): c-lock-order's run drives no test of %s until one does",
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
