package summary

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"testing"
)

// The method set of a real *testing.T has nothing that Handed reads beyond these methods.
const testingMethods = `package testing

type T struct{}

type TB interface { Errorf(format string, args ...any); FailNow(); Helper(); private() }

func (*T) Run(name string, f func(*T)) bool { return true }

func (*T) Cleanup(f func()) {}

func (*T) Errorf(format string, args ...any) {}

func (*T) FailNow() {}

func (*T) Failed() bool { return false }

func (*T) Helper() {}

func (*T) Name() string { return "" }

func (*T) private() {}
`

const third = `package third

import (
	"deeper"
	"testing"
)

type TestingT interface { Errorf(format string, args ...any); FailNow() }

type helper interface { Helper() }

type runner interface { Run(name string, f func(*testing.T)) bool }

type box struct { t TestingT }

type hook interface { Do(t TestingT) }

var kept TestingT

var hooks hook

var call = func(t TestingT) {}

func Reports(t TestingT) {
	if h, ok := t.(helper); ok {
		h.Helper()
	}
	if n, ok := t.(interface { Name() string }); ok && t != nil {
		t.Errorf("%s", n.Name())
	}
	(t).FailNow()
}

func Passes(t TestingT) { Reports(t); deeper.Stops(t); Passes(t) }

func Later(t *testing.T) {
	t.Cleanup(func() { t.Errorf("late") })
	go func() { _ = t.Failed() }()
	log := t.Errorf
	log("x")
}

func Again(t TestingT) { var u TestingT; u = t; v := TestingT(u); v.FailNow() }

func Clauses(t TestingT) {
	switch u := t.(type) {
	case helper:
		u.Helper()
	default:
		u.FailNow()
	}
}

func Runs(t *testing.T) { t.Run("x", func(t *testing.T) {}) }

func Asserts(t TestingT) { if r, ok := t.(runner); ok { r.Run("x", nil) } }

func AssertsAtOnce(t TestingT) { t.(*testing.T).Run("x", nil) }

func Switches(t TestingT) {
	switch u := t.(type) {
	case helper:
		u.Helper()
	case *testing.T:
		u.Run("x", nil)
	}
}

func Aliases(t TestingT) { var u any; u = t; w := u; w.(*testing.T).Run("x", nil) }

func TakesRun(t *testing.T) { run := t.Run; run("x", nil) }

func Literal(t *testing.T) { func() { t.Run("x", nil) }() }

func Keeps(t TestingT) { kept = t }

func Boxes(t TestingT) { b := box{t}; b.t.FailNow() }

func BoxesByName(t TestingT) { _ = &box{t: t} }

func Fields(t TestingT) { var b box; b.t = t }

func Returns(t TestingT) TestingT { return t }

func ReturnsByName(t TestingT) (out TestingT) { out = t; return }

func LiteralReturnsByName(t TestingT) { _ = func() (out TestingT) { out = t; return }() }

func Sends(t TestingT, c chan TestingT) { c <- t }

func Points(t TestingT) { p := &t; _ = p }

func Appends(t TestingT) { _ = append([]TestingT{}, t) }

func Ranges(t TestingT) { for _, u := range []TestingT{t} { u.FailNow() } }

func Hooks(t TestingT) { hooks.Do(t) }

func Calls(t TestingT) { call(t) }

func CallsLiteral(t TestingT) { func(u TestingT) { u.FailNow() }(t) }

func ByType(t TestingT) { TestingT.FailNow(t) }

func TakesAny(v any) {}

func GivesAny(t TestingT) { TakesAny(t) }

func Many(ts ...TestingT) {}

func GivesMany(t TestingT) { Many(t) }

func Generic[T TestingT](t T) {}

func GivesGeneric(t TestingT) { Generic(t) }

func Assembly(t TestingT)

func GivesAssembly(t TestingT) { Assembly(t) }

func GivesRuns(t *testing.T) { GivesRunsToo(t) }

func GivesRunsToo(t *testing.T) { Runs(t); GivesRuns(t) }

func GivesDeeper(t TestingT) { deeper.Asserts(t) }

func NoTest(err error) {}

func (b box) Method(t TestingT) { Reports(t) }

func (b *box) Keep(t TestingT) { b.t = t }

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

const deeperSource = `package deeper

import "testing"

func Stops(t interface{ FailNow() }) { t.FailNow() }

func Asserts(t interface{ FailNow() }) { t.(*testing.T).Run("x", nil) }

func Suite(t *testing.T) { t.Run("deep", func(t *testing.T) {}) }
`

// A function of another module leaves a test as its caller had it only where it calls methods of it
// other than Run, whatever type it has the test as, and puts it in no place that other code reads.
func TestHandedFollowsATestAndNotItsType(t *testing.T) {
	fset := token.NewFileSet()
	loaded, said := pkgs{}, map[string]map[string]Handing{}
	for _, p := range []struct{ path, source string }{{"testing", testingMethods}, {"deeper", deeperSource}, {"third", third}} {
		f, err := parser.ParseFile(fset, p.path+".go", p.source, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		info := &types.Info{
			Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{},
			Implicits: map[ast.Node]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{},
		}
		pkg, err := (&types.Config{Importer: loaded}).Check(p.path, fset, []*ast.File{f}, info)
		if err != nil {
			t.Fatal(err)
		}
		loaded[p.path] = pkg
		if takes := p.path != "testing"; TakesTest(pkg) != takes {
			t.Errorf("TakesTest says %t of %s, want %t", !takes, p.path, takes)
		}
		said[p.path] = Handed(&Package{Path: p.path, Fset: fset, Files: []File{{Name: p.path + ".go", AST: f}}, Info: info,
			Handed: func(fn *types.Func, param int) Handing { return said[fn.Pkg().Path()][HandedKey(fn, param)] }})
	}
	const runs, value, other = "calls its method Run", "keeps it in a value", "does something with it that the analysis does not follow"
	want := map[string]string{
		"Reports": "", "Passes": "", "Later": "", "Again": "", "Clauses": "",
		"Runs": runs, "Asserts": runs, "AssertsAtOnce": runs, "Switches": runs, "Aliases": runs, "TakesRun": runs, "Literal": runs,
		"Keeps": "keeps it in kept", "Boxes": value, "BoxesByName": value, "Fields": "keeps it in b.t", "Ranges": value,
		"Returns": "returns it", "ReturnsByName": "returns it", "LiteralReturnsByName": "returns it",
		"Sends": other, "Points": other,
		"Appends":       "gives it to append, which is no function that the source names",
		"Hooks":         "gives it to (third.hook).Do, which is a method of an interface",
		"Calls":         "gives it to call, which is no function that the source names",
		"CallsLiteral":  "gives it to (func(u TestingT) literal), which is no function that the source names",
		"ByType":        "gives it to (third.TestingT).FailNow, which is a method of an interface",
		"GivesAny":      "gives it to third.TakesAny, which " + notATest,
		"GivesMany":     "gives it to third.Many, which " + notATest,
		"GivesGeneric":  "gives it to third.Generic, which " + notATest,
		"Assembly":      "has no Go code to read",
		"GivesAssembly": "gives it to third.Assembly, which has no Go code to read",
		"GivesRuns":     "gives it to third.GivesRunsToo, which gives it to third.Runs, which " + runs,
		"GivesRunsToo":  "gives it to third.Runs, which " + runs,
		"GivesDeeper":   "gives it to deeper.Asserts, which " + runs,
	}
	full := map[string]string{"(third.box).Method 0": "", "(*third.box).Keep 0": "keeps it in b.t",
		"third.Suite 0": runs, "third.part 0": runs, "third.named 0": runs}
	for name, why := range want {
		full["third."+name+" 0"] = why
	}
	got := map[string]string{}
	for key, h := range said["third"] {
		got[key] = h.Why
	}
	if names := items(said["third"]["third.Suite 0"].Items); names != "a(b part) looped(named) deep part" {
		t.Errorf("third.Suite registers %q, want the names of its own code, of its helpers and of the other package's function", names)
	}
	if names := items(said["third"]["third.Reports 0"].Items); names != "" {
		t.Errorf("third.Reports registers %q, want nothing", names)
	}
	if !maps.Equal(got, full) {
		for key, why := range got {
			if expected, listed := full[key]; !listed || expected != why {
				t.Errorf("%s %q, want %q", key, why, expected)
			}
		}
		for key := range full {
			if _, read := got[key]; !read {
				t.Errorf("nothing is said of %s", key)
			}
		}
	}
	if _, pkg := check(t, nil, "plain", map[string]string{"p.go": "package plain\n\nfunc F(err error, v any) {}\n\ntype M struct{}\n\nfunc (M) F(err error) {}\n"}); TakesTest(pkg) {
		t.Error("a package without a function that takes a test is read for one")
	}
}
