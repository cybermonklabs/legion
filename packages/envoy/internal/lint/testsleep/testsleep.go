// Package testsleep holds the rule that the Dispatch server's tests and test helpers take no new
// sleep. A test that sleeps waits for time to pass, not for the fact it needs: on a loaded machine
// the span is too short and the test fails, and on an idle one it is longer than the fact takes, so
// the suite runs slower than it must. A test waits for its fact through package testwait
// (internal/testwait: Until, Receive, Eventually), and a span that proves an absence is
// testwait.Span, with its reason.
//
// The rule reads each _test.go file of a package under internal/dispatch or cmd/dispatch, by the
// package's import path less a trailing _test (a directory boundary: cmd/dispatch-seed is no such
// package), and each non-test file of such a package whose import path holds an element that ends
// in "test" (store/storetest, horizontest) or that HelperPackages names. go builds no package under
// a testdata directory, and the rule reads none. A sleep is a call of time.Sleep or testwait.Pause;
// each other reference that takes either function as a value (f := time.Sleep, Sleep: time.Sleep,
// run(time.Sleep)), counted at the reference, since a call through the value sleeps where the rule
// does not follow it; and a statement that only receives from a call of time.After or time.Tick:
// <-time.After(d) as an expression statement, parentheses aside, that is not the receive of a
// select case, and an assignment of such a receive to blanks alone, _ = <-time.After(d). A select
// case on time.After, testwait.Span, a receive whose value is used and a call through a function
// value are not sleeps.
//
// The sleeps the server's tests and test helpers held when the rule began are listed in sleeps.txt,
// embedded here, as each file's path relative to packages/envoy and its count of them. The rule
// reports each sleep of a file the list does not name, and each sleep of a listed file past its
// count; a listed file that holds fewer sleeps than its count is not reported. A pull request that
// removes sleeps lowers or deletes its own lines, and none adds a line or raises a count. The
// embedded list is part of the tool, so an edit of it changes the tool, and go vet keeps no result
// computed with another list. The command sleeplist (go run ./internal/lint/testsleep/sleeplist, in
// packages/envoy) writes the list from the files on disk with Count, so it writes any count the
// files hold: a run of it is held to the same rule as a hand edit.
//
// go vet builds no file its build constraints leave out, and no linux tag set of CI selects a
// //go:build race file, so the rule also parses each file of pass.IgnoredFiles that it reads, and
// judges it on its syntax alone: a selector names time's or testwait's function where the file
// imports that package under the name that qualifies it, and a bare name does where a dot import
// brings it in, unless it is a name a declaration declares, a selected name, a composite literal's
// key or a label; a local name that shadows an import is read as the import. go vet gives the
// files the build leaves out to the pass of a directory's own package (its test variant, where it
// has internal test files) and none to the pass of its external test package, so that pass reads
// each of them whose package clause names its package, or, for a _test.go file, its external test
// package.
//
// A vet result's cache key holds only the files the build compiles, so a warm GOCACHE hides a
// change to a file the build leaves out: go vet reuses the package's result, and the rule does not
// read the changed file. A local go vet therefore uses an empty GOCACHE (CI runs the rule in Bazel's nogo,
// //packages/envoy:code_rules_vet, whose result is keyed on every declared file of the package, those
// the build leaves out too):
//
//	dir=$(mktemp -d) && go build -o "$dir/code-rules" ./cmd/code-rules && GOCACHE=$dir/cache go vet -vettool="$dir/code-rules" ./...; rc=$?; rm -rf -- "$dir"; [ "$rc" -eq 0 ]
package testsleep

import (
	_ "embed"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// Analyzer reports each sleep of a server test file or test helper file past the count sleeps.txt
// allows the file.
var Analyzer = newAnalyzer(Census{Allowed: embeddedList(), HelperPackages: HelperPackages})

// Census is what the rule judges by: the module's own (sleeps.txt and HelperPackages), or a test's.
type Census struct {
	Allowed        map[string]int
	HelperPackages map[string]string
}

func newAnalyzer(census Census) *analysis.Analyzer {
	return &analysis.Analyzer{
		Name: "testsleep",
		Doc:  "reports a call of time.Sleep or testwait.Pause, another reference that takes either function as a value, or a statement that only receives from time.After or time.Tick, in a _test.go file of a package under internal/dispatch or cmd/dispatch or in a non-test file of a test helper package there, past the count testsleep's sleeps.txt allows the file",
		Run:  func(pass *analysis.Pass) (any, error) { return nil, run(pass, census) },
	}
}

// HelperPackages names each package under internal/dispatch or cmd/dispatch whose non-test files
// are test helpers although no element of its import path ends in "test", by its directory relative
// to packages/envoy, with the reason: the rule reads its non-test files as it reads a test file. A
// package that a non-test file of a package outside the tests imports stays out, as testlimits
// (store/cmd/connections), answerswindow (cmd/dispatch-seed) and legionfacts/independent (its cmd,
// run against production) do.
var HelperPackages = map[string]string{
	"internal/dispatch/benchtime":             "the harness that times the server's statements in its tests: a test helper, since only test files import it",
	"internal/dispatch/delivery/deliveryseed": "the delivery history a test writes: a test helper, since only test files and deliverytest import it",
	"internal/dispatch/pmdoc/heavybodies":     "the heavy document bodies that the reader's and the API's tests write: a test helper, since only test files import it",
}

const (
	module          = report.ModulePath
	testwaitPackage = module + "/internal/testwait"
	remedy          = "wait for the fact the test needs through package testwait (Until, Receive, Eventually), or hold an absence with testwait.Span and its reason"
)

var roots = []string{"internal/dispatch", "cmd/dispatch"}

//go:embed sleeps.txt
var sleepsTxt string

func embeddedList() map[string]int {
	parsed, err := parseList(sleepsTxt)
	if err != nil {
		panic("testsleep: sleeps.txt: " + err.Error())
	}
	return parsed
}

func parseList(text string) (map[string]int, error) {
	parsed := map[string]int{}
	previous := ""
	for index, line := range strings.Split(text, "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		file, written, ok := strings.Cut(line, " ")
		count, err := strconv.Atoi(written)
		switch {
		case !ok || err != nil || count < 1 || strconv.Itoa(count) != written:
			return nil, fmt.Errorf(`line %d: %q is no "<path> <count>" line, a path, one space and a count of 1 or more`, index+1, line)
		case path.Clean(file) != file || !strings.HasSuffix(file, ".go") || !underARoot(path.Dir(file)):
			return nil, fmt.Errorf("line %d: %s is no clean path of a .go file under %s, relative to packages/envoy", index+1, file, strings.Join(roots, " or "))
		case file <= previous:
			return nil, fmt.Errorf("line %d: %s comes after %s: the list names each file once, sorted by path", index+1, file, previous)
		}
		parsed[file] = count
		previous = file
	}
	return parsed, nil
}

func underARoot(dir string) bool {
	if slices.Contains(strings.Split(dir, "/"), "testdata") {
		return false
	}
	return slices.ContainsFunc(roots, func(root string) bool {
		return dir == root || strings.HasPrefix(dir, root+"/")
	})
}

func reads(packagePath string, test bool, helperPackages map[string]string) bool {
	dir, ok := strings.CutPrefix(strings.TrimSuffix(packagePath, "_test"), module+"/")
	if !ok || !underARoot(dir) {
		return false
	}
	if test {
		return true
	}
	if _, named := helperPackages[dir]; named {
		return true
	}
	return slices.ContainsFunc(strings.Split(dir, "/"), func(element string) bool {
		return strings.HasSuffix(element, "test")
	})
}

func run(pass *analysis.Pass, census Census) error {
	tests, helpers := reads(pass.Pkg.Path(), true, census.HelperPackages), reads(pass.Pkg.Path(), false, census.HelperPackages)
	if !tests {
		return nil
	}
	read := func(name string) bool {
		if strings.HasSuffix(name, "_test.go") {
			return true
		}
		return helpers && strings.HasSuffix(name, ".go")
	}
	typed := referent(func(expr ast.Expr) (string, string, bool) {
		var name *ast.Ident
		switch expr := ast.Unparen(expr).(type) {
		case *ast.Ident:
			name = expr
		case *ast.SelectorExpr:
			name = expr.Sel
		default:
			return "", "", false
		}
		function, ok := pass.TypesInfo.Uses[name].(*types.Func)
		if !ok || function.Pkg() == nil || function.Signature().Recv() != nil {
			return "", "", false
		}
		return function.Pkg().Path(), function.Name(), true
	})
	for _, file := range pass.Files {
		if read(pass.Fset.File(file.Pos()).Name()) {
			judge(pass, file, sleeps(file, typed), census.Allowed)
		}
	}
	if strings.HasSuffix(pass.Pkg.Path(), "_test") {
		return nil
	}
	for file := range astread.IgnoredFiles(pass, parser.SkipObjectResolution, "a file", read) {
		name := pass.Fset.File(file.Pos()).Name()
		if file.Name.Name == pass.Pkg.Name() || strings.HasSuffix(name, "_test.go") && file.Name.Name == pass.Pkg.Name()+"_test" {
			judge(pass, file, sleeps(file, imported(file)), census.Allowed)
		}
	}
	return nil
}

func judge(pass *analysis.Pass, file *ast.File, found []sleep, allowed map[string]int) {
	if len(found) == 0 {
		return
	}
	site, ok := report.SiteOf(pass, file.Package)
	if !ok {
		return
	}
	count, listed := allowed[site.Path]
	if !listed {
		for _, each := range found {
			report.Reportf(pass, each.at, "%s sleeps (%s), and sleeps.txt does not list the file: %s", site.Path, each.form, remedy)
		}
		return
	}
	for index := count; index < len(found); index++ {
		report.Reportf(pass, found[index].at, "%s holds %d sleeps and sleeps.txt allows it %d: this one (%s) is sleep %d; %s",
			site.Path, len(found), count, found[index].form, index+1, remedy)
	}
}

type sleep struct {
	at   token.Pos
	form string
}

type referent func(expr ast.Expr) (packagePath, name string, ok bool)

func imported(file *ast.File) referent {
	named := map[string]string{}
	var dotted []string
	for _, spec := range file.Imports {
		imported, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		switch {
		case spec.Name == nil:
			named[path.Base(imported)] = imported
		case spec.Name.Name == ".":
			dotted = append(dotted, imported)
		case spec.Name.Name != "_":
			named[spec.Name.Name] = imported
		}
	}
	return func(expr ast.Expr) (string, string, bool) {
		switch function := ast.Unparen(expr).(type) {
		case *ast.SelectorExpr:
			qualifier, ok := function.X.(*ast.Ident)
			if !ok {
				return "", "", false
			}
			packagePath, ok := named[qualifier.Name]
			return packagePath, function.Sel.Name, ok
		case *ast.Ident:
			for _, packagePath := range dotted {
				if sleepCall(packagePath, function.Name) || timerReceive(packagePath, function.Name) {
					return packagePath, function.Name, true
				}
			}
		}
		return "", "", false
	}
}

func sleepCall(packagePath, name string) bool {
	return packagePath == "time" && name == "Sleep" || packagePath == testwaitPackage && name == "Pause"
}

func timerReceive(packagePath, name string) bool {
	return packagePath == "time" && (name == "After" || name == "Tick")
}

func sleeps(file *ast.File, referent referent) []sleep {
	var found []sleep
	cases := map[ast.Stmt]bool{}
	called := map[ast.Expr]bool{}
	noValue := map[*ast.Ident]bool{}
	receive := func(expr ast.Expr) (string, bool) {
		unary, ok := ast.Unparen(expr).(*ast.UnaryExpr)
		if !ok || unary.Op != token.ARROW {
			return "", false
		}
		call, ok := ast.Unparen(unary.X).(*ast.CallExpr)
		if !ok {
			return "", false
		}
		packagePath, name, ok := referent(call.Fun)
		if !ok || !timerReceive(packagePath, name) {
			return "", false
		}
		return "<-time." + name, true
	}
	value := func(expr ast.Expr) {
		if called[expr] {
			return
		}
		if packagePath, name, ok := referent(expr); ok && sleepCall(packagePath, name) {
			found = append(found, sleep{at: expr.Pos(), form: path.Base(packagePath) + "." + name + " taken as a value"})
		}
	}
	ast.Inspect(file, func(node ast.Node) bool {
		for _, expr := range valueless(node) {
			if ident, ok := expr.(*ast.Ident); ok && ident != nil {
				noValue[ident] = true
			}
		}
		switch node := node.(type) {
		case *ast.CommClause:
			if node.Comm != nil {
				cases[node.Comm] = true
			}
		case *ast.CallExpr:
			called[ast.Unparen(node.Fun)] = true
			if packagePath, name, ok := referent(node.Fun); ok && sleepCall(packagePath, name) {
				found = append(found, sleep{at: node.Pos(), form: path.Base(packagePath) + "." + name})
			}
		case *ast.SelectorExpr:
			value(node)
		case *ast.Ident:
			if !noValue[node] {
				value(node)
			}
		case *ast.ExprStmt:
			if form, ok := receive(node.X); ok && !cases[node] {
				found = append(found, sleep{at: node.Pos(), form: form})
			}
		case *ast.AssignStmt:
			if len(node.Rhs) != 1 || cases[node] || slices.ContainsFunc(node.Lhs, isNotBlank) {
				break
			}
			if form, ok := receive(node.Rhs[0]); ok {
				found = append(found, sleep{at: node.Pos(), form: form})
			}
		}
		return true
	})
	return found
}

func valueless(node ast.Node) []ast.Expr {
	switch node := node.(type) {
	case *ast.SelectorExpr:
		return []ast.Expr{node.Sel}
	case *ast.KeyValueExpr:
		return []ast.Expr{node.Key}
	case *ast.FuncDecl:
		return []ast.Expr{node.Name}
	case *ast.TypeSpec:
		return []ast.Expr{node.Name}
	case *ast.LabeledStmt:
		return []ast.Expr{node.Label}
	case *ast.BranchStmt:
		return []ast.Expr{node.Label}
	case *ast.Field:
		return identifiers(node.Names)
	case *ast.ValueSpec:
		return identifiers(node.Names)
	case *ast.AssignStmt:
		if node.Tok == token.DEFINE {
			return node.Lhs
		}
	case *ast.RangeStmt:
		if node.Tok == token.DEFINE {
			return []ast.Expr{node.Key, node.Value}
		}
	}
	return nil
}

func identifiers(names []*ast.Ident) []ast.Expr {
	exprs := make([]ast.Expr, len(names))
	for index, name := range names {
		exprs[index] = name
	}
	return exprs
}

func isNotBlank(expr ast.Expr) bool {
	ident, ok := expr.(*ast.Ident)
	return !ok || ident.Name != "_"
}

// Count counts the sleeps of each file the module's rule reads, by HelperPackages, in the module
// whose directory is dir, reading each file on its syntax alone, as the rule reads a file the build
// leaves out: the .go files of the directories under internal/dispatch and cmd/dispatch, less those
// under a testdata directory, a directory go ignores (a name that starts with . or _) or a module of
// its own, and less a file go ignores. It answers each file that holds a sleep, by its path relative
// to dir with slashes, with its count. The command sleeplist writes sleeps.txt from it.
func Count(dir string) (map[string]int, error) {
	counts := map[string]int{}
	for _, root := range roots {
		top := filepath.Join(dir, filepath.FromSlash(root))
		err := filepath.WalkDir(top, func(name string, entry fs.DirEntry, err error) error {
			if err != nil {
				if name == top && errors.Is(err, fs.ErrNotExist) {
					return nil
				}
				return err
			}
			base := entry.Name()
			if entry.IsDir() {
				if name == top {
					return nil
				}
				if base == "testdata" || strings.HasPrefix(base, ".") || strings.HasPrefix(base, "_") {
					return filepath.SkipDir
				}
				if _, err := os.Stat(filepath.Join(name, "go.mod")); err == nil {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(base, ".go") || strings.HasPrefix(base, ".") || strings.HasPrefix(base, "_") {
				return nil
			}
			relative, err := filepath.Rel(dir, name)
			if err != nil {
				return err
			}
			relative = filepath.ToSlash(relative)
			if !reads(module+"/"+path.Dir(relative), strings.HasSuffix(base, "_test.go"), HelperPackages) {
				return nil
			}
			file, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			if found := sleeps(file, imported(file)); len(found) > 0 {
				counts[relative] = len(found)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return counts, nil
}
