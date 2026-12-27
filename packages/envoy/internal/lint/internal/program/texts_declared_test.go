package program_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

func TestADeclarationTakesTheResultItNames(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/declaredresults"
	pkg := collectionSummary(t, path, `package declaredresults

func rules(event string) (parts []string, guard, facts string) {
	guard = "stored.at <= excluded.at"
	facts = "excluded.facts"
	if event != "" {
		facts = "stored.facts"
	}
	return []string{"excluded.head"}, guard, facts
}
func named() (string, error) { return "select 1", nil }

var parts, guard, facts = rules("$1")
var only, failed = named()
`)
	results := textFunc(t, pkg, path+".rules").Results
	for index, row := range []struct {
		name  string
		texts []string
	}{
		{"parts", []string{"excluded.head"}},
		{"guard", []string{"stored.at <= excluded.at"}},
		{"facts", []string{"excluded.facts", "stored.facts"}},
	} {
		declared := textDecl(t, pkg, path+"."+row.name).Value
		if declared.Kind != program.TextCall || declared.Name != path+".rules" || declared.Result != index+1 {
			t.Fatalf("%s is declared as %#v, want result %d of rules", row.name, declared, index+1)
		}
		var texts []string
		visit(results[declared.Result-1], func(text program.Text) {
			if text.Kind == program.TextConst {
				texts = append(texts, text.Name)
			}
		})
		if !slices.Equal(texts, row.texts) {
			t.Errorf("the result %s takes holds the texts %q, want %q alone", row.name, texts, row.texts)
		}
	}
	if declared := textDecl(t, pkg, path+".only").Value; declared.Name != path+".named" || declared.Result != 0 {
		t.Errorf("a declaration of a call's one text is %#v, want the call's Returns", declared)
	}
	if fn := textFunc(t, pkg, path+".named"); fn.Results != nil {
		t.Errorf("a function with one text result keeps it twice: %#v", fn)
	}
}

func TestOnlyAnInitFunctionsOwnAssignmentIsInitAssigned(t *testing.T) {
	t.Parallel()
	const path = "github.com/sjawhar/envoy/internal/initassigned"
	pkg := collectionSummary(t, path, `package initassigned

var standing, grown, both, helped, literal, addressed, late []string

type registry struct{}

func (registry) init() { late = nil }
func init() {
	standing = []string{"a"}
	grown = append(grown, "a")
	both = []string{"a"}
	help()
	func() { literal = []string{"a"} }()
	addressed = []string{"a"}
	keep(&addressed)
}
func help() { helped = []string{"a"} }
func set() { both = nil }
func keep(*[]string) {}
`)
	named := func(variables ...string) []string {
		for index := range variables {
			variables[index] = path + "." + variables[index]
		}
		return variables
	}
	if want := named("addressed", "both", "grown", "helped", "late", "literal", "standing"); !slices.Equal(pkg.AssignedVars, want) {
		t.Errorf("the package assigns %q, want %q", pkg.AssignedVars, want)
	}
	if want := named("grown", "standing"); !slices.Equal(pkg.InitAssignedVars, want) {
		t.Errorf("init alone assigns %q, want %q", pkg.InitAssignedVars, want)
	}
}
