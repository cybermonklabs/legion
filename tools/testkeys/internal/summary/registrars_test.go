package summary

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"
	"testing"
)

const testingWithRun = `package testing

type T struct{}

func (*T) Run(name string, f func(*T)) bool { return true }

func (*T) Errorf(format string, args ...any) {}
`

const deeperSource = `package deeper

import "testing"

func Stops(t interface{ Errorf(format string, args ...any) }) { t.Errorf("x") }

func Asserts(t any) { t.(*testing.T).Run("x", nil) }

func Suite(t *testing.T) { t.Run("deep", func(t *testing.T) {}) }
`

const thirdSource = `package third

import (
	"deeper"
	"testing"
)

type TestingT interface { Errorf(format string, args ...any) }

type runner interface { Run(name string, f func(*testing.T)) bool }

type box struct { t TestingT }

var kept TestingT

var hook = Calls

var table = map[string]func(t *testing.T){"x": Calls}

const name = "x"

func Reports(t TestingT) { t.Errorf("x"); deeper.Stops(t); kept = t; _ = box{t} }

func Calls(t *testing.T) { t.Run(name, func(t *testing.T) {}) }

func Asserts(t any) { t.(runner).Run("x", nil) }

func ByValue(t *testing.T) { run := t.Run; _ = run }

func ByGeneric[K comparable, V any](m map[K]V, f func(K, V) bool) { for k, v := range m { f(k, v) } }

func Compares[E any](x, y E, f func(E, E) bool) bool { return f(x, y) }

func Returns() any { return Calls }

func Hooked() any { return hook }

func Tabled() any { return table }

func Deeper(t any) { deeper.Asserts(t) }

func Circle(n int) { Circle(n - 1); round(n) }

func round(n int) { Circle(n); Calls(nil) }

type Checker struct{}

func (Checker) Check(t *testing.T) { Calls(t) }

func (Checker) Name() string { return name }

type Holder struct{ Checker }

func NewHolder() any { return Holder{} }

type Quiet struct{ T TestingT }

func (q Quiet) Report() { Reports(q.T) }

func Suite(t *testing.T) {
	t.Run("a", func(t *testing.T) { t.Run("b", func(t *testing.T) {}); part(t) })
	for range 2 { t.Run("looped", named) }
	deeper.Suite(t)
	part(t)
	Suite(t)
}

func part(t *testing.T) { t.Run("part", func(t *testing.T) {}) }

func named(t *testing.T) { t.Run("named", func(t *testing.T) {}) }
`

// registrarsOf type-checks packages that import one another in this order, and gives what
// Registrars says of the last with those of the ones before it.
func registrarsOf(t *testing.T, sources ...[2]string) map[string]Registrar {
	t.Helper()
	fset, loaded, all := token.NewFileSet(), pkgs{}, map[string]Registrar{}
	var last map[string]Registrar
	for _, s := range sources {
		path := s[0]
		f, err := parser.ParseFile(fset, path+".go", s[1], parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{},
			Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
		if loaded[path], err = (&types.Config{Importer: loaded}).Check(path, fset, []*ast.File{f}, info); err != nil {
			t.Fatal(err)
		}
		if path != "testing" {
			last = Registrars(&Package{Path: path, Fset: fset, Files: []File{{Name: path + ".go", AST: f}}, Info: info, Registrars: all})
			maps.Copy(all, last)
		}
	}
	return last
}

// A declaration of another module is a Registrar where its code has a use for the method Run, or
// leads to a declaration that has.
func TestRegistrarsAreTheDeclarationsThatLeadToRun(t *testing.T) {
	got := registrarsOf(t, [2]string{"testing", testingWithRun}, [2]string{"deeper", deeperSource}, [2]string{"third", thirdSource})
	const calls = "uses third.Calls, which " + usesRun
	want := map[string]string{
		"third.runner": usesRun, "third.Calls": usesRun, "third.Asserts": usesRun, "third.ByValue": usesRun,
		"third.Suite": usesRun, "third.part": usesRun, "third.named": usesRun,
		"third.hook": calls, "third.table": calls, "third.Returns": calls, "third.round": calls, "third.(Checker).Check": calls,
		"third.Hooked":         "uses third.hook, which " + calls,
		"third.Tabled":         "uses third.table, which " + calls,
		"third.Circle":         "uses third.round, which " + calls,
		"third.Checker":        "uses third.(Checker).Check, which " + calls,
		"third.(Checker).Name": "uses third.Checker, which uses third.(Checker).Check, which " + calls,
		"third.Holder":         "uses third.Checker, which uses third.(Checker).Check, which " + calls,
		"third.NewHolder":      "uses third.Holder, which uses third.Checker, which uses third.(Checker).Check, which " + calls,
		"third.Deeper":         "uses deeper.Asserts, which " + usesRun,
	}
	for id, r := range got {
		if why, listed := want[id]; !listed || why != r.Why {
			t.Errorf("%s %q, want %q", id, r.Why, why)
		}
	}
	for id := range want {
		if _, listed := got[id]; !listed {
			t.Errorf("%s is no Registrar", id)
		}
	}
	if names := items(got["third.Suite"].Items); names != "a(b part) looped(named) deep part" {
		t.Errorf("third.Suite registers %q, want the names of its own code, of its helpers and of the other package's function", names)
	}
}

// Initialization that uses a Registrar can give it to any code, so it counts for the whole binary.
func TestTheInitializationThatUsesARegistrarIsOne(t *testing.T) {
	const head = "package p\n\nimport \"testing\"\n\nfunc take(t *testing.T) { t.Run(\"x\", nil) }\n\nfunc give(f any) bool { return true }\n\nvar hook any\n\n"
	for source, initializes := range map[string]bool{
		"func init() { hook = take }":        true,
		"var _ = give(take)":                 true,
		"var given, other = give(take), 1":   true,
		"var kept = take":                    false,
		"var _ func(t *testing.T) = take":    false,
		"func init() { hook = give }":        false,
		"var made = give(1)":                 false,
		"func Init() { hook = take }":        false,
		"type T struct{}\n\nvar _ any = T{}": false,
		"var all = []func(*testing.T){take}": false,
	} {
		got := registrarsOf(t, [2]string{"testing", testingWithRun}, [2]string{"p", head + source + "\n"})
		if why := initRegistrar(got); (why != "") != initializes {
			t.Errorf("%s: the reason for the whole binary is %q, want one: %t", source, why, initializes)
		} else if initializes && !strings.HasPrefix(why, "the binary runs the initialization of p, which uses p.take, which ") {
			t.Errorf("%s: the reason for the whole binary is %q", source, why)
		}
	}
	if why := initRegistrar(Unread("q", "does not type-check: x")); why != "the binary runs the initialization of q, which does not type-check: x" {
		t.Errorf("the reason of a package that cannot be read is %q", why)
	}
}

const genericSource = `package generic

func Constrained[R interface{ Run(N, B) bool }, N, B any](r R, n N, b B) { r.Run(n, b) }

func Asserted[T any](v T) { any(v).(interface{ Run(string, func(T)) bool }).Run("x", nil) }

func OfElem[E any](v *E) { any(v).(interface{ Run(string, func(*E)) bool }).Run("x", nil) }

type Runner[B any] interface{ Run(name string, b B) (ok bool) }

func Named[B any](v any, b B) { v.(Runner[B]).Run("x", b) }

func Calls[K, V any](f func(K, V) bool, k K, v V) bool { return f(k, v) }

func Starts[R interface{ Run(n int) error }](r R) error { return r.Run(1) }

func Counts[R interface{ Run(name string, n int) bool }](r R) bool { return r.Run("x", 1) }

type pool[K, V any] struct{}

func (pool[K, V]) Run(k K, v V) bool { return false }

func Pools() bool { return pool[string, int]{}.Run("x", 1) }
`

// Generic code can call Run in a package that does not import testing. It names the method in an
// interface then; a function that it is given is one that other code took as a value.
func TestGenericCodeIsARegistrarWhereItNamesRunInAnInterface(t *testing.T) {
	got := slices.Sorted(maps.Keys(registrarsOf(t, [2]string{"testing", testingWithRun}, [2]string{"generic", genericSource})))
	if want := []string{"generic.Asserted", "generic.Constrained", "generic.Named", "generic.OfElem", "generic.Runner"}; !slices.Equal(got, want) {
		t.Errorf("the Registrars are %v, want %v", got, want)
	}
	for source, may := range map[string]bool{
		genericSource: true,
		"package p\n\ntype I interface{ Run() }\n":                                                        false,
		"package p\n\ntype I interface{ Do(a, b int) bool }\n\nfunc Run(a, b int) bool { return true }\n": false,
		"package p\n\nfunc f(v any) { _ = v.(interface{ error; comparable; Run(a, b int) (c bool) }) }\n": true,
		// A function type in a constraint is an element of the interface with no name.
		"package p\n\nfunc F[T interface{ func(string, int) bool }]() {}\n":                        false,
		"package p\n\nfunc F[T interface{ func(int); Run(a, b int) bool }](t T) { t.Run(1, 2) }\n": true,
	} {
		f, err := parser.ParseFile(token.NewFileSet(), "p.go", source, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		if got := MayHoldRegistrars([]*ast.File{f}); got != may {
			t.Errorf("MayHoldRegistrars says %t of %q, want %t", got, source, may)
		}
	}
}
