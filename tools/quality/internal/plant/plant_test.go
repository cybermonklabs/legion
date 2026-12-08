package plant

import (
	"context"
	"go/format"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/tools/quality/internal/testgit"
)

// The files a planted pull request holds: one finding for each tool of the report, and the three
// files that each stop a merge.
var wantPaths = []string{
	"packages/daemon/internal/planted/planted.go",
	"packages/pi-shared/src/planted-a.ts",
	"packages/pi-shared/src/planted-b.ts",
	"planted/heading.md",
	"planted/limit.sql",
	"planted/shellcheck-error.sh",
	"planted/truthy.yaml",
	"planted/unclassified.qrk",
	"planted/unparsable.sql",
	"planted/warning.sh",
}

func TestPlantedFilesAreTheFindingsAndTheStops(t *testing.T) {
	files, err := Files()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for p := range files {
		got = append(got, p)
	}
	slices.Sort(got)
	if !slices.Equal(got, wantPaths) {
		t.Fatalf("Files = %v, want %v", got, wantPaths)
	}
	for _, check := range []struct{ path, holds string }{
		{"packages/daemon/internal/planted/planted.go", "os.Remove(path)"},
		{"packages/pi-shared/src/planted-a.ts", `from "./planted-b"`},
		{"packages/pi-shared/src/planted-a.ts", "values[0]"},
		{"packages/pi-shared/src/planted-b.ts", `from "./planted-a"`},
		{"planted/warning.sh", "echo $1"},
		{"planted/limit.sql", "limit 1 offset 2"},
		{"planted/truthy.yaml", "enabled: yes"},
		{"planted/heading.md", "### A heading that skips a level"},
		{"planted/shellcheck-error.sh", `"$esc[0m"`},
		{"planted/unparsable.sql", "alter index issues_search set (fastupdate = off);"},
	} {
		if !strings.Contains(string(files[check.path]), check.holds) {
			t.Errorf("%s does not hold %q", check.path, check.holds)
		}
	}
}

// TestNoStoredPlantedFileIsAShellFile holds that the repository adds no shell file for the plant:
// each file it keeps under testdata has no .sh name and no execute bit, and Files maps a stored
// .planted name back to the path it is planted at.
func TestNoStoredPlantedFileIsAShellFile(t *testing.T) {
	n := 0
	err := filepath.WalkDir("testdata", func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		n++
		// The mode of the file a link names: under Bazel each file of the runfiles tree is a link
		// to the checkout's file, whose own mode is the stored one.
		info, err := os.Stat(p)
		if err != nil {
			return err
		}
		if strings.HasSuffix(p, ".sh") {
			t.Errorf("%s is stored as a shell file; store it as %s.planted", p, filepath.Base(p))
		}
		if info.Mode().Perm()&0o111 != 0 {
			t.Errorf("%s is stored executable (%v)", p, info.Mode())
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Fatal("UNKNOWN: testdata holds no file")
	}
}

func TestPlantedFilesAreGofmtClean(t *testing.T) {
	files, err := Files()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for p, content := range files {
		if !strings.HasSuffix(p, ".go") {
			continue
		}
		n++
		formatted, err := format.Source(content)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if string(formatted) != string(content) {
			t.Errorf("%s is not gofmt-formatted", p)
		}
	}
	if n == 0 {
		t.Fatal("UNKNOWN: no planted Go file to check")
	}
}

func TestPlantWritesEveryFileAndRefusesADirtyTree(t *testing.T) {
	repo := testgit.Init(t, map[string]string{"README.md": "# r\n"})
	if err := Write(context.Background(), repo); err != nil {
		t.Fatal(err)
	}
	files, err := Files()
	if err != nil {
		t.Fatal(err)
	}
	for p, content := range files {
		got, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(p)))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(content) {
			t.Errorf("%s holds %q, want %q", p, got, content)
		}
	}
	shellError, err := os.Stat(filepath.Join(repo, "planted", "shellcheck-error.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if shellError.Mode().Perm()&0o100 == 0 {
		t.Errorf("planted/shellcheck-error.sh is not executable: %v", shellError.Mode())
	}
	// The tree now holds the planted files, uncommitted: a second plant refuses it.
	err = Write(context.Background(), repo)
	if err == nil || !strings.Contains(err.Error(), "planted/") {
		t.Fatalf("Write into a dirty tree: err = %v, want a refusal naming a dirty path", err)
	}
}
