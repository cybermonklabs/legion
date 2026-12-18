package tools

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/quality/internal/census"
	"github.com/sjawhar/legion/tools/quality/internal/diag"
	"github.com/sjawhar/legion/tools/quality/internal/gitx"
	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

// The captures of testdata/biome are what Biome 2.5.15, the root bun.lock's, printed for
//
//	bun node_modules/@biomejs/biome/bin/biome lint --config-path=.biome-quality.json \
//	  --reporter=json --max-diagnostics=none --colors=off -- <files>
//
// run in a directory holding the repository's .biome-quality.json and the files of biomeFixture.
// Each .stdout file is its standard output: findings.stdout over every file of biomeFixture (exit
// 1); suppressed.stdout over src/suppressed.ts alone (exit 0); parse.stdout over src/broken.ts,
// which holds "export const = ;" (exit 1); too-big.stdout over src/huge.ts, a comment of 2.2 MB,
// past the policy's files.maxSize (exit 1); and missing.stdout over src/missing.ts, which does not
// exist (exit 1). config-error.stderr is the standard error of the same command with a
// configuration that names the unknown rule complexity/noSuchRule, which printed nothing on
// standard output (exit 1). No name ends in .json, so the Biome tree check, which formats each
// JSON file, keeps what Biome printed.

// biomeCapture is the output of the capture name with the exit status it had.
func biomeCapture(t *testing.T, name string, exit int) output {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "biome", name))
	if err != nil {
		t.Fatal(err)
	}
	if strings.HasSuffix(name, ".stderr") {
		return output{Stderr: data, Exit: exit}
	}
	return output{Stdout: data, Exit: exit}
}

// biomeBody is a function body that Biome 2.5.15 scores at a cognitive complexity of 21, past the
// policy's 15: loops and conditions nested four deep, then an else-if chain at the deepest level.
const biomeBody = `  let total = 0;
  for (const item of items) {
    if (item > 0) {
      if (flag) {
        for (let i = 0; i < item; i++) {
          if (i % 2 === 0) {
            total += i;
          } else if (i % 3 === 0) {
            total -= i;
          } else {
            total += 1;
          }
        }
      }
    }
  }
  return total;
`

// biomeComplex is a function too complex for the policy: opener, which declares it with the
// parameters items and flag, then biomeBody and the closing brace with closer after it, each line
// after indent. It is 19 lines long.
func biomeComplex(indent, opener, closer string) string {
	var b strings.Builder
	b.WriteString(indent + opener + " {\n")
	for _, line := range strings.Split(strings.TrimSuffix(biomeBody, "\n"), "\n") {
		b.WriteString(indent + line + "\n")
	}
	b.WriteString(indent + "}" + closer + "\n")
	return b.String()
}

// biomeLong is a function too long for the policy: opener, which declares it, then 62 lines
// between its braces, past the policy's 60.
func biomeLong(opener string) string {
	var b strings.Builder
	b.WriteString(opener + " {\n  let x = 0;\n")
	for i := 1; i <= 60; i++ {
		fmt.Fprintf(&b, "  x += %d;\n", i)
	}
	b.WriteString("  return x;\n}\n")
	return b.String()
}

// biomeFixture is the tree of findings.stdout and of the tests that run the real Biome: a function
// too complex for each kind of span Biome gives it (a declaration's name, an arrow's `=>`, a
// #private method and a computed key), a function too long, a file too long, test suites nested
// too deep, a suppression of a rule the policy does not enable, and a test file whose complex and
// long functions the policy allows.
func biomeFixture() map[string]string {
	var big strings.Builder
	for i := 1; i <= 1001; i++ {
		fmt.Fprintf(&big, "export const v%d = %d;\n", i, i)
	}
	return map[string]string{
		"src/tangled.ts": biomeComplex("", "export function tangled(items: number[], flag: boolean): number", "") +
			biomeComplex("", "export const arrow = (items: number[], flag: boolean): number =>", ";") +
			"export class Walker {\n" +
			biomeComplex("  ", "#walk(items: number[], flag: boolean): number", "") +
			biomeComplex("  ", "[Symbol.iterator](items: number[], flag: boolean): number", "") +
			"}\n",
		"src/long.ts": biomeLong("export function long(): number"),
		"src/big.ts":  big.String(),
		"src/suites.test.ts": `describe("a", () => {
  describe("b", () => {
    describe("c", () => {
      describe("d", () => {
        describe("e", () => {
          describe("f", () => {
            it("g", () => {});
          });
        });
      });
    });
  });
});
`,
		"src/suppressed.ts":   "// biome-ignore lint/style/useConst: a rule the policy does not enable\nexport let counter = 0;\n",
		"src/tangled.test.ts": biomeComplex("", "export function tangledTest(items: number[], flag: boolean): number", "") + biomeLong("export function longTest(): number"),
	}
}

// biomeComplexity is the message of each complexity finding of biomeFixture.
const biomeComplexity = "Excessive complexity of 21 detected (max: 15)."

// biomeFindings are the findings of biomeFixture under the policy, in the order findings.stdout
// holds them, as biomeParse reads them: the function rules' anchors are biomeIdentities' to set.
// The suppression and the test file have none.
var biomeFindings = []diag.Finding{
	{Tool: census.Biome, Rule: "style/noExcessiveLinesPerFile", Path: "src/big.ts", Message: "This file has too many lines (1001). Maximum allowed is 1000.", Measured: true},
	{Tool: census.Biome, Rule: "complexity/noExcessiveLinesPerFunction", Path: "src/long.ts", Line: 1, Message: "This function has too many lines (62). Maximum allowed is 60.", Measured: true},
	{Tool: census.Biome, Rule: "complexity/noExcessiveNestedTestSuites", Path: "src/suites.test.ts", Line: 6, Message: "Excessive `describe()` nesting detected."},
	{Tool: census.Biome, Rule: "complexity/noExcessiveCognitiveComplexity", Path: "src/tangled.ts", Line: 1, Message: biomeComplexity, Measured: true},
	{Tool: census.Biome, Rule: "complexity/noExcessiveCognitiveComplexity", Path: "src/tangled.ts", Line: 20, Message: biomeComplexity, Measured: true},
	{Tool: census.Biome, Rule: "complexity/noExcessiveCognitiveComplexity", Path: "src/tangled.ts", Line: 40, Message: biomeComplexity, Measured: true},
	{Tool: census.Biome, Rule: "complexity/noExcessiveCognitiveComplexity", Path: "src/tangled.ts", Line: 59, Message: biomeComplexity, Measured: true},
}

// biomeSpots are where findings.stdout places each function rule's finding of biomeFindings: the
// `function` keyword of long's declaration, tangled's name, the arrow's `=>`, and the names of the
// two methods.
var biomeSpots = []biomeSpot{{Index: 1, Column: 8}, {Index: 3, Column: 17}, {Index: 4, Column: 63}, {Index: 5, Column: 3}, {Index: 6, Column: 3}}

// biomeAnchored are biomeFindings with each function rule's finding anchored by the qualified
// identity of its function, and given the function's last line, as biomeLint returns them. No
// identity is shared, so none is Shared and none has a detail.
var biomeAnchored = func() []diag.Finding {
	out := slices.Clone(biomeFindings)
	for i, fn := range map[int]struct {
		anchor string
		end    int
	}{1: {"long", 64}, 3: {"tangled", 19}, 4: {"arrow", 38}, 5: {"Walker.#walk", 58}, 6: {"Walker.[Symbol.iterator]", 77}} {
		out[i].Anchor, out[i].End = fn.anchor, fn.end
	}
	return out
}()

// biomeWrite writes files into a new directory and returns it.
func biomeWrite(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	testgit.Write(t, root, files)
	return root
}

// biomeSorted is findings ordered by path, line and rule: Biome reads files in parallel, so the
// order of a live run's diagnostics is not fixed.
func biomeSorted(findings []diag.Finding) []diag.Finding {
	out := slices.Clone(findings)
	slices.SortFunc(out, func(a, b diag.Finding) int {
		if c := strings.Compare(a.Path, b.Path); c != 0 {
			return c
		}
		if a.Line != b.Line {
			return a.Line - b.Line
		}
		return strings.Compare(a.Rule, b.Rule)
	})
	return out
}

// biomeAt is the finding of rule at path:line among findings.
func biomeAt(t *testing.T, findings []diag.Finding, rule, path string, line int) diag.Finding {
	t.Helper()
	for _, f := range findings {
		if f.Rule == rule && f.Path == path && f.Line == line {
			return f
		}
	}
	t.Fatalf("no %s finding at %s:%d in %+v", rule, path, line, findings)
	return diag.Finding{}
}

// requireUnreadable fails the test unless err is *run.Unreadable whose reason holds each of want.
func requireUnreadable(t *testing.T, err error, want ...string) {
	t.Helper()
	var unreadable *run.Unreadable
	if !errors.As(err, &unreadable) {
		t.Fatalf("err = %v, want *run.Unreadable", err)
	}
	for _, w := range want {
		if !strings.Contains(unreadable.Reason, w) {
			t.Errorf("reason %q does not name %q", unreadable.Reason, w)
		}
	}
}

func TestBiomeParsesFindings(t *testing.T) {
	got, spots, err := biomeParse(biomeCapture(t, "findings.stdout", 1), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, biomeFindings) {
		t.Fatalf("findings =\n%#v\nwant\n%#v", got, biomeFindings)
	}
	if !reflect.DeepEqual(spots, biomeSpots) {
		t.Fatalf("spots = %+v, want %+v", spots, biomeSpots)
	}
}

// TestBiomeLinesPerFileFindingHasNoLine: Biome places noExcessiveLinesPerFile on line 1, but the
// finding is about the whole file, so its identity must not hold that line's text.
func TestBiomeLinesPerFileFindingHasNoLine(t *testing.T) {
	findings, _, err := biomeParse(biomeCapture(t, "findings.stdout", 1), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := biomeAt(t, findings, "style/noExcessiveLinesPerFile", "src/big.ts", 0)
	if f.Anchor != "" || !f.Measured {
		t.Fatalf("finding %+v, want no anchor, as the report anchors no finding of line 0, and Measured", f)
	}
}

// TestBiomeDropsSuppressions: a biome-ignore comment for a rule the policy does not enable makes
// Biome say the comment has no effect, which is no finding of the policy.
func TestBiomeDropsSuppressions(t *testing.T) {
	got, spots, err := biomeParse(biomeCapture(t, "suppressed.stdout", 0), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 || len(spots) != 0 {
		t.Fatalf("findings = %+v, spots %+v; want none", got, spots)
	}
}

// biomeDiagnostics is the reporter's JSON for one diagnostic, given as JSON.
func biomeDiagnostics(diagnostic string) []byte {
	return []byte(`{"summary":{"errors":1},"diagnostics":[` + diagnostic + `],"command":"lint"}`)
}

func TestBiomeExitOtherThan0Or1IsUnreadable(t *testing.T) {
	for _, exit := range []int{2, 134} {
		out := biomeCapture(t, "findings.stdout", exit)
		out.Stderr = []byte("first\nthe last line\n")
		_, _, err := biomeParse(out, t.TempDir())
		requireUnreadable(t, err, fmt.Sprintf("exited %d", exit), "the last line")
	}
}

// TestBiomeConfigurationErrorIsUnreadable: Biome refuses a configuration it cannot read with exit
// 1 and nothing on standard output; the reason names what it said on standard error.
func TestBiomeConfigurationErrorIsUnreadable(t *testing.T) {
	_, _, err := biomeParse(biomeCapture(t, "config-error.stderr", 1), t.TempDir())
	requireUnreadable(t, err, "configuration resulted in errors")
}

// TestBiomeOtherCategoryIsUnreadable: a diagnostic that is no lint rule's finding says Biome did
// not read a file as the policy asks: a syntax error, a file past its size limit, which it reads
// nothing of, or a file it could not open.
func TestBiomeOtherCategoryIsUnreadable(t *testing.T) {
	for _, c := range []struct{ capture, category, path string }{
		{"parse.stdout", `"parse"`, "src/broken.ts"},
		{"too-big.stdout", `"lint"`, "src/huge.ts"},
		{"missing.stdout", `"internalError/io"`, "src/missing.ts"},
	} {
		t.Run(c.capture, func(t *testing.T) {
			_, _, err := biomeParse(biomeCapture(t, c.capture, 1), t.TempDir())
			requireUnreadable(t, err, c.category, c.path)
		})
	}
}

func TestBiomeIncompleteDiagnosticIsUnreadable(t *testing.T) {
	root := t.TempDir()
	diagnostic := func(category, path, message, location string) string {
		return fmt.Sprintf(`{"severity":"error","message":%q,"category":%q,"location":{"path":%q%s},"advices":[]}`, message, category, path, location)
	}
	const rule = "lint/complexity/noExcessiveLinesPerFunction"
	const span = `,"start":{"line":1,"column":8},"end":{"line":1,"column":22}`
	for name, d := range map[string]string{
		"no path":             diagnostic(rule, "", "m", span),
		"path outside":        diagnostic(rule, "../a.ts", "m", span),
		"absolute outside":    diagnostic(rule, "/elsewhere/a.ts", "m", span),
		"no start":            diagnostic(rule, "a.ts", "m", ""),
		"line 0":              diagnostic(rule, "a.ts", "m", `,"start":{"line":0,"column":0},"end":{"line":0,"column":0}`),
		"no column":           diagnostic(rule, "a.ts", "m", `,"start":{"line":1,"column":0},"end":{"line":1,"column":0}`),
		"no message":          diagnostic(rule, "a.ts", "", span),
		"no location":         `{"severity":"error","message":"m","category":"` + rule + `"}`,
		"rule with no name":   diagnostic("lint/complexity/", "a.ts", "m", span),
		"rule with no group":  diagnostic("lint//noExcessiveLinesPerFunction", "a.ts", "m", span),
		"rule nested too far": diagnostic("lint/complexity/a/b", "a.ts", "m", span),
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := biomeParse(output{Stdout: biomeDiagnostics(d), Exit: 1}, root)
			requireUnreadable(t, err)
		})
	}
}

func TestBiomeMalformedOutputIsUnreadable(t *testing.T) {
	for _, stdout := range []string{"", "broken", "null", "[]", "{}", `{"summary":{}}`, `{"diagnostics":[]}`, `{"summary":{},"diagnostics":null}`} {
		t.Run(stdout, func(t *testing.T) {
			_, _, err := biomeParse(output{Stdout: []byte(stdout)}, t.TempDir())
			requireUnreadable(t, err)
		})
	}
}

// TestBiomeExit1WithNoFindingIsUnreadable: every rule of the policy is an error, so Biome exits 1
// only with a finding or when it read nothing, as when it was given no file it would process.
func TestBiomeExit1WithNoFindingIsUnreadable(t *testing.T) {
	for name, stdout := range map[string][]byte{
		"no diagnostic":     []byte(`{"summary":{},"diagnostics":[],"command":"lint"}`),
		"only suppressions": biomeCapture(t, "suppressed.stdout", 0).Stdout,
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := biomeParse(output{Stdout: stdout, Stderr: []byte("No files were processed in the specified paths.\n"), Exit: 1}, t.TempDir())
			requireUnreadable(t, err, "No files were processed")
		})
	}
}

func TestBiomeVersionMustBeThePin(t *testing.T) {
	if got, err := biomeVersion("Version: 2.5.15", "2.5.15"); err != nil || got != "2.5.15" {
		t.Fatalf("biomeVersion of the pin = %q, %v; want 2.5.15", got, err)
	}
	for _, printed := range []string{"Version: 2.5.14", "2.5.15", "", "Version: 2.5.15 extra"} {
		_, err := biomeVersion(printed, "2.5.15")
		requireUnreadable(t, err, "2.5.15")
	}
}

// biomeLockWith is a root bun.lock in the form bun 1.4 writes, whose top-level @biomejs/biome
// entry resolves version and which also holds a nested copy of another version.
func biomeLockWith(version string) string {
	return `{
  "lockfileVersion": 2,
  "configVersion": 1,
  "workspaces": {
    "": {
      "name": "legion",
      "devDependencies": {
        "@biomejs/biome": "` + version + `",
      },
    },
  },
  "packages": {
    "old-tool/@biomejs/biome": ["@biomejs/biome@1.9.4", "", { "bin": { "biome": "bin/biome" } }, "sha512-old"],

    "@biomejs/biome": ["@biomejs/biome@` + version + `", "", { "bin": { "biome": "bin/biome" } }, "sha512-new"],
  }
}
`
}

func TestBiomePinIsTheHeadsRootLockfile(t *testing.T) {
	repo := testgit.Init(t, map[string]string{"bun.lock": biomeLockWith("2.5.15")})
	plan, err := NewBiome().Plan(context.Background(), run.Env{Repo: repo, HeadRoot: repo}, []string{"a.ts"}, []string{"a.ts"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := (run.Plan{Pin: "2.5.15"}); !reflect.DeepEqual(plan, want) {
		t.Fatalf("Plan = %#v, want %#v: the pin is the root bun.lock's top-level @biomejs/biome", plan, want)
	}
}

func TestBiomePlanWithNoBiomeInTheLockfileIsUnreadable(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"no entry":    {"bun.lock": tscLockWith("5.9.3")},
		"no lockfile": {"package.json": "{}\n"},
	} {
		t.Run(name, func(t *testing.T) {
			repo := testgit.Init(t, files)
			_, err := NewBiome().Plan(context.Background(), run.Env{Repo: repo, HeadRoot: repo}, nil, []string{"a.ts"}, false)
			requireUnreadable(t, err, "bun.lock")
		})
	}
}

// TestBiomeTreeHoldsOnlyTheSelectedFiles: Biome reads a biome.json it finds beside its inputs, so
// the tree it runs in holds the selected files and the base's policy, and nothing of an earlier run.
func TestBiomeTreeHoldsOnlyTheSelectedFiles(t *testing.T) {
	root := testgit.Init(t, map[string]string{
		"src/a.ts":            "export const a = 1;\n",
		"src/biome.json":      `{"linter":{"enabled":false}}`,
		"biome.json":          `{"linter":{"enabled":false}}`,
		".biome-quality.json": `{"head":"policy"}`,
		"unrelated.ts":        "export const b = 2;\n",
	})
	config := filepath.Join(t.TempDir(), "base.json")
	if err := os.WriteFile(config, []byte(`{"base":"policy"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	env := run.Env{Temp: t.TempDir(), ConfigSource: configAt(config)}
	testgit.Write(t, filepath.Join(env.Temp, "biome-tree-head"), map[string]string{"stale.ts": "export const stale = 0;\n"})
	dir, configCopy, err := biomeTree(env, run.Side{Name: "head", Root: root, Files: []string{"src/a.ts"}})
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
	if want := []string{".biome-quality.json", "src/a.ts"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("tree files = %q, want %q", got, want)
	}
	if configCopy != filepath.Join(dir, ".biome-quality.json") {
		t.Fatalf("configuration %s, want the copy in the tree %s", configCopy, dir)
	}
	if data, err := os.ReadFile(configCopy); err != nil || string(data) != `{"base":"policy"}` {
		t.Fatalf("configuration copy = %q, %v; want the base's policy", data, err)
	}
}

// biomeReal is the real Biome and TypeScript of the repository's node_modules, and the Biome
// version the root bun.lock pins.
type biomeReal struct{ script, typescript, pin string }

// biomeRealPrefix begins the name of every test of the real Biome and TypeScript, which Bazel's
// tools_biome_test runs and tools_test skips (tools/quality/internal/tools/BUILD.bazel).
const biomeRealPrefix = "TestBiomeReal"

// biomeInstalled is biomeReal, read from the node_modules and bun.lock of LEGION_TEST_CHECKOUT,
// the tree into which tools_biome_test's bun_checkout publishes the workspace's install, else of
// the repository this package is in. Only a test named biomeRealPrefix... may call it, so no test
// of the real tools falls outside that target. Where bun, Biome or TypeScript is missing, the test
// fails under QUALITY_REQUIRE_TOOLS=1, which tools_biome_test sets, and skips elsewhere.
func biomeInstalled(t *testing.T) biomeReal {
	t.Helper()
	if !strings.HasPrefix(t.Name(), biomeRealPrefix) {
		t.Fatalf("%s runs the real Biome and TypeScript: name it %s..., which tools_biome_test runs", t.Name(), biomeRealPrefix)
	}
	missing := func(what string) {
		t.Helper()
		if os.Getenv("QUALITY_REQUIRE_TOOLS") == "1" {
			t.Fatalf("QUALITY_REQUIRE_TOOLS=1 and %s", what)
		}
		t.Skipf("%s: `bun install` at the repository's root installs Biome and TypeScript", what)
	}
	root := os.Getenv("LEGION_TEST_CHECKOUT")
	if root == "" {
		root = filepath.Join("..", "..", "..", "..")
	}
	root, err := filepath.Abs(root)
	if err != nil {
		t.Fatal(err)
	}
	if !onPath("bun") {
		missing("bun is not on PATH")
	}
	modules := filepath.Join(root, "node_modules")
	r := biomeReal{script: filepath.Join(modules, "@biomejs", "biome", "bin", "biome"), typescript: filepath.Join(modules, "typescript")}
	for _, p := range []string{r.script, filepath.Join(r.typescript, "package.json")} {
		if _, err := os.Stat(p); errors.Is(err, fs.ErrNotExist) {
			missing("node_modules holds no " + p)
		} else if err != nil {
			t.Fatal(err)
		}
	}
	lock, err := os.ReadFile(filepath.Join(root, "bun.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if r.pin, err = biomeLockVersion(lock); err != nil {
		t.Fatal(err)
	}
	return r
}

// biomePolicy is an Env.ConfigSource that gives the repository's own .biome-quality.json.
func biomePolicy(t *testing.T) func(string) (string, bool, error) {
	t.Helper()
	config, err := filepath.Abs(filepath.Join("..", "..", "..", "..", biomeConfig))
	if err != nil {
		t.Fatal(err)
	}
	return configAt(config)
}

// biomeRun runs the real tools with the repository's policy over files, as the side named side.
func biomeRun(t *testing.T, r biomeReal, side string, files map[string]string) run.Result {
	t.Helper()
	env := run.Env{Temp: t.TempDir(), ConfigSource: biomePolicy(t)}
	res, err := biomeLint(context.Background(), env, run.Side{Name: side, Root: biomeWrite(t, files), Files: slices.Sorted(maps.Keys(files))}, r.pin, r.script, r.typescript)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// biomeCompare runs the real tools over base and head, and compares their findings as the report
// does: through the change's diff, the hunks git reads from a repository of a base commit and a
// head commit of the files.
func biomeCompare(t *testing.T, r biomeReal, base, head map[string]string) (delta diag.Delta, before, after []diag.Finding) {
	t.Helper()
	before, after = biomeRun(t, r, "base", base).Findings, biomeRun(t, r, "head", head).Findings
	return diag.CompareLines(before, after, nil, biomeLineMap(t, base, head)), before, after
}

// biomeLineMap is the line map of the change from base to head, as the report reads it
// (gitx.Hunks, gitx.MapLine).
func biomeLineMap(t *testing.T, base, head map[string]string) diag.LineMap {
	t.Helper()
	repo := testgit.Init(t, base)
	baseRev := testgit.Git(t, repo, "rev-parse", "HEAD")
	var gone []string
	paths := maps.Clone(head)
	for p := range base {
		if _, ok := head[p]; !ok {
			gone = append(gone, p)
		}
		paths[p] = ""
	}
	headRev := testgit.Commit(t, repo, head, gone, "head")
	hunks, err := gitx.Hunks(context.Background(), repo, baseRev, headRev, slices.Sorted(maps.Keys(paths)))
	if err != nil {
		t.Fatal(err)
	}
	return func(path string, line int) (int, bool) { return gitx.MapLine(hunks[path], line) }
}

// biomeRekeyed is findings with each anchor changed by anchor, for a control that keys them as a
// weaker identity would.
func biomeRekeyed(findings []diag.Finding, anchor func(f diag.Finding) string) []diag.Finding {
	out := slices.Clone(findings)
	for i := range out {
		out[i].Anchor = anchor(out[i])
	}
	return out
}

// biomeCounts is how many findings delta holds new, fixed and unchanged.
func biomeCounts(delta diag.Delta) [3]int {
	return [3]int{len(delta.New), len(delta.Fixed), len(delta.Unchanged)}
}

// biomeAnchors is the anchors of findings of the two function rules, sorted.
func biomeAnchors(findings []diag.Finding) []string {
	var anchors []string
	for _, f := range findings {
		if f.Rule == biomeCognitiveComplexity || f.Rule == biomeLinesPerFunction {
			anchors = append(anchors, f.Anchor)
		}
	}
	slices.Sort(anchors)
	return anchors
}

// biomeHeavy is a function too complex and too long for the policy: opener, then biomeBody with 60
// more lines (Biome 2.5.15 counts 70 of its 77 lines between the braces), and the closing brace
// with closer after it, each line after indent. A grown one adds a condition and ten lines, which
// changes both measures.
func biomeHeavy(indent, opener, closer string, grown bool) string {
	var body strings.Builder
	body.WriteString(strings.TrimSuffix(biomeBody, "  return total;\n"))
	filler := 60
	if grown {
		body.WriteString("  if (flag) {\n    total += 2;\n  }\n")
		filler += 10
	}
	for i := 1; i <= filler; i++ {
		fmt.Fprintf(&body, "  total += %d;\n", i)
	}
	body.WriteString("  return total;\n")
	var b strings.Builder
	b.WriteString(indent + opener + " {\n")
	for _, line := range strings.Split(strings.TrimSuffix(body.String(), "\n"), "\n") {
		b.WriteString(indent + line + "\n")
	}
	b.WriteString(indent + "}" + closer + "\n")
	return b.String()
}

// biomeShapes is a file of five heavy functions, each taking parameters: a declaration, an arrow
// bound to a const, a method, an object's property and a call's callback.
func biomeShapes(parameters string, grown bool) map[string]string {
	return map[string]string{"src/a.ts": biomeHeavy("", "export function declared"+parameters+": number", "", grown) +
		biomeHeavy("", "export const arrow = "+parameters+": number =>", ";", grown) +
		"export class Walker {\n" + biomeHeavy("  ", "run"+parameters+": number", "", grown) + "}\n" +
		"export const routes = {\n" + biomeHeavy("  ", "handle: "+parameters+": number =>", ",", grown) + "};\n" +
		biomeHeavy("", `register("/a", `+parameters+": number =>", ");", grown)}
}

// biomeShapeAnchors are the anchors of biomeShapes' findings: each function's, for both rules.
var biomeShapeAnchors = []string{"Walker.run", "Walker.run", "arrow", "arrow", "declared", "declared", `register("/a")`, `register("/a")`, "routes.handle", "routes.handle"}

// biomeParameters are biomeShapes' parameters, and the same with one more.
const (
	biomeParameters      = "(items: number[], flag: boolean)"
	biomeParametersAdded = "(items: number[], flag: boolean, unused = false)"
)

// TestBiomeRealRepositoryPolicyFindsEachRule runs the real tools with the repository's policy over
// biomeFixture: each rule fires where findings.stdout says, each function's finding is anchored by
// its qualified identity, and the test files' functions are allowed, so the override's globs match
// them.
func TestBiomeRealRepositoryPolicyFindsEachRule(t *testing.T) {
	r := biomeInstalled(t)
	files := biomeFixture()
	res := biomeRun(t, r, "head", files)
	if res.Version != r.pin || res.Inputs != len(files) {
		t.Fatalf("version %q, inputs %d; want the pin %q and %d inputs", res.Version, res.Inputs, r.pin, len(files))
	}
	if got, want := biomeSorted(res.Findings), biomeSorted(biomeAnchored); !reflect.DeepEqual(got, want) {
		t.Fatalf("findings =\n%#v\nwant\n%#v", got, want)
	}
}

// TestBiomeRealTestFileOverrideCoversEveryExtension runs the real tools with the repository's policy
// over a too-complex, too-long function in a file of each TypeScript and JavaScript extension of
// the census, as a test file named .test.<ext>, .spec.<ext> and .e2e.<ext>, as a file under a
// test/, tests/, __tests__/ or e2e/ directory, and as a file that is neither: each test file has no
// finding of the two rules, and each other file has both, the control that shows the source draws
// them. A directory whose name only holds "test" (src/contest) is no test directory.
func TestBiomeRealTestFileOverrideCoversEveryExtension(t *testing.T) {
	r := biomeInstalled(t)
	// Plain JavaScript with no export statement, which every extension parses: CommonJS reads no
	// export, and JavaScript no type annotation.
	source := biomeComplex("", "function tangled(items, flag)", "") + biomeLong("function long()")
	files := map[string]bool{} // each file, and whether it is a test file
	for _, ext := range []string{"ts", "tsx", "mts", "cts", "js", "jsx", "mjs", "cjs"} {
		files["src/a."+ext] = false
		files["src/contest/a."+ext] = false
		for _, name := range []string{"src/a.test.", "src/a.spec.", "src/a.e2e.", "test/a.", "pkg/tests/a.", "src/__tests__/a.", "pkg/e2e/a."} {
			files[name+ext] = true
		}
	}
	sources := map[string]string{}
	for name := range files {
		sources[name] = source
	}
	got := map[string][]string{}
	for _, f := range biomeRun(t, r, "head", sources).Findings {
		got[f.Path] = append(got[f.Path], f.Rule)
	}
	for name, test := range files {
		rules := slices.Sorted(slices.Values(got[name]))
		if want := []string{"complexity/noExcessiveCognitiveComplexity", "complexity/noExcessiveLinesPerFunction"}; !test && !reflect.DeepEqual(rules, want) {
			t.Errorf("%s: rules %v, want %v", name, rules, want)
		}
		if test && len(rules) != 0 {
			t.Errorf("%s: rules %v, want none in a test file", name, rules)
		}
	}
}

// TestBiomeRealFunctionKeepsItsIdentityAcrossASignatureChange: adding a parameter to each of five kinds
// of function, all too complex and too long, keeps each finding of both rules. The control keys
// the same findings by each function's first line, as the report keys a finding with no anchor:
// every one of them is then new and fixed.
func TestBiomeRealFunctionKeepsItsIdentityAcrossASignatureChange(t *testing.T) {
	r := biomeInstalled(t)
	base, head := biomeShapes(biomeParameters, false), biomeShapes(biomeParametersAdded, false)
	delta, before, after := biomeCompare(t, r, base, head)
	if got := biomeAnchors(after); !reflect.DeepEqual(got, biomeShapeAnchors) {
		t.Fatalf("anchors %q, want %q", got, biomeShapeAnchors)
	}
	if got := biomeCounts(delta); got != [3]int{0, 0, 10} {
		t.Fatalf("new, fixed, unchanged = %v, want [0 0 10]: %+v", got, delta)
	}
	byLine := func(content string) func(diag.Finding) string {
		return func(f diag.Finding) string { return diag.AnchorIn([]byte(content), f.Line) }
	}
	control := diag.Compare(biomeRekeyed(before, byLine(base["src/a.ts"])), biomeRekeyed(after, byLine(head["src/a.ts"])), nil)
	if got := biomeCounts(control); got != [3]int{10, 10, 0} {
		t.Fatalf("control: keyed by first lines, new, fixed, unchanged = %v, want [10 10 0]", got)
	}
}

// TestBiomeRealGrowingFunctionKeepsItsIdentity: a function that grows longer and more complex keeps its
// findings, whose messages state the measures. The control is the same findings not Measured, whose
// changed numbers make each new and fixed.
func TestBiomeRealGrowingFunctionKeepsItsIdentity(t *testing.T) {
	r := biomeInstalled(t)
	delta, before, after := biomeCompare(t, r, biomeShapes(biomeParameters, false), biomeShapes(biomeParameters, true))
	if got := biomeCounts(delta); got != [3]int{0, 0, 10} {
		t.Fatalf("new, fixed, unchanged = %v, want [0 0 10]: %+v", got, delta)
	}
	unmeasured := func(findings []diag.Finding) []diag.Finding {
		out := slices.Clone(findings)
		for i := range out {
			out[i].Measured = false
		}
		return out
	}
	if got := biomeCounts(diag.Compare(unmeasured(before), unmeasured(after), nil)); got != [3]int{10, 10, 0} {
		t.Fatalf("control: not Measured, new, fixed, unchanged = %v, want [10 10 0]", got)
	}
}

// TestBiomeRealMethodsOfOneNameInTwoClassesDoNotMerge: fixing A.run while B.run grows too complex and
// too long is one new and one fixed finding of each rule. The control keys them by the method's
// name alone, under which the change hides.
func TestBiomeRealMethodsOfOneNameInTwoClassesDoNotMerge(t *testing.T) {
	r := biomeInstalled(t)
	classes := func(aHeavy bool) map[string]string {
		method := func(heavy bool) string {
			if heavy {
				return biomeHeavy("  ", "run"+biomeParameters+": number", "", false)
			}
			return "  run" + biomeParameters + ": number {\n    return items.length;\n  }\n"
		}
		return map[string]string{"src/a.ts": "export class A {\n" + method(aHeavy) + "}\nexport class B {\n" + method(!aHeavy) + "}\n"}
	}
	delta, before, after := biomeCompare(t, r, classes(true), classes(false))
	if got := biomeCounts(delta); got != [3]int{2, 2, 0} || biomeAnchors(delta.New)[0] != "B.run" || biomeAnchors(delta.Fixed)[0] != "A.run" {
		t.Fatalf("delta %+v, want B.run's two findings new and A.run's two fixed", delta)
	}
	name := func(f diag.Finding) string { return f.Anchor[strings.LastIndex(f.Anchor, ".")+1:] }
	if got := biomeCounts(diag.Compare(biomeRekeyed(before, name), biomeRekeyed(after, name), nil)); got != [3]int{0, 0, 2} {
		t.Fatalf("control: keyed by the name alone, new, fixed, unchanged = %v, want [0 0 2]", got)
	}
}

// TestBiomeRealFunctionsWhoseNamesDifferInADigitDoNotMerge: fixing serve1 while serve2 grows too
// complex and too long is one new and one fixed finding of each rule, though the digits of their
// messages do not count. The control reads the anchors' digits as the messages' are read, which
// hides the change.
func TestBiomeRealFunctionsWhoseNamesDifferInADigitDoNotMerge(t *testing.T) {
	r := biomeInstalled(t)
	serves := func(firstHeavy bool) map[string]string {
		serve := func(name string, heavy bool) string {
			if heavy {
				return biomeHeavy("", "export function "+name+biomeParameters+": number", "", false)
			}
			return "export function " + name + biomeParameters + ": number {\n  return items.length;\n}\n"
		}
		return map[string]string{"src/a.ts": serve("serve1", firstHeavy) + serve("serve2", !firstHeavy)}
	}
	delta, before, after := biomeCompare(t, r, serves(true), serves(false))
	if got := biomeCounts(delta); got != [3]int{2, 2, 0} || biomeAnchors(delta.New)[0] != "serve2" || biomeAnchors(delta.Fixed)[0] != "serve1" {
		t.Fatalf("delta %+v, want serve2's two findings new and serve1's two fixed", delta)
	}
	digitless := func(f diag.Finding) string { return regexp.MustCompile(`[0-9]+`).ReplaceAllString(f.Anchor, "#") }
	if got := biomeCounts(diag.Compare(biomeRekeyed(before, digitless), biomeRekeyed(after, digitless), nil)); got != [3]int{0, 0, 2} {
		t.Fatalf("control: anchors' digits not counted, new, fixed, unchanged = %v, want [0 0 2]", got)
	}
}

// TestBiomeRealCallbacksOfOneIdentityFollowTheirLines: callbacks of items.map in one function share
// an identity, so the comparison follows each through the change's diff. Adding a clean callback of
// that identity before or after the flagged one keeps the base's findings, and adding a second
// flagged one is new, once for each rule. The control keys the same findings by the callback's
// place among its siblings, as an ordinal would, under which the clean callback added before it
// makes the base's findings new and fixed.
func TestBiomeRealCallbacksOfOneIdentityFollowTheirLines(t *testing.T) {
	r := biomeInstalled(t)
	heavy := biomeHeavy("  ", "items.map((): number =>", ");", false)
	process := func(body string) map[string]string {
		return map[string]string{"src/a.ts": "export function process(items: number[], flag: boolean): void {\n" + body + "}\n"}
	}
	const clean = "  items.map(() => 1);\n"
	base := process(heavy)
	for _, c := range []struct {
		name string
		head map[string]string
		new  int
	}{
		{"a clean callback before", process(clean + heavy), 0},
		{"a clean callback after", process(heavy + clean), 0},
		{"a second flagged callback", process(heavy + heavy), 2},
	} {
		delta, _, after := biomeCompare(t, r, base, c.head)
		callbacks := 0
		for _, f := range after {
			if f.Anchor == "process.items.map" {
				callbacks++
			}
		}
		if want := 2 + c.new; callbacks != want {
			t.Errorf("%s: %d findings anchored process.items.map, want %d: %+v", c.name, callbacks, want, after)
		}
		if got := biomeCounts(delta); got[0] != c.new || got[1] != 0 {
			t.Errorf("%s: new, fixed, unchanged = %v, want %d new and none fixed: %+v", c.name, got, c.new, delta)
		}
	}
	// The control: an anchor that holds the callback's place among its siblings (its line, which a
	// callback added before it moves) makes the clean callback added before it change every key.
	_, before, after := biomeCompare(t, r, base, process(clean+heavy))
	placed := func(f diag.Finding) string { return fmt.Sprintf("%s@%d", f.Anchor, f.Line) }
	if got := biomeCounts(diag.Compare(biomeRekeyed(before, placed), biomeRekeyed(after, placed), nil)); got[0] == 0 || got[1] == 0 {
		t.Fatalf("new, fixed, unchanged = %v keyed by place; want the callback's findings new and fixed", got)
	}
}

// TestBiomeRealCallbackOfABoundCallTakesTheBinding: a function passed to a call whose result is
// bound, as React's useCallback is, takes the binding's name, not the callee's, which every such
// callback of the function would share; another bound callback added before it keeps its findings.
func TestBiomeRealCallbackOfABoundCallTakesTheBinding(t *testing.T) {
	r := biomeInstalled(t)
	panel := func(body string) map[string]string {
		return map[string]string{"src/a.ts": "declare function useCallback<T>(f: T, deps: unknown[]): T;\n" +
			"export function Panel(items: number[], flag: boolean): void {\n" + body + "}\n"}
	}
	save := biomeHeavy("  ", "const onSave = useCallback((): number =>", ", []);", false)
	delta, _, after := biomeCompare(t, r, panel(save), panel("  const onLoad = useCallback(() => 1, []);\n"+save))
	var anchors []string
	for _, f := range after {
		if f.Rule == biomeCognitiveComplexity || f.Rule == biomeLinesPerFunction {
			anchors = append(anchors, f.Anchor)
		}
	}
	if !slices.Contains(anchors, "Panel.onSave") || slices.Contains(anchors, "Panel.useCallback") {
		t.Fatalf("function anchors %q, want Panel.onSave and no Panel.useCallback", anchors)
	}
	if got := biomeCounts(delta); got[0] != 0 || got[1] != 0 {
		t.Fatalf("new, fixed, unchanged = %v, want no new and no fixed: %+v", got, delta)
	}
}

// TestBiomeRealOneLineHookAddedAboveALongOneIsNoNewFinding: a component whose useEffect callback is
// too long and too complex gains a one-line useEffect above it. Both callbacks are
// Panel.useEffect, which no ordinal splits, so the long one's findings stay unchanged; with the
// file-order ordinal of the earlier anchors (Panel.useEffect#2 at the head), they were new.
func TestBiomeRealOneLineHookAddedAboveALongOneIsNoNewFinding(t *testing.T) {
	r := biomeInstalled(t)
	panel := func(body string) map[string]string {
		return map[string]string{"src/panel.ts": "declare function useEffect(f: () => unknown): void;\n" +
			"export function Panel(items: number[], flag: boolean): void {\n" + body + "}\n"}
	}
	long := biomeHeavy("  ", "useEffect((): number =>", ");", false)
	delta, _, after := biomeCompare(t, r, panel(long), panel("  useEffect(() => 0);\n"+long))
	if got := biomeCounts(delta); got[0] != 0 || got[1] != 0 || got[2] == 0 {
		t.Fatalf("new, fixed, unchanged = %v, want only unchanged findings: %+v", got, delta)
	}
	for _, f := range after {
		if (f.Rule == biomeCognitiveComplexity || f.Rule == biomeLinesPerFunction) && strings.Contains(f.Anchor, "useEffect") && f.Anchor != "Panel.useEffect" {
			t.Fatalf("anchor %q, want Panel.useEffect", f.Anchor)
		}
	}
}

// biomeEffects is a component of useEffect calls, each a heavy callback or a clean one-line one,
// as useEffect's dependency arrays give them.
func biomeEffects(effects ...string) map[string]string {
	return map[string]string{"src/a.ts": "declare function useEffect(f: () => unknown, deps?: unknown[]): void;\n" +
		"export function Panel(items: number[], flag: boolean): void {\n" + strings.Join(effects, "") + "}\n"}
}

// TestBiomeRealSiblingWithTheSameOpenerAddedBeforeOrAfterIsNoNewFinding: a multi-line useEffect
// callback whose opener is the same text as the long one's, added above it or below it, leaves
// the long one's findings unchanged: the diff follows the long one by the lines only it holds,
// whichever opener the diff pairs with its own.
func TestBiomeRealSiblingWithTheSameOpenerAddedBeforeOrAfterIsNoNewFinding(t *testing.T) {
	r := biomeInstalled(t)
	long := biomeHeavy("  ", "useEffect((): number =>", ");", false)
	short := "  useEffect((): number => {\n    return 0;\n  });\n"
	for name, head := range map[string]map[string]string{"before": biomeEffects(short, long), "after": biomeEffects(long, short)} {
		delta, _, after := biomeCompare(t, r, biomeEffects(long), head)
		if got := biomeCounts(delta); got[0] != 0 || got[1] != 0 || got[2] == 0 {
			t.Errorf("a sibling with the same opener %s: new, fixed, unchanged = %v, want only unchanged findings: %+v", name, got, delta)
		}
		shared := 0
		for _, f := range after {
			if f.Shared {
				shared++
			}
		}
		if shared == 0 {
			t.Errorf("a sibling with the same opener %s: no finding is Shared, so the change was never followed by line: %+v", name, after)
		}
	}
}

// TestBiomeRealFixingOneEffectAndBreakingAnotherIsNewAndFixed: two useEffect callbacks of one
// component, with dependencies [first] and [second]. A change that fixes the first and makes the
// second too long and too complex is two fixed findings and two new ones, one for each rule, and
// the component's own finding stays unchanged. The controls: the unchanged file is all unchanged,
// and a second heavy callback added is two new findings.
func TestBiomeRealFixingOneEffectAndBreakingAnotherIsNewAndFixed(t *testing.T) {
	r := biomeInstalled(t)
	effect := func(dependency string, heavy bool) string {
		if heavy {
			return biomeHeavy("  ", "useEffect((): number =>", ", ["+dependency+"]);", false)
		}
		return "  useEffect(() => 0, [" + dependency + "]);\n"
	}
	base := biomeEffects(effect("first", true), effect("second", false))
	for _, c := range []struct {
		name string
		head map[string]string
		want [3]int
	}{
		{"unchanged", base, [3]int{0, 0, 3}},
		{"a second heavy callback", biomeEffects(effect("first", true), effect("second", true)), [3]int{2, 0, 3}},
		{"the first fixed and the second broken", biomeEffects(effect("first", false), effect("second", true)), [3]int{2, 2, 1}},
	} {
		delta, before, after := biomeCompare(t, r, base, c.head)
		if got := biomeCounts(delta); got != c.want {
			t.Errorf("%s: new, fixed, unchanged = %v, want %v; before %+v; after %+v", c.name, got, c.want, before, after)
		}
	}
}

// TestBiomeRealEditingAnEffectsDependenciesKeepsItsFindings: a change that edits only the long
// callback's dependency array, beside a second clean callback of its name, leaves its function
// where it was, so its findings are unchanged, whatever the edit does to the array, the sibling's
// own dependencies among the values it can take. The array is the detail that tells two callbacks
// of one name apart, and a head finding is another callback's only where each side holds a
// callback of the other's detail (diag's another), which is the control here: the trade, where the
// long callback is fixed, keeping its [first] at the head, and the [second] one turns long.
func TestBiomeRealEditingAnEffectsDependenciesKeepsItsFindings(t *testing.T) {
	r := biomeInstalled(t)
	long := func(arguments string) string {
		return biomeHeavy("  ", "useEffect((): number =>", arguments+");", false)
	}
	const clean = "  useEffect(() => 0, [second]);\n"
	for _, c := range []struct{ name, base, head string }{
		{"a dependency added", ", [first]", ", [first, extra]"},
		{"the first dependency added", ", []", ", [first]"},
		{"a dependency renamed", ", [userId]", ", [accountId]"},
		{"a dependency replaced", ", [a, b]", ", [c]"},
		{"the dependencies added", "", ", [a]"},
		{"the dependencies removed", ", [a]", ""},
		{"the sibling's dependencies taken", ", [first]", ", [second]"},
	} {
		delta, before, after := biomeCompare(t, r, biomeEffects(long(c.base), clean), biomeEffects(long(c.head), clean))
		if got := biomeCounts(delta); got != [3]int{0, 0, 3} {
			t.Errorf("%s: new, fixed, unchanged = %v, want [0 0 3]; before %+v; after %+v", c.name, got, before, after)
		}
	}
	// The control: the same callback fixed and its [second] sibling made long reads as new and fixed.
	traded, _, _ := biomeCompare(t, r, biomeEffects(long(", [first]"), clean),
		biomeEffects("  useEffect(() => 0, [first]);\n", long(", [second]")))
	if got := biomeCounts(traded); got != [3]int{2, 2, 1} {
		t.Fatalf("the trade reads %v, want [2 2 1]", got)
	}
}

// TestBiomeRealExchangingTwoCallbacksDependenciesReadsAsTheTrade: a change that exchanges two
// callbacks' dependency arrays and moves their bodies with them is the one case the comparison
// cannot tell from a trade, where one callback is fixed and the other of its name turns too long:
// each side then holds a callback of the other's detail, and the diff maps each body into the
// other's place. It reads as the trade, two fixed findings and two new ones, which is the safe
// direction; ci-job-lint.md names it.
func TestBiomeRealExchangingTwoCallbacksDependenciesReadsAsTheTrade(t *testing.T) {
	r := biomeInstalled(t)
	long := func(arguments string) string {
		return biomeHeavy("  ", "useEffect((): number =>", arguments+");", false)
	}
	const cleanFirst = "  useEffect(() => 0, [first]);\n"
	const cleanSecond = "  useEffect(() => 0, [second]);\n"
	// The long callback keeps its body and takes [second]; the clean one takes [first].
	delta, before, after := biomeCompare(t, r, biomeEffects(long(", [first]"), cleanSecond),
		biomeEffects(long(", [second]"), cleanFirst))
	if got := biomeCounts(delta); got != [3]int{2, 2, 1} {
		t.Fatalf("the exchange reads %v, want the trade's [2 2 1]; before %+v; after %+v", got, before, after)
	}
	// The control: the same edit with the sibling's dependencies left alone, which nothing at the
	// head stands for, keeps the long callback's findings.
	kept, _, _ := biomeCompare(t, r, biomeEffects(long(", [first]"), cleanSecond), biomeEffects(long(", [second]"), cleanSecond))
	if got := biomeCounts(kept); got != [3]int{0, 0, 3} {
		t.Fatalf("taking the sibling's dependencies reads %v, want [0 0 3]", got)
	}
}

// TestBiomeRealIdentityCountsCharactersAsBiomeDoes: Biome counts a column in characters, and TypeScript
// an offset in UTF-16 units, which differ after a character outside the Basic Multilingual Plane.
// A function after two such characters on its line is still found, for both rules.
func TestBiomeRealIdentityCountsCharactersAsBiomeDoes(t *testing.T) {
	r := biomeInstalled(t)
	source := biomeHeavy("", `const wide = "😀😀"; function after`+biomeParameters+": number", "", false)
	if got, want := biomeAnchors(biomeRun(t, r, "head", map[string]string{"src/a.ts": source}).Findings), []string{"after", "after"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("anchors %q, want %q", got, want)
	}
}

// TestBiomeRealIdentityWithNoFunctionIsUnreadable: a finding of a function rule placed where no
// function is, or a script that cannot run, names the finding's path and line.
func TestBiomeRealIdentityWithNoFunctionIsUnreadable(t *testing.T) {
	r := biomeInstalled(t)
	root := biomeWrite(t, map[string]string{"src/a.ts": "export const a = 1;\nexport function f() {\n  return a;\n}\n"})
	findings := []diag.Finding{{Tool: census.Biome, Rule: biomeLinesPerFunction, Path: "src/a.ts", Line: 1, Message: "m", Measured: true}}
	env := run.Env{Temp: t.TempDir()}
	err := biomeIdentities(context.Background(), env, "head", root, r.typescript, findings, []biomeSpot{{Index: 0, Column: 8}})
	requireUnreadable(t, err, "no function at src/a.ts:1")
	err = biomeIdentities(context.Background(), env, "head", root, t.TempDir(), findings, []biomeSpot{{Index: 0, Column: 8}})
	requireUnreadable(t, err, "src/a.ts:1", "exited")
	line2 := []diag.Finding{{Tool: census.Biome, Rule: biomeLinesPerFunction, Path: "src/a.ts", Line: 2, Message: "m", Measured: true}}
	if err := biomeIdentities(context.Background(), env, "head", root, r.typescript, line2, []biomeSpot{{Index: 0, Column: 8}}); err != nil || line2[0].Anchor != "f" {
		t.Fatalf("err %v, anchor %q; want f, the control that the same call finds a function", err, line2[0].Anchor)
	}
}

// biomeFixturePackage and biomeFixtureLock are the root package.json and bun.lock of the
// integration test's fixture: Biome 2.5.15 and TypeScript 5.9.3, which reads the findings'
// functions. The lockfile is what `bun install` (Bun 1.4.4) wrote for that package.json in an
// empty directory.
const (
	biomeFixturePackage = `{
  "name": "quality-fixture",
  "private": true,
  "devDependencies": {
    "@biomejs/biome": "2.5.15",
    "typescript": "5.9.3"
  }
}
`
	biomeFixtureLock = `{
  "lockfileVersion": 2,
  "configVersion": 1,
  "workspaces": {
    "": {
      "name": "quality-fixture",
      "devDependencies": {
        "@biomejs/biome": "2.5.15",
        "typescript": "5.9.3",
      },
    },
  },
  "packages": {
    "@biomejs/biome": ["@biomejs/biome@2.5.15", "", { "optionalDependencies": { "@biomejs/cli-darwin-arm64": "2.5.15", "@biomejs/cli-darwin-x64": "2.5.15", "@biomejs/cli-linux-arm64": "2.5.15", "@biomejs/cli-linux-arm64-musl": "2.5.15", "@biomejs/cli-linux-x64": "2.5.15", "@biomejs/cli-linux-x64-musl": "2.5.15", "@biomejs/cli-win32-arm64": "2.5.15", "@biomejs/cli-win32-x64": "2.5.15" }, "bin": { "biome": "bin/biome" } }, "sha512-WZTW4slm/pdkh92K6t/3aEN++44JD1PQ7squ7RCMLI1flHGl43DVOIGXvCjHiZgBMO1V4uYxoFNtqrIA4qGuIQ=="],

    "@biomejs/cli-darwin-arm64": ["@biomejs/cli-darwin-arm64@2.5.15", "", { "os": "darwin", "cpu": "arm64" }, "sha512-BZVzFhJ/mUvTLMYbc9x6el0o2Uv5zP7bACYyhFb6fSc1giroXm7PL0a5KqMJ9F+/BnkYRjagD/ROSDVOZ6eapg=="],

    "@biomejs/cli-darwin-x64": ["@biomejs/cli-darwin-x64@2.5.15", "", { "os": "darwin", "cpu": "x64" }, "sha512-V5Kw63V+fVGNFhFrizDxMbGXAzZCh8kYzJpy3GI6gTapWDg7bZK9oYC9CbVgQSEdTnupz0U5Efz8Ev+5vdBBXw=="],

    "@biomejs/cli-linux-arm64": ["@biomejs/cli-linux-arm64@2.5.15", "", { "os": "linux", "cpu": "arm64", "libc": "glibc" }, "sha512-XaG7P7eeSLYETD3K9grfB0mQmpLQZjygdbsxekWBJAg4am79fGAtRpfRyNnTvXB2fZFNnJZG3nXm7HBat0+VUw=="],

    "@biomejs/cli-linux-arm64-musl": ["@biomejs/cli-linux-arm64-musl@2.5.15", "", { "os": "linux", "cpu": "arm64", "libc": "musl" }, "sha512-tGzZUTcJCV7tj5Adh/Gn6nR4MycqA3iohq2LEcrarAgRBkU0h0OKd2UzCRkOsOYOuUGaUJb4YmqRqyy2feGGSw=="],

    "@biomejs/cli-linux-x64": ["@biomejs/cli-linux-x64@2.5.15", "", { "os": "linux", "cpu": "x64", "libc": "glibc" }, "sha512-xE4iEW/3LqlYj9GFgGrFsFSH51dEEpUbYWBfeOv0q87WkUDxK2o/HhreSb7qMJqck70RVM6Lg96hgedcAYcOkA=="],

    "@biomejs/cli-linux-x64-musl": ["@biomejs/cli-linux-x64-musl@2.5.15", "", { "os": "linux", "cpu": "x64", "libc": "musl" }, "sha512-IlxUcyxilVGPsE008x13pWdkTbU3nQpP2i9b5UrbOYj6goBkKsRX1XB7yJLcV+O1H9LBchIIm4adOaVLZBX0ZQ=="],

    "@biomejs/cli-win32-arm64": ["@biomejs/cli-win32-arm64@2.5.15", "", { "os": "win32", "cpu": "arm64" }, "sha512-2kPKzhNlm8C+Ru3GcO0Me2ODkCBLrVOUNuyi84RJyWDVKAA4+Kjj3jMjL938lF6BRfvltC4vB2nPY9SvN51Ovg=="],

    "@biomejs/cli-win32-x64": ["@biomejs/cli-win32-x64@2.5.15", "", { "os": "win32", "cpu": "x64" }, "sha512-yAzh4UqEImV6Hcy0zjUqNfJAsUhoD64FBQCdTG8Md/Z2wQeVP/ZmJ3XRYAs1g8J9fjTFyl2fCtc5FB5til47+g=="],

    "typescript": ["typescript@5.9.3", "", { "bin": { "tsc": "bin/tsc", "tsserver": "bin/tsserver" } }, "sha512-jl1vZzPDinLr9eUt3J/t7V6FgNEw9QjvBPdysz9KfQDD41fQrC2Y4vKQdiaUpFT4bXlb1RHhLpp8wtm6M5TgSw=="],
  }
}
`
)

// TestIntegrationBiome runs the adapter's Plan and Run as the report does: the pin from the head's
// root bun.lock, the head's tree prepared with bun install, and the head's Biome and TypeScript
// over each side with the base's policy, the repository's own.
func TestIntegrationBiome(t *testing.T) {
	requireTools(t, "bun", "git")
	policy, err := os.ReadFile(filepath.Join("..", "..", "..", "..", biomeConfig))
	if err != nil {
		t.Fatal(err)
	}
	repo := testgit.Init(t, map[string]string{
		"package.json":   biomeFixturePackage,
		"bun.lock":       biomeFixtureLock,
		".gitignore":     "node_modules/\n",
		biomeConfig:      string(policy),
		"src/tangled.ts": "export function tangled(items: number[]): number {\n  return items.length;\n}\n",
	})
	base := testgit.Git(t, repo, "rev-parse", "HEAD")
	tangled := biomeComplex("", "export function tangled(items: number[], flag: boolean): number", "")
	testgit.Commit(t, repo, map[string]string{"src/tangled.ts": tangled}, nil, "make tangled too complex")
	env := prepareJSEnv(t, repo, base)
	files := []string{"src/tangled.ts"}
	tool := NewBiome()
	plan, err := tool.Plan(context.Background(), env, files, files, false)
	if err != nil {
		t.Fatal(err)
	}
	before, err := tool.Run(context.Background(), env, run.Side{Name: "base", Root: env.BaseRoot, Files: files}, plan)
	if err != nil {
		t.Fatal(err)
	}
	after, err := tool.Run(context.Background(), env, run.Side{Name: "head", Root: env.HeadRoot, Files: files}, plan)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Pin != "2.5.15" || before.Version != plan.Pin || after.Version != plan.Pin || before.Inputs != 1 || after.Inputs != 1 || len(before.Findings) != 0 {
		t.Fatalf("plan %+v; base %+v; head %+v; want the pin 2.5.15 on both sides, one input each and no base finding", plan, before, after)
	}
	// The function is the whole file, so its last line is the file's.
	end := strings.Count(strings.TrimRight(tangled, "\n"), "\n") + 1
	want := []diag.Finding{{Tool: census.Biome, Rule: "complexity/noExcessiveCognitiveComplexity", Path: "src/tangled.ts", Line: 1, Message: biomeComplexity, Anchor: "tangled", Measured: true, End: end}}
	if !reflect.DeepEqual(after.Findings, want) {
		t.Fatalf("head findings %+v, want %+v", after.Findings, want)
	}
}

// TestBiomeRealEditingAnEffectWhoseDependenciesASiblingSharesAddsNoFinding: a third callback of
// the name holds the dependency array the long one had, so the array no longer says which
// callback a finding is of: the long callback taking the array of the one clean sibling reads
// the same as a move between the two, and the comparison adds no new finding there (diag's
// ambiguous). The control is the same edit with each array of one callback, where the head
// finding is the other callback's, and the trade's reading stands.
func TestBiomeRealEditingAnEffectWhoseDependenciesASiblingSharesAddsNoFinding(t *testing.T) {
	r := biomeInstalled(t)
	long := func(arguments string) string {
		return biomeHeavy("  ", "useEffect((): number =>", arguments+");", false)
	}
	const cleanFirst = "  useEffect(() => 0, [first]);\n"
	const cleanSecond = "  useEffect(() => 0, [second]);\n"
	base := biomeEffects(long(", [first]"), cleanFirst, cleanSecond)
	head := biomeEffects(long(", [second]"), cleanFirst, cleanSecond)
	delta, before, after := biomeCompare(t, r, base, head)
	if got := biomeCounts(delta); got[0] != 0 {
		t.Errorf("with a sibling of the same array: new, fixed, unchanged = %v, want no new finding; before %+v; after %+v", got, before, after)
	}
	// The control: with each array of one callback, the trade still reads as new and fixed.
	traded, _, _ := biomeCompare(t, r, biomeEffects(long(", [first]"), cleanSecond),
		biomeEffects(cleanFirst, long(", [second]")))
	if got := biomeCounts(traded); got != [3]int{2, 2, 1} {
		t.Fatalf("the trade reads %v, want [2 2 1]", got)
	}
}
