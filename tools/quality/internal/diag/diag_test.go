package diag_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/quality/internal/diag"
	"github.com/sjawhar/legion/tools/quality/internal/report"
	"github.com/sjawhar/legion/tools/quality/internal/run"
)

func finding(path string, line int, anchor string) diag.Finding {
	return diag.Finding{Tool: "shellcheck", Rule: "SC2086", Path: path, Line: line, Message: "Double quote to prevent globbing and word splitting.", Anchor: anchor}
}

func counts(d diag.Delta) [3]int { return [3]int{len(d.New), len(d.Fixed), len(d.Unchanged)} }

func TestCompareRenamedFileKeepsItsFindingsUnchanged(t *testing.T) {
	base := []diag.Finding{finding("a/old.sh", 1, "echo $1"), finding("a/old.sh", 2, "echo $2"), finding("a/old.sh", 3, "echo $3")}
	head := []diag.Finding{finding("b/new.sh", 1, "echo $1"), finding("b/new.sh", 2, "echo $2"), finding("b/new.sh", 3, "echo $3")}
	d := diag.Compare(base, head, map[string]string{"a/old.sh": "b/new.sh"})
	if got, want := counts(d), [3]int{0, 0, 3}; got != want {
		t.Fatalf("new, fixed, unchanged = %v, want %v (%+v)", got, want, d)
	}
	for _, f := range d.Unchanged {
		if f.Path != "b/new.sh" {
			t.Errorf("an unchanged finding carries path %q, want the head's b/new.sh", f.Path)
		}
	}
}

func TestCompareLinesInsertedAboveKeepAFindingUnchanged(t *testing.T) {
	baseRoot, headRoot := t.TempDir(), t.TempDir()
	write(t, baseRoot, "run.sh", "echo $1\n")
	write(t, headRoot, "run.sh", strings.Repeat("# a comment above\n", 10)+"  echo $1\n")
	baseAnchor, err := diag.AnchorAt(baseRoot, "run.sh", 1)
	if err != nil {
		t.Fatal(err)
	}
	headAnchor, err := diag.AnchorAt(headRoot, "run.sh", 11)
	if err != nil {
		t.Fatal(err)
	}
	d := diag.Compare([]diag.Finding{finding("run.sh", 1, baseAnchor)}, []diag.Finding{finding("run.sh", 11, headAnchor)}, nil)
	if got, want := counts(d), [3]int{0, 0, 1}; got != want {
		t.Fatalf("new, fixed, unchanged = %v, want %v (%+v)", got, want, d)
	}
	if d.Unchanged[0].Line != 11 {
		t.Errorf("the unchanged finding is on line %d, want the head's line 11", d.Unchanged[0].Line)
	}
}

func TestCompareCountsEqualFindingsAsAMultiset(t *testing.T) {
	f := finding("run.sh", 4, "echo $1")
	d := diag.Compare([]diag.Finding{f, f}, []diag.Finding{f, f, f}, nil)
	if got, want := counts(d), [3]int{1, 0, 2}; got != want {
		t.Fatalf("2 at base, 3 at head: new, fixed, unchanged = %v, want %v", got, want)
	}
	d = diag.Compare([]diag.Finding{f, f, f}, []diag.Finding{f, f}, nil)
	if got, want := counts(d), [3]int{0, 1, 2}; got != want {
		t.Fatalf("3 at base, 2 at head: new, fixed, unchanged = %v, want %v", got, want)
	}
}

func TestCompareDeletedFileCountsItsFindingsFixedAndTagsThem(t *testing.T) {
	gone1 := finding("gone.sh", 3, "echo $1")
	gone2 := finding("gone.sh", 9, "echo $2")
	kept := finding("kept.sh", 5, "echo $3")
	d := diag.Compare([]diag.Finding{gone1, gone2, kept}, nil, nil)
	if got, want := counts(d), [3]int{0, 3, 0}; got != want {
		t.Fatalf("new, fixed, unchanged = %v, want %v", got, want)
	}
	if !reflect.DeepEqual(d.Fixed[0], gone1) || !reflect.DeepEqual(d.Fixed[1], gone2) {
		t.Fatalf("Fixed = %+v, want the base's findings on gone.sh first", d.Fixed)
	}
	// The row names the deleted path, and the summary tags each fixed finding on it.
	summary := report.Markdown(report.Report{Rows: []run.Row{{Tool: "shellcheck", Status: run.StatusRan, Delta: d, Deleted: []string{"gone.sh"}}}}, report.SummaryLimit)
	for _, want := range []string{"`gone.sh:3` SC2086", "`gone.sh:9` SC2086"} {
		line := lineHolding(summary, want)
		if !strings.HasSuffix(line, "(file deleted)") {
			t.Errorf("the summary line of %s is %q, want it to end with (file deleted)", want, line)
		}
	}
	if line := lineHolding(summary, "`kept.sh:5` SC2086"); line == "" || strings.Contains(line, "(file deleted)") {
		t.Errorf("the summary line of the fixed finding on kept.sh is %q, want it present and not tagged", line)
	}
}

func TestKeyIgnoresLine(t *testing.T) {
	f := diag.Finding{Tool: "ryl", Rule: "truthy", Path: "a.yaml", Line: 2, Message: "truthy value", Anchor: "on: yes"}
	moved := f
	moved.Line = 40
	if f.Key() != moved.Key() {
		t.Fatalf("two findings that differ only in Line have keys %q and %q", f.Key(), moved.Key())
	}
	for name, change := range map[string]func(*diag.Finding){
		"Tool":    func(g *diag.Finding) { g.Tool = "markdownlint" },
		"Rule":    func(g *diag.Finding) { g.Rule = "comments" },
		"Path":    func(g *diag.Finding) { g.Path = "b.yaml" },
		"Message": func(g *diag.Finding) { g.Message = "another message" },
		"Anchor":  func(g *diag.Finding) { g.Anchor = "on: no" },
	} {
		g := f
		change(&g)
		if g.Key() == f.Key() {
			t.Errorf("two findings that differ in %s have one key", name)
		}
	}
	// The fields are joined with NUL, so moving text from one field to the next is another key.
	a := diag.Finding{Rule: "ab", Path: "c"}
	b := diag.Finding{Rule: "a", Path: "bc"}
	if a.Key() == b.Key() {
		t.Errorf("Rule %q Path %q and Rule %q Path %q have one key", a.Rule, a.Path, b.Rule, b.Path)
	}
}

// A Measured finding's message carries what the rule measured: a function the base already flags
// stays the same finding while it grows. Its anchor names the function, so a function of another
// name is another finding, digits and all, and so is a measure in another place of the message.
func TestKeyReadsEachRunOfDigitsInAMeasuredMessageAsOne(t *testing.T) {
	f := diag.Finding{Tool: "golangci-lint", Rule: "funlen", Path: "a.go", Line: 3, Message: "Function 'serve1' is too long (85 > 60)", Anchor: "serve1", Measured: true}
	grown := f
	grown.Message = "Function 'serve1' is too long (1204 > 60)"
	if f.Key() != grown.Key() {
		t.Fatalf("a function that grew has keys %q and %q", f.Key(), grown.Key())
	}
	other := f
	other.Message, other.Anchor = "Function 'serve2' is too long (85 > 60)", "serve2"
	if other.Key() == f.Key() {
		t.Errorf("functions serve1 and serve2 have one key %q", f.Key())
	}
	for _, message := range []string{"Function 'serve1' is too long (85 >)", "Function 'serve1' has too many statements (85 > 60)"} {
		moved := f
		moved.Message = message
		if moved.Key() == f.Key() {
			t.Errorf("%q and %q have one key", f.Message, message)
		}
	}
}

// A message that is not Measured keeps its digits: "SA1019" and "SA4006", or "$1" and "$2", tell
// findings apart.
func TestKeyKeepsTheDigitsOfAMessageThatIsNotMeasured(t *testing.T) {
	a := diag.Finding{Tool: "golangci-lint", Rule: "staticcheck", Path: "a.go", Line: 3, Message: "SA1019: x is deprecated", Anchor: "x()"}
	b := a
	b.Message = "SA4006: x is deprecated"
	if a.Key() == b.Key() {
		t.Fatalf("messages %q and %q have one key", a.Message, b.Message)
	}
	// The control: the same pair, Measured, is one finding.
	a.Measured, b.Measured = true, true
	if a.Key() != b.Key() {
		t.Fatalf("Measured messages %q and %q have two keys", a.Message, b.Message)
	}
}

// One cycle reads the same from whichever member a tool starts it at.
func TestCycleFindingStartsAtItsLeastMember(t *testing.T) {
	a := diag.CycleFinding("dependency-cruiser", "no-circular", "cycle", []string{"p/c.ts", "p/a.ts", "p/b.ts"})
	b := diag.CycleFinding("dependency-cruiser", "no-circular", "cycle", []string{"p/a.ts", "p/b.ts", "p/c.ts"})
	if !reflect.DeepEqual(a, b) || a.Path != "p/a.ts" || a.Anchor != "p/a.ts -> p/b.ts -> p/c.ts" || !a.Cycle {
		t.Fatalf("cycles %+v and %+v; want both at p/a.ts", a, b)
	}
}

// A change that renames a member of a cycle, the least one too, creates no cycle: the base's cycle
// maps through the rename and stays unchanged, and a cycle the change makes is new.
func TestCompareMapsTheMembersOfACycleThroughRenames(t *testing.T) {
	cycle := func(members ...string) diag.Finding {
		return diag.CycleFinding("dependency-cruiser", "no-circular", "cycle", members)
	}
	base := []diag.Finding{cycle("p/a.ts", "p/b.ts", "p/c.ts")}
	for name, c := range map[string]struct {
		head    []diag.Finding
		renames map[string]string
		want    [3]int
	}{
		"a middle member renamed":  {[]diag.Finding{cycle("p/a.ts", "p/b2.ts", "p/c.ts")}, map[string]string{"p/b.ts": "p/b2.ts"}, [3]int{0, 0, 1}},
		"the least member renamed": {[]diag.Finding{cycle("p/a-renamed.ts", "p/b.ts", "p/c.ts")}, map[string]string{"p/a.ts": "p/a-renamed.ts"}, [3]int{0, 0, 1}},
		"renamed past the others":  {[]diag.Finding{cycle("p/z.ts", "p/b.ts", "p/c.ts")}, map[string]string{"p/a.ts": "p/z.ts"}, [3]int{0, 0, 1}},
		// The control: the same head without the rename is a new cycle and a fixed one.
		"no rename": {[]diag.Finding{cycle("p/a-renamed.ts", "p/b.ts", "p/c.ts")}, nil, [3]int{1, 1, 0}},
	} {
		if got := counts(diag.Compare(base, c.head, c.renames)); got != c.want {
			t.Errorf("%s: new, fixed, unchanged = %v, want %v", name, got, c.want)
		}
	}
}

func TestAnchorAtTrimsTheFlaggedLine(t *testing.T) {
	root := t.TempDir()
	write(t, root, "dir/a b.sh", "first\n\t  echo $1  \r\nlast")
	for _, c := range []struct {
		line int
		want string
	}{{1, "first"}, {2, "echo $1"}, {3, "last"}, {4, ""}, {0, ""}} {
		got, err := diag.AnchorAt(root, "dir/a b.sh", c.line)
		if err != nil {
			t.Fatal(err)
		}
		if got != c.want {
			t.Errorf("AnchorAt line %d = %q, want %q", c.line, got, c.want)
		}
	}
	if got, err := diag.AnchorAt(root, "absent.sh", 0); err != nil || got != "" {
		t.Errorf("AnchorAt line 0 of an absent file = %q, %v; want \"\" and no read", got, err)
	}
	if _, err := diag.AnchorAt(root, "absent.sh", 1); err == nil {
		t.Error("AnchorAt line 1 of an absent file returned no error")
	}
}

func write(t *testing.T, root, path, content string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func lineHolding(text, part string) string {
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, part) {
			return line
		}
	}
	return ""
}
