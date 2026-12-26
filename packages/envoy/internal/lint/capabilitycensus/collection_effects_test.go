package capabilitycensus

import (
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

func TestImportedCollectionEffectsDischargeEveryHashConsumer(t *testing.T) {
	t.Parallel()
	const root = "github.com/sjawhar/envoy/internal/effectpins"
	const helper = `package helper
import "strings"
func quote(value string) string { return "'"+value+"'" }
func Quote(values []string) string { out := make([]string, len(values)); for i, value := range values { out[i] = quote(value) }; return strings.Join(out, ",") }
func Box(values []string) (string, []any) { return "select 1", []any{values} }
`
	const source = `package effectpins
import (
 "context"
 "strings"
 "` + root + `/helper"
)
type queryer interface { Exec(context.Context, string) (int, error) }
func Read(ctx context.Context, q queryer) { values := []string{"title"}; _, _ = q.Exec(ctx, "select "+helper.Quote(values)) }
func Alias(ctx context.Context, q queryer) { values := []string{"title"}; _, boxed := helper.Box(values); _ = boxed; _, _ = q.Exec(ctx, "select "+strings.Join(values, ",")) }
`
	collect := func(t *testing.T, caller, callee string) *builtCode {
		t.Helper()
		dir, cleanup, err := analysistest.WriteFiles(map[string]string{root + "/root.go": caller, root + "/helper/helper.go": callee})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(cleanup)
		var code *builtCode
		analyzer := &analysis.Analyzer{Name: "effectpins", Doc: "checks imported collection dependency closure", Requires: []*analysis.Analyzer{program.Analyzer}, Run: func(pass *analysis.Pass) (any, error) {
			code = newBuiltCode(pass.ResultOf[program.Analyzer].(*program.Result).Program())
			return nil, nil
		}}
		analysistest.Run(t, dir, analyzer, root)
		return code
	}
	baseline := collect(t, source, helper)
	pin := baseline.functionCode(root + ".Read")
	if pin == "" {
		t.Fatal("the imported read-only quote supplies no pin")
	}
	changed := collect(t, source, strings.Replace(helper, `return "'"+value+"'"`, `return "["+value+"]"`, 1)).functionCode(root + ".Read")
	if changed == "" || changed == pin {
		t.Errorf("a nested quote edit supplies %q, want a changed complete pin from %q", changed, pin)
	}
	for _, row := range []struct{ name, caller, callee string }{
		{"imported-write", source, strings.Replace(helper, `out := make`, `values[0] = "changed"; out := make`, 1)},
		{"unknown-call", source, strings.Replace(helper, `out := make`, `unknown(values); out := make`, 1) + "\nvar unknown func([]string)\n"},
		{"boxed-write", strings.Replace(source, `_ = boxed;`, `boxed[0].([]string)[0] = "changed";`, 1), helper},
		{"original-write", strings.Replace(source, `_ = boxed;`, `_ = boxed; values[0] = "changed";`, 1), helper},
		{"caller-escape", strings.Replace(source, `_ = boxed;`, `held = boxed;`, 1) + "\nvar held []any\n", helper},
	} {
		t.Run(row.name, func(t *testing.T) {
			code := collect(t, row.caller, row.callee)
			name := root + ".Alias"
			if row.name == "imported-write" || row.name == "unknown-call" {
				name = root + ".Read"
			}
			if got := code.functionCode(name); got != "" {
				t.Errorf("unsafe collection supplies function pin %q", got)
			}
			if got := code.ownCode(name); got != "" {
				t.Errorf("unsafe collection supplies own pin %q", got)
			}
			if got, missing := code.codeOf([]string{name}); got != "" || len(missing) != 1 {
				t.Errorf("unsafe collection supplies explicit pin %q, missing %q", got, missing)
			}
		})
	}
}
