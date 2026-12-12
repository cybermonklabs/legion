package main

import (
	"encoding/json"
	"fmt"
	"go/parser"
	"go/token"
	"maps"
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
	return scanSubtree(t, files, ".", req)
}

// scanSubtree writes files under a directory of the test's own and scans, with that directory's
// sub as the root, the Go files among them under sub, failing the test on an error of the scan
// itself. The files outside sub stand around the scanned tree.
func scanSubtree(t *testing.T, files map[string]string, sub string, req request) result {
	t.Helper()
	dir := t.TempDir()
	var goFiles []string
	for path, text := range files {
		full := filepath.Join(dir, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(path, ".go") {
			continue
		}
		if sub == "." {
			goFiles = append(goFiles, path)
		} else if rel, ok := strings.CutPrefix(path, sub+"/"); ok {
			goFiles = append(goFiles, rel)
		}
	}
	if req.Files == nil {
		sort.Strings(goFiles)
		req.Files = goFiles
	}
	got, err := scan(filepath.Join(dir, filepath.FromSlash(sub)), req)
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

// A file in no module lists its imports in the workspace of the go.work nearest above it in the
// tree, as Go builds it there: a struct of a module the workspace uses is promoted, and an
// interface is one field of its own name, not its methods. A nested go.work governs the files
// below it, so there the same import path is the package of that workspace's module.
func TestContractScanReadsEmbeddedTypesInTheWorkspaceOfAFileInNoModule(t *testing.T) {
	api := func(tag string) string {
		return lines(
			"package a",
			"",
			"type Base struct {",
			"\tA string `json:\""+tag+"\"`",
			"}",
			"",
			"type API interface {",
			"\tSeed() string",
			"\tPath() string",
			"}",
		)
	}
	held := lines(
		"package rig",
		"",
		`import "example.com/m/a"`,
		"",
		"type Held struct {",
		"\ta.API",
		"\ta.Base",
		"\tB    string `json:\"b\"`",
		"\ttree int",
		"}",
	)
	got := scanTree(t, map[string]string{
		"go.work":        "go 1.22\n\nuse ./m\n",
		"m/go.mod":       "module example.com/m\n\ngo 1.22\n",
		"m/a/a.go":       api("a"),
		"rig/rig.go":     held,
		"sub/go.work":    "go 1.22\n\nuse ./m\n",
		"sub/m/go.mod":   "module example.com/m\n\ngo 1.22\n",
		"sub/m/a/a.go":   api("x"),
		"sub/rig/rig.go": held,
	}, request{Requirements: [][]string{{}}})
	for path, want := range map[string][]string{"rig/rig.go": {"API", "a", "b"}, "sub/rig/rig.go": {"API", "x", "b"}} {
		if have := members(t, find(t, got, path, "Held")); !slices.Equal(have, want) {
			t.Errorf("%s: members %q, want %q", path, have, want)
		}
	}
}

// A file in no module and no workspace of the tree builds against the standard library alone,
// which it still reads with no go.work, whatever lies above the root, a go.mod and a go.work that
// do not parse included: an interface of it is one field of its own name, sync.Mutex promotes no
// exported field, and a package outside it is unresolved, naming what the struct embeds of it.
func TestContractScanReadsTheStandardLibraryForAFileInNoModuleOrWorkspace(t *testing.T) {
	held := lines(
		"package alone",
		"",
		"import (",
		"\t\"context\"",
		"\t\"sync\"",
		"",
		"\t\"example.invalid/elsewhere\"",
		")",
		"",
		"type Held struct {",
		"\tcontext.Context",
		"\tsync.Mutex",
		"\tB string `json:\"b\"`",
		"}",
		"",
		"type Far struct {",
		"\telsewhere.Thing",
		"\tA string `json:\"a\"`",
		"}",
	)
	for _, row := range []struct {
		name  string
		above map[string]string
	}{
		{"nothing above the root", nil},
		{"a go.mod and a go.work above the root that do not parse", map[string]string{
			"go.mod":  "this is not a go module\n",
			"go.work": "this is not a go workspace\n",
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			files := map[string]string{"tree/alone/held.go": held}
			maps.Copy(files, row.above)
			got := scanSubtree(t, files, "tree", request{Requirements: [][]string{{}}})
			if have, want := members(t, find(t, got, "alone/held.go", "Held")), []string{"Context", "b"}; !slices.Equal(have, want) {
				t.Errorf("members %q, want %q", have, want)
			}
			if d := find(t, got, "alone/held.go", "Far"); !strings.Contains(d.Unresolved, "elsewhere.Thing") {
				t.Errorf("Far: %+v, want a reason that names elsewhere.Thing", d)
			}
		})
	}
}

// No go.mod or go.work above the root takes part in a build, though Go run inside the tree would
// find them: a module of the tree that the go.work above uses, and a file in no module of the
// tree, which lies inside the module of the go.mod above, read no package of either. Each is
// unresolved, naming what it embeds.
func TestContractScanReadsNoGoModOrGoWorkAboveTheRoot(t *testing.T) {
	copyOf := func(pkg string) string {
		return lines(
			"package "+pkg,
			"",
			`import "example.com/outer/a"`,
			"",
			"type Copy struct {",
			"\ta.Base",
			"\tB string `json:\"b\"`",
			"}",
		)
	}
	got := scanSubtree(t, map[string]string{
		"go.work":       "go 1.22\n\nuse (\n\t.\n\t./tree/n\n)\n",
		"go.mod":        "module example.com/outer\n\ngo 1.22\n",
		"a/a.go":        lines("package a", "", "type Base struct {", "\tA string `json:\"a\"`", "}"),
		"tree/n/go.mod": "module example.com/n\n\ngo 1.22\n",
		"tree/n/b/b.go": copyOf("b"),
		"tree/x/x.go":   copyOf("x"),
	}, "tree", request{Requirements: [][]string{{}}})
	for _, path := range []string{"n/b/b.go", "x/x.go"} {
		if d := find(t, got, path, "Copy"); !strings.Contains(d.Unresolved, "a.Base") {
			t.Errorf("%s: %+v, want a reason that names a.Base", path, d)
		}
	}
}

// A file under a //go:build line lists its imports in the build that compiles it: with the tags
// its constraint names, less each one it names only negated, so the package odatrace alone builds
// is read. A file with no such line, or one whose line no set of tags satisfies, lists them in the
// default build, where that package has no file, and is unresolved with the reason. One scan holds
// every case, a file with no line before the tagged ones and one after, so a listing of one build
// answers no file of another.
func TestContractScanListsImportsInTheBuildOfTheFilesConstraint(t *testing.T) {
	rig := func(pkg, header string) string {
		var head []string
		if header != "" {
			head = []string{header, ""}
		}
		return lines(append(head,
			"package "+pkg,
			"",
			`import "example.com/m/tagged"`,
			"",
			"type Rig struct {",
			"\t*tagged.Servers",
			"\tB string `json:\"b\"`",
			"}",
		)...)
	}
	got := scanTree(t, map[string]string{
		"m/go.mod":           "module example.com/m\n\ngo 1.22\n",
		"m/tagged/tagged.go": lines("//go:build odatrace", "", "package tagged", "", "type Servers struct { A string `json:\"a\"` }"),
		"m/a/rig_test.go":    rig("a", ""),
		"m/b/rig_test.go":    rig("b", "//go:build odatrace"),
		"m/c/rig_test.go":    rig("c", "//go:build odatrace && !purego"),
		"m/d/rig_test.go":    rig("d", ""),
		"m/e/rig_test.go":    rig("e", "//go:build odatrace && !odatrace"),
	}, request{Requirements: [][]string{{}}})
	for _, path := range []string{"m/b/rig_test.go", "m/c/rig_test.go"} {
		if have, want := members(t, find(t, got, path, "Rig")), []string{"a", "b"}; !slices.Equal(have, want) {
			t.Errorf("%s: members %q, want %q", path, have, want)
		}
	}
	for _, path := range []string{"m/a/rig_test.go", "m/d/rig_test.go", "m/e/rig_test.go"} {
		if d := find(t, got, path, "Rig"); !strings.Contains(d.Unresolved, "*tagged.Servers") {
			t.Errorf("%s: %+v, want a reason that names *tagged.Servers", path, d)
		}
	}
}

// A package both builds list with the same files is read in each build apart: what it embeds of a
// third package, whose declaration differs under the tag, is that build's declaration, whichever
// build reads the middle package first.
func TestContractScanReadsAPackageBothBuildsListInEachBuild(t *testing.T) {
	use := func(pkg, header string) string {
		var head []string
		if header != "" {
			head = []string{header, ""}
		}
		return lines(append(head, "package "+pkg, "", `import "example.com/m/mid"`, "", "type Use struct{ mid.Mid }")...)
	}
	for _, first := range []string{"default", "odatrace"} {
		t.Run("first="+first, func(t *testing.T) {
			plain, tagged := "m/a/use.go", "m/b/use_test.go"
			files := map[string]string{plain: use("a", ""), tagged: use("b", "//go:build odatrace")}
			if first == "odatrace" {
				plain, tagged = "m/b/use.go", "m/a/use_test.go"
				files = map[string]string{plain: use("b", ""), tagged: use("a", "//go:build odatrace")}
			}
			files["m/go.mod"] = "module example.com/m\n\ngo 1.22\n"
			files["m/inner/inner_default.go"] = lines("//go:build !odatrace", "", "package inner", "", "type Deep struct { X string `json:\"x\"` }")
			files["m/inner/inner_tagged.go"] = lines("//go:build odatrace", "", "package inner", "", "type Deep struct { Y string `json:\"y\"` }")
			files["m/mid/mid.go"] = lines("package mid", "", `import "example.com/m/inner"`, "", "type Mid struct{ inner.Deep }")
			got := scanTree(t, files, request{Requirements: [][]string{{}}})
			for path, want := range map[string][]string{plain: {"x"}, tagged: {"y"}} {
				if have := members(t, find(t, got, path, "Use")); !slices.Equal(have, want) {
					t.Errorf("%s: members %q, want %q", path, have, want)
				}
			}
		})
	}
}

// A package two modules list from one directory with the same files is read in each module apart:
// what it embeds of a third module, which each module replaces with a directory of its own, is
// that module's declaration.
func TestContractScanReadsAPackageTwoModulesListInEachModule(t *testing.T) {
	module := func(name, inner string) string {
		return lines(
			"module example.com/"+name,
			"",
			"go 1.22",
			"",
			"require (",
			"\texample.com/inner v0.0.0",
			"\texample.com/mid v0.0.0",
			")",
			"",
			"replace (",
			"\texample.com/inner => ../"+inner,
			"\texample.com/mid => ../mid",
			")",
		)
	}
	use := lines(`import "example.com/mid"`, "", "type Use struct{ mid.Mid }")
	got := scanTree(t, map[string]string{
		"inner1/go.mod":   "module example.com/inner\n\ngo 1.22\n",
		"inner1/inner.go": lines("package inner", "", "type Deep struct { X string `json:\"x\"` }"),
		"inner2/go.mod":   "module example.com/inner\n\ngo 1.22\n",
		"inner2/inner.go": lines("package inner", "", "type Deep struct { Y string `json:\"y\"` }"),
		"mid/go.mod":      lines("module example.com/mid", "", "go 1.22", "", "require example.com/inner v0.0.0", "", "replace example.com/inner => ../inner1"),
		"mid/mid.go":      lines("package mid", "", `import "example.com/inner"`, "", "type Mid struct{ inner.Deep }"),
		"m1/go.mod":       module("m1", "inner1"),
		"m1/a/use.go":     "package a\n\n" + use,
		"m2/go.mod":       module("m2", "inner2"),
		"m2/b/use.go":     "package b\n\n" + use,
	}, request{Requirements: [][]string{{}}})
	for path, want := range map[string][]string{"m1/a/use.go": {"x"}, "m2/b/use.go": {"y"}} {
		if have := members(t, find(t, got, path, "Use")); !slices.Equal(have, want) {
			t.Errorf("%s: members %q, want %q", path, have, want)
		}
	}
}

// The tags a file's imports are listed with satisfy its //go:build line, the first among the
// comments above its package clause: each tag it names only plainly, none it names only negated,
// and for a tag it names both ways the choice under which the line holds; none for a file with no
// such line, one inside a block comment, and a line no set of tags satisfies.
func TestContractScanChoosesTagsUnderWhichTheBuildLineHolds(t *testing.T) {
	for _, row := range []struct{ header, want string }{
		{"", ""},
		{"/*\n//go:build odatrace\n*/", ""},
		{"//go:build odatrace", "odatrace"},
		{"// Package p.\n//go:build odatrace", "odatrace"},
		{"//go:build odatrace || integration", "integration,odatrace"},
		{"//go:build odatrace && !windows", "odatrace"},
		{"//go:build !windows", ""},
		{"//go:build (a || b) && !a", "b"},
		{"//go:build ignore && !ignore", ""},
	} {
		src := []byte(row.header + "\n\npackage p\n")
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, "p.go", src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		if have := buildTags(fset.File(file.Pos()), src); have != row.want {
			t.Errorf("%q: tags %q, want %q", row.header, have, row.want)
		}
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

// A file in no module whose build lacks what it embeds is a declaration with the reason, naming
// the embedded type, as one in a module is: a package no module of its workspace provides, and a
// type that package does not declare.
func TestContractScanFailsByDeclarationOnWhatTheBuildOfAFileInNoModuleLacks(t *testing.T) {
	got := scanTree(t, map[string]string{
		"w/go.work":  "go 1.22\n\nuse ./m\n",
		"w/m/go.mod": "module example.com/m\n\ngo 1.22\n",
		"w/m/a/a.go": lines("package a", "", "type Base struct {", "\tA string `json:\"a\"`", "}"),
		"w/rig/rig.go": lines(
			"package rig",
			"",
			"import (",
			"\t\"example.com/m/a\"",
			"\t\"example.invalid/elsewhere\"",
			")",
			"",
			"type External struct {",
			"\telsewhere.Thing",
			"\ta.Base",
			"}",
			"",
			"type Missing struct {",
			"\ta.Gone",
			"\tB string `json:\"b\"`",
			"}",
		),
	}, request{Requirements: [][]string{{}}})
	for _, row := range []struct{ path, symbol, embedded string }{
		{"w/rig/rig.go", "External", "elsewhere.Thing"},
		{"w/rig/rig.go", "Missing", "a.Gone"},
	} {
		if d := find(t, got, row.path, row.symbol); !strings.Contains(d.Unresolved, row.embedded) {
			t.Errorf("%s#%s: %+v, want a reason that names %s", row.path, row.symbol, d, row.embedded)
		}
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

// The scan prints what the request asks for alone: a declaration whose name it names or whose
// path and symbol it lists, and a struct whose members hold one of its requirements, or whose
// members it cannot read.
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

// Each declaration at a listed path and symbol is printed, every duplicate with its own at and
// members, whatever the requirements, while the same source at an unlisted path prints only what
// matches them.
func TestContractScanRetainsListedDeclarations(t *testing.T) {
	source := lines(
		"package p",
		"type Retired string",
		"func build() []any {",
		"\treturn []any{",
		"\t\tstruct {",
		"\t\t\tA string `json:\"wa\"`",
		"\t\t}{},",
		"\t\tstruct {",
		"\t\t\tB string `json:\"wb\"`",
		"\t\t}{},",
		"\t}",
		"}",
		"func other() any { return struct { C string }{} }",
	)
	files := map[string]string{"p/a.go": source, "p/b.go": source}
	for _, row := range []struct {
		name         string
		requirements string
		unlisted     []string
	}{
		{name: "nonmatching requirements", requirements: `[["wa","carries_version"]]`},
		{name: "empty requirements", requirements: `[]`},
		{
			name:         "only one duplicate matches",
			requirements: `[["wa"]]`,
			unlisted:     []string{"build/struct go-struct"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			var req request
			input := `{"names":[],"requirements":` + row.requirements + `,"listed":[` +
				`{"path":"p/a.go","symbol":"build/struct"},` +
				`{"path":"p/a.go","symbol":"Retired"},` +
				`{"path":"p/a.go","symbol":"build/struct"}]}`
			if err := json.NewDecoder(strings.NewReader(input)).Decode(&req); err != nil {
				t.Fatal(err)
			}
			got := scanTree(t, files, req)
			if len(got.Failures) != 0 {
				t.Fatalf("failures: %+v", got.Failures)
			}
			want := []string{"Retired go-type", "build/struct go-struct", "build/struct go-struct"}
			if have := declared(got, "p/a.go"); !slices.Equal(have, want) {
				t.Fatalf("listed declarations %q, want %q", have, want)
			}
			if have := declared(got, "p/b.go"); !slices.Equal(have, row.unlisted) {
				t.Fatalf("unlisted path declarations %q, want %q", have, row.unlisted)
			}
			var structs []declaration
			for _, d := range got.Declarations {
				if d.Path == "p/a.go" && d.Symbol == "build/struct" {
					structs = append(structs, d)
				}
			}
			for i, d := range structs {
				if wantAt := fmt.Sprintf("struct {#%d", i+1); d.At != wantAt || d.Occurrence != i+1 {
					t.Errorf("duplicate %d: at %q, occurrence %d, want %q, %d", i+1, d.At, d.Occurrence, wantAt, i+1)
				}
				wantMembers := [][]string{{"wa"}, {"wb"}}[i]
				if have := members(t, d); !slices.Equal(have, wantMembers) {
					t.Errorf("duplicate %d members %q, want %q", i+1, have, wantMembers)
				}
				if d.Category != "go-struct" || d.Name != "" {
					t.Errorf("duplicate %d lost its anonymous declaration identity: %+v", i+1, d)
				}
			}
		})
	}
	t.Run("omitted listed", func(t *testing.T) {
		got := scanTree(t, files, request{Requirements: [][]string{{"wa", "carries_version"}}})
		if len(got.Declarations) != 0 || len(got.Failures) != 0 {
			t.Fatalf("unlisted nonmatching declarations: %+v", got)
		}
	})
}

// A file the parser refuses is a failure that names the file and the line, never an empty file.
func TestContractScanNamesAFileItCannotParse(t *testing.T) {
	got := scanTree(t, map[string]string{"p/broken.go": "package p\n\nfunc broken( {\n"}, request{})
	if len(got.Failures) != 1 || got.Failures[0].Path != "p/broken.go" || got.Failures[0].Line == 0 {
		t.Fatalf("failures %+v, want one naming p/broken.go and its line", got.Failures)
	}
}
