package tools

import (
	"context"
	"encoding/json"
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

// golangciIssue is one issue of a golangci-lint JSON report: its linter, its file relative to the
// module, its line and its text.
type golangciIssue struct {
	linter, file string
	line         int
	text         string
}

// golangciReport is a JSON report as golangci-lint writes it with --output.json.path.
func golangciReport(t *testing.T, issues ...golangciIssue) []byte {
	t.Helper()
	type pos struct {
		Filename string
		Line     int
	}
	type issue struct {
		FromLinter string
		Text       string
		Pos        pos
	}
	list := []issue{}
	for _, i := range issues {
		list = append(list, issue{FromLinter: i.linter, Pos: pos{Filename: i.file, Line: i.line}, Text: i.text})
	}
	data, err := json.Marshal(map[string]any{"Issues": list})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// golangciSide is one side's findings as golangciRunCall makes them: the report parsed in the
// module "." of a tree holding source as server.go, and each function finding identified.
func golangciSide(t *testing.T, source string, issues ...golangciIssue) []diag.Finding {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "server.go"), []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	findings, err := golangciParse(".", 1, golangciReport(t, issues...), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := golangciIdentify(root, findings); err != nil {
		t.Fatal(err)
	}
	return findings
}

// golangciModuleFile is a go.mod of the module example.com/server, with the requirements require
// and the trailing text extra.
func golangciModuleFile(require, extra string) string {
	return "module example.com/server\n\ngo 1.22\n" + require + extra
}

// TestIntegrationGolangciPlanWidensToTheWholeModuleOnlyWhereItsModuleFileChanged: a change of a
// go.mod or go.sum that leaves `go mod edit -json` printing what it printed before, such as a
// comment, reads no package and is settled, so the report does not read it as a tool that read
// nothing; a change that prints anything else, the module's own path included, reads the whole
// module, which on this repository's two large modules is every package of both sides.
func TestIntegrationGolangciPlanWidensToTheWholeModuleOnlyWhereItsModuleFileChanged(t *testing.T) {
	requireTools(t, "go", "git")
	const require = "require example.com/dep v1.2.3\n"
	base := golangciModuleFile(require, "")
	for _, c := range []struct {
		name, goMod, goSum string
		want               []string
	}{
		{"a comment", golangciModuleFile(require, "\n// the module of the server\n"), "dep sums\n", nil},
		{"an unchanged go.mod beside a new sum", base, "dep sums\nmore sums\n", nil},
		{"the module path renamed", "module example.com/daemon\n\ngo 1.22\n" + require, "dep sums\n", []string{"server/..."}},
		{"a requirement moved", golangciModuleFile("require example.com/dep v1.2.4\n", ""), "dep sums\n", []string{"server/..."}},
		{"a requirement added", golangciModuleFile(require+"require example.com/other v0.1.0\n", ""), "dep sums\n", []string{"server/..."}},
		{"the go directive moved", "module example.com/server\n\ngo 1.23\n" + require, "dep sums\n", []string{"server/..."}},
		{"a replacement added", golangciModuleFile(require, "\nreplace example.com/dep => ../dep\n"), "dep sums\n", []string{"server/..."}},
	} {
		repo := testgit.Init(t, map[string]string{"server/go.mod": base, "server/go.sum": "dep sums\n", "server/main.go": "package main\n\nfunc main() {}\n"})
		baseRev := testgit.Git(t, repo, "rev-parse", "HEAD")
		headRev := testgit.Commit(t, repo, map[string]string{"server/go.mod": c.goMod, "server/go.sum": c.goSum}, nil, c.name)
		env := run.Env{Repo: repo, BaseRoot: repo, HeadRoot: repo, Base: baseRev, Head: headRev, Temp: t.TempDir(),
			Cache: t.TempDir(), Classes: classesAs("go-module")}
		files := []string{"server/go.mod", "server/go.sum"}
		plan, err := NewGolangci().Plan(context.Background(), env, files, files, false)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if !reflect.DeepEqual(plan.Units, c.want) {
			t.Errorf("%s: units %v, want %v", c.name, plan.Units, c.want)
		}
		settled := files
		if c.want != nil {
			settled = nil
		}
		if !reflect.DeepEqual(plan.Settled, settled) {
			t.Errorf("%s: settled %v, want %v", c.name, plan.Settled, settled)
		}
	}
}

func TestGolangciParseMarksTheMeasuredFindings(t *testing.T) {
	report := golangciReport(t,
		golangciIssue{"funlen", "server.go", 10, "Function 'serve' is too long (85 > 60)"},
		golangciIssue{"gocognit", "server.go", 10, "cognitive complexity 31 of func serve is high (> 15)"},
		golangciIssue{"cyclop", "server.go", 10, "calculated cyclomatic complexity for function serve is 12, max is 10"},
		golangciIssue{"nestif", "server.go", 12, "`if n > 5` has complex nested blocks (complexity: 6)"},
		golangciIssue{"revive", "server.go", 1204, "file-length-limit: file length is 1204 lines, which exceeds the limit of 1000"},
		golangciIssue{"revive", "server.go", 7, "exported: exported function Serve should have comment or be unexported"},
		golangciIssue{"staticcheck", "server.go", 20, "SA1019: x is deprecated"},
	)
	findings, err := golangciParse("packages/daemon", 1, report, nil)
	if err != nil {
		t.Fatal(err)
	}
	const file = "packages/daemon/server.go"
	want := []diag.Finding{
		{Tool: census.Golangci, Rule: "funlen", Path: file, Line: 10, Message: "Function 'serve' is too long (85 > 60)", Measured: true},
		{Tool: census.Golangci, Rule: "gocognit", Path: file, Line: 10, Message: "cognitive complexity 31 of func serve is high (> 15)", Measured: true},
		{Tool: census.Golangci, Rule: "cyclop", Path: file, Line: 10, Message: "calculated cyclomatic complexity for function serve is 12, max is 10", Measured: true},
		{Tool: census.Golangci, Rule: "nestif", Path: file, Line: 12, Message: "`if n > 5` has complex nested blocks (complexity: 6)", Measured: true},
		// A whole file's length names no line: revive places it on the file's last line.
		{Tool: census.Golangci, Rule: "revive", Path: file, Line: 0, Message: "file-length-limit: file length is 1204 lines, which exceeds the limit of 1000", Measured: true},
		// Another revive rule, and every other linter, keeps its line and its digits.
		{Tool: census.Golangci, Rule: "revive", Path: file, Line: 7, Message: "exported: exported function Serve should have comment or be unexported"},
		{Tool: census.Golangci, Rule: "staticcheck", Path: file, Line: 20, Message: "SA1019: x is deprecated"},
	}
	if len(findings) != len(want) {
		t.Fatalf("findings = %+v, want %+v", findings, want)
	}
	for i := range want {
		if !reflect.DeepEqual(findings[i], want[i]) {
			t.Errorf("finding %d = %+v, want %+v", i, findings[i], want[i])
		}
	}
}

const golangciIdentitySource = `package server

type A struct{}
type B struct{}
type List[T any] struct{ items []T }

func serve1(n int) int { return n }

func serve2(n int) int { return n }

func (a A) Handle(n int) int { return n }

func (b *B) Handle(n int) int { return n }

func (l *List[T]) Push(v T) { l.items = append(l.items, v) }
`

// golangciIdentify anchors a function finding on the declaration at its line: a function's name,
// a method's receiver type and name.
func TestGolangciIdentifyNamesTheDeclarationAtTheLine(t *testing.T) {
	findings := golangciSide(t, golangciIdentitySource,
		golangciIssue{"funlen", "server.go", 7, "Function 'serve1' is too long (85 > 60)"},
		golangciIssue{"cyclop", "server.go", 9, "calculated cyclomatic complexity for function serve2 is 12, max is 10"},
		golangciIssue{"funlen", "server.go", 11, "Function 'Handle' is too long (85 > 60)"},
		golangciIssue{"funlen", "server.go", 13, "Function 'Handle' is too long (85 > 60)"},
		golangciIssue{"gocognit", "server.go", 15, "cognitive complexity 31 of func (*List[T]).Push is high (> 15)"},
		golangciIssue{"nestif", "server.go", 7, "`if n > 5` has complex nested blocks (complexity: 6)"},
	)
	for i, want := range []string{"serve1", "serve2", "(A).Handle", "(*B).Handle", "(*List[T]).Push", ""} {
		if findings[i].Anchor != want {
			t.Errorf("finding %d (%s at line %d) anchor = %q, want %q", i, findings[i].Rule, findings[i].Line, findings[i].Anchor, want)
		}
	}
}

func TestGolangciIdentifyRefusesALineWithNoDeclarationAndAFileThatDoesNotParse(t *testing.T) {
	findings, err := golangciParse(".", 1, golangciReport(t, golangciIssue{"funlen", "server.go", 3, "Function 'serve1' is too long (85 > 60)"}), nil)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "server.go"), []byte(golangciIdentitySource), 0o644); err != nil {
		t.Fatal(err)
	}
	requireUnreadable(t, golangciIdentify(root, findings), "server.go:3", "no function declaration")
	if err := os.WriteFile(filepath.Join(root, "server.go"), []byte("package server\nfunc broken( {\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	requireUnreadable(t, golangciIdentify(root, findings), "does not parse")
}

// The ratchet over the identity: a function the base already flags stays the same finding when
// the change moves it, grows it and edits its parameters; fixing one function while another one of
// the same name on another receiver, or of a name that differs only in a digit, turns too long is a
// fixed finding and a new one, never an unchanged one.
func TestGolangciFunctionIdentityAcrossAChange(t *testing.T) {
	long := func(line int, name, measure string) golangciIssue {
		return golangciIssue{"funlen", "server.go", line, "Function '" + name + "' is too long (" + measure + " > 60)"}
	}
	moved := "package server\n\n// A comment above.\n\n" + golangciIdentitySource[len("package server\n"):]
	resigned := `package server

type A struct{}
type B struct{}

func serve1(n, m int) (int, error) { return n + m, nil }
`
	for _, c := range []struct {
		name       string
		base, head []diag.Finding
		want       [3]int // new, fixed, unchanged
	}{
		{"unchanged", golangciSide(t, golangciIdentitySource, long(7, "serve1", "85")), golangciSide(t, golangciIdentitySource, long(7, "serve1", "85")), [3]int{0, 0, 1}},
		{"moved and grown", golangciSide(t, golangciIdentitySource, long(7, "serve1", "85")), golangciSide(t, moved, long(10, "serve1", "97")), [3]int{0, 0, 1}},
		{"parameters and results changed", golangciSide(t, golangciIdentitySource, long(7, "serve1", "85")), golangciSide(t, resigned, long(6, "serve1", "85")), [3]int{0, 0, 1}},
		{"A.Handle fixed, B.Handle too long", golangciSide(t, golangciIdentitySource, long(11, "Handle", "85")), golangciSide(t, golangciIdentitySource, long(13, "Handle", "85")), [3]int{1, 1, 0}},
		{"serve1 fixed, serve2 too long", golangciSide(t, golangciIdentitySource, long(7, "serve1", "85")), golangciSide(t, golangciIdentitySource, long(9, "serve2", "85")), [3]int{1, 1, 0}},
	} {
		d := diag.Compare(c.base, c.head, nil)
		if got := [3]int{len(d.New), len(d.Fixed), len(d.Unchanged)}; got != c.want {
			t.Errorf("%s: new, fixed, unchanged = %v, want %v", c.name, got, c.want)
		}
	}
}

// golangciMethodsSource is a module's server.go whose A.Handle and (*B).Handle bodies are long or
// short as given: a long body is 14 statements, past funlen's 10 lines of golangciMethodsConfig.
func golangciMethodsSource(aLong, bLong bool) string {
	body := func(long bool) string {
		if !long {
			return "\treturn n\n"
		}
		return strings.Repeat("\tn++\n", 14) + "\treturn n\n"
	}
	return "package server\n\ntype A struct{}\ntype B struct{}\n\n" +
		"func (a A) Handle(n int) int {\n" + body(aLong) + "}\n\n" +
		"func (b *B) Handle(n int) int {\n" + body(bLong) + "}\n"
}

// golangciMethodsConfig enables funlen alone, at 10 lines.
const golangciMethodsConfig = `version: "2"
run:
  relative-path-mode: wd
linters:
  default: none
  enable: [funlen]
  settings:
    funlen:
      lines: 10
      statements: -1
issues:
  max-issues-per-linter: 0
  max-same-issues: 0
`

// TestIntegrationGolangciMethodsOfOneNameOnTwoTypes runs the pinned golangci-lint, installed and
// run as the report runs it, over a module whose A.Handle is too long at the base and whose head
// fixes A.Handle and makes (*B).Handle too long: one fixed finding and one new one, never one
// unchanged. The control anchors the same findings by the method name alone, under which the
// change reads as unchanged.
func TestIntegrationGolangciMethodsOfOneNameOnTwoTypes(t *testing.T) {
	requireTools(t, "go")
	// golangci-lint takes a lock, golangci-lint.lock in the temporary directory, and refuses to
	// start while another run holds it. The quality job runs this test beside the report's own
	// golangci-lint, so the test's runs take their lock in a directory of their own and never stop
	// the report's, or theirs.
	t.Setenv("TMPDIR", t.TempDir())
	repoRoot, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	env := run.Env{HeadRoot: repoRoot, Cache: integrationCache(t), Temp: t.TempDir()}
	bin, err := golangciInstall(ctx, env)
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(t.TempDir(), ".golangci.yml")
	if err := os.WriteFile(config, []byte(golangciMethodsConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	side := func(source string) []diag.Finding {
		t.Helper()
		root := t.TempDir()
		for name, content := range map[string]string{"go.mod": "module example.com/server\n\ngo 1.22\n", "server.go": source} {
			if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		findings, err := golangciRunCall(ctx, env, bin, config, root, golangciCall{Module: ".", Patterns: []string{"./..."}, GoWork: "off"})
		if err != nil {
			t.Fatal(err)
		}
		return findings
	}
	before, after := side(golangciMethodsSource(true, false)), side(golangciMethodsSource(false, true))
	if len(before) != 1 || before[0].Anchor != "(A).Handle" || len(after) != 1 || after[0].Anchor != "(*B).Handle" {
		t.Fatalf("findings %+v and %+v; want one funlen finding anchored (A).Handle, then one anchored (*B).Handle", before, after)
	}
	if d := diag.Compare(before, after, nil); len(d.New) != 1 || len(d.Fixed) != 1 || len(d.Unchanged) != 0 {
		t.Fatalf("delta %+v; want one new finding and one fixed", d)
	}
	// The control: anchored by the method name alone, the two are one finding.
	byName := func(fs []diag.Finding) []diag.Finding {
		out := make([]diag.Finding, len(fs))
		for i, f := range fs {
			f.Anchor = f.Anchor[strings.LastIndex(f.Anchor, ".")+1:]
			out[i] = f
		}
		return out
	}
	if d := diag.Compare(byName(before), byName(after), nil); len(d.Unchanged) != 1 {
		t.Fatalf("delta anchored by name alone %+v; want the finding unchanged", d)
	}
}
