package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
)

// scanTree writes files under a directory of the test's own and scans the Go files among them
// with req, failing the test on an error of the scan itself.
func scanTree(t *testing.T, files map[string]string, req request) result {
	t.Helper()
	root := t.TempDir()
	var goFiles []string
	for path, text := range files {
		full := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(path, ".go") {
			goFiles = append(goFiles, path)
		}
	}
	if req.Files == nil {
		sort.Strings(goFiles)
		req.Files = goFiles
	}
	got, err := scan(root, req)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	return got
}

func lines(text ...string) string { return strings.Join(text, "\n") + "\n" }

// declared is each declaration of the result at path, as "symbol category".
func declared(r result, path string) []string {
	var out []string
	for _, d := range r.Declarations {
		if d.Path == path {
			out = append(out, d.Symbol+" "+d.Category)
		}
	}
	sort.Strings(out)
	return out
}

// find is the one declaration of symbol in path, failing the test on none or several.
func find(t *testing.T, r result, path, symbol string) declaration {
	t.Helper()
	var found []declaration
	for _, d := range r.Declarations {
		if d.Path == path && d.Symbol == symbol {
			found = append(found, d)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%s#%s: %d declarations, want 1: %+v", path, symbol, len(found), r.Declarations)
	}
	return found[0]
}

func members(t *testing.T, d declaration) []string {
	t.Helper()
	if d.Unresolved != "" {
		t.Fatalf("%s#%s is unresolved: %s", d.Path, d.Symbol, d.Unresolved)
	}
	if d.Members == nil {
		t.Fatalf("%s#%s is no struct", d.Path, d.Symbol)
	}
	return *d.Members
}

// The name rule reads Go type declarations at file level and in functions, const and var at both
// levels, functions and methods, a method by its bare name and located as Type.Method; never a
// short declaration, a parameter, a result, a receiver, a field, an interface method, a label or
// an import.
func TestContractScanReadsEachNameCategoryAndNoOther(t *testing.T) {
	got := scanTree(t, map[string]string{"p/names.go": lines(
		"package p",
		"",
		`import Widget "fmt"`,
		"",
		"type Widget struct{ Widget int }",
		"",
		"const Widget = 1",
		"",
		"var Widget = 2",
		"",
		"func Widget(Widget int) (Widget int) {",
		"\ttype Widget int",
		"\tconst Widget = 3",
		"\tvar Widget = 4",
		"\tWidget := 5",
		"\tfor Widget := range 3 {",
		"\t}",
		"Widget:",
		"\treturn",
		"}",
		"",
		"func (Widget *Gadgetry) Widget() {}",
		"",
		"type Gadgetry interface{ Widget() }",
	)}, request{Names: []string{"Widget"}})
	want := []string{
		"Gadgetry.Widget go-method",
		"Widget go-const",
		"Widget go-func",
		"Widget go-local-const",
		"Widget go-local-type",
		"Widget go-local-var",
		"Widget go-type",
		"Widget go-var",
	}
	if have := declared(got, "p/names.go"); !slices.Equal(have, want) {
		t.Fatalf("declarations:\n have %q\n want %q", have, want)
	}
	for _, d := range got.Declarations {
		if d.Name != "Widget" {
			t.Errorf("%s %s: name %q, want the bare name Widget", d.Symbol, d.Category, d.Name)
		}
	}
}

// A struct's members are the names encoding/json gives it: a field's json tag name, else its own
// name where it is exported, none for `json:"-"` and an unexported field, and the members of each
// embedded struct, promoted as encoding/json promotes them (the shallowest wins, a tagged one wins
// at the same depth, and two that still compete both vanish).
func TestContractScanComputesJSONMembersAsEncodingJSONDoes(t *testing.T) {
	got := scanTree(t, map[string]string{
		"p/base.go": lines(
			"package p",
			"",
			"type Base struct {",
			"\tX string `json:\"x\"`",
			"\tY string",
			"}",
			"",
			"type inner struct{ P string }",
			"",
			"type Name string",
			"",
			"type name string",
		),
		"p/structs.go": lines(
			"package p",
			"",
			"type Tags struct {",
			"\tA    string `json:\"a\"`",
			"\tB    string `json:\"-\"`",
			"\tC    string `json:\"-,\"`",
			"\tD    string `json:\",omitempty\"`",
			"\te    string",
			"\tF, G int",
			"\tK    string `json:\"k'k\"`",
			"}",
			"",
			"type Outer struct {",
			"\tBase",
			"\tZ string `json:\"z\"`",
			"}",
			"",
			"type Pointer struct{ *Base }",
			"",
			"type Unexported struct{ inner }",
			"",
			"type Named struct {",
			"\tName",
			"\tname",
			"}",
			"",
			"type Tagged struct {",
			"\tBase `json:\"base\"`",
			"}",
			"",
			"type Shallow struct {",
			"\tBase",
			"\tX string `json:\"x\"`",
			"}",
			"",
			"type TA struct{ V string }",
			"type TB struct {",
			"\tOther string `json:\"V\"`",
			"}",
			"type TC struct{ V string }",
			"type TD struct {",
			"\tAgain string `json:\"V\"`",
			"}",
			"",
			"type TaggedWins struct {",
			"\tTA",
			"\tTB",
			"}",
			"",
			"type BothUntagged struct {",
			"\tTA",
			"\tTC",
			"}",
			"",
			"type BothTagged struct {",
			"\tTB",
			"\tTD",
			"}",
			"",
			"type Dup1 struct{ Base }",
			"type Dup2 struct{ Base }",
			"type Twice struct {",
			"\tDup1",
			"\tDup2",
			"}",
			"",
			"type Cycle struct {",
			"\t*Cycle",
			"\tN string",
			"}",
			"",
			"type G[T any] struct {",
			"\tT T `json:\"t\"`",
			"}",
			"type Instance struct{ G[int] }",
			"",
			"type Alias = Base",
			"type ByAlias struct{ Alias }",
			"",
			"type Defined Base",
			"type ByDefined struct{ Defined }",
		),
	}, request{Requirements: [][]string{{}}})
	for symbol, want := range map[string][]string{
		"Tags":         {"a", "-", "D", "F", "G", "K"},
		"Outer":        {"x", "Y", "z"},
		"Pointer":      {"x", "Y"},
		"Unexported":   {"P"},
		"Named":        {"Name"},
		"Tagged":       {"base"},
		"Shallow":      {"Y", "x"},
		"TaggedWins":   {"V"},
		"BothUntagged": {},
		"BothTagged":   {},
		"Twice":        {},
		"Cycle":        {"N"},
		"Instance":     {"t"},
		"ByAlias":      {"x", "Y"},
		"ByDefined":    {"x", "Y"},
	} {
		path := "p/structs.go"
		if have := members(t, find(t, got, path, symbol)); !slices.Equal(have, want) {
			t.Errorf("%s: members %q, want %q", symbol, have, want)
		}
	}
}

// An embedded type of another package is read from that package's source, through `go list` in
// the module of the file that embeds it: a struct of the module's own package, the standard
// library's sync.Mutex, which promotes no exported field, and an interface, which is a field of
// its own name.
func TestContractScanReadsEmbeddedTypesOfOtherPackages(t *testing.T) {
	got := scanTree(t, map[string]string{
		"m/go.mod": "module example.com/m\n\ngo 1.22\n",
		"m/a/a.go": lines("package a", "", "type Base struct {", "\tA string `json:\"a\"`", "}"),
		"m/b/b.go": lines(
			"package b",
			"",
			"import (",
			"\t\"context\"",
			"\t\"sync\"",
			"",
			"\t\"example.com/m/a\"",
			")",
			"",
			"type Copy struct {",
			"\ta.Base",
			"\tsync.Mutex",
			"\tcontext.Context",
			"\tB string `json:\"b\"`",
			"}",
		),
	}, request{Requirements: [][]string{{}}})
	if have, want := members(t, find(t, got, "m/b/b.go", "Copy")), []string{"a", "Context", "b"}; !slices.Equal(have, want) {
		t.Fatalf("members %q, want %q", have, want)
	}
}

func TestContractScanComparesJSONTagsAcrossBuildConstraints(t *testing.T) {
	for _, different := range []bool{false, true} {
		t.Run(fmt.Sprintf("different=%t", different), func(t *testing.T) {
			tag := "a"
			if different {
				tag = "b"
			}
			got := scanTree(t, map[string]string{
				"p/base_linux.go":   "//go:build linux\n\npackage p\ntype Base struct { A string `json:\"a\"` }\n",
				"p/base_windows.go": "//go:build windows\n\npackage p\ntype Base struct {\n A string `json:\"" + tag + "\"`\n}\n",
				"p/copy.go":         "package p\ntype Copy struct { Base }\n",
			}, request{Names: []string{"Copy"}})
			copy := find(t, got, "p/copy.go", "Copy")
			if different {
				if !strings.Contains(copy.Unresolved, "differently") {
					t.Fatalf("different JSON tags: %+v, want unresolved build constraints", copy)
				}
			} else if have := members(t, copy); !slices.Equal(have, []string{"a"}) {
				t.Fatalf("same JSON tags across layouts: %q, want a", have)
			}
		})
	}
}

// A struct whose members the scan cannot read is a declaration with the reason, never left out:
// one that embeds a type of a package no module provides, and one that embeds a type parameter.
func TestContractScanFailsByDeclarationOnAnEmbeddingItCannotRead(t *testing.T) {
	got := scanTree(t, map[string]string{
		"m/go.mod": "module example.com/m\n\ngo 1.22\n",
		"m/b/b.go": lines(
			"package b",
			"",
			`import "example.invalid/elsewhere"`,
			"",
			"type External struct {",
			"\telsewhere.Thing",
			"\tA string `json:\"a\"`",
			"}",
			"",
			"type Param[T any] struct{ T }",
		),
	}, request{Requirements: [][]string{{"a"}}})
	for _, symbol := range []string{"External", "Param"} {
		d := find(t, got, "m/b/b.go", symbol)
		if d.Unresolved == "" {
			t.Errorf("%s: resolved to %v, want a reason it cannot be read", symbol, d.Members)
		}
	}
	if reason := find(t, got, "m/b/b.go", "External").Unresolved; !strings.Contains(reason, "elsewhere.Thing") {
		t.Errorf("External: reason %q names no elsewhere.Thing", reason)
	}
}

// An anonymous struct is located by the declaration that holds it and the fields between, or
// `struct` where no field names it, and by its place among the anonymous structs of that name: a
// line that moves gives it no other name. A named struct type is one declaration, not two.
func TestContractScanNamesAnonymousStructsByWhatHoldsThem(t *testing.T) {
	source := lines(
		"package p",
		"",
		"type Config struct {",
		"\tServer struct {",
		"\t\tA string `json:\"a\"`",
		"\t}",
		"}",
		"",
		"func build() []any {",
		"\treturn []any{",
		"\t\tstruct {",
		"\t\t\tA string `json:\"a\"`",
		"\t\t}{},",
		"\t\tstruct {",
		"\t\t\tA string `json:\"a\"`",
		"\t\t}{},",
		"\t}",
		"}",
	)
	req := request{Requirements: [][]string{{"a"}}}
	first := scanTree(t, map[string]string{"p/p.go": source}, req)
	moved := scanTree(t, map[string]string{"p/p.go": strings.Replace(source, "package p\n", "package p\n\n\n\n", 1)}, req)
	want := []string{"Config/Server go-struct", "build/struct go-struct", "build/struct go-struct"}
	for _, got := range []result{first, moved} {
		if have := declared(got, "p/p.go"); !slices.Equal(have, want) {
			t.Fatalf("declarations:\n have %q\n want %q", have, want)
		}
	}
	key := func(r result) []string {
		var out []string
		for _, d := range r.Declarations {
			out = append(out, d.Symbol+" "+d.At+" "+string(rune('0'+d.Occurrence)))
		}
		return out
	}
	if a, b := key(first), key(moved); !slices.Equal(a, b) {
		t.Fatalf("moving the lines changed the locators:\n %q\n %q", a, b)
	}
	named := scanTree(t, map[string]string{"p/p.go": lines("package p", "", "type Copy struct {", "\tA string `json:\"a\"`", "}")}, req)
	if have, want := declared(named, "p/p.go"), []string{"Copy go-type"}; !slices.Equal(have, want) {
		t.Fatalf("a named struct: %q, want %q", have, want)
	}
}

// `at` is the trimmed first line of a declaration, with #<n> where several declarations of one
// symbol in the file share that line.
func TestContractScanTellsDuplicateFirstLinesApart(t *testing.T) {
	got := scanTree(t, map[string]string{"p/p.go": lines(
		"package p",
		"",
		"func a() {",
		"\tvar event = 1",
		"\t_ = event",
		"}",
		"",
		"func b() {",
		"\tvar event = 1",
		"\t_ = event",
		"}",
		"",
		"func c() {",
		"\tvar event = 2",
		"\t_ = event",
		"}",
	)}, request{Names: []string{"event"}})
	var ats []string
	for _, d := range got.Declarations {
		ats = append(ats, d.At)
	}
	if want := []string{"var event = 1#1", "var event = 1#2", "var event = 2"}; !slices.Equal(ats, want) {
		t.Fatalf("at %q, want %q", ats, want)
	}
}

// The canonical text of a declaration is go/printer's, without comments and without the layout
// of the source: the same declaration on one line and on several, with comments and blank lines
// between, prints the same, and a changed value, type or keyword does not.
func TestContractScanPrintsDeclarationsWithoutCommentsOrLayout(t *testing.T) {
	print := func(text string) string {
		got := scanTree(t, map[string]string{"p/p.go": "package p\n\n" + text}, request{Names: []string{"Copy"}})
		var canonical []string
		for _, d := range got.Declarations {
			canonical = append(canonical, d.Canonical)
		}
		return strings.Join(canonical, "\n---\n")
	}
	same := [][2]string{
		{
			"type Copy struct{ A string; B int }\n",
			"// Copy is a copy.\ntype Copy struct {\n\tA string // the a\n\n\tB int\n}\n",
		},
		{
			"var Copy = map[string]int{\"a\": 1, \"b\": 2}\n",
			"var Copy = map[string]int{\n\t\"a\": 1, // one\n\n\t\"b\": 2,\n}\n",
		},
		{
			"func Copy() int { x := 1; return x }\n",
			"func Copy() int {\n\tx := 1\n\n\t// returns\n\treturn x\n}\n",
		},
	}
	for _, pair := range same {
		if a, b := print(pair[0]), print(pair[1]); a != b {
			t.Errorf("layout changed the canonical text:\n%s\n---\n%s", a, b)
		}
	}
	differ := [][2]string{
		{"var Copy = \"a b\"\n", "var Copy = \"a  b\"\n"},
		{"type Copy struct{ A string }\n", "type Copy struct{ A int }\n"},
		{"var Copy = 1\n", "const Copy = 1\n"},
		{"type Copy struct{ A string `json:\"a\"` }\n", "type Copy struct{ A string `json:\"b\"` }\n"},
	}
	for _, pair := range differ {
		if a, b := print(pair[0]), print(pair[1]); a == b {
			t.Errorf("a change of content printed the same canonical text:\n%s", a)
		}
	}
}

// The scan prints what the request asks for alone: a declaration whose name it names, and a
// struct whose members hold one of its requirements, or whose members it cannot read.
func TestContractScanEmitsOnlyWhatTheRequestAsks(t *testing.T) {
	got := scanTree(t, map[string]string{"p/p.go": lines(
		"package p",
		"",
		"type Asked struct {",
		"\tA string `json:\"a\"`",
		"\tB string `json:\"b\"`",
		"}",
		"",
		"type Partial struct {",
		"\tA string `json:\"a\"`",
		"}",
		"",
		"type Named int",
		"",
		"type Other int",
	)}, request{Names: []string{"Named"}, Requirements: [][]string{{"a", "b"}}})
	if have, want := declared(got, "p/p.go"), []string{"Asked go-type", "Named go-type"}; !slices.Equal(have, want) {
		t.Fatalf("declarations %q, want %q", have, want)
	}
}

// A file the parser refuses is a failure that names the file and the line, never an empty file.
func TestContractScanNamesAFileItCannotParse(t *testing.T) {
	got := scanTree(t, map[string]string{"p/broken.go": "package p\n\nfunc broken( {\n"}, request{})
	if len(got.Failures) != 1 || got.Failures[0].Path != "p/broken.go" || got.Failures[0].Line == 0 {
		t.Fatalf("failures %+v, want one naming p/broken.go and its line", got.Failures)
	}
}
