package capabilitycensus

import (
	"maps"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

func TestCollectionCallbacksQueuedCutEffectsReachEveryHashConsumer(t *testing.T) {
	const root = "github.com/sjawhar/envoy/internal/callbackcollections"
	const pgx = `package pgx
 type Rows interface { Err() error }
 type BatchResults interface { Query() (Rows, error); Close() error }
 type QueuedQuery struct { Arguments []any; Fn func(BatchResults) error }
 func (q *QueuedQuery) Query(fn func(Rows) error) {}
 type Batch struct { QueuedQueries []*QueuedQuery }
 func (b *Batch) Queue(sql string, args ...any) *QueuedQuery { return nil }
 `
	const helper = `package helper
 func Observe(values []string) int { return len(values) }
 `
	const source = `package callbackcollections
 import (
  "strings"
  "github.com/jackc/pgx/v5"
  "` + root + `/helper"
 )
 type statement struct { fn func(pgx.BatchResults) error; args []any }
 type Results struct { statements []statement }
 func bind(batch *pgx.Batch) []statement {
  statements := make([]statement, len(batch.QueuedQueries))
  for index, queued := range batch.QueuedQueries { statements[index] = statement{fn:queued.Fn, args:queued.Arguments} }
  return statements
 }
 func Send(batch *pgx.Batch) *Results { return &Results{statements:bind(batch)} }
 func (b *Results) Query() (pgx.Rows,error) { return nil,nil }
 func (b *Results) Close() error {
  for _, statement := range b.statements { if statement.fn != nil { if err := statement.fn(b); err != nil { return err } } }
  return nil
 }
 func Read() string {
  values := []string{"title"}
  batch := &pgx.Batch{}
  batch.Queue("select 1", values).Query(func(rows pgx.Rows) error { _ = helper.Observe(values); return nil })
  _ = Send(batch).Close()
  return strings.Join(values, ",")
 }
 `
	collect := func(t *testing.T, caller, supplier string) *builtCode {
		t.Helper()
		dir, cleanup, err := analysistest.WriteFiles(map[string]string{
			root + "/root.go":          caller,
			root + "/helper/helper.go": supplier,
			pgxModule + "/batch.go":    pgx,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(cleanup)
		var code *builtCode
		analyzer := &analysis.Analyzer{Name: "callbackcollections", Doc: "checks queued callback collection closure", Requires: []*analysis.Analyzer{program.Analyzer}, Run: func(pass *analysis.Pass) (any, error) {
			code = newBuiltCode(pass.ResultOf[program.Analyzer].(*program.Result).Program())
			code.collections.boundaries = maps.Clone(collectionBoundaries)
			for name, boundary := range code.collections.boundaries {
				boundary.Configuration, boundary.Hooks = nil, nil
				code.collections.boundaries[name] = boundary
			}
			return nil, nil
		}}
		analysistest.Run(t, dir, analyzer, root)
		if code == nil {
			t.Fatal("callback fixture analysis returned no built code")
		}
		return code
	}
	name := root + ".Read"
	baseline := collect(t, source, helper)
	pin := baseline.functionCode(name)
	if pin == "" {
		t.Fatal("a read-only queued callback copied into cut results supplies no function pin")
	}
	if baseline.ownCode(name) == "" {
		t.Fatal("a read-only queued callback supplies no own pin")
	}
	if got, missing := baseline.codeOf([]string{name}); got == "" || len(missing) != 0 {
		t.Fatalf("a read-only queued callback supplies explicit pin %q, missing %q", got, missing)
	}
	changed := collect(t, source, strings.Replace(helper, "return len(values)", "return len(values)+1", 1)).functionCode(name)
	if changed == "" || changed == pin {
		t.Errorf("a nested callback supplier edit supplies %q, want a changed complete pin from %q", changed, pin)
	}
	for _, row := range []struct{ name, caller, supplier string }{
		{"callback-backing-write", source, strings.Replace(helper, "return len(values)", `values[0] = "changed"; return len(values)`, 1)},
		{"retained-captured-alias", strings.Replace(source, "_ = helper.Observe(values);", "held = values; _ = helper.Observe(values);", 1) + "\nvar held []string\n", helper},
		{"unknown-callback", strings.Replace(strings.Replace(source, "func(rows pgx.Rows) error { _ = helper.Observe(values); return nil }", "unknown", 1), `"`+root+`/helper"`, "", 1) + "\nvar unknown func(pgx.Rows) error\n", helper},
		{"unknown-callback-alternative", strings.Replace(source, `batch.Queue("select 1", values).Query(func(rows pgx.Rows) error { _ = helper.Observe(values); return nil })`, `callback := func(rows pgx.Rows) error { _ = helper.Observe(values); return nil }; if unknown != nil { callback = unknown }; batch.Queue("select 1", values).Query(callback)`, 1) + "\nvar unknown func(pgx.Rows) error\n", helper},
		{"caller-backing-write", strings.Replace(source, "return strings.Join(values", `values[0] = "changed"; return strings.Join(values`, 1), helper},
		{"unknown-nested-supplier", source, strings.Replace(helper, "return len(values)", "unknown(values); return len(values)", 1) + "\nvar unknown func([]string)\n"},
		{"unknown-stored-copy", strings.Replace(source, "fn:queued.Fn", "fn:unknown", 1) + "\nvar unknown func(pgx.BatchResults) error\n", helper},
		{"reentrant-queued-callback", strings.Replace(source, `batch.Queue("select 1", values).Query(func(rows pgx.Rows) error { _ = helper.Observe(values); return nil })`,
			`var callback func(pgx.Rows) error; callback = func(rows pgx.Rows) error { _ = helper.Observe(values); batch.Queue("select 1", rows).Query(callback); return nil }; batch.Queue("select 1", values).Query(callback)`, 1), helper},
	} {
		t.Run(row.name, func(t *testing.T) {
			code := collect(t, row.caller, row.supplier)
			if got := code.functionCode(name); got != "" {
				t.Errorf("unsafe callback collection supplies function pin %q", got)
			}
			if got := code.ownCode(name); got != "" {
				t.Errorf("unsafe callback collection supplies own pin %q", got)
			}
			if got, missing := code.codeOf([]string{name}); got != "" || len(missing) != 1 || missing[0] != name {
				t.Errorf("unsafe callback collection supplies explicit pin %q, missing %q", got, missing)
			}
		})
	}
}

func TestCollectionCallbackSupplierTakenAsFunctionValueRefuses(t *testing.T) {
	t.Parallel()
	const root = "github.com/sjawhar/envoy/internal/callbacksuppliers"
	const source = `package callbacksuppliers
import "strings"
func apply(f func([]string)) {
 values := []string{"title"}
 f(values)
 _ = strings.Join(values, ",")
}
func observe(values []string) { _ = len(values) }
func mutate(values []string) { values[0] = "changed" }
func Read() { apply(observe) }
`
	for _, indirect := range []bool{false, true} {
		t.Run(map[bool]string{false: "direct", true: "function-value"}[indirect], func(t *testing.T) {
			caller := source
			if indirect {
				caller += "\nfunc Indirect() { g := apply; g(mutate) }\n"
			}
			dir, cleanup, err := analysistest.WriteFiles(map[string]string{root + "/root.go": caller})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(cleanup)
			var code *builtCode
			analyzer := &analysis.Analyzer{Name: "callbacksuppliers", Doc: "checks complete callback suppliers", Requires: []*analysis.Analyzer{program.Analyzer},
				Run: func(pass *analysis.Pass) (any, error) {
					code = newBuiltCode(pass.ResultOf[program.Analyzer].(*program.Result).Program())
					return nil, nil
				}}
			analysistest.Run(t, dir, analyzer, root)
			if code == nil {
				t.Fatal("missing callback supplier consumer")
			}
			collectionArgumentsRequirePins(t, code, program.Ref{Path: root, Name: "apply"}, !indirect)
		})
	}
}

func TestCollectionCallbackContextExclusionKeepsLocalFallback(t *testing.T) {
	t.Parallel()
	const root = "github.com/sjawhar/envoy/internal/contextalternatives"
	const source = `package contextalternatives
import (
 "context"
 "strings"
)
type key struct{}
func WithCallback(ctx context.Context, f func([]string)) context.Context { return context.WithValue(ctx, key{}, f) }
func Read(ctx context.Context) {
 values := []string{"title"}
 f, _ := ctx.Value(key{}).(func([]string))
 if f != nil { f(values) }
 _ = strings.Join(values, ",")
}
`
	for _, fallback := range []bool{false, true} {
		t.Run(map[bool]string{false: "context-only", true: "local-fallback"}[fallback], func(t *testing.T) {
			caller := source
			if fallback {
				caller = strings.Replace(source, "if f != nil", `if f == nil { f = func(values []string) { values[0] = "changed" } }; if f != nil`, 1)
			}
			dir, cleanup, err := analysistest.WriteFiles(map[string]string{root + "/root.go": caller})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(cleanup)
			var code *builtCode
			analyzer := &analysis.Analyzer{Name: "contextalternatives", Doc: "checks callback exclusion alternatives", Requires: []*analysis.Analyzer{program.Analyzer},
				Run: func(pass *analysis.Pass) (any, error) {
					code = newBuiltCode(pass.ResultOf[program.Analyzer].(*program.Result).Program())
					return nil, nil
				}}
			analysistest.Run(t, dir, analyzer, root)
			if code == nil {
				t.Fatal("missing context callback consumer")
			}
			conditions := code.collectionConditions([]string{root + ".WithCallback"}, map[string]string{"contextalternatives.key{}": "the unique setter is unused"})
			if !fallback && len(conditions) == 0 {
				t.Fatal("the unused unique context setter supplies no exclusion")
			}
			collectionArgumentsRequirePins(t, code.underConditions(conditions), program.Ref{Path: root, Name: "Read"}, !fallback)
			collectionArgumentsRequirePins(t, code, program.Ref{Path: root, Name: "Read"}, false)
		})
	}
}

func TestCollectionBoundarySourceCallbacksRetainSharedRecursionState(t *testing.T) {
	t.Parallel()
	const root = "github.com/sjawhar/envoy/internal/boundarycallbacks"
	const source = `package boundarycallbacks
import "strings"
type tracer struct { saved []any }
func boundary(args ...any) {}
func (t *tracer) Trace(data []any) { _ = len(data) }
func Read() string {
 values := []string{"title"}
 args := []any{values}
 boundary(args...)
 return strings.Join(values, ",")
}
`
	owner := program.Ref{Path: root, Name: "Read"}
	collect := func(t *testing.T, body string) *builtCode {
		t.Helper()
		dir, cleanup, err := analysistest.WriteFiles(map[string]string{root + "/root.go": strings.Replace(source, "_ = len(data)", body, 1)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(cleanup)
		var code *builtCode
		analyzer := &analysis.Analyzer{Name: "boundarycallbacks", Doc: "checks bounded external callback composition", Requires: []*analysis.Analyzer{program.Analyzer},
			Run: func(pass *analysis.Pass) (any, error) {
				prog := pass.ResultOf[program.Analyzer].(*program.Result).Program()
				parameter := collectionStoragePath(program.RootParameter, 0)
				var obligations []program.CollectionObligation
				for _, pkg := range prog.Packages {
					for _, effect := range pkg.CollectionEffects {
						if effect.Function != owner {
							continue
						}
						for _, call := range effect.Calls {
							if call.Callee != (program.Ref{Path: root, Name: "boundary"}) {
								continue
							}
							for _, binding := range call.Bindings {
								if binding.To.Root.Kind == program.RootParameter && binding.To.Root.Slot == 0 && len(binding.To.Steps) == 0 {
									obligations = append(obligations, program.CollectionObligation{Function: owner, Storage: binding.From, Role: "actual"})
								}
							}
						}
					}
				}
				if len(obligations) == 0 {
					t.Fatal("missing source boundary argument obligation")
				}
				attached := false
				for _, pkg := range prog.Packages {
					for index := range pkg.Texts {
						if pkg.Texts[index].Name == collectionRef(owner) {
							pkg.Texts[index].Built = append(pkg.Texts[index].Built, program.Text{Kind: program.TextDeps, Obligations: obligations})
							attached = true
						}
					}
				}
				if !attached {
					t.Fatal("missing source reader text for the boundary argument obligation")
				}
				boundaries := map[string]CollectionBoundary{root + ".boundary": {Module: pgxModule, Version: pgxVersion,
					Reason: "the source fixture checks a tracer with the supplied storage", GuardSlot: -1,
					Callbacks: []CollectionBoundaryCallback{{Function: root + ".tracer.Trace", From: parameter, To: parameter}}}}
				code = newBuiltCodeWithBoundaries(prog, boundaries)
				delete(code.collections.effects, program.Ref{Path: root, Name: "boundary"})
				return nil, nil
			}}
		analysistest.Run(t, dir, analyzer, root)
		if code == nil {
			t.Fatal("missing source boundary consumer")
		}
		return code
	}
	for _, row := range []struct {
		name, body string
		safe       bool
	}{
		{"read-only", "_ = len(data)", true},
		{"receiver-retention", "t.saved = data", false},
		{"reentrant-boundary", "boundary(data...)", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			code := collect(t, row.body)
			pin := collectionArgumentsRequirePins(t, code, owner, row.safe)
			if row.safe {
				changed := collect(t, "_ = cap(data)")
				changedPin := collectionArgumentsRequirePins(t, changed, owner, true)
				explicit, _ := code.codeOf([]string{collectionRef(owner)})
				changedExplicit, _ := changed.codeOf([]string{collectionRef(owner)})
				for _, pins := range []struct{ name, before, after string }{
					{"function", pin, changedPin},
					{"own", code.ownCode(collectionRef(owner)), changed.ownCode(collectionRef(owner))},
					{"explicit", explicit, changedExplicit},
				} {
					if pins.before == pins.after {
						t.Errorf("a read-only boundary callback edit leaves the %s pin unchanged at %q", pins.name, pins.before)
					}
				}
			} else {
				fn := code.funcs[collectionRef(owner)]
				var faults []string
				for _, text := range fn.Built {
					_, unpinned := code.followFrom(fn, text, map[string]bool{}, false)
					faults = append(faults, unpinned...)
				}
				if !strings.Contains(strings.Join(faults, "\n"), root+".tracer.Trace") {
					t.Errorf("the boundary refusal omits its callback supplier: %q", faults)
				}
			}
		})
	}
}
