package contractsource

import (
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

var thinFixture = sync.OnceValues(func() (*Program, error) {
	root := filepath.Join(fixtureRoot, "thin")
	if err := copyFixtureTree("testdata/thin", root); err != nil {
		return nil, err
	}
	if err := writeFixtureFiles(root, map[string]string{
		"execution/read.go": `package execution
import "context"
type Executor interface { Exec(context.Context, string, ...any) error }
func Read(db Executor) error { return db.Exec(nil, "select id from entries") }
`,
		"captured/read.go": `package captured
import "context"
type Executor interface { Exec(context.Context, string, ...any) error }
func captured(db Executor) error {
	exec := db.Exec
	callback := func() error { return exec(nil, "select id from entries") }
	return callback()
}
func escaped(db Executor) func(context.Context, string, ...any) error {
	exec := db.Exec
	_ = func() error { return exec(nil, "select id from entries") }
	return exec
}
func escapedInClosure(db Executor) func() func(context.Context, string, ...any) error {
	exec := db.Exec
	return func() func(context.Context, string, ...any) error { return exec }
}
`,
		"accounting/main.go": `package main
import "context"
type Executor interface { Exec(context.Context, string, ...any) error }
func read(db Executor) { db.Exec(nil, "select 1") }
func empty() {}
func main() { empty() }
`,
		"entry/entry.go": `package entry
import _ "example.com/contractsource/thin/dependency"
`,
		"dependency/read.go": `package dependency
import "context"
var db interface { Exec(context.Context, string, ...any) error }
func init() { read() }
func read() { _ = db.Exec(nil, "select label from entries") }
`,
	}); err != nil {
		return nil, err
	}
	return loadFixtureProgram(root, ".", "./execution", "./captured", "./accounting", "./entry")
})

func thinProgram(t *testing.T) *Program {
	t.Helper()
	program, err := thinFixture()
	if err != nil {
		t.Fatal(err)
	}
	return program
}

func TestAnalyzeUnvisitedExecutionAndUnknownSQL(t *testing.T) {
	manifest, err := Analyze(thinProgram(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"unvisited", "dynamic", "explain", "forward"} {
		t.Run(name, func(t *testing.T) {
			var sites []Site
			for _, site := range manifest.Sites {
				if strings.HasSuffix(site.Location.Function, "."+name) {
					sites = append(sites, site)
				}
			}
			if len(sites) != 1 {
				t.Fatalf("execution sites = %v, want one site for %s", sites, name)
			}
			site := sites[0]
			if site.Location.File != "queries.go" || site.Location.Line == 0 {
				t.Errorf("location = %+v, want queries.go and a source line", site.Location)
			}
			if len(site.Unknown) == 0 {
				t.Errorf("%s has no explicit unknown for arbitrary Executor: %+v", name, site)
			}
			switch name {
			case "unvisited":
				want := "SELECT id FROM public.records WHERE owner_id = $1"
				if !slices.Contains(site.Statements, want) {
					t.Errorf("statements = %v, want %q", site.Statements, want)
				}
			case "dynamic":
				if len(site.Statements) != 0 || len(site.Dependencies) != 0 {
					t.Errorf("unbound caller SQL acquired resolved facts: statements=%v dependencies=%v", site.Statements, site.Dependencies)
				}
			case "explain":
				want := "EXPLAIN SELECT id FROM records"
				if !slices.Contains(site.Statements, want) {
					t.Errorf("statements = %v, want %q", site.Statements, want)
				}
			case "forward":
				want := "SELECT id FROM records"
				if !slices.Contains(site.Statements, want) {
					t.Errorf("forwarded SQL lost caller statement %q: statements=%v unknown=%v", want, site.Statements, site.Unknown)
				}
			}
		})
	}
}

func TestAnalyzeFollowsImportedInitializer(t *testing.T) {
	manifest, err := Analyze(thinProgram(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, site := range manifest.Sites {
		if strings.HasSuffix(site.Location.Function, "dependency.read") {
			if !slices.Contains(site.Statements, "select label from entries") {
				t.Fatalf("imported execution statements = %+v; want select label from entries", site.Statements)
			}
			return
		}
	}
	t.Fatalf("imported initializer SQL omitted: sites=%+v unknown=%v", manifest.Sites, manifest.Unknown)
}
