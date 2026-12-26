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

type pkgs map[string]*types.Package

func (p pkgs) Import(path string) (*types.Package, error) {
	if path == "unsafe" {
		return types.Unsafe, nil
	}
	return p[path], nil
}

func check(t *testing.T, imports pkgs, path string, files map[string]string) (*Summary, *types.Package) {
	t.Helper()
	fset := token.NewFileSet()
	var parsed []*ast.File
	var in []File
	for _, name := range slices.Sorted(maps.Keys(files)) {
		f, err := parser.ParseFile(fset, name, files[name], parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		parsed = append(parsed, f)
		in = append(in, File{Name: name, Src: []byte(files[name]), AST: f})
	}
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	pkg, err := (&types.Config{Importer: imports}).Check(path, fset, parsed, info)
	if err != nil {
		t.Fatal(err)
	}
	return Analyze(&Package{Path: path, Name: pkg.Name(), Fset: fset, Files: in, Info: info, Own: func(path string) bool { return path == "p" || path == "q" }}), pkg
}

func decl(t *testing.T, s *Summary, id string) Decl {
	t.Helper()
	i := slices.IndexFunc(s.Decls, func(d Decl) bool { return d.ID == id })
	if i < 0 {
		t.Fatalf("%s has no declaration %s", s.Path, id)
	}
	return s.Decls[i]
}

func TestADeclarationsHashChangesWithItsMeaningAlone(t *testing.T) {
	const lines = "package p\n\ntype C struct{}\n\nvar xs = []int{\n\t1,\n\t2,\n}\n\nfunc F(n int) int { return n }\n"
	for _, c := range []struct {
		name, old, new string
		changed        []string
	}{
		{"a comment and a reformat", "func F(n int) int { return n }", "// F is n.\nfunc F(\n\tn int, // the number\n) int {\n\treturn n;\n}", nil},
		{"a literal on one line", "{\n\t1,\n\t2,\n}", "{1, 2}", nil},
		{"a directive before a declaration", "func F(n int)", "//go:noinline\n\nfunc F(n int)", []string{"p.F"}},
		{"a directive inside a body", "return n", "\n//line other.go:1\nreturn n", []string{"p.F"}},
		{"a line directive in an earlier declaration", "\t1,\n\t2,", "\t1,\n//line other.go:1\n\t2,", []string{"p.F", "p.xs"}},
		{"a non-line directive in an earlier declaration", "var xs = ", "//go:noinline\nvar xs = ", []string{"p.xs"}},
		{"a line directive in its block form in an earlier declaration", "\t1,\n\t2,", "\t1,\n/*line other.go:1*/\n\t2,", []string{"p.F", "p.xs"}},
		{"a directive after the last declaration", "{ return n }\n", "{ return n }\n\n//go:generate x\n", []string{"p.C", "p.F", "p.xs"}},
		{"a build constraint of the file", "package p", "//go:build go1.21\n\npackage p", []string{"p.C", "p.F", "p.xs"}},
		{"a renamed local", "F(n int) int { return n }", "F(m int) int { return m }", []string{"p.F"}},
	} {
		if !strings.Contains(lines, c.old) {
			t.Fatalf("%s: the source holds no %q", c.name, c.old)
		}
		before, _ := check(t, nil, "p", map[string]string{"p.go": lines})
		after, _ := check(t, nil, "p", map[string]string{"p.go": strings.Replace(lines, c.old, c.new, 1)})
		var changed []string
		for _, d := range before.Decls {
			if decl(t, after, d.ID).Local != d.Local {
				changed = append(changed, d.ID)
			}
		}
		if !slices.Equal(changed, c.changed) {
			t.Errorf("%s changed the hashes of %v, want %v", c.name, changed, c.changed)
		}
	}
	const group = "package p\n\nvar (\n\ta = 1\n)\n"
	x, _ := check(t, nil, "p", map[string]string{"p.go": group})
	y, _ := check(t, nil, "p", map[string]string{"p.go": strings.Replace(group, "a = 1\n", "a = 1\n\t//go:noinline\n", 1)})
	if decl(t, x, "p.a").Local == decl(t, y, "p.a").Local {
		t.Error("a directive after the last variable of a group is in no hash")
	}
	const tagged = "//go:build go1.21\n\n" + lines
	v, _ := check(t, nil, "p", map[string]string{"p.go": tagged})
	w, _ := check(t, nil, "p", map[string]string{"p.go": strings.Replace(tagged, "go1.21", "go1.22", 1)})
	if decl(t, v, "p.F").Local == decl(t, w, "p.F").Local {
		t.Error("another build constraint of the file left a hash as it was")
	}
}

func TestADeclarationMentionsWhatItsNamesResolveTo(t *testing.T) {
	_, q := check(t, nil, "q", map[string]string{"q.go": `package q

type Inner struct{}

type Outer struct{ In []Inner }

func Make() (*Outer, error) { return nil, nil }

type Set[T any] struct{ all []T }

func Of[T any](x ...T) Set[T] { return Set[T]{} }
`})
	_, r := check(t, nil, "r", map[string]string{"r.go": "package r\n\ntype Box[T any] struct{ X T }\n\ntype Plain struct{}\n"})
	s, _ := check(t, pkgs{"q": q, "r": r}, "p", map[string]string{"p.go": `package p

import (
	"q"
	"r"
)

type Word = int

type Embeds struct{ Word }

type Level int

const (
	Low Level = iota
	High
)

type I interface{ Get() int }

type hidden interface{ poke() }

type Item struct{}

func (Item) Get() int { return 1 }

func (*Item) poke() {}

func (Item) idle() {}

func Iter(yield func(Item) bool) {}

func Infers() { x, _ := q.Make(); _ = x.In }

func InfersArgument() { _ = q.Of(Item{}) }

func Ranges() { var i I; for i = range Iter { _ = i } }

func Boxed() any { return r.Box[Item]{} }

func Local() any { type local struct{ in Item }; return local{} }

func Foreign() any { return r.Plain{} }

func Static(x Item) { x.idle() }
`})
	for id, want := range map[string][]string{
		"p.Embeds":         {"p.Word"},
		"p.Item":           {"p.(Item).Get", "p.(Item).idle", "p.(Item).poke"},
		"p.High":           {"p.Level"},
		"p.Infers":         {"q.Make"},
		"p.InfersArgument": {"p.Item", "q.Of"},
		"p.Ranges":         {"p.I", "p.Iter"},
		"p.Boxed":          {"p.Item"},
		"p.Local":          {"p.Item"},
		"p.Foreign":        nil,
		"p.Static":         {"p.(Item).idle", "p.Item"},
	} {
		if got := decl(t, s, id).Refs; !slices.Equal(got, want) {
			t.Errorf("%s mentions %v, want %v", id, got, want)
		}
	}
}

func TestAnInitializerRunsUnlessItIsOnTheListOfInertForms(t *testing.T) {
	_, q := check(t, nil, "q", map[string]string{"q.go": "package q\n\nfunc F() int { return 1 }\n\nvar V = 1\n"})
	for expr, runs := range map[string]bool{
		`1 + 2`: false, `"a" + "b"`: false, `len("abc")`: false, `T(nil)`: false, `(*S)(nil)`: false, `any(1)`: false, `[]byte("x")`: false,
		`f`: false, `q.F`: false, `func() int { return f() }`: false,
		`S{A: 1, F: f}`: false, `&S{1, f}`: false, `[]*S{{A: 1}, {F: q.F}}`: false, `[...]int{3: 1}`: false,
		`map[any]int{1: 1, "a": 2}`: false, `map[string]*S{"a": {A: 1}}`: false, `new(S)`: false, `make(map[string]int)`: false, `make(chan int)`: false,

		`f()`: true, `q.F()`: true, `func() int { return 1 }()`: true, `v`: true, `q.V`: true, `&v`: true, `S{A: v}`: true, `*p`: true, `p.A`: true,
		`xs[1]`: true, `xs[:1]`: true, `[2]int(xs)`: true, `any(xs)`: true, `i == i`: true, `map[any]int{i: 1}`: true, `map[any]int{[1]any{f}: 1}`: true,
		`append(xs, 1)`: true, `copy(xs, xs)`: true, `make([]int, 1)`: true, `make([]int, v)`: true, `1 / v`: true, `<-c`: true, `i.(int)`: true, `S.M`: true, `s.M`: true,
	} {
		s, _ := check(t, pkgs{"q": q}, "p", map[string]string{"p.go": `package p

import "q"

type T []int

type S struct { A int; F func() int }

func (S) M() {}

func f() int { return q.V }

var ( v int; p *S; s S; xs []int; i any; c chan int )

var x = ` + expr + "\n"})
		if got := decl(t, s, "p.x").Runs; got != runs {
			t.Errorf("var x = %s runs: %t, want %t", expr, got, runs)
		}
		if got := decl(t, s, "p.v").Runs; got {
			t.Errorf("a variable without an initializer runs")
		}
	}
}

func TestDeclarationsRecordThePackageVariablesTheyMayWrite(t *testing.T) {
	src := `package p

import "sync"

type box struct{ n int }

func (b *box) set(n int) { b.n = n }

func (b box) get() int { return b.n }

var (
	count   int
	limit   = 3
	names   = map[string]int{}
	list    []int
	ptr     = &box{}
	value   box
	mu      sync.Mutex
	ch      = make(chan int, 1)
	shared  = map[string]int{}
	escaped = []int{1}
	hook    = func() { count = 0 }
)

func sink(any) {}

func Assign()     { count = 1 }
func Inc()        { count++ }
func Address()    { sink(&value) }
func PtrMethod()  { value.set(1) }
func Lock()       { mu.Lock() }
func MapStore()   { names["a"] = 1 }
func Delete()     { delete(names, "a") }
func Append()     { _ = append(list, 1) }
func Send()       { ch <- 1 }
func Receive()    { <-ch }
func Escape()     { sink(shared) }
func Alias() int  { m := escaped; return len(m) }
func Through()    { ptr.n = 2 }
func Reads() int  { return limit + count + len(names) + value.get() + cap(list) }
func Compare() bool { return ptr == nil }
`
	_, sync := check(t, nil, "sync", map[string]string{"sync.go": "package sync\n\ntype Mutex struct{ state int32 }\n\nfunc (m *Mutex) Lock() {}\n"})
	s, _ := check(t, pkgs{"sync": sync}, "p", map[string]string{"p.go": src})
	for id, want := range map[string][]string{
		"Assign": {"p.count"}, "Inc": {"p.count"}, "Address": {"p.value"}, "PtrMethod": {"p.value by p.(box).set"},
		"Lock": {"p.mu by sync.(Mutex).Lock"}, "MapStore": {"p.names"}, "Delete": {"p.names"}, "Append": {"p.list"},
		"Send": {"p.ch"}, "Receive": {"p.ch"}, "Through": {"p.ptr"}, "hook": {"p.count"},
		"Escape": nil, "Alias": nil, "Reads": nil, "Compare": nil, "names": nil,
	} {
		d := decl(t, s, "p."+id)
		got := slices.Clone(d.Writes)
		for _, c := range d.Through {
			got = append(got, c.Var+" by "+c.Method)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s writes %v, want %v", id, got, want)
		}
	}
	if !decl(t, s, "p.(box).set").Mutates || decl(t, s, "p.(box).get").Mutates {
		t.Error("set writes through its receiver and get does not, and the summary says otherwise")
	}
}
