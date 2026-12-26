package main

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const (
	runPath    = "example.com/legion/run"
	reportPath = "example.com/legion/report"
)

// rawLine is one line of the file a recorded run writes.
type rawLine struct {
	Kind    string   `json:"kind"`
	Base    uint64   `json:"base"`
	Path    string   `json:"path"`
	Skipped int      `json:"skipped"`
	Decls   []string `json:"decls"`
	Parts   []string `json:"parts"`
	Result  string   `json:"result"`
	IDs     string   `json:"ids"`
}

func copyInto(t *testing.T, dir, from string) {
	t.Helper()
	entries, err := os.ReadDir(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(from, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, entry.Name()), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// fixtureModule is a module that holds the rewritten fixtures and the hooks they call, which are the
// sources of rechook and rectest as they stand.
func fixtureModule(t *testing.T) string {
	t.Helper()
	module := t.TempDir()
	hooks := filepath.Join(module, "hooks", "reusego", "rechook")
	copyInto(t, hooks, filepath.Join("..", "rechook"))
	copyInto(t, filepath.Join(hooks, "rectest"), filepath.Join("..", "rechook", "rectest"))
	write(t, filepath.Join(module, "hooks"), "go.mod", "module github.com/sjawhar/legion/tools\n\ngo 1.27\n")
	write(t, module, "go.mod", "module example.com/legion\n\ngo 1.27\n\nrequire github.com/sjawhar/legion/tools v0.0.0\n\nreplace github.com/sjawhar/legion/tools => ./hooks\n")

	out := filepath.Join(module, "run")
	library := Options{ImportPath: runPath, Var: "lib", Out: out, Files: []string{
		filepath.Join("testdata", "run", "literals.go"),
		filepath.Join("testdata", "run", "run.go"),
		filepath.Join("testdata", "run", "worker.go"),
	}}
	test := Options{ImportPath: runPath, Var: "test", Out: out, External: true, Files: []string{
		filepath.Join("testdata", "run", "literals_test.go"),
		filepath.Join("testdata", "run", "run_test.go"),
		filepath.Join("testdata", "run", "run_x_test.go"),
		filepath.Join("testdata", "run", "worker_test.go"),
	}}
	reported := filepath.Join(module, "report")
	report := Options{ImportPath: reportPath, Var: "lib", Out: reported, Files: []string{filepath.Join("testdata", "report", "report.go")}}
	reportTest := Options{ImportPath: reportPath, Var: "test", Out: reported, External: true, Files: []string{filepath.Join("testdata", "report", "report_test.go")}}
	for _, o := range []Options{library, test, report, reportTest} {
		if err := Rewrite(o); err != nil {
			t.Fatalf("Rewrite -var %s: %v", o.Var, err)
		}
	}
	return module
}

func decodeIDs(t *testing.T, encoded string) []uint64 {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	var ids []uint64
	at := uint64(0)
	for len(data) > 0 {
		delta, read := binary.Uvarint(data)
		if read <= 0 {
			t.Fatalf("%q does not decode", encoded)
		}
		data = data[read:]
		if len(ids) == 0 {
			at = delta
		} else {
			at += delta
		}
		ids = append(ids, at)
	}
	return ids
}

// recorded reads the raw files of one run: what each test executed, what each test's result was,
// what ran under no test, and how many declarations of each package carry no mark.
func recorded(t *testing.T, dir string) (map[string][]string, map[string]string, []string, map[string]int) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("the run wrote no raw file: %v", err)
	}
	names := map[uint64]string{}
	tests, results, holes := map[string][]string{}, map[string]string{}, map[string]int{}
	var unattributed []string
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			var raw rawLine
			if err := json.Unmarshal([]byte(line), &raw); err != nil {
				t.Fatalf("%s: %v", line, err)
			}
			switch raw.Kind {
			case "pkg":
				holes[raw.Path] += raw.Skipped
				for i, id := range raw.Decls {
					names[raw.Base+uint64(i)] = id
				}
			case "test", "unattributed":
				var ids []string
				for _, index := range decodeIDs(t, raw.IDs) {
					id, ok := names[index]
					if !ok {
						t.Fatalf("index %d is in no package's table", index)
					}
					ids = append(ids, id)
				}
				slices.Sort(ids)
				if raw.Kind == "unattributed" {
					unattributed = append(unattributed, ids...)
					continue
				}
				name := strings.Join(raw.Parts, "/")
				tests[name] = append(tests[name], ids...)
				results[name] = raw.Result
			}
		}
	}
	for name := range tests {
		slices.Sort(tests[name])
	}
	slices.Sort(unattributed)
	return tests, results, slices.Compact(unattributed), holes
}

// goTool runs the go command in a module, with the raw directory a run records into or none.
func goTool(t *testing.T, module, raw string, args ...string) ([]byte, error) {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("no go on PATH (rewrite's build test names the go tool, which with-tools.sh puts on PATH): %v", err)
	}
	cmd := exec.CommandContext(t.Context(), goBin, args...)
	cmd.Dir = module
	cmd.Env = append(os.Environ(),
		"GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off", "GOWORK=off", "GOFLAGS=-mod=mod",
		"LEGION_RECORD_RAW="+raw)
	return cmd.CombinedOutput()
}

// The rewriter marks the body of each function declaration and of each function literal. Those are
// all the code there is while no other node of go/ast holds a statement and is none itself, which a
// release of Go can change.
func TestOnlyAFunctionAndALiteralHoldStatementsAndAreNone(t *testing.T) {
	root, err := goTool(t, t.TempDir(), "", "env", "GOROOT")
	if err != nil {
		t.Fatalf("go env GOROOT: %v\n%s", err, root)
	}
	nodes, err := parser.ParseFile(token.NewFileSet(), filepath.Join(strings.TrimSpace(string(root)), "src", "go", "ast", "ast.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	statement, structs := map[string]bool{"Stmt": true}, map[string]*ast.StructType{}
	for _, d := range nodes.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Name.Name == "stmtNode" {
				statement[receiverName(d.Recv)] = true
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				if spec, ok := spec.(*ast.TypeSpec); ok {
					if held, ok := spec.Type.(*ast.StructType); ok {
						structs[spec.Name.Name] = held
					}
				}
			}
		}
	}
	var holders []string
	for name, held := range structs {
		holds := false
		ast.Inspect(held, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && statement[id.Name] {
				holds = true
			}
			return true
		})
		if holds && !statement[name] {
			holders = append(holders, name)
		}
	}
	slices.Sort(holders)
	if want := []string{"FuncDecl", "FuncLit"}; !slices.Equal(holders, want) {
		t.Fatalf("the nodes that hold a statement and are none are %q, and the rewriter marks %q", holders, want)
	}
}

var elapsed = regexp.MustCompile(`\d+\.\d+s\b`)

func TestARecordedRunReportsWhatTheSourcesAsWrittenReport(t *testing.T) {
	plain := t.TempDir()
	write(t, plain, "go.mod", "module example.com/legion\n\ngo 1.27\n")
	if err := os.CopyFS(filepath.Join(plain, "report"), os.DirFS(filepath.Join("testdata", "report"))); err != nil {
		t.Fatal(err)
	}
	module, raw := fixtureModule(t), filepath.Join(t.TempDir(), "raw")

	report := func(module, raw string) (string, int) {
		out, err := goTool(t, module, raw, "test", "-count=1", "-v", "./report")
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatalf("a run of the fixture, which holds failing tests, ends with %v:\n%s", err, out)
		}
		return elapsed.ReplaceAllString(string(out), "ELAPSED"), exit.ExitCode()
	}
	want, status := report(plain, "")
	if sites := strings.Count(want, " report_test.go:"); sites == 0 || !strings.Contains(want, "--- FAIL: TestEach/two ") {
		t.Fatalf("the sources as written name %d lines and do not run to their end:\n%s", sites, want)
	}
	for name, raw := range map[string]string{"recorded": raw, "rewritten and not recorded": ""} {
		if got, exit := report(module, raw); got != want || exit != status {
			t.Errorf("%s, the fixture exits %d and reports\n%s\nand as written it exits %d and reports\n%s", name, exit, got, status, want)
		}
	}
	if tests, _, _, _ := recorded(t, raw); len(tests["TestEach/two"]) == 0 {
		t.Errorf("the run that is compared as recorded holds no record of TestEach/two: %v", tests)
	}
}

func TestTheRewrittenFixtureBuildsRunsAndRecordsWhatItExecuted(t *testing.T) {
	module := fixtureModule(t)
	raw := filepath.Join(t.TempDir(), "raw")
	out, err := goTool(t, module, raw, "test", "-count=1", "./run")
	if err != nil {
		t.Fatalf("the rewritten fixture does not build or does not pass: %v\n%s", err, out)
	}

	tests, results, unattributed, holes := recorded(t, raw)
	want := map[string][]string{
		"TestValue":      {runPath + ".(Counter).Value", runPath + ".New", runPath + ".TestValue"},
		"TestTable":      {runPath + ".(Counter).Add", runPath + ".(Counter).Value", runPath + ".New", runPath + ".TestTable"},
		"TestTable/one":  {runPath + ".(Counter).Add", runPath + ".(Counter).Value", runPath + ".New", runPath + ".TestTable"},
		"TestTable/two":  {runPath + ".(Counter).Add", runPath + ".(Counter).Value", runPath + ".New", runPath + ".TestTable"},
		"TestRefused":    {runPath + ".TestRefused"},
		"TestMapped":     {runPath + ".Map", runPath + "_test.TestMapped", runPath + "_test.each"},
		"TestMapped/one": {runPath + ".Map", runPath + "_test.TestMapped", runPath + "_test.each"},
		"TestOrder":      {runPath + ".Order", runPath + ".Started", runPath + "_test.TestOrder"},
		"TestStartsWorkers": {
			runPath + ".(Looper).Do", runPath + ".(Looper).call", runPath + ".(Looper).loop", runPath + ".(Looper).unlabelled",
			runPath + ".Finished", runPath + ".StartCaller", runPath + ".StartLooper", runPath + ".StartUnlabelled",
			runPath + ".TestStartsWorkers", runPath + ".called", runPath + ".finished",
		},
		"TestSharesWorkers": {runPath + ".(Looper).Do", runPath + ".TestSharesWorkers"},

		"TestLiteral":                      {runPath + ".Handler", runPath + ".TestLiteral", runPath + ".want"},
		"TestLiteralInALiteral":            {runPath + ".Handlers", runPath + ".TestLiteralInALiteral", runPath + ".want"},
		"TestLiteralOfTheSecondOfTwo":      {runPath + ".TestLiteralOfTheSecondOfTwo", runPath + ".first", runPath + ".second", runPath + ".want"},
		"TestLiteralOfTheSecondOfTwoAlone": {runPath + ".TestLiteralOfTheSecondOfTwoAlone", runPath + ".second", runPath + ".want"},
		"TestLiteralOfOneCallForTwo":       {runPath + ".TestLiteralOfOneCallForTwo", runPath + ".paired", runPath + ".want"},
		"TestLiteralOfABlankVariable":      {runPath + ".TestLiteralOfABlankVariable", runPath + "._#literals.go#0", runPath + ".want"},
		"TestInstalls":                     {runPath + ".Install", runPath + ".TestInstalls"},
		"TestRunsWhatAnotherTestInstalled": {runPath + ".Install", runPath + ".Installed", runPath + ".TestRunsWhatAnotherTestInstalled", runPath + ".want"},
	}
	for name, ids := range want {
		if got := tests[name]; !slices.Equal(got, ids) {
			t.Errorf("%s recorded\n%v\nand not\n%v", name, got, ids)
		}
		if results[name] != "pass" {
			t.Errorf("%s is recorded as %q", name, results[name])
		}
	}
	for name := range tests {
		if _, known := want[name]; !known {
			t.Errorf("%s has a record, and the fixture holds no such test", name)
		}
	}
	for _, id := range []string{runPath + ".init#run.go#0", runPath + ".New", runPath + ".(Counter).Value"} {
		if !slices.Contains(unattributed, id) {
			t.Errorf("%s ran before any test and is not in %v", id, unattributed)
		}
	}
	// The workers of TestStartsWorkers serve TestSharesWorkers after their own test has ended. What
	// they are still running then, and what they enter later, count for every test; what the first
	// test's goroutines had left does not.
	for id, counts := range map[string]bool{
		runPath + ".(Looper).loop":       true,
		runPath + ".(Looper).unlabelled": true,
		runPath + ".(Looper).call":       true,
		runPath + ".called":              true,
		runPath + ".finished":            false,
		runPath + ".Finished":            false,
		runPath + ".StartLooper":         false,
	} {
		if slices.Contains(unattributed, id) != counts {
			t.Errorf("%s counts for every test: %t, want %t", id, !counts, counts)
		}
	}
	// Tight carries //go:nosplit, so the rewriter leaves it without a mark, and TestRefused runs it:
	// no record of the run names it, and only the package's count says that a record can name less
	// than its test ran.
	for _, id := range []string{runPath + ".Tight", runPath + "._#run.go#0"} {
		if slices.Contains(unattributed, id) {
			t.Errorf("%s carries no mark and is recorded", id)
		}
		for name, ids := range tests {
			if slices.Contains(ids, id) {
				t.Errorf("%s carries no mark and is in the record of %s", id, name)
			}
		}
	}
	if holes[runPath] != 1 {
		t.Errorf("the line of %s reports %d declarations with no mark, and Tight is the one", runPath, holes[runPath])
	}
	if holes[runPath+"_test"] != 0 {
		t.Errorf("the line of %s_test reports %d declarations with no mark, and it has none", runPath, holes[runPath+"_test"])
	}
}
