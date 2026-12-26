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
