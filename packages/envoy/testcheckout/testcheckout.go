package testcheckout

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Revision returns the first nonblank TESTED_SHA or GITHUB_SHA, trimmed of surrounding
// whitespace, or fallback unchanged when neither names a revision.
func Revision(fallback string) string {
	for _, name := range []string{"TESTED_SHA", "GITHUB_SHA"} {
		if revision := strings.TrimSpace(os.Getenv(name)); revision != "" {
			return revision
		}
	}
	return fallback
}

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
