package testcheckout

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunfile(t *testing.T) {
	t.Setenv("TEST_SRCDIR", "/runfiles")
	t.Setenv("TEST_WORKSPACE", "_main")

	if got, want := Runfile("packages/envoy/a.go"), "/runfiles/_main/packages/envoy/a.go"; got != want {
		t.Errorf("Runfile(relative) = %q, want %q", got, want)
	}
	if got, want := Runfile("/abs/path/a.go"), "/abs/path/a.go"; got != want {
		t.Errorf("Runfile(abs) = %q, want %q", got, want)
	}

	t.Setenv("TEST_SRCDIR", "")
	if got, want := Runfile("packages/envoy/a.go"), "packages/envoy/a.go"; got != want {
		t.Errorf("Runfile without TEST_SRCDIR = %q, want %q", got, want)
	}
}

func TestFindAndInUnderBazelReadTheDeclaredTree(t *testing.T) {
	tree := t.TempDir()
	t.Setenv("TEST_SRCDIR", t.TempDir())
	t.Setenv("TEST_WORKSPACE", "_main")
	t.Setenv("TEST_TARGET", "@@//packages/envoy/testcheckout:testcheckout_test")
	t.Setenv("LEGION_TEST_CHECKOUT", tree)

	wantDir := filepath.Join(tree, "packages/envoy/testcheckout")
	if got := Dir(t); got != wantDir {
		t.Errorf("Dir(t) = %q, want %q", got, wantDir)
	}
	if got, want := In(t, ".."), filepath.Join(tree, "packages/envoy"); got != want {
		t.Errorf("In(t, ..) = %q, want %q", got, want)
	}
	if got, want := In(t, "/abs/dir"), "/abs/dir"; got != want {
		t.Errorf("In(t, abs) = %q, want %q", got, want)
	}
	if got, err := Path("../listener"); err != nil || got != filepath.Join(tree, "packages/envoy/testcheckout/../listener") {
		t.Errorf("Path(../listener) = %q, %v, want it under the tree", got, err)
	}
}

// With no declared tree, Find answers the live checkout the runfiles' .bazelversion links to: the
// daemon's targets that name no source_tree still read it. With neither, it names source_tree.
func TestFindWithoutATreeReadsTheCheckout(t *testing.T) {
	checkout := t.TempDir()
	if err := os.WriteFile(filepath.Join(checkout, ".bazelversion"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	srcdir := t.TempDir()
	root := filepath.Join(srcdir, "_main")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(checkout, ".bazelversion"), filepath.Join(root, ".bazelversion")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_SRCDIR", srcdir)
	t.Setenv("TEST_WORKSPACE", "_main")
	t.Setenv("TEST_TARGET", "@@//packages/envoy/testcheckout:testcheckout_test")
	t.Setenv("LEGION_TEST_CHECKOUT", "")

	realCheckout, err := filepath.EvalSymlinks(checkout)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := Dir(t), filepath.Join(realCheckout, "packages/envoy/testcheckout"); got != want {
		t.Errorf("Dir(t) = %q, want %q", got, want)
	}
	if err := os.Remove(filepath.Join(root, ".bazelversion")); err != nil {
		t.Fatal(err)
	}
	if dir, err := Find(); err == nil || !strings.Contains(err.Error(), "source_tree") {
		t.Errorf("Find() with neither a tree nor a checkout link = %q, %v; want an error naming source_tree", dir, err)
	}
}
