package capabilitycensus

import (
	"reflect"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

func TestInitializationUnionReachesEveryDeclarationConsumer(t *testing.T) {
	t.Parallel()
	const source = `package initunion
import "strings"
var values []string
var early = strings.Join(values, ",")
func init() { values = []string{"one"} }
func normal() string { return strings.Join(values, ",") }
`
	code, path := initializationCode(t, source)
	declared, failures, assigned := code.effectiveDeclaration(path + ".values")
	if declared == nil || len(failures) != 0 || assigned || declared.Value.Kind != program.TextAll || len(declared.Value.Of) < 2 {
		t.Fatalf("declaration has no unconditional nil/value union: %#v, %q, assigned %t", declared, failures, assigned)
	}
	if declared.Value.Of[0].Kind != program.TextDeps || declared.Value.Of[0].Name != "nil collection" {
		t.Errorf("an early read loses its nil alternative: %#v", declared.Value)
	}
	if !code.assigned[path+".values"] {
		t.Error("derived initialization erased AssignedVars")
	}
	before := *code.decls[path+".values"]
	for _, name := range []string{"early", "normal"} {
		var hash string
		if name == "early" {
			hash, _ = code.pinned("initunion.early")
		} else {
			hash = initializationHash(code, path+".normal")
		}
		if hash == "" {
			t.Errorf("%s receives no usable unconditional declaration proof", name)
		}
	}
	if !reflect.DeepEqual(before, *code.decls[path+".values"]) {
		t.Error("a consumer changed the source declaration fact")
	}
	if changed, _ := initializationCode(t, strings.Replace(source, `"one"`, `"two"`, 1)); initializationHash(changed, path+".normal") == initializationHash(code, path+".normal") {
		t.Error("changing the init RHS does not move the ordinary function pin")
	}
}

func TestInitializationStoresRefuseMutationCyclesAndUnsafeAlternatives(t *testing.T) {
	t.Parallel()
	const source = `package initunion
import ("strings"; "slices")
var values []string
func init() { values = []string{"one"} }
func normal() string { return strings.Join(values, ",") }
`
	for _, row := range []struct {
		name, addition string
		safe           bool
	}{
		{"later store", `func change() { values = []string{"two"} }`, false},
		{"indexed store", `func change() { values[0] = "two" }`, false},
		{"aliased store", `func change() { alias := values[:]; alias[0] = "two" }`, false},
		{"unknown call", `func unknown([]string); func change() { unknown(values) }`, false},
		{"view binding", `func change() { alias := values[:]; _ = alias }`, true},
		{"clone write", `func change() { alias := slices.Clone(values); alias[0] = "two" }`, true},
		{"executed cycle", `func cycle() []string { return values }; func init() { values = cycle() }`, false},
		{"unsafe alternative", `func unknown() []string; func init() { values = unknown() }`, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			code, path := initializationCode(t, source+"\n"+row.addition+"\nvar _ = slices.Clone[[]string]\n")
			if hash := initializationHash(code, path+".normal"); (hash != "") != row.safe {
				t.Errorf("function hash %q, safe %t; an unsafe alternative must poison every hash", hash, row.safe)
			}
		})
	}
}

func TestInitializationRegistryPinsKeysHelpersAndOrdering(t *testing.T) {
	t.Parallel()
	const source = `package initunion
import ("maps"; "slices"; "strings")
const key = "one"
var registry = map[string]func() string{key: func() string { return strings.Join(values, ",") }}
var values []string
func build() []string { return slices.Sorted(maps.Keys(registry)) }
func init() { values = build() }
func normal() string { return strings.Join(values, ",") }
`
	code, path := initializationCode(t, source)
	baseline := initializationHash(code, path+".normal")
	if baseline == "" {
		t.Fatal("key-only initialization cannot close a lexical function-value cycle")
	}
	for _, row := range []struct{ name, from, to string }{
		{"key", `key = "one"`, `key = "two"`},
		{"helper", `return slices.Sorted(maps.Keys(registry))`, `result := slices.Sorted(maps.Keys(registry)); return result`},
		{"init order", `func init() { values = build() }`, `func init() {} ; func init() { values = build() }`},
	} {
		t.Run(row.name, func(t *testing.T) {
			changed, _ := initializationCode(t, strings.Replace(source, row.from, row.to, 1))
			if got := initializationHash(changed, path+".normal"); got == "" || got == baseline {
				t.Errorf("changed initialization identity has hash %q, baseline %q", got, baseline)
			}
		})
	}
	for _, mutation := range []string{`func change() { registry["two"] = func() string { return "two" } }`, `func change() { delete(registry, key) }`, `func change() { clear(registry) }`, `func unknown(map[string]func() string); func change() { unknown(registry) }`} {
		changed, _ := initializationCode(t, source+"\n"+mutation)
		if got := initializationHash(changed, path+".normal"); got != "" {
			t.Errorf("registry mutation/escape supplies usable hash %q", got)
		}
	}
	if !code.assigned[path+".values"] {
		t.Error("the registry proof removed the original assignment inventory")
	}
}

func TestInitializationScalarUnionAndPointerReceiverMutation(t *testing.T) {
	t.Parallel()
	const source = `package initunion
type label string
var order label = "declared"
func init() { order = "initial" }
func normal() string { return string(order) }
`
	for _, row := range []struct {
		name, addition string
		valid          bool
	}{
		{"finite stores", "", true},
		{"pointer receiver", `func (value *label) set(next string) { *value = label(next) }; func change() { order.set("later") }`, false},
		{"bound pointer receiver", `func (value *label) set(next string) { *value = label(next) }; func change() { set := order.set; set("later") }`, false},
		{"value receiver", `func (value label) set(next string) { value = label(next) }; func change() { order.set("later") }`, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			code, path := initializationCode(t, source+row.addition)
			declared, failures, _ := code.effectiveDeclaration(path + ".order")
			if declared == nil {
				t.Fatal("the scalar supplier has no effective declaration")
			}
			want := program.Text{Kind: program.TextAll, Of: []program.Text{
				{Kind: program.TextConst},
				{Kind: program.TextConst, Name: "declared"},
				{Kind: program.TextConst, Name: "initial"},
			}}
			if !reflect.DeepEqual(declared.Value, want) {
				t.Errorf("phase-independent values %#v, want %#v", declared.Value, want)
			}
			if got := initializationHash(code, path+".normal"); (got != "") != row.valid {
				t.Errorf("scalar supplier hash %q, want valid %t; failures %q", got, row.valid, failures)
			}
			if !row.valid && !strings.Contains(strings.Join(failures, "\n"), path+".order") {
				t.Errorf("the refusal loses its scalar supplier: %q", failures)
			}
			if !code.assigned[path+".order"] {
				t.Error("the immutable assignment inventory lost the scalar store")
			}
		})
	}
}

func TestInitializationRegistryStorageRefusalReachesPins(t *testing.T) {
	t.Parallel()
	const source = `package initunion
import ("maps"; "slices"; "strings")
type entries map[string]int
var registry = entries{"one": 1}
var values []string
func build() []string { return slices.Sorted(maps.Keys(registry)) }
func init() { values = build() }
func normal() string { return strings.Join(values, ",") }
`
	for _, row := range []struct {
		name, addition string
		valid          bool
	}{
		{"key reader", `func count(value entries) int { return len(value) }; var size = count(registry)`, true},
		{"method", `func (value entries) add() { value["extra"] = 1 }; func change() { registry.add() }`, false},
		{"increment", `func change() { registry["extra"]++ }`, false},
		{"range", `func change() { for registry["extra"] = range []int{1} {} }`, false},
		{"field alias", `var holder struct { values entries }; func change() { holder.values = registry; holder.values["extra"] = 1 }`, false},
		{"element alias", `var holder [1]entries; func change() { holder[0] = registry; holder[0]["extra"] = 1 }`, false},
		{"unknown use", `var boxed any = registry`, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			code, path := initializationCode(t, source+row.addition)
			if got := initializationHash(code, path+".normal"); (got != "") != row.valid {
				t.Errorf("registry supplier hash %q, want valid %t", got, row.valid)
			}
			if !row.valid {
				_, failures, _ := code.effectiveDeclaration(path + ".values")
				if !strings.Contains(strings.Join(failures, "\n"), path+".values") {
					t.Errorf("the refusal loses its initialized supplier: %q", failures)
				}
			}
		})
	}
}

func TestInitializationSelectedMapAndSeededFilterRefusePins(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, source string }{
		{"selected map", `package initunion
import ("maps"; "slices"; "strings")
var outer = map[string]map[string]int{"outer": {"inner": 1}}
var values []string
func init() { values = slices.Sorted(maps.Keys(outer["outer"])) }
func normal() string { return strings.Join(values, ",") }
`},
		{"seeded filter", `package initunion
import ("maps"; "slices"; "strings")
var registry = map[string]int{"one": 1}
var values []string
func filtered(result []string, keep func(int) bool) []string {
for _, key := range slices.Sorted(maps.Keys(registry)) { if keep(registry[key]) { result = append(result, key) } }
return result
}
func init() { values = filtered([]string{"extra"}, func(value int) bool { return value > 0 }) }
func normal() string { return strings.Join(values, ",") }
`},
	} {
		t.Run(row.name, func(t *testing.T) {
			code, path := initializationCode(t, row.source)
			if got := initializationHash(code, path+".normal"); got != "" {
				t.Errorf("uncertified key supplier receives hash %q", got)
			}
			_, failures, _ := code.effectiveDeclaration(path + ".values")
			if !strings.Contains(strings.Join(failures, "\n"), path+".values") {
				t.Errorf("the refusal loses its initialized supplier: %q", failures)
			}
		})
	}
}

func initializationCode(t *testing.T, source string) (*builtCode, string) {
	t.Helper()
	const path = "github.com/sjawhar/envoy/internal/initunion"
	dir, cleanup, err := analysistest.WriteFiles(map[string]string{path + "/initialization.go": source})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	var prog *program.Program
	analyzer := &analysis.Analyzer{Name: "initunion", Doc: "reads unconditional initialization dependencies", Requires: []*analysis.Analyzer{program.Analyzer}, Run: func(pass *analysis.Pass) (any, error) {
		prog = pass.ResultOf[program.Analyzer].(*program.Result).Program()
		return nil, nil
	}}
	analysistest.Run(t, dir, analyzer, path)
	if prog == nil {
		t.Fatal("the analyzer produced no initialization program")
	}
	return newBuiltCode(prog), path
}

func initializationHash(code *builtCode, name string) string {
	fn := code.funcs[name]
	if fn == nil {
		return ""
	}
	lines := map[string]bool{"func " + fn.Name + " " + fn.Code: true}
	if _, unread := code.followFrom(fn, program.Text{Kind: program.TextAll, Of: fn.Returns}, lines, false); len(unread) > 0 {
		return ""
	}
	return linesHash(lines)
}
