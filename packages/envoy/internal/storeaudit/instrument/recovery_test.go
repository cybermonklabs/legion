package instrument

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"testing"
)

const dependency = `package dependency

type Handler struct{}

type Closer interface{ Close() }

func Direct() { recover() }

func Parenthesized() { _ = (recover)() }

func (*Handler) Method() {
	if true {
		_ = recover()
	}
}

func Nested() {
	func() { recover() }()
}

func Shadowed() {
	recover := func() any { return nil }
	_ = recover()
}

func Parameter(recover func() any) { recover() }

func Quiet() {}

func Bodyless()
`

func TestRelayReadsADependencysExactBody(t *testing.T) {
	c, pkg := dependencyCensus(t, dependency)
	for _, row := range []struct {
		name  string
		relay bool
	}{
		{"Direct", true}, {"Parenthesized", true}, {"Nested", false}, {"Shadowed", false},
		{"Parameter", false}, {"Quiet", false}, {"Bodyless", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			relay, reason, err := c.relay(pkg.Scope().Lookup(row.name).(*types.Func))
			if err != nil || relay != row.relay || reason == "" {
				t.Fatalf("relay = %t (%s), error %v, want %t with a reason", relay, reason, err, row.relay)
			}
		})
	}
	for _, row := range []struct {
		name, method string
	}{{"Handler", "Method"}, {"Closer", "Close"}} {
		t.Run(row.name+"."+row.method, func(t *testing.T) {
			object, _, _ := types.LookupFieldOrMethod(types.NewPointer(pkg.Scope().Lookup(row.name).Type()), true, pkg, row.method)
			if row.name == "Closer" {
				object, _, _ = types.LookupFieldOrMethod(pkg.Scope().Lookup(row.name).Type(), true, pkg, row.method)
			}
			if relay, reason, err := c.relay(object.(*types.Func)); err != nil || !relay {
				t.Fatalf("relay = %t (%s), error %v, want a relay", relay, reason, err)
			}
		})
	}
}

func TestRelayIgnoresAPackagesOwnRecover(t *testing.T) {
	c, pkg := dependencyCensus(t, "package dependency\n\nfunc recover() any { return nil }\n\nfunc Calls() { recover() }\n")
	if relay, reason, err := c.relay(pkg.Scope().Lookup("Calls").(*types.Func)); err != nil || relay {
		t.Fatalf("relay = %t (%s), error %v, want forwarding", relay, reason, err)
	}
}

// dependencyCensus typechecks source as the loader does a dependency: declarations alone.
func dependencyCensus(t *testing.T, source string) (*census, *types.Package) {
	t.Helper()
	name := filepath.Join(t.TempDir(), "dependency.go")
	if err := os.WriteFile(name, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	p := &program{fset: token.NewFileSet(), bodies: map[string]*ast.File{}}
	file, err := parser.ParseFile(p.fset, name, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	settings := types.Config{IgnoreFuncBodies: true}
	pkg, err := settings.Check("dependency", p.fset, []*ast.File{file}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return &census{program: p, byFunc: map[*types.Func]*callable{}}, pkg
}
