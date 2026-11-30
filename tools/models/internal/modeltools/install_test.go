package modeltools

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestEmptyToolsDirUsesDefault(t *testing.T) {
	scratch := t.TempDir()
	t.Setenv("TMPDIR", scratch)
	t.Setenv("MODELS_TOOLS_DIR", "")
	dir, err := toolsDir(scratch)
	if err != nil {
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(filepath.Join(scratch, "legion-models-tools"))
	if err != nil {
		t.Fatal(err)
	}
	if dir != want {
		t.Fatalf("directory=%q, want %q", dir, want)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Fatalf("mode=%o", info.Mode().Perm())
	}
}

func TestToolsDirWithTrailingSeparatorsCreatesPrivateLeaf(t *testing.T) {
	root := t.TempDir()
	want := filepath.Join(root, "parent", "tools")
	t.Setenv("MODELS_TOOLS_DIR", want+"//")

	// Umask is process-wide; this test must not run in parallel.
	mask := syscall.Umask(0o002)
	dir, err := toolsDir(root)
	syscall.Umask(mask)
	if err != nil || dir != want {
		t.Fatalf("toolsDir = %q, %v; want %q", dir, err, want)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o700 {
		t.Fatalf("mode = %04o, want 0700", got)
	}
}

func TestToolsDirPreservesParentAfterSymlink(t *testing.T) {
	root := t.TempDir()
	t.Chdir(t.TempDir())
	real := filepath.Join(root, "real", "nested")
	if err := os.MkdirAll(real, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MODELS_TOOLS_DIR", "link/../tools")
	want := filepath.Join(root, "real", "tools")
	dir, err := toolsDir(root)
	if err != nil || dir != want {
		t.Fatalf("toolsDir = %q, %v; want %q", dir, err, want)
	}
	if err := os.Chmod(want, 0o770); err != nil {
		t.Fatal(err)
	}
	_, err = toolsDir(root)
	wantError := fmt.Sprintf("tools directory '%s/link/../tools' must be a directory you own and not writable by group or others", root)
	if err == nil || err.Error() != wantError {
		t.Fatalf("toolsDir error = %v; want %q", err, wantError)
	}
}

func TestRelativeToolsDirStartsAtRepositoryRoot(t *testing.T) {
	root := t.TempDir()
	t.Chdir(t.TempDir())
	t.Setenv("MODELS_TOOLS_DIR", "elsewhere/my-tools")
	dir, err := toolsDir(root)
	want := filepath.Join(root, "elsewhere", "my-tools")
	if err != nil || dir != want {
		t.Fatalf("toolsDir = %q, %v; want %q", dir, err, want)
	}
}

func TestReprEscapesNonPrintableRunes(t *testing.T) {
	for _, row := range []struct{ input, want string }{
		{"a\t\r\n\b\f\x7f\u00a0\u200b\U000e0001é 🐍", `'a\t\r\n\x08\x0c\x7f\xa0\u200b\U000e0001é 🐍'`},
		{`'`, `"'"`},
		{"'\"\\", "'\\'\"\\\\'"},
	} {
		if got := repr(row.input); got != row.want {
			t.Errorf("repr(%q) = %q, want %q", row.input, got, row.want)
		}
	}
}

func TestToolsPrintsInstallerLinesUnchanged(t *testing.T) {
	root := t.TempDir()
	script := filepath.Join(root, installer)
	if err := os.MkdirAll(filepath.Dir(script), 0o755); err != nil {
		t.Fatal(err)
	}
	const output = "QUINT=%s/quint\nQUINT_VERSION=1\nQUINT_HOME=%s/home\nQUINT_EVALUATOR_VERSION=2\n"
	const fake = `set -eu
 test "$#" -eq 1
 printf "` + output + `" "$1" "$1"
`
	if err := os.WriteFile(script, []byte(fake), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "tools with spaces")
	t.Setenv("MODELS_TOOLS_DIR", dir)
	var out bytes.Buffer
	if err := Install(t.Context(), root, false, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf(output, dir, dir); out.String() != want {
		t.Fatalf("got %q, want %q", out.String(), want)
	}
}
