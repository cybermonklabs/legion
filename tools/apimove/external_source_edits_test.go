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
	root, filename := runtimeEditsFixture(t, fixture)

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

func runtimeEditsFixture(t *testing.T, fixture string) (root, filename string) {
	t.Helper()
	module := filepath.Join(t.TempDir(), "packages", "envoy")
	writeCensusFixture(t, filepath.Join(module, "internal", "dispatch", "api"), censusFixtureFile, "")
	filename = filepath.Join(module, "cmd", "dispatchd", "merge_bot_runtime_test.go")
	if err := os.MkdirAll(filepath.Dir(filename), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filename, []byte(fixture), 0o644); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(module, "internal", "dispatch", "api"), filename
}

// A replacement names what its method leaves behind in core as the moved file does, and keeps the
// receiver, since the package that takes the method declares its own Server.
func TestRewriteRuntimeSourceEditsNamesWhatStaysInCore(t *testing.T) {
	t.Parallel()
	const source = `package core

type Server struct{ N int }

const Limit = 3

func (s *Server) logGap(head int) { _ = head + Limit }

func Elsewhere() {}
`
	const signature = "func (s *Server) logGap(head int) {"
	const path = "packages/envoy/internal/dispatch/api/core/results_ci.go"
	for _, tc := range []struct{ name, body, want, refusal string }{
		{"names what stays in core", ` if head == Limit { return };`, ` if head == core.Limit { return };`, ""},
		{"names a package that the file does not import", ` Elsewhere();`, "", "Elsewhere goes to core/documentkit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, fset := loadMoveFixture(t, "example.com/fixture/internal/dispatch/api/core", source)
			p.files[0].name = "results_ci.go"
			rw, err := newRewrite(p, fset, map[*decl]string{
				moveFixtureDecl(t, p, "Server"):        "core",
				moveFixtureDecl(t, p, "Server.logGap"): "core/checkkit",
				moveFixtureDecl(t, p, "Limit"):         "core",
				moveFixtureDecl(t, p, "Elsewhere"):     "core/documentkit",
			})
			if err != nil {
				t.Fatal(err)
			}
			root, filename := runtimeEditsFixture(t, `package main

type runtimeMutation struct{ File, Old, New string }

var controls = []runtimeMutation{{"`+path+`", "`+signature+`", "`+signature+tc.body+`"}}
`)

			out, err := rw.prepare(root)
			if tc.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), tc.refusal) {
					t.Fatalf("prepare error = %v, want %q", err, tc.refusal)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			want := `{"packages/envoy/internal/dispatch/api/core/checkkit/results_ci.go", "` + signature + `", "` + signature + tc.want + `"}`
			if got := string(out[filename]); !strings.Contains(got, want) {
				t.Errorf("rewritten fixture is missing %s\n%s", want, got)
			}
		})
	}
}
