package tools

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/tools/quality/internal/census"
	"github.com/sjawhar/legion/tools/quality/internal/diag"
	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

func tscCaptured(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "tsc", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestTscParsesItsLinesAndContinuations(t *testing.T) {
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

func TestTscTS2307IsUnreadable(t *testing.T) {
	_, err := tscParse(output{Stdout: tscCaptured(t, "ts2307.out"), Exit: 2})
	var u *run.Unreadable
	if !errors.As(err, &u) || !strings.Contains(u.Reason, "TS2307") || !strings.Contains(u.Reason, "q/src/a.ts") {
		t.Fatalf("err = %v, want *run.Unreadable naming TS2307 and q/src/a.ts", err)
	}
}

func TestTscTS5058IsUnreadable(t *testing.T) {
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
	for name, reason := range tscExcluded {
		if strings.TrimSpace(reason) == "" {
			t.Errorf("excluded program %s carries no reason", name)
		}
	}
	repo := testgit.Init(t, map[string]string{
		"docs/site/tsconfig.json":              "{}\n",
		"docs/site/tsconfig.tools.json":        "{}\n",
		"packages/dispatch/tsconfig.base.json": "{}\n",
		"packages/dispatch/tsconfig.json":      "{}\n",
		"packages/proof-editor/tsconfig.json":  "{}\n",
		"tsconfig.base.json":                   "{}\n",
		"src/a.ts":                             "export const a = 1;\n",
	})
	got, err := tscPrograms(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"docs/site/tsconfig.tools.json", "packages/dispatch/tsconfig.json", "packages/proof-editor/tsconfig.json", "tsconfig.base.json"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("programs %v, want %v", got, want)
	}
}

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

func tscRecordBunCalls(t *testing.T, execute string) string {
	t.Helper()
	bin := t.TempDir()
	log := filepath.Join(t.TempDir(), "bun-calls")
	if err := os.WriteFile(log, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
printf '%s\t%s\n' "$PWD" "$*" >> "$QUALITY_TSC_BUN_CALLS"
` + execute
	if err := testexec.WriteFile(filepath.Join(bin, "bun"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("QUALITY_TSC_BUN_CALLS", log)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

func tscRequireConfigQueries(t *testing.T, log, root, compiler, program string, want int) {
	t.Helper()
	tscRequireBunCalls(t, log, root, compiler+" --showConfig -p "+program, want)
}

func tscRequireBunCalls(t *testing.T, log, dir, args string, want int) {
	t.Helper()
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(data), dir+"\t"+args+"\n"); got != want {
		t.Fatalf("bun %s in %s ran %d times, want %d\n%s", args, dir, got, want, data)
	}
}

func tscDiscoveryStandin(t *testing.T) string {
	t.Helper()
	return tscRecordBunCalls(t, `case "$1" in install) exit 0;; esac
case "$2" in
  --version) printf 'Version 5.9.3\n';;
  --showConfig)
    if [ -f .quality-config-fail ]; then
      printf 'configuration unreadable\n' >&2
      exit 1
    fi
    cat -- "$4";;
  *) printf 'unexpected Bun arguments: %s\n' "$*" >&2; exit 64;;
esac
`)
}

func tscDiscoveryTemplate(t *testing.T) string {
	t.Helper()
	return testgit.Init(t, map[string]string{
		"bun.lock":      prepareJSLock,
		"tsconfig.json": "{\"compilerOptions\": {}, \"files\": []}\n",
		"value.ts":      "export const value = 1;\n",
	})
}

func tscDiscoveryRoot(t *testing.T, template string) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "root")
	if err := os.CopyFS(root, os.DirFS(template)); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestTscRunReusesPlanConfigDiscovery(t *testing.T) {
	log := tscDiscoveryStandin(t)
	template := tscDiscoveryTemplate(t)
	env := run.Env{BaseRoot: tscDiscoveryRoot(t, template), HeadRoot: tscDiscoveryRoot(t, template)}
	tool := NewTsc()
	files := []string{"value.ts"}
	plan, err := tool.Plan(context.Background(), env, files, files, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, side := range []run.Side{{Name: "base", Root: env.BaseRoot}, {Name: "head", Root: env.HeadRoot}} {
		result, err := tool.Run(context.Background(), env, side, plan)
		if err != nil || result.Version != "5.9.3" || result.Inputs != 0 {
			t.Fatalf("%s solution result %+v, err %v", side.Name, result, err)
		}
		tscRequireConfigQueries(t, log, side.Root, tscCompiler(env), "tsconfig.json", 1)
	}
}

func TestTscRunDiscoversConfigsOutsideItsPlanDiscovery(t *testing.T) {
	template := tscDiscoveryTemplate(t)
	for _, change := range []string{"unplanned side", "different root", "different compiler", "new tool", "new plan"} {
		t.Run(change, func(t *testing.T) {
			log := tscDiscoveryStandin(t)
			env := run.Env{BaseRoot: tscDiscoveryRoot(t, template), HeadRoot: tscDiscoveryRoot(t, template)}
			tool := NewTsc()
			files := []string{"value.ts"}
			baseFiles := files
			if change == "unplanned side" {
				baseFiles = nil
			}
			plan, err := tool.Plan(context.Background(), env, baseFiles, files, true)
			if err != nil {
				t.Fatal(err)
			}
			side := run.Side{Name: "base", Root: env.BaseRoot}
			want := 1
			switch change {
			case "different root":
				side.Root = tscDiscoveryRoot(t, template)
			case "different compiler":
				env.HeadRoot = tscDiscoveryRoot(t, template)
			case "new tool":
				tool = NewTsc()
				want = 2
			case "new plan":
				plan, err = tool.Plan(context.Background(), env, nil, nil, true)
				if err != nil {
					t.Fatal(err)
				}
				want = 2
			}
			result, err := tool.Run(context.Background(), env, side, plan)
			if err != nil || result.Version != "5.9.3" || result.Inputs != 0 {
				t.Fatalf("solution result %+v, err %v", result, err)
			}
			tscRequireConfigQueries(t, log, side.Root, tscCompiler(env), "tsconfig.json", want)
		})
	}
}

func TestTscRunDiscoversOnlyProgramsMissingFromThatSidesPlanDiscovery(t *testing.T) {
	log := tscDiscoveryStandin(t)
	template := tscDiscoveryTemplate(t)
	env := run.Env{BaseRoot: tscDiscoveryRoot(t, template), HeadRoot: tscDiscoveryRoot(t, template)}
	const extra = "tsconfig.extra.json"
	const solution = "{\"compilerOptions\": {}, \"files\": []}\n"
	testgit.Write(t, env.BaseRoot, map[string]string{extra: solution})
	testgit.Commit(t, env.HeadRoot, map[string]string{extra: solution}, nil, "add a program")
	tool := NewTsc()
	files := []string{"value.ts"}
	plan, err := tool.Plan(context.Background(), env, files, files, true)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{extra, "tsconfig.json"}; !reflect.DeepEqual(plan.Units, want) {
		t.Fatalf("plan units %v, want %v", plan.Units, want)
	}
	tscRequireConfigQueries(t, log, env.BaseRoot, tscCompiler(env), extra, 0)
	for _, side := range []run.Side{{Name: "base", Root: env.BaseRoot}, {Name: "head", Root: env.HeadRoot}} {
		if _, err := tool.Run(context.Background(), env, side, plan); err != nil {
			t.Fatal(err)
		}
		tscRequireConfigQueries(t, log, side.Root, tscCompiler(env), "tsconfig.json", 1)
		tscRequireConfigQueries(t, log, side.Root, tscCompiler(env), extra, 1)
	}
}

func TestTscFailedOrCanceledPlanRetainsNoConfigDiscovery(t *testing.T) {
	template := tscDiscoveryTemplate(t)
	for _, failure := range []string{"unreadable config", "canceled context"} {
		t.Run(failure, func(t *testing.T) {
			log := tscDiscoveryStandin(t)
			env := run.Env{BaseRoot: tscDiscoveryRoot(t, template), HeadRoot: tscDiscoveryRoot(t, template)}
			tool := NewTsc()
			files := []string{"value.ts"}
			plan, err := tool.Plan(context.Background(), env, files, files, true)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			want := 2
			if failure == "canceled context" {
				cancel()
			} else {
				testgit.Write(t, env.HeadRoot, map[string]string{".quality-config-fail": ""})
				want = 3
			}
			if _, err := tool.Plan(ctx, env, files, files, true); err == nil {
				t.Fatal("Plan accepted an unreadable or canceled discovery")
			}
			if failure == "unreadable config" {
				if err := os.Remove(filepath.Join(env.HeadRoot, ".quality-config-fail")); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := tool.Run(context.Background(), env, run.Side{Name: "base", Root: env.BaseRoot}, plan); err != nil {
				t.Fatal(err)
			}
			tscRequireConfigQueries(t, log, env.BaseRoot, tscCompiler(env), "tsconfig.json", want)
		})
	}
}

func TestAJSToolVersionStartsOncePerScript(t *testing.T) {
	log := tscRecordBunCalls(t, `case "$2" in
  --version) printf '%s 1.0.0\n' "$1";;
  *) printf 'unexpected Bun arguments: %s\n' "$*" >&2; exit 64;;
esac
`)
	dirs := []string{t.TempDir(), t.TempDir()}
	for _, script := range []string{filepath.Join(t.TempDir(), "first.js"), filepath.Join(t.TempDir(), "second.js")} {
		for _, dir := range dirs {
			if version, err := prepareJSToolVersion(context.Background(), dir, script); err != nil || version != script+" 1.0.0" {
				t.Fatalf("version of %s in %s = %q, %v; want %q", script, dir, version, err, script+" 1.0.0")
			}
		}
		tscRequireBunCalls(t, log, dirs[0], script+" --version", 1)
		tscRequireBunCalls(t, log, dirs[1], script+" --version", 0)
	}
}

func TestIntegrationTsc(t *testing.T) {
	requireTools(t, "bun", "git")
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("QUALITY_TSC_REAL_BUN", bun)
	log := tscRecordBunCalls(t, "exec \"$QUALITY_TSC_REAL_BUN\" \"$@\"\n")
	program := `{
  "compilerOptions": { "target": "ES2022", "lib": ["ES2022"], "module": "ESNext", "moduleResolution": "bundler", "noEmit": true, "types": [] },
  "include": ["src"]
}
`
	repo := prepareJSFixture(t, map[string]string{
		"packages/app/tsconfig.json": program,
		"packages/app/src/a.ts":      "const a: number[] = [];\nexport const b: number = a.length;\n",
	})
	base := testgit.Git(t, repo, "rev-parse", "HEAD")
	testgit.Commit(t, repo, map[string]string{
		"packages/app/src/a.ts": "const a: number[] = [];\nexport const b: number = a[0];\n",
		"scripts/loose.ts":      "export const loose = 1;\n",
	}, nil, "plant TS2322 and add a file no program reads")
	env := prepareJSEnv(t, repo, base)
	files := []string{"packages/app/src/a.ts"}
	headFiles := []string{"packages/app/src/a.ts", "scripts/loose.ts"}
	tool := NewTsc()
	ctx := context.Background()
	plan, err := tool.Plan(ctx, env, files, headFiles, false)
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
	after, err := tool.Run(ctx, env, run.Side{Name: "head", Root: env.HeadRoot, Files: headFiles}, plan)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []run.Result{before, after} {
		if r.Version != plan.Pin || r.Version != "5.9.3" || r.Inputs != 1 {
			t.Fatalf("result version %q (pin %q), inputs %d; want 5.9.3 and 1 program", r.Version, plan.Pin, r.Inputs)
		}
	}
	if len(plan.Unread) != 0 || len(before.Unread) != 0 || !reflect.DeepEqual(after.Unread, []string{"scripts/loose.ts"}) {
		t.Fatalf("unread: plan %v, base %v, head %v; want scripts/loose.ts unread at the head alone", plan.Unread, before.Unread, after.Unread)
	}
	compiler := tscCompiler(env)
	for _, root := range []string{env.BaseRoot, env.HeadRoot} {
		tscRequireConfigQueries(t, log, root, compiler, "packages/app/tsconfig.json", 1)
	}
	tscRequireBunCalls(t, log, env.BaseRoot, compiler+" -p packages/app/tsconfig.json --listFilesOnly", 1)
	tscRequireBunCalls(t, log, env.HeadRoot, compiler+" -p packages/app/tsconfig.json --listFilesOnly", 0)
	tscRequireBunCalls(t, log, env.BaseRoot, compiler+" --version", 1)
	tscRequireBunCalls(t, log, env.HeadRoot, compiler+" --version", 0)
	added := prepareJSNew(before.Findings, after.Findings)
	if len(added) != 1 || added[0].Rule != "TS2322" || added[0].Path != "packages/app/src/a.ts" || added[0].Line != 2 {
		t.Fatalf("new findings %#v, want exactly TS2322 at packages/app/src/a.ts:2", added)
	}
}

func tscCompositeProgram(name, dir, lib string, references ...string) string {
	refs := make([]string, len(references))
	for i, r := range references {
		refs[i] = fmt.Sprintf(`{ "path": %q }`, r)
	}
	return fmt.Sprintf(`{
  "compilerOptions": {
    "target": "ES2022", "lib": [%q], "module": "ESNext", "moduleResolution": "bundler", "types": [],
    "composite": true, "emitDeclarationOnly": true, "rootDir": ".", "outDir": ".tsbuild/%s"
  },
  "include": [%q],
  "references": [%s]
}
`, lib, name, dir, strings.Join(refs, ", "))
}

const (
	tscAppValues  = "export function values(): number[] {\n  return [1, 2];\n}\n"
	tscTestValues = "import { values } from \"../src/values\";\n\nexport const count: number = values().length;\n"
)

func TestIntegrationTscCompositeProgramWithAReference(t *testing.T) {
	requireTools(t, "bun", "git")
	repo := prepareJSFixture(t, map[string]string{
		"packages/app/tsconfig.json": `{
  "compilerOptions": { "target": "ES2022", "lib": ["ES2022"], "module": "ESNext", "moduleResolution": "bundler", "noEmit": true, "types": [] },
  "include": ["src", "test"]
}
`,
		"packages/app/src/values.ts":       tscAppValues,
		"packages/app/test/values.test.ts": tscTestValues,
	})
	base := testgit.Git(t, repo, "rev-parse", "HEAD")
	testgit.Commit(t, repo, map[string]string{
		"packages/app/tsconfig.app.json":   tscCompositeProgram("app", "src", "ES2022"),
		"packages/app/tsconfig.test.json":  tscCompositeProgram("test", "test", "ES2022", "./tsconfig.app.json"),
		"packages/app/test/values.test.ts": "import { values } from \"../src/values\";\n\nexport const first: number = values()[0];\n",
	}, []string{"packages/app/tsconfig.json"}, "split into composite programs and plant TS2322")
	env := prepareJSEnv(t, repo, base)
	files := []string{"packages/app/test/values.test.ts"}
	tool := NewTsc()
	ctx := context.Background()
	plan, err := tool.Plan(ctx, env, files, files, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"packages/app/tsconfig.json", "packages/app/tsconfig.test.json"}; !reflect.DeepEqual(plan.Units, want) {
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
		if r.Version != "5.9.3" || r.Inputs != 1 {
			t.Fatalf("result version %q, inputs %d; want 5.9.3 and 1 program: the base's plain one, the head's test one", r.Version, r.Inputs)
		}
	}
	added := prepareJSNew(before.Findings, after.Findings)
	if len(added) != 1 || added[0].Rule != "TS2322" || added[0].Path != "packages/app/test/values.test.ts" || added[0].Line != 3 {
		t.Fatalf("new findings %#v, want exactly TS2322 at packages/app/test/values.test.ts:3", added)
	}
	tscRequireNoOutput(t, repo)
}

func tscRequireNoOutput(t *testing.T, root string) {
	t.Helper()
	for _, outDir := range []string{"app", "test"} {
		err := filepath.WalkDir(filepath.Join(root, "packages", "app", ".tsbuild", outDir), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() {
				t.Errorf("Run left %s", p)
			}
			return nil
		})
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
	}
}

func tscRequireNoTwin(t *testing.T, root string) {
	t.Helper()
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	twins, err := filepath.Glob(filepath.Join(filepath.Dir(real), tscTwinPrefix+"*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(twins) != 0 {
		t.Fatalf("Run left its twin %v beside %s", twins, real)
	}
}

func tscRequireTwinCalls(t *testing.T, log, args string, want int) {
	t.Helper()
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	got := 0
	for line := range strings.Lines(string(data)) {
		dir, called, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "\t")
		if strings.HasPrefix(filepath.Base(dir), tscTwinPrefix) && called == args {
			got++
		}
	}
	if got != want {
		t.Fatalf("bun %s in a twin ran %d times, want %d\n%s", args, got, want, data)
	}
}

func tscRequireNothingUnread(t *testing.T, results ...run.Result) {
	t.Helper()
	for _, r := range results {
		if len(r.Unread) != 0 {
			t.Fatalf("result %+v reads none of %v, want every changed file read", r, r.Unread)
		}
	}
}

func TestIntegrationTscUntouchedErrorThroughNoCheckDeclarationsIsUnchanged(t *testing.T) {
	requireTools(t, "bun", "git")
	repo := prepareJSFixture(t, map[string]string{
		"packages/app/tsconfig.app.json":  tscCompositeProgram("app", "src", "ES2022"),
		"packages/app/tsconfig.test.json": tscCompositeProgram("test", "test", "ES2022", "./tsconfig.app.json"),
		"packages/app/src/pick.ts":        "export function letter(): string {\n  return \"a\";\n}\n\nexport function pick(first: boolean) {\n  return first ? \"z\" : \"a\";\n}\n",
		"packages/app/test/pick.test.ts":  "import { pick } from \"../src/pick\";\n\nexport const y: \"y\" = pick(true);\n",
	})
	base := testgit.Git(t, repo, "rev-parse", "HEAD")
	testgit.Commit(t, repo, map[string]string{
		"packages/app/src/other.ts": "export const other = 1;\n",
	}, nil, "add a file to the app program")
	env := prepareJSEnv(t, repo, base)
	files := []string{"packages/app/src/other.ts"}
	tool := NewTsc()
	ctx := context.Background()
	plan, err := tool.Plan(ctx, env, nil, files, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"packages/app/tsconfig.app.json", "packages/app/tsconfig.test.json"}; !reflect.DeepEqual(plan.Units, want) || len(plan.Unread) != 0 {
		t.Fatalf("plan units %v, unread %v; want %v and nothing unread", plan.Units, plan.Unread, want)
	}
	before, err := tool.Run(ctx, env, run.Side{Name: "base", Root: env.BaseRoot}, plan)
	if err != nil {
		t.Fatal(err)
	}
	after, err := tool.Run(ctx, env, run.Side{Name: "head", Root: env.HeadRoot, Files: files}, plan)
	if err != nil {
		t.Fatal(err)
	}
	tscRequireNothingUnread(t, before, after)
	for _, r := range []run.Result{before, after} {
		if r.Inputs != 2 || len(r.Findings) != 1 || r.Findings[0].Rule != "TS2322" || r.Findings[0].Path != "packages/app/test/pick.test.ts" || r.Findings[0].Line != 3 || !strings.HasPrefix(r.Findings[0].Message, `Type '"z" | "a"'`) {
			t.Fatalf("inputs %d, findings %#v; want 2 programs and exactly TS2322 at packages/app/test/pick.test.ts:3, of type '\"z\" | \"a\"'", r.Inputs, r.Findings)
		}
	}
	if delta := diag.Compare(before.Findings, after.Findings, nil); len(delta.New) != 0 || len(delta.Fixed) != 0 {
		t.Fatalf("new %#v, fixed %#v; want none of either", delta.New, delta.Fixed)
	}
	tscRequireNoOutput(t, repo)
}

func TestIntegrationTscUntouchedErrorIsUnchangedUnderRootsOfUnequalLength(t *testing.T) {
	requireTools(t, "bun", "git")
	long := strings.Repeat("long", 80)
	values := func(property string) string {
		return fmt.Sprintf("export interface Values<T> {\n  readonly %s: T;\n}\n", property)
	}
	mismatch := func(mine, literal string) string {
		return fmt.Sprintf("import type { Values as Mine } from %q;\nimport type { Values as Theirs } from \"./other\";\n\ndeclare const mine: Mine<%q>;\nexport const theirs: Theirs<%q> = mine;\n", mine, literal, literal)
	}
	repo := prepareJSFixture(t, map[string]string{
		"packages/app/tsconfig.json": `{
  "compilerOptions": { "target": "ES2022", "lib": ["ES2022"], "module": "ESNext", "moduleResolution": "bundler", "noEmit": true, "types": [] },
  "include": ["src"]
}
`,
		"packages/app/tsconfig.app.json": tscCompositeProgram("app", "src", "ES2022"),
		"packages/app/src/values.ts":     values("mine"),
		"packages/app/src/third.ts":      values("mine"),
		"packages/app/src/other.ts":      values("theirs"),
		"packages/app/src/long.ts":       mismatch("./values", long),
		"packages/app/src/short.ts":      mismatch("./values", "short"),
	})
	base := testgit.Git(t, repo, "rev-parse", "HEAD")
	testgit.Commit(t, repo, map[string]string{
		"packages/app/src/short.ts": mismatch("./third", "short"),
	}, nil, "short.ts reads Mine from third.ts")
	env := prepareJSEnv(t, repo, base)
	if len(env.BaseRoot) == len(env.HeadRoot) {
		t.Fatalf("roots %s and %s are of one length, so the row tests no cut", env.BaseRoot, env.HeadRoot)
	}
	files := []string{"packages/app/src/short.ts"}
	tool := NewTsc()
	ctx := context.Background()
	plan, err := tool.Plan(ctx, env, files, files, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"packages/app/tsconfig.app.json", "packages/app/tsconfig.json"}; !reflect.DeepEqual(plan.Units, want) || len(plan.Unread) != 0 {
		t.Fatalf("plan units %v, unread %v; want %v and nothing unread", plan.Units, plan.Unread, want)
	}
	before, err := tool.Run(ctx, env, run.Side{Name: "base", Root: env.BaseRoot, Files: files}, plan)
	if err != nil {
		t.Fatal(err)
	}
	after, err := tool.Run(ctx, env, run.Side{Name: "head", Root: env.HeadRoot, Files: files}, plan)
	if err != nil {
		t.Fatal(err)
	}
	tscRequireNothingUnread(t, before, after)
	for _, r := range []run.Result{before, after} {
		if r.Inputs != 2 || len(r.Findings) != 2 {
			t.Fatalf("inputs %d, findings %#v; want 2 programs and 2 findings, each error once", r.Inputs, r.Findings)
		}
	}
	delta := diag.Compare(before.Findings, after.Findings, nil)
	whole := fmt.Sprintf(`'import("packages/app/src/values").Values<%q>'`, long)
	if len(delta.Unchanged) != 1 || delta.Unchanged[0].Path != "packages/app/src/long.ts" || !strings.Contains(delta.Unchanged[0].Message, whole) {
		t.Fatalf("unchanged %#v; want long.ts's error alone, naming its first type whole: %s", delta.Unchanged, whole)
	}
	if len(delta.New) != 1 || delta.New[0].Path != "packages/app/src/short.ts" || !strings.Contains(delta.New[0].Message, `'import("packages/app/src/third").Values<"short">'`) ||
		len(delta.Fixed) != 1 || delta.Fixed[0].Path != "packages/app/src/short.ts" || !strings.Contains(delta.Fixed[0].Message, `'import("packages/app/src/values").Values<"short">'`) {
		t.Fatalf("new %#v, fixed %#v; want short.ts's error new as it names third.ts and fixed as it named values.ts", delta.New, delta.Fixed)
	}
	tscRequireNoOutput(t, repo)
}

func TestIntegrationTscSingleQuotedFileErrorsAreUnchangedUnderRootsOfUnequalLength(t *testing.T) {
	requireTools(t, "bun", "git")
	repo := prepareJSFixture(t, map[string]string{
		"tsconfig.json": `{"compilerOptions": {"lib": ["ES5"], "strict": true, "noEmit": true, "module": "ESNext", "moduleResolution": "bundler", "types": []}, "files": ["use.ts", "local.ts"]}
`,
		"use.ts":     "import { absent } from \"./local\";\nimport { value } from \"./untyped\";\nexport const got = [absent, value];\n",
		"local.ts":   "const hidden = 1;\n",
		"untyped.js": "exports.value = 1;\n",
	})
	base := testgit.Git(t, repo, "rev-parse", "HEAD")
	env := prepareJSEnv(t, repo, base)
	if len(env.BaseRoot) == len(env.HeadRoot) {
		t.Fatalf("roots %s and %s are of one length, so the row tests no unequal-root comparison", env.BaseRoot, env.HeadRoot)
	}
	files := []string{"use.ts"}
	tool := NewTsc()
	ctx := context.Background()
	plan, err := tool.Plan(ctx, env, files, files, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"tsconfig.json"}; !reflect.DeepEqual(plan.Units, want) || len(plan.Unread) != 0 {
		t.Fatalf("plan units %v, unread %v; want %v and nothing unread", plan.Units, plan.Unread, want)
	}
	before, err := tool.Run(ctx, env, run.Side{Name: "base", Root: env.BaseRoot, Files: files}, plan)
	if err != nil {
		t.Fatal(err)
	}
	after, err := tool.Run(ctx, env, run.Side{Name: "head", Root: env.HeadRoot, Files: files}, plan)
	if err != nil {
		t.Fatal(err)
	}
	tscRequireNothingUnread(t, before, after)
	for _, r := range []run.Result{before, after} {
		if r.Version != plan.Pin || r.Version != "5.9.3" || r.Inputs != 1 || len(r.Findings) != 2 {
			t.Fatalf("result version %q (pin %q), inputs %d, findings %#v; want 5.9.3, 1 program and 2 findings", r.Version, plan.Pin, r.Inputs, r.Findings)
		}
		var rules []string
		for _, f := range r.Findings {
			if f.Path != "use.ts" {
				t.Fatalf("finding %#v, want an error in use.ts", f)
			}
			rules = append(rules, f.Rule)
		}
		sort.Strings(rules)
		if want := []string{"TS2306", "TS7016"}; !reflect.DeepEqual(rules, want) {
			t.Fatalf("finding rules %v, want %v", rules, want)
		}
	}
	if delta := diag.Compare(before.Findings, after.Findings, nil); len(delta.Unchanged) != 2 || len(delta.New) != 0 || len(delta.Fixed) != 0 {
		t.Fatalf("unchanged %#v, new %#v, fixed %#v; want TS2306 and TS7016 unchanged and no new or fixed findings", delta.Unchanged, delta.New, delta.Fixed)
	}
}

func TestIntegrationTscErrorInAProgramBuiltWithNoCheckIsFound(t *testing.T) {
	requireTools(t, "bun", "git")
	repo := prepareJSFixture(t, map[string]string{
		"packages/app/tsconfig.app.json":   tscCompositeProgram("app", "src", "ES2022"),
		"packages/app/tsconfig.test.json":  tscCompositeProgram("test", "test", "ES2022", "./tsconfig.app.json"),
		"packages/app/src/values.ts":       tscAppValues,
		"packages/app/test/values.test.ts": tscTestValues,
	})
	base := testgit.Git(t, repo, "rev-parse", "HEAD")
	testgit.Commit(t, repo, map[string]string{
		"packages/app/src/values.ts": tscAppValues + "export const wrong: number = \"x\";\n",
	}, nil, "plant TS2322 in the app program")
	env := prepareJSEnv(t, repo, base)
	files := []string{"packages/app/src/values.ts"}
	tool := NewTsc()
	ctx := context.Background()
	plan, err := tool.Plan(ctx, env, files, files, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"packages/app/tsconfig.app.json", "packages/app/tsconfig.test.json"}; !reflect.DeepEqual(plan.Units, want) || len(plan.Unread) != 0 {
		t.Fatalf("plan units %v, unread %v; want %v and nothing unread", plan.Units, plan.Unread, want)
	}
	before, err := tool.Run(ctx, env, run.Side{Name: "base", Root: env.BaseRoot, Files: files}, plan)
	if err != nil {
		t.Fatal(err)
	}
	after, err := tool.Run(ctx, env, run.Side{Name: "head", Root: env.HeadRoot, Files: files}, plan)
	if err != nil {
		t.Fatal(err)
	}
	tscRequireNothingUnread(t, before, after)
	if after.Inputs != 2 || len(after.Findings) != 1 || after.Findings[0].Rule != "TS2322" || after.Findings[0].Path != "packages/app/src/values.ts" || after.Findings[0].Line != 4 {
		t.Fatalf("head inputs %d, findings %#v; want 2 programs and exactly TS2322 at packages/app/src/values.ts:4", after.Inputs, after.Findings)
	}
	if added := prepareJSNew(before.Findings, after.Findings); len(before.Findings) != 0 || !reflect.DeepEqual(added, after.Findings) {
		t.Fatalf("base findings %#v, new findings %#v; want none at the base and the head's TS2322 new", before.Findings, added)
	}
	tscRequireNoOutput(t, repo)
}

func TestIntegrationTscCleanRunsAfterTheContextEnds(t *testing.T) {
	requireTools(t, "bun", "git")
	repo := prepareJSFixture(t, map[string]string{
		"packages/app/tsconfig.app.json":   tscCompositeProgram("app", "src", "ES2022"),
		"packages/app/tsconfig.test.json":  tscCompositeProgram("test", "test", "ES2022", "./tsconfig.app.json"),
		"packages/app/src/values.ts":       tscAppValues,
		"packages/app/test/values.test.ts": tscTestValues,
	})
	env := prepareJSEnv(t, repo, testgit.Git(t, repo, "rev-parse", "HEAD"))
	tool := NewTsc()
	plan, err := tool.Plan(context.Background(), env, nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"packages/app/tsconfig.app.json", "packages/app/tsconfig.test.json"}; !reflect.DeepEqual(plan.Units, want) {
		t.Fatalf("plan units %v, want %v", plan.Units, want)
	}
	ctx, cancel := context.WithTimeout(context.Background(), env.Deadline)
	defer cancel()
	built := filepath.Join(repo, "packages", "app", ".tsbuild", "app", "tsconfig.app.tsbuildinfo")
	ran := make(chan struct{})
	polled := make(chan struct{})
	go func() {
		defer close(polled)
		tick := time.NewTicker(5 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ran:
				return
			case <-tick.C:
				if _, err := os.Stat(built); err == nil {
					cancel()
					return
				}
			}
		}
	}()
	_, err = tool.Run(ctx, env, run.Side{Name: "head", Root: env.HeadRoot}, plan)
	close(ran)
	<-polled
	if err == nil {
		t.Fatal("Run returned no error: it ended before the cancel, so the row proved nothing")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Run returned %v, want the cancellation", err)
	}
	tscRequireNoOutput(t, repo)
	tscRequireNoTwin(t, repo)
}

func TestIntegrationTscBuildReadsNoOutputAnEarlierRunLeft(t *testing.T) {
	requireTools(t, "bun", "git")
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("QUALITY_TSC_REAL_BUN", bun)
	log := tscRecordBunCalls(t, "exec \"$QUALITY_TSC_REAL_BUN\" \"$@\"\n")
	repo := prepareJSFixture(t, map[string]string{
		".gitignore":                      "node_modules/\n.tsbuild/\n",
		"packages/linked/package.json":    `{ "name": "@quality-fixture/linked", "private": true, "type": "module", "exports": { ".": { "types": "./src/x.ts", "bun": "./src/x.ts" } } }` + "\n",
		"packages/linked/src/x.ts":        "export const x: number = 1;\n",
		"packages/app/tsconfig.app.json":  tscCompositeProgram("app", "src", "ES2022"),
		"packages/app/tsconfig.test.json": tscCompositeProgram("test", "test", "ES2022", "./tsconfig.app.json"),
		"packages/app/src/y.ts":           "import { x } from \"@quality-fixture/linked\";\nexport const y = x;\n",
		"packages/app/test/y.test.ts":     "import { y } from \"../src/y\";\n\nexport const z: number = y;\n",
	})
	base := testgit.Git(t, repo, "rev-parse", "HEAD")
	link := filepath.Join(repo, "node_modules", "@quality-fixture", "linked")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..", "..", "packages", "linked"), link); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := PrepareJS(ctx, repo); err != nil {
		t.Fatal(err)
	}
	testgit.Write(t, repo, map[string]string{
		"packages/app/.tsbuild/app/src/y.d.ts":               string(tscCaptured(t, "stale-app.y.d.ts.out")),
		"packages/app/.tsbuild/app/tsconfig.app.tsbuildinfo": string(tscCaptured(t, "stale-app.tsconfig.app.tsbuildinfo.out")),
	})
	testgit.Commit(t, repo, map[string]string{
		"packages/linked/src/x.ts": "export const x: string = \"1\";\n",
	}, nil, "x becomes a string")
	compiler := tscCompiler(run.Env{HeadRoot: repo})
	out, err := command(ctx, repo, nil, "bun", compiler, "-b", "--dry", "--verbose", "packages/app/tsconfig.app.json")
	if err != nil {
		t.Fatal(err)
	}
	if printed := string(out.Stdout) + string(out.Stderr); out.Exit != 0 || !strings.Contains(printed, "is up to date") {
		t.Fatalf("tsc -b --dry exited %d and reads the app program as out of date, so the row tests no stale output; regenerate stale-app.y.d.ts.out and stale-app.tsconfig.app.tsbuildinfo.out with the pinned compiler before changing packages/linked/src/x.ts:\n%s", out.Exit, printed)
	}
	env := prepareJSEnv(t, repo, base)
	files := []string{"packages/linked/src/x.ts"}
	tool := NewTsc()
	plan, err := tool.Plan(ctx, env, nil, files, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"packages/app/tsconfig.app.json", "packages/app/tsconfig.test.json"}; !reflect.DeepEqual(plan.Units, want) || len(plan.Unread) != 0 {
		t.Fatalf("plan units %v, unread %v; want %v and nothing unread", plan.Units, plan.Unread, want)
	}
	head, err := tool.Run(ctx, env, run.Side{Name: "head", Root: env.HeadRoot, Files: files}, plan)
	if err != nil {
		t.Fatal(err)
	}
	tscRequireNothingUnread(t, head)
	if len(head.Findings) != 1 || head.Findings[0].Rule != "TS2322" || head.Findings[0].Path != "packages/app/test/y.test.ts" || head.Findings[0].Line != 3 {
		t.Fatalf("head findings %#v, want exactly TS2322 at packages/app/test/y.test.ts:3", head.Findings)
	}
	tscRequireNoOutput(t, repo)
	tscRequireNoTwin(t, repo)
	clean := compiler + " -b --clean packages/app/tsconfig.app.json packages/app/tsconfig.test.json"
	tscRequireBunCalls(t, log, env.HeadRoot, clean, 2)
	tscRequireTwinCalls(t, log, clean, 2)
	tscRequireTwinCalls(t, log, compiler+" -b --noCheck packages/app/tsconfig.app.json", 1)
}

func TestIntegrationTscBuildThatCannotStartIsUnreadable(t *testing.T) {
	requireTools(t, "bun", "git")
	repo := prepareJSFixture(t, map[string]string{
		"packages/app/tsconfig.app.json":   tscCompositeProgram("app", "src", "ES2022"),
		"packages/app/tsconfig.test.json":  tscCompositeProgram("test", "test", "ES2022", "./tsconfig.app.json"),
		"packages/app/src/values.ts":       tscAppValues,
		"packages/app/test/values.test.ts": tscTestValues,
	})
	base := testgit.Git(t, repo, "rev-parse", "HEAD")
	testgit.Commit(t, repo, map[string]string{
		"packages/app/tsconfig.app.json": tscCompositeProgram("app", "src", "ES2022", "./tsconfig.test.json"),
	}, nil, "a reference cycle")
	env := prepareJSEnv(t, repo, base)
	tool := NewTsc()
	ctx := context.Background()
	plan, err := tool.Plan(ctx, env, nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"packages/app/tsconfig.app.json", "packages/app/tsconfig.test.json"}; !reflect.DeepEqual(plan.Units, want) {
		t.Fatalf("plan units %v, want %v", plan.Units, want)
	}
	_, err = tool.Run(ctx, env, run.Side{Name: "head", Root: env.HeadRoot}, plan)
	var u *run.Unreadable
	if !errors.As(err, &u) || !strings.Contains(u.Reason, "tsc -b ") || !strings.Contains(u.Reason, "exited 4") || !strings.Contains(u.Reason, "TS6202") {
		t.Fatalf("err = %v, want *run.Unreadable naming the build, its exit 4 and TS6202", err)
	}
}

func TestIntegrationTscSolutionIsSkippedAndSelectionFollowsReferences(t *testing.T) {
	requireTools(t, "bun", "git")
	repo := prepareJSFixture(t, map[string]string{
		"packages/app/tsconfig.json":       `{ "files": [], "references": [{ "path": "./tsconfig.app.json" }, { "path": "./tsconfig.test.json" }] }` + "\n",
		"packages/app/tsconfig.app.json":   tscCompositeProgram("app", "src", "ES2022"),
		"packages/app/tsconfig.test.json":  tscCompositeProgram("test", "test", "ES2022", "./tsconfig.app.json"),
		"packages/app/src/values.ts":       tscAppValues,
		"packages/app/test/values.test.ts": tscTestValues,
	})
	base := testgit.Git(t, repo, "rev-parse", "HEAD")
	testgit.Commit(t, repo, map[string]string{
		"packages/app/src/values.ts": "export function values(): number[] | undefined {\n  return [1, 2];\n}\n",
	}, nil, "values may be undefined")
	env := prepareJSEnv(t, repo, base)
	files := []string{"packages/app/src/values.ts"}
	tool := NewTsc()
	ctx := context.Background()
	plan, err := tool.Plan(ctx, env, files, files, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"packages/app/tsconfig.app.json", "packages/app/tsconfig.test.json"}; !reflect.DeepEqual(plan.Units, want) || len(plan.Unread) != 0 {
		t.Fatalf("plan units %v, unread %v; want %v and nothing unread", plan.Units, plan.Unread, want)
	}
	before, err := tool.Run(ctx, env, run.Side{Name: "base", Root: env.BaseRoot, Files: files}, plan)
	if err != nil {
		t.Fatal(err)
	}
	after, err := tool.Run(ctx, env, run.Side{Name: "head", Root: env.HeadRoot, Files: files}, plan)
	if err != nil {
		t.Fatal(err)
	}
	tscRequireNothingUnread(t, before, after)
	if before.Inputs != 2 || after.Inputs != 2 {
		t.Fatalf("inputs %d and %d, want 2 programs on each side", before.Inputs, after.Inputs)
	}
	added := prepareJSNew(before.Findings, after.Findings)
	if len(added) != 1 || added[0].Rule != "TS2532" || added[0].Path != "packages/app/test/values.test.ts" || added[0].Line != 3 {
		t.Fatalf("new findings %#v, want exactly TS2532 at packages/app/test/values.test.ts:3", added)
	}
}

func TestIntegrationTscSharedOutputBuildsAreIndependent(t *testing.T) {
	requireTools(t, "bun", "git", "cp", "rm", "flock")
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("QUALITY_TSC_REAL_BUN", bun)
	for _, layout := range []string{"escaped outDir", "symlinked outDir", "distinct escaped buildinfo", "twin check failure", "cleanup errors", "run and cleanup errors"} {
		t.Run(layout, func(t *testing.T) {
			outDir := "../shared"
			if layout == "symlinked outDir" {
				outDir = "out"
			}
			consumerOutput := `"outDir": ".tsbuild/consumer"`
			escapedBuildInfo := layout != "escaped outDir" && layout != "symlinked outDir"
			if escapedBuildInfo {
				consumerOutput = `"rootDir": "..", "outDir": "../shared"`
			}
			repo := prepareJSFixture(t, map[string]string{
				"tsconfig.producer.json": fmt.Sprintf(`{
  "compilerOptions": {
    "target": "ES2022", "lib": ["ES2022"], "module": "ESNext", "moduleResolution": "bundler", "types": [],
    "composite": true, "emitDeclarationOnly": true, "rootDir": "src", "outDir": %q, "tsBuildInfoFile": %q
  },
  "files": ["src/values.ts"]
}
`, outDir, outDir+"/producer.tsbuildinfo"),
				"tsconfig.consumer.json": fmt.Sprintf(`{
  "compilerOptions": {
    "target": "ES2022", "lib": ["ES2022"], "module": "ESNext", "moduleResolution": "bundler", "types": [],
    "composite": true, "emitDeclarationOnly": true, %s
  },
  "files": ["use.ts"],
  "references": [{ "path": "./tsconfig.producer.json" }]
}
`, consumerOutput),
				"src/values.ts": tscAppValues,
				"use.ts":        "import { values } from \"./src/values\";\nexport const first: number = values()[0];\n",
			})
			shared := filepath.Join(filepath.Dir(repo), "shared")
			if layout == "symlinked outDir" {
				shared = t.TempDir()
				if err := os.Symlink(shared, filepath.Join(repo, outDir)); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.MkdirAll(shared, 0o755); err != nil {
				t.Fatal(err)
			}
			unrelated := filepath.Join(shared, "unrelated.txt")
			if err := os.WriteFile(unrelated, []byte("keep\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			state := t.TempDir()
			events := filepath.Join(state, "events")
			declaration := filepath.Join(shared, "values.d.ts")
			buildInfo := filepath.Join(shared, "producer.tsbuildinfo")
			t.Setenv("QUALITY_TSC_OUTPUT_ROOT", repo)
			t.Setenv("QUALITY_TSC_OUTPUT_STATE", state)
			t.Setenv("QUALITY_TSC_OUTPUT_DECLARATION", declaration)
			t.Setenv("QUALITY_TSC_OUTPUT_BUILD_INFO", buildInfo)
			t.Setenv("QUALITY_TSC_OUTPUT_SHARED", shared)
			t.Setenv("QUALITY_TSC_OUTPUT_MODE", layout)
			t.Setenv("QUALITY_TSC_OUTPUT_ESCAPED", fmt.Sprint(escapedBuildInfo))
			tscRecordBunCalls(t, `tree=root
if [ "$PWD" != "$QUALITY_TSC_OUTPUT_ROOT" ]; then tree=twin; fi
case "$2 $3" in
  "-b --clean")
    count=0
    if [ -f "$QUALITY_TSC_OUTPUT_STATE/$tree.cleans" ]; then
      read -r count < "$QUALITY_TSC_OUTPUT_STATE/$tree.cleans"
    fi
    count=$((count + 1))
    printf '%s\n' "$count" > "$QUALITY_TSC_OUTPUT_STATE/$tree.cleans"
    "$QUALITY_TSC_REAL_BUN" "$@"
    status=$?
    if [ "$status" -ne 0 ]; then exit "$status"; fi
    if [ -e "$QUALITY_TSC_OUTPUT_DECLARATION" ] || [ -e "$QUALITY_TSC_OUTPUT_BUILD_INFO" ]; then
      printf '%s clean left shared compiler outputs\n' "$tree" >&2
      exit 71
    fi
    printf '%s clean\n' "$tree" >> "$QUALITY_TSC_OUTPUT_STATE/events"
    if [ "$count" -eq 2 ]; then
      case "$QUALITY_TSC_OUTPUT_MODE" in
        "cleanup errors"|"run and cleanup errors")
          if [ "$tree" = root ]; then
            printf 'first final cleanup failed\n' >&2
            exit 75
          fi
          printf 'second final cleanup failed\n' >&2
          exit 76;;
      esac
    fi
    exit 0;;
  "-b --noCheck")
    exec 9>"$QUALITY_TSC_OUTPUT_STATE/build.lock"
    flock 9 || exit "$?"
    if [ -e "$QUALITY_TSC_OUTPUT_DECLARATION" ] || [ -e "$QUALITY_TSC_OUTPUT_BUILD_INFO" ]; then
      printf '%s build reused shared compiler outputs\n' "$tree" >> "$QUALITY_TSC_OUTPUT_STATE/events"
    fi
    "$QUALITY_TSC_REAL_BUN" "$@"
    status=$?
    if [ "$status" -ne 0 ]; then exit "$status"; fi
    if [ ! -f "$QUALITY_TSC_OUTPUT_DECLARATION" ] || [ ! -f "$QUALITY_TSC_OUTPUT_BUILD_INFO" ]; then
      printf '%s build emitted no shared declaration or build info\n' "$tree" >&2
      exit 73
    fi
    cat "$QUALITY_TSC_OUTPUT_DECLARATION" > "$QUALITY_TSC_OUTPUT_STATE/$tree.declaration" || exit "$?"
    printf '%s build\n' "$tree" >> "$QUALITY_TSC_OUTPUT_STATE/events"
    exit 0;;
esac
case " $* " in
  *" --listFiles "*)
    "$QUALITY_TSC_REAL_BUN" "$@"
    status=$?
    if [ "$QUALITY_TSC_OUTPUT_ESCAPED" = true ]; then
      info="$QUALITY_TSC_OUTPUT_SHARED/${PWD##*/}/tsconfig.consumer.tsbuildinfo"
      if [ ! -f "$info" ]; then
        printf '%s check emitted no distinct escaped build info: %s\n' "$tree" "$info" >&2
        exit 77
      fi
      printf '%s' "$info" > "$QUALITY_TSC_OUTPUT_STATE/$tree.build-info"
    fi
    printf '%s check\n' "$tree" >> "$QUALITY_TSC_OUTPUT_STATE/events"
    if [ "$tree" = twin ]; then
      case "$QUALITY_TSC_OUTPUT_MODE" in
        "twin check failure"|"run and cleanup errors")
          printf 'twin failed after emitting build info\n' >&2
          exit 74;;
      esac
    fi
    exit "$status";;
esac
exec "$QUALITY_TSC_REAL_BUN" "$@"
`)
			ctx := context.Background()
			env := run.Env{Repo: repo, HeadRoot: repo}
			plan := run.Plan{Pin: "5.9.3", Units: []string{"tsconfig.consumer.json"}}
			result, err := NewTsc().Run(ctx, env, run.Side{Name: "head", Root: repo, Files: []string{"use.ts"}}, plan)
			runFailure := layout == "twin check failure" || layout == "run and cleanup errors"
			cleanupFailure := layout == "cleanup errors" || layout == "run and cleanup errors"
			switch {
			case runFailure:
				if err == nil || !strings.Contains(err.Error(), "exited 74") || !strings.Contains(err.Error(), "twin failed after emitting build info") ||
					strings.Contains(err.Error(), "final cleanup failed") {
					t.Fatalf("Run error %v, want the primary twin failure rather than a cleanup failure", err)
				}
			case cleanupFailure:
				if err == nil || !strings.Contains(err.Error(), "exited 75") || !strings.Contains(err.Error(), "first final cleanup failed") ||
					strings.Contains(err.Error(), "second final cleanup failed") {
					t.Fatalf("Run error %v, want the first final cleanup failure", err)
				}
			default:
				if err != nil {
					t.Fatal(err)
				}
				tscRequireNothingUnread(t, result)
				if result.Version != "5.9.3" || result.Inputs != 1 || len(result.Findings) != 1 {
					t.Fatalf("result %+v, want compiler 5.9.3, one strict consumer and one declaration-dependent error", result)
				}
				finding := result.Findings[0]
				if finding.Rule != "TS2322" || finding.Path != "use.ts" || finding.Line != 2 ||
					finding.Message != "Type 'number | undefined' is not assignable to type 'number'. Type 'undefined' is not assignable to type 'number'." {
					t.Fatalf("finding %+v, want the generated declaration's number[] to produce TS2322 at use.ts:2", finding)
				}
			}
			for _, tree := range []string{"root", "twin"} {
				data, err := os.ReadFile(filepath.Join(state, tree+".declaration"))
				if err != nil {
					t.Fatal(err)
				}
				if string(data) != "export declare function values(): number[];\n" {
					t.Fatalf("%s emitted %q, want the real producer's number[] declaration", tree, data)
				}
				if escapedBuildInfo {
					info, err := os.ReadFile(filepath.Join(state, tree+".build-info"))
					if err != nil {
						t.Fatal(err)
					}
					if _, err := os.Stat(string(info)); !errors.Is(err, fs.ErrNotExist) {
						t.Fatalf("Run left %s's distinct escaped build info %s: %v", tree, info, err)
					}
				}
			}
			data, err := os.ReadFile(events)
			if err != nil {
				t.Fatal(err)
			}
			if want := "root clean\nroot build\nroot check\ntwin clean\ntwin build\ntwin check\nroot clean\ntwin clean\n"; string(data) != want {
				t.Fatalf("output lifecycle:\n%swant:\n%s", data, want)
			}
			for _, file := range []string{declaration, buildInfo} {
				if _, err := os.Stat(file); !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("Run left shared output %s: %v", file, err)
				}
			}
			if data, err := os.ReadFile(unrelated); err != nil || string(data) != "keep\n" {
				t.Fatalf("shared unrelated file = %q, %v; want keep", data, err)
			}
			tscRequireNoTwin(t, repo)
		})
	}
	t.Run("check ownership", tscCheckOwnership)
	t.Run("mutating input capture", tscMutatingCheckInputs)
}

func tscCheckOwnership(t *testing.T) {
	requireTools(t, "mkfifo")
	for _, mode := range []string{"direct trace", "inherited trace", "shared composite buildinfo", "nonwriting plain"} {
		t.Run(mode, func(t *testing.T) {
			options := `"target": "ES2022", "lib": ["ES2022"], "module": "ESNext", "moduleResolution": "bundler", "types": []`
			extra := ""
			files := map[string]string{
				"value.ts": "const values: number[] = [];\nexport const first: number = values[0];\n",
				"loose.ts": "export const loose = 1;\n",
			}
			switch mode {
			case "direct trace":
				options += `, "incremental": true, "generateTrace": "../shared"`
			case "inherited trace":
				options += `, "incremental": true`
				files["options.json"] = `{"compilerOptions": {"generateTrace": "../shared"}}` + "\n"
				extra = `"extends": "./options.json",`
			case "shared composite buildinfo":
				options += `, "composite": true, "tsBuildInfoFile": "../shared/check.tsbuildinfo"`
			}
			for _, name := range []string{"a", "b"} {
				files["tsconfig."+name+".json"] = fmt.Sprintf(`{%s "compilerOptions": {%s}, "files": ["value.ts"]}`+"\n", extra, options)
			}
			repo := prepareJSFixture(t, files)
			shared := filepath.Join(filepath.Dir(repo), "shared")
			if err := os.MkdirAll(shared, 0o755); err != nil {
				t.Fatal(err)
			}
			unrelated := filepath.Join(shared, "unrelated.txt")
			if err := os.WriteFile(unrelated, []byte("keep\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			state := t.TempDir()
			ready := tscOwnershipPipe(t, state, "ready")
			var releases []*os.File
			for _, name := range []string{"root-tsconfig.a.json", "root-tsconfig.b.json", "twin-tsconfig.a.json", "twin-tsconfig.b.json"} {
				releases = append(releases, tscOwnershipPipe(t, state, name))
			}
			t.Setenv("QUALITY_TSC_OWNERSHIP_ROOT", repo)
			t.Setenv("QUALITY_TSC_OWNERSHIP_STATE", state)
			t.Setenv("QUALITY_TSC_OWNERSHIP_MODE", mode)
			log := tscRecordBunCalls(t, `case " $* " in
  *" --listFiles "*|*" --listFilesOnly "*)
    tree=root
    if [ "$PWD" != "$QUALITY_TSC_OWNERSHIP_ROOT" ]; then tree=twin; fi
    exclusive=
    held=
    case "$QUALITY_TSC_OWNERSHIP_MODE" in
      "direct trace"|"inherited trace") exclusive=1;;
      "shared composite buildinfo") [ "$4" = --listFilesOnly ] || exclusive=1;;
      "nonwriting plain") [ "$4" = --listFilesOnly ] || held=1;;
    esac
    if [ -n "$exclusive" ]; then
      exec 9>"$QUALITY_TSC_OWNERSHIP_STATE/writer.lock"
      if ! flock -n 9; then
        printf 'overlapping output owner: %s %s\n' "$tree" "$3" >&2
        exit 78
      fi
    fi
    printf '%s %s start\n' "$tree" "$3" >> "$QUALITY_TSC_OWNERSHIP_STATE/events"
    if [ -n "$held" ]; then
      printf 'ready\n' > "$QUALITY_TSC_OWNERSHIP_STATE/ready"
      read -r released < "$QUALITY_TSC_OWNERSHIP_STATE/$tree-$3"
    fi
    "$QUALITY_TSC_REAL_BUN" "$@"
    status=$?
    printf '%s %s end\n' "$tree" "$3" >> "$QUALITY_TSC_OWNERSHIP_STATE/events"
    exit "$status";;
esac
exec "$QUALITY_TSC_REAL_BUN" "$@"
`)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			env := run.Env{Repo: repo, HeadRoot: repo}
			tool := NewTsc()
			changed := []string{"value.ts", "loose.ts"}
			plan, err := tool.Plan(ctx, env, nil, changed, false)
			if err != nil {
				t.Fatal(err)
			}
			programs := []string{"tsconfig.a.json", "tsconfig.b.json"}
			if !reflect.DeepEqual(plan.Units, programs) {
				t.Fatalf("plan units %v, want both checks %v", plan.Units, programs)
			}
			planned, err := os.ReadFile(filepath.Join(state, "events"))
			if err != nil {
				t.Fatal(err)
			}
			if mode == "direct trace" || mode == "inherited trace" {
				const want = "root tsconfig.a.json start\nroot tsconfig.a.json end\nroot tsconfig.b.json start\nroot tsconfig.b.json end\n"
				if string(planned) != want {
					t.Fatalf("planning trace ownership order:\n%swant:\n%s", planned, want)
				}
			}
			if err := os.WriteFile(filepath.Join(state, "events"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
			var answer struct {
				result run.Result
				err    error
			}
			ran := make(chan struct{})
			go func() {
				answer.result, answer.err = tool.Run(ctx, env, run.Side{Name: "head", Root: repo, Files: changed}, plan)
				close(ran)
			}()
			defer func() {
				cancel()
				<-ran
			}()
			if mode == "nonwriting plain" {
				started := make(chan struct{})
				var readyErr error
				go func() {
					defer close(started)
					var data [1]byte
					lines := 0
					for lines < 4 {
						if _, readyErr = ready.Read(data[:]); readyErr != nil {
							return
						}
						if data[0] == '\n' {
							lines++
						}
					}
				}()
				defer func() {
					cancel()
					if _, err := ready.Write([]byte("\n\n\n\n")); err != nil {
						t.Error(err)
					}
					<-started
				}()
				select {
				case <-started:
					if readyErr != nil {
						t.Fatal(readyErr)
					}
					for _, release := range releases {
						if _, err := release.Write([]byte("\n")); err != nil {
							t.Fatal(err)
						}
					}
				case <-ran:
					t.Fatalf("Run ended before four nonwriting checks overlapped across and within roots: %v", answer.err)
				}
			}
			<-ran
			if answer.err != nil {
				t.Fatal(answer.err)
			}
			result := answer.result
			if result.Version != "5.9.3" || result.Inputs != 2 || len(result.Findings) != 1 ||
				!reflect.DeepEqual(result.Unread, []string{"loose.ts"}) {
				t.Fatalf("result %+v, want two checked programs, one shared finding and only loose.ts unread", result)
			}
			finding := result.Findings[0]
			if finding.Rule != "TS2322" || finding.Path != "value.ts" || finding.Line != 2 ||
				finding.Message != "Type 'number | undefined' is not assignable to type 'number'. Type 'undefined' is not assignable to type 'number'." {
				t.Fatalf("finding %+v, want the unchanged strict indexed-access diagnostic", finding)
			}
			const plain = " --noEmit --pretty false --incremental false --noErrorTruncation --strict --noUncheckedIndexedAccess --exactOptionalPropertyTypes --noImplicitOverride --listFiles"
			const composite = " --noEmit --pretty false --noErrorTruncation --strict --noUncheckedIndexedAccess --exactOptionalPropertyTypes --noImplicitOverride --listFiles"
			flags := plain
			if mode == "shared composite buildinfo" {
				flags = composite
			}
			compiler := tscCompiler(env)
			for _, program := range programs {
				tscRequireConfigQueries(t, log, repo, compiler, program, 1)
				args := compiler + " -p " + program + flags
				tscRequireBunCalls(t, log, repo, args, 1)
				tscRequireTwinCalls(t, log, args, 1)
			}
			if mode != "shared composite buildinfo" {
				calls, err := os.ReadFile(log)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(calls), compiler+" -b ") {
					t.Fatalf("plain checks acquired build or clean invocations:\n%s", calls)
				}
			}
			if mode != "nonwriting plain" {
				data, err := os.ReadFile(filepath.Join(state, "events"))
				if err != nil {
					t.Fatal(err)
				}
				const want = "root tsconfig.a.json start\nroot tsconfig.a.json end\nroot tsconfig.b.json start\nroot tsconfig.b.json end\ntwin tsconfig.a.json start\ntwin tsconfig.a.json end\ntwin tsconfig.b.json start\ntwin tsconfig.b.json end\n"
				if string(data) != want {
					t.Fatalf("output ownership order:\n%swant:\n%s", data, want)
				}
			}
			if mode == "direct trace" || mode == "inherited trace" {
				for _, name := range []string{"trace.json", "types.json"} {
					if data, err := os.ReadFile(filepath.Join(shared, name)); err != nil || len(data) == 0 {
						t.Fatalf("retained %s = %d bytes, %v; want the last serialized compiler's trace", name, len(data), err)
					}
				}
			}
			if mode == "shared composite buildinfo" {
				if _, err := os.Stat(filepath.Join(shared, "check.tsbuildinfo")); !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("Run left shared composite build info: %v", err)
				}
			}
			if data, err := os.ReadFile(unrelated); err != nil || string(data) != "keep\n" {
				t.Fatalf("shared unrelated file = %q, %v; want keep", data, err)
			}
			tscRequireNoTwin(t, repo)
		})
	}
}

func tscOwnershipPipe(t *testing.T, dir, name string) *os.File {
	t.Helper()
	path := filepath.Join(dir, name)
	if out, err := command(context.Background(), dir, nil, "mkfifo", path); err != nil || out.Exit != 0 {
		t.Fatalf("mkfifo %s: %+v, %v", path, out, err)
	}
	pipe, err := os.OpenFile(path, os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pipe.Close() })
	return pipe
}

func TestTscCleanupDoesNotRenewACanceledContext(t *testing.T) {
	requireTools(t, "bun", "mkfifo", "rm")
	state := t.TempDir()
	root, twin := filepath.Join(state, "root"), filepath.Join(state, "twin")
	for _, dir := range []string{root, twin} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	ready := tscOwnershipPipe(t, state, "ready")
	tscOwnershipPipe(t, state, "blocked")
	t.Setenv("QUALITY_TSC_CLEANUP_STATE", state)
	log := tscRecordBunCalls(t, `if [ "$PWD" = "$QUALITY_TSC_CLEANUP_STATE/root" ]; then
  printf 'ready\n' > "$QUALITY_TSC_CLEANUP_STATE/ready"
  read -r blocked < "$QUALITY_TSC_CLEANUP_STATE/blocked"
fi
`)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ran := make(chan struct{})
	var cleanErr error
	go func() {
		cleanErr = tscCleanup(ctx, "compiler.js", root, twin, []string{"tsconfig.json"})
		close(ran)
	}()
	started := make(chan struct{})
	var readyErr error
	go func() {
		defer close(started)
		var data [1]byte
		_, readyErr = ready.Read(data[:])
	}()
	defer func() {
		cancel()
		if _, err := ready.Write([]byte("\n")); err != nil {
			t.Error(err)
		}
		<-started
		<-ran
	}()
	select {
	case <-started:
		if readyErr != nil {
			t.Fatal(readyErr)
		}
	case <-ran:
		t.Fatalf("cleanup ended before the first clean started: %v", cleanErr)
	}
	cancel()
	<-ran
	if !errors.Is(cleanErr, context.Canceled) {
		t.Fatalf("cleanup error %v, want the shared context's cancellation", cleanErr)
	}
	tscRequireBunCalls(t, log, root, "compiler.js -b --clean tsconfig.json", 1)
	tscRequireBunCalls(t, log, twin, "compiler.js -b --clean tsconfig.json", 0)
	if _, err := os.Stat(twin); err != nil {
		t.Fatalf("canceled cleanup removed its twin with a renewed context: %v", err)
	}
}

func tscMutatingCheckInputs(t *testing.T) {
	program := `{"compilerOptions": {"target": "ES2022", "lib": ["ES2022"], "types": [], "composite": true, "tsBuildInfoFile": "../shared/check.tsbuildinfo"}, "files": ["value.ts"]}` + "\n"
	repo := prepareJSFixture(t, map[string]string{
		"tsconfig.a.json": program,
		"tsconfig.b.json": program,
		"value.ts":        "export const first = 1;\n",
	})
	tscRecordBunCalls(t, `if [ "$2" = -p ] && [ "$3" = tsconfig.b.json ]; then
  printf 'export const first = 2;\n' > value.ts
fi
exec "$QUALITY_TSC_REAL_BUN" "$@"
`)
	ctx := context.Background()
	if err := PrepareJS(ctx, repo); err != nil {
		t.Fatal(err)
	}
	env := run.Env{Repo: repo, HeadRoot: repo}
	compiler := tscCompiler(env)
	programs := []string{"tsconfig.a.json", "tsconfig.b.json"}
	configs, err := tscConfigs(ctx, compiler, repo, programs)
	if err != nil {
		t.Fatal(err)
	}
	steps := tscStepsFor(programs, configs)
	defer func() {
		if err := tscCleanup(ctx, compiler, repo, "", steps.Clean); err != nil {
			t.Error(err)
		}
	}()
	executions, err := tscRunAt(ctx, compiler, repo, steps)
	if err != nil {
		t.Fatal(err)
	}
	var inputs []tscInput
	for _, execution := range executions {
		if len(execution.Diagnostics) != 0 {
			t.Fatalf("check diagnostics %+v, want no errors", execution.Diagnostics)
		}
		for _, input := range execution.Files {
			if input.Path == filepath.Join(repo, "value.ts") {
				inputs = append(inputs, input)
			}
		}
	}
	if len(inputs) != 2 || inputs[0].Sum == inputs[1].Sum {
		t.Fatalf("captured inputs %+v, want each mutating check's different bytes at the same reached path", inputs)
	}
}

func TestTscWriterCapturesInputsBeforeStartingAnotherCheck(t *testing.T) {
	root := t.TempDir()
	log := tscRecordBunCalls(t, `printf '%s/removed.ts\n' "$PWD"
`)
	steps := tscStepsFor([]string{"tsconfig.a.json", "tsconfig.b.json"}, map[string]tscConfig{
		"tsconfig.a.json": {Composite: true},
		"tsconfig.b.json": {},
	})
	_, err := tscRunAt(context.Background(), "compiler.js", root, steps)
	var unreadable *run.Unreadable
	if !errors.As(err, &unreadable) || !strings.Contains(unreadable.Reason, "tsconfig.a.json: tsc reached input") ||
		!strings.Contains(unreadable.Reason, "removed.ts") {
		t.Fatalf("check error %v, want the writer's missing reached input", err)
	}
	const first = "compiler.js -p tsconfig.a.json --noEmit --pretty false --noErrorTruncation --strict --noUncheckedIndexedAccess --exactOptionalPropertyTypes --noImplicitOverride --listFiles"
	const second = "compiler.js -p tsconfig.b.json --noEmit --pretty false --incremental false --noErrorTruncation --strict --noUncheckedIndexedAccess --exactOptionalPropertyTypes --noImplicitOverride --listFiles"
	tscRequireBunCalls(t, log, root, first, 1)
	tscRequireBunCalls(t, log, root, second, 0)
}

func TestTscCleanupAttemptsTwinAndRemovalAfterFirstFailure(t *testing.T) {
	requireTools(t, "bun", "rm")
	state := t.TempDir()
	root, twin := filepath.Join(state, "root"), filepath.Join(state, "twin")
	for _, dir := range []string{root, twin} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		testgit.Write(t, dir, map[string]string{"tsconfig.json": "{}\n"})
	}
	rootOutput := filepath.Join(state, "root.tsbuildinfo")
	twinOutput := filepath.Join(state, "twin.tsbuildinfo")
	for _, file := range []string{rootOutput, twinOutput} {
		if err := os.WriteFile(file, []byte("generated\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("QUALITY_TSC_CLEANUP_STATE", state)
	log := tscRecordBunCalls(t, `if [ ! -f tsconfig.json ]; then exit 79; fi
tree=${PWD##*/}
rm -- "$QUALITY_TSC_CLEANUP_STATE/$tree.tsbuildinfo" || exit "$?"
printf '%s final clean failed\n' "$tree" >&2
if [ "$tree" = root ]; then exit 75; fi
exit 76
`)
	err := tscCleanup(context.Background(), "compiler.js", root, twin, []string{"tsconfig.json"})
	if err == nil || !strings.Contains(err.Error(), "exited 75") || !strings.Contains(err.Error(), "root final clean failed") ||
		strings.Contains(err.Error(), "twin final clean failed") {
		t.Fatalf("cleanup error %v, want the first failure", err)
	}
	for _, dir := range []string{root, twin} {
		tscRequireBunCalls(t, log, dir, "compiler.js -b --clean tsconfig.json", 1)
	}
	for _, path := range []string{rootOutput, twinOutput, twin} {
		if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("cleanup left %s after the first failure: %v", path, err)
		}
	}
}
