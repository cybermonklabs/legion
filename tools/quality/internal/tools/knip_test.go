package tools

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/tools/quality/internal/census"
	"github.com/cybermonklabs/legion/tools/quality/internal/diag"
	"github.com/cybermonklabs/legion/tools/quality/internal/run"
	"github.com/cybermonklabs/legion/tools/quality/internal/testgit"
)

func knipCaptured(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "knip", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestKnipParsesCategories(t *testing.T) {
	got, err := knipParse(output{Stdout: knipCaptured(t, "unused.json"), Exit: 1})
	if err != nil {
		t.Fatal(err)
	}
	want := []diag.Finding{
		{Tool: census.Knip, Rule: "files", Path: "src/orphan.ts", Message: "src/orphan.ts", Anchor: "src/orphan.ts"},
		{Tool: census.Knip, Rule: "dependencies", Path: "package.json", Line: 7, Message: "left-pad", Anchor: "left-pad"},
		{Tool: census.Knip, Rule: "exports", Path: "src/util.ts", Line: 3, Message: "unused", Anchor: "unused"},
		{Tool: census.Knip, Rule: "types", Path: "src/util.ts", Line: 5, Message: "UnusedType", Anchor: "UnusedType"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("knipParse =\n%#v\nwant\n%#v", got, want)
	}
}

func TestKnipNamesAMemberWithItsParentAndADuplicateWithEachName(t *testing.T) {
	stdout := `{"issues":[{"file":"src/e.ts","owners":[{"name":"@team"}],"enumMembers":[{"namespace":"Color","name":"Red","line":2}],` +
		`"duplicates":[[{"name":"a","line":4},{"name":"b","line":5}]],"exports":[]}]}`
	got, err := knipParse(output{Stdout: []byte(stdout), Exit: 1})
	if err != nil {
		t.Fatal(err)
	}
	want := []diag.Finding{
		{Tool: census.Knip, Rule: "duplicates", Path: "src/e.ts", Line: 4, Message: "a, b", Anchor: "a, b"},
		{Tool: census.Knip, Rule: "enumMembers", Path: "src/e.ts", Line: 2, Message: "Color.Red", Anchor: "Color.Red"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("knipParse =\n%#v\nwant\n%#v", got, want)
	}
}

func TestKnipExit2IsUnreadable(t *testing.T) {
	_, err := knipParse(output{Stderr: knipCaptured(t, "broken-config.err"), Exit: 2})
	var u *run.Unreadable
	if !errors.As(err, &u) || !strings.Contains(u.Reason, "Invalid input") {
		t.Fatalf("err = %v, want *run.Unreadable with Knip's standard error", err)
	}
}

func TestKnipOutputThatDoesNotParseIsUnreadable(t *testing.T) {
	_, err := knipParse(output{Stdout: []byte("Unused files (1)\nsrc/orphan.ts\n"), Exit: 1})
	var u *run.Unreadable
	if !errors.As(err, &u) {
		t.Fatalf("err = %v, want *run.Unreadable", err)
	}
}

func TestIntegrationKnip(t *testing.T) {
	requireTools(t, "bun", "git")
	repo := prepareJSFixture(t, map[string]string{
		"knip.jsonc":       "{\n  // The fixture's one entry.\n  \"entry\": [\"src/index.ts\"],\n  \"project\": [\"src/**/*.ts\"]\n}\n",
		"src/index.ts":     "import { used } from \"./util\";\n\nconsole.log(used());\n",
		"src/util.ts":      "export const used = (): number => 1;\n",
		"tsconfig.json":    "{\n  \"compilerOptions\": { \"target\": \"ES2022\", \"module\": \"ESNext\", \"moduleResolution\": \"bundler\", \"noEmit\": true, \"types\": [] },\n  \"include\": [\"src\"]\n}\n",
		"src/unrelated.md": "# Not code\n",
	})
	base := testgit.Git(t, repo, "rev-parse", "HEAD")
	testgit.Commit(t, repo, map[string]string{
		"src/util.ts": "export const used = (): number => 1;\n\nexport const unused = (): number => 2;\n",
	}, nil, "plant an unused export")
	env := prepareJSEnv(t, repo, base)
	files := []string{"src/util.ts"}
	tool := NewKnip()
	ctx := context.Background()
	plan, err := tool.Plan(ctx, env, files, files, false)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.Whole {
		t.Fatalf("plan %#v, want Whole", plan)
	}
	before, err := tool.Run(ctx, env, run.Side{Name: "base", Root: env.BaseRoot, Files: files}, plan)
	if err != nil {
		t.Fatal(err)
	}
	after, err := tool.Run(ctx, env, run.Side{Name: "head", Root: env.HeadRoot, Files: files}, plan)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []run.Result{before, after} {
		if r.Version != plan.Pin || r.Inputs != 2 {
			t.Fatalf("result version %q (pin %q), inputs %d; want the pin and the 2 tracked TypeScript files", r.Version, plan.Pin, r.Inputs)
		}
	}
	added := prepareJSNew(before.Findings, after.Findings)
	want := []diag.Finding{{Tool: census.Knip, Rule: "exports", Path: "src/util.ts", Line: 3, Message: "unused", Anchor: "unused"}}
	if !reflect.DeepEqual(added, want) {
		t.Fatalf("new findings %#v, want exactly %#v", added, want)
	}
}
