package summary

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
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
		"third.runner": usesRun, "third.Calls": usesRun, "third.Asserts": usesRun, "third.ByValue": usesRun, "third.ByGeneric": usesRun,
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

// The body of a type of Run has a parameter of that type nowhere but in a generic type of its own.
func TestATypeThatHoldsItselfHoldsRunOnlyByAnotherPart(t *testing.T) {
	_, testingPkg := check(t, nil, "testing", map[string]string{"testing.go": testingWithRun})
	_, pkg := check(t, pkgs{"testing": testingPkg}, "p", map[string]string{"p.go": `package p

import "testing"

type run = func(name string, f func(*testing.T)) bool

type Tree[E any] struct { Kids []Tree[E]; Up *Tree[E]; E E }

type Pair[K, V any] struct { F func(K, V) bool }

type Named struct { F run }

var (
	Yes1 Tree[run]
	Yes2 map[string][]Pair[string, func(*testing.T)]
	Yes3 func(fs ...run)
	Yes4 chan *run
	No1  Tree[int]
	No2  Pair[string, int]
	No3  Tree[Named]
	No4  func(name string, f func(*testing.T)) int
)
`})
	for _, name := range pkg.Scope().Names() {
		if v, ok := pkg.Scope().Lookup(name).(*types.Var); ok && holdsRun(v.Type()) != strings.HasPrefix(name, "Yes") {
			t.Errorf("%s of the type %s holds the method Run: %t", name, v.Type(), holdsRun(v.Type()))
		}
	}
}
