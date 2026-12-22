package tools

import (
	"context"
	"encoding/json"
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

// tscCaptured reads one captured output of testdata/tsc. Each was made with TypeScript 5.9.3 in a
// temporary directory, where <npm> is an install of tools/quality/npm: each diagnostics capture,
// tsNNNN.out, by
//
//	bun <npm>/node_modules/typescript/lib/tsc.js -p <program> --noEmit --pretty false \
//	  --incremental false --strict --noUncheckedIndexedAccess --exactOptionalPropertyTypes \
//	  --noImplicitOverride > <name>
//
// (ts6305.out without --incremental false), and each configuration capture,
// showconfig-<kind>.json.out, by
//
//	bun <npm>/node_modules/typescript/lib/tsc.js --showConfig -p <config> > <name>
//
// whose name ends in .out so that Biome, which formats every .json file of the tree, keeps what tsc
// printed. Each test names its program and the exit status.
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
	if want := []string{"docs/site/tsconfig.json", "packages/dispatch/tsconfig.base.json", "tools/moves/internal/transform/testdata/specifiers/suffixes/tsconfig.json", "tools/moves/internal/transform/testdata/specifiers/tsconfig.json"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("excluded programs %v, want %v", names, want)
	}
	// packages/dispatch/tsconfig.json stays a program by path, as does another tsconfig.base.json:
	// only the package's options-only base is excluded.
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

// Recording at the process boundary catches duplicate queries without replacing adapter logic.
// Solution-only stand-ins keep discovery isolation tests independent of a TypeScript install.
func tscRecordConfigQueries(t *testing.T, execute string) string {
	t.Helper()
	bin := t.TempDir()
	log := filepath.Join(t.TempDir(), "configs")
	if err := os.WriteFile(log, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
if [ "$2" = --showConfig ]; then
  printf '%s\t%s\t%s\n' "$PWD" "$1" "$4" >> "$QUALITY_TSC_CONFIG_QUERIES"
fi
` + execute
	if err := testexec.WriteFile(filepath.Join(bin, "bun"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("QUALITY_TSC_CONFIG_QUERIES", log)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

func tscRequireConfigQueries(t *testing.T, log, root, compiler, program string, want int) {
	t.Helper()
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	record := root + "\t" + compiler + "\t" + program + "\n"
	if got := strings.Count(string(data), record); got != want {
		t.Fatalf("--showConfig for %s in %s with %s ran %d times, want %d\n%s", program, root, compiler, got, want, data)
	}
}

func tscDiscoveryStandin(t *testing.T) string {
	t.Helper()
	return tscRecordConfigQueries(t, `case "$1" in install) exit 0;; esac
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

func tscDiscoveryRoot(t *testing.T) string {
	t.Helper()
	return testgit.Init(t, map[string]string{
		"bun.lock":      prepareJSLock,
		"tsconfig.json": "{\"compilerOptions\": {}, \"files\": []}\n",
		"value.ts":      "export const value = 1;\n",
	})
}

func TestTscRunReusesPlanConfigDiscovery(t *testing.T) {
	log := tscDiscoveryStandin(t)
	env := run.Env{BaseRoot: tscDiscoveryRoot(t), HeadRoot: tscDiscoveryRoot(t)}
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
	for _, change := range []string{"unplanned side", "different root", "different compiler", "new tool", "new plan"} {
		t.Run(change, func(t *testing.T) {
			log := tscDiscoveryStandin(t)
			env := run.Env{BaseRoot: tscDiscoveryRoot(t), HeadRoot: tscDiscoveryRoot(t)}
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
				side.Root = tscDiscoveryRoot(t)
			case "different compiler":
				env.HeadRoot = tscDiscoveryRoot(t)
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
	env := run.Env{BaseRoot: tscDiscoveryRoot(t), HeadRoot: tscDiscoveryRoot(t)}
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
	for _, failure := range []string{"unreadable config", "canceled context"} {
		t.Run(failure, func(t *testing.T) {
			log := tscDiscoveryStandin(t)
			env := run.Env{BaseRoot: tscDiscoveryRoot(t), HeadRoot: tscDiscoveryRoot(t)}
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

func TestIntegrationTsc(t *testing.T) {
	requireTools(t, "bun", "git")
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("QUALITY_TSC_REAL_BUN", bun)
	log := tscRecordConfigQueries(t, "exec \"$QUALITY_TSC_REAL_BUN\" \"$@\"\n")
	program := `{
  "compilerOptions": { "target": "ES2022", "module": "ESNext", "moduleResolution": "bundler", "noEmit": true, "types": [] },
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
	for _, root := range []string{env.BaseRoot, env.HeadRoot} {
		tscRequireConfigQueries(t, log, root, tscCompiler(env), "packages/app/tsconfig.json", 1)
	}
	added := prepareJSNew(before.Findings, after.Findings)
	if len(added) != 1 || added[0].Rule != "TS2322" || added[0].Path != "packages/app/src/a.ts" || added[0].Line != 2 {
		t.Fatalf("new findings %#v, want exactly TS2322 at packages/app/src/a.ts:2", added)
	}
}

// tscCompositeProgram is a tsconfig of packages/app for a composite program over its directory
// dir: it writes declarations only, into .tsbuild/<name>, and references each config of
// references, a path from packages/app.
func tscCompositeProgram(name, dir string, references ...string) string {
	refs := make([]string, len(references))
	for i, r := range references {
		refs[i] = fmt.Sprintf(`{ "path": %q }`, r)
	}
	return fmt.Sprintf(`{
  "compilerOptions": {
    "target": "ES2022", "module": "ESNext", "moduleResolution": "bundler", "types": [],
    "composite": true, "emitDeclarationOnly": true, "rootDir": ".", "outDir": ".tsbuild/%s"
  },
  "include": [%q],
  "references": [%s]
}
`, name, dir, strings.Join(refs, ", "))
}

// tscAppValues is the app program's file, and tscTestValues the test program's, which imports it
// through the test program's reference to the app program.
const (
	tscAppValues  = "export function values(): number[] {\n  return [1, 2];\n}\n"
	tscTestValues = "import { values } from \"../src/values\";\n\nexport const count: number = values().length;\n"
)

func TestIntegrationTscCompositeProgramWithAReference(t *testing.T) {
	requireTools(t, "bun", "git")
	// The base checks the app and its test as one plain program.
	repo := prepareJSFixture(t, map[string]string{
		"packages/app/tsconfig.json": `{
  "compilerOptions": { "target": "ES2022", "module": "ESNext", "moduleResolution": "bundler", "noEmit": true, "types": [] },
  "include": ["src", "test"]
}
`,
		"packages/app/src/values.ts":       tscAppValues,
		"packages/app/test/values.test.ts": tscTestValues,
	})
	base := testgit.Git(t, repo, "rev-parse", "HEAD")
	// The head splits it into an app program and a test program that references it, with no
	// solution, and the test's file, at its import of the app's, now holds TS2322 under
	// --noUncheckedIndexedAccess.
	testgit.Commit(t, repo, map[string]string{
		"packages/app/tsconfig.app.json":   tscCompositeProgram("app", "src"),
		"packages/app/tsconfig.test.json":  tscCompositeProgram("test", "test", "./tsconfig.app.json"),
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
	// The head's check read the app program's declarations, which its build wrote; the clean
	// deleted them, and each program's .tsbuildinfo with them.
	tscRequireNoOutput(t, repo)
}

// tscRequireNoOutput fails t for each file under the outDir of either program of
// tscCompositeProgram's fixtures, .tsbuild/app and .tsbuild/test of packages/app in root.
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

// tsc orders a union's members by when it first made each of them. A check of the source of the
// app program's file below meets letter's "a" before pick's "z", and orders pick's inferred return
// type "a" | "z"; Run's `tsc -b --noCheck` build of the program reads no function body that no
// declaration needs, meets "z" first, and declares the type "z" | "a". The test program reads pick
// through those declarations, so the test's error prints the type in their order. The report keys
// a finding by its message, so a change after which the base reads the app program from source and
// the head reads it through the build, as a split of one plain program into composite ones is,
// shows that untouched error as one new and one fixed finding. This row bounds the effect to such
// a change: where both sides read the app program through the build's declarations, an untouched
// error is unchanged.
func TestIntegrationTscUntouchedErrorThroughNoCheckDeclarationsIsUnchanged(t *testing.T) {
	requireTools(t, "bun", "git")
	repo := prepareJSFixture(t, map[string]string{
		"packages/app/tsconfig.app.json":  tscCompositeProgram("app", "src"),
		"packages/app/tsconfig.test.json": tscCompositeProgram("test", "test", "./tsconfig.app.json"),
		"packages/app/src/pick.ts":        "export function letter(): string {\n  return \"a\";\n}\n\nexport function pick(first: boolean) {\n  return first ? \"z\" : \"a\";\n}\n",
		"packages/app/test/pick.test.ts":  "import { pick } from \"../src/pick\";\n\nexport const y: \"y\" = pick(true);\n",
	})
	base := testgit.Git(t, repo, "rev-parse", "HEAD")
	// The head adds a file to the app program, which selects it and the test program that
	// references it, and touches neither the error nor the union.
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
	// Each side prints the union in the build's order, so each read pick through the build's
	// declarations, and the row tests the effect it bounds.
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

// Where an error meets two types of one name, tsc tells them apart by naming the module of each by
// its absolute path, under the root of the side it checks, and without --noErrorTruncation it cuts
// a type it prints at 320 characters, which count that path. Each file below holds such an error,
// whose two types are named Values; long.ts's types print longer than that bound. prepareJSEnv
// puts the base's worktree a directory deeper than the head's repository, so the two roots differ
// in length. A plain program and a composite one both hold every file, so each side prints each
// error twice. The change moves the module of short.ts's first type from values.ts to third.ts, and
// leaves long.ts as it was.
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
  "compilerOptions": { "target": "ES2022", "module": "ESNext", "moduleResolution": "bundler", "noEmit": true, "types": [] },
  "include": ["src"]
}
`,
		"packages/app/tsconfig.app.json": tscCompositeProgram("app", "src"),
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

// TS2306 names a non-module file and TS7016 an untyped JavaScript module with single-quoted
// absolute paths. Identical sources checked under unequal roots must keep both errors unchanged.
func TestIntegrationTscSingleQuotedFileErrorsAreUnchangedUnderRootsOfUnequalLength(t *testing.T) {
	requireTools(t, "bun", "git")
	repo := prepareJSFixture(t, map[string]string{
		"tsconfig.json": `{"compilerOptions": {"strict": true, "noEmit": true, "module": "ESNext", "moduleResolution": "bundler", "types": []}, "files": ["use.ts", "local.ts"]}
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

// Run's build passes --noCheck, so it writes a referenced program's declarations and reports no
// type error in it. This row plants an error in the app program's file: the test program
// references the app program, so Run builds it with --noCheck, and the app program holds the
// changed file, so Run checks it too, and that check must find the error.
func TestIntegrationTscErrorInAProgramBuiltWithNoCheckIsFound(t *testing.T) {
	requireTools(t, "bun", "git")
	repo := prepareJSFixture(t, map[string]string{
		"packages/app/tsconfig.app.json":   tscCompositeProgram("app", "src"),
		"packages/app/tsconfig.test.json":  tscCompositeProgram("test", "test", "./tsconfig.app.json"),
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
	if after.Inputs != 2 || len(after.Findings) != 1 || after.Findings[0].Rule != "TS2322" || after.Findings[0].Path != "packages/app/src/values.ts" || after.Findings[0].Line != 4 {
		t.Fatalf("head inputs %d, findings %#v; want 2 programs and exactly TS2322 at packages/app/src/values.ts:4", after.Inputs, after.Findings)
	}
	if added := prepareJSNew(before.Findings, after.Findings); len(before.Findings) != 0 || !reflect.DeepEqual(added, after.Findings) {
		t.Fatalf("base findings %#v, new findings %#v; want none at the base and the head's TS2322 new", before.Findings, added)
	}
	tscRequireNoOutput(t, repo)
}

// A context that is already cancelled ends Run before it reads a configuration, so it reaches no
// build and no clean. This row cancels its context the moment Run's own build has written the app
// program's .tsbuildinfo, which the test program's check reads, so the cancel ends the build or a
// check, and the clean must still delete what the build wrote.
func TestIntegrationTscCleanRunsAfterTheContextEnds(t *testing.T) {
	requireTools(t, "bun", "git")
	repo := prepareJSFixture(t, map[string]string{
		"packages/app/tsconfig.app.json":   tscCompositeProgram("app", "src"),
		"packages/app/tsconfig.test.json":  tscCompositeProgram("test", "test", "./tsconfig.app.json"),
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
	// The side's deadline of the report bounds the row too: a build that never writes ends Run at
	// it, with an error that is no cancellation.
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
}

// `tsc -b` reads a program as up to date from its root files, its configuration and its
// references alone. This row builds the app and test programs in the head's root while the app
// program's file reads x, a number, from a linked workspace package, then changes x to a string:
// the app program's root files are unchanged, so Run's build reads it as up to date, and only the
// clean before that build keeps the test program's check from reading the stale declaration of y.
func TestIntegrationTscBuildReadsNoOutputAnEarlierRunLeft(t *testing.T) {
	requireTools(t, "bun", "git")
	// The linked package serves its .ts source, as @legion/contracts serves src/*.ts. The fixture
	// ignores .tsbuild/, as the repository ignores its programs' outputs, so the commit of the
	// change below takes none of the earlier build's.
	repo := prepareJSFixture(t, map[string]string{
		".gitignore":                      "node_modules/\n.tsbuild/\n",
		"packages/linked/package.json":    `{ "name": "@quality-fixture/linked", "private": true, "type": "module", "exports": { ".": { "types": "./src/x.ts", "bun": "./src/x.ts" } } }` + "\n",
		"packages/linked/src/x.ts":        "export const x: number = 1;\n",
		"packages/app/tsconfig.app.json":  tscCompositeProgram("app", "src"),
		"packages/app/tsconfig.test.json": tscCompositeProgram("test", "test", "./tsconfig.app.json"),
		"packages/app/src/y.ts":           "import { x } from \"@quality-fixture/linked\";\nexport const y = x;\n",
		"packages/app/test/y.test.ts":     "import { y } from \"../src/y\";\n\nexport const z: number = y;\n",
	})
	base := testgit.Git(t, repo, "rev-parse", "HEAD")
	// Bun links a workspace package into node_modules as a symlink to its directory. The fixture's
	// package.json declares no workspaces, and `bun install --frozen-lockfile` refuses a package.json
	// its bun.lock does not match, so the row makes the link itself, before PrepareJS: that install
	// keeps a link it did not make, and a build that could not resolve the package would exit 2.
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
	// A developer's own checked `tsc -b` of both programs, as packages/dispatch/package.json's
	// typecheck script runs it, declares y a number: unlike Run's build, it passes no --noCheck.
	compiler := tscCompiler(run.Env{HeadRoot: repo})
	out, err := command(ctx, repo, nil, "bun", compiler, "-b", "packages/app/tsconfig.test.json")
	if err != nil {
		t.Fatal(err)
	}
	declaration := filepath.Join(repo, "packages", "app", ".tsbuild", "app", "src", "y.d.ts")
	if out.Exit != 0 || !prepareJSFileExists(declaration) {
		t.Fatalf("the earlier build exited %d, and %s exists: %t; want exit 0 and the declaration\n%s%s", out.Exit, declaration, prepareJSFileExists(declaration), out.Stdout, out.Stderr)
	}
	testgit.Commit(t, repo, map[string]string{
		"packages/linked/src/x.ts": "export const x: string = \"1\";\n",
	}, nil, "x becomes a string")
	out, err = command(ctx, repo, nil, "bun", compiler, "-b", "--dry", "--verbose", "packages/app/tsconfig.app.json")
	if err != nil {
		t.Fatal(err)
	}
	if printed := string(out.Stdout) + string(out.Stderr); out.Exit != 0 || !strings.Contains(printed, "is up to date") {
		t.Fatalf("tsc -b --dry exited %d and reads the app program as out of date, so the row tests no stale output:\n%s", out.Exit, printed)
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
	if len(head.Findings) != 1 || head.Findings[0].Rule != "TS2322" || head.Findings[0].Path != "packages/app/test/y.test.ts" || head.Findings[0].Line != 3 {
		t.Fatalf("head findings %#v, want exactly TS2322 at packages/app/test/y.test.ts:3", head.Findings)
	}
	tscRequireNoOutput(t, repo)
}

func TestIntegrationTscBuildThatCannotStartIsUnreadable(t *testing.T) {
	requireTools(t, "bun", "git")
	repo := prepareJSFixture(t, map[string]string{
		"packages/app/tsconfig.app.json":   tscCompositeProgram("app", "src"),
		"packages/app/tsconfig.test.json":  tscCompositeProgram("test", "test", "./tsconfig.app.json"),
		"packages/app/src/values.ts":       tscAppValues,
		"packages/app/test/values.test.ts": tscTestValues,
	})
	base := testgit.Git(t, repo, "rev-parse", "HEAD")
	// The head's app program references the test program, which references it: a cycle, which
	// `tsc -b` refuses (TS6202, exit 4).
	testgit.Commit(t, repo, map[string]string{
		"packages/app/tsconfig.app.json": tscCompositeProgram("app", "src", "./tsconfig.test.json"),
	}, nil, "a reference cycle")
	env := prepareJSEnv(t, repo, base)
	tool := NewTsc()
	ctx := context.Background()
	// A change of tsconfig files alone is a whole plan, which lists no program.
	plan, err := tool.Plan(ctx, env, nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"packages/app/tsconfig.app.json", "packages/app/tsconfig.test.json"}; !reflect.DeepEqual(plan.Units, want) {
		t.Fatalf("plan units %v, want %v", plan.Units, want)
	}
	before, err := tool.Run(ctx, env, run.Side{Name: "base", Root: env.BaseRoot}, plan)
	if err != nil || before.Inputs != 2 {
		t.Fatalf("the base, with no cycle, read %d programs, err %v; want 2 and no error", before.Inputs, err)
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
		"packages/app/tsconfig.app.json":   tscCompositeProgram("app", "src"),
		"packages/app/tsconfig.test.json":  tscCompositeProgram("test", "test", "./tsconfig.app.json"),
		"packages/app/src/values.ts":       tscAppValues,
		"packages/app/test/values.test.ts": tscTestValues,
	})
	base := testgit.Git(t, repo, "rev-parse", "HEAD")
	// The head changes the app's file alone, and so breaks the test's file, which reads it through
	// the test program's reference: TS2532.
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
	if before.Inputs != 2 || after.Inputs != 2 {
		t.Fatalf("inputs %d and %d, want 2 programs on each side", before.Inputs, after.Inputs)
	}
	added := prepareJSNew(before.Findings, after.Findings)
	if len(added) != 1 || added[0].Rule != "TS2532" || added[0].Path != "packages/app/test/values.test.ts" || added[0].Line != 3 {
		t.Fatalf("new findings %#v, want exactly TS2532 at packages/app/test/values.test.ts:3", added)
	}
}
