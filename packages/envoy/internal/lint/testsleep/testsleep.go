// Package testsleep holds the rule that the Dispatch server's tests and test helpers take no new
// sleep (dispatch://INFRA-7379/spec#b-r-sleep). A test that sleeps waits for time to pass, not for
// the fact it needs: on a loaded machine the span is too short and the test fails, and on an idle
// one it is longer than the fact takes, so the suite runs slower than it must. A test waits for its
// fact through package testwait (internal/testwait: Until, Receive, Eventually), and a span that
// proves an absence is testwait.Span, with its reason.
//
// The rule reads each _test.go file of a package under internal/dispatch or cmd/dispatch, by the
// package's import path less a trailing _test (a directory boundary: cmd/dispatch-seed is no such
// package), and each non-test file of such a package whose import path holds an element that ends
// in "test" (store/storetest, horizontest) or that HelperPackages names. go builds no package under
// a testdata directory, and the rule reads none. A sleep is a call of time.Sleep or testwait.Pause,
// and a statement that only receives from a call of time.After or time.Tick: <-time.After(d) as an
// expression statement, parentheses aside, that is not the receive of a select case, and an
// assignment of such a receive to blanks alone, _ = <-time.After(d). A select case on time.After,
// testwait.Span and a receive whose value is used are not sleeps.
//
// The sleeps the server's tests and test helpers held when the rule began are listed in sleeps.txt,
// embedded here, as each file's path relative to packages/envoy and its count of them. The rule
// reports each sleep of a file the list does not name, and each sleep of a listed file past its
// count, so a file's count only goes down; a listed file that holds fewer sleeps than its count is
// not reported. A pull request that removes sleeps lowers or deletes its own lines. The embedded
// list is part of the tool, so an edit of it changes the tool, and go vet keeps no result computed
// with another list. The command sleeplist (go run ./internal/lint/testsleep/sleeplist, in
// packages/envoy) writes the list from the files on disk with Count.
//
// go vet builds no file its build constraints leave out, and no linux tag set of CI selects a
// //go:build race file, so the rule also parses each file of pass.IgnoredFiles that it reads, and
// judges it on its syntax alone: a call's function is time's or testwait's where the file imports
// that package under the name the call qualifies it with (a dot import brings in the bare name),
// and a local name that shadows an import is read as the import. go vet gives the files the build
// leaves out to the pass of a directory's own package (its test variant, where it has internal
// test files) and none to the pass of its external test package, so that pass reads each of them
// whose package clause names its package, or, for a _test.go file, its external test package.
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
	"golang.org/x/tools/go/types/typeutil"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// Analyzer reports each sleep of a server test file or test helper file past the count sleeps.txt
// allows the file.
var Analyzer = &analysis.Analyzer{
	Name: "testsleep",
	Doc:  "reports a call of time.Sleep or testwait.Pause, or a statement that only receives from time.After or time.Tick, in a _test.go file of a package under internal/dispatch or cmd/dispatch or in a non-test file of a test helper package there, past the count testsleep's sleeps.txt allows the file",
	Run:  run,
}

// HelperPackages names each package under internal/dispatch or cmd/dispatch whose non-test files
// are test helpers although no element of its import path ends in "test", by its directory relative
// to packages/envoy, with the reason: the rule reads its non-test files as it reads a test file.
var HelperPackages = map[string]string{}

const (
	// module is the import path of this module, packages/envoy.
	module = "github.com/sjawhar/envoy"
	// testwaitPackage is the package of the tests' shared waits, whose Pause is a sleep.
	testwaitPackage = module + "/internal/testwait"
	// remedy is what each message asks for in place of a sleep.
	remedy = "wait for the fact the test needs through package testwait (Until, Receive, Eventually), or hold an absence with testwait.Span and its reason"
)

// roots are the directories, relative to packages/envoy, whose packages' tests the rule reads.
var roots = []string{"internal/dispatch", "cmd/dispatch"}

// sleepsTxt is the list as this file's directory holds it.
//
//go:embed sleeps.txt
var sleepsTxt string

// list is the allowance the rule judges against: each file sleeps.txt names, by its path relative to
// packages/envoy, with the count of sleeps it allows the file. init reads it from the embedded
// sleeps.txt; a test sets a list of its own.
var list map[string]int

func init() {
	parsed, err := parseList(sleepsTxt)
	if err != nil {
		panic("testsleep: sleeps.txt: " + err.Error())
	}
	list = parsed
}

// parseList reads a list in sleeps.txt's form: a line "<path> <count>" for each file, sorted by
// path, each path once, a clean slash-separated path of a .go file under internal/dispatch or
// cmd/dispatch, relative to packages/envoy, and a count of 1 or more written in decimal. A line that
// starts with # is a comment, and an empty line is skipped. The error names the first line it
// cannot read, by its number.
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

// underARoot is whether the directory dir, relative to packages/envoy, is a root or below one, and
// below no testdata directory.
func underARoot(dir string) bool {
	if slices.Contains(strings.Split(dir, "/"), "testdata") {
		return false
	}
	return slices.ContainsFunc(roots, func(root string) bool {
		return dir == root || strings.HasPrefix(dir, root+"/")
	})
}

// reads is whether the rule reads a file of the package whose import path is packagePath: a
// _test.go file (test) of a package under a root, by its path less a trailing _test, and a non-test
// file of such a package that is a test helper, whose import path holds an element that ends in
// "test" or that HelperPackages names.
func reads(packagePath string, test bool) bool {
	dir, ok := strings.CutPrefix(strings.TrimSuffix(packagePath, "_test"), module+"/")
	if !ok || !underARoot(dir) {
		return false
	}
	if test {
		return true
	}
	if _, named := HelperPackages[dir]; named {
		return true
	}
	return slices.ContainsFunc(strings.Split(dir, "/"), func(element string) bool {
		return strings.HasSuffix(element, "test")
	})
}

func run(pass *analysis.Pass) (any, error) {
	tests, helpers := reads(pass.Pkg.Path(), true), reads(pass.Pkg.Path(), false)
	if !tests {
		return nil, nil
	}
	read := func(name string) bool {
		if strings.HasSuffix(name, "_test.go") {
			return true
		}
		return helpers && strings.HasSuffix(name, ".go")
	}
	typed := callee(func(call *ast.CallExpr) (string, string, bool) {
		function, ok := typeutil.Callee(pass.TypesInfo, call).(*types.Func)
		if !ok || function.Pkg() == nil || function.Signature().Recv() != nil {
			return "", "", false
		}
		return function.Pkg().Path(), function.Name(), true
	})
	for _, file := range pass.Files {
		if read(pass.Fset.File(file.Pos()).Name()) {
			judge(pass, file, sleeps(file, typed))
		}
	}
	external := strings.HasSuffix(pass.Pkg.Path(), "_test")
	for _, name := range pass.IgnoredFiles {
		if external || !read(name) {
			continue
		}
		content, err := pass.ReadFile(name)
		if err != nil {
			report.Absence(pass, token.NoPos, "the rule cannot read %s, a file the build leaves out: %v", filepath.Base(name), err)
			continue
		}
		file, err := parser.ParseFile(pass.Fset, name, content, parser.SkipObjectResolution)
		if err != nil {
			report.Absence(pass, token.NoPos, "the rule cannot parse %s, a file the build leaves out: %v", filepath.Base(name), err)
			continue
		}
		if file.Name.Name == pass.Pkg.Name() || strings.HasSuffix(name, "_test.go") && file.Name.Name == pass.Pkg.Name()+"_test" {
			judge(pass, file, sleeps(file, imported(file)))
		}
	}
	return nil, nil
}

// judge reports each sleep of file past the count the list allows it: each one when the list does
// not name the file.
func judge(pass *analysis.Pass, file *ast.File, found []sleep) {
	if len(found) == 0 {
		return
	}
	site, ok := report.SiteOf(pass, file.Package)
	if !ok {
		return
	}
	allowed, listed := list[site.Path]
	if !listed {
		for _, each := range found {
			report.Reportf(pass, each.at, "%s sleeps (%s), and sleeps.txt does not list the file: %s", site.Path, each.form, remedy)
		}
		return
	}
	for index := allowed; index < len(found); index++ {
		report.Reportf(pass, found[index].at, "%s holds %d sleeps and sleeps.txt allows it %d: this one (%s) is sleep %d; %s",
			site.Path, len(found), allowed, found[index].form, index+1, remedy)
	}
}

// sleep is one sleep of a file: where it is, and its form as a message names it ("time.Sleep",
// "testwait.Pause", "<-time.After", "<-time.Tick").
type sleep struct {
	at   token.Pos
	form string
}

// callee answers the package path and the name of the function a call calls, ok false for a call
// of anything else (a method, a function value, a conversion).
type callee func(call *ast.CallExpr) (packagePath, name string, ok bool)

// imported reads a call's function in file on its syntax alone: a selector whose left side is a
// name file imports a package under, or a bare name of time or testwait that a dot import of file
// brings in.
func imported(file *ast.File) callee {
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
	return func(call *ast.CallExpr) (string, string, bool) {
		switch function := ast.Unparen(call.Fun).(type) {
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

// sleepCall is whether the function name of package packagePath sleeps when called.
func sleepCall(packagePath, name string) bool {
	return packagePath == "time" && name == "Sleep" || packagePath == testwaitPackage && name == "Pause"
}

// timerReceive is whether a statement that only receives from a call of the function name of
// package packagePath sleeps.
func timerReceive(packagePath, name string) bool {
	return packagePath == "time" && (name == "After" || name == "Tick")
}

// sleeps returns the sleeps of file in the order they are written, reading each call's function
// through function.
func sleeps(file *ast.File, function callee) []sleep {
	var found []sleep
	cases := map[ast.Stmt]bool{}
	// receive answers the form of a receive from a call of time.After or time.Tick that expr is,
	// parentheses aside.
	receive := func(expr ast.Expr) (string, bool) {
		unary, ok := ast.Unparen(expr).(*ast.UnaryExpr)
		if !ok || unary.Op != token.ARROW {
			return "", false
		}
		call, ok := ast.Unparen(unary.X).(*ast.CallExpr)
		if !ok {
			return "", false
		}
		packagePath, name, ok := function(call)
		if !ok || !timerReceive(packagePath, name) {
			return "", false
		}
		return "<-time." + name, true
	}
	ast.Inspect(file, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.CommClause:
			if node.Comm != nil {
				cases[node.Comm] = true
			}
		case *ast.CallExpr:
			if packagePath, name, ok := function(node); ok && sleepCall(packagePath, name) {
				found = append(found, sleep{at: node.Pos(), form: path.Base(packagePath) + "." + name})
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

// isNotBlank is whether expr is anything but the blank identifier.
func isNotBlank(expr ast.Expr) bool {
	ident, ok := expr.(*ast.Ident)
	return !ok || ident.Name != "_"
}

// Count counts the sleeps of each file the rule reads in the module whose directory is dir, reading
// each file on its syntax alone, as the rule reads a file the build leaves out: the .go files of the
// directories under internal/dispatch and cmd/dispatch, less those under a testdata directory, a
// directory go ignores (a name that starts with . or _) or a module of its own, and less a file go
// ignores. It answers each file that holds a sleep, by its path relative to dir with slashes, with
// its count. The command sleeplist writes sleeps.txt from it.
func Count(dir string) (map[string]int, error) {
	counts := map[string]int{}
	for _, root := range roots {
		top := filepath.Join(dir, filepath.FromSlash(root))
		err := filepath.WalkDir(top, func(name string, entry fs.DirEntry, err error) error {
			if err != nil {
				// A root the module does not hold has nothing to count.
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
			if !entry.Type().IsRegular() || !strings.HasSuffix(base, ".go") || strings.HasPrefix(base, ".") || strings.HasPrefix(base, "_") {
				return nil
			}
			relative, err := filepath.Rel(dir, name)
			if err != nil {
				return err
			}
			relative = filepath.ToSlash(relative)
			if !reads(module+"/"+path.Dir(relative), strings.HasSuffix(base, "_test.go")) {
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
