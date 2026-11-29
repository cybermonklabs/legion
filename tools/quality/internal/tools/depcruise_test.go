package tools

//ci:reads .dependency-cruiser.json TestIntegrationDepcruise runs dependency-cruiser with the root configuration under ../../../..

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/quality/internal/census"
	"github.com/sjawhar/legion/tools/quality/internal/diag"
	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

// depcruiseCaptured reads one captured output of testdata/depcruise. Each is the standard output
// (exit 0) of
//
//	bun <bin> --config .dependency-cruiser.json --output-type json packages scripts
//
// in a temporary directory holding the root .dependency-cruiser.json without its tsConfig option,
// then formatted by Biome (`biome format --write`), which holds every JSON file of the tree. Each
// test names its tree and its <bin>.
func depcruiseCaptured(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "depcruise", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestDepcruiseRotatesAndCountsACycleOnce(t *testing.T) {
	// cycle.json: <bin> is dependency-cruiser 18.9.0 of tools/quality/npm; packages/x/src/a.ts
	// imports ./b, b.ts imports ./c, c.ts imports ./a, and scripts/tool.ts imports a.ts. It reports
	// the cycle from the edge a -> b, as [b, c, a].
	data := depcruiseCaptured(t, "cycle.json")
	want := []diag.Finding{{
		Tool: census.Depcruise, Rule: "no-circular", Path: "packages/x/src/a.ts", Message: "cycle",
		Anchor: "packages/x/src/a.ts -> packages/x/src/b.ts -> packages/x/src/c.ts",
	}}
	got, inputs, err := depcruiseParse(output{Stdout: data})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) || inputs != 4 {
		t.Fatalf("depcruiseParse = %#v, %d inputs; want %#v, 4 inputs", got, inputs, want)
	}

	// The same cycle reported again from another of its edges, starting at c, counts once.
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	summary := doc["summary"].(map[string]any)
	violations := summary["violations"].([]any)
	again := map[string]any{
		"type": "cycle", "from": "packages/x/src/b.ts", "to": "packages/x/src/c.ts",
		"rule": map[string]any{"severity": "error", "name": "no-circular"},
		"cycle": []any{
			map[string]any{"name": "packages/x/src/c.ts"},
			map[string]any{"name": "packages/x/src/a.ts"},
			map[string]any{"name": "packages/x/src/b.ts"},
		},
	}
	summary["violations"] = append(violations, again)
	twice, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	got, _, err = depcruiseParse(output{Stdout: twice})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("one cycle reported twice gives %#v, want it once: %#v", got, want)
	}
}

func TestDepcruiseWithNoTypeScriptModuleIsUnreadable(t *testing.T) {
	// no-typescript.json: <bin> is dependency-cruiser 18.9.0 installed alone with no TypeScript
	// beside it (`bun add --exact dependency-cruiser@18.9.0`, then `bun remove typescript`), over
	// packages/z/src/a.ts, b.js and c.js and scripts/run.mjs. It cruised the three JavaScript
	// modules and left a.ts out.
	_, _, err := depcruiseParse(output{Stdout: depcruiseCaptured(t, "no-typescript.json")})
	var u *run.Unreadable
	if !errors.As(err, &u) || !strings.Contains(u.Reason, "no TypeScript module") {
		t.Fatalf("err = %v, want *run.Unreadable saying no TypeScript module", err)
	}
}

func TestDepcruiseNonZeroExitIsUnreadable(t *testing.T) {
	_, _, err := depcruiseParse(output{Stderr: []byte("ERROR: config file .dependency-cruiser.json does not parse\n"), Exit: 1})
	var u *run.Unreadable
	if !errors.As(err, &u) || !strings.Contains(u.Reason, "does not parse") {
		t.Fatalf("err = %v, want *run.Unreadable with its standard error", err)
	}
}

func TestIntegrationDepcruise(t *testing.T) {
	requireTools(t, "bun", "git")
	config, err := os.ReadFile(filepath.Join("..", "..", "..", "..", ".dependency-cruiser.json"))
	if err != nil {
		t.Fatal(err)
	}
	repo := prepareJSFixture(t, map[string]string{
		".dependency-cruiser.json": string(config),
		// The root configuration reads this program's paths and compiler options.
		"packages/dispatch/tsconfig.json": `{
  "compilerOptions": { "target": "ES2022", "module": "ESNext", "moduleResolution": "bundler", "noEmit": true, "types": [] },
  "include": ["src"]
}
`,
		"packages/dispatch/src/a.ts": "import { b } from \"./b\";\nexport const a = (): number => b() + 1;\n",
		"packages/dispatch/src/b.ts": "export const b = (): number => 1;\n",
		"scripts/run.ts":             "import { a } from \"../packages/dispatch/src/a\";\nconsole.log(a());\n",
	})
	base := testgit.Git(t, repo, "rev-parse", "HEAD")
	testgit.Commit(t, repo, map[string]string{
		"packages/dispatch/src/b.ts": "import { a } from \"./a\";\nexport const b = (): number => (Math.random() > 2 ? a() : 1);\n",
	}, nil, "plant a cycle")
	env := prepareJSEnv(t, repo, base)
	files := []string{"packages/dispatch/src/b.ts"}
	tool := NewDepcruise()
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
		if r.Version != tool.Pin() || r.Inputs != 3 {
			t.Fatalf("result version %q (pin %q), inputs %d; want the pin and 3 modules", r.Version, tool.Pin(), r.Inputs)
		}
	}
	added := prepareJSNew(before.Findings, after.Findings)
	want := []diag.Finding{{
		Tool: census.Depcruise, Rule: "no-circular", Path: "packages/dispatch/src/a.ts", Message: "cycle",
		Anchor: "packages/dispatch/src/a.ts -> packages/dispatch/src/b.ts",
	}}
	if !reflect.DeepEqual(added, want) {
		t.Fatalf("new findings %#v, want exactly %#v", added, want)
	}
}
