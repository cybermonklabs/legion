package main

import (
	"reflect"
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
	other := packageConstants(t, `package p
const root = "."
`)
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

func packageConstants(t *testing.T, source string) map[string]string {
	t.Helper()
	constants, err := fileConstants("q.go", []byte(source))
	if err != nil {
		t.Fatal(err)
	}
	return constants
}
