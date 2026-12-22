package testwait

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// goModules are the Go modules whose sources the check reads, as directories from the repository's
// root. Each is walked whole, testdata included, since Bazel can compile a file there (hang_test
// does), but for node_modules and hidden directories, which hold none of its Go files;
// packages/envoy/infra, a module of its own, is under packages/envoy's walk and counted apart.
var goModules = []string{"packages/daemon", "packages/envoy", "packages/envoy/infra", "tools"}

// allowedRuns are the uses of (*testing.M).Run the check allows, each by its file and the function
// that holds it, with why. Each must be found, so an entry that went stale fails, and the testdata
// entries prove the walk reads testdata.
var allowedRuns = map[string]struct{ function, why string }{
	"packages/envoy/testwait/run.go":                                                                    {"Run", "the one call every TestMain reaches"},
	"packages/envoy/testwait/testdata/hang/hang_test.go":                                                {"TestMain", "alarm.test.sh's control, a TestMain written as before testwait.Run"},
	"packages/envoy/internal/dispatch/specgraph/testdata/gotest/cached/cases/mainline/mainline_test.go": {"TestMain", "a module of its own that specgraph's tests run with go test, outside deadline.sh"},
	"packages/envoy/internal/dispatch/specgraph/testdata/gotest/cases/latepanic/latepanic_test.go":      {"TestMain", "a module of its own that specgraph's tests run with go test, outside deadline.sh"},
	"tools/bazelci/cmd/ci-size/main_test.go":                                                            {"TestMain", "ci-size_test is a plain go_test, outside deadline.sh"},
}

// Every TestMain of the repository's Go modules runs its tests through testwait.Run (Run, or its
// module's delegate), so go test's alarm rings by the end of bazel/sh/deadline.sh's budget: no
// file of the daemon, Envoy, Envoy's infra or the tools module names (*testing.M).Run, called
// (m.Run(), (m).Run(), (*testing.M).Run(m)) or as a value (m.Run handed to a helper), but those
// allowedRuns names. A TestMain may hand m itself to a helper (testnats.Main(m)), whose own file
// the check reads too. A failure names each site's file, line and column.
//
// The check reads syntax alone, so it runs in seconds with no build: a site is a selector .Run on
// an identifier that the file declares with type *testing.M, a parameter or a variable, or on the
// type *testing.M itself, testing being the file's name for package "testing". It cannot see an
// aliased *testing.M: an identifier whose type the file does not spell, such as a copy made with :=
// (n := m; n.Run()), a package variable declared in another file, or a type alias of testing.M.
// That case is accepted: no TestMain of the repository writes one, and the check would need the
// type checker, and so a build of every module, to see it. A testdata file that does not parse is
// a fixture of broken Go, which nothing compiles, and is skipped; any other file that does not
// parse fails the check.
//
// Its target's data are each module's Go files (each :gofmt_files), the files it reads, so its
// cached result holds until one of them changes. It fails, naming the module, where a module gives
// it no file, and where it does not find each of allowedRuns, so a walk that read nothing cannot
// pass.
func TestEveryTestMainRunsItsTestsThroughRun(t *testing.T) {
	root := repositoryRoot(t)
	files := map[string]int{}
	seen := map[string]bool{}
	for _, module := range []string{"packages/daemon", "packages/envoy", "tools"} {
		err := filepath.WalkDir(filepath.Join(root, module), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			name := entry.Name()
			if entry.IsDir() {
				if path != filepath.Join(root, module) && (name == "node_modules" || strings.HasPrefix(name, ".")) {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(name, ".go") {
				return nil
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			files[moduleOf(rel)]++
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			sites, err := runSites(rel, src)
			if err != nil {
				if strings.Contains("/"+rel, "/testdata/") {
					return nil
				}
				return err
			}
			for _, site := range sites {
				if allowed, ok := allowedRuns[rel]; ok && site.function == allowed.function {
					seen[rel] = true
					continue
				}
				t.Errorf("%s: %s", site.position, refusal)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("read %s: %v", module, err)
		}
	}
	for _, module := range goModules {
		if files[module] == 0 {
			t.Errorf("the check read no Go file of %s under %s, so it read none of that module's TestMains", module, root)
		}
	}
	for path, allowed := range allowedRuns {
		if !seen[path] {
			t.Errorf("the check found no use of m.Run in %s in %s (%s), which allowedRuns allows: it read too little, or the entry went stale", allowed.function, path, allowed.why)
		}
	}
}

// refusal is what the check says of a site.
const refusal = "the tests run through (*testing.M).Run outside testwait.Run, so go test's alarm can ring after bazel/sh/deadline.sh's TERM and a test that hangs prints no stacks: write testwait.Run(m), or func() int { return testwait.Run(m) } where a helper takes the function"

// The check refuses a direct m.Run(), one on a parenthesized m, the method expression
// (*testing.M).Run, and an m.Run handed to a helper, as a value, also under another name for
// package testing, and passes the forms the codemod wrote and a TestMain that hands m itself to a
// helper. A Run method of another type is no site.
func TestTheRunCheckSeesWhatItRefuses(t *testing.T) {
	for _, tc := range []struct {
		name, imports, body string
		want                []string
	}{
		{name: "a direct m.Run()", body: "\tos.Exit(m.Run())\n", want: []string{"main_test.go:10:10"}},
		{name: "m.Run handed to an unknown helper", body: "\tos.Exit(helper.Main(\"x\", m.Run))\n", want: []string{"main_test.go:10:27"}},
		{name: "m.Run taken as a value", body: "\trun := m.Run\n\tos.Exit(run())\n", want: []string{"main_test.go:10:9"}},
		{name: "m.Run in a closure", body: "\tos.Exit(helper.Run(func() int { return m.Run() }))\n", want: []string{"main_test.go:10:41"}},
		{name: "testing under another name", imports: "\ttt \"testing\"\n", body: "\tos.Exit(m.Run())\n", want: []string{"main_test.go:10:10"}},
		{name: "m.Run on a parenthesized m", body: "\tos.Exit((m).Run())\n", want: []string{"main_test.go:10:10"}},
		{name: "the method expression (*testing.M).Run", body: "\tos.Exit((*testing.M).Run(m))\n", want: []string{"main_test.go:10:10"}},
		{name: "testwait.Run(m)", body: "\tos.Exit(testwait.Run(m))\n"},
		{name: "a closure of testwait.Run", body: "\tos.Exit(helper.Main(\"x\", func() int { return testwait.Run(m) }))\n"},
		{name: "m handed to a helper", body: "\tos.Exit(helper.Main(m))\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			imports := tc.imports
			mType := "*tt.M"
			if imports == "" {
				imports = "\t\"testing\"\n"
				mType = "*testing.M"
			}
			src := "package main_test\n\nimport (\n\t\"os\"\n" + imports + ")\n\n// TestMain runs the tests.\nfunc TestMain(m " + mType + ") {\n" + tc.body + "}\n"
			sites, err := runSites("main_test.go", []byte(src))
			if err != nil {
				t.Fatalf("read the case's source: %v\n%s", err, src)
			}
			var got []string
			for _, site := range sites {
				got = append(got, site.position)
			}
			if fmt.Sprint(got) != fmt.Sprint(tc.want) {
				t.Fatalf("the check found %q, want %q in:\n%s", got, tc.want, src)
			}
		})
	}
	src := "package runner\n\nimport \"testing\"\n\ntype runner struct{}\n\nfunc (runner) Run() int { return 0 }\n\nfunc main(m runner, _ *testing.T) int { return m.Run() }\n"
	if sites, err := runSites("runner.go", []byte(src)); err != nil || len(sites) != 0 {
		t.Fatalf("the check found %v (err %v) in a Run of another type, want none", sites, err)
	}
}

// site is one place a file names (*testing.M).Run: "<path>:<line>:<column>" of the selector, and
// the name of the function declaration that holds it, "" at the file's top level.
type site struct {
	position, function string
}

// runSites is each site in the Go file src, read under path: each selector .Run on an
// identifier the file declares as *testing.M (go/parser's resolution of a parameter or a
// variable), in parentheses or not ((m).Run()), and each method expression (*testing.M).Run,
// testing being the file's name for package "testing".
func runSites(path string, src []byte) ([]site, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, 0)
	if err != nil {
		return nil, err
	}
	testing := ""
	for _, spec := range file.Imports {
		if importPath, _ := strconv.Unquote(spec.Path.Value); importPath == "testing" {
			testing = "testing"
			if spec.Name != nil {
				testing = spec.Name.Name
			}
		}
	}
	if testing == "" {
		return nil, nil
	}
	var sites []site
	for _, declaration := range file.Decls {
		function := ""
		if fn, ok := declaration.(*ast.FuncDecl); ok && fn.Recv == nil {
			function = fn.Name.Name
		}
		ast.Inspect(declaration, func(node ast.Node) bool {
			selector, ok := node.(*ast.SelectorExpr)
			if !ok || selector.Sel.Name != "Run" {
				return true
			}
			if isTestingMRun(selector.X, testing) {
				sites = append(sites, site{position: fset.Position(selector.Pos()).String(), function: function})
			}
			return true
		})
	}
	return sites, nil
}

// isTestingMRun reports whether x, the operand of a selector .Run, names (*testing.M).Run: an
// identifier declared as *testing.M, or the type *testing.M itself, a method expression, each in
// any number of parentheses.
func isTestingMRun(x ast.Expr, testing string) bool {
	for {
		paren, ok := x.(*ast.ParenExpr)
		if !ok {
			break
		}
		x = paren.X
	}
	switch operand := x.(type) {
	case *ast.Ident:
		return declaredTestingM(operand, testing)
	case *ast.StarExpr:
		return isTestingM(operand.X, testing)
	}
	return false
}

// isTestingM reports whether typ spells the type <testing>.M.
func isTestingM(typ ast.Expr, testing string) bool {
	named, ok := typ.(*ast.SelectorExpr)
	if !ok || named.Sel.Name != "M" {
		return false
	}
	pkg, ok := named.X.(*ast.Ident)
	return ok && pkg.Name == testing
}

// declaredTestingM reports whether ident resolves to a parameter or a variable that its file
// declares with type *<testing>.M.
func declaredTestingM(ident *ast.Ident, testing string) bool {
	if ident.Obj == nil || ident.Obj.Kind != ast.Var {
		return false
	}
	var declared ast.Expr
	switch declaration := ident.Obj.Decl.(type) {
	case *ast.Field:
		declared = declaration.Type
	case *ast.ValueSpec:
		declared = declaration.Type
	default:
		return false
	}
	star, ok := declared.(*ast.StarExpr)
	return ok && isTestingM(star.X, testing)
}

// moduleOf is the module of goModules whose directory holds rel, the longest that does.
func moduleOf(rel string) string {
	best := ""
	for _, module := range goModules {
		if strings.HasPrefix(rel, module+"/") && len(module) > len(best) {
			best = module
		}
	}
	return best
}

// repositoryRoot is the directory the module directories are read from: under Bazel, the main
// repository's tree of the test's runfiles (TEST_SRCDIR), which holds the target's data; under go
// test, the checkout, the nearest directory above the working directory that holds go.work.
func repositoryRoot(t *testing.T) string {
	t.Helper()
	if srcdir := os.Getenv("TEST_SRCDIR"); srcdir != "" {
		return filepath.Join(srcdir, "_main")
	}
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("read the working directory: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.work")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.work above the working directory, and TEST_SRCDIR is unset")
		}
		dir = parent
	}
}
