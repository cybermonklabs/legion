package program_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

func TestCollectionEffectsKeepReadsWritesAndSelectedAliases(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/effectproducer"
	pkg := collectionSummary(t, path, `package effectproducer
import "strings"
var Kinds = []string{"title"}
func quote(value string) string { return "'" + value + "'" }
func Quote(values []string) string {
 quoted := make([]string, len(values))
 for i, value := range values { quoted[i] = quote(value) }
 return strings.Join(quoted, ",")
}
func Mutate(values []string) { values[0] = "changed" }
func Box(values []string) (string, []any) { var boxed any = values; return "select 1", []any{boxed} }
func Retain(values []string) { Kinds = values }
func ReadPackage() string { return Quote(Kinds) }
`)
	find := func(name string) program.CollectionEffect {
		t.Helper()
		for _, effect := range pkg.CollectionEffects {
			if effect.Function.Name == name {
				return effect
			}
		}
		t.Fatalf("no collection effect for %s", name)
		return program.CollectionEffect{}
	}
	quote := find("Quote")
	if !quote.Complete || quote.Code == "" || len(quote.Calls) == 0 {
		t.Fatalf("Quote loses its checked body and nested supplier: %#v", quote)
	}
	if !slices.ContainsFunc(quote.Actions, func(action program.StorageAction) bool {
		return action.Kind == program.StorageRead && action.From.Root.Kind == program.RootParameter && action.From.Root.Slot == 0
	}) {
		t.Errorf("Quote loses its parameter element read: %#v", quote.Actions)
	}
	if !slices.ContainsFunc(find("Mutate").Actions, func(action program.StorageAction) bool {
		return action.Kind == program.StorageWrite && action.From.Root.Kind == program.RootParameter
	}) {
		t.Errorf("Mutate loses its parameter backing write")
	}
	box := find("Box")
	if !slices.ContainsFunc(box.Actions, func(action program.StorageAction) bool {
		return action.Kind == program.StorageReturn && action.To.Root.Kind == program.RootResult && action.To.Root.Slot == 1
	}) {
		t.Errorf("Box loses the second declaration result: %#v", box.Actions)
	}
	if !slices.ContainsFunc(find("Retain").Actions, func(action program.StorageAction) bool {
		return action.Kind == program.StorageRetain && action.To.Root.Kind == program.RootPackageVar && strings.HasSuffix(action.To.Root.Name, ".Kinds")
	}) {
		t.Errorf("Retain loses its package destination")
	}
	if !slices.ContainsFunc(find("ReadPackage").Calls, func(call program.StorageCall) bool {
		return slices.ContainsFunc(call.Bindings, func(binding program.StorageBinding) bool {
			return binding.From.Root.Kind == program.RootPackageVar && strings.HasSuffix(binding.From.Root.Name, ".Kinds")
		})
	}) {
		t.Errorf("ReadPackage loses its package-storage call obligation")
	}
}

func TestCollectionArgumentTypesBoundBoxedAlternatives(t *testing.T) {
	const path = "github.com/sjawhar/envoy/internal/boxedalternatives"
	for _, test := range []struct {
		name     string
		layers   int
		extra    string
		types    []string
		complete bool
	}{
		{name: "small-diamond", layers: 3, types: []string{"string"}, complete: true},
		{name: "builtin-alternatives", layers: 3, extra: `boxed = true
boxed = int64(7)
boxed = float64(1.5)
boxed = []byte("bytes")
boxed = []string{"title"}
boxed = nil
`, types: []string{"[]byte", "[]string", "bool", "float64", "int64", "nil", "string"}, complete: true},
		{name: "named-alternative", layers: 3, extra: `boxed = Named("title")
`, types: []string{path + ".Named", "string"}},
		{name: "unknown-alternative", layers: 3, extra: `boxed = input
`, types: []string{"string"}},
		{name: "unsupported-alternative", layers: 3, extra: `boxed = make(chan string)
`, types: []string{"string"}},
		{name: "cyclic-alternative", layers: 3, extra: `boxed = boxed
`, types: []string{"string"}},
		{name: "mutual-cycle-with-named-alternative", layers: 3, extra: `var cycle any = boxed
boxed = cycle
boxed = Named("title")
`, types: []string{path + ".Named", "string"}},
		{name: "cycle-entered-at-each-variable", layers: 3, extra: `var left any
var right Box = left
left = right
boxed = left
boxed = right
`, types: []string{path + ".Box", "string"}},
		{name: "large-diamond-above-a-cycle", layers: 40, extra: `value0 = value0
boxed = Named("title")
`, types: []string{path + ".Named", "string"}},
		{name: "unread-assignment", layers: 3, extra: `Touch(&boxed)
`, types: []string{"string"}},
		{name: "tuple-assignment", layers: 3, extra: `boxed, _ = Unknown()
`, types: []string{"string"}},
		{name: "uninitialized-alternative", layers: 3, extra: `var unset any
boxed = unset
`, types: []string{"string"}},
		{name: "large-diamond", layers: 40, types: []string{"string"}, complete: true},
		{name: "traversal-bound", layers: 256},
	} {
		if !t.Run(test.name, func(t *testing.T) {
			var source strings.Builder
			source.WriteString(`package boxedalternatives
type Named string
type Box any
func Consume(value any) {}
func Touch(value *any) {}
func Unknown() (any, bool) { return "unknown", true }
func Inspect(input any) []any {
var value0 any = string("title")
`)
			for layer := 1; layer <= test.layers; layer++ {
				fmt.Fprintf(&source, "var value%d any = value%d\nvalue%d = value%d\n", layer, layer-1, layer, layer-1)
			}
			fmt.Fprintf(&source, "var boxed any = value%d\n", test.layers)
			source.WriteString(test.extra)
			source.WriteString(`var stored any = boxed
Consume(stored)
values := []any{boxed}
values = append(values, boxed)
return values
}
`)
			pkg := collectionSummary(t, path, source.String())
			var effect *program.CollectionEffect
			for index := range pkg.CollectionEffects {
				if pkg.CollectionEffects[index].Function.Name == "Inspect" {
					effect = &pkg.CollectionEffects[index]
					break
				}
			}
			if effect == nil {
				t.Fatal("no collection effect for Inspect")
			}
			check := func(where string, actual []string, complete bool) {
				t.Helper()
				actual = slices.Clone(actual)
				slices.Sort(actual)
				if !slices.Equal(actual, test.types) || complete != test.complete {
					t.Fatalf("%s alternatives = %v, complete = %v; want %v, complete = %v", where, actual, complete, test.types, test.complete)
				}
			}
			foundCall := false
			for _, call := range effect.Calls {
				if call.Callee.Name == "Consume" {
					foundCall = true
					if len(call.Arguments) != 1 {
						t.Fatalf("Consume arguments = %#v, want one", call.Arguments)
					}
					check("call argument", call.Arguments[0].Types, call.Arguments[0].Complete)
				}
			}
			if !foundCall {
				t.Fatal("no collection call for Consume")
			}
			if test.name == "traversal-bound" {
				if effect.Complete {
					t.Fatal("exhausted collection traversal remains complete")
				}
				if !slices.ContainsFunc(effect.Values, func(value program.StorageValue) bool {
					return value.Path.Root.Kind == program.RootUnknown && !value.Complete
				}) {
					t.Fatal("exhausted collection traversal loses its unknown storage value")
				}
				return
			}
			var compositeRoot program.StorageRoot
			foundComposite := false
			for _, action := range effect.Actions {
				if action.Kind == program.StorageRetain && action.To.Root.Name == "values" && len(action.To.Steps) == 0 && action.From.Root.Kind == program.RootFresh && action.From.Root.Name == "" && len(action.From.Steps) == 0 {
					compositeRoot, foundComposite = action.From.Root, true
				}
			}
			if !foundComposite {
				t.Fatal("no composite source for values")
			}
			found := map[string]bool{}
			for _, value := range effect.Values {
				switch {
				case value.Path.Root.Name == "stored" && len(value.Path.Steps) == 0:
					found["local transfer"] = true
					check("local transfer", value.Types, value.Complete)
				case value.Path.Root == compositeRoot && len(value.Path.Steps) == 1 && value.Path.Steps[0].Kind == "element" && value.Path.Steps[0].Name == "0":
					found["composite element"] = true
					check("composite element", value.Types, value.Complete)
				case value.Path.Root.Name == "values" && len(value.Path.Steps) == 1 && value.Path.Steps[0].Kind == "element" && value.Path.Steps[0].Name == "*":
					found["appended element"] = true
					check("appended element", value.Types, value.Complete)
				}
			}
			for _, where := range []string{"local transfer", "composite element", "appended element"} {
				if !found[where] {
					t.Fatalf("no collection value for %s", where)
				}
			}
		}) {
			return
		}
	}
}

func TestImportedCollectionEffectsTravelWithoutForeignBodies(t *testing.T) {
	t.Parallel()
	const root = "github.com/sjawhar/envoy/internal/effectimport"
	dir, cleanup, err := analysistest.WriteFiles(map[string]string{
		root + "/helper/helper.go": `package helper
import "strings"
func Quote(values []string) string { out := make([]string, len(values)); for i, v := range values { out[i] = "'"+v+"'" }; return strings.Join(out, ",") }
func Mutate(values []string) { values[0] = "changed" }
`,
		root + "/root.go": `package effectimport
import "` + root + `/helper"
func Read() string { values := []string{"title"}; return helper.Quote(values) }
func Write() string { values := []string{"title"}; helper.Mutate(values); return helper.Quote(values) }
`,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	var packages []*program.Package
	analyzer := &analysis.Analyzer{Name: "effectimport", Doc: "reads imported collection effects", Requires: []*analysis.Analyzer{program.Analyzer}, Run: func(pass *analysis.Pass) (any, error) {
		packages = pass.ResultOf[program.Analyzer].(*program.Result).Summary.Packages
		return nil, nil
	}}
	analysistest.Run(t, dir, analyzer, root)
	for _, path := range []string{root, root + "/helper"} {
		if !slices.ContainsFunc(packages, func(pkg *program.Package) bool { return pkg.Path == path && len(pkg.CollectionEffects) > 0 }) {
			t.Errorf("summary loses %s's own-package effects", path)
		}
	}
}

func TestCollectionEffectsKeepCommaOKStorage(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/commastorage"
	pkg := collectionSummary(t, path, `package commastorage
func Assert(box any) { values, ok := box.([]string); if ok { values[0] = "changed" } }
func Lookup(groups map[string][]string) { values, ok := groups["a"]; if ok { values[0] = "changed" } }
func Receive(input <-chan []string) { values, ok := <-input; if ok { values[0] = "changed" } }
`)
	for _, name := range []string{"Assert", "Lookup"} {
		effect := collectionEffectNamed(t, pkg, name)
		if !effect.Complete || !slices.ContainsFunc(effect.Actions, func(action program.StorageAction) bool {
			return action.Kind == program.StorageRetain && action.From.Root.Kind == program.RootParameter && action.From.Root.Slot == 0 && action.To.Root.Name == "values"
		}) {
			t.Errorf("%s loses the incoming collection alias: %#v", name, effect)
		}
	}
	receive := collectionEffectNamed(t, pkg, "Receive")
	if receive.Complete || !slices.ContainsFunc(receive.Unknown, func(unknown program.EffectUnknown) bool {
		return unknown.Path.Root.Name == "values"
	}) {
		t.Fatalf("unsupported channel storage has no hard incomplete evidence: %#v", receive)
	}
}

func TestCollectionEffectsKeepAppendNilRetention(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/appendstorage"
	pkg := collectionSummary(t, path, `package appendstorage
func Box(ids []string) []any { return append([]any(nil), ids) }
func Spread(groups [][]string) [][]string { return append([][]string(nil), groups...) }
`)
	for _, name := range []string{"Box", "Spread"} {
		effect := collectionEffectNamed(t, pkg, name)
		var returned program.StorageRoot
		for _, action := range effect.Actions {
			if action.Kind == program.StorageReturn && action.To.Root.Kind == program.RootResult {
				returned = action.From.Root
			}
		}
		if !effect.Complete || returned.Kind != program.RootFresh || !slices.ContainsFunc(effect.Actions, func(action program.StorageAction) bool {
			return action.Kind == program.StorageRetain && action.From.Root.Kind == program.RootParameter && action.From.Root.Slot == 0 && action.To.Root == returned && len(action.To.Steps) == 1 && action.To.Steps[0].Kind == "element"
		}) {
			t.Errorf("%s loses nested storage retained by its fresh append result: %#v", name, effect)
		}
	}
}

func TestCollectionEffectsKeepShallowNestedCopies(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/shallowstorage"
	pkg := collectionSummary(t, path, `package shallowstorage
import "slices"
func Clone(groups [][]string) [][]string { return slices.Clone(groups) }
func Copy(groups [][]string) [][]string { out := make([][]string, len(groups)); copy(out, groups); return out }
func Independent(values []string) []string { return slices.Clone(values) }
`)
	for _, name := range []string{"Clone", "Copy"} {
		effect := collectionEffectNamed(t, pkg, name)
		if effect.Complete || !slices.ContainsFunc(effect.Unknown, func(unknown program.EffectUnknown) bool {
			return unknown.Path.Root.Kind == program.RootParameter && unknown.Path.Root.Slot == 0
		}) {
			t.Errorf("%s treats unsupported shallow nested storage as independent: %#v", name, effect)
		}
	}
	independent := collectionEffectNamed(t, pkg, "Independent")
	if !independent.Complete || slices.ContainsFunc(independent.Actions, func(action program.StorageAction) bool {
		return action.Kind == program.StorageRetain && action.From.Root.Kind == program.RootParameter
	}) {
		t.Fatalf("a flat clone lost backing independence: %#v", independent)
	}
}

func TestCollectionEffectsKeepElidedPointerFieldIdentity(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/pointerstorage"
	pkg := collectionSummary(t, path, `package pointerstorage
type holder struct { Values []string }
func Keyed(values []string) []*holder { return []*holder{{Values: values}} }
func Positional(values []string) []*holder { return []*holder{{values}} }
`)
	for _, name := range []string{"Keyed", "Positional"} {
		effect := collectionEffectNamed(t, pkg, name)
		if !effect.Complete || !slices.ContainsFunc(effect.Actions, func(action program.StorageAction) bool {
			return action.Kind == program.StorageRetain && action.From.Root.Kind == program.RootParameter && slices.ContainsFunc(action.To.Steps, func(step program.StorageStep) bool {
				return step.Kind == "field" && step.Name == "Values" && step.Field == path+".holder.Values"
			})
		}) {
			t.Errorf("%s loses its elided pointer field's storage identity: %#v", name, effect)
		}
	}
}

func TestCollectionEffectsKeepIncomingBoxedParameters(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/incomingboxed"
	pkg := collectionSummary(t, path, `package incomingboxed
func Consume(value any, ids []string) {}
func Forward(value any, ids []string) { if value == nil { value = "" }; Consume(value, ids) }
func Local(ids []string) { var value any = ""; Consume(value, ids) }
`)
	for _, test := range []struct {
		name     string
		complete bool
	}{{"Forward", false}, {"Local", true}} {
		effect := collectionEffectNamed(t, pkg, test.name)
		found := false
		for _, call := range effect.Calls {
			if call.Callee.Name != "Consume" {
				continue
			}
			for _, argument := range call.Arguments {
				if argument.Slot == 0 {
					found = true
					if argument.Complete != test.complete || !slices.Equal(argument.Types, []string{"string"}) {
						t.Errorf("%s argument alternatives = %#v", test.name, argument)
					}
					if !test.complete && !slices.ContainsFunc(argument.Paths, func(storage program.StoragePath) bool {
						return storage.Root.Kind == program.RootParameter && storage.Root.Slot == 0
					}) {
						t.Errorf("%s loses its unresolved incoming parameter identity", test.name)
					}
				}
			}
		}
		if !found || !effect.Complete {
			t.Errorf("%s loses its call or confuses formal opacity with unsupported storage: %#v", test.name, effect)
		}
	}
}

func TestCollectionEffectsKeepRangeAssignedAlternatives(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/rangealternatives"
	pkg := collectionSummary(t, path, `package rangealternatives
type Named string
func Consume(value any) {}
func Key(value any, input map[Named]bool) { if value == nil { value = "" }; for value = range input {}; Consume(value) }
func Value(value any, input []Named) { if value == nil { value = "" }; for _, value = range input {}; Consume(value) }
func BuiltinKey(value any, input []Named) { if value == nil { value = "" }; for value = range input {}; Consume(value) }
`)
	for _, test := range []struct {
		name, concrete string
		complete       bool
		sourced        bool
	}{
		{"Key", path + ".Named", false, false},
		{"Value", path + ".Named", false, true},
		{"BuiltinKey", "int", true, false},
	} {
		effect := collectionEffectNamed(t, pkg, test.name)
		if !effect.Complete || !slices.ContainsFunc(effect.Values, func(value program.StorageValue) bool {
			return value.Path.Root.Kind == program.RootParameter && value.Path.Root.Slot == 0 &&
				value.Type == test.concrete && slices.Equal(value.Types, []string{test.concrete}) &&
				value.Complete == test.complete && (len(value.Sources) > 0) == test.sourced
		}) {
			t.Errorf("%s loses the assigned iteration alternative: %#v", test.name, effect)
		}
	}
}

func TestCollectionEffectsKeepEncoderHookBackingWrites(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/hookstorage"
	pkg := collectionSummary(t, path, `package hookstorage
type plans struct { TryWrapEncodePlanFuncs []func() }
func Indexed(left, right *plans) { left.TryWrapEncodePlanFuncs[0] = right.TryWrapEncodePlanFuncs[0] }
func Aliased(left, right *plans) { hooks := left.TryWrapEncodePlanFuncs; hooks[0] = right.TryWrapEncodePlanFuncs[0] }
func Copied(left, right *plans) { copy(left.TryWrapEncodePlanFuncs, right.TryWrapEncodePlanFuncs) }
func Appended(left, right *plans) { hooks := left.TryWrapEncodePlanFuncs; hooks = append(hooks, right.TryWrapEncodePlanFuncs[0]); _ = hooks }
func Cleared(left *plans) { clear(left.TryWrapEncodePlanFuncs) }
func Addressed(left *plans) *[]func() { return &left.TryWrapEncodePlanFuncs }
func Captured(left *plans) func() { hooks := left.TryWrapEncodePlanFuncs; return func() { hooks[0] = nil } }
func Escape(left *plans) []func() { return left.TryWrapEncodePlanFuncs }
func Observe(left *plans) int { return len(left.TryWrapEncodePlanFuncs) }
`)
	for _, name := range []string{"Indexed", "Aliased", "Copied", "Appended", "Cleared", "Addressed", "Captured", "Escape"} {
		if !slices.ContainsFunc(pkg.CollectionHooks, func(hook program.CollectionHook) bool {
			return hook.Kind == "TryWrapEncodePlanFuncs" && hook.Function.Name == name && hook.Code != ""
		}) {
			t.Errorf("%s loses its controlled hook write or escape", name)
		}
	}
	if slices.ContainsFunc(pkg.CollectionHooks, func(hook program.CollectionHook) bool {
		return hook.Function.Name == "Observe"
	}) {
		t.Error("observing a hook length is recorded as changing hook configuration")
	}
}

func TestCollectionEffectsKeepContextFallbackAlternative(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/contextstorage"
	pkg := collectionSummary(t, path, `package contextstorage
import "context"
type key struct{}
func mutate(values []string) { values[0] = "changed" }
func Pure(ctx context.Context, values []string) { callback, _ := ctx.Value(key{}).(func([]string)); if callback != nil { callback(values) } }
func Fallback(ctx context.Context, values []string) { callback, _ := ctx.Value(key{}).(func([]string)); if callback == nil { callback = mutate }; callback(values) }
`)
	pure, fallback := collectionEffectNamed(t, pkg, "Pure"), collectionEffectNamed(t, pkg, "Fallback")
	if !slices.ContainsFunc(pure.Calls, func(call program.StorageCall) bool { return call.Dynamic && len(call.Conditions) > 0 }) {
		t.Fatal("a pure context callback loses its verified exclusion condition")
	}
	if !slices.ContainsFunc(fallback.Calls, func(call program.StorageCall) bool {
		return call.Dynamic && len(call.Conditions) == 0 && len(call.FuncStorage) > 0
	}) || len(fallback.Conditions) != 0 {
		t.Fatalf("excluding a context callback also excludes its fallback: %#v", fallback)
	}
	if !slices.ContainsFunc(fallback.CallbackValues, func(value program.CollectionCallbackValue) bool {
		return value.Function.Name == "mutate" && value.Complete
	}) {
		t.Fatal("a mixed context callback loses its mutating fallback supplier")
	}
}

func TestCollectionEffectsDistinguishExplicitInitializers(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/initeffects"
	dir, cleanup, err := analysistest.WriteFiles(map[string]string{
		path + "/first.go": `package initeffects
var Values []string
func fill(values []string) { values[0] = "changed" }
func init() { Values = []string{"title"}; fill(Values); func() { fill(Values) }() }
func init() { func() {}() }
`,
		path + "/second.go": `package initeffects
func init() { func() {}() }
`,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	var pkg *program.Package
	analyzer := &analysis.Analyzer{Name: "initeffects", Doc: "reads initializer collection effects", Requires: []*analysis.Analyzer{program.Analyzer}, Run: func(pass *analysis.Pass) (any, error) {
		for _, each := range pass.ResultOf[program.Analyzer].(*program.Result).Summary.Packages {
			if each.Path == path {
				pkg = each
			}
		}
		return nil, nil
	}}
	analysistest.Run(t, dir, analyzer, path)
	if pkg == nil {
		t.Fatal("no initializer package summary")
	}
	seen := map[program.Ref]bool{}
	initializers, literals, uses := 0, 0, 0
	for _, effect := range pkg.CollectionEffects {
		if seen[effect.Function] {
			t.Errorf("distinct effect declarations share %v", effect.Function)
		}
		seen[effect.Function] = true
		if strings.Contains(effect.Function.Name, "$literal") {
			literals++
		} else if effect.Function.Name != "fill" {
			initializers++
			if slices.ContainsFunc(effect.Calls, func(call program.StorageCall) bool {
				return call.Callee.Name == "fill" && slices.ContainsFunc(call.Bindings, func(binding program.StorageBinding) bool {
					return binding.From.Root.Kind == program.RootPackageVar && strings.HasSuffix(binding.From.Root.Name, ".Values")
				})
			}) {
				uses++
			}
		}
	}
	if initializers != 3 || literals != 3 || uses != 1 {
		t.Fatalf("initializer effects = %d, literals = %d, package uses = %d; want 3, 3, 1", initializers, literals, uses)
	}
}

func collectionEffectNamed(t *testing.T, pkg *program.Package, name string) program.CollectionEffect {
	t.Helper()
	for _, effect := range pkg.CollectionEffects {
		if effect.Function.Name == name {
			return effect
		}
	}
	t.Fatalf("no collection effect for %s", name)
	return program.CollectionEffect{}
}
