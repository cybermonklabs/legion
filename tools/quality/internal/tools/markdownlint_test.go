//ci:reads .markdownlint.jsonc the markdownlint integration fixture uses the report's rules
//ci:reads tools/quality/npm/package.json markdownlint integration installs the pinned npm tools
//ci:reads tools/quality/npm/bun.lock markdownlint integration installs the pinned npm tools
package tools

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/quality/internal/diag"
	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

func TestMarkdownlintParsesJSON(t *testing.T) {
	// Captured with bun <npm>/node_modules/markdownlint-cli2/markdownlint-cli2-bin.mjs :sample.md,
	// with the JSON formatter configured, over # A\n\n### B\n.
	data, err := os.ReadFile("testdata/markdownlint/findings.json")
	if err != nil {
		t.Fatal(err)
	}
	got, err := markdownlintParse(output{Stdout: []byte("markdownlint-cli2 v0.24.2 (markdownlint v0.42.2)\n"), Exit: 1}, data, "/lint")
	if err != nil {
		t.Fatal(err)
	}
	want := []diag.Finding{{Tool: "markdownlint", Rule: "MD001", Path: "sample.md", Line: 3, Message: "Heading levels should only increment by one level at a time: Expected: h2; Actual: h3"}}
	if got.Version != "0.24.2" || !reflect.DeepEqual(got.Findings, want) {
		t.Fatalf("result = %+v, want version 0.24.2 and %+v", got, want)
	}
}

func TestMarkdownlintExit2IsUnreadable(t *testing.T) {
	// Captured with bun <npm>/node_modules/markdownlint-cli2/markdownlint-cli2-bin.mjs :sample.md
	// in a directory whose .markdownlint.jsonc contains { invalid.
	data, err := os.ReadFile("testdata/markdownlint/invalid-config.json")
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
	out := output{Stdout: []byte(captured.Stdout), Stderr: []byte(captured.Stderr), Exit: captured.Exit}
	_, err = markdownlintParse(out, []byte("[]"), "/lint")
	var unreadable *run.Unreadable
	if !errors.As(err, &unreadable) || !strings.Contains(err.Error(), "exited 2") {
		t.Fatalf("err = %v, want Unreadable naming exit 2", err)
	}
}

func TestMarkdownlintMalformedOutputIsUnreadable(t *testing.T) {
	for _, data := range []string{"broken", "null", "{}", "[{}]"} {
		t.Run(data, func(t *testing.T) {
			_, err := markdownlintParse(output{Stdout: []byte("markdownlint-cli2 v0.24.2\n")}, []byte(data), "/lint")
			var unreadable *run.Unreadable
			if !errors.As(err, &unreadable) {
				t.Fatalf("err = %v, want Unreadable", err)
			}
		})
	}
	if _, err := markdownlintParse(output{}, []byte("[]"), "/lint"); err == nil {
		t.Fatal("missing version banner accepted")
	}
}

func TestMarkdownlintCopiesOnlyTheLintedFiles(t *testing.T) {
	root := testgit.Init(t, map[string]string{"docs/a.md": "# A\n\n### B\n", "docs/.markdownlint.jsonc": `{"MD001":false}`, ".markdownlint.jsonc": `{"MD001":false}`, "unrelated.md": "# Not selected\n"})
	config := filepath.Join(t.TempDir(), "base.jsonc")
	if err := os.WriteFile(config, []byte(`{"default":false,"MD001":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	env := run.Env{Temp: t.TempDir(), Config: func(string) string { return config }}
	dir, _, err := markdownlintTree(env, run.Side{Name: "head", Root: root, Files: []string{"docs/a.md"}}, "/npm")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	if err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() {
			rel, err := filepath.Rel(dir, path)
			if err != nil {
				return err
			}
			got = append(got, filepath.ToSlash(rel))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	want := []string{".markdownlint-cli2.jsonc", ".markdownlint.jsonc", "docs/a.md"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("temporary tree files = %q, want %q", got, want)
	}
	data, err := os.ReadFile(filepath.Join(dir, ".markdownlint.jsonc"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != `{"default":false,"MD001":true}` {
		t.Fatalf("temporary configuration = %s, want base rules", data)
	}
}

func TestMarkdownlintIgnoresTheHeadsOwnConfig(t *testing.T) {
	requireTools(t, "bun", "git")
	env, base, head := markdownlintFixture(t, "docs/a.md")
	testgit.Commit(t, env.HeadRoot, map[string]string{".markdownlint.jsonc": `{"default":false,"MD001":false}`, "docs/.markdownlint.jsonc": `{"MD001":false}`}, nil, "turn off the planted rule")
	markdownlintAssertChange(t, env, base, head)
}

func TestMarkdownlintPathWithGlobCharactersIsLiteral(t *testing.T) {
	requireTools(t, "bun", "git")
	env, base, head := markdownlintFixture(t, "docs/a[1] b.md")
	testgit.Write(t, head.Root, map[string]string{"docs/a1 b.md": "# A\n"})
	markdownlintAssertChange(t, env, base, head)
}

func TestIntegrationMarkdownlint(t *testing.T) {
	requireTools(t, "bun", "git")
	env, base, head := markdownlintFixture(t, "docs/a.md")
	markdownlintAssertChange(t, env, base, head)
}

func markdownlintFixture(t *testing.T, path string) (run.Env, run.Side, run.Side) {
	t.Helper()
	files := map[string]string{path: "# A\n\n## B\n", "package.json": `{"private":true,"devDependencies":{"typescript":"5.9.3"}}`}
	for _, name := range []string{"package.json", "bun.lock"} {
		data, err := os.ReadFile(filepath.Join("..", "..", "npm", name))
		if err != nil {
			t.Fatal(err)
		}
		files["tools/quality/npm/"+name] = string(data)
	}
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "..", ".markdownlint.jsonc"))
	if err != nil {
		t.Fatal(err)
	}
	files[".markdownlint.jsonc"] = string(data)
	root := testgit.Init(t, files)
	base := testgit.Git(t, root, "rev-parse", "HEAD")
	baseRoot := filepath.Join(t.TempDir(), "base")
	testgit.Git(t, root, "worktree", "add", "--detach", baseRoot, base)
	head := testgit.Commit(t, root, map[string]string{path: "# A\n\n### B\n"}, nil, "plant a heading increment")
	env := run.Env{Repo: root, BaseRoot: baseRoot, HeadRoot: root, Base: base, Head: head, Temp: t.TempDir(), Cache: integrationCache(t), Config: func(name string) string { return filepath.Join(baseRoot, name) }}
	return env, run.Side{Name: "base", Root: baseRoot, Files: []string{path}}, run.Side{Name: "head", Root: root, Files: []string{path}}
}

func markdownlintAssertChange(t *testing.T, env run.Env, base, head run.Side) {
	t.Helper()
	tool := NewMarkdownlint()
	plan, err := tool.Plan(context.Background(), env, base.Files, head.Files, false)
	if err != nil {
		t.Fatal(err)
	}
	before, err := tool.Run(context.Background(), env, base, plan)
	if err != nil {
		t.Fatal(err)
	}
	after, err := tool.Run(context.Background(), env, head, plan)
	if err != nil {
		t.Fatal(err)
	}
	if before.Version != tool.Pin() || after.Version != tool.Pin() || before.Inputs != 1 || after.Inputs != 1 || len(before.Findings) != 0 || len(after.Findings) != 1 {
		t.Fatalf("base = %+v; head = %+v; want pinned versions, one input each, zero base and one head finding", before, after)
	}
	got := after.Findings[0]
	if got.Rule != "MD001" || got.Path != head.Files[0] || got.Line != 3 {
		t.Fatalf("head finding = %+v, want MD001 on %s:3", got, head.Files[0])
	}
}
