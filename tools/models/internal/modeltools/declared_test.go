package modeltools

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

// declaredFixture writes a repository whose installer records that it ran and fails, a tool
// manifest pinning Quint 0.35.0, its evaluator 0.8.0 and Apalache 0.62.4, a quint on PATH, and a
// QUINT_HOME and JAVA_HOME laid out as install-model-tools lays them out. It returns the root, the
// quint, QUINT_HOME, JAVA_HOME and the file the installer writes when it runs.
func declaredFixture(t *testing.T) (root, quint, home, javaHome, ran string) {
	t.Helper()
	root = t.TempDir()
	ran = filepath.Join(root, "installer-ran")
	write(t, filepath.Join(root, installer), "touch "+ran+"\nexit 29\n", 0o644)
	write(t, filepath.Join(root, manifest.ToolRows), `tools:
  - name: quint
    version: 0.35.0
  - name: quint-evaluator
    version: 0.8.0
  - name: apalache
    version: 0.62.4
`, 0o644)
	bin := t.TempDir()
	quint = filepath.Join(bin, "quint")
	write(t, quint, "#!/bin/sh\n", 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	home, javaHome = t.TempDir(), t.TempDir()
	write(t, filepath.Join(home, "rust-evaluator-v0.8.0", "quint_evaluator"), "#!/bin/sh\n", 0o755)
	write(t, filepath.Join(home, "apalache-dist-0.62.4", "apalache", "bin", "apalache-mc"), "#!/bin/sh\n", 0o755)
	write(t, filepath.Join(home, "apalache-dist-0.62.4", "apalache", "lib", "apalache.jar"), "jar", 0o644)
	write(t, filepath.Join(javaHome, "bin", "java"), "#!/bin/sh\n", 0o755)
	t.Setenv(DeclaredEnv, "1")
	t.Setenv("QUINT_HOME", home)
	t.Setenv("JAVA_HOME", javaHome)
	return root, quint, home, javaHome, ran
}

func write(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func TestDeclaredToolsPrintTheInstallerLinesWithoutInstalling(t *testing.T) {
	for _, java := range []bool{false, true} {
		root, quint, home, javaHome, ran := declaredFixture(t)
		want := "QUINT=" + quint + "\nQUINT_VERSION=0.35.0\nQUINT_HOME=" + home + "\nQUINT_EVALUATOR_VERSION=0.8.0\n"
		if java {
			want += "JAVA_HOME=" + javaHome + "\nAPALACHE_VERSION=0.62.4\n"
		}
		var out bytes.Buffer
		if err := Install(t.Context(), root, java, &out, io.Discard); err != nil {
			t.Fatalf("java=%t: %v", java, err)
		}
		if out.String() != want {
			t.Fatalf("java=%t: got %q, want %q", java, out.String(), want)
		}
		if _, err := os.Stat(ran); err == nil {
			t.Fatalf("java=%t: the installer ran", java)
		}
	}
}

// Each spoil breaks one tool of the fixture and returns what the refusal must name.
func TestDeclaredToolsRefuseAToolThatIsNotWhereTheInstallerPutsIt(t *testing.T) {
	for name, tc := range map[string]struct {
		java  bool
		spoil func(t *testing.T, home, javaHome string) string
	}{
		"evaluator": {false, func(t *testing.T, home, _ string) string {
			path := filepath.Join(home, "rust-evaluator-v0.8.0", "quint_evaluator")
			if err := os.Chmod(path, 0o644); err != nil {
				t.Fatal(err)
			}
			return "no executable " + path
		}},
		"apalache jar": {true, func(t *testing.T, home, _ string) string {
			path := filepath.Join(home, "apalache-dist-0.62.4", "apalache", "lib", "apalache.jar")
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			return "no file " + path
		}},
		"java": {true, func(t *testing.T, _, javaHome string) string {
			path := filepath.Join(javaHome, "bin", "java")
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			return "no executable " + path
		}},
		"QUINT_HOME": {false, func(t *testing.T, _, _ string) string {
			t.Setenv("QUINT_HOME", "")
			return "QUINT_HOME is unset"
		}},
		"JAVA_HOME": {true, func(t *testing.T, _, _ string) string {
			t.Setenv("JAVA_HOME", "relative")
			return `JAVA_HOME is "relative", which is not an absolute path`
		}},
		"quint": {false, func(t *testing.T, _, _ string) string {
			t.Setenv("PATH", t.TempDir())
			return "PATH holds no quint"
		}},
	} {
		t.Run(name, func(t *testing.T) {
			root, _, home, javaHome, ran := declaredFixture(t)
			want := tc.spoil(t, home, javaHome)
			_, err := Tools(t.Context(), root, tc.java, io.Discard)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("err = %v, want one naming %q", err, want)
			}
			if _, err := os.Stat(ran); err == nil {
				t.Fatal("the installer ran")
			}
		})
	}
}

func TestDeclaredToolsNeedEveryPinnedVersion(t *testing.T) {
	root, _, _, _, _ := declaredFixture(t)
	write(t, filepath.Join(root, manifest.ToolRows), "tools:\n  - name: quint\n    version: 0.35.0\n  - name: quint-evaluator\n    version: 0.8.0\n", 0o644)
	if _, err := Tools(t.Context(), root, false, io.Discard); err != nil {
		t.Fatalf("without Java the Apalache row is not read: %v", err)
	}
	_, err := Tools(t.Context(), root, true, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "has no version for apalache") {
		t.Fatalf("err = %v, want one naming the missing apalache row", err)
	}
}
