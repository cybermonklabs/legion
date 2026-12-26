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

func TestCollectionArgumentsSourceAliasedPackAndIncomingBox(t *testing.T) {
	t.Parallel()
	const root = "github.com/sjawhar/envoy/internal/argumentalternatives"
	const source = `package argumentalternatives
import "strings"
type Named []string
func boundary(values ...any) {}
func queue(arg any, ids []string) { if arg == nil { arg = "" }; boundary(arg, ids) }
func Read() {
 ids := []string{"title"}
 args := []any{"safe", ids}
 alias := args
 _ = alias
 boundary(args...)
 queue("", ids)
 _ = strings.Join(ids, ",")
}
`
	for _, row := range []struct {
		name, source string
		safe         bool
	}{
		{"builtin", source, true},
		{"aliased-pack-write", strings.Replace(source, "_ = alias", `alias[0] = Named{"changed"}`, 1), false},
		{"incoming-named-box", strings.Replace(source, `queue("", ids)`, `queue(Named{"changed"}, ids)`, 1), false},
		{"incoming-builtin-box", strings.Replace(source, `queue("", ids)`, `queue([]byte("safe"), ids)`, 1), true},
		{"incoming-named-range-key", strings.Replace(source, `boundary(arg, ids)`, `for arg = range map[Key]bool{} {}; boundary(arg, ids)`, 1) + "\ntype Key string\n", false},
		{"incoming-address-write", strings.Replace(source, `boundary(arg, ids)`, `replace(&arg); boundary(arg, ids)`, 1) + "\nfunc replace(arg *any) { *arg = Named{\"changed\"} }\n", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir, cleanup, err := analysistest.WriteFiles(map[string]string{root + "/root.go": row.source})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(cleanup)
			var code *builtCode
			analyzer := &analysis.Analyzer{Name: "argumentalternatives", Doc: "checks complete argument alternatives", Requires: []*analysis.Analyzer{program.Analyzer},
				Run: func(pass *analysis.Pass) (any, error) {
					prog := pass.ResultOf[program.Analyzer].(*program.Result).Program()
					code = newBuiltCode(prog)
					owner := code.collections.effects[program.Ref{Path: root, Name: "Read"}]
					if owner == nil {
						t.Fatal("missing source reader effect")
					}
					var obligations []program.CollectionObligation
					for _, call := range owner.Calls {
						if call.Callee == (program.Ref{Path: root, Name: "queue"}) {
							for _, binding := range call.Bindings {
								if binding.To.Root.Kind == program.RootParameter && binding.To.Root.Slot == 1 {
									obligations = append(obligations, program.CollectionObligation{Function: owner.Function, Storage: binding.From, Role: "actual"})
								}
							}
						}
					}
					if len(obligations) == 0 {
						t.Fatal("missing tracked argument obligation")
					}
					for _, pkg := range prog.Packages {
						for index := range pkg.Texts {
							if pkg.Texts[index].Name == root+".Read" {
								pkg.Texts[index].Built = append(pkg.Texts[index].Built, program.Text{Kind: program.TextOther, Unpinned: true, Obligations: obligations})
							}
						}
					}
					code = newBuiltCode(prog)
					delete(code.collections.effects, program.Ref{Path: root, Name: "boundary"})
					code.collections.boundaries = map[string]CollectionBoundary{root + ".boundary": {Module: pgxModule, Version: pgxVersion,
						Reason: "the fixture boundary accepts only exact builtin alternatives", GuardSlot: 0}}
					return nil, nil
				}}
			analysistest.Run(t, dir, analyzer, root)
			if code == nil {
				t.Fatal("missing source consumer")
			}
			collectionArgumentsRequirePins(t, code, program.Ref{Path: root, Name: "Read"}, row.safe)
		})
	}
}
