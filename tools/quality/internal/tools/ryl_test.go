//ci:reads .ryl.toml the ryl integration fixture uses the report's rules
//ci:reads tools/quality/npm/package.json ryl integration installs the pinned npm tools
//ci:reads tools/quality/npm/bun.lock ryl integration installs the pinned npm tools
package tools

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/quality/internal/diag"
	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

func TestRylParsesWarningsAndErrors(t *testing.T) {
	for _, tc := range []struct {
		name, rule, path, message string
		line                      int
	}{
		{"warnings", "truthy", "warning.yaml", "truthy value should be one of [false, true]", 2},
		{"errors", "key-duplicates", "error.yaml", `duplication of key "a" in mapping`, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := rylParse(rylCapture(t, tc.name), "/lint")
			if err != nil {
				t.Fatal(err)
			}
			want := []diag.Finding{{Tool: "ryl", Rule: tc.rule, Path: tc.path, Line: tc.line, Message: tc.message}}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("findings = %+v, want %+v", got, want)
			}
		})
	}
}

func TestRylSyntaxIsUnreadable(t *testing.T) {
	_, err := rylParse(rylCapture(t, "syntax"), "/lint")
	var unreadable *run.Unreadable
	if !errors.As(err, &unreadable) || !strings.Contains(err.Error(), "syntax") {
		t.Fatalf("err = %v, want syntax Unreadable", err)
	}
}

func TestRylReadErrorOnStderrIsUnreadable(t *testing.T) {
	out := rylCapture(t, "missing")
	// The command prints the error on both streams. Keep stdout empty to prove stderr alone fails.
	out.Stdout = nil
	_, err := rylParse(out, "/lint")
	var unreadable *run.Unreadable
	if !errors.As(err, &unreadable) || !strings.Contains(err.Error(), "failed to read missing.yaml") {
		t.Fatalf("err = %v, want read-error Unreadable", err)
	}
}

func TestRylMalformedOutputAndExit2AreUnreadable(t *testing.T) {
	for _, out := range []output{{Stdout: []byte("not a diagnostic\n")}, {Exit: 2}, {Stdout: []byte("a.yaml:0:1: [error] bad (rule)\n")}} {
		_, err := rylParse(out, "/lint")
		var unreadable *run.Unreadable
		if !errors.As(err, &unreadable) {
			t.Fatalf("output = %+v; err = %v, want Unreadable", out, err)
		}
	}
}

func TestRylPathWithGlobCharactersIsLiteral(t *testing.T) {
	requireTools(t, "bun", "git")
	rylIntegration(t, "docs/a[1] b.yaml")
}

func TestIntegrationRyl(t *testing.T) {
	requireTools(t, "bun", "git")
	rylIntegration(t, "sample.yaml")
}

func rylCapture(t *testing.T, name string) output {
	t.Helper()
	// Captured with <npm>/node_modules/.bin/ryl check --no-cache -c .ryl.toml -f parsable -o -
	// over warning.yaml (on:\n  enabled: yes\n), error.yaml (a: 1\na: 2\n),
	// syntax.yaml (a: [1, 2\nb: 3\n), or the absent missing.yaml.
	data, err := os.ReadFile("testdata/ryl/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var captured struct {
		Stdout, Stderr string
		Exit           int
	}
	if err := json.Unmarshal(data, &captured); err != nil {
		t.Fatal(err)
	}
	return output{Stdout: []byte(captured.Stdout), Stderr: []byte(captured.Stderr), Exit: captured.Exit}
}

func rylIntegration(t *testing.T, path string) {
	t.Helper()
	files := map[string]string{path: "on:\n  enabled: true\n", "package.json": `{"private":true,"devDependencies":{"typescript":"5.9.3"}}`}
	for _, name := range []string{"package.json", "bun.lock"} {
		data, err := os.ReadFile(filepath.Join("..", "..", "npm", name))
		if err != nil {
			t.Fatal(err)
		}
		files["tools/quality/npm/"+name] = string(data)
	}
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "..", ".ryl.toml"))
	if err != nil {
		t.Fatal(err)
	}
	files[".ryl.toml"] = string(data)
	root := testgit.Init(t, files)
	base := testgit.Git(t, root, "rev-parse", "HEAD")
	baseRoot := filepath.Join(t.TempDir(), "base")
	testgit.Git(t, root, "worktree", "add", "--detach", baseRoot, base)
	head := testgit.Commit(t, root, map[string]string{path: "on:\n  enabled: yes\n"}, nil, "plant a truthy value")
	env := run.Env{Repo: root, BaseRoot: baseRoot, HeadRoot: root, Base: base, Head: head, Temp: t.TempDir(), Cache: integrationCache(t), Config: func(name string) string { return filepath.Join(baseRoot, name) }}
	tool := NewRyl()
	plan, err := tool.Plan(context.Background(), env, []string{path}, []string{path}, false)
	if err != nil {
		t.Fatal(err)
	}
	before, err := tool.Run(context.Background(), env, run.Side{Name: "base", Root: baseRoot, Files: []string{path}}, plan)
	if err != nil {
		t.Fatal(err)
	}
	after, err := tool.Run(context.Background(), env, run.Side{Name: "head", Root: root, Files: []string{path}}, plan)
	if err != nil {
		t.Fatal(err)
	}
	if before.Version != tool.Pin() || after.Version != tool.Pin() || before.Inputs != 1 || after.Inputs != 1 || len(before.Findings) != 0 || len(after.Findings) != 1 {
		t.Fatalf("base = %+v; head = %+v; want pinned versions, one input each, zero base and one head finding", before, after)
	}
	got := after.Findings[0]
	if got.Rule != "truthy" || got.Path != path || got.Line != 2 {
		t.Fatalf("head finding = %+v, want truthy on %s:2", got, path)
	}
}
