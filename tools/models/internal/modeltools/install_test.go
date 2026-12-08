package modeltools

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestEmptyToolsDirUsesDefault(t *testing.T) {
	scratch := t.TempDir()
	t.Setenv("TMPDIR", scratch)
	t.Setenv("MODELS_TOOLS_DIR", "")
	dir, err := ToolsDir(scratch)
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
	// Umask is process-wide; this test must not run in parallel.
	for _, suffix := range []string{"//", "/.", "/./"} {
		t.Run(suffix, func(t *testing.T) {
			root := t.TempDir()
			want := filepath.Join(root, "parent", "tools")
			t.Setenv("MODELS_TOOLS_DIR", want+suffix)
			mask := syscall.Umask(0o002)
			defer syscall.Umask(mask)

			dir, err := ToolsDir(root)
			if err != nil || dir != want {
				t.Fatalf("ToolsDir(%q) = %q, %v; want %q", want+suffix, dir, err, want)
			}
			info, err := os.Stat(dir)
			if err != nil {
				t.Fatal(err)
			}
			if got := info.Mode().Perm(); got != 0o700 {
				t.Fatalf("mode = %04o, want 0700", got)
			}
		})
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
	dir, err := ToolsDir(root)
	if err != nil || dir != want {
		t.Fatalf("ToolsDir = %q, %v; want %q", dir, err, want)
	}
	if err := os.Chmod(want, 0o770); err != nil {
		t.Fatal(err)
	}
	_, err = ToolsDir(root)
	wantError := fmt.Sprintf("tools directory %q must be a directory you own and not writable by group or others", root+"/link/../tools")
	if err == nil || err.Error() != wantError {
		t.Fatalf("ToolsDir error = %v; want %q", err, wantError)
	}
}

func TestRelativeToolsDirStartsAtRepositoryRoot(t *testing.T) {
	root := t.TempDir()
	t.Chdir(t.TempDir())
	t.Setenv("MODELS_TOOLS_DIR", "elsewhere/my-tools")
	dir, err := ToolsDir(root)
	want := filepath.Join(root, "elsewhere", "my-tools")
	if err != nil || dir != want {
		t.Fatalf("ToolsDir = %q, %v; want %q", dir, err, want)
	}
}

func writePreparation(t *testing.T, root, body string) {
	t.Helper()
	path := filepath.Join(root, ".github/actions/install-model-tools/prepare-conftest.sh")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("set -eu\n"+body+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestToolsRefusesInvalidPreparation(t *testing.T) {
	for _, tc := range []struct {
		name, preparation, want string
	}{
		{"failure", "echo deliberate-preparation-failure >&2; exit 17", "model tools prerequisite preparation exited 17"},
		{"missing", "printf '%s\\n' /no/such/conftest", "unexpected model tools prerequisite output"},
		{"relative", "printf '%s\\n' bin/conftest", "unexpected model tools prerequisite output"},
		{"empty", ":", "unexpected model tools prerequisite output"},
		{"contaminated", "printf 'diagnostic\\n/bin/true\\n'", "unexpected model tools prerequisite output"},
		{"extra-newline", "printf '/bin/true\\n\\n'", "unexpected model tools prerequisite output"},
		{"not-executable", "printf '%s\\n' \"$0\"", "unexpected model tools prerequisite output"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writePreparation(t, root, tc.preparation)
			marker := filepath.Join(root, "installer-ran")
			if err := os.WriteFile(filepath.Join(root, installer), []byte(fmt.Sprintf("touch %q\nexit 29\n", marker)), 0o644); err != nil {
				t.Fatal(err)
			}
			t.Setenv("MODELS_TOOLS_DIR", filepath.Join(root, "tools"))
			var stdout, stderr bytes.Buffer
			err := Install(t.Context(), root, false, &stdout, &stderr)
			if err == nil || !strings.Contains(err.Error(), tc.want) || stdout.Len() != 0 {
				t.Fatalf("error=%v stdout=%q stderr=%q", err, &stdout, &stderr)
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatalf("installer ran after preparation refusal: %v", err)
			}
			if tc.name == "failure" && stderr.String() != "deliberate-preparation-failure\n" {
				t.Fatalf("preparation diagnostic=%q", &stderr)
			}
		})
	}
}

func TestToolsPreservesInstallerRefusalsAfterPreparation(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
	}{
		{"status", "exit 29", "model tools installer exited 29"},
		{"diagnostic", "echo diagnostic", "unexpected model tools installer output"},
		{"omitted", "printf 'QUINT_VERSION=1\\nQUINT_HOME=/home\\nQUINT_EVALUATOR_VERSION=2\\n'", "model tools installer omitted QUINT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writePreparation(t, root, "printf '%s\\n' /bin/true")
			if err := os.WriteFile(filepath.Join(root, installer), []byte(tc.body), 0o644); err != nil {
				t.Fatal(err)
			}
			t.Setenv("MODELS_TOOLS_DIR", filepath.Join(root, "tools"))
			var stdout bytes.Buffer
			err := Install(t.Context(), root, false, &stdout, io.Discard)
			if err == nil || !strings.Contains(err.Error(), tc.want) || stdout.Len() != 0 {
				t.Fatalf("error=%v stdout=%q", err, &stdout)
			}
		})
	}
}
