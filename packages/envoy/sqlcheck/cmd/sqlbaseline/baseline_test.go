package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

func put(t *testing.T, root, name, text string) {
	t.Helper()
	file := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func gitTest(t *testing.T, root string, args ...string) string {
	t.Helper()
	c := exec.CommandContext(t.Context(), "git", args...)
	c.Dir = root
	c.Env = append(os.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=Baseline test", "GIT_AUTHOR_EMAIL=baseline@example.com",
		"GIT_COMMITTER_NAME=Baseline test", "GIT_COMMITTER_EMAIL=baseline@example.com")
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestTheBaselineOnlyShrinks(t *testing.T) {
	const registry = "package sqlcheck\nconst placeRule = \"place\"\nconst ownerRule = \"owner\"\n"
	const oldLine = "place func Handle sites=2 writes=entries\n"
	config := func(platform, baseline string) string {
		return `linters:
  settings:
    depguard:
      rules:
        dispatch-pgx-in-stores:
          files:
            - $all
            # platform
            - '!**/one/**'
` + platform + `            # baseline
            - '!**/two.go'
` + baseline
	}
	for _, tc := range []struct {
		name, baseRegistry, oldLine, headLine, moved, platform, baseline, want string
	}{
		{name: "new line", baseRegistry: registry, oldLine: oldLine, headLine: oldLine + "place func Other sites=1 writes=\n", want: "new baseline line"},
		{name: "raised count", baseRegistry: registry, oldLine: oldLine, headLine: "place func Handle sites=3 writes=entries\n", want: "site count rose from 2 to 3"},
		{name: "new write target", baseRegistry: registry, oldLine: oldLine, headLine: "place func Handle sites=2 writes=entries,logs\n", want: "new baseline line"},
		{name: "lowered count", baseRegistry: registry, oldLine: oldLine, headLine: "place func Handle sites=1 writes=entries\n"},
		{name: "moved holder", baseRegistry: registry, oldLine: oldLine, moved: oldLine},
		{name: "duplicate holder in a new file", baseRegistry: registry, oldLine: oldLine, headLine: oldLine, moved: oldLine, want: "new baseline line"},
		{name: "initial registry absent", headLine: oldLine},
		{name: "first line of newly registered rule", baseRegistry: registry, oldLine: oldLine, headLine: oldLine + "dynamic func Handle sites=1 writes=\n"},
		{name: "base knows rule but has no line", baseRegistry: registry, headLine: oldLine, want: "new baseline line"},
		{name: "new function line", baseRegistry: registry, moved: "owner function write_logs writes=logs\n", want: "new baseline line"},
		{name: "new platform glob", baseRegistry: registry, platform: "            - '!**/new/**'\n", want: "new dispatch-pgx-in-stores exemption"},
		{name: "new baseline glob", baseRegistry: registry, baseline: "            - '!**/new.go'\n", want: "new dispatch-pgx-in-stores exemption"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := t.TempDir()
			gitTest(t, r, "init", "--quiet", "--template=")
			if tc.baseRegistry != "" {
				put(t, r, registryPath, tc.baseRegistry)
			}
			const first = tables.BaselineDir + "/api.txt"
			put(t, r, first, tc.oldLine)
			put(t, r, boundariesPath, config("", ""))
			gitTest(t, r, "add", ".")
			// Create a base commit object without making or changing a branch.
			base := gitTest(t, r, "commit-tree", gitTest(t, r, "write-tree"), "-m", "base")
			put(t, r, first, tc.headLine)
			if tc.moved != "" {
				file := "moved/handler.txt"
				if strings.HasPrefix(tc.moved, "owner function") {
					file = "functions.txt"
				}
				put(t, r, tables.BaselineDir+"/"+file, tc.moved)
			}
			put(t, r, boundariesPath, config(tc.platform, tc.baseline))
			var out bytes.Buffer
			err := run(t.Context(), []string{"-check", "-root", r, "-base", base}, &out, &out)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("-check: got %v, want %q; output: %s", err, tc.want, out.String())
			}
		})
	}
}

func TestBaselineInitAddsANewRuleAndRefusesAnExistingOne(t *testing.T) {
	root := t.TempDir()
	put(t, root, "packages/envoy/go.mod", "module example.com/sqlbaseline-fixture\n\ngo 1.27.3\n")
	put(t, root, ".dispatch/architecture/dispatch-server.md", "---\ntitle: Dispatch\n---\nThe server.\n")
	put(t, root, ".dispatch/architecture/dispatch-api.md", "---\nparent: dispatch-server\npaths: [packages/envoy/api]\n---\nThe API.\n")
	const code = "packages/envoy/api/api.go"
	put(t, root, code, `package api
func Kept() {
	_ = "select 1; select 2"
	_ = "select 3"
}
func Obsolete() { _ = "select 4" }
`)
	put(t, root, tables.BaselineDir+"/api.txt", "dynamic func Obsolete sites=1 writes=\n")
	var out bytes.Buffer
	call := func(args ...string) error {
		out.Reset()
		return run(t.Context(), append(append([]string{"-root", root}, args...), "./api"), &out, &out)
	}
	check := func(want string) {
		t.Helper()
		actual, err := os.ReadFile(filepath.Join(root, tables.BaselineDir, "api.txt"))
		if err != nil || string(actual) != want {
			t.Fatalf("baseline got %q, %v; want %q", actual, err, want)
		}
	}
	if err := call("-list"); err != nil || strings.Count(out.String(), " func Kept ") != 3 || !strings.Contains(out.String(), `func Kept "select 2"`) {
		t.Fatalf("-list: got %v\n%s", err, out.String())
	}
	if err := call("-baseline-init", "place"); err != nil {
		t.Fatal(err)
	}
	const initial = "dynamic func Obsolete sites=1 writes=\nplace func Kept sites=2 writes=\nplace func Obsolete sites=1 writes=\n"
	check(initial)
	if err := call("-baseline-init", "place"); err == nil || !strings.Contains(err.Error(), `rule "place" already has a baseline`) {
		t.Errorf("repeating init: got %v", err)
	}
	check(initial)
	put(t, root, code, `package api
func Kept() { _ = "select 5" }
func NewHolder() { _ = "select 6" }
`)
	if err := call("-baseline"); err != nil {
		t.Fatal(err)
	}
	check("place func Kept sites=1 writes=\n")
}
