package main

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// leftOut is what a Go test's data leaves out of the package these sources are in.
var leftOut = []string{"BUILD.bazel", "README.md", "build.md", "api.md"}

func TestFindsEachListingOfTheDirectory(t *testing.T) {
	for _, tc := range []struct {
		name, source string
		want         []int
	}{
		{"a literal", `package p
import "os"
func f() { os.ReadDir(".") }
`, []int{3}},
		{"a call over three lines", `package p
import "os"
func f() {
	os.ReadDir(
		".",
	)
}
`, []int{4}},
		{"a raw string", "package p\nimport \"os\"\nfunc f() { os.ReadDir(`.`) }\n", []int{3}},
		{"./", `package p
import "path/filepath"
func f() { filepath.WalkDir("./", nil) }
`, []int{3}},
		{"a parenthesized literal", `package p
import "os"
func f() { os.ReadDir((".")) }
`, []int{3}},
		{"an import alias", `package p
import fp "path/filepath"
func f() { fp.Walk(".", nil) }
`, []int{3}},
		{"ioutil", `package p
import "io/ioutil"
func f() { ioutil.ReadDir(".") }
`, []int{3}},
		{"a grouped constant", `package p
import "os"
const (
	other = "x"
	root  = "."
)
func f() { os.ReadDir(root) }
`, []int{7}},
		{"a local name", `package p
import "os"
func f() {
	here := "."
	os.ReadDir(here)
}
`, []int{5}},
		{"a bound DirFS", `package p
import (
	"io/fs"
	"os"
)
func f() {
	tree := os.DirFS(".")
	fs.WalkDir(tree, ".", nil)
	fs.ReadDir(os.DirFS("."), ".")
}
`, []int{8, 9}},
		{"a glob that names the BUILD file", `package p
import "path/filepath"
func f() { filepath.Glob("*") }
`, []int{3}},
		{"a glob of ./ that names a document", `package p
import "path/filepath"
func f() { filepath.Glob("./README*") }
`, []int{3}},
		{"a class escape, as filepath.Match reads it", "package p\nimport \"path/filepath\"\nfunc f() {\n\tfilepath.Glob(`[\\b]*.md`)\n\tfilepath.Glob(`[\\a]*.md`)\n}\n", []int{4, 5}},
		{"fs.Glob in a DirFS of the directory", `package p
import (
	"io/fs"
	"os"
)
func f() { fs.Glob(os.DirFS("."), "*.md") }
`, []int{6}},
		{"a helper called with \".\"", `package p
import "os"
func a() { root := "."; _ = root }
func census(root string) { os.ReadDir(root) }
func g() { census(".") }
`, []int{5}},
		{"a helper of a helper", `package p
import "os"
func inner(dir string) { os.ReadDir(dir) }
func outer(_ int, root string) { inner(root) }
func f() { outer(1, "./") }
`, []int{5}},
		{"a helper's glob of every name", `package p
import "path/filepath"
func names(dir string) { filepath.Glob(filepath.Join(dir, "*")) }
func f() { names(".") }
`, []int{4}},
		{"a helper that lists its own root, not its parameter", `package p
import "os"
func h(dir string) { os.ReadDir("."); _ = dir }
func f() { h(".") }
`, []int{3}},
		{"the directory os.Getwd names", `package p
import "os"
func f() {
	wd, _ := os.Getwd()
	os.ReadDir(wd)
}
`, []int{5}},
		{"filepath.Join of \".\"", `package p
import "path/filepath"
func f() { filepath.Glob(filepath.Join(".", "*")) }
`, []int{3}},
		{"filepath.Abs of \".\"", `package p
import "path/filepath"
func f() {
	abs, _ := filepath.Abs(".")
	filepath.WalkDir(abs, nil)
}
`, []int{5}},
		{"os.Open of \".\" and a read of its names", `package p
import "os"
func f() {
	dir, _ := os.Open(".")
	dir.Readdirnames(-1)
	dir.Readdir(-1)
	dir.ReadDir(-1)
}
`, []int{5, 6, 7}},
		{"os.Open of a helper's parameter", `package p
import "os"
func names(root string) []string { dir, _ := os.Open(root); n, _ := dir.Readdirnames(-1); return n }
func f() { names(".") }
`, []int{4}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := sourceListings("p.go", []byte(tc.source), leftOut, nil)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("listings on lines %v, want %v", got, tc.want)
			}
		})
	}
}

func TestReadsNoListingWhereThereIsNone(t *testing.T) {
	for _, tc := range []struct{ name, source string }{
		{"comments and strings", "package p\nimport \"os\"\n// os.ReadDir(\".\")\n/* os.ReadDir(\".\") */\nvar a = \"os.ReadDir(\\\".\\\")\"\nvar b = `os.ReadDir(\".\")`\nvar _ = os.Args\n"},
		{"a glob of *.go", `package p
import "path/filepath"
func f() { filepath.Glob("*.go") }
`},
		{"a glob of a subdirectory", `package p
import "path/filepath"
func f() { filepath.Glob("testdata/*") }
`},
		{"a class that names no left-out file", `package p
import "path/filepath"
func f() { filepath.Glob("[X]*.bazel") }
`},
		{"a helper called with a temporary directory", `package p
import (
	"os"
	"testing"
)
func census(root string) { os.ReadDir(root) }
func g(t *testing.T) { census(t.TempDir()); census("testdata") }
`},
		{"a helper whose glob names only Go files", `package p
import "path/filepath"
func sources(dir string) { filepath.Glob(filepath.Join(dir, "*.go")) }
func f() { sources(".") }
`},
		{"a helper that lists a directory under its parameter", `package p
import (
	"os"
	"path/filepath"
)
func fixtures(dir string) { os.ReadDir(filepath.Join(dir, "testdata")) }
func f() { fixtures(".") }
`},
		{"a local function value named as a helper", `package p
import "os"
func names(dir string) { os.ReadDir(dir) }
func f() { names := func(string) {}; names(".") }
`},
		{"os.Open of a file, not the directory", `package p
import "os"
func f() { file, _ := os.Open("go.mod"); file.Readdirnames(-1) }
`},
		{"a subdirectory", `package p
import "os"
func f() { os.ReadDir("testdata") }
`},
		{"a local package named os", `package p
type dir struct{}
func (dir) ReadDir(string) {}
func f() { os := dir{}; os.ReadDir(".") }
`},
		{"a reassigned default", `package p
import "os"
func f(dir string) {
	if dir == "" {
		dir = "."
	}
	os.ReadDir(dir)
}
`},
		{"a local written again", `package p
import "os"
func census(tmp string) { root := "."; root = tmp; os.ReadDir(root) }
`},
		{"a DirFS written again", `package p
import (
	"io/fs"
	"os"
)
func census(tmp string) {
	tree := os.DirFS(".")
	tree = os.DirFS(tmp)
	fs.WalkDir(tree, ".", nil)
}
`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := sourceListings("p.go", []byte(tc.source), leftOut, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 0 {
				t.Fatalf("listings on lines %v, want none", got)
			}
		})
	}
}

// A constant of another file of the package names the directory too.
func TestReadsTheConstantsOfThePackage(t *testing.T) {
	_, declared, err := fileConstants("q.go", []byte(`package p
const root = "."
`))
	if err != nil {
		t.Fatal(err)
	}
	other := map[string][]string{}
	for name, value := range declared {
		other[name] = []string{value}
	}
	got, err := sourceListings("p.go", []byte(`package p
import "os"
func f() { os.ReadDir(root) }
`), leftOut, other)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []int{3}) {
		t.Fatalf("listings on lines %v, want [3]", got)
	}
}

// checkout writes the files into a new directory and returns it and their paths, sorted.
func checkout(t *testing.T, files map[string]string) (string, []string) {
	t.Helper()
	dir := t.TempDir()
	var paths []string
	for name, text := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, name)
	}
	slices.Sort(paths)
	return dir, paths
}

// The constants of package p and of its external test package p_test stay apart, and a constant
// a build constraint gives two values counts with both: the listing is found on every scan.
func TestFindsAListingThroughItsOwnPackagesConstants(t *testing.T) {
	dir, tracked := checkout(t, map[string]string{
		"pkg/BUILD.bazel":          "",
		"pkg/root.go":              "//go:build linux\n\npackage p\n\nconst root = \".\"\n",
		"pkg/root_other.go":        "//go:build !linux\n\npackage p\n\nconst root = \"other\"\n",
		"pkg/walk.go":              "package p\n\nimport \"os\"\n\nfunc walk() { os.ReadDir(root) }\n",
		"pkg/external_test.go":     "package p_test\n\nconst root = \"testdata\"\n",
		"pkg/external_use_test.go": "package p_test\n\nimport \"os\"\n\nfunc use() { os.ReadDir(root) }\n",
	})
	for range 50 {
		result := find(dir, tracked, testExcluded)
		if !reflect.DeepEqual(result.listings, []string{"pkg/walk.go:5"}) || len(result.failures) != 0 {
			t.Fatalf("find = %+v, want the one listing pkg/walk.go:5 and no failure", result)
		}
	}
}

// A helper of another file of the package, called with "." from a file that names no listing call
// itself, is a listing at the call; the same name in the external test package p_test is another
// function, and a call of it is none.
func TestFindsAListingThroughAHelperOfAnotherFile(t *testing.T) {
	dir, tracked := checkout(t, map[string]string{
		"pkg/BUILD.bazel":      "",
		"pkg/helper.go":        "package p\n\nimport \"os\"\n\nfunc names(dir string) { os.ReadDir(dir) }\n",
		"pkg/use_test.go":      "package p\n\nfunc use() {\n\tnames(\".\")\n}\n",
		"pkg/external_test.go": "package p_test\n\nfunc names(string) {}\n\nfunc use() { names(\".\") }\n",
	})
	result := find(dir, tracked, testExcluded)
	if !reflect.DeepEqual(result.listings, []string{"pkg/use_test.go:4"}) || len(result.failures) != 0 {
		t.Fatalf("find = %+v, want the one listing pkg/use_test.go:4 and no failure", result)
	}
}

// A tracked Go file the scan cannot read, or one it cannot parse, fails the scan, naming it.
func TestAScanThatCannotReadAFileFails(t *testing.T) {
	dir, tracked := checkout(t, map[string]string{
		"pkg/BUILD.bazel": "",
		"pkg/ok.go":       "package p\n",
		"pkg/broken.go":   "package p\n\nfunc walk() { os.ReadDir( }\n",
	})
	tracked = append(tracked, "pkg/gone.go")
	result := find(dir, tracked, testExcluded)
	var stdout, stderr strings.Builder
	if code := report(result, &stdout, &stderr); code != 1 {
		t.Fatalf("report = %d, want 1; stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
	for _, name := range []string{"pkg/gone.go", "pkg/broken.go does not parse"} {
		if !strings.Contains(stderr.String(), name) {
			t.Errorf("stderr %q does not name %s", stderr.String(), name)
		}
	}
}

// testExcluded is bazel/go/defs.bzl's TEST_EXCLUDED as these tests write it.
var testExcluded = []string{"BUILD", "BUILD.bazel", "*.md"}

// The tool takes the files a Go test's data leaves out from TEST_EXCLUDED in bazel/go/defs.bzl,
// the list the macros glob with, so the two cannot drift apart: a glob of *.md names a left-out
// file only while the list holds "*.md".
func TestTakesTheLeftOutFilesFromTheMacros(t *testing.T) {
	for _, tc := range []struct {
		name, defs string
		want       []string
		listings   []string
	}{
		{"the list with *.md", "X = 1\nTEST_EXCLUDED = [\"BUILD\", \"BUILD.bazel\", \"*.md\"]\n", testExcluded, []string{"pkg/glob_test.go:3"}},
		{"a list without *.md", "TEST_EXCLUDED = [\n    \"BUILD\",\n    \"BUILD.bazel\",\n]\n", []string{"BUILD", "BUILD.bazel"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, tracked := checkout(t, map[string]string{
				"bazel/go/defs.bzl": tc.defs,
				"pkg/BUILD.bazel":   "",
				"pkg/README.md":     "",
				"pkg/glob_test.go":  "package p\nimport \"path/filepath\"\nfunc f() { filepath.Glob(\"*.md\") }\n",
			})
			excluded, err := testExcludedOf(dir)
			if err != nil || !reflect.DeepEqual(excluded, tc.want) {
				t.Fatalf("testExcludedOf = %v, %v; want %v", excluded, err, tc.want)
			}
			if got := find(dir, tracked, excluded).listings; !reflect.DeepEqual(got, tc.listings) {
				t.Fatalf("listings %v, want %v", got, tc.listings)
			}
		})
	}
	for _, defs := range []string{"", "TEST_EXCLUDED = []\n", "TEST_EXCLUDED = [\"docs/*.md\"]\n", "TEST_EXCLUDED = EXCLUDED\n"} {
		dir, _ := checkout(t, map[string]string{"bazel/go/defs.bzl": defs})
		if excluded, err := testExcludedOf(dir); err == nil {
			t.Errorf("testExcludedOf(%q) = %v, want an error", defs, excluded)
		}
	}
}
