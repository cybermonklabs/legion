package keys

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/testkeys/internal/golist"
	"github.com/sjawhar/legion/tools/testkeys/internal/store"
)

var shared = store.NewMemory()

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
}

func newCheckout(t *testing.T) *checkout {
	dir := t.TempDir()
	for name, body := range fixture {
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
	return &checkout{t: t, dir: dir}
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
	bin, err := golist.Load(ctx, c.dir, "./app", nil)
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
	e := &Engine{Store: shared, Analyser: "test", NeedGraph: true}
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
	if got, want := changedTests(quiet, greet), []string{"TestHello", "TestHello/english"}; !slices.Equal(got, want) {
		t.Fatalf("an edit to the method Hello calls through an interface changed %v, want %v", got, want)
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
	e := &Engine{Store: shared, Analyser: "test", NeedGraph: true}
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
