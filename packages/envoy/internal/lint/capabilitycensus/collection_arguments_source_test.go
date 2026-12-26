package capabilitycensus

import (
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

func TestCollectionArgumentsSourceProducedTupleAndAppend(t *testing.T) {
	t.Parallel()
	const root = "github.com/sjawhar/envoy/internal/argumentsource"
	const helper = `package helper
func visibility(flag bool) any { if flag { return []byte("visible") }; return nil }
func Arguments(values []string, flag bool) (string, []any) {
 var address any = values
 if flag { address = values[0] }
 args := []any{address, visibility(flag)}
 args = append(args, values)
 return "select 1", args
}
func Forward(values []string, flag bool) (string, []any) { return Arguments(values, flag) }
`
	const source = `package argumentsource
import (
 "strings"
 "` + root + `/helper"
)
func boundary(values ...any) {}
func Read() {
 values := []string{"title"}
 _, args := helper.Forward(values, false)
 boundary(args...)
 _ = strings.Join(values, ",")
}
`
	for _, variant := range []string{"builtin", "nested-box", "named-pack", "named-append", "unknown-append"} {
		t.Run(variant, func(t *testing.T) {
			callee := helper
			switch variant {
			case "nested-box":
				callee = strings.Replace(callee, "[]any{address, visibility(flag)}", "[]any{[]any{address}, visibility(flag)}", 1)
			case "named-pack":
				callee = strings.Replace(callee, "args := []any", "args := named", 1) + "\ntype named []any\n"
			case "named-append":
				callee = strings.Replace(callee, "append(args, values)", "append(args, named(values))", 1) + "\ntype named []string\n"
			case "unknown-append":
				callee = strings.Replace(callee, "append(args, values)", "append(args, unknown())", 1) + "\nvar unknown func() any\n"
			}
			dir, cleanup, err := analysistest.WriteFiles(map[string]string{root + "/root.go": source, root + "/helper/helper.go": callee})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(cleanup)
			var code *builtCode
			analyzer := &analysis.Analyzer{Name: "argumentproof", Doc: "checks source-produced exact argument alternatives", Requires: []*analysis.Analyzer{program.Analyzer},
				Run: func(pass *analysis.Pass) (any, error) {
					prog := pass.ResultOf[program.Analyzer].(*program.Result).Program()
					owner := program.Ref{Path: root, Name: "Read"}
					var obligations []program.CollectionObligation
					for _, pkg := range prog.Packages {
						for _, effect := range pkg.CollectionEffects {
							if effect.Function != owner {
								continue
							}
							for _, call := range effect.Calls {
								if call.Callee == (program.Ref{Path: root + "/helper", Name: "Forward"}) {
									for _, binding := range call.Bindings {
										if binding.To.Root.Kind == program.RootParameter && binding.To.Root.Slot == 0 {
											obligations = append(obligations, program.CollectionObligation{Function: owner, Storage: binding.From, Role: "actual"})
										}
									}
								}
							}
						}
					}
					if len(obligations) == 0 {
						t.Fatal("the source producer records no argument storage obligation")
					}
					text := program.Text{Kind: program.TextOther, Name: "the source-produced argument obligation", Unpinned: true, Obligations: obligations}
					for _, pkg := range prog.Packages {
						for index := range pkg.Texts {
							if pkg.Texts[index].Name == collectionRef(owner) {
								pkg.Texts[index].Built = append(pkg.Texts[index].Built, text)
							}
						}
					}
					code = newBuiltCode(prog)
					delete(code.collections.effects, program.Ref{Path: root, Name: "boundary"})
					code.collections.boundaries = map[string]CollectionBoundary{root + ".boundary": {Module: pgxModule, Version: pgxVersion,
						Reason: "the source fixture's boundary accepts only exact builtin alternatives", GuardSlot: 0}}
					return nil, nil
				}}
			analysistest.Run(t, dir, analyzer, root)
			if code == nil {
				t.Fatal("the source analyzer produced no consumer")
			}
			collectionArgumentsRequirePins(t, code, program.Ref{Path: root, Name: "Read"}, variant == "builtin")
		})
	}
}
