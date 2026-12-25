package keys

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/testkeys/internal/golist"
	"github.com/sjawhar/legion/tools/testkeys/internal/store"
)

var fixture = map[string]string{
	"go.mod": "module example.com/fixture\n\ngo 1.27\n",
	"lib/lib.go": `package lib

type Greeter interface{ Greet() string }

type English struct{}

func (English) Greet() string { return "hello" }

type French struct{}

func (French) Greet() string { return "bonjour" }

func Say(g Greeter) string { return g.Greet() }

func Add(a, b int) int { return a + b }

func Unreached() int { return 1 }

func Even(n int) bool {
	if n == 0 {
		return true
	}
	return Odd(n - 1)
}

func Odd(n int) bool {
	if n == 0 {
		return false
	}
	return Even(n - 1)
}
`,
	"app/app.go": `package app

import "example.com/fixture/lib"

func Sum(xs ...int) int {
	total := 0
	for _, x := range xs {
		total = lib.Add(total, x)
	}
	return total
}

func Hello() string { return lib.Say(lib.English{}) }
`,
	"app/app_test.go": `package app

import "testing"

func TestSum(t *testing.T) {
	if Sum(1, 2) != 3 {
		t.Fatal("sum")
	}
}

func TestHello(t *testing.T) {
	t.Run("english", func(t *testing.T) {
		if Hello() != "hello" {
			t.Fatal("hello")
		}
	})
	t.Run("nothing", func(t *testing.T) {})
}
`,
}

type checkout struct {
	t   *testing.T
	dir string
	pkg string
}

func newCheckout(t *testing.T, files ...map[string]string) *checkout {
	dir := t.TempDir()
	all := map[string]string{}
	for _, set := range append([]map[string]string{fixture}, files...) {
		for name, body := range set {
			all[name] = body
		}
	}
	for name, body := range all {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cache := t.TempDir()
	for name, value := range map[string]string{
		"GOWORK": "off", "GOFLAGS": "", "GOPROXY": "off", "GOTOOLCHAIN": "local", "GOENV": "off",
		"GOCACHE": filepath.Join(cache, "build"), "GOPATH": filepath.Join(cache, "path"), "GOMODCACHE": filepath.Join(cache, "mod"),
	} {
		t.Setenv(name, value)
	}
	return &checkout{t: t, dir: dir, pkg: "./app"}
}

func (c *checkout) write(name, body string) {
	c.t.Helper()
	path := filepath.Join(c.dir, filepath.FromSlash(name))
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		c.t.Fatal(err)
	}
}

func (c *checkout) edit(name, old, replacement string) {
	c.t.Helper()
	path := filepath.Join(c.dir, filepath.FromSlash(name))
	body, err := os.ReadFile(path)
	if err != nil {
		c.t.Fatal(err)
	}
	if !strings.Contains(string(body), old) {
		c.t.Fatalf("%s holds no %q", name, old)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(body), old, replacement, 1)), 0o644); err != nil {
		c.t.Fatal(err)
	}
}

func (c *checkout) run(e *Engine) *Result {
	c.t.Helper()
	ctx := context.Background()
	bin, err := golist.Load(ctx, c.dir, c.pkg, nil)
	if err != nil {
		c.t.Fatal(err)
	}
	res, err := e.Run(ctx, bin)
	if err != nil {
		c.t.Fatal(err)
	}
	return res
}

func byName(res *Result) map[string]string {
	out := map[string]string{}
	for _, t := range res.Tests {
		out[t.Name] = t.Key
		if t.Key == "" {
			out[t.Name] = "unknown: " + t.Unknown
		}
	}
	return out
}

func changedTests(before, after *Result) []string {
	b, a := byName(before), byName(after)
	var out []string
	for name, key := range a {
		if b[name] != key {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

func changes(before, after *Result, test string) []Change {
	return Diff(before.Graph.Parts(test), after.Graph.Parts(test))
}

func TestAKeyChangesOnlyWithWhatItsTestReaches(t *testing.T) {
	c := newCheckout(t)
	e := &Engine{Store: store.NewMemory(), Analyser: "test", NeedGraph: true}
	first := c.run(e)
	names := slices.Sorted(func(yield func(string) bool) {
		for name := range byName(first) {
			if !yield(name) {
				return
			}
		}
	})
	if want := []string{"TestHello", "TestHello/english", "TestHello/nothing", "TestSum"}; !slices.Equal(names, want) {
		t.Fatalf("tests %v, want %v", names, want)
	}
	for name, key := range byName(first) {
		if len(key) != 64 {
			t.Fatalf("%s has no key: %s", name, key)
		}
	}

	c.edit("lib/lib.go", "func Add(a, b int) int { return a + b }", "// Add adds.\nfunc Add(a, b int) int {\n\treturn a +\n\t\tb\n}")
	c.edit("lib/lib.go", "func Unreached() int { return 1 }", "func Unreached() int { return 2 }")
	c.edit("lib/lib.go", "func (French) Greet() string { return \"bonjour\" }", "func (French) Greet() string { return \"salut\" }")
	quiet := c.run(e)
	if got := changedTests(first, quiet); len(got) != 0 {
		t.Fatalf("a comment, a reformat and edits to code no test reaches changed the keys of %v", got)
	}
	if quiet.Stats.Analysed != 1 || quiet.Stats.FromStore == 0 {
		t.Fatalf("an edit to lib re-analysed %d packages and read %d from the store, want lib alone analysed", quiet.Stats.Analysed, quiet.Stats.FromStore)
	}

	c.edit("lib/lib.go", "return \"hello\"", "return \"hi\"")
	greet := c.run(e)
	if got, want := changedTests(quiet, greet), []string{"TestHello", "TestHello/english", "TestHello/nothing"}; !slices.Equal(got, want) {
		t.Fatalf("an edit to the method Hello calls through an interface changed %v, want %v: TestHello/nothing runs after TestHello/english", got, want)
	}
	if got := changes(quiet, greet, "TestHello/english"); !slices.Equal(got, []Change{{"changed", "example.com/fixture/lib.(English).Greet"}}) {
		t.Fatalf("the change to TestHello/english is %v, want the changed English.Greet alone", got)
	}

	c.edit("lib/lib.go", "type French struct{}", "func (English) Farewell() string { return \"bye\" }\n\ntype French struct{}")
	method := c.run(e)
	if got := changes(greet, method, "TestHello/english"); !slices.Equal(got, []Change{{"methods", "example.com/fixture/lib.English"}}) {
		t.Fatalf("a new method of a type that reaches an interface changed %v, want its method set", got)
	}
	if got := changedTests(greet, method); slices.Contains(got, "TestSum") {
		t.Fatalf("a new method of a type TestSum never uses changed TestSum's key")
	}

	c.edit("lib/lib.go", "func Add(a, b int) int {", "//go:noinline\nfunc Add(a, b int) int {")
	directive := c.run(e)
	if got, want := changedTests(method, directive), []string{"TestSum"}; !slices.Equal(got, want) {
		t.Fatalf("a compiler directive on Add changed %v, want %v", got, want)
	}

	fresh := *e
	fresh.Fresh = true
	fromNothing := c.run(&fresh)
	if fromNothing.Stats.FromStore != 0 {
		t.Fatalf("a run from nothing read %d summaries from the store", fromNothing.Stats.FromStore)
	}
	if got := changedTests(directive, fromNothing); len(got) != 0 {
		t.Fatalf("the keys from stored summaries differ from the keys from nothing for %v", got)
	}
	for i, s := range directive.Summaries {
		a, _ := json.Marshal(s)
		b, _ := json.Marshal(fromNothing.Summaries[i])
		if string(a) != string(b) {
			t.Fatalf("the stored summary of %s differs from the one made from nothing", s.Path)
		}
	}
}

func TestADeclarationKeyCoversWhatItReferences(t *testing.T) {
	c := newCheckout(t)
	e := &Engine{Store: store.NewMemory(), Analyser: "test", NeedGraph: true}
	before := c.run(e).Graph.DeclKeys()
	const even, odd, add, sum = "example.com/fixture/lib.Even", "example.com/fixture/lib.Odd", "example.com/fixture/lib.Add", "example.com/fixture/app.Sum"
	if before[even] == "" || before[even] != before[odd] {
		t.Fatalf("Even and Odd call each other and have the keys %q and %q, want one shared key", before[even], before[odd])
	}

	c.edit("lib/lib.go", "func Unreached() int { return 1 }", "// Unreached is never called.\nfunc Unreached() int {\n\treturn 2\n}")
	after := c.run(e).Graph.DeclKeys()
	for id, key := range before {
		if after[id] != key && id != "example.com/fixture/lib.Unreached" {
			t.Fatalf("an edit to a declaration nothing references changed the key of %s", id)
		}
	}
	if after["example.com/fixture/lib.Unreached"] == before["example.com/fixture/lib.Unreached"] {
		t.Fatal("an edit to Unreached's body left its own key as it was")
	}

	c.edit("lib/lib.go", "return a + b", "return b + a")
	edited := c.run(e).Graph.DeclKeys()
	if edited[add] == after[add] || edited[sum] == after[sum] {
		t.Fatalf("an edit to Add left the key of Add or of Sum, which calls it, as it was")
	}
	if edited[even] != after[even] {
		t.Fatal("an edit to Add changed the key of Even, which does not reference it")
	}
}

var constructs = map[string]string{
	"more/more.go": `package more

import (
	_ "embed"
	"reflect"
	"text/template"
	"io"
)

type Base struct{ N int }

type Opts struct{ Base }

func Half() any { return 1 / 2 }

var table = []int{1, 2}

//go:embed data.txt

var Data string

type Closer struct{}

func (Closer) Close() error { return nil }

func Methods() int { return reflect.TypeOf(Closer{}).NumMethod() }

type Page struct{}

func (Page) User() *User { return &User{} }

type User struct{}

func (*User) Name() string { return "n" }

func Render() error {
	return template.Must(template.New("").Parse("{{.User.Name}}")).Execute(io.Discard, Page{})
}

func Twice(n int) int { return 2 * n }

func Three() int

const Width = 8
`,
	"more/three.s":  "#include \"textflag.h\"\n\nTEXT ·Three(SB),NOSPLIT,$0-8\n\tMOVQ $3, ret+0(FP)\n\tRET\n",
	"more/data.txt": "one\n",
	"more/more_test.go": `package more

import "testing"

func TestEmbedded(t *testing.T) {
	o := Opts{}
	o.N = 127
	o.N++
	if o.N < 0 {
		t.Fatal(o.N)
	}
}

func TestHalf(t *testing.T) {
	if Half() != 0 {
		t.Fatal(Half())
	}
}

func TestFlow(t *testing.T) {
	id := 0
	t.Run("create", func(t *testing.T) { id = Twice(1) })
	t.Run("read", func(t *testing.T) {
		if id != 2 {
			t.Fatal(id)
		}
	})
}

func TestData(t *testing.T) {
	if Data == "" {
		t.Fatal("no data")
	}
}

func TestMethods(t *testing.T) {
	if Methods() != 1 {
		t.Fatal(Methods())
	}
}

func TestTemplate(t *testing.T) {
	if err := Render(); err != nil {
		t.Fatal(err)
	}
}

func TestThree(t *testing.T) {
	if Three() != 3 {
		t.Fatal(Three())
	}
}
`,
}

func TestEditsThatChangeWhatATestRunsChangeItsKey(t *testing.T) {
	c := newCheckout(t, constructs)
	c.pkg = "./more"
	e := &Engine{Store: store.NewMemory(), Analyser: "test", NeedGraph: true}
	all := []string{"TestData", "TestEmbedded", "TestFlow", "TestFlow/create", "TestFlow/read", "TestHalf", "TestMethods", "TestTemplate", "TestThree"}
	prev := c.run(e)
	if got := slices.Sorted(maps.Keys(byName(prev))); !slices.Equal(got, all) {
		t.Fatalf("tests %v, want %v", got, all)
	}
	for _, step := range []struct {
		name    string
		edit    func()
		changed []string
	}{
		{"a field type of an embedded struct", func() { c.edit("more/more.go", "type Base struct{ N int }", "type Base struct{ N int8 }") }, []string{"TestEmbedded"}},
		{"a literal's kind", func() { c.edit("more/more.go", "return 1 / 2", "return 1.0 / 2") }, []string{"TestHalf"}},
		{"an earlier sibling subtest", func() { c.edit("more/more_test.go", "id = Twice(1)", "id = Twice(3)") }, []string{"TestFlow", "TestFlow/create", "TestFlow/read"}},
		{"a //go:noinline directive across a blank line", func() { c.edit("more/more.go", "func Twice(", "//go:noinline\n\nfunc Twice(") }, []string{"TestFlow", "TestFlow/create", "TestFlow/read"}},
		{"an embedded file named across a blank line", func() { c.write("more/data.txt", "two\n") }, []string{"TestData"}},
		{"a method's receiver from value to pointer", func() { c.edit("more/more.go", "func (Closer) Close()", "func (*Closer) Close()") }, []string{"TestMethods"}},
		{"a method that reflection calls through a method's result", func() { c.edit("more/more.go", `return "n"`, `return "m"`) }, []string{"TestTemplate"}},
		{"a package variable whose initializer can panic", func() {
			c.edit("more/more.go", "var table = []int{1, 2}", "var table = []int{1, 2}\n\nvar third = table[1]")
		}, all},
		{"a //go:debug line in another test file", func() { c.write("more/debug_test.go", "//go:debug panicnil=1\npackage more\n") }, all},
		{"the assembly a test calls", func() { c.edit("more/three.s", "MOVQ $3", "MOVQ $4") }, []string{"TestThree"}},
		{"assembly that includes go_asm.h", func() {
			c.edit("more/three.s", "#include \"textflag.h\"", "#include \"textflag.h\"\n#include \"go_asm.h\"")
		}, []string{"TestThree"}},
		{"a constant of the package whose assembly includes go_asm.h", func() { c.edit("more/more.go", "const Width = 8", "const Width = 16") }, []string{"TestThree"}},
	} {
		step.edit()
		next := c.run(e)
		if got := changedTests(prev, next); !slices.Equal(got, step.changed) {
			t.Fatalf("an edit to %s changed the keys of %v, want %v", step.name, got, step.changed)
		}
		prev = next
	}
	fresh := *e
	fresh.Fresh = true
	if got := changedTests(prev, c.run(&fresh)); len(got) != 0 {
		t.Fatalf("the keys from stored summaries differ from the keys from nothing for %v", got)
	}
}

var sharedState = map[string]string{
	"go.mod":     "module example.com/fixture\n\ngo 1.27\n\nrequire example.com/dep v0.0.0\n\nreplace example.com/dep => ./dep\n",
	"dep/go.mod": "module example.com/dep\n\ngo 1.27\n",
	"dep/dep.go": `package dep

var Names = map[string]bool{}

func Remember(n string) { remember(Names, n) }

func remember(m map[string]bool, n string) { m[n] = true }

func Known(n string) bool { return Names[n] }
`,
	"shared/shared.go": `package shared

import (
	"fmt"
	"os"
)

var (
	count int
	limit = 10
	cache = map[string]int{}
)

func Inc() int { count++; return count }

func Count() int { return count }

func Limit() string { return fmt.Sprint(limit) }

func Put(k string) { cache[k] = 1 }

func Has(k string) bool { _, ok := cache[k]; return ok }

func Alone() string { return fmt.Sprint("alone") }

func SetArgs() { os.Args = []string{"shared"} }

func Args() int { return len(os.Args) }
`,
	"shared/shared_test.go": `package shared

import "testing"

func TestInc(t *testing.T) { Inc() }

func TestCount(t *testing.T) { _ = Count() }

func TestLimit(t *testing.T) { _ = Limit() }

func TestPut(t *testing.T) { Put("a") }

func TestHas(t *testing.T) { _ = Has("a") }

func TestAlone(t *testing.T) { _ = Alone() }

func TestSetArgs(t *testing.T) { SetArgs() }

func TestArgs(t *testing.T) { _ = Args() }

func TestEnv(t *testing.T) { t.Setenv("MODE", "test") }
`,
	"shared/dep_test.go": `package shared

import (
	"testing"

	"example.com/dep"
)

func TestRemember(t *testing.T) { dep.Remember("a") }

func TestKnown(t *testing.T) { _ = dep.Known("a") }
`,
}

func TestTestsThatShareAWrittenVariableAreReportedAndKeepTheirKeys(t *testing.T) {
	c := newCheckout(t, sharedState)
	c.pkg = "./shared"
	e := &Engine{Store: store.NewMemory(), Analyser: "test", NeedGraph: true}
	first := c.run(e)
	groups := map[string][]string{}
	for _, g := range first.Groups {
		var vars []string
		for _, v := range g.Vars {
			vars = append(vars, v.ID)
		}
		groups[strings.Join(g.Tests, " ")] = vars
	}
	want := map[string][]string{
		"TestCount TestInc": {"example.com/fixture/shared.count"},
		"TestHas TestPut":   {"example.com/fixture/shared.cache"},
	}
	if !maps.EqualFunc(groups, want, slices.Equal) {
		t.Fatalf("groups %v, want %v: TestLimit reads a variable no test writes, fmt's pool and os.Args are the standard library's, and dep.Names is a dependency's", groups, want)
	}
	c.edit("shared/shared.go", "count++", "count += 2")
	inc := c.run(e)
	if got, want := changedTests(first, inc), []string{"TestInc"}; !slices.Equal(got, want) {
		t.Fatalf("an edit to Inc changed the keys of %v, want %v: a group changes no key", got, want)
	}
}

func TestTheLanguageVersionOfEachPackageIsASetting(t *testing.T) {
	bin := &golist.Binary{Env: map[string]string{}, Packages: []*golist.Package{
		{Path: "example.com/lib", GoVersion: "1.21"},
		{Path: "example.com/app", GoVersion: "1.27"},
		{Path: "fmt", Std: true},
	}}
	got := settingsOf(bin, nil)
	for _, want := range []string{"language example.com/lib 1.21", "language example.com/app 1.27"} {
		if !slices.Contains(got, want) {
			t.Fatalf("settings %v lack %q", got, want)
		}
	}
	bin.Packages[0].GoVersion = "1.22"
	if slices.Equal(got, settingsOf(bin, nil)) {
		t.Fatal("a dependency's language version left the settings as they were")
	}
}

var cgoFixture = map[string]string{
	"cg/cg.go":      "//go:build cgo\n\npackage cg\n\n// static int three(void) { return 3; }\nimport \"C\"\n\nfunc Three() int { return int(C.three()) }\n",
	"cg/cg_pure.go": "//go:build !cgo\n\npackage cg\n\nfunc Three() int { return 3 }\n",
	"cg/helper.c":   "int helper(void) { return 1; }\n",
	"user/user.go":  "package user\n\nimport \"example.com/fixture/cg\"\n\nfunc Uses() int { return cg.Three() }\n\nfunc Plain() int { return 1 }\n",
	"user/user_test.go": `package user

import "testing"

func TestUses(t *testing.T) {
	if Uses() != 3 {
		t.Fatal(Uses())
	}
}

func TestPlain(t *testing.T) {
	if Plain() != 1 {
		t.Fatal(Plain())
	}
}
`,
}

func TestACgoPackageIsOneUnitOfTheKeysOfTheTestsThatReachIt(t *testing.T) {
	c := newCheckout(t, cgoFixture)
	c.pkg = "./user"
	e := &Engine{Store: store.NewMemory(), Analyser: "test", NeedGraph: true}
	prev := c.run(e)
	for name, key := range byName(prev) {
		if strings.HasPrefix(key, "unknown: ") {
			t.Fatalf("%s has no key: %s", name, key)
		}
	}
	for _, step := range []struct {
		name    string
		edit    func()
		changed []string
	}{
		{"the C preamble of a cgo file", func() { c.edit("cg/cg.go", "return 3;", "return 4;") }, []string{"TestUses"}},
		{"a C file of the package", func() { c.write("cg/helper.c", "int helper(void) { return 2; }\n") }, []string{"TestUses"}},
		{"the file only a build without cgo compiles", func() { c.edit("cg/cg_pure.go", "return 3", "return 5") }, nil},
	} {
		step.edit()
		next := c.run(e)
		if got := changedTests(prev, next); !slices.Equal(got, step.changed) {
			t.Fatalf("an edit to %s changed the keys of %v, want %v", step.name, got, step.changed)
		}
		prev = next
	}
	fresh := *e
	fresh.Fresh = true
	if got := changedTests(prev, c.run(&fresh)); len(got) != 0 {
		t.Fatalf("the keys from stored summaries differ from the keys from nothing for %v", got)
	}
	c.edit("cg/cg.go", "import \"C\"", "// #cgo LDFLAGS: -lprebuilt\nimport \"C\"")
	for name, key := range byName(c.run(e)) {
		if !strings.Contains(key, "-lprebuilt, a library outside its files") {
			t.Fatalf("%s has the key %q, though its binary links a prebuilt library the key cannot read", name, key)
		}
	}
}
