package modeltools

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// declaredLayout mirrors the paths supplied by Bazel's model_tools tool.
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
	write("home/rust-evaluator-v0.8.0/quint_evaluator", "")
	write("home/apalache-dist-0.62.4/apalache/lib/apalache.jar", "")
	write("jre/bin/java", "")
	return home
}

// A target that declares the model tools gets their settings with no installer run, each version
// from its row, and with Java the runtime and Apalache's version too.
func TestDeclaredToolsAreReadFromTheTargetsVariablesAndRows(t *testing.T) {
	home := declaredLayout(t)
	values, err := Tools(true)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"QUINT": os.Getenv("QUINT"), "QUINT_VERSION": "0.35.0", "QUINT_HOME": home,
		"QUINT_EVALUATOR_VERSION": "0.8.0", "JAVA_HOME": os.Getenv("JAVA_HOME"), "APALACHE_VERSION": "0.62.4",
	}
	if !maps.Equal(values, want) {
		t.Fatalf("settings %v, want %v", values, want)
	}
}

// A declared layout that lacks a file the settings lead to, or a variable, is refused naming it,
// rather than leaving Quint to fetch what it cannot find.
func TestDeclaredToolsRefuseAMissingFileOrVariable(t *testing.T) {
	for _, row := range []struct{ name, remove, unset, want string }{
		{name: "evaluator", remove: "rust-evaluator-v0.8.0/quint_evaluator", want: "quint_evaluator"},
		{name: "Apalache", remove: "apalache-dist-0.62.4/apalache/lib/apalache.jar", want: "apalache.jar"},
		{name: "JAVA_HOME", unset: "JAVA_HOME", want: "JAVA_HOME must name an absolute runfiles path"},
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
			_, err := Tools(true)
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
	if _, err := Tools(false); err != nil {
		t.Fatalf("without Java: %v", err)
	}
}

func TestMissingQuintRowIsRefused(t *testing.T) {
	t.Setenv("QUINT_ROW", "")
	_, err := Tools(false)
	if err == nil || !strings.Contains(err.Error(), "QUINT_ROW is unset") {
		t.Fatalf("error = %v, want missing declared row", err)
	}
}
