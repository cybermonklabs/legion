package modeltools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// declaredLayout writes the files bazel/tools/defs.bzl's model_tools names: Quint, the three row
// files, and under QUINT_HOME and JAVA_HOME the evaluator, Apalache's jar and java, at the versions
// the rows give; it sets each variable and returns QUINT_HOME. An installer that ran would fail:
// the tools directory names a file, which ToolsDir refuses.
func declaredLayout(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	write := func(path, text string) string {
		t.Helper()
		full := filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
		return full
	}
	home := filepath.Join(dir, "home")
	t.Setenv("QUINT", write("quint", "#!/bin/sh\n"))
	t.Setenv("QUINT_HOME", home)
	t.Setenv("JAVA_HOME", filepath.Join(dir, "jre"))
	t.Setenv("QUINT_ROW", write("rows/quint", "quint 0.35.0 d1\n"))
	t.Setenv("QUINT_EVALUATOR_ROW", write("rows/evaluator", "quint-evaluator 0.8.0 d2\n"))
	t.Setenv("APALACHE_ROW", write("rows/apalache", "apalache 0.62.4 d3\n"))
	t.Setenv("MODELS_TOOLS_DIR", write("not-a-directory", ""))
	write("home/rust-evaluator-v0.8.0/quint_evaluator", "")
	write("home/apalache-dist-0.62.4/apalache/lib/apalache.jar", "")
	write("jre/bin/java", "")
	return home
}

// A target that declares the model tools gets their settings with no installer run, each version
// from its row, and with Java the runtime and Apalache's version too.
func TestDeclaredToolsAreReadFromTheTargetsVariablesAndRows(t *testing.T) {
	home := declaredLayout(t)
	values, err := Tools(context.Background(), t.TempDir(), true, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"QUINT": os.Getenv("QUINT"), "QUINT_VERSION": "0.35.0", "QUINT_HOME": home,
		"QUINT_EVALUATOR_VERSION": "0.8.0", "JAVA_HOME": os.Getenv("JAVA_HOME"), "APALACHE_VERSION": "0.62.4",
	}
	if fmt.Sprint(values) != fmt.Sprint(want) {
		t.Fatalf("settings %v, want %v", values, want)
	}
}

// A declared layout that lacks a file the settings lead to, or a variable, is refused naming it,
// rather than leaving Quint to fetch what it cannot find.
func TestDeclaredToolsRefuseAMissingFileOrVariable(t *testing.T) {
	for _, row := range []struct{ name, remove, unset, want string }{
		{name: "evaluator", remove: "rust-evaluator-v0.8.0/quint_evaluator", want: "quint_evaluator"},
		{name: "Apalache", remove: "apalache-dist-0.62.4/apalache/lib/apalache.jar", want: "apalache.jar"},
		{name: "JAVA_HOME", unset: "JAVA_HOME", want: "JAVA_HOME is unset"},
		{name: "a row", unset: "APALACHE_ROW", want: "APALACHE_ROW is unset"},
	} {
		t.Run(row.name, func(t *testing.T) {
			home := declaredLayout(t)
			if row.remove != "" {
				if err := os.Remove(filepath.Join(home, row.remove)); err != nil {
					t.Fatal(err)
				}
			}
			if row.unset != "" {
				t.Setenv(row.unset, "")
			}
			_, err := Tools(context.Background(), t.TempDir(), true, io.Discard)
			if err == nil || !strings.Contains(err.Error(), row.want) {
				t.Fatalf("error %v, want one naming %q", err, row.want)
			}
		})
	}
	// Without Java, neither the runtime nor Apalache is read.
	home := declaredLayout(t)
	t.Setenv("JAVA_HOME", "")
	if err := os.Remove(filepath.Join(home, "apalache-dist-0.62.4/apalache/lib/apalache.jar")); err != nil {
		t.Fatal(err)
	}
	if _, err := Tools(context.Background(), t.TempDir(), false, io.Discard); err != nil {
		t.Fatalf("without Java: %v", err)
	}
}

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

func TestSharedColdToolsDirectorySerializesInstallers(t *testing.T) {
	t.Setenv("QUINT_ROW", "")
	root := t.TempDir()
	dir := filepath.Join(root, "cold tools")
	t.Setenv("MODELS_TOOLS_DIR", dir)
	script := filepath.Join(root, installer)
	if err := os.MkdirAll(filepath.Dir(script), 0o755); err != nil {
		t.Fatal(err)
	}
	const fake = `set -eu
dir=$1
mkdir "$dir/installing"
trap 'rmdir "$dir/installing"' EXIT
if [[ ! -f "$dir/installed" ]]; then
  touch "$dir/entered"
  while [[ ! -f "$dir/release" ]]; do sleep 0.02; done
  touch "$dir/installed"
fi
printf 'QUINT=%s/quint\nQUINT_VERSION=1\nQUINT_HOME=%s/home\nQUINT_EVALUATOR_VERSION=2\n' "$dir" "$dir"
`
	if err := os.WriteFile(script, []byte(fake), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := Tools(ctx, root, false, io.Discard)
		done <- err
	}()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		if _, err := os.Stat(filepath.Join(dir, "entered")); err == nil {
			break
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			t.Fatalf("first installer returned before the release: %v", err)
		case <-ctx.Done():
			t.Fatal("first installer never entered")
		case <-ticker.C:
		}
	}
	blocked, stop := context.WithTimeout(ctx, time.Second)
	_, err := Tools(blocked, root, false, io.Discard)
	stop()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("second installer tried to enter the first's cold install: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "release"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := Tools(ctx, root, false, io.Discard); err != nil {
		t.Fatalf("runner could not verify the published install: %v", err)
	}
}
