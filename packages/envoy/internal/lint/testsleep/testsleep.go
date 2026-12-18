// Package testsleep holds the rule that a Go test of the repository takes no new real-clock sleep.
// A test that sleeps waits for time to pass, not for the fact it needs: on a loaded machine the
// span is too short and the test fails, and on an idle one it is longer than the fact takes, so
// the suite runs slower than it must. A test waits for its fact (envoy's internal/testwait: Until,
// Receive, Eventually; the daemon's internal/testwait), advances a fake clock (clocktest.Fake), or
// runs in a testing/synctest bubble, whose clock moves only when every goroutine of the bubble is
// blocked; a span that proves an absence is testwait.Span, with its reason.
//
// The rule reads each _test.go file of the four Go modules of go.work (Modules), and each non-test
// file of a test helper package of the Dispatch server tree (packages/envoy/internal/dispatch and
// packages/envoy/cmd/dispatch): a package whose import path holds an element that ends in "test"
// (store/storetest, horizontest) or that HelperPackages names. It reads no file under a testdata
// directory, a directory go ignores (a name that starts with . or _) or a module of its own, and
// no file go ignores. It reads each file on its syntax alone, whatever its build constraint, so a
// file no tag set of CI compiles (a //go:build race file, an odatrace one) is read too.
//
// A real-clock sleep is a call of time.Sleep or of envoy's internal/testwait.Pause; each other
// reference that takes either function as a value (f := time.Sleep, Sleep: time.Sleep,
// run(time.Sleep)), counted at the reference, since a call through the value sleeps where the rule
// does not follow it; and a statement that only receives from a call of time.After or time.Tick:
// <-time.After(d) as an expression statement, parentheses aside, that is not the receive of a
// select case, and an assignment of such a receive to blanks alone, _ = <-time.After(d). A select
// case on time.After, testwait.Span, a receive whose value is used and a call through a function
// value are not sleeps. Nor is a sleep inside a function literal passed to testing/synctest.Test or
// to testwait.Bubble, which runs it in a bubble: there it advances the bubble's clock, not the
// real one. synctest.Sleep is none of the forms.
//
// A selector names time's or testwait's function where the file imports that package under the
// name that qualifies it, and a bare name does where a dot import brings it in, unless it is a name
// a declaration declares, a selected name, a composite literal's key or a label; a local name that
// shadows an import is read as the import.
//
// The sleeps that stay are listed in sleeps.txt, beside this file, each file with its count and its
// reason (ParseList says the form); the command sleeplist judges the tree against it (Check) and the
// list against the list of the change's base (Compare), and the Bazel test
// //.github/scripts:check_test_sleeps runs it.
package testsleep

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// Modules are the Go modules whose tests the rule reads, by import path, with each one's directory
// relative to the repository root: the modules of go.work. A package belongs to the module of the
// longest path that prefixes its own (packages/envoy/infra is a module of its own inside
// packages/envoy's path).
var Modules = map[string]string{
	"github.com/sjawhar/envoy":         "packages/envoy",
	"github.com/sjawhar/envoy/infra":   "packages/envoy/infra",
	"github.com/sjawhar/legion/daemon": "packages/daemon",
	"github.com/sjawhar/legion/tools":  "tools",
}

// HelperPackages names each package of the Dispatch server tree whose non-test files are test
// helpers although no element of its import path ends in "test", by its directory relative to the
// repository root, with the reason: the rule reads its non-test files as it reads a test file.
var HelperPackages = map[string]string{
	"packages/envoy/internal/dispatch/benchtime":         "the harness that times the server's statements in its tests: a test helper, since only test files import it",
	"packages/envoy/internal/dispatch/pmdoc/heavybodies": "the heavy document bodies that the reader's and the API's tests write: a test helper, since only test files import it",
}

// serverTree is the Dispatch server tree, relative to the repository root, where the rule reads
// test helper packages' non-test files too.
var serverTree = []string{"packages/envoy/internal/dispatch", "packages/envoy/cmd/dispatch"}

// testwaitPackage is the package of envoy's tests' shared waits, whose Pause sleeps and whose
// Bubble runs a function in a synctest bubble.
const testwaitPackage = "github.com/sjawhar/envoy/internal/testwait"

// Sleep is one real-clock sleep of a file: where it is, and its form as a message names it
// ("time.Sleep", "testwait.Pause", "time.Sleep taken as a value", "<-time.After", "<-time.Tick").
type Sleep struct {
	Line, Column int
	Form         string
}

// Census reads each file the rule reads in the repository whose root is root, and answers each one
// that holds a real-clock sleep, by its path relative to root with slashes, with its sleeps in the
// order they are written. A file it cannot parse is an error that names it.
func Census(root string) (map[string][]Sleep, error) {
	census := map[string][]Sleep{}
	for _, dir := range Modules {
		top := filepath.Join(root, filepath.FromSlash(dir))
		err := filepath.WalkDir(top, func(name string, entry fs.DirEntry, err error) error {
			if err != nil {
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
			within, err := filepath.Rel(top, filepath.Dir(name))
			if err != nil {
				return err
			}
			if !reads(dir, filepath.ToSlash(within), strings.HasSuffix(base, "_test.go")) {
				return nil
			}
			relative, err := filepath.Rel(root, name)
			if err != nil {
				return err
			}
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			for _, each := range sleeps(file, imported(file)) {
				position := fset.PositionFor(each.at, false)
				each.Line, each.Column = position.Line, position.Column
				census[filepath.ToSlash(relative)] = append(census[filepath.ToSlash(relative)], each.Sleep)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return census, nil
}

// reads is whether the rule reads a file of the directory within (relative to its module's
// directory moduleDir, "." for the module's root): every _test.go file (test), and the non-test
// files of a test helper package of the Dispatch server tree.
func reads(moduleDir, within string, test bool) bool {
	if test {
		return true
	}
	dir := moduleDir
	if within != "." {
		dir += "/" + within
	}
	if !slices.ContainsFunc(serverTree, func(root string) bool { return dir == root || strings.HasPrefix(dir, root+"/") }) {
		return false
	}
	if _, named := HelperPackages[dir]; named {
		return true
	}
	return slices.ContainsFunc(strings.Split(within, "/"), func(element string) bool {
		return strings.HasSuffix(element, "test")
	})
}

// moduleOf answers the directory, relative to the repository root, of the module that holds the
// file at path (relative to the repository root), or "" for none.
func moduleOf(file string) string {
	module := ""
	for _, dir := range Modules {
		if strings.HasPrefix(file, dir+"/") && len(dir) > len(module) {
			module = dir
		}
	}
	return module
}

// found is a sleep while its file is read: its position in the file set, and the Sleep it becomes.
type found struct {
	at token.Pos
	Sleep
}

// referent answers the package path and the name of the function that expr, a name or a selector,
// parentheses aside, refers to; ok false for a reference to anything else and for any other
// expression.
type referent func(expr ast.Expr) (packagePath, name string, ok bool)

// imported reads the function a name or a selector of file refers to on its syntax alone: a
// selector whose left side is a name file imports a package under, or a bare name of time,
// testwait or synctest that a dot import of file brings in.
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
				if sleepCall(packagePath, function.Name) || timerReceive(packagePath, function.Name) || bubble(packagePath, function.Name) {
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

// bubble is whether the function name of package packagePath runs a function literal passed to it
// in a testing/synctest bubble: synctest.Test, and testwait.Bubble, which calls it.
func bubble(packagePath, name string) bool {
	return packagePath == "testing/synctest" && name == "Test" || packagePath == testwaitPackage && name == "Bubble"
}

// sleeps returns the real-clock sleeps of file in the order they are written, reading the function
// each name and selector refers to through referent: each sleep outside a function literal passed
// to a bubble.
func sleeps(file *ast.File, referent referent) []found {
	var all []found
	var bubbles []*ast.FuncLit
	cases := map[ast.Stmt]bool{}
	// called is each call's function, parentheses aside, and noValue each identifier that
	// valueless answers, so that a reference counts once, as a call or as a value, and a name
	// that refers to no value counts not at all.
	called := map[ast.Expr]bool{}
	noValue := map[*ast.Ident]bool{}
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
		packagePath, name, ok := referent(call.Fun)
		if !ok || !timerReceive(packagePath, name) {
			return "", false
		}
		return "<-time." + name, true
	}
	// value records expr, a name or a selector that no call calls, where it takes time.Sleep or
	// testwait.Pause as a value.
	value := func(expr ast.Expr) {
		if called[expr] {
			return
		}
		if packagePath, name, ok := referent(expr); ok && sleepCall(packagePath, name) {
			all = append(all, found{at: expr.Pos(), Sleep: Sleep{Form: path.Base(packagePath) + "." + name + " taken as a value"}})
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
			packagePath, name, ok := referent(node.Fun)
			if ok && sleepCall(packagePath, name) {
				all = append(all, found{at: node.Pos(), Sleep: Sleep{Form: path.Base(packagePath) + "." + name}})
			}
			if ok && bubble(packagePath, name) {
				for _, arg := range node.Args {
					if literal, isLiteral := ast.Unparen(arg).(*ast.FuncLit); isLiteral {
						bubbles = append(bubbles, literal)
					}
				}
			}
		case *ast.SelectorExpr:
			value(node)
		case *ast.Ident:
			if !noValue[node] {
				value(node)
			}
		case *ast.ExprStmt:
			if form, ok := receive(node.X); ok && !cases[node] {
				all = append(all, found{at: node.Pos(), Sleep: Sleep{Form: form}})
			}
		case *ast.AssignStmt:
			if len(node.Rhs) != 1 || cases[node] || slices.ContainsFunc(node.Lhs, isNotBlank) {
				break
			}
			if form, ok := receive(node.Rhs[0]); ok {
				all = append(all, found{at: node.Pos(), Sleep: Sleep{Form: form}})
			}
		}
		return true
	})
	return slices.DeleteFunc(all, func(each found) bool {
		return slices.ContainsFunc(bubbles, func(literal *ast.FuncLit) bool { return literal.Pos() <= each.at && each.at < literal.End() })
	})
}

// valueless answers the identifiers of node that refer to no function value: the name a
// declaration declares, a selector's selected name (the selector itself is the reference), a
// composite literal's key (a field's name, or a map's key, which no function value can be, since
// none is comparable) and a label.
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

// identifiers answers names as expressions.
func identifiers(names []*ast.Ident) []ast.Expr {
	exprs := make([]ast.Expr, len(names))
	for index, name := range names {
		exprs[index] = name
	}
	return exprs
}

// isNotBlank is whether expr is anything but the blank identifier.
func isNotBlank(expr ast.Expr) bool {
	ident, ok := expr.(*ast.Ident)
	return !ok || ident.Name != "_"
}
