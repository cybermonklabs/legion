// Package testcheckout names the source directory of the package whose test is running, for a
// test that runs the go command (go build, go list, go run, go test -c) there or reads the
// package's sources with go/build or go/packages.
//
// Under go test that is the test's working directory: go test starts a test binary in its
// package's directory. Under Bazel a test runs in its package's directory of its runfiles tree,
// which holds links to the files its target declares, where a go command finds no module and
// go:embed refuses a link. Dir is then the package's directory of LEGION_TEST_CHECKOUT, the tree of
// real files with-tools.sh copies the target's declared files into when the target names the
// source_tree tool (bazel/tools/defs.bzl), joined with the package of the test target Bazel runs
// ($TEST_TARGET). Such a target runs in the sandbox, and a file it does not declare is absent from
// the tree. A target that names no source_tree reads the live checkout instead: the directory of
// the checkout's .bazelversion, which every test's runfiles link to (//:bazel_pins). Every Envoy
// target that reads its sources names source_tree; the daemon's targets that still read the
// checkout run outside the sandbox until they do. A copy of the test binary the test starts
// inherits the variables, wherever it runs.
package testcheckout

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Dir is the checkout's directory of the running test's package (the package doc says which).
func Dir(t testing.TB) string {
	t.Helper()
	dir, err := Find()
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// In is dir as a go command run from the checkout reads it: dir itself when it is absolute, else
// dir from Dir, so a directory a test names relative to its own package ("..", "../listener") is
// the checkout's.
func In(t testing.TB, dir string) string {
	t.Helper()
	if filepath.IsAbs(dir) {
		return dir
	}
	return filepath.Join(Dir(t), dir)
}

// Path is dir, a directory relative to the test's own package, as a reader of the package's
// sources (go/build, go/packages, the source importer) must name it: dir unchanged under go test,
// and the checkout's copy of it under Bazel, where the runfiles hold only the target's files.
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

// Find is Dir for a caller that has no testing.TB: the directory, or why it cannot be read.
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
	pins, err := filepath.EvalSymlinks(filepath.Join(root, ".bazelversion"))
	if err != nil {
		return "", fmt.Errorf("%s names no source_tree tool and its runfiles %s link to no checkout: %w", target, root, err)
	}
	return filepath.Join(filepath.Dir(pins), strings.TrimPrefix(pkg, "//")), nil
}

// Runfile is path as a file in a test's runfiles tree: path unchanged when it is absolute (under
// go test, where runtime.Caller names the source on disk) or when Bazel's runfiles environment is
// absent, else path under $TEST_SRCDIR/$TEST_WORKSPACE (under Bazel, where runtime.Caller names
// the file from the workspace root).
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
