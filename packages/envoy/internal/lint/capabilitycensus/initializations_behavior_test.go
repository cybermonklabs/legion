package capabilitycensus

import (
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

func TestInitializedCollectionSuppliesUnconditionalDependencyPin(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/initbehavior"
	dir, cleanup, err := analysistest.WriteFiles(map[string]string{path + "/initialization.go": `package initbehavior
import "strings"
var values []string
var early = strings.Join(values, ",")
func init() { values = []string{"one"} }
func normal() string { return strings.Join(values, ",") }
`})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	var code *builtCode
	analyzer := &analysis.Analyzer{Name: "initbehavior", Doc: "checks phase-independent collection pins", Requires: []*analysis.Analyzer{program.Analyzer}, Run: func(pass *analysis.Pass) (any, error) {
		code = newBuiltCode(pass.ResultOf[program.Analyzer].(*program.Result).Program())
		return nil, nil
	}}
	analysistest.Run(t, dir, analyzer, path)
	if code == nil {
		t.Fatal("the analyzer produced no dependency graph")
	}
	for _, name := range []string{"values", "early"} {
		if hash, ok := code.pinned("initbehavior." + name); !ok || hash == "" {
			t.Errorf("%s has no unconditional initialization pin", name)
		}
	}
	fn := code.funcs[path+".normal"]
	if fn == nil {
		t.Fatal("the analyzer produced no normal reader")
	}
	lines := map[string]bool{}
	_, hard := code.followFrom(fn, program.Text{Kind: program.TextAll, Of: fn.Returns}, lines, false)
	if len(hard) > 0 || linesHash(lines) == "" {
		t.Errorf("the normal reader refuses the supported initialization: %q", hard)
	}
}
