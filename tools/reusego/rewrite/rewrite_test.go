package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "write what the rewriter produces for the fixture to testdata/full/want")

const fixturePath = "example.com/legion/full"

func fixtureSources(t *testing.T) []string {
	t.Helper()
	sources, err := filepath.Glob(filepath.Join("testdata", "full", "src", "*.go"))
	if err != nil || len(sources) == 0 {
		t.Fatalf("the fixture sources are missing: %v", err)
	}
	slices.Sort(sources)
	return sources
}

func rewritten(t *testing.T, o Options) map[string][]byte {
	t.Helper()
	o.Out = t.TempDir()
	if err := Rewrite(o); err != nil {
		t.Fatalf("Rewrite: %v", err)
	}
	entries, err := os.ReadDir(o.Out)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(o.Out, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		out[entry.Name()] = data
	}
	return out
}

func TestTheFixtureIsRewrittenToWhatTestdataHolds(t *testing.T) {
	out := rewritten(t, Options{ImportPath: fixturePath, Var: "full", External: true, Files: fixtureSources(t)})
	for name, data := range out {
		want := filepath.Join("testdata", "full", "want", name+".want")
		if *update {
			if err := os.WriteFile(want, data, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		held, err := os.ReadFile(want)
		if err != nil {
			t.Fatalf("%v (go test ./reusego/rewrite -run %s -update writes it)", err, t.Name())
		}
		if !bytes.Equal(data, held) {
			t.Errorf("%s differs from %s (go test ./reusego/rewrite -run %s -update writes it):\ngot:\n%s\nwant:\n%s", name, want, t.Name(), data, held)
		}
	}
	held, err := filepath.Glob(filepath.Join("testdata", "full", "want", "*.want"))
	if err != nil {
		t.Fatal(err)
	}
	if len(held) != len(out) {
		t.Errorf("the rewrite wrote %d files and testdata/full/want holds %d", len(out), len(held))
	}
}

// TestEveryRewrittenLineKeepsItsNumberAndItsFile reads the rewrite as the compiler does, through
// the line directive the rewriter writes above it: every declaration must stand at the line and in
// the file of the source, so that a failure, a panic's stack and runtime.Caller name what a person
// wrote. Counting the newlines of the two files would not do it: the directive is a line of its own.
func TestEveryRewrittenLineKeepsItsNumberAndItsFile(t *testing.T) {
	out := rewritten(t, Options{ImportPath: fixturePath, Var: "full", External: true, Files: fixtureSources(t)})
	for _, source := range fixtureSources(t) {
		name := filepath.Base(source)
		fset := token.NewFileSet()
		was, err := parser.ParseFile(fset, source, nil, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		now, err := parser.ParseFile(fset, filepath.Join("rewritten", name), out[name], parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("the rewrite of %s does not parse: %v", name, err)
		}
		// The rewrite can hold one declaration the source does not: the import of the hooks, which
		// stands on the package clause's own line. Each declaration a person wrote must stand where
		// it stood. These sources are relative and the output directory is not, so the directive
		// holds the path as given and only its end can be compared here;
		// TestARewriteNamesItsSourceExactly compares the whole path.
		stands := map[int]string{}
		for _, decl := range now.Decls {
			at := fset.PositionFor(decl.Pos(), true)
			stands[at.Line] = at.Filename
		}
		for _, decl := range was.Decls {
			want := fset.PositionFor(decl.Pos(), true)
			got, found := stands[want.Line]
			if !found {
				t.Errorf("%s declares at line %d, and its rewrite declares nothing there", name, want.Line)
			} else if !strings.HasSuffix(filepath.ToSlash(got), filepath.ToSlash(want.Filename)) {
				t.Errorf("the rewrite of %s names %s at line %d, want the path of %s", name, got, want.Line, want.Filename)
			}
		}
	}
}

// Bazel gives the rewriter a source and an output directory that are both relative to one root,
// and the compiler joins a relative directive to the directory of the file that holds it, as
// go/parser does here. A directive that holds the source's path as given names a file
// below the output directory.
func TestARewriteNamesItsSourceExactly(t *testing.T) {
	t.Chdir(t.TempDir())
	source, out := filepath.Join("packages", "p", "a.go"), filepath.Join("bin", "packages", "p", "p.record")
	if err := os.MkdirAll(filepath.Dir(source), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(source, []byte("package p\n\nfunc F() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Rewrite(Options{ImportPath: "example.com/p", Var: "p", Out: out, Files: []string{source}}); err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filepath.Join(out, "a.go"), nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	at := fset.PositionFor(file.Decls[len(file.Decls)-1].Pos(), true)
	if at.Filename != source || at.Line != 3 {
		t.Errorf("the rewrite places F at %s:%d, want %s:3", at.Filename, at.Line, source)
	}
}

// A build that lays the hook under another path, as one that puts it into the standard library does, names
// that path in every file the rewriter writes, for the hook and for what a test file calls.
func TestTheHookIsImportedByThePathThatIsGiven(t *testing.T) {
	source := write(t, t.TempDir(), "a_test.go", "package p\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {}\n")
	for _, given := range []string{"", "laidhook"} {
		want := given
		if want == "" {
			want = hookPath
		}
		out := rewritten(t, Options{ImportPath: "example.com/p", Hook: given, Var: "p", External: true, Files: []string{source}})
		if got := string(out["legion_rec_p.go"]); !strings.Contains(got, strconv.Quote(want)) {
			t.Errorf("with -hook %q the registration imports\n%s\nwant %s", given, got, want)
		}
		if got := string(out["a_test.go"]); !strings.Contains(got, strconv.Quote(want+"/rectest")) {
			t.Errorf("with -hook %q the test file holds\n%s\nwant %s", given, got, want+"/rectest")
		}
	}
}

func TestTheRewriteOfOneInputIsAlwaysTheSameBytes(t *testing.T) {
	o := Options{ImportPath: fixturePath, Var: "full", External: true, Files: fixtureSources(t)}
	first, second := rewritten(t, o), rewritten(t, o)
	for name, data := range first {
		if !bytes.Equal(data, second[name]) {
			t.Errorf("two runs wrote %s differently", name)
		}
	}
}

func TestTheCgoFileIsCopiedAsItIs(t *testing.T) {
	out := rewritten(t, Options{ImportPath: fixturePath, Var: "full", External: true, Files: fixtureSources(t)})
	src, err := os.ReadFile(filepath.Join("testdata", "full", "src", "cgo.go"))
	if err != nil {
		t.Fatal(err)
	}
	// Below the line directive, which every rewritten copy carries and which leaves the preamble
	// cgo reads where it was, directly above import "C".
	copied, found := bytes.CutPrefix(out["cgo.go"], []byte("//line "+filepath.Join("testdata", "full", "src", "cgo.go")+":1\n"))
	if !found {
		t.Fatalf("the copy of cgo.go carries no line directive:\n%s", out["cgo.go"])
	}
	if !bytes.Equal(copied, src) {
		t.Errorf("cgo.go was rewritten:\n%s", copied)
	}
}

func TestAFunctionNamedBlankIsLeftOutOfTheTable(t *testing.T) {
	dir := t.TempDir()
	source := write(t, dir, "a.go", "package p\n\nfunc _() {}\n\nfunc (T) _() {}\n\ntype T struct{}\n\nfunc F() {}\n")
	out := rewritten(t, Options{ImportPath: "example.com/p", Var: "p", Files: []string{source}})
	if got := string(out["legion_rec_p.go"]); strings.Contains(got, "._#") {
		t.Errorf("a blank declaration is in the table, where it shares the identity of the file's blank variables:\n%s", got)
	}
	if got := string(out["a.go"]); strings.Count(got, ".F(") != 1 {
		t.Errorf("a blank declaration marks itself:\n%s", got)
	}
	var report Report
	if err := json.Unmarshal(out["legion_rec_p_report.json"], &report); err != nil {
		t.Fatal(err)
	}
	blank := 0
	for _, skip := range report.Skipped {
		if skip.Reason == "blank" {
			blank++
		}
	}
	if blank != 2 {
		t.Errorf("the report holds %d declarations skipped as blank, want 2: %+v", blank, report.Skipped)
	}
}

func answerOf(t *testing.T, source string) string {
	t.Helper()
	dir := t.TempDir()
	out := rewritten(t, Options{ImportPath: "example.com/p", Var: "p", Files: []string{write(t, dir, "a.go", source)}})
	var report Report
	if err := json.Unmarshal(out["legion_rec_p_report.json"], &report); err != nil {
		t.Fatal(err)
	}
	for _, held := range report.Packages {
		for _, decl := range held.Decls {
			if decl.ID == "example.com/p.F" {
				return decl.Hash
			}
		}
	}
	t.Fatalf("no answer of example.com/p.F in %+v", report)
	return ""
}

// R3 names a compiler directive and a build constraint as edits that make a test run again, so
// the rewriter gives each declaration the directives it is compiled under. A prose comment is
// the case that must not move, and it is here so that this test can fail for one reason only.
func TestTheAnswerOfADeclarationHoldsTheDirectivesItIsCompiledUnder(t *testing.T) {
	const body = "func F(n int) int { return n + 1 }\n"
	plain := answerOf(t, "package p\n\n"+body)
	held := map[string]string{plain: "the declaration alone"}
	for name, source := range map[string]string{
		"a directive above the declaration":  "package p\n\n//go:noinline\n" + body,
		"a build constraint of the file":     "//go:build linux\n\npackage p\n\n" + body,
		"another build constraint":           "//go:build linux && amd64\n\npackage p\n\n" + body,
		"a build constraint of the old form": "// +build linux\n\npackage p\n\n" + body,
		"a line directive":                   "package p\n\n//line b.go:7\n" + body,
		"a line directive of the other form": "package p\n\n/*line b.go:7:1*/" + body,
		"an export":                          "package p\n\n//export F\n" + body,
	} {
		got := answerOf(t, source)
		if first, same := held[got]; same {
			t.Errorf("%s answers as %s does", name, first)
		}
		held[got] = name
	}
	for name, source := range map[string]string{
		"a prose comment":         "package p\n\n// F adds one.\n" + body,
		"a go generate directive": "package p\n\n//go:generate echo one\n" + body,
	} {
		if got := answerOf(t, source); got != plain {
			t.Errorf("%s moved the answer to %s, and it is %s with none", name, got, plain)
		}
	}
}

func TestTheAnswerOfAVariableMovesWithItsOwnSpecificationAlone(t *testing.T) {
	plain := answerOf(t, "package p\n\nvar F = func() int { return 1 }\n")
	for name, source := range map[string]string{
		"a comment":              "// F returns 1.\nvar F = func() int { return 1 /* one */ }\n",
		"a group around it":      "var (\n\tF = func() int { return 1 }\n)\n",
		"a variable beside it":   "var (\n\tG = 2\n\tF = func() int { return 1 }\n\tH = func() int { return 3 }\n)\n",
		"a directive of another": "var (\n\t//go:embed a.txt\n\tG string\n\tF = func() int { return 1 }\n)\n",
	} {
		if got := answerOf(t, "package p\n\n"+source); got != plain {
			t.Errorf("%s moved the answer to %s, and it is %s with none", name, got, plain)
		}
	}
	for name, source := range map[string]string{
		"an edit of the literal":     "var F = func() int { return 2 }\n",
		"a type":                     "var F func() int = func() int { return 1 }\n",
		"code around the literal":    "var F = keep(func() int { return 1 })\n",
		"a directive above it":       "//go:noinline\nvar F = func() int { return 1 }\n",
		"a directive in its literal": "var F = func() int {\n//line b.go:7\nreturn 1 }\n",
	} {
		if got := answerOf(t, "package p\n\n"+source); got == plain {
			t.Errorf("%s left the answer at %s", name, got)
		}
	}
}

func TestACgoFileCountsItsCAndEachDeclarationThatHoldsCode(t *testing.T) {
	const c = "package p\n\n// int one(void) { return 1; }\nimport \"C\"\n\n"
	for source, want := range map[string]string{
		c:                            "1",
		c + "var X = int(C.one())\n": "1",
		c + "var F = func() int { return int(C.one()) }":                                        "2",
		c + "func F() {}\n\nfunc _() {}\n\nfunc (T) M() { _ = func() {} }\n\ntype T struct{}\n": "3",
	} {
		out := rewritten(t, Options{ImportPath: "example.com/p", Var: "p", Files: []string{write(t, t.TempDir(), "a.go", source)}})
		if got := string(out["legion_rec_p.go"]); !strings.HasSuffix(got, "[]string{}, []string{}, "+want+")\n") {
			t.Errorf("of\n%s\nthe registration is\n%s\nand wants no declaration and a count of %s", source, got, want)
		}
	}
}

func write(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func refused(t *testing.T, o Options) string {
	t.Helper()
	o.Out = t.TempDir()
	err := Rewrite(o)
	if err == nil {
		t.Fatal("the run was not refused")
	}
	return err.Error()
}

func TestTwoSourcesOfOneBaseNameAreRefused(t *testing.T) {
	dir := t.TempDir()
	one := write(t, dir, "a.go", "package p\n")
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	two := write(t, filepath.Join(dir, "sub"), "a.go", "package p\n")
	if got := refused(t, Options{ImportPath: "example.com/p", Var: "p", Files: []string{one, two}}); !strings.Contains(got, "both named a.go") {
		t.Errorf("refusal = %q", got)
	}
}

func TestSourcesThatAreNoPackageAreRefused(t *testing.T) {
	dir := t.TempDir()
	good := write(t, dir, "a.go", "package p\n")
	for want, files := range map[string][]string{
		"no source":   nil,
		"gone.go":     {good, filepath.Join(dir, "gone.go")},
		"broken.go:3": {good, write(t, dir, "broken.go", "package p\n\nfunc {\n")},
		"a.go declares package p, and b.go declares package q": {good, write(t, dir, "b.go", "package q\n")},
	} {
		if got := refused(t, Options{ImportPath: "example.com/p", Var: "p", Files: files}); !strings.Contains(got, want) {
			t.Errorf("refusal = %q, want one that holds %q", got, want)
		}
	}
}

func TestAnOutputThatCannotBeWrittenIsAnError(t *testing.T) {
	dir := t.TempDir()
	source := write(t, dir, "a.go", "package p\n")
	taken := t.TempDir()
	if err := os.Mkdir(filepath.Join(taken, "a.go"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, out := range map[string]string{"a file stands where the directory goes": source, "a directory stands where a file goes": taken} {
		if err := Rewrite(Options{ImportPath: "example.com/p", Var: "p", Out: out, Files: []string{source}}); err == nil {
			t.Errorf("%s, and the rewrite reports nothing", name)
		}
	}
}

func TestAVarThatIsNoIdentifierIsRefused(t *testing.T) {
	dir := t.TempDir()
	source := write(t, dir, "a.go", "package p\n\nfunc F() {}\n")
	for _, suffix := range []string{"a b", "a-b", ""} {
		if got := refused(t, Options{ImportPath: "example.com/p", Var: suffix, Files: []string{source}}); !strings.Contains(got, "Go identifier") {
			t.Errorf("-var %q: refusal = %q", suffix, got)
		}
	}
	if err := Rewrite(Options{ImportPath: "example.com/p", Var: "p", Out: t.TempDir(), Files: []string{source}}); err != nil {
		t.Errorf("-var p: %v", err)
	}
}

func TestAVarThatNamesAPlatformIsRefused(t *testing.T) {
	dir := t.TempDir()
	source := write(t, dir, "a.go", "package p\n\nfunc F() {}\n")
	for _, suffix := range []string{"linux", "arm64", "lib_windows"} {
		got := refused(t, Options{ImportPath: "example.com/p", Var: suffix, Files: []string{source}})
		if !strings.Contains(got, "build constraint") {
			t.Errorf("-var %q: refusal = %q", suffix, got)
		}
	}
	if err := Rewrite(Options{ImportPath: "example.com/p", Var: "lib_linuxish", Out: t.TempDir(), Files: []string{source}}); err != nil {
		t.Errorf("-var lib_linuxish: %v", err)
	}
}

func TestASourceNamedLikeAGeneratedFileIsRefused(t *testing.T) {
	dir := t.TempDir()
	source := write(t, dir, "legion_rec_p.go", "package p\n")
	if got := refused(t, Options{ImportPath: "example.com/p", Var: "p", Files: []string{source}}); !strings.Contains(got, "legion_rec_p.go") {
		t.Errorf("refusal = %q", got)
	}
}

func TestAPackageWithNoSourceOfItsOwnGetsItsClauseAlone(t *testing.T) {
	dir := t.TempDir()
	inside := write(t, dir, "a.go", "package p\n\nfunc F() {}\n")
	outside := write(t, dir, "a_test.go", "package p_test\n\nfunc G() {}\n")

	out := rewritten(t, Options{ImportPath: "example.com/p", Var: "p", External: true, Files: []string{inside}})
	if got := string(out["legion_rec_p_x_test.go"]); got != "package p\n" {
		t.Errorf("with no external source, legion_rec_p_x_test.go = %q", got)
	}
	if !strings.Contains(string(out["legion_rec_p.go"]), `"example.com/p"`) {
		t.Errorf("legion_rec_p.go registers nothing:\n%s", out["legion_rec_p.go"])
	}

	out = rewritten(t, Options{ImportPath: "example.com/p", Var: "p", External: true, Files: []string{outside}})
	if got := string(out["legion_rec_p.go"]); got != "package p\n" {
		t.Errorf("with no source of its own, legion_rec_p.go = %q", got)
	}
	if !strings.Contains(string(out["legion_rec_p_x_test.go"]), `"example.com/p_test"`) {
		t.Errorf("legion_rec_p_x_test.go registers nothing:\n%s", out["legion_rec_p_x_test.go"])
	}

	if got := refused(t, Options{ImportPath: "example.com/p", Var: "p", Files: []string{outside}}); !strings.Contains(got, "-external") {
		t.Errorf("refusal = %q", got)
	}
}

func TestTwoRunsOfOnePackageShareNothingButTheirPackageClause(t *testing.T) {
	dir := t.TempDir()
	library := write(t, dir, "a.go", "package p\n\nfunc F() {}\n")
	test := write(t, dir, "a_test.go", "package p\n\nfunc G() {}\n")
	first := rewritten(t, Options{ImportPath: "example.com/p", Var: "lib", Files: []string{library}})
	second := rewritten(t, Options{ImportPath: "example.com/p", Var: "test", Files: []string{test}})
	for name := range first {
		if _, both := second[name]; both && name != "a.go" {
			t.Errorf("both runs wrote %s", name)
		}
	}
	if !strings.Contains(string(first["legion_rec_lib.go"]), "var __legionRec_lib ") ||
		!strings.Contains(string(second["legion_rec_test.go"]), "var __legionRec_test ") {
		t.Errorf("the registrations do not hold the names the runs were given:\n%s\n%s", first["legion_rec_lib.go"], second["legion_rec_test.go"])
	}
}
