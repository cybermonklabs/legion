package keys

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testwait"
	"github.com/sjawhar/legion/tools/testkeys/internal/golist"
	"github.com/sjawhar/legion/tools/testkeys/internal/store"
	"github.com/sjawhar/legion/tools/testkeys/internal/summary"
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
}
`,
}

// checkout is a tree the tests analyse. env holds the settings of the go command that every run
// of it for this checkout is given, over the process's own environment: a test that keeps its
// settings to itself runs beside the others.
type checkout struct {
	t    *testing.T
	dir  string
	pkg  string
	tags []string
	env  []string
}

// TestMain gives every test of this binary one Go build cache. That cache is content-addressed,
// so what one test compiled is what the next would compile, and the standard library of a
// fixture's test binary is built once for the binary rather than once for each test. Each test
// keeps its own GOPATH and module cache: a module cache holds a module's files under its version
// alone, and the tests here write different files under one version.
func TestMain(m *testing.M) {
	cache, err := os.MkdirTemp("", "testkeys-build-cache")
	if err != nil {
		panic(err)
	}
	if err := os.Setenv("GOCACHE", cache); err != nil {
		panic(err)
	}
	code := testwait.Run(m)
	// The run is over, so a cache this cannot remove fails nothing: under Bazel the cache is in
	// the test's own TEST_TMPDIR, which the run removes whatever happens here.
	_ = os.RemoveAll(cache)
	os.Exit(code)
}

func newCheckout(t *testing.T, files ...map[string]string) *checkout {
	dir := t.TempDir()
	all := maps.Clone(fixture)
	for _, set := range files {
		maps.Copy(all, set)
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
	c := &checkout{t: t, dir: dir, pkg: "./app"}
	for name, value := range map[string]string{
		"GOWORK": "off", "GOFLAGS": "", "GOPROXY": "off", "GOTOOLCHAIN": "local", "GOENV": "off",
		"GOPATH": filepath.Join(cache, "path"), "GOMODCACHE": filepath.Join(cache, "mod"),
	} {
		c.set(name, value)
	}
	return c
}

// set gives the go command of this checkout one setting, in place of any it holds under that name.
func (c *checkout) set(name, value string) {
	c.env = slices.DeleteFunc(c.env, func(kv string) bool { return strings.HasPrefix(kv, name+"=") })
	c.env = append(c.env, name+"="+value)
}

// goEnv is the environment of a go command this checkout runs itself, such as a go test run.
func (c *checkout) goEnv() []string {
	return append(os.Environ(), c.env...)
}

func (c *checkout) write(name, body string) {
	c.t.Helper()
	path := filepath.Join(c.dir, filepath.FromSlash(name))
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		c.t.Fatal(err)
	}
}

func (c *checkout) track() {
	c.t.Helper()
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}} {
		if out, err := exec.Command("git", append([]string{"-C", c.dir}, args...)...).CombinedOutput(); err != nil {
			c.t.Fatalf("git %v: %v: %s", args, err, out)
		}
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

// options are opt with the checkout's own settings of the go command before the caller's, which
// a duplicate name takes over.
func (c *checkout) options(opt golist.Options) golist.Options {
	opt.Env = append(slices.Clone(c.env), opt.Env...)
	return opt
}

// load lists the test binary of the checkout's package, as a go test run with opt builds it and
// with the checkout's own settings of the go command.
func (c *checkout) load(opt golist.Options) *golist.Binary {
	c.t.Helper()
	bin, err := golist.Load(context.Background(), c.dir, c.pkg, c.options(opt))
	if err != nil {
		c.t.Fatal(err)
	}
	return bin
}

func (c *checkout) run(e *Engine) *Result {
	c.t.Helper()
	return runOn(c.t, e, c.load(golist.Options{Tags: c.tags}))
}

func runOn(t *testing.T, e *Engine, bin *golist.Binary) *Result {
	t.Helper()
	res, err := e.Run(context.Background(), bin)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func engine() *Engine {
	return &Engine{Store: store.NewMemory(), Analyser: "test", NeedGraph: true}
}

type step struct {
	name    string
	edit    func()
	changed []string
}

// steps runs the tool, makes each edit in turn and runs it again. tests are the names that have a
// key: each edit leaves them so, gives and takes no other name one, and changes the keys of those
// that the step names.
func (c *checkout) steps(tests []string, steps []step) *Result {
	c.t.Helper()
	e := engine()
	prev := c.run(e)
	if got := keyedNames(prev); !slices.Equal(got, tests) || len(prev.Tests) != len(byName(prev)) {
		c.t.Fatalf("the tests with a key are %v, want one key for each of %v; the others are %v", got, tests, withoutKey(prev))
	}
	for _, s := range steps {
		s.edit()
		next := c.run(e)
		if before, after := withoutKey(prev), withoutKey(next); !maps.Equal(before, after) {
			c.t.Fatalf("an edit to %s left %v without a key, want %v as before it", s.name, after, before)
		}
		if got := changedTests(prev, next); !slices.Equal(got, s.changed) {
			c.t.Errorf("an edit to %s changed the keys of %v, want %v", s.name, got, s.changed)
		}
		prev = next
	}
	fresh := *e
	fresh.Fresh = true
	if got := changedTests(prev, c.run(&fresh)); len(got) != 0 {
		c.t.Errorf("the keys from stored summaries differ from the keys from nothing for %v", got)
	}
	return prev
}

func keyedNames(res *Result) []string {
	var out []string
	for _, t := range res.Tests {
		if t.Key != "" {
			out = append(out, t.Name)
		}
	}
	slices.Sort(out)
	return out
}

// withoutKey holds the reason of each name that has no key.
func withoutKey(res *Result) map[string]string {
	out := map[string]string{}
	for _, t := range res.Tests {
		if t.Key == "" {
			out[t.Name] = t.Unknown
		}
	}
	return out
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
	t.Parallel()
	c := newCheckout(t)
	e := engine()
	first := c.run(e)
	if want := []string{"TestHello", "TestHello/english", "TestSum"}; !slices.Equal(slices.Sorted(maps.Keys(byName(first))), want) {
		t.Fatalf("tests %v, want the top-level tests and the subtest %v", byName(first), want)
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
		t.Fatalf("an edit to bodies of lib analysed %d packages and read %d from the store, want lib alone analysed", quiet.Stats.Analysed, quiet.Stats.FromStore)
	}

	c.edit("lib/lib.go", "return \"hello\"", "return \"hi\"")
	greet := c.run(e)
	if got, want := changes(quiet, greet, "TestHello"), []Change{{"changed", "example.com/fixture/lib.(English).Greet"}}; !slices.Equal(got, want) {
		t.Fatalf("the change to TestHello is %v, want %v", got, want)
	}
	if got, want := changedTests(quiet, greet), []string{"TestHello", "TestHello/english"}; !slices.Equal(got, want) {
		t.Fatalf("an edit to the method Hello calls through an interface changed %v, want %v", got, want)
	}

	c.edit("lib/lib.go", "type French struct{}", "func (English) Farewell() string { return \"bye\" }\n\ntype French struct{}")
	method := c.run(e)
	if got, want := changes(greet, method, "TestHello"), []Change{{"added", "example.com/fixture/lib.(English).Farewell"}}; !slices.Equal(got, want) {
		t.Fatalf("a new method of a type TestHello uses changed %v, want %v", got, want)
	}
	if got, want := changedTests(greet, method), []string{"TestHello", "TestHello/english"}; !slices.Equal(got, want) {
		t.Fatalf("a new method of a type TestSum never uses changed %v, want %v", got, want)
	}

	fresh := *e
	fresh.Fresh = true
	fromNothing := c.run(&fresh)
	if fromNothing.Stats.FromStore != 0 {
		t.Fatalf("a run from nothing read %d summaries from the store", fromNothing.Stats.FromStore)
	}
	for i, s := range method.Summaries {
		a, _ := json.Marshal(s)
		b, _ := json.Marshal(fromNothing.Summaries[i])
		if string(a) != string(b) {
			t.Fatalf("the stored summary of %s differs from the one made from nothing", s.Path)
		}
	}
	stored := *e
	stored.NeedGraph = false
	if again := c.run(&stored); !again.Stats.KeysFromStore || len(changedTests(fromNothing, again)) != 0 {
		t.Fatalf("the keys the store holds for the binary (read: %t) differ from the keys from nothing for %v", again.Stats.KeysFromStore, changedTests(fromNothing, again))
	}
}

func TestADeclarationKeyCoversWhatItReferences(t *testing.T) {
	t.Parallel()
	c := newCheckout(t)
	e := engine()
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
	"embed"
	"io"
	"reflect"
	"text/template"
)

type Base struct{ N int }

type Opts struct{ Base }

type Word = int

type Aliased struct{ Word }

func Half() any { return 1 / 2 }

var table = []int{1, 2}

//go:embed data.txt

var Data string

//go:embed one` + "\u00a0" + `two
var Pair embed.FS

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

type Result interface{ Value() int }

type Item struct{}

func (Item) Value() int { return 1 }

func Items(yield func(Item) bool) { yield(Item{}) }

type plug interface{ plug() int }

type socket struct{}

func (socket) plug() int { return 1 }

func (socket) idle() int { return 1 }

func Plugged() int { var p plug = socket{}; return p.plug() }

type Runner struct{}

func (Runner) Run() int { return 1 }

func Invoke[T interface{ Run() int }](x T) int { return x.Run() }

func Largest(a, b int) int { return max(a, b) }

const (
	First = iota
	Second
)

var Names = map[string]int{"a": 1}

var any1, any2 any = 1, 1

var room = make([]int, 0, 1)
`,
	"more/pick.go":   "package more\n\nimport pick \"example.com/fixture/left\"\n\nfunc Picked() int { return pick.N() }\n",
	"more/both.go":   "package more\n\nimport (\n\t\"example.com/fixture/left\"\n\t\"example.com/fixture/right\"\n)\n\nfunc Both() int { return left.N() + right.N() }\n",
	"more/loop.go":   "package more\n\nfunc Funcs() (fs []func() int) {\n\tfor i := 0; i < 3; i++ {\n\t\tfs = append(fs, func() int { return i })\n\t}\n\treturn fs\n}\n",
	"more/data.txt":  "one\n",
	"more/one":       "foo\n",
	"more/two":       "bar\n",
	"left/left.go":   "package left\n\nfunc N() int { return 1 }\n\ntype A struct{}\n\nfunc (A) V() int { return 1 }\n\ntype B struct{}\n\nfunc (B) V() int { return 2 }\n\nfunc Make() A { return A{} }\n",
	"order/a/a.go":   "package a\n\nfunc init() {}\n",
	"order/b/b.go":   "package b\n\nfunc init() {}\n",
	"more/order.go":  "package more\n\nimport (\n\t_ \"example.com/fixture/order/a\"\n\t_ \"example.com/fixture/order/b\"\n)\n\nvar turn int\n\nfunc next() int { turn++; return turn }\n\nvar turn1 = next()\n\nvar turn2 = next()\n",
	"right/right.go": "package right\n\nfunc N() int { return 2 }\n",
	"named/named.go": "package named\n\ntype T struct{}\n",
	"more/more_test.go": `package more

import (
	"fmt"
	"reflect"
	"testing"

	"example.com/fixture/left"
	named "example.com/fixture/named"
)

func fail(t *testing.T, bad bool) {
	if bad {
		t.Fatal("bad")
	}
}

func TestAlias(t *testing.T) {
	fail(t, reflect.TypeOf(Aliased{}).Field(0).Type.Kind() != reflect.Int)
}

func TestCapture(t *testing.T) {
	x, y := 1, 2
	t.Run("compare", func(t *testing.T) { fail(t, x >= y) })
}

func TestData(t *testing.T) { fail(t, Data != "one\\n") }

func TestEmbedded(t *testing.T) {
	var o Opts
	for range 200 {
		o.N++
	}
	fail(t, int(o.N) != 200)
}

func TestFlow(t *testing.T) {
	id := 0
	t.Run("create", func(t *testing.T) { id = Twice(1) })
	t.Run("read", func(t *testing.T) { fail(t, id != 2) })
}

func TestGeneric(t *testing.T) { fail(t, Invoke(Runner{}) != 1) }

func TestHalf(t *testing.T) { fail(t, Half() != any(0)) }

func TestIota(t *testing.T) { fail(t, Second != 1) }

func TestIter(t *testing.T) {
	var x Result
	for x = range Items {
		fail(t, x.Value() != 1)
	}
}

func TestLocal(t *testing.T) {
	type widget struct{}
	fail(t, reflect.TypeOf(widget{}).Name() != "widget")
}

func TestLoop(t *testing.T) { fail(t, Funcs()[0]() != 0) }

func TestMake(t *testing.T) { fail(t, left.Make().V() != 1) }

func TestMax(t *testing.T) { fail(t, Largest(1, 2) != 2) }

func TestMethods(t *testing.T) { fail(t, Methods() != 1) }

func TestNames(t *testing.T) { fail(t, Names["a"] != 1) }

func TestPackageName(t *testing.T) { fail(t, fmt.Sprintf("%T", named.T{}) != "named.T") }

func TestPair(t *testing.T) {
	b, err := Pair.ReadFile("two")
	fail(t, err != nil || string(b) != "bar\\n")
}

func TestParallel(t *testing.T) {
	x := 0
	t.Run("read", func(t *testing.T) {
		t.Parallel()
		fail(t, x != 1)
	})
	t.Run("write", func(t *testing.T) { x = 1 })
}

func TestPicked(t *testing.T) { fail(t, Picked() != 1 || Both() != 3) }

func TestPlug(t *testing.T) { fail(t, Plugged() != 1) }

func TestTemplate(t *testing.T) { fail(t, Render() != nil) }

type Suite struct{}

func (Suite) TestBuild(t *testing.T) { t.Fail() }

func (Suite) TestOnlyAMethod(t *testing.T) {}

func TestBuild(t *testing.T) {}
`,
}

func TestEditsThatChangeWhatATestRunsChangeItsKey(t *testing.T) {
	t.Parallel()
	c := newCheckout(t, constructs)
	c.pkg = "./more"
	all := []string{"TestAlias", "TestBuild", "TestCapture", "TestCapture/compare", "TestData", "TestEmbedded", "TestFlow", "TestFlow/create", "TestFlow/read",
		"TestGeneric", "TestHalf", "TestIota", "TestIter", "TestLocal", "TestLoop", "TestMake", "TestMax", "TestMethods", "TestNames", "TestPackageName",
		"TestPair", "TestParallel", "TestParallel/read", "TestParallel/write", "TestPicked", "TestPlug", "TestTemplate"}
	code := func(old, replacement string) func() { return func() { c.edit("more/more.go", old, replacement) } }
	tests := func(old, replacement string) func() {
		return func() { c.edit("more/more_test.go", old, replacement) }
	}
	c.steps(all, []step{
		{"a field type of an embedded struct", code("type Base struct{ N int }", "type Base struct{ N int8 }"), []string{"TestEmbedded"}},
		{"an embedded alias of a basic type", code("type Word = int", "type Word = byte"), []string{"TestAlias"}},
		{"a literal's kind", code("return 1 / 2", "return 1.0 / 2"), []string{"TestHalf"}},
		{"a subtest that sets what its sibling reads", tests("id = Twice(1)", "id = Twice(3)"), []string{"TestFlow", "TestFlow/create", "TestFlow/read"}},
		{"which value a captured variable gets", tests("x, y := 1, 2", "y, x := 1, 2"), []string{"TestCapture", "TestCapture/compare"}},
		{"a serial subtest that runs before a parallel one resumes", tests("{ x = 1 }", "{ x = 2 }"), []string{"TestParallel", "TestParallel/read", "TestParallel/write"}},
		{"a method that a range over a function puts in an interface", code("func (Item) Value() int { return 1 }", "func (Item) Value() int { return 2 }"), []string{"TestIter"}},
		{"a method that a type argument's constraint calls", code("func (Runner) Run() int { return 1 }", "func (Runner) Run() int { return 2 }"), []string{"TestGeneric"}},
		{"a local type's name", tests("type widget struct{}\n\tfail(t, reflect.TypeOf(widget{})", "type gadget struct{}\n\tfail(t, reflect.TypeOf(gadget{})"), []string{"TestLocal"}},
		{"a directive across a blank line", code("func Twice(", "//go:noinline\n\nfunc Twice("), []string{"TestFlow", "TestFlow/create", "TestFlow/read"}},
		{"an embedded file named across a blank line", func() { c.write("more/data.txt", "two\n") }, []string{"TestData", "TestPair"}},
		{"an embedded file whose patterns a no-break space splits", func() { c.write("more/two", "baz\n") }, []string{"TestData", "TestPair"}},
		{"a method's receiver from value to pointer", code("func (Closer) Close()", "func (*Closer) Close()"), []string{"TestMethods"}},
		{"a method that reflection calls through a method's result", code(`return "n"`, `return "m"`), []string{"TestTemplate"}},
		{"an unexported method that an interface calls", code("func (socket) plug() int { return 1 }", "func (socket) plug() int { return 2 }"), []string{"TestPlug"}},
		{"a method of a type it uses that no code names", code("func (socket) idle() int { return 1 }", "func (socket) idle() int { return 2 }"), []string{"TestPlug"}},
		{"the expression an implied constant repeats", code("First = iota\n", "First = iota + 1\n"), []string{"TestIota"}},
		{"a package function that shadows a built-in one", code("const (", "func max(a, b int) int { return a }\n\nconst ("), []string{"TestMax"}},
		{"a variable whose initializer runs nothing", code(`{"a": 1}`, `{"a": 2}`), []string{"TestNames"}},
		{"the package an import name stands for", func() { c.edit("more/pick.go", "fixture/left", "fixture/right") }, []string{"TestPicked"}},
		{"a package's name", func() { c.edit("named/named.go", "package named", "package renamed") }, []string{"TestPackageName"}},
		{"the language version a file's build constraint sets", func() { c.edit("more/loop.go", "package more", "//go:build go1.21\n\npackage more") }, []string{"TestLoop"}},
		{"a method named like a test", tests("func (Suite) TestBuild(t *testing.T) { t.Fail() }", "func (Suite) TestBuild(t *testing.T) {}"), nil},
		{"the test of that name", tests("func TestBuild(t *testing.T) {}", "func TestBuild(t *testing.T) { t.Fail() }"), []string{"TestBuild"}},
		{"an initializer that indexes", code("var table = []int{1, 2}", "var table = []int{1, 2}\n\nvar third = table[2]"), all},
		{"an initializer that compares interfaces", code("var any1,", "var same = any1 == any2\n\nvar any1,"), all},
		{"what that comparison reads", code("any = 1, 1", "any = []int{1}, []int{1}"), all},
		{"an initializer with an interface key", code("var room", "var byKey = map[any]int{any1: 1}\n\nvar room"), all},
		{"an initializer that appends", code("var room = make([]int, 0, 1)", "var room = make([]int, 0, 1)\n\nvar ignored = append(room, 1)"), all},
		{"what that initializer appends", code("append(room, 1)", "append(room, 2)"), all},
		{"the type that a function of another package returns", func() { c.edit("left/left.go", "func Make() A { return A{} }", "func Make() B { return B{} }") }, []string{"TestMake"}},
		{"which of two initializers runs first", func() {
			c.edit("more/order.go", "var turn1 = next()\n\nvar turn2 = next()", "var turn2 = next()\n\nvar turn1 = next()")
		}, all},
		{"an import that makes another package initialize first", func() { c.edit("order/a/a.go", "package a", "package a\n\nimport _ \"example.com/fixture/order/b\"") }, all},
		{"an init function", func() { c.write("more/init.go", "package more\n\nfunc init() { Names = nil }\n") }, all},
		{"a TestMain", func() {
			c.write("more/main_test.go", "package more\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestMain(m *testing.M) { os.Exit(m.Run()) }\n")
		}, all},
		{"a //go:debug line in another test file", func() { c.write("more/debug_test.go", "//go:debug panicnil=1\npackage more\n") }, all},
		{"the build tags", func() { c.tags = []string{"first"} }, all},
		{"which build tags", func() { c.tags = []string{"other"} }, all},
	})
}

func (c *checkout) noKey(want string) {
	c.t.Helper()
	for name, key := range byName(c.run(engine())) {
		if !strings.HasPrefix(key, "unknown: ") || !strings.Contains(key, want) {
			c.t.Errorf("%s has the key %q, want none because %s", name, key, want)
		}
	}
}

func TestCodeThatIsNotFollowedLeavesNoKey(t *testing.T) {
	t.Parallel()
	test := map[string]string{"low/low_test.go": "package low\n\nimport \"testing\"\n\nfunc TestLoad(t *testing.T) { _ = Load() }\n\nfunc TestOther(t *testing.T) {}\n"}
	for name, c := range map[string]struct {
		files  map[string]string
		reason string
	}{
		"assembly": {map[string]string{
			"low/low.go": "package low\n\nfunc Load() int64\n",
			"low/low.s":  "#include \"textflag.h\"\n\nTEXT \u00b7Load(SB),NOSPLIT,$0-8\n\tMOVQ $1, ret+0(FP)\n\tRET\n",
		}, "example.com/fixture/low compiles low.s"},
		"linkname": {map[string]string{
			"low/low.go": "package low\n\nimport _ \"unsafe\"\n\nfunc Load() int64 { return v }\n\n//go:linkname v runtime.v\nvar v int64\n",
		}, "example.com/fixture/low joins declarations by //go:linkname in low.go"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkout := newCheckout(t, test, c.files)
			checkout.pkg = "./low"
			checkout.noKey(c.reason)
		})
	}
}

func module(t *testing.T, dir, version string, files map[string]string) {
	t.Helper()
	at := filepath.Join(dir, "example.com", "third", "@v")
	if err := os.MkdirAll(at, 0o755); err != nil {
		t.Fatal(err)
	}
	const mod = "module example.com/third\n\ngo 1.27\n"
	for name, text := range map[string]string{".info": `{"Version":"` + version + `"}`, ".mod": mod} {
		if err := os.WriteFile(filepath.Join(at, version+name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f, err := os.Create(filepath.Join(at, version+".zip"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z := zip.NewWriter(f)
	all := maps.Clone(files)
	all["go.mod"] = mod
	for name, text := range all {
		w, err := z.Create("example.com/third@" + version + "/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
}

const third = "package third\n\nfunc N() int { return 1 }\n\nfunc Unused() int { return 1 }\n"

const gomod = "module example.com/fixture\n\ngo 1.27\n\nrequire example.com/third v1.0.0\n"

func newUser(t *testing.T, proxy string, files map[string]string) *checkout {
	all := map[string]string{
		"go.mod":          gomod,
		"use/use.go":      "package use\n\nvar Hidden = 1\n",
		"use/use_test.go": "package use\n\nimport (\n\t\"testing\"\n\n\t\"example.com/third\"\n)\n\nfunc TestN(t *testing.T) { _ = third.N() }\n\nfunc TestNone(t *testing.T) {}\n",
	}
	maps.Copy(all, files)
	c := newCheckout(t, all)
	c.pkg = "./use"
	c.set("GOPROXY", "file://"+filepath.ToSlash(proxy))
	c.set("GOSUMDB", "off")
	c.set("GOFLAGS", "-mod=mod -modcacherw")
	return c
}

func TestAModuleIsKeyedByItsVersionAndChecksumOrByItsFilesWhenADirectoryReplacesIt(t *testing.T) {
	t.Parallel()
	proxy := t.TempDir()
	module(t, proxy, "v1.0.0", map[string]string{"third.go": third})
	module(t, proxy, "v1.1.0", map[string]string{"third.go": third})
	module(t, proxy, "v1.4.0", map[string]string{"third.go": third + "\ntype Broken struct{ F missing }\n"})
	const replaced = "\nreplace example.com/third => ./third\n"
	c := newUser(t, proxy, map[string]string{
		"third/go.mod":    "module example.com/third\n\ngo 1.21\n",
		"third/third.go":  third,
		"third2/go.mod":   "module example.com/third\n\ngo 1.21\n",
		"third2/third.go": third,
	})
	all := []string{"TestN", "TestNone"}
	c.steps(all, []step{
		{"the version of a module", func() { c.edit("go.mod", "v1.0.0", "v1.1.0") }, all},
		{"the checksum of that version", func() {
			module(t, proxy, "v1.1.0", map[string]string{"third.go": strings.Replace(third, "return 1", "return 2", 1)})
			if err := os.Remove(filepath.Join(c.dir, "go.sum")); err != nil {
				t.Fatal(err)
			}
			c.set("GOMODCACHE", t.TempDir())
		}, all},
		{"the directory that replaces it", func() { c.write("go.mod", gomod+replaced) }, all},
		{"a function of that directory", func() { c.edit("third/third.go", "return 1", "return 3") }, []string{"TestN"}},
		{"a function of it that no test reaches", func() { c.edit("third/third.go", "Unused() int { return 1", "Unused() int { return 3") }, nil},
		{"the language version of its module", func() { c.edit("third/go.mod", "go 1.21", "go 1.22") }, []string{"TestN"}},
		{"the required version of a replaced module, which the binary records", func() { c.edit("go.mod", "v1.0.0", "v1.1.0") }, all},
		{"a directory of another name with the same files, which the binary records too", func() {
			c.write("third2/third.go", strings.NewReplacer("N() int { return 1", "N() int { return 3", "Unused() int { return 1", "Unused() int { return 3").Replace(third))
			c.edit("third2/go.mod", "go 1.21", "go 1.22")
			c.edit("go.mod", "=> ./third", "=> ./third2")
		}, all},
		{"a function of the directory it now names", func() { c.edit("third2/third.go", "N() int { return 3", "N() int { return 4") }, []string{"TestN"}},
	})
	c.write("go.mod", strings.Replace(gomod, "v1.0.0", "v1.4.0", 1))
	c.edit("use/use_test.go", "third.N()", "third.Broken{}.F.G")
	c.noKey("TestN uses the name G, which the type checker did not resolve")
}

func TestAModuleDependencyThatCanReachCodeNothingMentionsLeavesNoKey(t *testing.T) {
	t.Parallel()
	const linking = "package third\n\nimport _ \"unsafe\"\n\n"
	const plain = "package third\n\nfunc N() int { return 1 }\n"
	lister := linking + "//go:linkname typelinks reflect.typelinks\nfunc typelinks()\n\nfunc New() any { return reader{} }\n\ntype reader struct{}\n\nfunc (reader) String() string { typelinks(); return \"\" }\n\nfunc N() int { return 1 }\n"
	for name, c := range map[string]struct {
		files  map[string]string
		reason string
	}{
		"it imports our package": {map[string]string{"third.go": "package third\n\nimport \"example.com/fixture/lib\"\n\nfunc N() int { return lib.Add(1, 0) }\n"},
			"example.com/third imports example.com/fixture/lib"},
		"its linkname names our variable": {map[string]string{"third.go": linking + "//go:linkname hidden example.com/fixture/use.Hidden\nvar hidden int\n\nfunc N() int { return hidden }\n"},
			"example.com/third links to example.com/fixture/use.Hidden"},
		"its assembly names our variable": {map[string]string{
			"third.go": "package third\n\nfunc N() int64\n",
			"third.s":  "#include \"textflag.h\"\n\nTEXT \u00b7N(SB),NOSPLIT,$0-8\n\tMOVQ example\u00b7com\u2215fixture\u2215use\u00b7Hidden(SB), AX\n\tMOVQ AX, ret+0(FP)\n\tRET\n",
		}, "is not a version testkeys has audited"},
		"a method that nothing names lists the binary's types": {map[string]string{"third.go": lister}, "example.com/third links to reflect.typelinks"},
		"it reads the runtime's tables": {map[string]string{"third.go": linking + "//go:linkname findfunc runtime.findfunc\nfunc findfunc(uintptr)\n\nfunc N() int { return 1 }\n"},
			"example.com/third links to runtime.findfunc"},
		"it compiles an object file": {map[string]string{"third.go": plain, "lib_amd64.syso": "object"}, "example.com/third compiles lib_amd64.syso"},
		"its cgo line, spelled with a tab, links a library": {map[string]string{
			"third.go": "//go:build cgo\n\npackage third\n\n/*\n#cgo\tLDFLAGS: -lprebuilt\n*/\nimport \"C\"\n\nfunc N() int { return 1 }\n",
			"pure.go":  "//go:build !cgo\n\npackage third\n\nfunc N() int { return 1 }\n",
		}, "example.com/third builds its C code with -lprebuilt"},
		"its assembly names our variable through a header's macro": {map[string]string{
			"third.go":         "package third\n\nfunc N() int64\n",
			"third.s":          "#include \"textflag.h\"\n#include \"include/target.h\"\n\nTEXT \u00b7N(SB),NOSPLIT,$0-8\n\tMOVQ TARGET(SB), AX\n\tMOVQ AX, ret+0(FP)\n\tRET\n",
			"include/target.h": "#define TARGET example\u00b7com\u2215fixture\u2215use\u00b7Hidden\n",
		}, "is not a version testkeys has audited"},
		"its assembly names our variable in the branch that only Go's assembler takes": {map[string]string{
			"third.go":         "package third\n\nfunc N() int64\n",
			"third.s":          "#include \"textflag.h\"\n#ifdef __ASSEMBLER__\n#define TARGET $1\n#else\n#include \"include/target.h\"\n#endif\n\nTEXT \u00b7N(SB),NOSPLIT,$0-8\n\tMOVQ TARGET(SB), AX\n\tMOVQ AX, ret+0(FP)\n\tRET\n",
			"include/target.h": "#include \"include/inner.h\"\n",
			"include/inner.h":  "#define TARGET example\u00b7com\u2215fixture\u2215use\u00b7Hidden\n",
		}, "is not a version testkeys has audited"},
		"its assembly makes an include out of a macro": {map[string]string{
			"third.go": "package third\n\nfunc N() int64\n",
			"third.s":  "#define H #\nH include \"/nowhere/value.h\"\n\nTEXT \u00b7N(SB),$0-8\n\tMOVQ $1, ret+0(FP)\n\tRET\n",
		}, "is not a version testkeys has audited"},
		"its assembly includes what is no file name": {map[string]string{
			"third.go": "package third\n\nfunc N() int64\n",
			"third.s":  "#include <value.h>\n\nTEXT \u00b7N(SB),$0-8\n\tMOVQ $1, ret+0(FP)\n\tRET\n",
		}, "is not a version testkeys has audited"},
		"its assembly includes a header its assembler does not find": {map[string]string{
			"third.go": "package third\n\nfunc N() int64\n",
			"third.s":  "#include /* a */ \"value.h\"\n\nTEXT \u00b7N(SB),$0-8\n\tMOVQ $1, ret+0(FP)\n\tRET\n",
		}, "is not a version testkeys has audited"},
		"its assembly includes a header outside its module": {map[string]string{
			"third.go": "package third\n\nfunc N() int64\n",
			"third.s":  "#include \"/nowhere/value.h\"\n\nTEXT \u00b7N(SB),$0-8\n\tMOVQ $VALUE, ret+0(FP)\n\tRET\n",
		}, "is not a version testkeys has audited"},
		"its cgo includes a header outside its module": {map[string]string{
			"third.go": "package third\n\n/*\n#include \"/nowhere/value.h\"\n*/\nimport \"C\"\n\nfunc N() int { return 1 }\n",
		}, "example.com/third includes /nowhere/value.h, which testkeys cannot read"},
		"an include spelled with comments and a splice": {map[string]string{
			"third.go": "package third\n\nimport \"C\"\n\nfunc N() int { return 1 }\n",
			"third.c":  "/* a */ # \\\n/* b */ include \"/nowhere/value.h\"\n",
		}, "example.com/third includes /nowhere/value.h, which testkeys cannot read"},
		"its include climbs out of its module": {map[string]string{
			"third.go": "package third\n\nimport \"C\"\n\nfunc N() int { return 1 }\n",
			"third.c":  "#include \"../../value.h\"\n",
		}, "example.com/third includes ../../value.h, which the compiler does not find"},
		"the compiler fails on it": {map[string]string{
			"third.go": "package third\n\nimport \"C\"\n\nfunc N() int { return 1 }\n",
			"third.c":  "#error no\n",
		}, "example.com/third compiles third.c, and the compiler cannot say what it includes"},
		"its include is a name the preprocessor makes": {map[string]string{
			"third.go": "package third\n\nimport \"C\"\n\nfunc N() int { return 1 }\n",
			"third.c":  "#define H \"value.h\"\n#include H\n",
		}, "example.com/third includes value.h, which the compiler does not find"},
		"its inline assembly reads a file": {map[string]string{
			"third.go": "package third\n\n// static void f(void) { __asm__(\".incbin \\\"/nowhere/value\\\"\"); }\nimport \"C\"\n\nfunc N() int { return 1 }\n",
		}, "example.com/third reads a file through .incbin or .include"},
		"its C code names our variable": {map[string]string{
			"third.go": "package third\n\n// extern long hidden __asm__(\"example.com/fixture/use.Hidden\");\nimport \"C\"\n\nfunc N() int { return 1 }\n",
		}, "example.com/third links to example.com/fixture/use.Hidden"},
		"a header that its -I flag finds names our variable": {map[string]string{
			"third.go":        "package third\n\n/*\n#cgo CFLAGS: -I${SRCDIR}/include\n#include <inner.h>\n*/\nimport \"C\"\n\nfunc N() int { return 1 }\n",
			"include/inner.h": "extern long hidden __asm__(\"example.com/fixture/use.Hidden\");\n",
		}, "example.com/third links to example.com/fixture/use.Hidden"},
		"it compiles Fortran": {map[string]string{"third.go": "package third\n\nimport \"C\"\n\nfunc N() int { return 1 }\n", "x.f": "      END\n"},
			"example.com/third compiles x.f"},
		"its assembly includes its own header and the toolchain's": {map[string]string{
			"third.go": "package third\n\nfunc N() int64\n",
			"third.s":  "#include \"textflag.h\"\n#include \"go_asm.h\"\n#include \"one.h\"\n\nTEXT \u00b7N(SB),NOSPLIT,$0-8\n\tMOVQ $ONE, ret+0(FP)\n\tRET\n",
			"one.h":    "#define ONE 1\n",
		}, "is not a version testkeys has audited"},
		"its C code includes its own header and the system's": {map[string]string{
			"third.go": "package third\n\n/*\n#include <stdio.h>\n#include \"stdlib.h\"\n#include \"one.h\"\n*/\nimport \"C\"\n\nfunc N() int { return 1 }\n",
			"one.h":    "#define ONE 1\n",
		}, ""},
		"it only reads the clock": {map[string]string{"third.go": linking + "//go:linkname nanotime runtime.nanotime\nfunc nanotime() int64\n\nfunc N() int { return int(nanotime()) }\n"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			proxy := t.TempDir()
			module(t, proxy, "v1.0.0", c.files)
			checkout := newUser(t, proxy, nil)
			checkout.set("CGO_ENABLED", "1")
			if c.reason != "" {
				checkout.noKey(c.reason)
				return
			}
			res := checkout.run(engine())
			for name, key := range byName(res) {
				if len(key) != 64 {
					t.Errorf("%s has no key: %s", name, key)
				}
			}
			for _, setting := range res.Graph.Parts("TestN").Settings {
				if strings.HasPrefix(setting, "header ") {
					t.Errorf("a header of the module or of the system joined the key by its bytes: %s", setting)
				}
			}
		})
	}
}

func TestAnotherChoiceOfADependencysFilesIsReadAgain(t *testing.T) {
	t.Parallel()
	proxy := t.TempDir()
	module(t, proxy, "v1.0.0", map[string]string{
		"third.go":   "package third\n\nfunc N() int { return 1 }\n",
		"linking.go": "//go:build linking\n\npackage third\n\nimport _ \"unsafe\"\n\n//go:linkname findfunc runtime.findfunc\nfunc findfunc(uintptr)\n",
	})
	c := newUser(t, proxy, nil)
	e := engine()
	for name, key := range byName(c.run(e)) {
		if len(key) != 64 {
			t.Fatalf("%s has no key: %s", name, key)
		}
	}
	c.tags = []string{"linking"}
	for name, key := range byName(c.run(e)) {
		if !strings.Contains(key, "example.com/third links to runtime.findfunc") {
			t.Errorf("with the tag that adds the linking file, %s has %q, want no key", name, key)
		}
	}
}

// This test is the one here that sets a variable of the process, CPATH, which the compiler the
// analysis asks what its C code includes reads from its own environment. So it runs alone.
func TestAHeaderOutsideADependencysModuleJoinsTheKeyWithItsBytes(t *testing.T) {
	shared := t.TempDir()
	header := filepath.Join(shared, "value.h")
	all := []string{"TestN", "TestNone"}
	cgo := func(include string) map[string]string {
		return map[string]string{"third.go": "package third\n\n/*\n" + include +
			"\nstatic int read_value(void) { return VALUE; }\n*/\nimport \"C\"\n\nfunc N() int { return int(C.read_value()) }\n"}
	}
	for name, c := range map[string]struct {
		files map[string]string
		gone  string
		path  bool
		cc    string
	}{
		"named by an absolute path": {cgo(`#include "` + header + `"`), "includes " + header + ", which testkeys cannot read", false, ""},
		"after a vertical tab":      {cgo("#\vinclude \"" + header + "\""), "includes " + header + ", which testkeys cannot read", false, ""},
		"found through CPATH":       {cgo("#include <value.h>"), "includes value.h, which the compiler does not find", true, ""},
		// The compiler lists the directories of these flags with its own, and they are the
		// build's choice, not the system's.
		"found through an -I flag of CC":       {cgo("#include <value.h>"), "includes value.h, which the compiler does not find", false, "gcc -I " + shared},
		"found through an -isystem flag of CC": {cgo("#include <value.h>"), "includes value.h, which the compiler does not find", false, "gcc -isystem" + shared},
		// cgo writes the preambles of the files that export a function one after the other into
		// _cgo_export.h, which _cgo_export.c and any C file of the package can include: a macro of
		// one preamble, or of that C file, selects the include of another.
		"in the export header, under a macro of another file's preamble": {map[string]string{
			"a.go": "package third\n\n/*\n#define ALT 1\n*/\nimport \"C\"\n\n//export A\nfunc A() {}\n",
			"b.go": "package third\n\n/*\n#ifdef ALT\n#include \"" + header + "\"\n#endif\n*/\nimport \"C\"\n\n//export B\nfunc B() {}\n\nfunc N() int { return 1 }\n",
		}, "includes " + header + ", which testkeys cannot read", false, ""},
		"in the export header, under a macro of the C file that includes it": {map[string]string{
			"third.go": "package third\n\n/*\n#ifdef WANT\n#include \"" + header + "\"\n#endif\n*/\nimport \"C\"\n\n//export A\nfunc A() {}\n\nfunc N() int { return 1 }\n",
			"third.c":  "#define WANT 1\n#include \"_cgo_export.h\"\n",
		}, "includes " + header + ", which testkeys cannot read", false, ""},
		// cgo joins the comments of a preamble with nothing between them (commentText in
		// cmd/cgo/ast.go), so the second comment goes on the line of the first.
		"after a comment that ends on the line of a condition": {map[string]string{
			"third.go": "package third\n\n/*\n#if 0*/\n/* || 1\n#include \"" + header + "\"\n#endif\nstatic int read_value(void) { return VALUE; }\n*/\nimport \"C\"\n\nfunc N() int { return int(C.read_value()) }\n",
		}, "includes " + header + ", which testkeys cannot read", false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			define := func(value string) {
				if err := os.WriteFile(header, []byte("#define VALUE "+value+"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			define("1")
			proxy := t.TempDir()
			module(t, proxy, "v1.0.0", c.files)
			checkout := newUser(t, proxy, nil)
			checkout.set("CGO_ENABLED", "1")
			if c.path {
				t.Setenv("CPATH", shared)
			}
			if c.cc != "" {
				checkout.set("CC", c.cc)
			}
			e := engine()
			e.NeedGraph = false
			first := checkout.run(e)
			for name, key := range byName(first) {
				if len(key) != 64 {
					t.Fatalf("%s has no key: %s", name, key)
				}
			}
			define("2")
			if got := changedTests(first, checkout.run(e)); !slices.Equal(got, all) {
				t.Errorf("an edit to the header changed the keys of %v, want %v", got, all)
			}
			if err := os.Remove(header); err != nil {
				t.Fatal(err)
			}
			for name, key := range byName(checkout.run(e)) {
				if !strings.Contains(key, c.gone) {
					t.Errorf("without the header %s has %q, want no key because %s", name, key, c.gone)
				}
			}
		})
	}
}

// The C code of the standard library is compiled with the flags and the environment of the build,
// as a dependency's is: a header that CPATH puts before the system's joins the key with its bytes.
// This test sets a variable of the process, so it runs alone.
func TestAHeaderThatTheStandardLibrarysCCodeReadsJoinsTheKeyWithItsBytes(t *testing.T) {
	shared := t.TempDir()
	header := filepath.Join(shared, "pwd.h")
	define := func(value string) {
		if err := os.WriteFile(header, []byte("#include_next <pwd.h>\n#define TESTKEYS_VALUE "+value+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	define("1")
	proxy := t.TempDir()
	module(t, proxy, "v1.0.0", map[string]string{"third.go": "package third\n\nimport \"os/user\"\n\nfunc N() int {\n\tif _, err := user.Current(); err != nil {\n\t\treturn 0\n\t}\n\treturn 1\n}\n"})
	c := newUser(t, proxy, nil)
	c.set("CGO_ENABLED", "1")
	t.Setenv("CPATH", shared)
	e := engine()
	e.NeedGraph = false
	first := c.run(e)
	for name, key := range byName(first) {
		if len(key) != 64 {
			t.Fatalf("%s has no key: %s", name, key)
		}
	}
	all := []string{"TestN", "TestNone"}
	define("2")
	second := c.run(e)
	if got := changedTests(first, second); !slices.Equal(got, all) {
		t.Errorf("an edit to the header that os/user reads changed the keys of %v, want %v", got, all)
	}
	if err := os.Remove(header); err != nil {
		t.Fatal(err)
	}
	if got := changedTests(second, c.run(e)); !slices.Equal(got, all) {
		t.Errorf("without the header the keys of %v changed, want %v", got, all)
	}
	// A header there is read for the names it links to, as a dependency's is.
	if err := os.WriteFile(header, []byte("#include_next <pwd.h>\nextern long hidden __asm__(\"example.com/fixture/use.Hidden\");\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, key := range byName(c.run(e)) {
		if !strings.Contains(key, "os/user links to example.com/fixture/use.Hidden") {
			t.Errorf("with a header that names our variable %s has %q, want no key", name, key)
		}
	}
}

func TestACompilerThatStopsAnsweringLeavesNoKeyThoughTheStoreHoldsOne(t *testing.T) {
	t.Parallel()
	cc := filepath.Join(t.TempDir(), "cc")
	answer := func(script string) {
		if err := os.WriteFile(cc, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	answer(`exec gcc "$@"`)
	proxy := t.TempDir()
	module(t, proxy, "v1.0.0", map[string]string{"third.go": "package third\n\nimport \"C\"\n\nfunc N() int { return 1 }\n",
		"third.c": "#include <stdio.h>\n"})
	c := newUser(t, proxy, nil)
	c.set("CGO_ENABLED", "1")
	c.set("CC", cc)
	e := engine()
	e.NeedGraph = false
	for name, key := range byName(c.run(e)) {
		if len(key) != 64 {
			t.Fatalf("%s has no key: %s", name, key)
		}
	}
	answer("exit 1")
	// runtime/cgo, which the cgo package imports, is the first package the run compiles C of.
	const want = " compiles C, and "
	for name, key := range byName(c.run(e)) {
		if !strings.Contains(key, want) || !strings.Contains(key, "does not list its include directories") {
			t.Errorf("%s has %q, want no key because the compiler does not answer", name, key)
		}
	}
}

// The preamble of a cgo file is what the compiler is asked about, and it is a function of the
// file's bytes alone: the same bytes give one value wherever the file is, and one byte of the
// comment gives another.
func TestThePreambleOfACgoFileIsAFunctionOfItsBytesAlone(t *testing.T) {
	t.Parallel()
	const src = "package third\n\n/*\n#include \"one.h\"\nstatic int three(void) { return 3; }\n*/\nimport \"C\"\n\nfunc N() int { return int(C.three()) }\n"
	first, _, err := preamble([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(first), "#include \"one.h\"") {
		t.Fatalf("the preamble holds no include: %q", first)
	}
	again, _, err := preamble([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if string(again) != string(first) {
		t.Errorf("the same bytes gave %q and then %q", first, again)
	}
	other, _, err := preamble([]byte(strings.Replace(src, "return 3;", "return 4;", 1)))
	if err != nil {
		t.Fatal(err)
	}
	if string(other) == string(first) {
		t.Errorf("one changed byte of the comment gave the same preamble %q", other)
	}
}

// The files that testkeys gives the compiler for a cgo package hold what cgo writes into them: each
// .cgo2.c up to the code cgo makes for the C names its file uses, and each directive of
// _cgo_export.h, _cgo_export.c and _cgo_main.c. The package joins block comments, holds a #cgo
// line and a #line of its own, puts a preamble on an import in parentheses, and has files with and
// without an //export line.
func TestTheFilesWrittenForCgoHoldWhatCgoWrites(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	files := map[string]string{
		"a.go": "package third\n\n/*\n#line 7 \"/elsewhere/a.go\"\n#define ALT 1*/\n/* + 2\n*/\n// #cgo CFLAGS: -DA\nimport \"C\"\n\n//export A\nfunc A() {}\n",
		"b.go": "package third\n\nimport (\n\t\"os\"\n\n\t// #ifdef ALT\n\t// #include <stdio.h>\n\t// #endif\n\t\"C\"\n)\n\nvar _ = os.Args\n\n//export B\nfunc B() {}\n",
		"c.go": "package third\n\n// #define C_ONLY 1\n// static int c_only(void) { return C_ONLY; }\nimport \"C\"\n\nfunc N() int { return int(C.c_only()) }\n",
	}
	var cgoFiles []string
	for name, src := range files {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		cgoFiles = append(cgoFiles, path)
	}
	slices.Sort(cgoFiles)
	theirs := filepath.Join(t.TempDir(), "b001") + string(filepath.Separator)
	if err := os.Mkdir(theirs, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", append([]string{"tool", "cgo", "-objdir", theirs, "-importpath", "example.com/third", "--"}, cgoFiles...)...)
	cmd.Dir, cmd.Env = dir, append(os.Environ(), "GOTOOLCHAIN=local", "CC=gcc")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("cgo: %v\n%s", err, out)
	}
	r := &run{e: engine(), bin: &golist.Binary{Env: map[string]string{"CC": "gcc", "GOOS": runtime.GOOS, "GOARCH": runtime.GOARCH}}}
	units, root, err := r.cgoUnits(context.Background(), &pkgState{pkg: &golist.Package{Dir: dir, CgoFiles: cgoFiles}})
	if root != "" {
		defer os.RemoveAll(root)
	}
	if err != nil {
		t.Fatal(err)
	}
	ours := units[0].objdir
	read := func(dir, name string) []byte {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	for _, file := range cgoFiles {
		name := strings.TrimSuffix(filepath.Base(file), ".go") + ".cgo2.c"
		if mine, cgo := read(ours, name), read(theirs, name); !bytes.HasPrefix(cgo, mine) {
			t.Errorf("%s is not the start of what cgo writes:\n%s\ncgo writes:\n%s", name, mine, cgo)
		}
	}
	directives := func(b []byte) []string {
		var lines []string
		for line := range strings.Lines(string(b)) {
			if line = strings.TrimSpace(line); strings.HasPrefix(line, "#") {
				lines = append(lines, line)
			}
		}
		return lines
	}
	for _, name := range []string{"_cgo_export.h", "_cgo_export.c", "_cgo_main.c"} {
		if mine, cgo := directives(read(ours, name)), directives(read(theirs, name)); !slices.Equal(mine, cgo) {
			t.Errorf("the directives of %s are\n%s\ncgo writes\n%s", name, strings.Join(mine, "\n"), strings.Join(cgo, "\n"))
		}
	}
	if header := read(ours, "_cgo_export.h"); !bytes.Contains(header, []byte("#define ALT 1 + 2")) || bytes.Contains(header, []byte("C_ONLY")) {
		t.Errorf("_cgo_export.h does not hold the preambles of the two files that export a function alone:\n%s", header)
	}
}

// Nothing the compiler says is kept, so a header that appears where the compiler looked, and one
// that shadows a header of the module, both reach the key of the next run.
func TestAHeaderThatAppearsAndShadowsAnothersMovesTheKeyOfTheNextRun(t *testing.T) {
	t.Parallel()
	outside := t.TempDir()
	common, shadow := filepath.Join(outside, "common.h"), filepath.Join(outside, "one.h")
	if err := os.WriteFile(common, []byte("#include \"one.h\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	proxy := t.TempDir()
	module(t, proxy, "v1.0.0", map[string]string{
		"third.go": "package third\n\n/*\n#include \"" + common + "\"\nstatic int value(void) { return ONE; }\n*/\nimport \"C\"\n\nfunc N() int { return int(C.value()) }\n",
		"one.h":    "#define ONE 1\n"})
	c := newUser(t, proxy, nil)
	c.set("CGO_ENABLED", "1")
	e := engine()
	e.NeedGraph = false
	first := byName(c.run(e))
	if again := byName(c.run(e)); !maps.Equal(again, first) {
		t.Fatalf("a run that changes nothing gave other keys")
	}
	// The compiler looks beside common.h before it looks in the module, so this file takes the
	// place of the module's one.h with no file of the first answer changing.
	if err := os.WriteFile(shadow, []byte("#define ONE 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if shadowed := byName(c.run(e)); maps.Equal(shadowed, first) {
		t.Errorf("a header that appeared and shadowed the module's own left every key as it was")
	}
	if err := os.Remove(shadow); err != nil {
		t.Fatal(err)
	}
	if back := byName(c.run(e)); !maps.Equal(back, first) {
		t.Errorf("with the shadowing header gone the keys are not those of the first run")
	}
}

// The compiler is asked on every run, and the file is parsed on the first alone: a later run
// reads the preamble of unchanged bytes from the store.
func TestACgoFileIsParsedOnceAndItsCompilerAskedOnEveryRun(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cc, calls := filepath.Join(dir, "cc"), filepath.Join(dir, "calls")
	// The calls about the files of the module alone are counted; runtime/cgo, which the cgo package
	// imports, is compiled too.
	const script = `#!/bin/sh
case " $* " in *" -MT "*"/example.com/third@"*) echo asked >> %s ;; esac
exec gcc "$@"
`
	if err := os.WriteFile(cc, fmt.Appendf(nil, script, calls), 0o755); err != nil {
		t.Fatal(err)
	}
	asked := func() int {
		b, err := os.ReadFile(calls)
		if err != nil {
			return 0
		}
		return strings.Count(string(b), "\n")
	}
	const source = "package third\n\n/*\n#include \"one.h\"\nstatic int value(void) { return ONE; }\n*/\nimport \"C\"\n\nfunc N() int { return int(C.value()) }\n"
	proxy := t.TempDir()
	module(t, proxy, "v1.0.0", map[string]string{"third.go": source, "one.h": "#define ONE 1\n"})
	c := newUser(t, proxy, nil)
	c.set("CGO_ENABLED", "1")
	c.set("CC", cc)
	e := engine()
	e.NeedGraph = false
	for name, key := range byName(c.run(e)) {
		if len(key) != 64 {
			t.Fatalf("after the first run %s has no key: %s", name, key)
		}
	}
	// The go command compiles three files that cgo writes for a package of one cgo file: its
	// .cgo2.c, _cgo_export.c and _cgo_main.c.
	const each = 3
	if got := asked(); got != each {
		t.Fatalf("the first run asked the compiler %d times, want %d", got, each)
	}
	// Under the file's bytes the store now holds a record whose text names a header no directory
	// of this build holds. A run that takes the preamble from the store asks the compiler about
	// that and has no key; a run that parses the file again never sees it.
	key := store.Key(preambleFormat, "test", hashBytes([]byte(source)))
	record := written(t, key, preambleRecord{Format: preambleFormat, Text: []byte("#include \"ghost.h\"\n")})
	if err := e.Store.Put(context.Background(), key, record); err != nil {
		t.Fatal(err)
	}
	for name, got := range byName(c.run(e)) {
		if !strings.Contains(got, "includes ghost.h, which the compiler does not find") {
			t.Errorf("%s has %q, want no key: the run parsed the file again rather than reading the preamble of the store", name, got)
		}
	}
	if got := asked(); got != 2*each {
		t.Errorf("after two runs the compiler had been asked %d times, want %d: it is asked on every run", got, 2*each)
	}
}

// A preamble that is empty, cut short or of another file holds fewer #include lines than the file
// has, which would take headers out of the key: the run makes the preamble again instead, and
// the key moves with the header as it does with no store at all.
func TestAPreambleRecordThatSaysNothingOfItselfIsMadeAgain(t *testing.T) {
	t.Parallel()
	for name, damaged := range map[string]func(key string) []byte{
		"an empty record": func(string) []byte { return nil },
		"a record cut short": func(key string) []byte {
			b := written(t, key, preambleRecord{Format: preambleFormat, Text: []byte("\n")})
			return b[:len(b)/2]
		},
		"a record written under another key": func(string) []byte {
			return written(t, "another key", preambleRecord{Format: preambleFormat, Text: []byte("\n")})
		},
		"a record of another format": func(key string) []byte {
			return written(t, key, preambleRecord{Format: "preamble/v1", Text: []byte("\n")})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// Each case has a header of its own: the cases run beside each other, and one that
			// wrote another's header would decide what the other sees.
			header := filepath.Join(t.TempDir(), "value.h")
			define := func(value string) {
				t.Helper()
				if err := os.WriteFile(header, []byte("#define VALUE "+value+"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			source := "package third\n\n/*\n#include \"" + header + "\"\nstatic int value(void) { return VALUE; }\n*/\nimport \"C\"\n\nfunc N() int { return int(C.value()) }\n"
			define("1")
			proxy := t.TempDir()
			module(t, proxy, "v1.0.0", map[string]string{"third.go": source})
			c := newUser(t, proxy, nil)
			c.set("CGO_ENABLED", "1")
			e := engine()
			e.NeedGraph = false
			key := store.Key(preambleFormat, "test", hashBytes([]byte(source)))
			if err := e.Store.Put(context.Background(), key, damaged(key)); err != nil {
				t.Fatal(err)
			}
			// The record is damaged before the first run, so a run that believes it never learns
			// of the header, and no edit to the header moves its keys.
			first := byName(c.run(e))
			if len(first["TestN"]) != 64 {
				t.Fatalf("TestN has no key: %s", first["TestN"])
			}
			if err := e.Store.Put(context.Background(), key, damaged(key)); err != nil {
				t.Fatal(err)
			}
			define("2")
			kept := byName(c.run(e))
			if kept["TestN"] == first["TestN"] {
				t.Errorf("the header outside the module changed and TestN keeps the key %s", first["TestN"])
			}
			nothing := *e
			nothing.Fresh = true
			if got := byName(c.run(&nothing)); !maps.Equal(kept, got) {
				t.Errorf("the kept run gives TestN %s and a run that reads no store gives %s", kept["TestN"], got["TestN"])
			}
		})
	}
}

func written(t *testing.T, key string, v any) []byte {
	t.Helper()
	b, err := encode(envelope{Key: key, Record: v})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Which header of its module a C file reads can turn on a file that is only looked for. That file
// is in no dependency list and both headers are under one checksum, so the key names the header.
// The second module has another file that reads both headers all along: what moves is which file
// reads which.
func TestAFileWhosePresenceSelectsAnotherHeaderOfTheModuleMovesTheKeyOfTheNextRun(t *testing.T) {
	t.Parallel()
	for name, more := range map[string]map[string]string{
		"one file":                             {},
		"another file that reads both of them": {"both.c": "#include \"one.h\"\n#undef VALUE\n#include \"two.h\"\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			flag := filepath.Join(t.TempDir(), "flag.h")
			files := map[string]string{
				"third.go": "package third\n\n/*\n#if __has_include(\"" + flag + "\")\n#include \"two.h\"\n#else\n#include \"one.h\"\n#endif\nstatic int value(void) { return VALUE; }\n*/\nimport \"C\"\n\nfunc N() int { return int(C.value()) }\n",
				"one.h":    "#define VALUE 1\n",
				"two.h":    "#define VALUE 2\n"}
			maps.Copy(files, more)
			proxy := t.TempDir()
			module(t, proxy, "v1.0.0", files)
			c := newUser(t, proxy, nil)
			c.set("CGO_ENABLED", "1")
			e := engine()
			e.NeedGraph = false
			first := byName(c.run(e))
			if len(first["TestN"]) != 64 {
				t.Fatalf("after the first run TestN has no key: %s", first["TestN"])
			}
			c.set("GOMODCACHE", t.TempDir())
			if moved := byName(c.run(e)); !maps.Equal(moved, first) {
				t.Errorf("a module cache at another path gave other keys")
			}
			if err := os.WriteFile(flag, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			if after := byName(c.run(e)); after["TestN"] == first["TestN"] {
				t.Errorf("the compiler reads two.h in place of one.h, and TestN keeps its key")
			}
			fresh := *e
			fresh.Fresh = true
			if after := byName(c.run(&fresh)); after["TestN"] == first["TestN"] {
				t.Errorf("a run that reads no store gives TestN the same key too")
			}
		})
	}
}

// CPATH is in no setting the go command reports. Where it moves the compiler to a header of the
// module that names a variable of the repository, the stored run has to refuse the key as a run
// that reads no store does. This test sets a variable of the process, so it runs alone.
func TestAnIncludePathThatSelectsAnotherHeaderOfTheModuleIsSeenByAStoredRun(t *testing.T) {
	proxy, modcache := t.TempDir(), t.TempDir()
	module(t, proxy, "v1.0.0", map[string]string{
		"third.go":      "package third\n\n/*\n#include <value.h>\nstatic int value(void) { return VALUE; }\n*/\nimport \"C\"\n\nfunc N() int { return int(C.value()) }\n",
		"safe/value.h":  "#define VALUE 1\n",
		"other/value.h": "#define VALUE 1\nextern long hidden __asm__(\"example.com/fixture/use.Hidden\");\n"})
	c := newUser(t, proxy, nil)
	c.set("CGO_ENABLED", "1")
	c.set("GOMODCACHE", modcache)
	root := filepath.Join(modcache, "example.com", "third@v1.0.0")
	e := engine()
	e.NeedGraph = false
	t.Setenv("CPATH", filepath.Join(root, "safe"))
	if first := byName(c.run(e)); len(first["TestN"]) != 64 {
		t.Fatalf("after the first run TestN has no key: %s", first["TestN"])
	}
	t.Setenv("CPATH", filepath.Join(root, "other"))
	if after := byName(c.run(e)); !strings.Contains(after["TestN"], "links to example.com/fixture/use.Hidden") {
		t.Errorf("with the other header TestN has %q, want no key because it links to our variable", after["TestN"])
	}
}

// Two lists of headers that a join would read as one, and two files that trade the headers they
// read, each give two keys.
func TestTwoListsOfHeadersAreNeverOneName(t *testing.T) {
	t.Parallel()
	pkg := &golist.Package{Root: "/mod", Module: "example.com/third@v1.0.0 h1:sum", ID: "example.com/third"}
	for name, c := range map[string]struct{ one, other []string }{
		"a name that holds the word between two names": {
			one:   []string{"/mod/a/x.h", "/mod/b/x.h"},
			other: []string{"/mod/a/x.h module b/x.h"},
		},
		"a header of the module and one outside it": {
			one:   []string{"/mod/value.h"},
			other: []string{"/outside/value.h"},
		},
		"the same headers in the other order": {
			one:   []string{"/mod/a.h", "/mod/b.h"},
			other: []string{"/mod/b.h", "/mod/a.h"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if first, other := compiledKey(pkg, pkg.Root, "/mod/third.go", c.one), compiledKey(pkg, pkg.Root, "/mod/third.go", c.other); first == other {
				t.Errorf("%v and %v have the one key %s", c.one, c.other, first)
			}
		})
	}
	if compiledKey(pkg, pkg.Root, "/mod/one.c", []string{"/mod/value.h"}) == compiledKey(pkg, pkg.Root, "/mod/two.c", []string{"/mod/value.h"}) {
		t.Error("two files that read one header have the same key, so a trade between them would not show")
	}
	// The bytes of a header outside the module are in the key already. Which file reads which of
	// them is not, unless each file names the ones it reads.
	if compiledKey(pkg, pkg.Root, "/mod/one.c", []string{"/outside/a.h"}) == compiledKey(pkg, pkg.Root, "/mod/one.c", []string{"/outside/b.h"}) {
		t.Error("a file that reads another header outside the module has the same key")
	}
}

// The compiler lists the directories of the include flags in its own command with the system's.
// Each spelling of such a flag names a directory that is not the system's, and a spelling whose
// directory cannot be read off the command is refused.
func TestEveryIncludeFlagOfTheCompilersCommandNamesADirectoryThatIsNotTheSystems(t *testing.T) {
	t.Parallel()
	for command, want := range map[string]string{
		"-I/a -I b/":                         "/a b",
		"-isystem /a -isystem/b":             "/a /b",
		"-idirafter /a -iquote/b":            "/a /b",
		"--include-directory=/a":             "/a",
		"--include-directory-after /a":       "/a",
		"-Wp,-I,/a -Wp,-isystem/b":           "/a /b",
		"-Xpreprocessor -I/a":                "/a",
		"-O2 -m64 --target=x86_64-linux-gnu": "",
	} {
		named, err := flagDirs(strings.Fields(command))
		if got := strings.Join(slices.Sorted(maps.Keys(named)), " "); err != nil || got != want {
			t.Errorf("%s names %q (%v), want %q", command, got, err, want)
		}
	}
	for _, command := range []string{"@flags", "-iprefix /a -iwithprefix b", "-isystem =/usr/include", "-I$SYSROOT/a", "-Wp,@flags"} {
		if _, err := flagDirs(strings.Fields(command)); err == nil {
			t.Errorf("%s is read as naming its directories, want a refusal", command)
		}
	}
}

// go/build puts .s, .S and .sx in one list, and adds the two preprocessed names to it only for a
// package that has a cgo file, "which means gcc will compile them" (build.go, after the file
// walk). Each of the three can include a header from outside its module, so each must be read.
func TestEachNameTheGoCommandGivesTheAssemblerIsReadForWhatItIncludes(t *testing.T) {
	for _, name := range []string{"low.s", "low.S", "low.sx"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			header := filepath.Join(t.TempDir(), "value.h")
			define := func(value string) {
				t.Helper()
				if err := os.WriteFile(header, []byte("#define VALUE "+value+"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			define("1")
			proxy := t.TempDir()
			module(t, proxy, "v1.0.0", map[string]string{
				"third.go": "package third\n\n/*\nstatic int read_value(void) { return 1; }\n*/\nimport \"C\"\n\nfunc N() int { return int(C.read_value()) }\n",
				name:       "#include \"" + header + "\"\n",
			})
			checkout := newUser(t, proxy, nil)
			checkout.set("CGO_ENABLED", "1")
			e := engine()
			e.NeedGraph = false
			first := checkout.run(e)
			for test, key := range byName(first) {
				if len(key) != 64 {
					t.Fatalf("%s has no key: %s", test, key)
				}
			}
			define("2")
			all := []string{"TestN", "TestNone"}
			if got := changedTests(first, checkout.run(e)); !slices.Equal(got, all) {
				t.Errorf("an edit to the header that %s includes changed the keys of %v, want %v", name, got, all)
			}
		})
	}
}

// Every kind of file that the go command hands to a compiler, from fileListForExt in
// $GOROOT/src/go/build/build.go. Each is either read for what it includes, or leaves the binary
// no key at all. A header is neither: nothing compiles it on its own, and it is read through the
// include that names it.
func TestEveryKindOfFileTheGoCommandCompilesIsReadOrLeavesNoKey(t *testing.T) {
	t.Parallel()
	header := map[string]bool{".h": true, ".hh": true, ".hpp": true, ".hxx": true}
	for _, ext := range []string{".c", ".cc", ".cpp", ".cxx", ".m", ".h", ".hh", ".hpp", ".hxx",
		".f", ".F", ".for", ".f90", ".s", ".S", ".sx", ".swig", ".swigcxx", ".syso"} {
		file := "name" + ext
		switch {
		case header[ext]:
			if isCompiled(file) || isUnread(file) {
				t.Errorf("%s is read on its own, but a header is read through the include that names it", ext)
			}
		case isCompiled(file) == isUnread(file):
			t.Errorf("%s: read for its includes = %v, leaves no key = %v; want one of the two", ext, isCompiled(file), isUnread(file))
		}
	}
}

func TestTheAuditedTypeListerCountsOnlyWhereItsListingIsNamed(t *testing.T) {
	t.Parallel()
	const reason = "m/own can list the binary's types, and so reach code that nothing mentions"
	for source, want := range map[string]string{"func f() { reflect2.TypeOf(1) }": "", `func f() { reflect2.TypeByName("x") }`: reason} {
		r := &run{e: engine(), own: map[string]bool{"m/own": true}, states: []*pkgState{
			{pkg: &golist.Package{Path: "github.com/modern-go/reflect2", Module: auditedTypeLister}},
			{pkg: &golist.Package{Path: "m/own", Own: true}, files: []summary.File{{Name: "own.go", Src: []byte(source)}}},
		}}
		if got := r.dependencyReason(context.Background()); got != want {
			t.Errorf("with %s the reason is %q, want %q", source, got, want)
		}
	}
}

var initOrder = map[string]string{
	"late/reg/reg.go": "package reg\n\nvar Order []string\n\nfunc Add(s string) { Order = append(Order, s) }\n",
	"late/a/a.go":     "package a\n\nimport (\n\t\"example.com/fixture/late/reg\"\n\t_ \"example.com/fixture/late/z\"\n)\n\nfunc init() { reg.Add(\"a\") }\n",
	"late/b/b.go":     "package b\n\nimport \"example.com/fixture/late/reg\"\n\nfunc init() { reg.Add(\"b\") }\n",
	"late/z/z.go":     "package z\n",
	"late/t/t_test.go": `package t

import (
	"testing"

	_ "example.com/fixture/late/a"
	_ "example.com/fixture/late/b"
	"example.com/fixture/late/reg"
)

func TestOrder(t *testing.T) {
	if reg.Order[0] != "a" {
		t.Fatal(reg.Order)
	}
}
`,
}

func TestAVariableThatGivesItsPackageAnInitTaskChangesTheKey(t *testing.T) {
	t.Parallel()
	const inlined = "package z\n\nfunc one() int { return 1 }\n\nvar N = one()\n"
	c := newCheckout(t, initOrder)
	c.pkg = "./late/t"
	z := func(body string) func() { return func() { c.write("late/z/z.go", body) } }
	moved := []string{"TestOrder"}
	c.steps(moved, []step{
		{"a leaf package that gains a slice, which is data", z("package z\n\nvar S = []string{\"a\"}\n"), nil},
		{"a leaf package that gains a map literal", z("package z\n\nvar M = map[string]int{\"x\": 1}\n"), moved},
		{"what that map holds", z("package z\n\nvar M = map[string]int{\"x\": 2}\n"), nil},
		{"a leaf package that loses it", z("package z\n"), moved},
		{"a leaf package that gains new", z("package z\n\nvar P = new(int)\n"), moved},
		{"a leaf package that loses it again", z("package z\n"), moved},
		{"a leaf package that gains make of a map", z("package z\n\nvar M = make(map[string]int)\n"), moved},
		{"an initializer that the compiler can inline into data", z(inlined), moved},
		{"a map literal beside that initializer", z(inlined + "\nvar M = map[string]int{\"x\": 1}\n"), moved},
	})
}

// Whether a package has an initialization task decides where its initialization runs, and the
// compiler decides it. A package that holds one variable with an initializer that runs nothing has
// a task (go tool nm lists its ..inittask) where its summary says so, and none where its summary
// says none. One whose initializer runs code has a task in its summary, whatever the compiler makes
// of it: a task too many moves keys, one too few leaves them where a run can change.
func TestAPackageHasAnInitTaskWhereTheCompilerGivesItOne(t *testing.T) {
	t.Parallel()
	inert := []string{`1 + 2`, `"a" + "b"`, `len("abc")`, `T(nil)`, `(*S)(nil)`, `any(1)`, `[]any{1, "a"}`,
		`[]byte("x")`, `[]rune("x")`, `[]rune("héllo, 世界")`, `R("x")`, `[][]rune{[]rune("a"), {'b'}}`,
		`struct{ R []rune }{[]rune("a")}`, `&[]rune{'a'}`, `string(rune(65))`, `[]string{"a"}`, `f`,
		`func() int { return f() }`, `S{A: 1, F: f}`, `&S{1, f}`, `[]*S{{A: 1}, {F: f}}`, `[...]int{3: 1}`,
		`map[any]int{1: 1, "a": 2}`, `map[string]*S{"a": {A: 1}}`, `[]map[int]int{{1: 1}}`, `new(S)`,
		`make(map[string]int)`, `make(chan int)`, `string([]rune("a"))`, `[]string{string([]rune("a"))}`}
	runs := []string{`f()`, `func() int { return 1 }()`, `g()`, `any([]byte("x"))`}
	files, imports := map[string]string{}, ""
	for i, form := range slices.Concat(inert, runs) {
		pkg := fmt.Sprintf("z%02d", i)
		files["inits/"+pkg+"/z.go"] = "package " + pkg + "\n\ntype T []int\n\ntype R []rune\n\ntype S struct {\n\tA int\n\tF func() int\n}\n\n" +
			"func f() int { return 1 }\n\nvar n = 1\n\nfunc g() int { n++; return n }\n\nvar x = " + form + "\n"
		imports += "\t_ \"example.com/fixture/inits/" + pkg + "\"\n"
	}
	files["inits/t/t_test.go"] = "package t\n\nimport (\n\t\"testing\"\n\n" + imports + ")\n\nfunc TestNothing(t *testing.T) {}\n"
	c := newCheckout(t, files)
	c.pkg = "./inits/t"
	task := map[string]bool{}
	for _, s := range c.run(engine()).Summaries {
		task[s.Path] = s.Task
	}
	list := exec.Command("go", "list", "-export", "-f", "{{.ImportPath}} {{.Export}}", "./inits/...")
	list.Dir, list.Env = c.dir, c.goEnv()
	out, err := list.Output()
	if err != nil {
		t.Fatalf("go list -export: %v", err)
	}
	// go tool nm prints each symbol of several files after the name of its file.
	compiled, archives := map[string]bool{}, map[string]string{}
	for line := range strings.Lines(string(out)) {
		if path, export, _ := strings.Cut(strings.TrimSpace(line), " "); export != "" {
			compiled[path], archives[export] = false, path
		}
	}
	nm, err := exec.Command("go", append([]string{"tool", "nm"}, slices.Sorted(maps.Keys(archives))...)...).Output()
	if err != nil {
		t.Fatalf("go tool nm: %v", err)
	}
	for line := range strings.Lines(string(nm)) {
		file, symbol, _ := strings.Cut(line, ":")
		if path, ok := archives[file]; ok && strings.HasSuffix(strings.TrimSpace(symbol), " "+path+"..inittask") {
			compiled[path] = true
		}
	}
	for i, form := range slices.Concat(inert, runs) {
		path := fmt.Sprintf("example.com/fixture/inits/z%02d", i)
		summarized, has := task[path]
		got, built := compiled[path]
		switch {
		case !has || !built:
			t.Errorf("var x = %s: the run read the package %t, the compiler built it %t", form, has, built)
		case i < len(inert) && summarized != got:
			t.Errorf("var x = %s: the summary says the package has a task %t, the compiler gives it one %t", form, summarized, got)
		case i >= len(inert) && !summarized:
			t.Errorf("var x = %s runs code, and the summary gives its package no task", form)
		}
	}
	// The check is empty where the compiler builds fewer packages, or gives no package a task, or
	// every one.
	tasks := slices.Collect(maps.Values(compiled))
	if n := len(compiled); n != len(inert)+len(runs) || !slices.Contains(tasks, true) || !slices.Contains(tasks, false) {
		t.Errorf("the compiler built %d packages, and gave a task to %v of them: too few to judge", n, compiled)
	}
}

func TestEachSettingOfTheGoCommandIsInEveryKey(t *testing.T) {
	t.Parallel()
	bin := &golist.Binary{Env: map[string]string{}}
	before := settingsOf(bin, nil)
	for _, name := range []string{"GOVERSION", "GOOS", "GOARCH", "GOEXPERIMENT", "GOAMD64", "GOARM64", "GOFLAGS", "CGO_ENABLED", "CC", "CXX", "CGO_CFLAGS", "CGO_LDFLAGS"} {
		bin.Env = map[string]string{name: "other"}
		if slices.Equal(before, settingsOf(bin, nil)) {
			t.Errorf("another %s left the settings as they were", name)
		}
	}
}

func TestADependencyThatCannotBeKeyedLeavesNoKeyInTheBinary(t *testing.T) {
	t.Parallel()
	c := newCheckout(t)
	bin := c.load(golist.Options{})
	i := slices.IndexFunc(bin.Packages, func(p *golist.Package) bool { return p.Path == "testing" })
	bin.Packages[i].Unknown = "Bazel builds it otherwise"
	res, err := engine().Run(context.Background(), bin)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range res.Tests {
		if k.Key != "" || k.Unknown != "Bazel builds it otherwise" {
			t.Errorf("%s has the key %q and the reason %q, want no key and the package's reason", k.Name, k.Key, k.Unknown)
		}
	}
}

func TestAPackageThatDoesNotTypeCheckLeavesNoKeyInTheBinary(t *testing.T) {
	t.Parallel()
	c := newCheckout(t)
	c.edit("lib/lib.go", "func Unreached() int { return 1 }", "func Unreached() int { return \"one\" }")
	c.write("lib/undefined_test.go", "package lib\n\nimport \"testing\"\n\nfunc TestUndefined(t *testing.T) { undefined(t) }\n")
	for name, key := range byName(c.run(engine())) {
		if !strings.Contains(key, "example.com/fixture/lib does not type-check") {
			t.Errorf("%s has the key %q, though lib does not type-check", name, key)
		}
	}
}

// The go command takes each function named as a test, benchmark or fuzz test, and TestMain, and
// refuses the binary where one has another signature (cmd/go/internal/load/test.go,
// checkTestFunc): then none of its tests runs. Such a function is no test of the summary, and
// nothing reaches it, so only the go command's word on the binary can say so.
func TestAFunctionNamedAsATestWithAnotherSignatureLeavesNoKey(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{"func TestBad(x int) {}", "func TestBad(a, b *testing.T) {}", "func TestBad[T any](t *testing.T) {}",
		"func BenchmarkBad(t *testing.T) {}", "func FuzzBad(t *testing.T) {}", "func TestMain(t *testing.B) {}"} {
		c := newCheckout(t)
		c.write("app/bad_test.go", "package app\n\nimport \"testing\"\n\nvar _ testing.TB\n\n"+bad+"\n")
		run := exec.Command("go", "test", "-count=1", "-run", "^TestSum$", c.pkg)
		run.Dir, run.Env = c.dir, c.goEnv()
		if out, err := run.CombinedOutput(); err == nil || !strings.Contains(string(out), "wrong signature for") {
			t.Errorf("%s: go test gives %v: %s, want the binary refused", bad, err, out)
		}
		keyed := byName(c.run(engine()))
		if len(keyed) == 0 {
			t.Errorf("%s: the run named no test", bad)
		}
		for name, key := range keyed {
			if !strings.Contains(key, "the go command refuses the test binary") || !strings.Contains(key, "wrong signature for") {
				t.Errorf("%s: %s has the key %q, though the go command refuses its binary", bad, name, key)
			}
		}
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

var bumps int

func bump() int { bumps++; return 1 }

var Snapshot = bump()

func Bumps() int { return bumps }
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

func TestSnapshot(t *testing.T) { _ = Snapshot }

func TestBumps(t *testing.T) { _ = Bumps() }
`,
	"shared/method.go": `package shared

import (
	"sync"
	"sync/atomic"
)

type meter struct{ n atomic.Int64 }

func (m *meter) read() int64 { return m.n.Load() }

func (m *meter) write(n int64) { m.n.Store(n) }

func (m *meter) reset() { m.write(0) }

var (
	mu    sync.Mutex
	flag  atomic.Bool
	idle  meter
	gauge meter
)
`,
	"shared/method_test.go": `package shared

import "testing"

func TestLockA(t *testing.T) { mu.Lock(); defer mu.Unlock() }

func TestLockB(t *testing.T) { mu.Lock(); defer mu.Unlock() }

func TestIdleA(t *testing.T) { _ = idle.read() }

func TestIdleB(t *testing.T) { _ = idle.read() }

func TestFlag(t *testing.T) { _ = flag.Load() }

func TestFlip(t *testing.T) { flag.CompareAndSwap(false, true) }

func TestGet(t *testing.T) { _ = gauge.read() }

func TestSet(t *testing.T) { gauge.reset() }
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

func sortedNames(groups map[string][]string) map[string][]string {
	out := map[string][]string{}
	for names, vars := range groups {
		tests := strings.Fields(names)
		slices.Sort(tests)
		out[strings.Join(tests, " ")] = vars
	}
	return out
}

func TestTestsThatShareAWrittenVariableAreReportedAndKeepTheirKeys(t *testing.T) {
	t.Parallel()
	c := newCheckout(t, sharedState)
	c.pkg = "./shared"
	e := engine()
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
		"TestFlip TestFlag": {"example.com/fixture/shared.flag"},
		"TestSet TestGet":   {"example.com/fixture/shared.gauge"},
	}
	want = sortedNames(want)
	if !maps.EqualFunc(groups, want, slices.Equal) {
		t.Fatalf("groups %v, want %v: TestLimit reads a variable no test writes, fmt's pool and os.Args are the standard library's, dep.Remember hands its map to the code that writes it, only an initializer writes bumps, and locking mu or loading idle writes nothing", groups, want)
	}
	c.edit("shared/shared.go", "count++", "count += 2")
	inc := c.run(e)
	if got, want := changedTests(first, inc), []string{"TestInc"}; !slices.Equal(got, want) {
		t.Fatalf("an edit to Inc changed the keys of %v, want %v: before=%v after=%v", got, want, byName(first), byName(inc))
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

func TestOurOwnCgoLeavesNoKeyAndAPureBuildIsKeyedByItsPureFiles(t *testing.T) {
	t.Parallel()
	c := newCheckout(t, cgoFixture)
	c.pkg = "./user"
	all := []string{"TestPlain", "TestUses"}
	c.set("CGO_ENABLED", "1")
	c.noKey("example.com/fixture/cg compiles cg.go, and testkeys follows Go code alone")
	if err := os.Remove(filepath.Join(c.dir, "cg", "helper.c")); err != nil {
		t.Fatal(err)
	}
	c.set("CGO_ENABLED", "0")
	c.steps(all, []step{
		{"the file that a build without cgo compiles", func() { c.edit("cg/cg_pure.go", "return 3", "return 5") }, []string{"TestUses"}},
		{"the file that only a build with cgo compiles", func() { c.edit("cg/cg.go", "return 3;", "return 4;") }, nil},
	})
}

func TestAGoFlagThatTheAnalysisDoesNotKnowLeavesNoKey(t *testing.T) {
	t.Parallel()
	c := newCheckout(t)
	c.set("GOFLAGS", "-gcflags=all=-N")
	c.noKey("GOFLAGS holds -gcflags=all=-N")
}

var runFixture = map[string]string{
	"run/run.go": "package run\n\nfunc One() string { return \"one\" }\n\nfunc Two() int { return 2 }\n",
	"run/run_test.go": `package run

import (
	"fmt"
	"testing"
)

func TestTwo(t *testing.T) { _ = Two() }

func FuzzValue(f *testing.F) {
	f.Add(1)
	f.Fuzz(func(t *testing.T, n int) {
		if n != 1 {
			t.Fatal(n)
		}
	})
}

func ExampleOne() {
	fmt.Println(One())
	// Output: one
}

func Example_unchecked() { fmt.Println(One()) }
`,
}

func TestAFuzzTargetAndAnExampleHaveKeys(t *testing.T) {
	t.Parallel()
	c := newCheckout(t, runFixture)
	c.pkg = "./run"
	c.steps([]string{"ExampleOne", "FuzzValue", "TestTwo"}, []step{
		{"a fuzz target's seed", func() { c.edit("run/run_test.go", "f.Add(1)", "f.Add(2)") }, []string{"FuzzValue"}},
		{"the output an example states", func() { c.edit("run/run_test.go", "// Output: one", "// Output: two") }, []string{"ExampleOne"}},
		{"the order of an example's output", func() { c.edit("run/run_test.go", "// Output: two", "// Unordered output: two") }, []string{"ExampleOne"}},
		{"what the example prints", func() { c.edit("run/run.go", `return "one"`, `return "uno"`) }, []string{"ExampleOne"}},
	})
}

// Each case of this test gives auditedC, which the analysis reads, a list of its own, so the
// cases run one after another and the test runs alone.
func TestBazelsCCodeIsKeyedOnlyFromAnAuditedModuleThatNoFileOfTheRepositoryCanStandIn(t *testing.T) {
	const cgo = "package third\n\nimport \"C\"\n\nfunc N() int { return 1 }\n"
	audited := func(module string) string { return module }
	code := func(c string) map[string]string { return map[string]string{"third.go": cgo, "third.c": c} }
	kept := store.NewMemory()
	for name, c := range map[string]struct {
		files, repo map[string]string
		list        func(string) string
		want        string
	}{
		"it passes": {files: map[string]string{"third.go": cgo,
			"third.c": "#include <stdio.h>\n#include \"one.h\"\n#include \"sub/two.h\"\n#ifdef FRONTEND\n#include \"postgres_fe.h\"\n#endif\n",
			"one.h":   "#define ONE 1\n", "sub/two.h": "#include \"one.h\"\n"}},
		"the repository holds the name of a header that Go assembly includes": {files: map[string]string{
			"third.go": "package third\n\nfunc N() int64\n",
			"third.s":  "#include \"one.h\"\n\nTEXT \u00b7N(SB),$0-8\n\tMOVQ $ONE, ret+0(FP)\n\tRET\n",
			"one.h":    "#define ONE 1\n"},
			repo: map[string]string{"lib/one.h": ""},
			want: "its include of one.h could name the repository's lib/one.h"},
		"it is not audited": {files: code(""), list: func(string) string { return "" },
			want: "is not a version testkeys has audited"},
		"the audit is of other bytes": {files: code(""), list: func(module string) string { return module + "x" },
			want: "is not a version testkeys has audited"},
		"an absolute include under a macro of Bazel's target": {files: code("#ifdef __AVX2__\n#include \"/nowhere/value.h\"\n#endif\n"),
			want: "third.c includes /nowhere/value.h, an absolute path"},
		"a file of another name that one includes": {files: map[string]string{"third.go": cgo,
			"third.c": "#include \"table.def\"\n", "table.def": "#include \"/nowhere/value.h\"\n"},
			want: "table.def includes /nowhere/value.h, an absolute path"},
		"a computed include": {files: code("#ifdef X\n#include H\n#endif\n"),
			want: "third.c includes a name that a macro makes"},
		"an include that climbs out": {files: code("#if 0\n#include \"../../value.h\"\n#endif\n"),
			want: "third.c includes ../../value.h, a climbing path"},
		"an include that climbs within its module": {files: map[string]string{"third.go": cgo,
			"third.c": "#include \"sub/two.h\"\n", "sub/two.h": "#include \"../one.h\"\n", "one.h": ""},
			want: "sub/two.h includes ../one.h, a climbing path"},
		"the assembler reads a file": {files: code("#ifdef X\n__asm__(\".inc\" \"bin \\\"/nowhere/value\\\"\");\n#endif\n"),
			want: "third.c reads a file through .incbin or .include"},
		"a header that one branch includes names our variable": {files: map[string]string{"third.go": cgo,
			"third.c":      "#ifdef X\n#include \"sub/hidden.h\"\n#endif\n",
			"sub/hidden.h": "extern long hidden __asm__(\"example.com/fixture/\" \"use.Hidden\");\n"},
			want: "links to example.com/fixture/use.Hidden"},
		"a file the compiler never reads holds a trigraph": {files: map[string]string{"third.go": cgo, "other/a.h": "??=include \"a\"\n"},
			want: "other/a.h holds a trigraph"},
		"a preamble of a file the build leaves out climbs out": {files: map[string]string{"third.go": cgo,
			"other.go": "//go:build never\n\npackage third\n\n// #include \"../value.h\"\nimport \"C\"\n"},
			want: "other.go includes ../value.h"},
		"the repository holds the name of a header it lacks": {files: code("#ifdef X\n#include \"gone/value.h\"\n#endif\n"),
			repo: map[string]string{"lib/gone/value.h": ""},
			want: "its include of gone/value.h could name the repository's lib/gone/value.h"},
		"the repository holds the name of its own header": {files: map[string]string{"third.go": cgo,
			"third.c": "#include \"one.h\"\n", "one.h": "#define ONE 1\n"},
			repo: map[string]string{"one.h": ""},
			want: "its include of one.h could name the repository's one.h"},
	} {
		t.Run(name, func(t *testing.T) {
			proxy := t.TempDir()
			module(t, proxy, "v1.0.0", c.files)
			checkout := newUser(t, proxy, nil)
			checkout.set("CGO_ENABLED", "1")
			for name, body := range c.repo {
				if err := os.MkdirAll(filepath.Dir(filepath.Join(checkout.dir, name)), 0o755); err != nil {
					t.Fatal(err)
				}
				checkout.write(name, body)
			}
			checkout.track()
			bin := checkout.load(golist.Options{})
			i := slices.IndexFunc(bin.Packages, func(p *golist.Package) bool { return p.Path == "example.com/third" })
			saved := auditedC
			t.Cleanup(func() { auditedC = saved })
			list := c.list
			if list == nil {
				list = audited
			}
			auditedC = append(slices.Clone(saved), list(bin.Packages[i].Module))
			e := &Engine{Store: kept, Analyser: "test", Settings: []string{name}}
			developer := runOn(t, e, bin)
			e.BazelRoot = checkout.dir
			ci := runOn(t, e, bin)
			if ci.Stats.KeysFromStore {
				t.Error("the first Bazel run reused keys computed for the go command")
			}
			if c.want == "" {
				before := byName(developer)
				for name, key := range byName(ci) {
					if key == before[name] {
						t.Errorf("%s has the same key for different developer and Bazel C inputs", name)
					}
				}
			}
			for name, key := range byName(ci) {
				if c.want == "" && len(key) != 64 {
					t.Errorf("%s has no key: %s", name, key)
				}
				if c.want != "" && !strings.Contains(key, c.want) {
					t.Errorf("%s has %q, want no key because %s", name, key, c.want)
				}
			}
		})
	}
}

func TestCScanFindsEveryIncludeThatAPreprocessorCould(t *testing.T) {
	t.Parallel()
	for src, want := range map[string]string{
		"#include <a.h>\n": "a.h",
		"  /* a\n */ # /* b */ inc\\ \nlude \\\n\"a.h\"\n":                                 "a.h",
		"%:include \"a.h\"\n#include_next <b.h>\n#import \"c.h\"\n#embed \"d\" limit(1)\n": "a.h b.h c.h d",
		"int x; /* a\n*/ # __include_macros \"a.h\"\r#include <b//c.h>\r\n":                "a.h b//c.h",
		"#if 0\n#include \"a.h\"\n#endif\n":                                                "a.h",
		"const char *s = \"/*\";\nchar c = '\"';\n#include \"a.h\" /* b */\n":              "a.h",
		"int n = 1'000; /* it's\n#include \"no.h\"\n*/\n":                                  "",
		"// a comment that goes on \\\n#include \"no.h\"\n#define S(x) #x\n":               "",
		"#define H \"a.h\"\n#include H\n":                                                  "includes a name that a macro makes",
		"??=include \"a.h\"\n":                                                             "holds a trigraph",
		"auto s = u8R\"(\n\")\";\n#include \"a.h\"\n":                                      "holds a raw string literal",
	} {
		_, names, err := cScan([]byte(src))
		got := strings.Join(names, " ")
		if err != nil {
			got = err.Error()
		}
		if got != want {
			t.Errorf("cScan(%q) finds %q, want %q", src, got, want)
		}
	}
	code, _, err := cScan([]byte("f(\"example.com/\" /* a */\n \"use\" \".Hidden\", \"b\");\n"))
	if err != nil || !strings.Contains(string(code), `"example.com/use.Hidden", "b"`) {
		t.Errorf("cScan leaves %q (%v), want its adjacent literals joined", code, err)
	}
}

// Each case of this test gives auditedC a list of its own, as the Bazel C test above does, so it
// runs alone too.
func TestNativeAssemblyNeedsAnAuditedModuleAndEveryConditionalIncludeMustPass(t *testing.T) {
	kept := store.NewMemory()
	for name, c := range map[string]struct {
		files  map[string]string
		listed bool
		want   string
	}{
		"an unlisted module": {files: map[string]string{
			"third.go": "package third\n\nfunc N() int64\n",
			"third.s":  "TEXT \u00b7N(SB),$0-8\n\tMOVQ $1, ret+0(FP)\n\tRET\n",
		}, want: "is not a version testkeys has audited"},
		"an audited module": {files: map[string]string{
			"third.go":  "package third\n\nfunc N() int64\n",
			"third.s":   "#include \"textflag.h\"\n#include \"h/value.h\"\nTEXT \u00b7N(SB),NOSPLIT,$0-8\n\tMOVQ $VALUE, ret+0(FP)\n\tRET\n",
			"h/value.h": "#define VALUE 1\n",
		}, listed: true},
		"an own variable hidden from GCC": {files: map[string]string{
			"third.go": "package third\n\nfunc N() int64\n",
			"third.s": "#include \"textflag.h\"\n#ifdef __ASSEMBLER__\n#define TARGET $1\n#else\n#include \"h/target.h\"\n#endif\n" +
				"TEXT \u00b7N(SB),NOSPLIT,$0-8\n\tMOVQ TARGET(SB), AX\n\tMOVQ AX, ret+0(FP)\n\tRET\n",
			"h/target.h": "#define TARGET example\u00b7com\u2215fixture\u2215use\u00b7Hidden\n",
		}, listed: true, want: "links to example.com/fixture/use.Hidden"},
		"an external header hidden from GCC": {files: map[string]string{
			"third.go": "package third\n\nfunc N() int64\n",
			"third.s": "#include \"textflag.h\"\n#ifdef __ASSEMBLER__\n#define VALUE 1\n#else\n#include \"/nowhere/value.h\"\n#endif\n" +
				"TEXT \u00b7N(SB),NOSPLIT,$0-8\n\tMOVQ $VALUE, ret+0(FP)\n\tRET\n",
		}, listed: true, want: "includes /nowhere/value.h, an absolute path"},
	} {
		t.Run(name, func(t *testing.T) {
			proxy := t.TempDir()
			module(t, proxy, "v1.0.0", c.files)
			checkout := newUser(t, proxy, nil)
			checkout.track()
			bin := checkout.load(golist.Options{})
			if c.listed {
				saved := auditedC
				t.Cleanup(func() { auditedC = saved })
				for _, pkg := range bin.Packages {
					if pkg.Path == "example.com/third" {
						auditedC = append(auditedC, pkg.Module)
					}
				}
			}
			e := &Engine{Store: kept, Analyser: "test", Settings: []string{name}}
			for i := range 2 {
				for name, key := range byName(runOn(t, e, bin)) {
					if c.want == "" && len(key) != 64 || c.want != "" && !strings.Contains(key, c.want) {
						t.Errorf("run %d: %s has %q, want %q (empty means keyed)", i, name, key, c.want)
					}
				}
			}
		})
	}
}

// No file of any package changes here, only the reason to refuse the binary, so a kept run learns of
// it from the binary's own key. This test gives auditedC a list of its own and runs alone.
func TestAFileTheRepositoryGainsTakesTheKeyFromAKeptRun(t *testing.T) {
	proxy := t.TempDir()
	module(t, proxy, "v1.0.0", map[string]string{
		"third.go": "package third\n\nfunc N() int64\n",
		"third.s":  "#include \"one.h\"\n\nTEXT \u00b7N(SB),$0-8\n\tMOVQ $ONE, ret+0(FP)\n\tRET\n",
		"one.h":    "#define ONE 1\n",
	})
	c := newUser(t, proxy, nil)
	c.track()
	bin := c.load(golist.Options{})
	i := slices.IndexFunc(bin.Packages, func(p *golist.Package) bool { return p.Path == "example.com/third" })
	saved := auditedC
	t.Cleanup(func() { auditedC = saved })
	auditedC = append(slices.Clone(saved), bin.Packages[i].Module)
	e := &Engine{Store: store.NewMemory(), Analyser: "test"}
	for name, key := range byName(runOn(t, e, bin)) {
		if len(key) != 64 {
			t.Fatalf("%s has no key: %s", name, key)
		}
	}
	c.write("lib/one.h", "")
	c.track()
	for name, key := range byName(runOn(t, e, bin)) {
		if !strings.Contains(key, "its include of one.h could name the repository's lib/one.h") {
			t.Errorf("the repository now holds lib/one.h and the kept run gives %s %q, want no key", name, key)
		}
	}
}

func TestCAuditReadsEverySourceAndRejectsForbiddenIncludes(t *testing.T) {
	t.Parallel()
	for name, files := range map[string]map[string]string{
		"computed include in unused C++":           {"other.cpp": "#if 0\n#include HEADER\n#endif\n"},
		"computed include in unused assembly":      {"other.asm": "#if 0\n#include HEADER\n#endif\n"},
		"computed include in unused header":        {"other.hpp": "#if 0\n#include HEADER\n#endif\n"},
		"unquoted assembler include":               {"other.c": "__asm__(\".include HEADER\");\n"},
		"nested extensionless include":             {"other.c": "#include \"table\"\n", "table": "#include HEADER\n"},
		"escaped absolute Go assembly include":     {"other.s": "#include \"\\x2fnowhere/value.h\"\n"},
		"escaped climbing Go assembly include":     {"other.s": "#include \"\\x2e\\x2e/value.h\"\n"},
		"macro emits an assembly directive":        {"other.s": "#define HASH #\nHASH include \"value.h\"\n"},
		"nested macro emits an assembly directive": {"other.s": "#include \"table\"\n", "table": "#define HASH #\nHASH include \"value.h\"\n"},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			for file, body := range files {
				if err := os.WriteFile(filepath.Join(root, file), []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			a, err := auditC(root, nil, "")
			if err != nil || a.Why == "" {
				t.Fatalf("audit = %+v, %v; want a failed audit", a, err)
			}
		})
	}
}

func TestOnlySelectedRuntimeLinksAreRefusedButEveryAuditedOwnSymbolIsRefused(t *testing.T) {
	t.Parallel()
	r := &run{e: engine(), own: map[string]bool{"example.com/own": true}, audited: []link{{"dep", "runtime.CallLeFuncWithErr"}}}
	if why := r.dependencyReason(context.Background()); why != "" {
		t.Fatalf("an inactive-platform runtime symbol left no key: %s", why)
	}
	r.audited = append(r.audited, link{"dep", "example.com/own.Hidden"})
	if why := r.dependencyReason(context.Background()); !strings.Contains(why, "links to example.com/own.Hidden") {
		t.Fatalf("an audited own-module reference was not refused: %s", why)
	}
}

func TestSelectedAssemblySymbolsAreReadEvenWithoutTheModuleAudit(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "third.s")
	if err := os.WriteFile(file, []byte("MOVQ example·com∕own·Hidden(SB), AX\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var found links
	if err := found.read(&golist.Package{Path: "dep"}, []string{file}); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(found.Links, link{"dep", "example.com/own.Hidden"}) {
		t.Fatalf("selected assembly references = %v, want the own-module symbol", found.Links)
	}
}

// The checkout whose files git lists is the one that holds a package under test. A replace
// directive can take one of our own packages from a directory outside that checkout, as
// packages/envoy/scripts/forced-order.sh does with its copy of nats-server, and such a directory
// need not be in a repository at all.
func TestTheRepositoryIsListedFromThePackageUnderTestAndGitSaysWhyItCannotBe(t *testing.T) {
	t.Parallel()
	repo, outside := t.TempDir(), t.TempDir()
	under := filepath.Join(repo, "pkg")
	if err := os.MkdirAll(under, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(under, "pkg.go"), []byte("package pkg\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	(&checkout{t: t, dir: repo}).track()
	r := &run{e: engine(),
		bin:    &golist.Binary{Tests: []*golist.Package{{Path: "example.com/fixture/pkg", Dir: under, Own: true}}},
		states: []*pkgState{{pkg: &golist.Package{Path: "example.com/replaced", Dir: outside, Own: true}}}}
	if _, _, err := r.shadow(context.Background(), []string{"textflag.h"}); err != nil {
		t.Fatalf("shadow: %v, want the files of the checkout that holds the package under test", err)
	}
	none := &run{e: engine(), bin: &golist.Binary{Tests: []*golist.Package{{Path: "example.com/replaced", Dir: outside, Own: true}}}}
	_, _, err := none.shadow(context.Background(), []string{"textflag.h"})
	if err == nil || !strings.Contains(err.Error(), "not a git repository") {
		t.Fatalf("shadow outside a repository = %v, want git's own words in the reason", err)
	}
}

// Each case of this test gives auditedC a list of its own, as the two tests above it do, so it
// runs alone as well. The module has the shape of circl, whose assembly climbs out of its own
// package: the package the binary compiles is below the module root, and the header it includes
// is in another directory of the module.
func TestTheAuditReadsWhatTheBinaryCompilesAndWhereTheAssemblerLooks(t *testing.T) {
	const importer = "package third\n\nimport _ \"example.com/third/dh/x25519\"\n\nfunc N() int { return 1 }\n"
	const curve = "package x25519\n\nfunc C() int64\n"
	asm := func(include string) string {
		return "#include \"textflag.h\"\n#include \"" + include + "\"\nTEXT \u00b7C(SB),NOSPLIT,$0-8\n\tMOVQ $VALUE, ret+0(FP)\n\tRET\n"
	}
	files := func(include string, more map[string]string) map[string]string {
		all := map[string]string{"third.go": importer, "dh/x25519/curve.go": curve,
			"dh/x25519/curve_amd64.s": asm(include), "math/fp/fp_amd64.h": "#define VALUE 1\n"}
		maps.Copy(all, more)
		return all
	}
	kept := store.NewMemory()
	for name, c := range map[string]struct {
		files map[string]string
		want  string
	}{
		"a file that the binary does not compile makes an include out of a macro": {
			files: files("../../math/fp/fp_amd64.h", map[string]string{"cgo/sha1.c": "#ifdef CUSTOM\n#include CUSTOM\n#endif\n"})},
		"the assembler finds an include that climbs to another directory of its module": {
			files: files("../../math/fp/fp_amd64.h", nil)},
		"an include that climbs out of its module": {files: files("../../../value.h", nil),
			want: "dh/x25519/curve_amd64.s includes ../../../value.h, a climbing path"},
		// The module is in the module cache at example.com/third@v1.0.0, and the go command keeps
		// its go.mod in the cache's download directory, a file that exists outside the module.
		"an include that climbs out of its module to a file that exists": {files: files("../../../../cache/download/example.com/third/@v/v1.0.0.mod", nil),
			want: "dh/x25519/curve_amd64.s includes ../../../../cache/download/example.com/third/@v/v1.0.0.mod, a climbing path"},
		"an include that climbs to a directory of its module": {files: files("../../math", nil),
			want: "dh/x25519/curve_amd64.s includes ../../math, a climbing path"},
		"a second package of the module is audited on its own": {files: files("../../math/fp/fp_amd64.h", map[string]string{
			"third.go": "package third\n\nimport _ \"example.com/third/dh/x25519\"\n\nfunc N() int64\n",
			"third.s":  "#include \"/nowhere/value.h\"\nTEXT \u00b7N(SB),NOSPLIT,$0-8\n\tMOVQ $1, ret+0(FP)\n\tRET\n",
		}), want: "third.s includes /nowhere/value.h, an absolute path"},
	} {
		t.Run(name, func(t *testing.T) {
			proxy := t.TempDir()
			module(t, proxy, "v1.0.0", c.files)
			checkout := newUser(t, proxy, nil)
			checkout.track()
			bin := checkout.load(golist.Options{})
			saved := auditedC
			t.Cleanup(func() { auditedC = saved })
			for _, pkg := range bin.Packages {
				if pkg.Path == "example.com/third" {
					auditedC = append(slices.Clone(saved), pkg.Module)
				}
			}
			e := &Engine{Store: kept, Analyser: "test", Settings: []string{name}}
			for i := range 2 {
				for name, key := range byName(runOn(t, e, bin)) {
					if c.want == "" && len(key) != 64 || c.want != "" && !strings.Contains(key, c.want) {
						t.Errorf("run %d: %s has %q, want %q (empty means keyed)", i, name, key, c.want)
					}
				}
			}
		})
	}
}

func TestACommentThatQuotesALinknameDirectiveLinksNothing(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "hacks.go")
	const src = "package hacks\n\nimport _ \"unsafe\"\n\n" +
		"// //go:linkname directives type-checked by checklinkname.\n\n" +
		"//go:linkname now runtime.nanotime\nfunc now() int64\n"
	if err := os.WriteFile(file, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	var found links
	if err := found.read(&golist.Package{Path: "dep"}, []string{file}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(found.Links, []link{{"dep", "runtime.nanotime"}}) {
		t.Fatalf("links = %v, want only the symbol of the directive itself", found.Links)
	}
}

func TestTheRuntimesBoundedRandomIsAsHarmlessAsItsUnboundedForm(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	reason := func(symbol string) string {
		t.Helper()
		file := filepath.Join(dir, strings.ReplaceAll(symbol, ".", "_")+".go")
		body := "package dep\n\nimport _ \"unsafe\"\n\n//go:linkname rnd " + symbol + "\nfunc rnd(n uint32) uint32\n"
		if err := os.WriteFile(file, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		r := &run{e: engine(), own: map[string]bool{"example.com/own": true},
			states: []*pkgState{{pkg: &golist.Package{Path: "dep", Module: "example.com/dep@v1.0.0", Root: dir, GoFiles: []string{file}}}}}
		return r.dependencyReason(context.Background())
	}
	for _, symbol := range []string{"runtime.fastrand", "runtime.fastrandn"} {
		if why := reason(symbol); why != "" {
			t.Errorf("a link to %s left no key: %s", symbol, why)
		}
	}
	if why := reason("runtime.findfunc"); !strings.Contains(why, "links to runtime.findfunc") {
		t.Errorf("a link to runtime.findfunc gives %q, want no key", why)
	}
}
