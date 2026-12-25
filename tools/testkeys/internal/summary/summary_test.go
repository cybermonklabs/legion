package summary

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"slices"
	"strings"
	"testing"
)

const fakeTesting = `package testing

type T struct{}

func (t *T) Run(name string, f func(t *T)) bool { return true }

func (t *T) Fatal(args ...any) {}
`

type pkgs map[string]*types.Package

func (p pkgs) Import(path string) (*types.Package, error) {
	if path == "unsafe" {
		return types.Unsafe, nil
	}
	return p[path], nil
}

func check(t *testing.T, imports pkgs, path string, files map[string]string, embeds map[string]string) (*Summary, *types.Package) {
	t.Helper()
	fset := token.NewFileSet()
	var parsed []*ast.File
	var names []string
	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for name := range files {
			if !yield(name) {
				return
			}
		}
	}) {
		f, err := parser.ParseFile(fset, name, files[name], parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		parsed = append(parsed, f)
		names = append(names, name)
	}
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{}, Instances: map[*ast.Ident]types.Instance{},
	}
	conf := types.Config{Importer: imports}
	pkg, err := conf.Check(path, fset, parsed, info)
	if err != nil {
		t.Fatal(err)
	}
	name := parsed[0].Name.Name
	return Analyze(&Package{Path: path, Name: name, Fset: fset, Files: parsed, FileNames: names, Types: pkg, Info: info, Embeds: embeds}), pkg
}

func withTesting(t *testing.T) pkgs {
	_, testing := check(t, pkgs{}, "testing", map[string]string{"testing.go": fakeTesting}, nil)
	return pkgs{"testing": testing}
}

func decl(t *testing.T, s *Summary, id string) Decl {
	t.Helper()
	for _, d := range s.Decls {
		if d.ID == id {
			return d
		}
	}
	t.Fatalf("%s has no declaration %s", s.Path, id)
	return Decl{}
}

func TestSubtestsWithAConstantNameHaveDeclarationsOfTheirOwn(t *testing.T) {
	src := `package p

import "testing"

func helper() {}

func loopHelper() {}

func TestTable(t *testing.T) {
	shared := 1
	t.Run("a case", func(t *testing.T) {
		helper()
		t.Run("inner", func(t *testing.T) { _ = shared })
	})
	t.Run("b", func(t *testing.T) {})
	for range 2 {
		t.Run("looped", func(t *testing.T) { loopHelper() })
	}
	t.Run("twice", func(t *testing.T) {})
	t.Run("twice", func(t *testing.T) {})
}
`
	s, _ := check(t, withTesting(t), "p", map[string]string{"p_test.go": src}, nil)
	if len(s.Tests) != 1 {
		t.Fatalf("tests %+v, want TestTable alone", s.Tests)
	}
	var names []string
	var walk func([]Test)
	walk = func(ts []Test) {
		for _, tt := range ts {
			names = append(names, tt.Name)
			walk(tt.Subtests)
		}
	}
	walk(s.Tests)
	if want := []string{"TestTable", "TestTable/a_case", "TestTable/a_case/inner", "TestTable/b"}; !slices.Equal(names, want) {
		t.Fatalf("keyed tests %v, want %v: a subtest in a loop or with a repeated name runs under a name a static walk cannot know", names, want)
	}
	own := decl(t, s, "p.TestTable"+OwnSuffix)
	if !slices.Contains(own.Refs, "p.loopHelper") || slices.Contains(own.Refs, "p.helper") {
		t.Fatalf("TestTable's own code refers to %v, want loopHelper (a looped subtest stays in its parent) and not helper", own.Refs)
	}
	full := decl(t, s, "p.TestTable")
	if !slices.Contains(full.Refs, "p.TestTable/a_case") || !slices.Contains(full.Refs, "p.TestTable/b") {
		t.Fatalf("TestTable refers to %v, want each of its subtests", full.Refs)
	}
	if a := decl(t, s, "p.TestTable/a_case"+OwnSuffix); !slices.Contains(a.Refs, "p.helper") {
		t.Fatalf("subtest a_case refers to %v, want helper", a.Refs)
	}
}

func TestAnEditInsideASubtestChangesThatSubtestAlone(t *testing.T) {
	src := `package p

import "testing"

func TestX(t *testing.T) {
	t.Run("a", func(t *testing.T) { t.Fatal("a") })
	t.Run("b", func(t *testing.T) { t.Fatal("b") })
}
`
	before, _ := check(t, withTesting(t), "p", map[string]string{"p_test.go": src}, nil)
	after, _ := check(t, withTesting(t), "p", map[string]string{"p_test.go": strings.Replace(src, `t.Fatal("b")`, `t.Fatal("B")`, 1)}, nil)
	for _, id := range []string{"p.TestX/a", "p.TestX" + OwnSuffix} {
		if decl(t, before, id).Local != decl(t, after, id).Local {
			t.Fatalf("an edit inside subtest b changed %s", id)
		}
	}
	if decl(t, before, "p.TestX/b").Local == decl(t, after, "p.TestX/b").Local {
		t.Fatal("an edit inside subtest b left b as it was")
	}
}

func TestDynamicCallsAndInterfaceValuesAreRecorded(t *testing.T) {
	src := `package p

type Stringer interface{ String() string }

type Name struct{}

func (Name) String() string { return "n" }

type Code int

func Print(v any) {}

func Show() {
	Print(Name{})
	var s Stringer = Code(1)
	_ = s.String()
}

func Switch(v any) {
	switch v.(type) {
	case interface{ Close() error }:
	}
}

func Panics() { panic("x") }

func (Code) String() string { return "c" }

func Map[T any](x T) T { return x }

func UsesGeneric() { _ = Map(Name{}) }
`
	s, _ := check(t, pkgs{}, "p", map[string]string{"p.go": src}, nil)
	show := decl(t, s, "p.Show")
	if !slices.Equal(show.Iface, []string{"p.Code", "p.Name"}) || !slices.Equal(show.Dyn, []string{"String"}) {
		t.Fatalf("Show puts %v in interfaces and calls %v dynamically, want Code and Name, and String", show.Iface, show.Dyn)
	}
	if got := decl(t, s, "p.Switch").Dyn; !slices.Equal(got, []string{"Close"}) {
		t.Fatalf("a type switch to an interface counts as dynamic calls of %v, want Close", got)
	}
	if got := decl(t, s, "p.Panics").Dyn; !slices.Equal(got, []string{"Error", "String"}) {
		t.Fatalf("a panic counts as dynamic calls of %v, want Error and String, which the runtime calls to print it", got)
	}
	if got := decl(t, s, "p.UsesGeneric").Iface; !slices.Equal(got, []string{"p.Name"}) {
		t.Fatalf("an inferred type argument puts %v in interfaces, want Name", got)
	}
	m := decl(t, s, "p.(Code).String")
	if m.Recv != "p.Code" || m.Method != "String" {
		t.Fatalf("method Code.String has receiver %q and name %q", m.Recv, m.Method)
	}
	if decl(t, s, "p.Code").MethodSet == decl(t, s, "p.Stringer").MethodSet {
		t.Fatal("a type with a method and an interface have the same method set hash")
	}
}

func TestLinknameJoinsTheDeclarationsItNames(t *testing.T) {
	src := `package p

import _ "unsafe"

//go:linkname pulled q.implementation
func pulled() int

//go:linkname pushed q.declared
func pushed() int { return 1 }
`
	s, _ := check(t, pkgs{}, "p", map[string]string{"p.go": src}, nil)
	if got := decl(t, s, "p.pulled").Refs; !slices.Equal(got, []string{"q.implementation"}) {
		t.Fatalf("a body pulled by linkname refers to %v, want q.implementation", got)
	}
	if got := decl(t, s, "p.pushed").Provides; !slices.Equal(got, []string{"q.declared"}) {
		t.Fatalf("a body pushed by linkname provides %v, want q.declared", got)
	}
}

func TestEmbeddedFilesAndDirectivesJoinTheirDeclaration(t *testing.T) {
	src := `package p

import "embed"

//go:embed data/*.json
var files embed.FS

var other = 1

func F() int { return 1 }
`
	embedPkg := embedFS(t)
	a, _ := check(t, embedPkg, "p", map[string]string{"p.go": src}, map[string]string{"data/a.json": "h1", "data/b.txt": "h2"})
	b, _ := check(t, embedPkg, "p", map[string]string{"p.go": src}, map[string]string{"data/a.json": "h3", "data/b.txt": "h2"})
	c, _ := check(t, embedPkg, "p", map[string]string{"p.go": src}, map[string]string{"data/a.json": "h1", "data/b.txt": "h4"})
	if decl(t, a, "p.files").Local == decl(t, b, "p.files").Local {
		t.Fatal("a change to an embedded file left the variable that embeds it as it was")
	}
	if decl(t, a, "p.files").Local != decl(t, c, "p.files").Local || decl(t, a, "p.other").Local != decl(t, b, "p.other").Local {
		t.Fatal("a change to a file no pattern names changed a declaration")
	}
	d, _ := check(t, embedPkg, "p", map[string]string{"p.go": strings.Replace(src, "func F()", "//go:noinline\nfunc F()", 1)}, map[string]string{"data/a.json": "h1"})
	e, _ := check(t, embedPkg, "p", map[string]string{"p.go": strings.Replace(src, "func F()", "// F is one.\nfunc F()", 1)}, map[string]string{"data/a.json": "h1"})
	if decl(t, d, "p.F").Local == decl(t, a, "p.F").Local {
		t.Fatal("a compiler directive left its function's hash as it was")
	}
	if decl(t, e, "p.F").Local != decl(t, a, "p.F").Local {
		t.Fatal("a comment changed its function's hash")
	}
}

func embedFS(t *testing.T) pkgs {
	_, embed := check(t, pkgs{}, "embed", map[string]string{"embed.go": "package embed\n\ntype FS struct{}\n"}, nil)
	return pkgs{"embed": embed}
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
	s, _ := check(t, pkgs{"sync": syncPkg(t)}, "p", map[string]string{"p.go": src}, nil)
	for fn, want := range map[string][]string{
		"Assign": {"p.count"}, "Inc": {"p.count"}, "Address": {"p.value"}, "PtrMethod": {"p.value"},
		"Lock": {"p.mu"}, "MapStore": {"p.names"}, "Delete": {"p.names"}, "Append": {"p.list"},
		"Send": {"p.ch"}, "Receive": {"p.ch"}, "Through": {"p.ptr"},
	} {
		if got := decl(t, s, "p."+fn).Writes; !slices.Equal(got, want) {
			t.Fatalf("%s writes %v, want %v", fn, got, want)
		}
	}
	for _, fn := range []string{"Escape", "Alias", "Reads", "Compare"} {
		if d := decl(t, s, "p."+fn); d.Writes != nil {
			t.Fatalf("%s, which writes no variable itself, writes %v", fn, d.Writes)
		}
	}
	if got := decl(t, s, "p.hook").Writes; !slices.Equal(got, []string{"p.count"}) {
		t.Fatalf("the function literal in hook's initializer writes %v, want count", got)
	}
	if got := decl(t, s, "p.names").Writes; got != nil {
		t.Fatalf("the initializer of names, which runs at init, writes %v", got)
	}
}

func syncPkg(t *testing.T) *types.Package {
	_, p := check(t, pkgs{}, "sync", map[string]string{"sync.go": "package sync\n\ntype Mutex struct{ state int32 }\n\nfunc (m *Mutex) Lock() {}\n"}, nil)
	return p
}

func TestANewLocalInOneSubtestLeavesItsSiblingsAsTheyWere(t *testing.T) {
	src := `package p

import "testing"

func TestX(t *testing.T) {
	shared, other := 1, 3
	t.Run("a", func(t *testing.T) { t.Fatal(shared, other) })
	t.Run("b", func(t *testing.T) { n := shared; t.Fatal(n) })
	after := 2
	t.Fatal(after)
}
`
	before, _ := check(t, withTesting(t), "p", map[string]string{"p_test.go": src}, nil)
	after, _ := check(t, withTesting(t), "p", map[string]string{"p_test.go": strings.Replace(src, `t.Fatal(shared, other) })`, `x := shared; t.Fatal(x, other) })`, 1)}, nil)
	for _, id := range []string{"p.TestX/b", "p.TestX" + OwnSuffix} {
		if decl(t, before, id).Local != decl(t, after, id).Local {
			t.Fatalf("a new local in subtest a changed %s", id)
		}
	}
	swapped, _ := check(t, withTesting(t), "p", map[string]string{"p_test.go": strings.Replace(src, "n := shared", "n := other", 1)}, nil)
	if decl(t, before, "p.TestX/b").Local == decl(t, swapped, "p.TestX/b").Local {
		t.Fatal("subtest b reading another variable of its parent left its hash as it was")
	}
}

func TestAssemblyReachesTheSymbolsItNames(t *testing.T) {
	asm := "#include \"go_asm.h\"\n\nTEXT ·F(SB),$0\n\tCALL runtime·memmove(SB)\n\tCALL example.com∕dep·G(SB)\n\tRET\n"
	src := "package p\n\nconst Size = 8\n\ntype T struct{ A int }\n\nfunc F()\n\nfunc H() {}\n"
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p.go", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{}, Instances: map[*ast.Ident]types.Instance{}}
	pkg, err := (&types.Config{}).Check("p", fset, []*ast.File{f}, info)
	if err != nil {
		t.Fatal(err)
	}
	s := Analyze(&Package{Path: "p", Name: "p", Fset: fset, Files: []*ast.File{f}, FileNames: []string{"p.go"}, Types: pkg, Info: info,
		Others: map[string][]byte{"f_amd64.s": []byte(asm)}})
	files := decl(t, s, "p.$files")
	if want := []string{"example.com/dep.G", "p.F", "p.Size", "p.T"}; !slices.Equal(files.Refs, want) {
		t.Fatalf("the assembly refers to %v, want %v: its own F, the other package's G, and the types and constants go_asm.h describes; runtime is the Go version's", files.Refs, want)
	}
	if !slices.Contains(decl(t, s, "p.F").Refs, "p.$files") {
		t.Fatal("F, which has no body, does not reach the assembly")
	}
}
