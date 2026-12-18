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
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/quality/internal/census"
	"github.com/sjawhar/legion/tools/quality/internal/diag"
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
// holds them. The suppression and the test file have none.
var biomeFindings = []diag.Finding{
	{Tool: census.Biome, Rule: "style/noExcessiveLinesPerFile", Path: "src/big.ts", Message: "This file has too many lines (1001). Maximum allowed is 1000."},
	{Tool: census.Biome, Rule: "complexity/noExcessiveLinesPerFunction", Path: "src/long.ts", Line: 1, Message: "This function has too many lines (62). Maximum allowed is 60."},
	{Tool: census.Biome, Rule: "complexity/noExcessiveNestedTestSuites", Path: "src/suites.test.ts", Line: 6, Message: "Excessive `describe()` nesting detected."},
	{Tool: census.Biome, Rule: "complexity/noExcessiveCognitiveComplexity", Path: "src/tangled.ts", Line: 1, Message: biomeComplexity, Anchor: "tangled"},
	{Tool: census.Biome, Rule: "complexity/noExcessiveCognitiveComplexity", Path: "src/tangled.ts", Line: 20, Message: biomeComplexity},
	{Tool: census.Biome, Rule: "complexity/noExcessiveCognitiveComplexity", Path: "src/tangled.ts", Line: 40, Message: biomeComplexity, Anchor: "#walk"},
	{Tool: census.Biome, Rule: "complexity/noExcessiveCognitiveComplexity", Path: "src/tangled.ts", Line: 59, Message: biomeComplexity, Anchor: "[Symbol.iterator]"},
}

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
	got, err := biomeParse(biomeCapture(t, "findings.stdout", 1), biomeWrite(t, biomeFixture()))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, biomeFindings) {
		t.Fatalf("findings =\n%#v\nwant\n%#v", got, biomeFindings)
	}
}

// TestBiomeLinesPerFileFindingHasNoLine: Biome places noExcessiveLinesPerFile on line 1, but the
// finding is about the whole file, so its identity must not hold that line's text.
func TestBiomeLinesPerFileFindingHasNoLine(t *testing.T) {
	findings, err := biomeParse(biomeCapture(t, "findings.stdout", 1), biomeWrite(t, biomeFixture()))
	if err != nil {
		t.Fatal(err)
	}
	f := biomeAt(t, findings, "style/noExcessiveLinesPerFile", "src/big.ts", 0)
	if f.Anchor != "" {
		t.Fatalf("anchor %q, want none: the report anchors no finding of line 0", f.Anchor)
	}
}

// TestBiomeDropsSuppressions: a biome-ignore comment for a rule the policy does not enable makes
// Biome say the comment has no effect, which is no finding of the policy.
func TestBiomeDropsSuppressions(t *testing.T) {
	got, err := biomeParse(biomeCapture(t, "suppressed.stdout", 0), biomeWrite(t, biomeFixture()))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("findings = %+v, want none", got)
	}
}

func TestBiomeAnchorIsOnlyAName(t *testing.T) {
	for _, c := range []struct {
		name, line string
		start, end int // columns of the line as Biome counts them: from 1, in characters, end excluded
		want       string
	}{
		{"declaration", "export function tangled(items) {", 17, 24, "tangled"},
		{"columns count characters, not bytes or UTF-16 units", "/* é😀 */ export default function grüße() {", 34, 39, "grüße"},
		{"private method", "  #walk(items) {", 3, 8, "#walk"},
		{"computed key", "  [Symbol.iterator]() {", 3, 20, "[Symbol.iterator]"},
		{"arrow function", "export const arrow = (items) => {", 30, 33, ""},
		{"anonymous function", "[1].map(function (item) {", 9, 18, ""},
		{"empty span", "export function tangled(items) {", 17, 17, ""},
		{"span past the line", "f() {", 1, 40, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := biomeAnchor([]byte("// before\n"+c.line+"\r\n// after\n"), biomePosition{Line: 2, Column: c.start}, biomePosition{Line: 2, Column: c.end})
			if got != c.want {
				t.Fatalf("anchor = %q, want %q", got, c.want)
			}
		})
	}
	if got := biomeAnchor([]byte("export function\ntangled() {\n"), biomePosition{Line: 1, Column: 8}, biomePosition{Line: 2, Column: 8}); got != "" {
		t.Fatalf("anchor of a span over two lines = %q, want none", got)
	}
}

// biomeDiagnostics is the reporter's JSON for one diagnostic, given as JSON.
func biomeDiagnostics(diagnostic string) []byte {
	return []byte(`{"summary":{"errors":1},"diagnostics":[` + diagnostic + `],"command":"lint"}`)
}

// biomeComplexityAt is the JSON of a complexity diagnostic on path whose span is columns start to
// end of line 1.
func biomeComplexityAt(path string, start, end int) string {
	return fmt.Sprintf(`{"severity":"error","message":%q,"category":"lint/complexity/noExcessiveCognitiveComplexity","location":{"path":%q,"start":{"line":1,"column":%d},"end":{"line":1,"column":%d}},"advices":[]}`, biomeComplexity, path, start, end)
}

// TestBiomeNamedFunctionKeepsItsIdentityAcrossASignatureChange: the anchor of a named function's
// complexity is its name, so changing its signature, which moves the name too, keeps its key; an
// arrow function has no name in its span, so the report keys it by its line.
func TestBiomeNamedFunctionKeepsItsIdentityAcrossASignatureChange(t *testing.T) {
	for _, c := range []struct {
		name, before, after   string
		beforeSpan, afterSpan [2]int
		want                  string
	}{
		{
			"named", "export function tangled(items: number[], flag: boolean): number {",
			"export default function tangled(items: readonly number[], flag = false): number {",
			[2]int{17, 24}, [2]int{25, 32}, "tangled",
		},
		{
			"arrow", "export const arrow = (items: number[], flag: boolean): number => {",
			"export const arrow = (items: readonly number[], flag = false): number => {",
			[2]int{63, 66}, [2]int{71, 74}, "",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			before, err := biomeParse(output{Stdout: biomeDiagnostics(biomeComplexityAt("a.ts", c.beforeSpan[0], c.beforeSpan[1])), Exit: 1}, biomeWrite(t, map[string]string{"a.ts": c.before + "\n"}))
			if err != nil {
				t.Fatal(err)
			}
			after, err := biomeParse(output{Stdout: biomeDiagnostics(biomeComplexityAt("a.ts", c.afterSpan[0], c.afterSpan[1])), Exit: 1}, biomeWrite(t, map[string]string{"a.ts": c.after + "\n"}))
			if err != nil {
				t.Fatal(err)
			}
			if len(before) != 1 || len(after) != 1 || before[0].Anchor != c.want || after[0].Anchor != c.want {
				t.Fatalf("before %+v, after %+v; want one finding each anchored %q", before, after, c.want)
			}
			if c.want != "" && before[0].Key() != after[0].Key() {
				t.Fatalf("keys differ: %q and %q", before[0].Key(), after[0].Key())
			}
		})
	}
}

func TestBiomeExitOtherThan0Or1IsUnreadable(t *testing.T) {
	for _, exit := range []int{2, 134} {
		out := biomeCapture(t, "findings.stdout", exit)
		out.Stderr = []byte("first\nthe last line\n")
		_, err := biomeParse(out, biomeWrite(t, biomeFixture()))
		requireUnreadable(t, err, fmt.Sprintf("exited %d", exit), "the last line")
	}
}

// TestBiomeConfigurationErrorIsUnreadable: Biome refuses a configuration it cannot read with exit
// 1 and nothing on standard output; the reason names what it said on standard error.
func TestBiomeConfigurationErrorIsUnreadable(t *testing.T) {
	_, err := biomeParse(biomeCapture(t, "config-error.stderr", 1), t.TempDir())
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
			_, err := biomeParse(biomeCapture(t, c.capture, 1), t.TempDir())
			requireUnreadable(t, err, c.category, c.path)
		})
	}
}

func TestBiomeIncompleteDiagnosticIsUnreadable(t *testing.T) {
	root := biomeWrite(t, map[string]string{"a.ts": "export function f() {}\n"})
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
		"no message":          diagnostic(rule, "a.ts", "", span),
		"no location":         `{"severity":"error","message":"m","category":"` + rule + `"}`,
		"rule with no name":   diagnostic("lint/complexity/", "a.ts", "m", span),
		"rule with no group":  diagnostic("lint//noExcessiveLinesPerFunction", "a.ts", "m", span),
		"rule nested too far": diagnostic("lint/complexity/a/b", "a.ts", "m", span),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := biomeParse(output{Stdout: biomeDiagnostics(d), Exit: 1}, root)
			requireUnreadable(t, err)
		})
	}
}

func TestBiomeMalformedOutputIsUnreadable(t *testing.T) {
	for _, stdout := range []string{"", "broken", "null", "[]", "{}", `{"summary":{}}`, `{"diagnostics":[]}`, `{"summary":{},"diagnostics":null}`} {
		t.Run(stdout, func(t *testing.T) {
			_, err := biomeParse(output{Stdout: []byte(stdout)}, t.TempDir())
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
			_, err := biomeParse(output{Stdout: stdout, Stderr: []byte("No files were processed in the specified paths.\n"), Exit: 1}, t.TempDir())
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

// biomeInstalled is the Biome of the repository's node_modules and the version the root bun.lock
// pins. A test of the real Biome skips where node_modules holds no Biome, as in Bazel's sandbox,
// whose data holds the policy and the lockfile but no node_modules.
func biomeInstalled(t *testing.T) (script, pin string) {
	t.Helper()
	script, err := filepath.Abs(filepath.Join("..", "..", "..", "..", "node_modules", "@biomejs", "biome", "bin", "biome"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(script); errors.Is(err, fs.ErrNotExist) {
		t.Skip("node_modules holds no Biome: `bun install` at the repository's root installs it")
	} else if err != nil {
		t.Fatal(err)
	}
	lock, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "bun.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if pin, err = biomeLockVersion(lock); err != nil {
		t.Fatal(err)
	}
	return script, pin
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

// TestBiomeRepositoryPolicyFindsEachRule runs the real Biome with the repository's policy over
// biomeFixture: each rule fires where findings.stdout says, and the test files' functions are
// allowed, so the override's globs match them.
func TestBiomeRepositoryPolicyFindsEachRule(t *testing.T) {
	script, pin := biomeInstalled(t)
	files := biomeFixture()
	env := run.Env{Temp: t.TempDir(), ConfigSource: biomePolicy(t)}
	side := run.Side{Name: "head", Root: biomeWrite(t, files), Files: slices.Sorted(maps.Keys(files))}
	res, err := biomeLint(context.Background(), env, side, pin, script)
	if err != nil {
		t.Fatal(err)
	}
	if res.Version != pin || res.Inputs != len(files) {
		t.Fatalf("version %q, inputs %d; want the pin %q and %d inputs", res.Version, res.Inputs, pin, len(files))
	}
	if got, want := biomeSorted(res.Findings), biomeSorted(biomeFindings); !reflect.DeepEqual(got, want) {
		t.Fatalf("findings =\n%#v\nwant\n%#v", got, want)
	}
}

// TestBiomeTestFileOverrideCoversEveryExtension runs the real Biome with the repository's policy
// over a too-complex, too-long function in a file of each TypeScript and JavaScript extension of
// the census, as a test file named .test.<ext> and .spec.<ext> and as a file that is not one: each
// test file has no finding of the two rules, and each other file has both.
func TestBiomeTestFileOverrideCoversEveryExtension(t *testing.T) {
	script, pin := biomeInstalled(t)
	// Plain JavaScript with no export statement, which every extension parses: CommonJS reads no
	// export, and JavaScript no type annotation.
	source := biomeComplex("", "function tangled(items, flag)", "") + biomeLong("function long()")
	files := map[string]string{}
	for _, ext := range []string{"ts", "tsx", "mts", "cts", "js", "jsx", "mjs", "cjs"} {
		for _, name := range []string{"src/a." + ext, "src/a.test." + ext, "src/a.spec." + ext} {
			files[name] = source
		}
	}
	env := run.Env{Temp: t.TempDir(), ConfigSource: biomePolicy(t)}
	res, err := biomeLint(context.Background(), env, run.Side{Name: "head", Root: biomeWrite(t, files), Files: slices.Sorted(maps.Keys(files))}, pin, script)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for _, f := range res.Findings {
		got[f.Path] = append(got[f.Path], f.Rule)
	}
	for name := range files {
		rules := slices.Sorted(slices.Values(got[name]))
		test := strings.Contains(name, ".test.") || strings.Contains(name, ".spec.")
		if want := []string{"complexity/noExcessiveCognitiveComplexity", "complexity/noExcessiveLinesPerFunction"}; !test && !reflect.DeepEqual(rules, want) {
			t.Errorf("%s: rules %v, want %v", name, rules, want)
		}
		if test && len(rules) != 0 {
			t.Errorf("%s: rules %v, want none in a test file", name, rules)
		}
	}
}

// TestBiomeRealAnchorKeepsANamedFunctionAcrossASignatureChange runs the real Biome over a base and
// a head that change the signatures of a named function and an arrow function, both too complex:
// the named function's finding keeps its key, and the arrow's is anchored by its line.
func TestBiomeRealAnchorKeepsANamedFunctionAcrossASignatureChange(t *testing.T) {
	script, pin := biomeInstalled(t)
	base := map[string]string{"src/tangled.ts": biomeFixture()["src/tangled.ts"]}
	head := map[string]string{"src/tangled.ts": strings.NewReplacer(
		"export function tangled(items: number[], flag: boolean): number", "export default function tangled(items: readonly number[], flag = false): number",
		"export const arrow = (items: number[], flag: boolean): number =>", "export const arrow = (items: readonly number[], flag = false): number =>",
	).Replace(base["src/tangled.ts"])}
	env := run.Env{Temp: t.TempDir(), ConfigSource: biomePolicy(t)}
	files := []string{"src/tangled.ts"}
	before, err := biomeLint(context.Background(), env, run.Side{Name: "base", Root: biomeWrite(t, base), Files: files}, pin, script)
	if err != nil {
		t.Fatal(err)
	}
	after, err := biomeLint(context.Background(), env, run.Side{Name: "head", Root: biomeWrite(t, head), Files: files}, pin, script)
	if err != nil {
		t.Fatal(err)
	}
	const rule = "complexity/noExcessiveCognitiveComplexity"
	named := [2]diag.Finding{biomeAt(t, before.Findings, rule, "src/tangled.ts", 1), biomeAt(t, after.Findings, rule, "src/tangled.ts", 1)}
	if named[0].Anchor != "tangled" || named[0].Key() != named[1].Key() {
		t.Fatalf("named function: base %+v, head %+v; want one key, anchored by its name", named[0], named[1])
	}
	arrow := [2]diag.Finding{biomeAt(t, before.Findings, rule, "src/tangled.ts", 20), biomeAt(t, after.Findings, rule, "src/tangled.ts", 20)}
	if arrow[0].Anchor != "" || arrow[1].Anchor != "" {
		t.Fatalf("arrow function: base %+v, head %+v; want no anchor, so the report anchors its line", arrow[0], arrow[1])
	}
}

// biomeFixturePackage and biomeFixtureLock are the root package.json and bun.lock of the
// integration test's fixture: Biome 2.5.15. The lockfile is what `bun install` (Bun 1.4.4) wrote
// for that package.json in an empty directory.
const (
	biomeFixturePackage = `{
  "name": "quality-fixture",
  "private": true,
  "devDependencies": {
    "@biomejs/biome": "2.5.15"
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
  }
}
`
)

// TestIntegrationBiome runs the adapter's Plan and Run as the report does: the pin from the head's
// root bun.lock, the head's tree prepared with bun install, and the head's Biome over each side
// with the base's policy, the repository's own.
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
	testgit.Commit(t, repo, map[string]string{"src/tangled.ts": biomeComplex("", "export function tangled(items: number[], flag: boolean): number", "")}, nil, "make tangled too complex")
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
	want := []diag.Finding{{Tool: census.Biome, Rule: "complexity/noExcessiveCognitiveComplexity", Path: "src/tangled.ts", Line: 1, Message: biomeComplexity, Anchor: "tangled"}}
	if !reflect.DeepEqual(after.Findings, want) {
		t.Fatalf("head findings %+v, want %+v", after.Findings, want)
	}
}
