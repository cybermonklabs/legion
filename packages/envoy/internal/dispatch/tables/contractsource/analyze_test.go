package contractsource

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestAnalyzeUnvisitedExecutionAndUnknownSQL(t *testing.T) {
	root, err := filepath.Abs("testdata/thin")
	if err != nil {
		t.Fatal(err)
	}
	inputs, err := ComputeInputs(root, "0123456789abcdef0123456789abcdef01234567", BuildSelection{GOOS: "linux", GOARCH: "amd64"})
	if err != nil {
		t.Fatal(err)
	}
	program, err := Load(context.Background(), root, inputs, "./...")
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := Analyze(program)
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
			if name == "unvisited" {
				want := []Dependency{{Table: "records", Columns: []string{"id", "owner_id"}}}
				if !reflect.DeepEqual(site.Dependencies, want) {
					t.Errorf("dependencies = %+v, want %+v", site.Dependencies, want)
				}
				if len(site.Unknown) == 0 {
					t.Errorf("unresolved receiver has no effective-execution obligation: %+v", site)
				}
			} else if len(site.Unknown) == 0 {
				t.Errorf("%s SQL has no explicit unknown: %+v", name, site)
			} else if name == "forward" && !strings.Contains(strings.Join(site.Unknown, "\n"), "parameter query") {
				t.Errorf("forwarded SQL loses its parameter witness: %v", site.Unknown)
			}
		})
	}
}

func TestAnalyzeFollowsImportedInitializer(t *testing.T) {
	root := writeFixtureModule(t, map[string]string{
		"go.mod": "module example.com/older\n\ngo 1.27\n",
		"entry/entry.go": `package entry
import _ "example.com/older/dependency"
`,
		"dependency/read.go": `package dependency
import "context"
var db interface { Exec(context.Context, string, ...any) error }
func init() { read() }
func read() { _ = db.Exec(nil, "select label from entries") }
`,
	})
	inputs, err := ComputeInputs(root, sampleRevision, BuildSelection{GOOS: "linux", GOARCH: "amd64", Patterns: []string{"./entry"}})
	if err != nil {
		t.Fatal(err)
	}
	program, err := Load(context.Background(), root, inputs, "./entry")
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := Analyze(program)
	if err != nil {
		t.Fatal(err)
	}
	for _, site := range manifest.Sites {
		if strings.HasSuffix(site.Location.Function, "dependency.read") {
			want := []Dependency{{Table: "entries", Columns: []string{"label"}}}
			if !reflect.DeepEqual(site.Dependencies, want) {
				t.Fatalf("imported execution dependencies = %+v; want %+v", site.Dependencies, want)
			}
			return
		}
	}
	t.Fatalf("imported initializer SQL omitted: sites=%+v unknown=%v", manifest.Sites, manifest.Unknown)
}
