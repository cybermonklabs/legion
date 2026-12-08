// Package testcheckout names the checkout's directory of the package whose test is running, for a
// test that runs the go command (go build, go list, go run, go test -c) there.
//
// Under go test that is the test's working directory: go test starts a test binary in its
// package's directory. Under Bazel a test runs in its package's directory of its runfiles tree,
// which holds links to the files its target declares and nothing else, so a go command run there
// finds no module and none of the sources the package imports, and go:embed refuses a link. Dir is
// then the checkout's own directory of the package: the directory of the checkout's .bazelrc,
// which the runfiles of every test target link to (//:bazel_pins), joined with the package of
// the test target Bazel runs ($TEST_TARGET), as bazel/sh/checkout.sh finds the checkout. A copy
// of the test binary the test starts inherits both, wherever it runs. Such a target runs in the
// sandbox, which shows it the checkout read-only: the go command writes only its build cache, which
// CI keeps writable, and reads the module cache the job filled, with GOPROXY=off (docs/testing.md,
// "Running tests with Bazel"). Its data names what the go command reads.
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
	pkg, _, found := strings.Cut(strings.TrimLeft(os.Getenv("TEST_TARGET"), "@"), ":")
	if srcdir == "" || workspace == "" || !found || !strings.HasPrefix(pkg, "//") {
		wd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("read the working directory: %w", err)
		}
		return wd, nil
	}
	root := filepath.Join(srcdir, workspace)
	pins, err := filepath.EvalSymlinks(filepath.Join(root, ".bazelrc"))
	if err != nil {
		return "", fmt.Errorf("find the checkout the runfiles %s link to: %w", root, err)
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
