package main

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// grain is one way in which an edit changes a test's result though the source of no function that the test
// ran has changed. Each has a package of its own, whose test is TestCase.
type grain struct {
	name string
	// files are the package's files by name, without the package clause and the imports.
	files map[string]string
	// file, from and to are the edit. An empty from adds the file.
	file, from, to string
	// runs says whether the test has to run after the edit.
	runs bool
}

var grains = []grain{
	{
		name:  "pointer",
		files: map[string]string{"a.go": "var base = 5\n\nvar place = &base\n\nfunc Read() int { return *place }\n", "a_test.go": "func TestCase(t *testing.T) { t.Log(Read()) }\n"},
		file:  "a.go", from: "base = 5", to: "base = 6", runs: true,
	},
	{
		name:  "table",
		files: map[string]string{"a.go": "type row struct{ n *int }\n\nvar one = 1\n\nvar rows = []row{{&one}}\n\nfunc Read() int { return *rows[0].n }\n", "a_test.go": "func TestCase(t *testing.T) { t.Log(Read()) }\n"},
		file:  "a.go", from: "one = 1", to: "one = 2", runs: true,
	},
	{
		name:  "promoted",
		files: map[string]string{"a.go": "type Inner struct{ N int }\n\ntype Outer struct{ Inner }\n", "a_test.go": "func TestCase(t *testing.T) { t.Log(fmt.Sprint(Outer{})) }\n"},
		file:  "b.go", to: "func (Inner) String() string { return \"inner\" }\n", runs: true,
	},
	{
		name:  "nested",
		files: map[string]string{"a.go": "type Leaf struct{ N int }\n\ntype Tree struct{ Leaves map[string][]*Leaf }\n", "a_test.go": "func TestCase(t *testing.T) {\n\tb, _ := json.Marshal(Tree{map[string][]*Leaf{\"x\": {{1}}}})\n\tt.Log(string(b))\n}\n"},
		file:  "a.go", from: "N int", to: "N int `json:\"m\"`", runs: true,
	},
	{
		name:  "builtin",
		files: map[string]string{"a.go": "func Count(x []int) int { return len(x) }\n", "a_test.go": "func TestCase(t *testing.T) { t.Log(Count(nil)) }\n"},
		file:  "b.go", to: "func len(x []int) int { return 7 }\n", runs: true,
	},
	{
		name:  "iota",
		files: map[string]string{"a.go": "const (\n\tFirst = iota\n\tSecond\n)\n\nfunc Read() int { return Second }\n", "a_test.go": "func TestCase(t *testing.T) { t.Log(Read()) }\n"},
		file:  "a.go", from: "\tSecond\n", to: "\tBetween\n\tSecond\n", runs: true,
	},
	{
		name:  "asserted",
		files: map[string]string{"a.go": "type Shape interface{ Area() int }\n\ntype Dot struct{}\n\nfunc Is(x any) bool { _, ok := x.(Shape); return ok }\n", "a_test.go": "func TestCase(t *testing.T) { t.Log(Is(Dot{})) }\n"},
		file:  "b.go", to: "func (Dot) Area() int { return 0 }\n", runs: true,
	},
	{
		name:  "wanted",
		files: map[string]string{"a.go": "type Shape interface{ Area() int }\n\ntype Dot struct{}\n\nfunc (Dot) Area() int { return 0 }\n\nfunc Is(x any) bool { _, ok := x.(Shape); return ok }\n", "a_test.go": "func TestCase(t *testing.T) { t.Log(Is(Dot{})) }\n"},
		file:  "a.go", from: "Area() int }", to: "Area() int; Edge() int }", runs: true,
	},
	{
		name:  "alias",
		files: map[string]string{"a.go": "type Number = int32\n\nfunc Size() uintptr { return unsafe.Sizeof(Number(0)) }\n", "a_test.go": "func TestCase(t *testing.T) { t.Log(Size()) }\n"},
		file:  "a.go", from: "int32", to: "int64", runs: true,
	},
	{
		name:  "length",
		files: map[string]string{"a.go": "const n = 3\n\ntype Row [n]int\n\nfunc Size() int { return len(Row{}) }\n", "a_test.go": "func TestCase(t *testing.T) { t.Log(Size()) }\n"},
		file:  "a.go", from: "n = 3", to: "n = 4", runs: true,
	},
	{
		name:  "chosen",
		files: map[string]string{"a.go": "func one() int { return 1 }\n\nfunc two() int { return 2 }\n\nvar pick = one\n\nfunc Read() int { _ = two; return pick() }\n", "a_test.go": "func TestCase(t *testing.T) { t.Log(Read()) }\n"},
		file:  "a.go", from: "pick = one", to: "pick = two", runs: true,
	},
	{
		name:  "embedded",
		files: map[string]string{"a.go": "//go:embed said.txt\nvar said string\n\nfunc Read() string { return said }\n", "said.txt": "one", "a_test.go": "func TestCase(t *testing.T) { t.Log(Read()) }\n"},
		file:  "said.txt", from: "one", to: "two", runs: true,
	},
	{
		name:  "registered",
		files: map[string]string{"a.go": "var held []string\n\nfunc Read() int { return len(held) }\n", "a_test.go": "func TestCase(t *testing.T) { t.Log(Read()) }\n"},
		file:  "b.go", to: "func init() { held = append(held, \"b\") }\n", runs: true,
	},
	{
		// A test that is given its own line runs again when that line moves. testkeys keeps it: its keys leave out where a
		// declaration stands in its file.
		name:  "position",
		files: map[string]string{"a.go": "func Line() int { _, _, line, _ := runtime.Caller(0); return line }\n", "a_test.go": "func TestCase(t *testing.T) { t.Log(Line()) }\n"},
		file:  "a.go", from: "func Line()", to: "// A comment.\n// Another.\nfunc Line()", runs: true,
	},
	{
		// A function that a test mentions and does not run: its body is not in what the test ran.
		name:  "mentioned",
		files: map[string]string{"a.go": "func Held() int { return 1 }\n", "a_test.go": "func TestCase(t *testing.T) { t.Log(fmt.Sprintf(\"%T\", Held)) }\n"},
		file:  "a.go", from: "return 1", to: "return 2", runs: false,
	},
	{
		// Its type is, and so is each type in that.
		name:  "signature",
		files: map[string]string{"a.go": "type Number = int32\n\nfunc Held(Number) {}\n", "a_test.go": "func TestCase(t *testing.T) { t.Log(fmt.Sprintf(\"%T\", Held)) }\n"},
		file:  "a.go", from: "int32", to: "int64", runs: true,
	},
	{
		name:  "comment",
		files: map[string]string{"a.go": "func Read() int { return 1 }\n", "a_test.go": "func TestCase(t *testing.T) { t.Log(Read()) }\n"},
		file:  "a.go", from: "func Read()", to: "// A comment.\nfunc Read()", runs: false,
	},
}

var imports = map[string]string{"fmt.": "fmt", "json.": "encoding/json", "unsafe.": "unsafe", "runtime.": "runtime", "testing.": "testing"}

func source(pkg, body string) string {
	head := "package " + pkg + "\n\n"
	for _, use := range slices.Sorted(maps.Keys(imports)) {
		if strings.Contains(body, use) {
			head += "import \"" + imports[use] + "\"\n"
		}
	}
	if strings.Contains(body, "//go:embed") {
		head += "import _ \"embed\"\n"
	}
	return head + "\n" + body
}

func anEditThatChangesNoFunctionThatRanStillRunsTheTest(t *testing.T, rows share) {
	t.Helper()
	h := newHost(t)
	put := func(g grain, name, body string) {
		if strings.HasSuffix(name, ".go") {
			body = source(g.name, body)
		}
		h.write("grains/"+g.name+"/"+name, body)
	}
	var mine []grain
	for row, g := range grains {
		if rows.has(row) {
			mine = append(mine, g)
		}
	}
	for _, g := range mine {
		for name, body := range g.files {
			put(g, name, body)
		}
	}
	h.args = append(h.args, "./grains/...")
	unitOf := func(g grain) string { return "example.com/project/grains/" + g.name + " TestCase" }
	h.settleAll()
	if again := h.settleAll(); len(again) != 0 {
		t.Fatalf("with no edit %v ran", again)
	}
	for _, g := range mine {
		if g.from == "" {
			put(g, g.file, g.to)
		} else {
			h.edit("grains/"+g.name+"/"+g.file, g.from, g.to)
		}
	}
	ran := h.settleAll()
	for _, g := range mine {
		if _, got := ran[unitOf(g)]; got != g.runs {
			t.Errorf("%s: the test ran: %t, want %t", g.name, got, g.runs)
		}
	}
}

func TestAnEditThatChangesNoFunctionThatRanStillRunsTheTestFirst(t *testing.T) {
	anEditThatChangesNoFunctionThatRanStillRunsTheTest(t, share{0, 2})
}

func TestAnEditThatChangesNoFunctionThatRanStillRunsTheTestSecond(t *testing.T) {
	anEditThatChangesNoFunctionThatRanStillRunsTheTest(t, share{1, 2})
}
