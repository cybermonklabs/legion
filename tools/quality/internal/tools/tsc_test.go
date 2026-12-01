package tools

//ci:reads bun.lock TestNpmTypeScriptIsTheRootLockfiles reads the root lockfile's typescript entry under ../../../..
//ci:reads tools/quality/npm/package.json TestNpmTypeScriptIsTheRootLockfiles reads the npm tools' typescript pin under ../../npm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/quality/internal/census"
	"github.com/sjawhar/legion/tools/quality/internal/diag"
	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

// tscCaptured reads one captured output of testdata/tsc. Each was made with TypeScript 5.9.3 by
//
//	bun <npm>/node_modules/typescript/lib/tsc.js -p <program> --noEmit --pretty false \
//	  --incremental false --strict --noUncheckedIndexedAccess --exactOptionalPropertyTypes \
//	  --noImplicitOverride > <name>
//
// in a temporary directory, where <npm> is an install of tools/quality/npm; each test names its
// program and the exit status. tscFlags gained --noErrorTruncation after they were made; none of
// them prints a type tsc cuts, so their bytes are the same with it.
func tscCaptured(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "tsc", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestTscParsesItsLinesAndContinuations(t *testing.T) {
	// ts2322.out: program p/tsconfig.json over p/src/a.ts (`const a: number[] = [];` then
	// `export const b: number = a[0];`) and p/src/b.ts (`name?: string` given `undefined`); exit 2.
	got, err := tscParse(output{Stdout: tscCaptured(t, "ts2322.out"), Exit: 2})
	if err != nil {
		t.Fatal(err)
	}
	want := []diag.Finding{
		{
			Tool: census.Tsc, Rule: "TS2322", Path: "p/src/a.ts", Line: 2,
			Message: "Type 'number | undefined' is not assignable to type 'number'. Type 'undefined' is not assignable to type 'number'.",
		},
		{
			Tool: census.Tsc, Rule: "TS2375", Path: "p/src/b.ts", Line: 4,
			Message: "Type '{ name: undefined; }' is not assignable to type 'Options' with 'exactOptionalPropertyTypes: true'. " +
				"Consider adding 'undefined' to the types of the target's properties. " +
				"Types of property 'name' are incompatible. Type 'undefined' is not assignable to type 'string'.",
		},
	}
	if cols := []int{got[0].Column, got[1].Column}; !reflect.DeepEqual(cols, []int{14, 14}) {
		t.Fatalf("columns %v, want [14 14]", cols)
	}
	if findings := []diag.Finding{got[0].Finding, got[1].Finding}; !reflect.DeepEqual(findings, want) {
		t.Fatalf("tscParse =\n%#v\nwant\n%#v", findings, want)
	}
}

func TestTscErrorThatTwoProgramsPrintCountsOnce(t *testing.T) {
	// Two programs whose file lists both hold p/src/shared.ts each print its error: one error.
	// A second error on the same line, at another column, is a second finding.
	shared := "p/src/shared.ts(3,7): error TS2322: Type 'number | undefined' is not assignable to type 'number'.\n"
	other := "p/src/shared.ts(3,20): error TS2322: Type 'number | undefined' is not assignable to type 'number'.\n"
	first, err := tscParse(output{Stdout: []byte(shared), Exit: 2})
	if err != nil {
		t.Fatal(err)
	}
	second, err := tscParse(output{Stdout: []byte(shared + other), Exit: 2})
	if err != nil {
		t.Fatal(err)
	}
	head := tscUnique([][]tscDiagnostic{first, second})
	if len(head) != 2 {
		t.Fatalf("tscUnique = %d findings %+v, want 2: the shared error once and the one at column 20", len(head), head)
	}
	if delta := diag.Compare(nil, tscUnique([][]tscDiagnostic{first, first}), nil); len(delta.New) != 1 {
		t.Fatalf("an error two programs print counts New %d, want 1", len(delta.New))
	}
}

func TestTscFindingThatNamesItsSidesRootIsUnchanged(t *testing.T) {
	// A message that names a type by its module's absolute path holds a root: the side's own for
	// a module of the side's tree, and the head's on either side for a file of the head's
	// compiler, which both sides run. The head's root is a symlink: tsc prints one module through
	// its resolved form and the other through the link.
	dir := t.TempDir()
	base, head, link := filepath.Join(dir, "base"), filepath.Join(dir, "head"), filepath.Join(dir, "link")
	for _, d := range []string{base, head} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(head, link); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(link)
	if err != nil {
		t.Fatal(err)
	}
	stdout := func(b, c string) []byte {
		return []byte(`p/src/a.ts(3,7): error TS2322: Type 'import("` + b + `/p/src/b").B' is not assignable to type 'number'.` + "\n" +
			`p/src/a.ts(4,7): error TS2322: Type 'import("` + c + `/p/src/c").C' is not assignable to type 'string'.` + "\n" +
			`p/src/a.ts(5,7): error TS2322: Type 'import("` + resolved + `/node_modules/typescript/lib/lib.es5").D' is not assignable to type 'string'.` + "\n")
	}
	findings := func(out []byte) []diag.Finding {
		t.Helper()
		diagnostics, err := tscParse(output{Stdout: out, Exit: 2})
		if err != nil {
			t.Fatal(err)
		}
		found := [][]tscDiagnostic{diagnostics}
		if err := tscUnroot(found, base, link); err != nil {
			t.Fatal(err)
		}
		return tscUnique(found)
	}
	before := findings(stdout(base, base))
	after := findings(stdout(resolved, link))
	if delta := diag.Compare(before, after, nil); len(delta.New) != 0 || len(delta.Fixed) != 0 || len(delta.Unchanged) != 3 {
		t.Errorf("Compare = %d new, %d fixed, %d unchanged, want 0, 0 and 3: the same findings on both sides\nbase %#v\nhead %#v",
			len(delta.New), len(delta.Fixed), len(delta.Unchanged), before, after)
	}
	want := []diag.Finding{
		{Tool: census.Tsc, Rule: "TS2322", Path: "p/src/a.ts", Line: 3, Message: `Type 'import("<root>/p/src/b").B' is not assignable to type 'number'.`},
		{Tool: census.Tsc, Rule: "TS2322", Path: "p/src/a.ts", Line: 4, Message: `Type 'import("<root>/p/src/c").C' is not assignable to type 'string'.`},
		{Tool: census.Tsc, Rule: "TS2322", Path: "p/src/a.ts", Line: 5, Message: `Type 'import("<root>/node_modules/typescript/lib/lib.es5").D' is not assignable to type 'string'.`},
	}
	for _, side := range []struct {
		name     string
		findings []diag.Finding
	}{{"base", before}, {"head", after}} {
		if !reflect.DeepEqual(side.findings, want) {
			t.Errorf("%s findings =\n%#v\nwant\n%#v", side.name, side.findings, want)
		}
	}
}

func TestTscTS2307IsUnreadable(t *testing.T) {
	// ts2307.out: program q/tsconfig.json over q/src/a.ts, which imports ./missing; exit 2.
	_, err := tscParse(output{Stdout: tscCaptured(t, "ts2307.out"), Exit: 2})
	var u *run.Unreadable
	if !errors.As(err, &u) || !strings.Contains(u.Reason, "TS2307") || !strings.Contains(u.Reason, "q/src/a.ts") {
		t.Fatalf("err = %v, want *run.Unreadable naming TS2307 and q/src/a.ts", err)
	}
}

func TestTscTS5058IsUnreadable(t *testing.T) {
	// ts5058.out: program missing/tsconfig.json, which does not exist; exit 1.
	_, err := tscParse(output{Stdout: tscCaptured(t, "ts5058.out"), Exit: 1})
	var u *run.Unreadable
	if !errors.As(err, &u) || !strings.Contains(u.Reason, "TS5058") {
		t.Fatalf("err = %v, want *run.Unreadable naming TS5058", err)
	}
}

func TestTscExitOtherThanZeroOneOrTwoIsUnreadable(t *testing.T) {
	_, err := tscParse(output{Stderr: []byte("RangeError: Maximum call stack size exceeded\n"), Exit: 134})
	var u *run.Unreadable
	if !errors.As(err, &u) || !strings.Contains(u.Reason, "134") || !strings.Contains(u.Reason, "Maximum call stack") {
		t.Fatalf("err = %v, want *run.Unreadable naming exit 134 and its standard error", err)
	}
}

func TestTscLineOfNoKnownFormIsUnreadable(t *testing.T) {
	_, err := tscParse(output{Stdout: []byte("p/src/a.ts(2,14): error TS2322: x\nsomething else\n"), Exit: 2})
	var u *run.Unreadable
	if !errors.As(err, &u) || !strings.Contains(u.Reason, "something else") {
		t.Fatalf("err = %v, want *run.Unreadable naming the line", err)
	}
}

func TestTscPlanTakesTheUnionOfBothSidesPrograms(t *testing.T) {
	// A file moves from packages/a to packages/c. What --listFilesOnly prints on each side: the
	// absolute paths of each program's files.
	baseLists := map[string][]string{
		"packages/a/tsconfig.json": {"/base/node_modules/typescript/lib/lib.es5.d.ts", "/base/packages/a/src/x.ts"},
		"packages/b/tsconfig.json": {"/base/packages/b/src/y.ts"},
		"packages/c/tsconfig.json": {"/base/packages/c/src/z.ts"},
	}
	headLists := map[string][]string{
		"packages/a/tsconfig.json": {"/head/packages/a/src/w.ts"},
		"packages/b/tsconfig.json": {"/head/packages/b/src/y.ts"},
		"packages/c/tsconfig.json": {"/head/packages/c/src/x.ts", "/head/packages/c/src/z.ts"},
	}
	base := tscSelect(baseLists, "/base", []string{"packages/a/src/x.ts"})
	head := tscSelect(headLists, "/head", []string{"packages/c/src/x.ts"})
	if want := []string{"packages/a/tsconfig.json"}; !reflect.DeepEqual(base, want) {
		t.Fatalf("base side selects %v, want %v", base, want)
	}
	if want := []string{"packages/c/tsconfig.json"}; !reflect.DeepEqual(head, want) {
		t.Fatalf("head side selects %v, want %v", head, want)
	}
	if got, want := tscUnion(base, head), []string{"packages/a/tsconfig.json", "packages/c/tsconfig.json"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the plan is %v, want the union %v", got, want)
	}
}

func TestTscExcludedProgramsCarryTheirReasons(t *testing.T) {
	var names []string
	for name, reason := range tscExcluded {
		names = append(names, name)
		if strings.TrimSpace(reason) == "" {
			t.Errorf("excluded program %s carries no reason", name)
		}
	}
	sort.Strings(names)
	if want := []string{"docs/site/tsconfig.json", "packages/proof-editor/tsconfig.json"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("excluded programs %v, want %v", names, want)
	}
	repo := testgit.Init(t, map[string]string{
		"docs/site/tsconfig.json":                   "{}\n",
		"docs/site/tsconfig.tools.json":             "{}\n",
		"packages/proof-editor/tsconfig.json":       "{}\n",
		"packages/proof-editor/tsconfig.check.json": "{}\n",
		"tsconfig.base.json":                        "{}\n",
		"src/a.ts":                                  "export const a = 1;\n",
	})
	got, err := tscPrograms(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"docs/site/tsconfig.tools.json", "packages/proof-editor/tsconfig.check.json", "tsconfig.base.json"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("programs %v, want %v", got, want)
	}
}

// tscLockWith is a root bun.lock in the form bun 1.4 writes, whose top-level typescript entry
// resolves version and which also holds a nested copy of another version.
func tscLockWith(version string) string {
	return `{
  "lockfileVersion": 2,
  "configVersion": 1,
  "workspaces": {
    "": {
      "name": "legion",
      "devDependencies": {
        "typescript": "^5.3.0",
      },
    },
  },
  "packages": {
    "openapi-typescript/typescript": ["typescript@4.9.5", "", { "bin": { "tsc": "bin/tsc" } }, "sha512-old"],

    "typescript": ["typescript@` + version + `", "", { "bin": { "tsc": "bin/tsc", "tsserver": "bin/tsserver" } }, "sha512-new"],
  }
}
`
}

func TestTscPinIsTheRootLockfiles(t *testing.T) {
	repo := testgit.Init(t, map[string]string{
		"bun.lock":                 tscLockWith("5.8.2"),
		"packages/a/tsconfig.json": "{}\n",
	})
	tool := NewTsc()
	plan, err := tool.Plan(context.Background(), run.Env{Repo: repo, HeadRoot: repo}, nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if want := (run.Plan{Pin: "5.8.2", Units: []string{"packages/a/tsconfig.json"}, Whole: true}); !reflect.DeepEqual(plan, want) {
		t.Fatalf("Plan = %#v, want %#v: the pin is the root bun.lock's typescript", plan, want)
	}
}

func TestTscPlanWithNoTypeScriptInTheLockfileIsUnreadable(t *testing.T) {
	repo := testgit.Init(t, map[string]string{
		"bun.lock":                 "{\n  \"packages\": {\n  }\n}\n",
		"packages/a/tsconfig.json": "{}\n",
	})
	_, err := NewTsc().Plan(context.Background(), run.Env{Repo: repo, HeadRoot: repo}, nil, nil, true)
	var u *run.Unreadable
	if !errors.As(err, &u) || !strings.Contains(u.Reason, "bun.lock") {
		t.Fatalf("err = %v, want *run.Unreadable naming bun.lock", err)
	}
}

func TestNpmTypeScriptIsTheRootLockfiles(t *testing.T) {
	lock, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "bun.lock"))
	if err != nil {
		t.Fatal(err)
	}
	root, err := tscLockVersion(lock)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join("..", "..", "npm", "package.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		DevDependencies map[string]string `json:"devDependencies"`
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	if got := manifest.DevDependencies["typescript"]; got != root {
		t.Fatalf("tools/quality/npm/package.json pins typescript %q, and the root bun.lock resolves %q: "+
			"dependency-cruiser and Knip would load another TypeScript than the tsc row runs", got, root)
	}
}

func TestIntegrationTsc(t *testing.T) {
	requireTools(t, "bun", "git")
	program := `{
  "compilerOptions": { "target": "ES2022", "module": "ESNext", "moduleResolution": "bundler", "noEmit": true, "types": [] },
  "include": ["src"]
}
`
	// b.ts's TS2322 is on both sides: the type make() returns and the type c declares print alike
	// but for two interfaces named Seed, so tsc names lib.ts's Seed by its module's absolute path,
	// which holds the side's root, and the base's root is longer than the head's. That path comes
	// first, and the long names after it make the printed type longer than tsc's default cut, which
	// ends a printed type at a fixed length, so at another character of each side's text after its root.
	// So the finding is unchanged only where the report reads the whole message, with each root as
	// tscRootToken.
	var libProps, typeProps []string
	for i := 1; i <= 8; i++ {
		name := fmt.Sprintf("property%d%s", i, strings.Repeat("WithALongName", 6))
		libProps = append(libProps, name+`: "value"`)
		typeProps = append(typeProps, name+": string")
	}
	repo := prepareJSFixture(t, map[string]string{
		"packages/app/tsconfig.json": program,
		"packages/app/src/a.ts":      "const a: number[] = [];\nexport const b: number = a.length;\n",
		"packages/app/src/lib.ts": "export interface Seed { readonly a: number }\nexport function make() {\n" +
			"  return { path: (seed: Seed) => seed.a, " + strings.Join(libProps, ", ") + " };\n}\n",
		"packages/app/src/b.ts": "import { make } from \"./lib\";\ninterface Seed { readonly a: string }\n" +
			"export const c: { path: (seed: Seed) => number; " + strings.Join(typeProps, "; ") + " } = make();\n",
	})
	base := testgit.Git(t, repo, "rev-parse", "HEAD")
	testgit.Commit(t, repo, map[string]string{
		"packages/app/src/a.ts": "const a: number[] = [];\nexport const b: number = a[0];\n",
	}, nil, "plant TS2322")
	env := prepareJSEnv(t, repo, base)
	files := []string{"packages/app/src/a.ts"}
	tool := NewTsc()
	ctx := context.Background()
	plan, err := tool.Plan(ctx, env, files, files, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"packages/app/tsconfig.json"}; !reflect.DeepEqual(plan.Units, want) {
		t.Fatalf("plan units %v, want %v", plan.Units, want)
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
		if r.Version != plan.Pin || r.Version != "5.9.3" || r.Inputs != 1 {
			t.Fatalf("result version %q (pin %q), inputs %d; want 5.9.3 and 1 program", r.Version, plan.Pin, r.Inputs)
		}
	}
	added := prepareJSNew(before.Findings, after.Findings)
	if len(added) != 1 || added[0].Rule != "TS2322" || added[0].Path != "packages/app/src/a.ts" || added[0].Line != 2 {
		t.Fatalf("new findings %#v, want exactly TS2322 at packages/app/src/a.ts:2", added)
	}
	var long []diag.Finding
	for _, side := range [][]diag.Finding{before.Findings, after.Findings} {
		for _, f := range side {
			if f.Path == "packages/app/src/b.ts" {
				long = append(long, f)
			}
		}
	}
	if len(long) != 2 || !strings.Contains(long[1].Message, `import("`+tscRootToken+`packages/app/src/lib").Seed`) ||
		strings.Contains(long[1].Message, "...") {
		t.Fatalf("b.ts findings %#v, want one on each side, whose message names Seed under %s and is whole", long, tscRootToken)
	}
}
