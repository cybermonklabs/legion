package contractsource

import (
	"context"
	"slices"
	"testing"
)

func TestAnalyzeRequiresEffectiveExecutorEvidence(t *testing.T) {
	root := writeFixtureModule(t, map[string]string{
		"go.mod": "module example.com/execution\n\ngo 1.27\n",
		"read.go": `package execution
import "context"
type Executor interface { Exec(context.Context, string, ...any) error }
func Read(db Executor) error { return db.Exec(nil, "select id from entries") }
`,
	})
	inputs, err := ComputeInputs(root, sampleRevision, BuildSelection{GOOS: "linux", GOARCH: "amd64"})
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
	for _, site := range manifest.Sites {
		if site.Location.Function != "example.com/execution.Read" {
			continue
		}
		if !slices.ContainsFunc(site.Dependencies, func(d Dependency) bool {
			return d.Table == "entries" && slices.Contains(d.Columns, "id")
		}) {
			t.Fatalf("unresolved receiver lost the supplied SQL dependency: %+v", site)
		}
		if len(site.Unknown) == 0 {
			t.Fatalf("unresolved receiver was accepted as executing its argument unchanged: %+v", site)
		}
		return
	}
	t.Fatal("interface execution disappeared from analysis")
}
