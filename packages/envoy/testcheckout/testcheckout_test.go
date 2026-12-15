package testcheckout

import (
	"os"
	"path/filepath"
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

func TestFindAndInUnderBazel(t *testing.T) {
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

	realCheckout, err := filepath.EvalSymlinks(checkout)
	if err != nil {
		t.Fatal(err)
	}
	wantDir := filepath.Join(realCheckout, "packages/envoy/testcheckout")
	if got := Dir(t); got != wantDir {
		t.Errorf("Dir(t) = %q, want %q", got, wantDir)
	}
	if got, want := In(t, ".."), filepath.Join(realCheckout, "packages/envoy"); got != want {
		t.Errorf("In(t, ..) = %q, want %q", got, want)
	}
	if got, want := In(t, "/abs/dir"), "/abs/dir"; got != want {
		t.Errorf("In(t, abs) = %q, want %q", got, want)
	}
}
