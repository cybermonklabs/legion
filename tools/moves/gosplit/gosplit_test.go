package gosplit_test

import (
	"bytes"
	"cmp"
	_ "embed"
	"errors"
	"fmt"
	"go/format"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var (
	//go:embed join.go
	joinSource []byte
	//go:embed split.go
	splitSource []byte
	//go:embed testdata/model.go
	model string
	//go:embed testdata/table
	table string
)

// splitBin and joinBin are split.go and join.go, each built once for the package's tests.
var splitBin, joinBin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "gosplit-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	splitBin, err = build(dir, "split.go", splitSource)
	if err == nil {
		joinBin, err = build(dir, "join.go", joinSource)
	}
	code := 1
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
	} else {
		code = m.Run()
	}
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// build builds the program source, named name, in dir as the carry runs a map's programs: from
// the standard library alone, downloading nothing.
func build(dir, name string, source []byte) (string, error) {
	if err := os.WriteFile(filepath.Join(dir, name), source, 0o644); err != nil {
		return "", err
	}
	bin := filepath.Join(dir, strings.TrimSuffix(name, ".go"))
	cmd := exec.Command("go", "build", "-o", bin, name)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off", "GOWORK=off", "GOFLAGS=-trimpath")
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("go build %s: %v\n%s", name, err, out)
	}
	return bin, nil
}

const (
	local  = "example.com/m"
	shared = "pkg/model/model.go"

	wantSkeleton = `// Package model is the file the tests of split.go and join.go split: its table, testdata/table,
// gives each run of its declarations to a part file, or keeps it in the skeleton.
package model

import (
	_ "embed"
	"fmt"
)

// Version comes before the first start, so the skeleton keeps it.
const Version = "1"

//carry:part model_asks.go

//carry:part model_text.go

//carry:part model_asks.go

//carry:part model_tasks.go

// Keep stays in the skeleton: its run is the part "-".
func Keep() string {
	return fmt.Sprint(Version)
}

//carry:part model_tasks.go

//carry:part model_asks.go
`
	wantAsks = `package model

// Ask is one ask.
type Ask struct {
	ID    string
	Title string
}

// The states of an ask.
const (
	AskOpen   = "open"
	AskClosed = "closed"
)

// Describe names an ask through a local variable that has an import's name.
func Describe(a Ask) string {
	fmt := a
	return fmt.ID + ": " + fmt.Title
}

// Close closes an ask.
func Close(a *Ask) {
	a.Title = AskClosed
}
`
	wantText = `package model

import (
	str "strings"
)

// Trimmed is the ask's title, trimmed.
func (a *Ask) Trimmed() string {
	return str.TrimSpace(a.Title)
}
`
	wantTasks = `package model

import (
	"errors"

	"example.org/other"

	"example.com/m/lib"
)

// Task is one task.
type Task struct {
	Name string
}

// ErrNoTask is the error of a missing task.
var ErrNoTask = errors.New("no task")

// Label names a task with the other module's name and the local prefix.
func Label(t Task) string {
	return other.Name() + lib.Prefix + t.Name
}
`
)

// record is one <path> <content> pair of the split protocol.
type record struct{ path, content string }

// outcome is what a program wrote and how it exited.
type outcome struct {
	stdout []byte
	stderr string
	code   int
}

// run runs bin, split.go or join.go, as a map names it, on input, with table as the table in its
// working directory.
func run(t *testing.T, bin, table, shared string, input []byte) outcome {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "table"), []byte(table), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "-local", local, "table", shared)
	cmd.Dir = dir
	cmd.Stdin = bytes.NewReader(input)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	var exit *exec.ExitError
	if err := cmd.Run(); err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	return outcome{stdout: stdout.Bytes(), stderr: stderr.String(), code: cmd.ProcessState.ExitCode()}
}

// splitOf is the records split.go writes for src, by table.
func splitOf(t *testing.T, table, shared, src string) []record {
	t.Helper()
	o := run(t, splitBin, table, shared, []byte(src))
	if o.code != 0 || len(o.stdout) == 0 || o.stdout[len(o.stdout)-1] != 0 {
		t.Fatalf("split.go exited %d and wrote %q:\n%s", o.code, o.stdout, o.stderr)
	}
	fields := strings.Split(string(o.stdout[:len(o.stdout)-1]), "\x00")
	if len(fields)%2 != 0 {
		t.Fatalf("split.go wrote an odd number of fields: %q", o.stdout)
	}
	var records []record
	for i := 0; i < len(fields); i += 2 {
		records = append(records, record{fields[i], fields[i+1]})
	}
	return records
}

func encode(records []record) []byte {
	var b bytes.Buffer
	for _, r := range records {
		fmt.Fprintf(&b, "%s\x00%s\x00", r.path, r.content)
	}
	return b.Bytes()
}

// start is an entry's path and the line of the joined file at which it starts.
type start struct {
	path string
	line int
}

// joinOf is the file join.go writes for records, by table, and the start of each entry.
func joinOf(t *testing.T, table, shared string, records []record) (string, []start) {
	t.Helper()
	o := run(t, joinBin, table, shared, encode(records))
	if o.code != 0 || len(o.stdout) == 0 || o.stdout[len(o.stdout)-1] != 0 {
		t.Fatalf("join.go exited %d and wrote %q:\n%s", o.code, o.stdout, o.stderr)
	}
	fields := strings.Split(string(o.stdout[:len(o.stdout)-1]), "\x00")
	if len(fields)%2 != 1 {
		t.Fatalf("join.go wrote an even number of fields: %q", o.stdout)
	}
	var starts []start
	for i := 1; i < len(fields); i += 2 {
		n, err := strconv.Atoi(fields[i+1])
		if err != nil {
			t.Fatalf("join.go wrote start %q for %s", fields[i+1], fields[i])
		}
		starts = append(starts, start{fields[i], n})
	}
	return fields[0], starts
}

// lineOf is the 1-based line of src that starts with prefix.
func lineOf(t *testing.T, src, prefix string) int {
	t.Helper()
	for i, l := range strings.Split(src, "\n") {
		if strings.HasPrefix(l, prefix) {
			return i + 1
		}
	}
	t.Fatalf("no line starts with %q", prefix)
	return 0
}

// vet writes files into a module, example.com/m, beside a package lib of it and the module
// example.org/other it replaces with a directory of its own, and runs go vet on every package, so
// files compile together, with no download.
func vet(t *testing.T, files map[string]string) {
	t.Helper()
	dir := t.TempDir()
	all := map[string]string{
		"go.mod":         "module example.com/m\n\ngo 1.27\n\nrequire example.org/other v0.0.0\n\nreplace example.org/other => ./other\n",
		"lib/lib.go":     "package lib\n\nconst Prefix = \"lib: \"\n",
		"other/go.mod":   "module example.org/other\n\ngo 1.27\n",
		"other/other.go": "package other\n\nfunc Name() string { return \"other\" }\n",
	}
	for p, content := range files {
		all[p] = content
	}
	for p, content := range all {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("go", "vet", "./...")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOPROXY=off", "GOSUMDB=off", "GOWORK=off", "GOTOOLCHAIN=local")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go vet of %v: %v\n%s", slices.Sorted(maps.Keys(files)), err, out)
	}
}

// split.go splits the fixture into its parts beside it and a skeleton, each a gofmt-clean Go
// file, which compile together as the fixture's package; join.go joins them back into the
// fixture's bytes; and the skeleton split again is the skeleton alone.
func TestSplitAndJoin(t *testing.T) {
	records := splitOf(t, table, shared, model)
	want := []record{
		{"pkg/model/model_asks.go", wantAsks},
		{"pkg/model/model_text.go", wantText},
		{"pkg/model/model_tasks.go", wantTasks},
		{shared, wantSkeleton},
	}
	if !slices.Equal(records, want) {
		t.Fatalf("split.go wrote\n%q\nwant\n%q", records, want)
	}

	whole, starts := joinOf(t, table, shared, records)
	if whole != model {
		t.Fatalf("join.go wrote\n%s\nwant the fixture\n%s", whole, model)
	}
	wantStarts := []start{
		{"pkg/model/model_asks.go", lineOf(t, model, "// Ask is one ask.")},
		{"pkg/model/model_text.go", lineOf(t, model, "// Trimmed is")},
		{"pkg/model/model_tasks.go", lineOf(t, model, "// Task is one task.")},
	}
	if !slices.Equal(starts, wantStarts) {
		t.Fatalf("join.go names the starts %v, want %v", starts, wantStarts)
	}

	if again := splitOf(t, table, shared, wantSkeleton); !slices.Equal(again, []record{{shared, wantSkeleton}}) {
		t.Fatalf("the skeleton split again gives\n%q\nwant the skeleton alone", again)
	}
	if whole, starts := joinOf(t, table, shared, []record{{shared, model}}); whole != model || len(starts) != 0 {
		t.Fatalf("join.go of the unsplit file alone wrote\n%s\n%v\nwant the file and no start", whole, starts)
	}

	files := map[string]string{}
	for _, r := range records {
		if _, err := parser.ParseFile(token.NewFileSet(), r.path, r.content, parser.ParseComments); err != nil {
			t.Fatalf("%s does not parse: %v", r.path, err)
		}
		if formatted, err := format.Source([]byte(r.content)); err != nil || string(formatted) != r.content {
			t.Fatalf("%s is not gofmt-clean (%v):\n%s", r.path, err, formatted)
		}
		files[r.path] = r.content
	}
	vet(t, files)
}

// A Go file whose last line has no newline joins back to its own bytes: the skeleton's
// //carry:part line in place of the last run has no newline either.
func TestSplitAndJoinAFileWithNoFinalNewline(t *testing.T) {
	src := "package model\n\n// A is a.\nfunc A() {}\n\n// B is b.\nfunc B() {}"
	records := splitOf(t, "a.go A\nb.go B\n", shared, src)
	want := []record{
		{"pkg/model/a.go", "package model\n\n// A is a.\nfunc A() {}\n"},
		{"pkg/model/b.go", "package model\n\n// B is b.\nfunc B() {}\n"},
		{shared, "package model\n\n//carry:part a.go\n\n//carry:part b.go"},
	}
	if !slices.Equal(records, want) {
		t.Fatalf("split.go wrote\n%q\nwant\n%q", records, want)
	}
	if whole, _ := joinOf(t, "a.go A\nb.go B\n", shared, records); whole != src {
		t.Fatalf("join.go wrote %q, want %q", whole, src)
	}
}

// split.go refuses, exiting 1, a file or a table it cannot split into parts that compile and
// join back, naming every problem.
func TestSplitRefuses(t *testing.T) {
	const small = "package model\n\nimport (\n\t\"fmt\"\n)\n\n// A is a.\nfunc A() { fmt.Println() }\n\n// B is b.\nfunc B() {}\n"
	group := "package model\n\n// The letters.\nconst (\n\tX = 1\n\tY = 2\n)\n\n// Z is z.\nvar Z = 3\n"
	for _, tc := range []struct {
		name, shared, src, table string
		says                     []string
	}{
		{name: "input that is no whole Go file", src: "package model\n\nfunc {\n", table: "a.go A",
			says: []string{"pkg/model/model.go is no whole Go file: pkg/model/model.go:3:6: expected 'IDENT'"}},
		{name: "a NUL byte", src: small + "\x00", table: "a.go A", says: []string{fmt.Sprintf("pkg/model/model.go: a NUL byte at offset %d", len(small))}},
		{name: "a build constraint", src: "//go:build linux\n\n" + small, table: "a.go A",
			says: []string{"pkg/model/model.go:1: a build constraint"}},
		{name: "a file name only some systems build", shared: "pkg/model/model_linux.go", src: small, table: "a.go A",
			says: []string{"pkg/model/model_linux.go: a file name only some systems build"}},
		{name: "cgo", src: "package model\n\nimport (\n\t\"C\"\n)\n\n// A is a.\nfunc A() {}\n", table: "a.go A",
			says: []string{"pkg/model/model.go:4: cgo"}},
		{name: "a dot import", src: "package model\n\nimport (\n\t. \"fmt\"\n)\n\n// A is a.\nfunc A() { Println() }\n", table: "a.go A",
			says: []string{"pkg/model/model.go:4: a dot import"}},
		{name: "imports out of order", src: "package model\n\nimport (\n\t\"os\"\n\t\"fmt\"\n)\n\nvar _ = fmt.Sprint(os.Args)\n", table: "a.go A",
			says: []string{`pkg/model/model.go: the import declaration is not the canonical one (-local "example.com/m"): line 4 holds "\t\"os\"", and the canonical form holds "\t\"fmt\"" there`}},
		{name: "an import with no parentheses", src: "package model\n\nimport \"fmt\"\n\nvar _ = fmt.Sprint()\n", table: "a.go A",
			says: []string{`line 3 holds "import \"fmt\"", and the canonical form holds "import (" there`}},
		{name: "a local import in the group of the others", src: "package model\n\nimport (\n\t\"fmt\"\n\n\t\"example.com/m/lib\"\n\t\"example.org/other\"\n)\n", table: "a.go A",
			says: []string{`line 6 holds "\t\"example.com/m/lib\"", and the canonical form holds "\t\"example.org/other\"" there`}},
		{name: "a comment in the import declaration", src: "package model\n\nimport (\n\t// fmt prints.\n\t\"fmt\"\n)\n\nvar _ = fmt.Sprint()\n", table: "a.go A",
			says: []string{`line 4 holds "\t// fmt prints.", and the canonical form holds "\t\"fmt\"" there`}},
		{name: "a table line that is not two fields", src: small, table: "a.go\na.go A b",
			says: []string{`table line 1: "a.go" is not <part file name> <start declaration>`, `table line 2: "a.go A b" is not`}},
		{name: "a start of two table lines", src: small, table: "a.go A\nb.go A",
			says: []string{"table line 2: start A again, first at table line 1"}},
		{name: "two starts of one group", src: group, table: "a.go X\nb.go Y",
			says: []string{"table line 2: start Y names the declaration at line 4, which start X of table line 1 names"}},
		{name: "a start that names two declarations", src: "package model\n\nfunc init() {}\n\nfunc init() {}\n", table: "a.go init",
			says: []string{"table line 1: start init names 2 declarations, at lines 3, 5"}},
		{name: "part file names", src: small, table: "a/b.go A\nb.txt B\n_c.go A\nd_linux.go B\ne_test.go A\nmodel.go B",
			says: []string{
				"table line 1: part a/b.go is no Go file name of the shared file's directory",
				"table line 2: part b.txt is no Go file name of the shared file's directory",
				"table line 3: part _c.go is a file name that go build leaves out, or builds only for some systems",
				"table line 4: part d_linux.go is a file name that go build leaves out, or builds only for some systems",
				"table line 5: part e_test.go is a test file's name, and the shared file is none",
				"table line 6: part model.go is the shared file's own name",
			}},
		{name: "a run with no blank line before it", src: "package model\n\nvar a = 1\nvar b = 2\n", table: "p.go b",
			says: []string{"pkg/model/model.go:4: a run that follows line 3 with no blank line between"}},
		{name: "a run after a part's with no blank line before it", src: "package model\n\n// A is a.\nvar a = 1\nvar b = 2\n", table: "p.go a\n- b",
			says: []string{"pkg/model/model.go:5: a run that follows line 4 with no blank line between"}},
		{name: "a //carry:part line in a file it splits", src: small + "\n//carry:part c.go\n", table: "a.go A",
			says: []string{"pkg/model/model.go:13: a //carry:part line"}},
		{name: "every problem at once", src: "//go:build linux\n\npackage model\n\nimport (\n\t. \"fmt\"\n)\n\n// A is a.\nfunc A() { Println() }\n", table: "a.go A\nb.go A",
			says: []string{"pkg/model/model.go:1: a build constraint", "pkg/model/model.go:6: a dot import", "table line 2: start A again"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := cmp.Or(tc.shared, shared)
			o := run(t, splitBin, tc.table, p, []byte(tc.src))
			if o.code != 1 || len(o.stdout) != 0 {
				t.Fatalf("split.go exited %d and wrote %q, want exit 1 and nothing:\n%s", o.code, o.stdout, o.stderr)
			}
			for _, says := range tc.says {
				if !strings.Contains(o.stderr, says) {
					t.Fatalf("split.go's standard error does not say %q:\n%s", says, o.stderr)
				}
			}
		})
	}
}

// join.go fails, exiting 1 and naming why, a split whose parts it cannot put back in their
// places: the carry then merges the map's files one by one.
func TestJoinFails(t *testing.T) {
	split := splitOf(t, table, shared, model)
	edit := func(p string, change func(string) string) []record {
		out := slices.Clone(split)
		for i, r := range out {
			if r.path == p {
				out[i].content = change(r.content)
			}
		}
		return out
	}
	replace := func(old, new string) func(string) string {
		return func(s string) string {
			if !strings.Contains(s, old) {
				t.Fatalf("%q holds no %q", s, old)
			}
			return strings.Replace(s, old, new, 1)
		}
	}
	text, asks, tasks := "pkg/model/model_text.go", "pkg/model/model_asks.go", "pkg/model/model_tasks.go"
	for _, tc := range []struct {
		name    string
		records []record
		says    string
	}{
		{name: "a part whose header is not the form", records: edit(text, replace("package model\n\n", "package model\n")),
			says: "part pkg/model/model_text.go: line 2 is not the blank line after its package clause"},
		{name: "a part of another package", records: edit(text, replace("package model\n", "package other\n")),
			says: `part pkg/model/model_text.go: line 1 is not "package model"`},
		{name: "a part whose import declaration is not the canonical one", records: edit(tasks, replace("\t\"errors\"\n\n", "\t\"errors\"\n")),
			says: `part pkg/model/model_tasks.go: the import declaration is not the canonical one (-local "example.com/m"): line 5 holds "\t\"example.org/other\"", and the canonical form holds "" there`},
		{name: "a part with no blank line after its import declaration", records: edit(text, replace(")\n\n", ")\n")),
			says: "part pkg/model/model_text.go: line 6 is not the blank line after its import declaration"},
		{name: "a part whose runs do not match its places", records: edit(asks, func(s string) string {
			return s[:strings.Index(s, "\n// Close closes")]
		}), says: "part pkg/model/model_asks.go holds 2 runs, and the skeleton 3 //carry:part lines for it"},
		{name: "lines before a part's first run", records: edit(text, replace("// Trimmed", "var extra = 1\n\n// Trimmed")),
			says: "part pkg/model/model_text.go: lines 7-8 come before its first run, at line 9"},
		{name: "a place of a part the split does not hold", records: slices.DeleteFunc(slices.Clone(split), func(r record) bool { return r.path == text }),
			says: "skeleton line 15 names part model_text.go, which the split does not hold"},
		{name: "an entry the skeleton has no place for", records: slices.Insert(slices.Clone(split), 0, record{"pkg/model/model_extra.go", "package model\n\n"}),
			says: "part pkg/model/model_extra.go: no //carry:part line of the skeleton names it"},
		{name: "an entry outside the shared file's directory", records: slices.Insert(slices.Clone(split), 0, record{"pkg/other/model_extra.go", "package model\n"}),
			says: "entry pkg/other/model_extra.go is not in pkg/model, the shared file's directory"},
		{name: "a skeleton whose import declaration is not the canonical one", records: edit(shared, replace("\t_ \"embed\"\n\t\"fmt\"\n", "\t\"fmt\"\n\t_ \"embed\"\n")),
			says: `the skeleton pkg/model/model.go: the import declaration is not the canonical one (-local "example.com/m"): line 6 holds "\t\"fmt\"", and the canonical form holds "\t_ \"embed\"" there`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := run(t, joinBin, table, shared, encode(tc.records))
			if o.code != 1 || len(o.stdout) != 0 {
				t.Fatalf("join.go exited %d and wrote %q, want exit 1 and nothing:\n%s", o.code, o.stdout, o.stderr)
			}
			if !strings.Contains(o.stderr, tc.says) {
				t.Fatalf("join.go's standard error does not say %q:\n%s", tc.says, o.stderr)
			}
		})
	}
}
