package testcheckout

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func Dir(t testing.TB) string {
	t.Helper()
	dir, err := Find()
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func In(t testing.TB, dir string) string {
	t.Helper()
	if filepath.IsAbs(dir) {
		return dir
	}
	return filepath.Join(Dir(t), dir)
}

func Path(dir string) (string, error) {
	if filepath.IsAbs(dir) || os.Getenv("TEST_SRCDIR") == "" || os.Getenv("TEST_WORKSPACE") == "" {
		return dir, nil
	}
	base, err := Find()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, dir), nil
}

func Find() (string, error) {
	srcdir, workspace := os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE")
	target := os.Getenv("TEST_TARGET")
	pkg, _, found := strings.Cut(strings.TrimLeft(target, "@"), ":")
	if srcdir == "" || workspace == "" || !found || !strings.HasPrefix(pkg, "//") {
		wd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("read the working directory: %w", err)
		}
		return wd, nil
	}
	if tree := os.Getenv("LEGION_TEST_CHECKOUT"); tree != "" {
		return filepath.Join(tree, strings.TrimPrefix(pkg, "//")), nil
	}
	root := filepath.Join(srcdir, workspace)
	anchor, err := filepath.EvalSymlinks(filepath.Join(root, "packages/envoy/testcheckout/testcheckout.go"))
	if err != nil {
		return "", fmt.Errorf("%s names no source_tree tool and its runfiles %s link to no checkout: %w", target, root, err)
	}
	return filepath.Join(filepath.Dir(anchor), "../../..", strings.TrimPrefix(pkg, "//")), nil
}

func Runfile(path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	srcdir, workspace := os.Getenv("TEST_SRCDIR"), os.Getenv("TEST_WORKSPACE")
	if srcdir == "" || workspace == "" {
		return path
	}
	return filepath.Join(srcdir, workspace, path)
}

// BazelBuilt is the path of rel inside the runfiles entry that the environment variable name gives,
// or of the entry itself where rel is empty. A test's Bazel target names there, with
// $(rlocationpath ...), a main-repository target that only Bazel builds, such as a bun bundle, and
// declares it in its data.
// Outside Bazel, where TEST_SRCDIR is unset, nothing builds that target, so the test skips with a
// reason that names the variable and the --bazel run of the target.
// Under Bazel the test fails at once when the variable is unset, when its value is not a path
// inside TEST_SRCDIR, when rel is not a path inside that entry, or when the path is not a regular
// file (a symbolic link to one counts).
// Call it before the test starts servers or waits, so that neither case waits for a deadline.
func BazelBuilt(t testing.TB, name, rel string) string {
	t.Helper()
	root := os.Getenv("TEST_SRCDIR")
	if root == "" {
		t.Skipf("%s names a file that only Bazel builds, and TEST_SRCDIR is unset, so this test runs outside Bazel: run its target with --bazel", name)
	}
	value := os.Getenv(name)
	if value == "" {
		t.Fatalf("%s is unset under Bazel (TEST_SRCDIR=%s): the test's target names the built file there with $(rlocationpath ...)", name, root)
	}
	entry := filepath.FromSlash(value)
	if !filepath.IsLocal(entry) || filepath.Clean(entry) == "." {
		t.Fatalf("%s=%q names no path inside TEST_SRCDIR (%s)", name, value, root)
	}
	child := filepath.FromSlash(rel)
	if child != "" && (!filepath.IsLocal(child) || filepath.Clean(child) == ".") {
		t.Fatalf("%s=%q: %q must name a file relative to the runfiles entry", name, value, rel)
	}
	path := filepath.Join(root, entry, child)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("%s=%q: %v", name, value, err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("%s=%q: %q is not a regular file", name, value, path)
	}
	return path
}

// RepositoryRoot is the directory the repository's files start at, for a test that reads files
// outside its own package. Under Bazel it is the root of the test's runfiles tree (Runfile), which
// holds the files the target declares and no other, so a read of an undeclared file fails; under
// go test it is the checkout's root, found by climbing out of the package's directory to the
// directory that holds .git or .jj.
func RepositoryRoot(t testing.TB) string {
	t.Helper()
	if runfiles := Runfile(""); runfiles != "" {
		return runfiles
	}
	here := Dir(t)
	for directory := here; ; {
		for _, marker := range []string{".git", ".jj"} {
			if _, err := os.Stat(filepath.Join(directory, marker)); err == nil {
				return directory
			}
		}
		parent := filepath.Dir(directory)
		if parent == directory {
			t.Fatalf("no repository root above %s", here)
		}
		directory = parent
	}
}

// FromRoot is the path of a file of this repository from the running test's own directory, at
// whatever depth below the root that directory stands. Under Bazel the root is that of the runfiles.
func FromRoot(path string) string {
	up := "."
	for range 16 {
		if info, err := os.Stat(filepath.Join(up, "packages")); err == nil && info.IsDir() {
			break
		}
		up = filepath.Join(up, "..")
	}
	return filepath.Join(up, filepath.FromSlash(path))
}
