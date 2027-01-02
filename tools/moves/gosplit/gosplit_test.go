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
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/testwait"
	"github.com/cybermonklabs/legion/tools/moves/internal/testrepo"
)

var (
	//go:embed common.go
	commonSource []byte
	//go:embed join.go
	joinSource []byte
	//go:embed split.go
	splitSource []byte
	//go:embed testdata/model.go
	model string
	//go:embed testdata/table
	table string
	//go:embed testdata/blocks.go
	blocks string
	//go:embed testdata/blocks.table
	blocksTable string
)

var splitBin, joinBin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "gosplit-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	err = os.WriteFile(filepath.Join(dir, "common.go"), commonSource, 0o644)
	if err == nil {
		splitBin, err = build(dir, "split.go", splitSource)
	}
	if err == nil {
		joinBin, err = build(dir, "join.go", joinSource)
	}
	code := 1
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
	} else {
		code = testwait.Run(m)
	}
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func build(dir, name string, source []byte) (string, error) {
	if err := os.WriteFile(filepath.Join(dir, name), source, 0o644); err != nil {
		return "", err
	}
	bin := filepath.Join(dir, strings.TrimSuffix(name, ".go"))
	cmd := exec.Command("go", "build", "-o", bin, name, "common.go")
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

	everyTable = `- Version
model_asks.go Ask
model_text.go Ask.Trimmed
model_asks.go AskOpen
model_asks.go AskClosed
model_asks.go Describe
model_tasks.go Task
model_tasks.go ErrNoTask
- Keep
model_tasks.go Label
model_asks.go Close
`

	blocksSkeleton = `// Package model is the file the block tests of split.go and join.go split: its table,
// testdata/blocks.table, cuts a var block and a const block between parts, and gives another
// const block whole to one part.
package model

import (
	"errors"
	"fmt"
)

// Version comes before the first start, so the skeleton keeps it.
const Version = "1"

// The refusals of the package, which three parts and the skeleton share.
var (
	//carry:part model_asks.go
	//carry:part model_tasks.go

	//carry:part model_notes.go
	ErrUnknown = errors.New("unknown")
	//carry:part model_asks.go
)

//carry:part model_tasks.go

// The limits of a note and of an ask, which two parts share.
const (
//carry:part model_notes.go
//carry:part model_asks.go
)

// Describe names a task's kind.
func Describe(kind string) string {
	return fmt.Sprint("task ", kind)
}
`
	blocksAsks = `package model

import (
	"errors"
)

var (
	// ErrAskMissing is an ask no row holds.
	ErrAskMissing = errors.New("ask missing")
	ErrAskClosed  = errors.New("ask closed") // a closed ask takes no answer
)

var (
	ErrAskStale = errors.New("ask stale")
)

const (
	AskMax = 200
)
`
	blocksTasks = `package model

import (
	"errors"
	"fmt"
)

var (
	ErrTask     = errors.New("task")
	ErrTaskLate = fmt.Errorf("%w: late", ErrTask) // past its due date
)

// The kinds of a task, which its part holds whole.
const (
	TaskOpen = "open"
	TaskDone = "done"
)
`
	blocksNotes = `package model

import (
	"errors"
)

var (
	// ErrNoteEmpty is a note with no text.
	ErrNoteEmpty      = errors.New("note empty")
	ErrNoteTooLongNow = errors.New("note too long")
)

const (
	NoteMax = 4000
)
`
)

type record struct{ path, content string }

type outcome struct {
	stdout []byte
	stderr string
	code   int
}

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

type start struct {
	path string
	line int
}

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
	testrepo.GoBuildVet(t, dir)
}

func compiles(t *testing.T, records []record) {
	t.Helper()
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

func TestSplitAndJoin(t *testing.T) {
	want := []record{
		{"pkg/model/model_asks.go", wantAsks},
		{"pkg/model/model_text.go", wantText},
		{"pkg/model/model_tasks.go", wantTasks},
		{shared, wantSkeleton},
	}
	wantStarts := []start{
		{"pkg/model/model_asks.go", lineOf(t, model, "// Ask is one ask.")},
		{"pkg/model/model_asks.go", lineOf(t, model, "// The states of an ask.")},
		{"pkg/model/model_asks.go", lineOf(t, model, "// Close closes")},
		{"pkg/model/model_text.go", lineOf(t, model, "// Trimmed is")},
		{"pkg/model/model_tasks.go", lineOf(t, model, "// Task is one task.")},
		{"pkg/model/model_tasks.go", lineOf(t, model, "// Label names")},
	}
	for _, tab := range []string{table, everyTable} {
		records := splitOf(t, tab, shared, model)
		if !slices.Equal(records, want) {
			t.Fatalf("split.go wrote, by the table\n%s\n%q\nwant\n%q", tab, records, want)
		}
		whole, starts := joinOf(t, tab, shared, records)
		if whole != model {
			t.Fatalf("join.go wrote, by the table\n%s\n%s\nwant the fixture\n%s", tab, whole, model)
		}
		if !slices.Equal(starts, wantStarts) {
			t.Fatalf("join.go names the starts %v by the table\n%s\nwant %v", starts, tab, wantStarts)
		}
	}

	if again := splitOf(t, table, shared, wantSkeleton); !slices.Equal(again, []record{{shared, wantSkeleton}}) {
		t.Fatalf("the skeleton split again gives\n%q\nwant the skeleton alone", again)
	}
	if whole, starts := joinOf(t, table, shared, []record{{shared, model}}); whole != model || len(starts) != 0 {
		t.Fatalf("join.go of the unsplit file alone wrote\n%s\n%v\nwant the file and no start", whole, starts)
	}

	compiles(t, want)
}

func TestEachPartKeepsTheBuildConstraintOfItsFile(t *testing.T) {
	const constraint = "//go:build !plan9 && !js\n\n"
	src := constraint + model
	var want []record
	for _, r := range splitOf(t, table, shared, model) {
		want = append(want, record{r.path, constraint + r.content})
	}
	records := splitOf(t, table, shared, src)
	if !slices.Equal(records, want) {
		t.Fatalf("split.go wrote\n%q\nwant\n%q", records, want)
	}
	if whole, _ := joinOf(t, table, shared, records); whole != src {
		t.Fatalf("join.go wrote\n%s\nwant the fixture\n%s", whole, src)
	}
}

func TestSplitAndJoinBlocks(t *testing.T) {
	asks, tasks, notes := "pkg/model/model_asks.go", "pkg/model/model_tasks.go", "pkg/model/model_notes.go"
	records := splitOf(t, blocksTable, shared, blocks)
	want := []record{{asks, blocksAsks}, {tasks, blocksTasks}, {notes, blocksNotes}, {shared, blocksSkeleton}}
	if !slices.Equal(records, want) {
		t.Fatalf("split.go wrote\n%q\nwant\n%q", records, want)
	}
	whole, starts := joinOf(t, blocksTable, shared, records)
	wantStarts := []start{
		{asks, lineOf(t, blocks, "\t// ErrAskMissing is")}, {asks, lineOf(t, blocks, "\tErrAskStale")}, {asks, lineOf(t, blocks, "\tAskMax")},
		{tasks, lineOf(t, blocks, "\tErrTask ")}, {tasks, lineOf(t, blocks, "// The kinds of a task")},
		{notes, lineOf(t, blocks, "\t// ErrNoteEmpty is")}, {notes, lineOf(t, blocks, "\tNoteMax")},
	}
	if whole != blocks || !slices.Equal(starts, wantStarts) {
		t.Fatalf("join.go wrote\n%s\nand the starts %v, want the fixture and %v", whole, starts, wantStarts)
	}
	if again := splitOf(t, blocksTable, shared, blocksSkeleton); !slices.Equal(again, []record{{shared, blocksSkeleton}}) {
		t.Fatalf("the skeleton split again gives\n%q\nwant the skeleton alone", again)
	}
	compiles(t, records)
}

func TestASpecAddedInACutBlockChangesOnlyItsPart(t *testing.T) {
	added, err := format.Source([]byte(strings.Replace(blocks, "// past its due date\n", "// past its due date\n\tErrTaskOverdueForLong = errors.New(\"task overdue\")\n", 1)))
	if err != nil {
		t.Fatal(err)
	}
	copied := string(added)
	if strings.Contains(copied, "\tErrAskClosed  = ") {
		t.Fatalf("gofmt did not realign the block for the added spec:\n%s", copied)
	}
	tasks := `package model

import (
	"errors"
	"fmt"
)

var (
	ErrTask               = errors.New("task")
	ErrTaskLate           = fmt.Errorf("%w: late", ErrTask) // past its due date
	ErrTaskOverdueForLong = errors.New("task overdue")
)

// The kinds of a task, which its part holds whole.
const (
	TaskOpen = "open"
	TaskDone = "done"
)
`
	want := []record{{"pkg/model/model_asks.go", blocksAsks}, {"pkg/model/model_tasks.go", tasks}, {"pkg/model/model_notes.go", blocksNotes}, {shared, blocksSkeleton}}
	records := splitOf(t, blocksTable, shared, copied)
	if !slices.Equal(records, want) {
		t.Fatalf("split.go wrote\n%q\nwant\n%q", records, want)
	}
	if whole, _ := joinOf(t, blocksTable, shared, records); whole != copied {
		t.Fatalf("join.go wrote\n%s\nwant the copy\n%s", whole, copied)
	}
}

func splitsAndJoins(t *testing.T, tab, src string, want []record, starts []start) {
	t.Helper()
	records := splitOf(t, tab, shared, src)
	if !slices.Equal(records, want) {
		t.Fatalf("split.go wrote\n%q\nwant\n%q", records, want)
	}
	for _, r := range records {
		if formatted, err := format.Source([]byte(r.content)); err != nil || string(formatted) != r.content {
			t.Fatalf("go/format changes %s (%v):\n%s", r.path, err, formatted)
		}
	}
	if whole, got := joinOf(t, tab, shared, records); whole != src || !slices.Equal(got, starts) {
		t.Fatalf("join.go wrote\n%s\nand the starts %v, want\n%s\nand %v", whole, got, src, starts)
	}
}

func TestACommentAloneInABlockGoesWithTheSpecBelow(t *testing.T) {
	const src = "package model\n\n// The codes.\nvar (\n\t//line codes.y:1\n\n\tA = 1\n\tB = 2\n\n" +
		"\t// The codes of the second part, which stand apart.\n\n\t// C is c.\n\tC = 3\n\tD = 4\n)\n"
	splitsAndJoins(t, "a.go A\nb.go C\n", src, []record{
		{"pkg/model/a.go", "package model\n\nvar (\n\t//line codes.y:1\n\n\tA = 1\n\tB = 2\n)\n"},
		{"pkg/model/b.go", "package model\n\nvar (\n\t// The codes of the second part, which stand apart.\n\n\t// C is c.\n\tC = 3\n\tD = 4\n)\n"},
		{shared, "package model\n\n// The codes.\nvar (\n//carry:part a.go\n\n//carry:part b.go\n)\n"},
	}, []start{{"pkg/model/a.go", 5}, {"pkg/model/b.go", 10}})
}

func TestACommentThatStartsBesideTheParenthesisStaysThere(t *testing.T) {
	const src = "package model\n\nvar ( /* The codes\n\tof two parts. */ // They stand alone.\n\tA = 1\n\tB = 2\n)\n"
	splitsAndJoins(t, "a.go A\nb.go B\n", src, []record{
		{"pkg/model/a.go", "package model\n\nvar (\n\tA = 1\n)\n"},
		{"pkg/model/b.go", "package model\n\nvar (\n\tB = 2\n)\n"},
		{shared, "package model\n\nvar ( /* The codes\nof two parts. */ // They stand alone.\n//carry:part a.go\n//carry:part b.go\n)\n"},
	}, []start{{"pkg/model/a.go", 5}, {"pkg/model/b.go", 6}})
}

func TestTheSkeletonKeepsADeclarationBesideTheCommentOfItsParenthesis(t *testing.T) {
	const src = "package model\n\nvar ( /* The codes\n\tof two parts. */A = 1\n\tB                 = 2\n)\n"
	splitsAndJoins(t, "- A\nb.go B\n", src, []record{
		{"pkg/model/b.go", "package model\n\nvar (\n\tB = 2\n)\n"},
		{shared, "package model\n\nvar ( /* The codes\n\tof two parts. */A = 1\n\t//carry:part b.go\n)\n"},
	}, []start{{"pkg/model/b.go", 5}})
}

func TestAnImportOfTwoFilesKeepsItsCommentsOnce(t *testing.T) {
	const (
		imports = "package model\n\nimport (\n\t\"fmt\"     /* Prints. */   // A is one.\n\t\"strings\" /* Trims it. */ // Keep is one.\n)\n\n" +
			"// Keep stays in the skeleton.\nfunc Keep() string { return strings.TrimSpace(fmt.Sprint(1)) }\n\n"
		run = "// A is a.\nfunc A() { fmt.Println() }\n"
	)
	splitsAndJoins(t, "a.go A\n", imports+run, []record{
		{"pkg/model/a.go", "package model\n\nimport (\n\t\"fmt\" /* Prints. */ // A is one.\n)\n\n" + run},
		{shared, imports + "//carry:part a.go\n"},
	}, []start{{"pkg/model/a.go", 11}})
}

func TestARunEndsAtItsBlock(t *testing.T) {
	const src = "package model\n\n// The first codes.\nvar (\n\tA = 1\n\tB = 2\n)\n\n" +
		"// The second codes.\nvar (\n\tC = 3\n\tD = 4\n)\n\n// E is e.\nfunc E() {}\n"
	splitsAndJoins(t, "a.go A\nb.go B\nb.go C\na.go D\na.go E\n", src, []record{
		{"pkg/model/a.go", "package model\n\nvar (\n\tA = 1\n)\n\nvar (\n\tD = 4\n)\n\n// E is e.\nfunc E() {}\n"},
		{"pkg/model/b.go", "package model\n\nvar (\n\tB = 2\n)\n\nvar (\n\tC = 3\n)\n"},
		{shared, "package model\n\n// The first codes.\nvar (\n//carry:part a.go\n//carry:part b.go\n)\n\n" +
			"// The second codes.\nvar (\n//carry:part b.go\n//carry:part a.go\n)\n\n//carry:part a.go\n"},
	}, []start{{"pkg/model/a.go", 5}, {"pkg/model/a.go", 12}, {"pkg/model/a.go", 15}, {"pkg/model/b.go", 6}, {"pkg/model/b.go", 11}})
}

func TestGofmtLeavesEachPlaceWhereItIs(t *testing.T) {
	const src = "package model\n\n// The codes.\nvar (\n\tA = 1\n\t// B is b, which the skeleton keeps.\n\tB = 2\n)\n\n" +
		"// F is f.\nfunc F() {}\n\n// G is g, which the skeleton keeps.\nfunc G() {}\n"
	splitsAndJoins(t, "a.go A\n- B\na.go F\n- G\n", src, []record{
		{"pkg/model/a.go", "package model\n\nvar (\n\tA = 1\n)\n\n// F is f.\nfunc F() {}\n"},
		{shared, "package model\n\n// The codes.\nvar (\n\t//carry:part a.go\n\t// B is b, which the skeleton keeps.\n\tB = 2\n)\n\n" +
			"//carry:part a.go\n\n// G is g, which the skeleton keeps.\nfunc G() {}\n"},
	}, []start{{"pkg/model/a.go", 5}, {"pkg/model/a.go", 10}})
}

func TestDoclessWholeBlocksBesideCutRuns(t *testing.T) {
	const (
		src = "package model\n\n// The codes.\nvar (\n\tA = 1\n\tB = 2\n)\n\n" +
			"var (\n\tC = 3\n\tD = 4\n)\n\nvar (\n\tE = 5\n)\n"
		tab = "a.go A\nb.go B\na.go C\na.go D\nb.go E\n"
	)
	splitsAndJoins(t, tab, src, []record{
		{"pkg/model/a.go", "package model\n\nvar (\n\tA = 1\n)\n\nvar (\n\tC = 3\n\tD = 4\n)\n"},
		{"pkg/model/b.go", "package model\n\nvar (\n\tB = 2\n)\n\nvar (\n\tE = 5\n)\n"},
		{shared, "package model\n\n// The codes.\nvar (\n//carry:part a.go\n//carry:part b.go\n)\n\n" +
			"var (\n//carry:part a.go\n)\n\nvar (\n//carry:part b.go\n)\n"},
	}, []start{{"pkg/model/a.go", 5}, {"pkg/model/a.go", 10}, {"pkg/model/b.go", 6}, {"pkg/model/b.go", 15}})
}

func TestDoclessWholeConstKeepsIota(t *testing.T) {
	const src = "package model\n\nconst (\n\tA = 1\n\tB = 2\n)\n\nconst (\n\tC = iota\n\tD\n)\n"
	splitsAndJoins(t, "a.go A\nb.go B\na.go C\n", src, []record{
		{"pkg/model/a.go", "package model\n\nconst (\n\tA = 1\n)\n\nconst (\n\tC = iota\n\tD\n)\n"},
		{"pkg/model/b.go", "package model\n\nconst (\n\tB = 2\n)\n"},
		{shared, "package model\n\nconst (\n//carry:part a.go\n//carry:part b.go\n)\n\nconst (\n//carry:part a.go\n)\n"},
	}, []start{{"pkg/model/a.go", 4}, {"pkg/model/a.go", 9}, {"pkg/model/b.go", 5}})
}

func TestAnEmptyBlockBesideACutRun(t *testing.T) {
	const src = "package model\n\nvar (\n\tA = 1\n\tB = 2\n)\n\nvar ()\n\n// F is f.\nfunc F() {}\n"
	splitsAndJoins(t, "a.go A\nb.go B\n", src, []record{
		{"pkg/model/a.go", "package model\n\nvar (\n\tA = 1\n)\n"},
		{"pkg/model/b.go", "package model\n\nvar (\n\tB = 2\n)\n\nvar ()\n\n// F is f.\nfunc F() {}\n"},
		{shared, "package model\n\nvar (\n//carry:part a.go\n//carry:part b.go\n)\n\n//carry:part b.go\n"},
	}, []start{{"pkg/model/a.go", 4}, {"pkg/model/b.go", 5}, {"pkg/model/b.go", 8}})
}

func TestDoclessWholeBlockTakesItsImports(t *testing.T) {
	const src = "package model\n\nimport (\n\t\"fmt\"\n)\n\nvar (\n\tA = 1\n\tB = 2\n)\n\nvar (\n\tC = fmt.Sprint(A)\n)\n"
	splitsAndJoins(t, "a.go A\nb.go B\na.go C\n", src, []record{
		{"pkg/model/a.go", "package model\n\nimport (\n\t\"fmt\"\n)\n\nvar (\n\tA = 1\n)\n\nvar (\n\tC = fmt.Sprint(A)\n)\n"},
		{"pkg/model/b.go", "package model\n\nvar (\n\tB = 2\n)\n"},
		{shared, "package model\n\nvar (\n//carry:part a.go\n//carry:part b.go\n)\n\nvar (\n//carry:part a.go\n)\n"},
	}, []start{{"pkg/model/a.go", 8}, {"pkg/model/a.go", 13}, {"pkg/model/b.go", 9}})
}

func TestAdjacentStartsOfOnePartAreOneRun(t *testing.T) {
	const (
		src      = "package model\n\n// A is a.\nfunc A() {}\n\n// B is b.\nvar b = 2\nvar c = 1\n\n// D is d.\nfunc D() {}\n"
		adjacent = "a.go A\na.go b\na.go c\nd.go D\n"
	)
	records := splitOf(t, adjacent, shared, src)
	want := []record{
		{"pkg/model/a.go", "package model\n\n// A is a.\nfunc A() {}\n\n// B is b.\nvar b = 2\nvar c = 1\n"},
		{"pkg/model/d.go", "package model\n\n// D is d.\nfunc D() {}\n"},
		{shared, "package model\n\n//carry:part a.go\n\n//carry:part d.go\n"},
	}
	if !slices.Equal(records, want) {
		t.Fatalf("split.go wrote\n%q\nwant\n%q", records, want)
	}
	whole, starts := joinOf(t, adjacent, shared, records)
	if wantStarts := []start{{"pkg/model/a.go", 3}, {"pkg/model/d.go", 10}}; whole != src || !slices.Equal(starts, wantStarts) {
		t.Fatalf("join.go wrote %q and the starts %v, want %q and %v", whole, starts, src, wantStarts)
	}
}

func TestARenamedDeclarationMovesAlone(t *testing.T) {
	asks, text, tasks := "pkg/model/model_asks.go", "pkg/model/model_text.go", "pkg/model/model_tasks.go"
	renamed := strings.NewReplacer("// Task is one task.\ntype Task struct", "// Job is one job.\ntype Job struct", "Label(t Task)", "Label(t Job)").Replace(model)
	for _, tc := range []struct {
		name, src string
		want      []record
		starts    []string
	}{
		{
			name: "in the middle of a run",
			src:  strings.ReplaceAll(model, "Describe", "Explain"),
			want: []record{{asks, strings.ReplaceAll(wantAsks, "Describe", "Explain")}, {text, wantText}, {tasks, wantTasks}, {shared, wantSkeleton}},
			starts: []string{
				asks, "// Ask is one ask.", asks, "// The states of an ask.", asks, "// Close closes",
				text, "// Trimmed is", tasks, "// Task is one task.", tasks, "// Label names",
			},
		},
		{
			name: "at the start of a run",
			src:  renamed,
			want: []record{
				{asks, strings.Replace(wantAsks, "\n// Close closes", "\n// Job is one job.\ntype Job struct {\n\tName string\n}\n\n// Close closes", 1)},
				{text, wantText},
				{tasks, strings.NewReplacer("// Task is one task.\ntype Task struct {\n\tName string\n}\n\n", "", "Label(t Task)", "Label(t Job)").Replace(wantTasks)},
				{shared, wantSkeleton},
			},
			starts: []string{
				asks, "// Ask is one ask.", asks, "// The states of an ask.", asks, "// Close closes",
				text, "// Trimmed is", tasks, "// ErrNoTask is", tasks, "// Label names",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			records := splitOf(t, everyTable, shared, tc.src)
			if !slices.Equal(records, tc.want) {
				t.Fatalf("split.go wrote\n%q\nwant\n%q", records, tc.want)
			}
			var wantStarts []start
			for i := 0; i < len(tc.starts); i += 2 {
				wantStarts = append(wantStarts, start{tc.starts[i], lineOf(t, tc.src, tc.starts[i+1])})
			}
			if whole, starts := joinOf(t, everyTable, shared, records); whole != tc.src || !slices.Equal(starts, wantStarts) {
				t.Fatalf("join.go wrote\n%s\nand the starts %v, want the copy and %v", whole, starts, wantStarts)
			}
		})
	}
}

func TestJoinKeepsARunReorderedInItsPart(t *testing.T) {
	describe := "// Describe names an ask through a local variable that has an import's name.\nfunc Describe(a Ask) string {\n\tfmt := a\n\treturn fmt.ID + \": \" + fmt.Title\n}\n\n"
	reorder := func(s string) string {
		return strings.Replace(strings.Replace(s, describe, "", 1), "// The states of an ask.", describe+"// The states of an ask.", 1)
	}
	records := splitOf(t, everyTable, shared, model)
	for i, r := range records {
		if r.path == "pkg/model/model_asks.go" {
			records[i].content = reorder(r.content)
		}
	}
	if whole, _ := joinOf(t, everyTable, shared, records); whole != reorder(model) {
		t.Fatalf("join.go wrote\n%s\nwant\n%s", whole, reorder(model))
	}
}

func TestALineDirectiveMovesNoLine(t *testing.T) {
	const (
		src = "//line generated.go:1000\n\n// Package model holds two line directives.\npackage model\n\nimport (\n\t\"fmt\"\n)\n\n" +
			"// A is a.\nfunc A() string { return fmt.Sprint(\"a\") }\n\n//line generated.go:2000\n\n" +
			"// B is b.\nfunc B() string { return fmt.Sprint(\"b\") }\n\n" +
			"// C is c.\nfunc C() string { return fmt.Sprint(\"c\") }\n"
		header = "package model\n\nimport (\n\t\"fmt\"\n)\n\n"
	)
	want := []record{
		{"pkg/model/a.go", header + "// A is a.\nfunc A() string { return fmt.Sprint(\"a\") }\n\n//line generated.go:2000\n\n" +
			"// C is c.\nfunc C() string { return fmt.Sprint(\"c\") }\n"},
		{"pkg/model/b.go", header + "// B is b.\nfunc B() string { return fmt.Sprint(\"b\") }\n"},
		{shared, "//line generated.go:1000\n\n// Package model holds two line directives.\npackage model\n\n" +
			"//carry:part a.go\n\n//carry:part b.go\n\n//carry:part a.go\n"},
	}
	splitsAndJoins(t, "a.go A\nb.go B\na.go C\n", src, want, []start{{"pkg/model/a.go", 10}, {"pkg/model/a.go", 18}, {"pkg/model/b.go", 15}})
	compiles(t, want)
}

func TestAnEmbeddedVarTakesTheEmbedImport(t *testing.T) {
	const head = "package model\n\nimport (\n\t_ \"embed\"\n\t\"fmt\"\n)\n\n" +
		"// Keep stays in the skeleton.\nfunc Keep() string { return fmt.Sprint(\"keep\") }\n\n"
	for _, tc := range []struct {
		name, tab, src string
		want           []record
		starts         []start
	}{
		{
			name: "a part takes the only embedded var",
			tab:  "v.go Version\n",
			src:  head + "// Version is the version file's text.\n//\n//go:embed version.txt\nvar Version string\n",
			want: []record{
				{"pkg/model/v.go", "package model\n\nimport (\n\t_ \"embed\"\n)\n\n// Version is the version file's text.\n//\n//go:embed version.txt\nvar Version string\n"},
				{shared, "package model\n\nimport (\n\t\"fmt\"\n)\n\n// Keep stays in the skeleton.\nfunc Keep() string { return fmt.Sprint(\"keep\") }\n\n//carry:part v.go\n"},
			},
			starts: []start{{"pkg/model/v.go", 11}},
		},
		{
			name: "the skeleton keeps an embedded var of a cut block",
			tab:  "v.go Version\n- Notes\n",
			src:  head + "// The embedded files.\nvar (\n\t//go:embed version.txt\n\tVersion string\n\t//go:embed notes.txt\n\tNotes string\n)\n",
			want: []record{
				{"pkg/model/v.go", "package model\n\nimport (\n\t_ \"embed\"\n)\n\nvar (\n\t//go:embed version.txt\n\tVersion string\n)\n"},
				{shared, head + "// The embedded files.\nvar (\n\t//carry:part v.go\n\t//go:embed notes.txt\n\tNotes string\n)\n"},
			},
			starts: []start{{"pkg/model/v.go", 13}},
		},
		{
			name: "the skeleton keeps an embedded var below a blank line",
			tab:  "v.go Version\n- Last\n",
			src: head + "//go:embed version.txt\nvar Version string\n\n// Last stays in the skeleton.\nfunc Last() {}\n\n" +
				"//go:embed notes.txt\n\n// Notes are the embedded notes.\nvar Notes string\n",
			want: []record{
				{"pkg/model/v.go", "package model\n\nimport (\n\t_ \"embed\"\n)\n\n//go:embed version.txt\nvar Version string\n"},
				{shared, head + "//carry:part v.go\n\n// Last stays in the skeleton.\nfunc Last() {}\n\n" +
					"//go:embed notes.txt\n\n// Notes are the embedded notes.\nvar Notes string\n"},
			},
			starts: []start{{"pkg/model/v.go", 11}},
		},
		{
			name: "a part selects from embed imported by name",
			tab:  "v.go Notes\n",
			src:  "package model\n\nimport (\n\t\"embed\"\n)\n\n// Keep stays in the skeleton.\nfunc Keep() {}\n\n// Notes are the embedded notes.\n//\n//go:embed notes.txt\nvar Notes embed.FS\n",
			want: []record{
				{"pkg/model/v.go", "package model\n\nimport (\n\t\"embed\"\n)\n\n// Notes are the embedded notes.\n//\n//go:embed notes.txt\nvar Notes embed.FS\n"},
				{shared, "package model\n\n// Keep stays in the skeleton.\nfunc Keep() {}\n\n//carry:part v.go\n"},
			},
			starts: []start{{"pkg/model/v.go", 10}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			splitsAndJoins(t, tc.tab, tc.src, tc.want, tc.starts)
			files := map[string]string{"pkg/model/version.txt": "1\n", "pkg/model/notes.txt": "notes\n"}
			for _, r := range tc.want {
				files[r.path] = r.content
			}
			vet(t, files)
		})
	}
}

func TestSplitRefuses(t *testing.T) {
	const small = "package model\n\nimport (\n\t\"fmt\"\n)\n\n// A is a.\nfunc A() { fmt.Println() }\n\n// B is b.\nfunc B() {}\n"
	group := "package model\n\n// The letters.\ntype (\n\tX int\n\tY int\n)\n\n// Z is z.\nvar Z = 3\n"
	const namedEmbed = "package model\n\nimport (\n\t\"embed\"\n)\n\n// Files are the embedded notes.\n//\n//go:embed notes\nvar Files embed.FS\n\n" +
		"// Version is the version file's text.\n//\n//go:embed version.txt\nvar Version string\n"
	cut := func(values string) string { return "package model\n\n// The kinds.\nconst (\n" + values + ")\n" }
	for _, tc := range []struct {
		name, shared, src, table string
		says                     []string
	}{
		{name: "input that is no whole Go file", src: "package model\n\nfunc {\n", table: "a.go A",
			says: []string{"pkg/model/model.go is no whole Go file: pkg/model/model.go:3:6: expected 'IDENT'"}},
		{name: "a NUL byte", src: small + "\x00", table: "a.go A", says: []string{fmt.Sprintf("pkg/model/model.go: a NUL byte at offset %d", len(small))}},
		{name: "a file go/format would change", src: "package model\n\nvar a = 1\n\nvar  b = 2\n", table: "a.go a",
			says: []string{"pkg/model/model.go:5: the file is not as go/format writes it from this line on"}},
		{name: "a last line with no newline", src: "package model\n\nvar a = 1", table: "a.go a",
			says: []string{"pkg/model/model.go:3: the file is not as go/format writes it from this line on"}},
		{name: "a run on the first line of a file go/format would change", src: "package model; var A = 1\n", table: "a.go A",
			says: []string{"pkg/model/model.go:1: the file is not as go/format writes it from this line on"}},
		{name: "a run after a declaration on the first line of a file go/format would change", src: "package model; var A = 1; var B = 2\n", table: "- A\nb.go B",
			says: []string{"pkg/model/model.go:1: the file is not as go/format writes it from this line on"}},
		{name: "a // +build line", src: "//go:build linux\n// +build linux\n\n" + small, table: "a.go A",
			says: []string{"pkg/model/model.go:2: a // +build line"}},
		{name: "a file name only some systems build", shared: "pkg/model/model_linux.go", src: small, table: "a.go A",
			says: []string{"pkg/model/model_linux.go: a file name only some systems build"}},
		{name: "cgo", src: "package model\n\nimport (\n\t\"C\"\n)\n\n// A is a.\nfunc A() {}\n", table: "a.go A",
			says: []string{"pkg/model/model.go:4: cgo"}},
		{name: "a dot import", src: "package model\n\nimport (\n\t. \"fmt\"\n)\n\n// A is a.\nfunc A() { Println() }\n", table: "a.go A",
			says: []string{"pkg/model/model.go:4: a dot import"}},
		{name: "a //go:embed var that a part takes where the file imports embed by name", src: namedEmbed, table: "v.go Version",
			says: []string{`pkg/model/model.go:14: a //go:embed directive that part v.go takes, where the file imports embed by name, not blank: a file of the split that selects nothing from embed needs _ "embed"`}},
		{name: "a //go:embed var that the skeleton keeps where the file imports embed by name and a part takes its only use", src: namedEmbed,
			table: "v.go Files\n- Version",
			says:  []string{`pkg/model/model.go:14: a //go:embed directive that the skeleton keeps, where the file imports embed by name, not blank: a file of the split that selects nothing from embed needs _ "embed"`}},
		{name: "a //go:embed line that the split would write to another file than its variable", src: "package model\n\nimport (\n\t_ \"embed\"\n)\n\n//go:embed version.txt\n\n// Version is the version file's text.\nvar Version string\n", table: "v.go Version",
			says: []string{"pkg/model/model.go:7: a //go:embed directive that the split would write to another file than its variable"}},
		{name: "a //go:embed line with no variable below it", src: "package model\n\n// A is a.\nvar A = 1\n\n//go:embed version.txt\n\n// F is f.\nfunc F() {}\n\n// B is b.\nvar B = 2\n", table: "a.go A\n- F",
			says: []string{"pkg/model/model.go:6: a //go:embed directive with no variable right below it"}},
		{name: "a //go:embed line at the end of a block", src: "package model\n\nvar (\n\tA = 1\n\t//go:embed version.txt\n)\n\n// B is b.\nvar B = 2\n", table: "- A\nb.go B",
			says: []string{"pkg/model/model.go:5: a //go:embed directive with no variable right below it"}},
		{name: "a declaration beside the comment of its block's parenthesis", src: "package model\n\nvar ( /* The codes\n\tof two parts. */A = 1\n\tC                 = 3\n\tB                 = 2\n)\n", table: "a.go A\nb.go B",
			says: []string{"pkg/model/model.go:4: a declaration on the last line of the comment beside its block's parenthesis"}},
		{name: "a carriage return in an import's comment", src: "package model\n\nimport (\n\t\"fmt\" /* Prints.\r */\n)\n\n// A is a.\nfunc A() { fmt.Println() }\n", table: "a.go A",
			says: []string{"pkg/model/model.go:4: the file is not as go/format writes it from this line on"}},
		{name: "a blank line that go/format adds to the skeleton", src: "package model\n\n// The codes.\nvar (\n\tA = 1\n//line codes.y:1\n\n\tB = 2\n)\n", table: "- A\nb.go B",
			says: []string{"pkg/model/model.go: go/format adds or drops a blank line at line 6 of the file it would write at pkg/model/model.go"}},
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
		{name: "a cut inside a const block whose value uses iota", src: cut("\tA = iota\n\tB = 10\n"), table: "a.go A\nb.go B",
			says: []string{"pkg/model/model.go:4: a const block the table cuts between parts, where a value uses iota or a spec repeats the values above it"}},
		{name: "a cut inside a const block with an implicit value", src: cut("\tA = 1\n\tB\n"), table: "a.go A\nb.go B",
			says: []string{"pkg/model/model.go:4: a const block the table cuts between parts, where a value uses iota or a spec repeats the values above it"}},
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
		{name: "a //carry:part line in a block of a file it splits", src: "package model\n\n// The codes.\nvar (\n\t//carry:part c.go\n\tA = 1\n)\n", table: "a.go A",
			says: []string{"pkg/model/model.go:5: a //carry:part line"}},
		{name: "every problem at once", src: "//go:build linux\n// +build linux\n\npackage model\n\nimport (\n\t. \"fmt\"\n)\n\n// A is a.\nfunc A() { Println() }\n", table: "a.go A\nb.go A",
			says: []string{"pkg/model/model.go:2: a // +build line", "pkg/model/model.go:7: a dot import", "table line 2: start A again"}},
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

func TestJoinFails(t *testing.T) {
	split, blockSplit := splitOf(t, table, shared, model), splitOf(t, blocksTable, shared, blocks)
	editOf := func(records []record, p string, change func(string) string) []record {
		out := slices.Clone(records)
		for i, r := range out {
			if r.path == p {
				out[i].content = change(r.content)
			}
		}
		return out
	}
	edit := func(p string, change func(string) string) []record { return editOf(split, p, change) }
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
		name, tab string
		records   []record
		says      string
	}{
		{name: "a part whose header is not the form", records: edit(text, replace("package model\n\n", "package model\n")),
			says: "part pkg/model/model_text.go: line 2 is not the blank line after its package clause"},
		{name: "a part of another package", records: edit(text, replace("package model\n", "package other\n")),
			says: `part pkg/model/model_text.go: line 1 is not "package model"`},
		{name: "a part with a build constraint that the skeleton has not", records: edit(text, func(s string) string { return "//go:build linux\n\n" + s }),
			says: `part pkg/model/model_text.go: line 1 is not "package model"`},
		{name: "a part without the skeleton's build constraint", records: edit(shared, func(s string) string { return "//go:build linux\n\n" + s }),
			says: `part pkg/model/model_text.go: line 1 is not "//go:build linux"`},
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
		{name: "a run inside a block that its part file holds outside one", tab: blocksTable,
			records: editOf(blockSplit, "pkg/model/model_notes.go", replace("const (\n", "// NoteMax is a note's limit.\nconst (\n")),
			says:    "part pkg/model/model_notes.go: run 2 is outside a block, and its place, skeleton line 28, is inside a const block"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := run(t, joinBin, cmp.Or(tc.tab, table), shared, encode(tc.records))
			if o.code != 1 || len(o.stdout) != 0 {
				t.Fatalf("join.go exited %d and wrote %q, want exit 1 and nothing:\n%s", o.code, o.stdout, o.stderr)
			}
			if !strings.Contains(o.stderr, tc.says) {
				t.Fatalf("join.go's standard error does not say %q:\n%s", tc.says, o.stderr)
			}
		})
	}
}
