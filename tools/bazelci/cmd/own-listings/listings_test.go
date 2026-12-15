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
		{"a parameter named as a local elsewhere", `package p
import "os"
func a() { root := "."; _ = root }
func census(root string) { os.ReadDir(root) }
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
		result := find(dir, tracked)
		if !reflect.DeepEqual(result.listings, []string{"pkg/walk.go:5"}) || len(result.failures) != 0 {
			t.Fatalf("find = %+v, want the one listing pkg/walk.go:5 and no failure", result)
		}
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
	result := find(dir, tracked)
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
