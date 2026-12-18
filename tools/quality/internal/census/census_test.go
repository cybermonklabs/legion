package census

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

// classify is ClassifyAt over the work tree, the attributes the tests below commit.
func classify(t *testing.T, repo string, paths []string) map[string]string {
	t.Helper()
	got, err := ClassifyAt(context.Background(), repo, "", paths)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestClassifyReadsGitAttributes(t *testing.T) {
	repo := testgit.Init(t, map[string]string{
		".gitattributes": "*.sh quality-class=shell\na/run quality-class=shell\n",
		"x.sh":           "echo\n",
		"a/run":          "echo\n",
		"README.md":      "# r\n",
	})
	got := classify(t, repo, []string{"x.sh", "a/run", "README.md", "x.sh"})
	want := map[string]string{"x.sh": "shell", "a/run": "shell", "README.md": ""}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Classify = %v, want %v", got, want)
	}
}

func TestClassifyLastMatchingLineWins(t *testing.T) {
	repo := testgit.Init(t, map[string]string{
		".gitattributes": "*.md quality-class=markdown\ndocs/** quality-class=history\n",
		"docs/a.md":      "# a\n",
		"b.md":           "# b\n",
	})
	got := classify(t, repo, []string{"docs/a.md", "b.md"})
	if got["docs/a.md"] != "history" || got["b.md"] != "markdown" {
		t.Fatalf("Classify = %v, want docs/a.md history and b.md markdown", got)
	}
}

func TestClassifyOfNoPathIsEmpty(t *testing.T) {
	repo := testgit.Init(t, map[string]string{"a": "a\n"})
	got := classify(t, repo, nil)
	if len(got) != 0 {
		t.Fatalf("Classify of no path = %v, want an empty map", got)
	}
}

func TestClassifyReadsAPathWithSpacesAndGlobCharacters(t *testing.T) {
	repo := testgit.Init(t, map[string]string{
		".gitattributes": "*.md quality-class=markdown\n",
		"docs/a[1] b.md": "# a\n",
	})
	got := classify(t, repo, []string{"docs/a[1] b.md"})
	if got["docs/a[1] b.md"] != "markdown" {
		t.Fatalf("Classify = %v, want docs/a[1] b.md markdown", got)
	}
}

// TestClassifyUnderReadsTheGivenFileAlone: the replay classes each path under one census file, so
// neither the work tree's .gitattributes nor a commit's counts.
func TestClassifyUnderReadsTheGivenFileAlone(t *testing.T) {
	repo := testgit.Init(t, map[string]string{".gitattributes": "*.sh quality-class=text\n", "a.sh": "echo\n"})
	attrs := filepath.Join(t.TempDir(), "census")
	if err := os.WriteFile(attrs, []byte("*.sh quality-class=shell\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := ClassifyUnder(context.Background(), repo, attrs, []string{"a.sh", "b.md", "a.sh"})
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"a.sh": "shell", "b.md": ""}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ClassifyUnder = %v, want %v", got, want)
	}
}

// TestClassesOfReadsTheTable: a tool's classes are each row that names it, in the table's order,
// and a name no row holds has none.
func TestClassesOfReadsTheTable(t *testing.T) {
	if got := ClassesOf(Golangci); !reflect.DeepEqual(got, []string{"go", "go-module"}) {
		t.Errorf("ClassesOf(%q) = %v, want [go go-module], the rows that name it in the table's order", Golangci, got)
	}
	if got := ClassesOf(Biome); !reflect.DeepEqual(got, []string{"typescript", "javascript"}) {
		t.Errorf("ClassesOf(%q) = %v, want [typescript javascript]", Biome, got)
	}
	if got := ClassesOf("no-such-tool"); got != nil {
		t.Errorf("ClassesOf of a name no row holds = %v, want nil", got)
	}
}

// TestToolNamesIsTheSummaryOrder: the summary prints the nine tools in this order, each file-class
// group's tools together, Biome after the whole-tree TypeScript tools.
func TestToolNamesIsTheSummaryOrder(t *testing.T) {
	want := []string{"golangci-lint", "tsc", "dependency-cruiser", "knip", "biome", "shellcheck", "sqruff", "ryl", "markdownlint"}
	if !reflect.DeepEqual(ToolNames, want) {
		t.Fatalf("ToolNames = %v, want %v", ToolNames, want)
	}
}

func TestCheckNamesAPathWithNoClass(t *testing.T) {
	repo := testgit.Init(t, map[string]string{
		".gitattributes": ".gitattributes quality-class=config\n*.sh quality-class=shell\n",
		"x.sh":           "echo\n",
		"LICENSE":        "MIT\n",
	})
	c, err := Check(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c.Unclassified, []string{"LICENSE"}) {
		t.Fatalf("Unclassified = %v, want [LICENSE]", c.Unclassified)
	}
	if c.Tracked != 3 || c.Counts["shell"] != 1 || c.Counts["config"] != 1 {
		t.Fatalf("Check = %+v, want 3 tracked, shell 1 and config 1", c)
	}
}

func TestCheckNamesAnUnknownClassValue(t *testing.T) {
	repo := testgit.Init(t, map[string]string{
		".gitattributes": ".gitattributes quality-class=config\n*.sh quality-class=shel\n",
		"x.sh":           "echo\n",
	})
	c, err := Check(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c.Unknown, map[string][]string{"shel": {"x.sh"}}) {
		t.Fatalf("Unknown = %v, want shel: [x.sh]", c.Unknown)
	}
	if len(c.Unclassified) != 0 {
		t.Fatalf("Unclassified = %v, want none", c.Unclassified)
	}
}

func TestCheckOnARepositoryWithNoFilesIsUnknown(t *testing.T) {
	repo := t.TempDir()
	testgit.Git(t, repo, "init", "-q", "-b", "main")
	_, err := Check(context.Background(), repo)
	if err == nil || !strings.Contains(err.Error(), "UNKNOWN: git ls-files listed no path") {
		t.Fatalf("Check of an empty repository: err = %v, want UNKNOWN: git ls-files listed no path", err)
	}
}

func TestTableHasToolsOrAReasonNeverBoth(t *testing.T) {
	known := map[string]bool{}
	for _, tool := range ToolNames {
		known[tool] = true
	}
	seen := map[string]bool{}
	for _, c := range Table() {
		if seen[c.Name] {
			t.Errorf("class %s is in the table twice", c.Name)
		}
		seen[c.Name] = true
		if (len(c.Tools) == 0) == (c.Reason == "") {
			t.Errorf("class %s: tools %v, reason %q; want tools or a reason, never both and never neither", c.Name, c.Tools, c.Reason)
		}
		for _, tool := range c.Tools {
			if !known[tool] {
				t.Errorf("class %s names tool %q, which is none of %v", c.Name, tool, ToolNames)
			}
		}
	}
}

func TestRootGitattributesUsesOnlyKnownClassesAndEveryClass(t *testing.T) {
	data, err := os.ReadFile("../../../../.gitattributes")
	if err != nil {
		t.Fatal(err)
	}
	used := map[string]bool{}
	value := regexp.MustCompile(`(?:^|\s)quality-class=(\S+)`)
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if m := value.FindStringSubmatch(line); m != nil {
			used[m[1]] = true
		}
	}
	if len(used) == 0 {
		t.Fatal("UNKNOWN: the root .gitattributes holds no quality-class value")
	}
	table := map[string]bool{}
	for _, c := range Table() {
		table[c.Name] = true
	}
	var unknown, unused []string
	for v := range used {
		if !table[v] {
			unknown = append(unknown, v)
		}
	}
	for v := range table {
		if !used[v] {
			unused = append(unused, v)
		}
	}
	sort.Strings(unknown)
	sort.Strings(unused)
	if len(unknown) > 0 || len(unused) > 0 {
		t.Fatalf("the root .gitattributes uses %v, which Table() lacks, and never uses %v, which Table() holds", unknown, unused)
	}
}

// TestRootGitattributesSetsEveryClassByValue: a line may set quality-class only to a value. A
// token -quality-class (unset), !quality-class (unspecified) or a bare quality-class (set) leaves
// a path with no class that `:(attr:!quality-class)` does not list.
func TestRootGitattributesSetsEveryClassByValue(t *testing.T) {
	data, err := os.ReadFile("../../../../.gitattributes")
	if err != nil {
		t.Fatal(err)
	}
	if problems := classTokenProblems(string(data)); len(problems) > 0 {
		t.Fatalf("the root .gitattributes sets quality-class to no value:\n%s", strings.Join(problems, "\n"))
	}
}

func TestClassTokenProblemsNamesEachTokenWithNoValue(t *testing.T) {
	text := "# quality-class in a comment\n*.sh quality-class=shell\na.sh -quality-class\nb.sh !quality-class\nc.sh quality-class\nd.sh text quality-class=text\n"
	got := classTokenProblems(text)
	want := []string{"line 3: -quality-class", "line 4: !quality-class", "line 5: quality-class"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("classTokenProblems = %q, want %q", got, want)
	}
}

func TestCheckNamesASetOrUnsetClassAsUnknown(t *testing.T) {
	repo := testgit.Init(t, map[string]string{
		".gitattributes": ".gitattributes quality-class=config\na.sh -quality-class\nb.sh quality-class\n",
		"a.sh":           "echo\n",
		"b.sh":           "echo\n",
	})
	c, err := Check(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c.Unknown, map[string][]string{"set": {"b.sh"}, "unset": {"a.sh"}}) {
		t.Fatalf("Unknown = %v, want set: [b.sh] and unset: [a.sh]", c.Unknown)
	}
}

// classTokenProblems names each attribute token of text, outside comments, that names
// quality-class with no value: "line N: <token>".
func classTokenProblems(text string) []string {
	var problems []string
	for i, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		for _, token := range fields[1:] {
			if strings.TrimLeft(token, "-!") == Attribute {
				problems = append(problems, fmt.Sprintf("line %d: %s", i+1, token))
			}
		}
	}
	return problems
}
