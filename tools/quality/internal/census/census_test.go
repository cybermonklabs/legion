package census

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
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

func TestClassesOfSelectsMatchingRowsInOrder(t *testing.T) {
	rows := []Class{
		{Name: "script", Tools: []string{"style", "lint"}},
		{Name: "asset", Reason: "No checker"},
		{Name: "source", Tools: []string{"lint"}},
		{Name: "doc", Tools: []string{"style"}},
	}
	for _, tc := range []struct {
		tool string
		want []string
	}{
		{"lint", []string{"script", "source"}},
		{"style", []string{"script", "doc"}},
		{"absent", nil},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			if got := classesOf(rows, tc.tool); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("classesOf(rows, %q) = %v, want %v", tc.tool, got, tc.want)
			}
		})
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
