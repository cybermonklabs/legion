package storewriters

import (
	"bytes"
	"go/ast"
	"go/build"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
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

var Analyzer = &analysis.Analyzer{
	Name:     "storewriters",
	Doc:      "reports a function of a non-test file that names a writer of graphstore and the register StoreWriteCallSites does not list, a listed site that names none, a driver of the register that names no test of its package, a package that declares WriteFunctions and no register beside it, a statement of a non-test file outside internal/dispatch/graphstore and internal/dispatch/graphstore/graphseedtest that writes graph_nodes or graph_tuples, and a site of graphstoretest.PlanBeforeWrite that does not call its plan's call before its write's",
	Run:      run,
	Requires: []*analysis.Analyzer{sqltext.Analyzer},
}

const (
	module                 = report.ModulePath + "/"
	graphstoreImportPath   = module + "internal/dispatch/graphstore"
	graphstoreDirectory    = "internal/dispatch/graphstore"
	graphseedtestDirectory = graphstoreDirectory + "/graphseedtest"
	dispatchPrefix         = "internal/dispatch/"
	writersFunction        = "WriteFunctions"
	registerFunction       = "StoreWriteCallSites"
	packageLevel           = "package-level declaration"
)

var CallSites = graphstoretest.StoreWriteCallSites()

var writeFunctions = graphstoretest.WriteFunctions()

var rawStoreWrite = regexp.MustCompile(`(?is)\b(?:insert\s+into|update|delete\s+from)\s+(?:public\s*\.\s*)?graph_(?:nodes|tuples)\b`)

var lockStepDriver = regexp.MustCompile(`^([a-z0-9][a-z0-9_./-]*)#(Test\w*)$`)

type named struct {
	at   token.Pos
	text string
}

func run(pass *analysis.Pass) (any, error) {
	within, ok := strings.CutPrefix(pass.Pkg.Path(), module)
	if !ok {
		return nil, nil
	}
	judgeRegister(pass)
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
				report.Reportf(pass, at, "%s writes the store with a statement of its own (%s): graphstore is the one place that writes graph_nodes and graph_tuples, so the statement moves behind one of its writers (WriteFunctions) and the site calls that writer",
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
		report.Reportf(pass, found[site][0].at, "%s writes the store (%s) and the register StoreWriteCallSites does not list it: a new writer of graph_nodes and graph_tuples takes the lock order written on api/inbox_read.go's markInboxReadThreads, so a test of its own package drives its steps and then the site is listed in the register beside that test",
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
			report.Absence(pass, astread.DeclarationOf(files[file], function), "the register StoreWriteCallSites lists %s, and no file of the module holds a call of a store writer there any more: take it off the list, since the proofs of the writers rest on it naming the ones there are", site)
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

type writerName struct {
	site  string
	named named
}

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

func declarationName(declaration ast.Decl) string {
	if function, ok := declaration.(*ast.FuncDecl); ok {
		return function.Name.Name
	}
	return packageLevel
}

func siteKey(relative, function string) string {
	return strings.TrimPrefix(relative, dispatchPrefix) + "#" + function
}

func judgeRegister(pass *analysis.Pass) {
	var writers, register *ast.FuncDecl
	for _, file := range pass.Files {
		if strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			continue
		}
		for _, declaration := range file.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Recv != nil {
				continue
			}
			switch function.Name.Name {
			case writersFunction:
				writers = function
			case registerFunction:
				register = function
			}
		}
	}
	if writers == nil {
		return
	}
	if register == nil || register.Body == nil {
		report.Reportf(pass, writers.Name.Pos(), "%s declares %s and no register of their call sites beside it: %s, a function that returns the register's map literal, sits in the package of the writers' names, where the rule reads each site's driver",
			pass.Pkg.Path(), writersFunction, registerFunction)
		return
	}
	if len(register.Body.List) != 1 {
		report.Reportf(pass, register.Name.Pos(), "%s holds more than its return of the register's map literal, so the rule cannot read the drivers it names", registerFunction)
		return
	}
	returned, ok := register.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(returned.Results) != 1 {
		report.Reportf(pass, register.Name.Pos(), "%s returns no map literal, so the rule cannot read the drivers it names", registerFunction)
		return
	}
	judgeEntries(pass, returned.Results[0])
}

func judgeEntries(pass *analysis.Pass, rows ast.Expr) {
	literal, ok := astread.Composite(pass, rows, registerFunction, "the drivers it names")
	if !ok {
		return
	}
	var shape *types.Map
	if typ := pass.TypesInfo.TypeOf(literal); typ != nil {
		shape, _ = typ.Underlying().(*types.Map)
	}
	if shape == nil || !types.Identical(shape.Key(), types.Typ[types.String]) || !types.Identical(shape.Elem(), types.Typ[types.String]) {
		report.Reportf(pass, literal.Pos(), "%s must return a map[string]string literal so the rule can read the drivers it names", registerFunction)
		return
	}
	for _, element := range literal.Elts {
		pair, ok := element.(*ast.KeyValueExpr)
		var site, driver constant.Value
		if ok {
			site, driver = pass.TypesInfo.Types[pair.Key].Value, pass.TypesInfo.Types[pair.Value].Value
		}
		if !ok || site == nil || driver == nil || site.Kind() != constant.String || driver.Kind() != constant.String {
			report.Reportf(pass, element.Pos(), "an entry of %s the rule cannot read as a site and its driver, each a string constant", registerFunction)
			continue
		}
		if !lockStepDriver.MatchString(constant.StringVal(driver)) {
			report.Reportf(pass, pair.Value.Pos(), "%s names %q beside %s, which is no test that drives its lock steps: name one as \"<package dir>#<TestName>\", the package's directory named as a site's file is (from internal/dispatch where it lives under it), and a test of that package that runs %s and holds each of its steps in another transaction to read where it waits",
				registerFunction, constant.StringVal(driver), constant.StringVal(site), constant.StringVal(site))
		}
	}
}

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
			report.Reportf(pass, first.Package, "the register StoreWriteCallSites names %s as the test that drives the lock steps of %s, and no _test.go file of %s that `go test` builds with no build tag declares func %s(*testing.T): c-lock-order's run drives no test of %s until one does",
				driver, site, directory, test, site)
		}
	}
}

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
