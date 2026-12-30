package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRewriteRuntimeSourceEdits(t *testing.T) {
	t.Parallel()
	const source = `package api

type server struct {
	deps struct { Store struct { Pool int } }
}

func (s *server) read() int {
	var proved []int
	return len(proved) + s.deps.Store.Pool
}

func ReadCI() {}

func keep() int { return 17 }
`
	const fixture = `package main

type runtimeMutation struct{ File, Old, New string }

const runtimeResultsCI = "packages/envoy/internal/dispatch/api/results_ci.go"
const runtimeBot = "packages/envoy/internal/dispatch/mergebot/"
const extra = "1"

var controls = []runtimeMutation{
	{runtimeResultsCI, "var proved []int", "var proved []int\n\t_ = s.deps.Store.Pool + " + extra},
	{"packages/envoy/internal/dispatch/api/results_ci.go", "return len(proved) + s.deps.Store.Pool", "return s.deps.Store.Pool"},
	{"packages/envoy/internal/dispatch/api/results_ci.go", "return 17", "return 18"},
	{runtimeBot + "bot.go", "s.deps.Store.Pool", "s.deps.Store.Pool + 1"},
}
`
	p, fset := loadMoveFixture(t, "example.com/fixture/internal/dispatch/api", source)
	p.files[0].name = "results_ci.go"
	dest := map[*decl]string{
		moveFixtureDecl(t, p, "server"):      "core",
		moveFixtureDecl(t, p, "server.read"): "core",
		moveFixtureDecl(t, p, "ReadCI"):      "core",
		moveFixtureDecl(t, p, "keep"):        "api",
	}
	rw, err := newRewrite(p, fset, dest)
	if err != nil {
		t.Fatal(err)
	}
	module := filepath.Join(t.TempDir(), "packages", "envoy")
	root := filepath.Join(module, "internal", "dispatch", "api")
	filename := filepath.Join(module, "cmd", "dispatch", "merge_bot_runtime_test.go")
	if err := os.MkdirAll(filepath.Dir(filename), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filename, []byte(fixture), 0o644); err != nil {
		t.Fatal(err)
	}

	out, err := rw.prepare(root)
	if err != nil {
		t.Fatal(err)
	}
	got := string(out[filename])
	for _, want := range []string{
		`const runtimeResultsCI = "packages/envoy/internal/dispatch/api/core/results_ci.go"`,
		`{runtimeResultsCI, "var proved []int", "var proved []int\n\t_ = s.Deps.Store.Pool + " + extra}`,
		`{"packages/envoy/internal/dispatch/api/core/results_ci.go", "return len(proved) + s.Deps.Store.Pool", "return s.Deps.Store.Pool"}`,
		`{"packages/envoy/internal/dispatch/api/results_ci.go", "return 17", "return 18"}`,
		`{runtimeBot + "bot.go", "s.deps.Store.Pool", "s.deps.Store.Pool + 1"}`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("rewritten fixture is missing %s\n%s", want, got)
		}
	}

	for _, tc := range []struct {
		name, anchor, diagnostic string
	}{
		{"missing anchor", "no such expression", "occurs 0 times"},
		{"ambiguous anchor", "return ", "occurs 2 times"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			broken := strings.Replace(fixture, `runtimeResultsCI, "var proved []int"`, `runtimeResultsCI, "`+tc.anchor+`"`, 1)
			if err := os.WriteFile(filename, []byte(broken), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := rw.prepare(root)
			if err == nil || !strings.Contains(err.Error(), tc.diagnostic) ||
				!strings.Contains(err.Error(), "packages/envoy/internal/dispatch/api/results_ci.go") ||
				!strings.Contains(err.Error(), "packages/envoy/internal/dispatch/api/core/results_ci.go") {
				t.Fatalf("prepare error = %v, want %s and both source paths", err, tc.diagnostic)
			}
		})
	}
}

func TestRewriteRuntimeSourceEditFollowingCoreDeclaration(t *testing.T) {
	const source = "package core\nfunc ReadCI() int { return 47 }\n"
	const fixture = `package main
type runtimeMutation struct{ File, Old, New string }
var controls = []runtimeMutation{
	{"packages/envoy/internal/dispatch/api/core/results_ci.go", "return 47", "return 48"},
}
`
	p, fset := loadMoveFixture(t, "example.com/fixture/internal/dispatch/api/core", source)
	p.files[0].name = "results_ci.go"
	rw, err := newRewrite(p, fset, map[*decl]string{p.decls[0]: "core/checks"})
	if err != nil {
		t.Fatal(err)
	}
	api := censusFixtureRoot(t)
	moduleDir := filepath.Join(api, "..", "..", "..")
	core := filepath.Join(api, "core")
	filename := writeCensusFixture(t, moduleDir, "cmd/dispatch/merge_bot_runtime_test.go", fixture)
	out := fileChanges{
		filepath.Join(core, "results_ci.go"):           nil,
		filepath.Join(core, "checks", "results_ci.go"): []byte(strings.Replace(source, "package core", "package checks", 1)),
	}
	if err := rw.rewriteRuntimeSourceEdits(core, moduleDir, out); err != nil {
		t.Fatal(err)
	}
	if got := string(out[filename]); !strings.Contains(got, `"packages/envoy/internal/dispatch/api/core/checks/results_ci.go", "return 47", "return 48"`) {
		t.Fatalf("rewritten fixture = %q, want the nested path and the original mutation", got)
	}
}
