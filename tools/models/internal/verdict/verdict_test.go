package verdict

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/checker"
)

func TestTypecheckRequiresStructuredResult(t *testing.T) {
	path := filepath.Join(t.TempDir(), "typecheck.json")
	for _, tc := range []struct {
		name, data, want string
		code             int
	}{
		{"missing", "", NoResult, 0},
		{"types and effects", `{"stage":"typechecking","modules":[{}],"types":{}}`, Pass, 0},
		{"errors", `{"errors":[{"message":"Trying to unify (int, int) => int with <a & b>"}]}`, Fail, 1},
		{"empty errors", `{"stage":"typechecking","errors":[],"modules":[{}],"types":null}`, Pass, 0},
		{"missing types", `{"stage":"typechecking","modules":[{}]}`, NoResult, 0},
		{"empty modules", `{"stage":"typechecking","modules":[],"types":{}}`, NoResult, 0},
		{"non-list modules", `{"stage":"typechecking","modules":{"module":{}},"types":{}}`, NoResult, 0},
		{"non-list errors", `{"stage":"typechecking","errors":true,"modules":[{}],"types":{}}`, NoResult, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.data != "" {
				if err := os.WriteFile(path, []byte(tc.data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			got := Typecheck(checker.Output{Code: tc.code}, path)
			if got.Status != tc.want {
				t.Fatalf("%+v, want %s", got, tc.want)
			}
			const trace = "[\n  {\n    \"message\": \"Trying to unify (int, int) => int with <a & b>\"\n  }\n]"
			if tc.want == Fail && got.Trace != trace {
				t.Fatalf("trace = %q, want %q", got.Trace, trace)
			}
		})
	}
}

func TestQuintTestsRequireCompletionAndRefuseFetch(t *testing.T) {
	for _, tc := range []struct{ text, want string }{
		{"done\n", NoResult}, {"  1 passing (3ms)\r\n", Pass}, {"header\r  1 failed\rfooter", Fail},
		{"Fetching Rust evaluator\n  1 passing (3ms)\n", NoResult},
	} {
		if got := QuintTest(checker.Output{Text: tc.text}); got.Status != tc.want {
			t.Errorf("%q: %+v, want %s", tc.text, got, tc.want)
		}
	}
}

const typescriptFailureAtVerbosity2 = `
  demo_test
    ok passingTest passed 1 test(s)
    1) failingTest failed after 1 test(s)

  1 passing (5ms)
  1 failed

  1) failingTest:
       Error [QNT508]: Assertion failed
        at /tmp/tmp.TEX1vydjc2/qt/demo_test.qnt:8:51
        8:   run failingTest = init.then(advance).then(all { assert(counter == 0), counter' = counter })
                                                             ^^^^^^^^^^^^^^^^^^^^
    Use --seed=0x51a7 --match=failingTest to repeat.


  Use --verbosity=3 to show executions.
  Further debug with: quint test --verbosity=3 qt/demo_test.qnt
`

func TestQuintTestReadsATypeScriptFailureAtVerbosity2(t *testing.T) {
	got := QuintTest(checker.Output{Text: typescriptFailureAtVerbosity2, Code: 1})
	if got.Status != Fail {
		t.Fatalf("%+v, want %s", got, Fail)
	}
	for _, want := range []string{"1) failingTest:", "Error [QNT508]: Assertion failed", "demo_test.qnt:8:51"} {
		if !strings.Contains(got.Trace, want) {
			t.Fatalf("trace %q does not keep %q", got.Trace, want)
		}
	}
	passing := QuintTest(checker.Output{Text: "\n  demo_test\n    ok passingTest passed 1 test(s)\n\n  1 passing (7ms)\n"})
	if passing.Status != Pass {
		t.Fatalf("%+v, want %s", passing, Pass)
	}
	truncated := strings.Replace(typescriptFailureAtVerbosity2, "\n  1 failed\n", "\n", 1)
	if control := QuintTest(checker.Output{Text: truncated, Code: 1}); control.Status != Pass {
		t.Fatalf("%+v, want %s", control, Pass)
	}
}

func TestLeanAttributesOnlyProofFileErrors(t *testing.T) {
	dir, proofs := t.TempDir(), "Proofs.lean"
	path := filepath.Join(dir, proofs)
	const source = "namespace M\r\ntheorem first : True := by\r\n  trivial\rtheorem second : True := by\n  trivial\nend M\n"
	if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	out := checker.Output{Text: "header\rerror: Proofs.lean:5:2: unsolved goals\r\n", Code: 1}
	baseline, err := LeanBuild(out, proofs, dir)
	if err != nil || baseline.Status != NoResult || baseline.Detail != "build failed in M.second" {
		t.Fatalf("baseline = %+v, %v", baseline, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, want string }{{"M.first", NoResult}, {"M.second", Fail}, {"second", NoResult}} {
		if got := TheoremBuild(out, baseline, tc.name); got.Status != tc.want {
			t.Fatalf("%s: %+v, want %s", tc.name, got, tc.want)
		}
	}
	out.Text += "error: Model.lean:4:2: type mismatch\n"
	baseline, err = LeanBuild(out, proofs, dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := TheoremBuild(out, baseline, "M.second"); got.Status != NoResult || !strings.Contains(got.Detail, "outside Proofs.lean") {
		t.Fatalf("%+v", got)
	}
}

const qualifiedProofs = `import Fixture.Answer

namespace Fixture

/-- The answer adds forty-one.
    -- not a line comment -/
@[simp]
theorem answer_adds (n : UInt32) : answer n = n + 41 := by
  simp [answer]
-- a comment at the margin inside the proof
  rfl

def broken : Nat := "x"

section Inner
theorem _root_.Top.rooted : True := trivial
private theorem hidden : True := trivial
end Inner

namespace Deep.Er
lemma nested : True := trivial
end Deep.Er

end Fixture

namespace Other

theorem answer_adds (n : UInt32) : Fixture.answer n = n + 40 := rfl

end Other
`

func TestLeanBuildCountsAnErrorOnlyInsideTheNamedFullyQualifiedTheorem(t *testing.T) {
	dir, proofs := t.TempDir(), "Proofs.lean"
	if err := os.WriteFile(filepath.Join(dir, proofs), []byte(qualifiedProofs), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		line           int
		failing, other string
	}{
		{5, "Fixture.answer_adds", "Other.answer_adds"},
		{11, "Fixture.answer_adds", "Other.answer_adds"},
		{16, "Top.rooted", "Fixture.Top.rooted"},
		{21, "Fixture.Deep.Er.nested", "Fixture.nested"},
		{28, "Other.answer_adds", "Fixture.answer_adds"},
	} {
		out := checker.Output{Text: fmt.Sprintf("error: Proofs.lean:%d:2: unsolved goals\n", tc.line), Code: 1}
		build, err := LeanBuild(out, proofs, dir)
		if err != nil {
			t.Fatal(err)
		}
		if got := TheoremBuild(out, build, tc.failing); got.Status != Fail {
			t.Errorf("an error at line %d: %s is %+v, want FAIL", tc.line, tc.failing, got)
		}
		if got := TheoremBuild(out, build, tc.other); got.Status != NoResult {
			t.Errorf("an error at line %d: %s is %+v, want NORESULT", tc.line, tc.other, got)
		}
	}
	for _, line := range []int{1, 13, 15, 17} {
		out := checker.Output{Text: fmt.Sprintf("error: Proofs.lean:%d:20: type mismatch\n", line), Code: 1}
		build, err := LeanBuild(out, proofs, dir)
		if err != nil {
			t.Fatal(err)
		}
		if got := TheoremBuild(out, build, "Fixture.answer_adds"); got.Status != NoResult || got.Detail != fmt.Sprintf("build error in Proofs.lean:%d, which lies in no theorem", line) {
			t.Errorf("an error at line %d outside every theorem it can name: %+v", line, got)
		}
	}
}

func TestDeclaresTheoremTakesOnlyTheFullyQualifiedName(t *testing.T) {
	for name, want := range map[string]bool{
		"Fixture.answer_adds": true, "Other.answer_adds": true, "answer_adds": false, "Fixture.broken": false,
		"Top.rooted": true, "Fixture.Deep.Er.nested": true, "Deep.Er.nested": false, "Fixture.hidden": false, "hidden": false,
	} {
		if got := DeclaresTheorem(qualifiedProofs, name); got != want {
			t.Errorf("DeclaresTheorem(%s) = %v, want %v", name, got, want)
		}
	}
}

func TestLeanBuildAttributesOnlyWhatOneNamedTheoremHolds(t *testing.T) {
	for _, tc := range []struct {
		name, source string
		line, column int
		want         string
	}{
		{"a def on the theorem's own line", "namespace A\ntheorem t : True := trivial def unrelated : Nat := \"bad\"\nend A\n", 2, 52, ""},
		{"the theorem before the same-line def", "namespace A\ntheorem t : True := trivial def unrelated : Nat := \"bad\"\nend A\n", 2, 20, "A.t"},
		{"an indented def after the theorem", "namespace A\ntheorem t : True := trivial\n  def unrelated : Nat := \"bad\"\nend A\n", 3, 25, ""},
		{"a partial namespace close", "namespace A.B\ntheorem x : True := trivial\nend B\ntheorem chosen : 1 = 2 := rfl\nend A\ntheorem chosen : True := trivial\n", 4, 26, "A.chosen"},
		{"a scope closed against Lean's rules", "namespace A\ntheorem t : True := sorry\nend B\n", 2, 20, ""},
		{"a helper after where at column one", "theorem w : True := helper\nwhere\n  helper : True := bad\n", 3, 19, ""},
		{"a private theorem", "namespace A\nprivate theorem hidden : True := bad\nend A\n", 2, 33, ""},
		{"the name on the next line", "namespace A\ntheorem\n  nextLine : True := by\n  exact foo\nend A\n", 4, 2, "A.nextLine"},
		{"a colon against the name", "theorem compact: 1 = 2 := rfl\n", 1, 26, "compact"},
		{"an inline attribute", "@[simp] theorem s : True := bad\n", 1, 28, "s"},
		{"the second indented member of mutual", "namespace M\nmutual\n  theorem even : True := trivial\n  theorem odd : True := foo\nend\nend M\n", 4, 24, "M.odd"},
		{"the first indented member of mutual", "namespace M\nmutual\n  theorem even : True := bad\n  theorem odd : True := trivial\nend\nend M\n", 3, 25, "M.even"},
		{"a multi-line signature", "namespace A\ntheorem long (n : Nat)\n    (h : n = n) :\n    n = n := by\n  exact bad\nend A\n", 5, 2, "A.long"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "Proofs.lean"), []byte(tc.source), 0o600); err != nil {
				t.Fatal(err)
			}
			out := checker.Output{Text: fmt.Sprintf("error: Proofs.lean:%d:%d: type mismatch\n", tc.line, tc.column), Code: 1}
			build, err := LeanBuild(out, "Proofs.lean", dir)
			if err != nil {
				t.Fatal(err)
			}
			got := maps.Keys(build.failing)
			if names := slices.Collect(got); tc.want == "" && len(names) != 0 || tc.want != "" && !slices.Equal(names, []string{tc.want}) {
				t.Fatalf("the error is credited to %v (%+v), want %q", names, build.Verdict, tc.want)
			}
			if tc.want != "" && !DeclaresTheorem(tc.source, tc.want) {
				t.Errorf("DeclaresTheorem(%s) = false", tc.want)
			}
		})
	}
}

func TestLeanBuildCreditsNoTheoremForAnErrorAfterACommandAwayFromTheMargin(t *testing.T) {
	const indented = "namespace A\ntheorem chosen : True := trivial\n  #check unrelatedMissingName\nend A\n"
	const ambiguous = "build error in Proofs.lean:%d, which lies after the command %s away from the margin, so this scan cannot say which declaration owns it"
	for _, tc := range []struct {
		name, source string
		line, column int
		want, detail string
	}{
		{"an indented #check of a missing name", indented, 3, 9, "", fmt.Sprintf(ambiguous, 3, "#check")},
		{"the theorem before the indented command", indented, 2, 25, "A.chosen", ""},
		{"a #check on the theorem's own line", "theorem chosen : True := trivial #check unrelatedMissingName\n", 1, 39, "", fmt.Sprintf(ambiguous, 1, "#check")},
		{"an indented set_option", "theorem chosen : True := by\n  set_option maxHeartbeats 1 in\n  exact bad\n", 3, 8, "", fmt.Sprintf(ambiguous, 3, "set_option")},
		{"a command at the margin", "theorem chosen : True := trivial\n#check unrelatedMissingName\n", 2, 7, "", "build error in Proofs.lean:2, which lies in no theorem"},
		{"an include after the theorem", "namespace A\ntheorem chosen : True := trivial\ninclude absent\nend A\n", 3, 0, "",
			"build error in Proofs.lean:3, which lies after include at the margin, which this scan cannot tell apart from a command that ends the declaration above it, so it cannot say which declaration owns it"},
		{"the theorem before the include", "namespace A\ntheorem chosen : True := trivial\ninclude absent\nend A\n", 2, 25, "A.chosen", ""},
		{"an omit after the theorem", "theorem chosen : True := trivial\nomit [Inhabited α] in\ntheorem later : True := bad\n", 2, 0, "",
			"build error in Proofs.lean:2, which lies after omit at the margin, which this scan cannot tell apart from a command that ends the declaration above it, so it cannot say which declaration owns it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "Proofs.lean"), []byte(tc.source), 0o600); err != nil {
				t.Fatal(err)
			}
			out := checker.Output{Text: fmt.Sprintf("error: Proofs.lean:%d:%d: unknown identifier 'unrelatedMissingName'\n", tc.line, tc.column), Code: 1}
			build, err := LeanBuild(out, "Proofs.lean", dir)
			if err != nil {
				t.Fatal(err)
			}
			names := slices.Collect(maps.Keys(build.failing))
			if tc.want == "" && len(names) != 0 || tc.want != "" && !slices.Equal(names, []string{tc.want}) {
				t.Fatalf("the error is credited to %v (%+v), want %q", names, build.Verdict, tc.want)
			}
			if tc.want == "" && build.Detail != tc.detail {
				t.Errorf("the verdict is %+v, want the detail %q", build.Verdict, tc.detail)
			}
			if tc.want != "" {
				if got := TheoremBuild(out, build, tc.want); got.Status != Fail {
					t.Errorf("%s is %+v, want %s", tc.want, got, Fail)
				}
			}
		})
	}
}

func TestTheoremBuildKeepsMissingExecutableVerdict(t *testing.T) {
	out := checker.Output{Text: "Build completed successfully.\r\n"}
	build, err := LeanBuild(out, "Proofs.lean", t.TempDir())
	if err != nil || build.Status != Pass {
		t.Fatalf("build = %+v, %v", build, err)
	}
	build.Verdict = Verdict{Status: NoResult, Detail: "lake build did not make an executable model"}
	if got := TheoremBuild(out, build, "M.T1"); got != build.Verdict {
		t.Fatalf("got %+v; want %+v", got, build.Verdict)
	}
}

func TestAxiomsAreCheckedByTheorem(t *testing.T) {
	out := checker.Output{Text: "'M.T1' depends on axioms: [propext, Classical.choice, Quot.sound]\r\n'M.T2' depends on axioms: [sorryAx]\r", Code: 1, Stderr: "axiom outside the three: sorryAx"}
	for _, tc := range []struct{ theorem, want string }{{"M.T1", Pass}, {"M.T2", Fail}, {"M.missing", NoResult}} {
		t.Run(tc.theorem, func(t *testing.T) {
			if got := Axioms(out, tc.theorem); got.Status != tc.want {
				t.Fatalf("%+v, want %s", got, tc.want)
			}
		})
	}
}

func TestAxiomsScriptFailureWithoutNamedTheorem(t *testing.T) {
	for _, tc := range []struct {
		out    checker.Output
		detail string
	}{
		{checker.Output{Code: 1}, "exit 1"},
		{checker.Output{Code: 1, Stderr: "axiom outside the three: sorryAx"}, `"axiom outside the three: sorryAx"`},
		{checker.Output{Text: "error: unexpected axioms script error"}, `"error: unexpected axioms script error"`},
	} {
		if got := Axioms(tc.out, "M.T1"); got.Status != NoResult || !strings.Contains(got.Detail, tc.detail) {
			t.Errorf("%+v, want %q", got, tc.detail)
		}
	}
}

const checkPackage = "example.com/checks"

func output(action, name string, extra ...goEvent) checker.Output {
	end := action
	if action == "skip" {
		end = "pass"
	}
	events := []goEvent{{Action: "start"}, {Action: "run", Test: name}, {Action: "output", Test: name, OutputType: "frame", Output: "--- " + strings.ToUpper(action) + ": " + name + " (0.00s)\n"}}
	events = append(events, extra...)
	events = append(events, goEvent{Action: action, Test: name}, goEvent{Action: end})
	var text strings.Builder
	for _, e := range events {
		e.Package = checkPackage
		_ = json.NewEncoder(&text).Encode(e)
	}
	code := 0
	if action == "fail" {
		code = 1
	}
	return checker.Output{Text: text.String(), Code: code}
}

func TestGoRequiresEachSelectedTestToComplete(t *testing.T) {
	const name = "TestComparison"
	for _, tc := range []struct{ action, want string }{{"pass", Pass}, {"fail", Fail}, {"skip", NoResult}} {
		t.Run(tc.action, func(t *testing.T) {
			out := output(tc.action, name)
			got, raw := Go(out, []string{name}, checkPackage, false, true)
			if got.Status != tc.want || !slices.Equal(raw, strings.Split(strings.TrimSuffix(out.Text, "\n"), "\n")) {
				t.Fatalf("%+v, raw=%v", got, raw)
			}
			if got, _ := Go(out, []string{name, "TestMissing"}, checkPackage, false, false); got.Status != NoResult {
				t.Fatalf("missing test: %+v", got)
			}
		})
	}
	out := output("fail", name)
	text := strings.Split(strings.TrimSuffix(out.Text, "\n"), "\n")
	out.Text = text[0] + "\n" + text[len(text)-1] + "\n"
	if got, _ := Go(out, []string{name}, checkPackage, false, false); got.Status != NoResult {
		t.Fatalf("incomplete run: %+v", got)
	}
}

func TestOnlyASelectedFuzzTargetsPanicIsAFailure(t *testing.T) {
	const name = "FuzzComparison"
	for _, tc := range []struct {
		label              string
		fuzz               bool
		owner, trace, want string
	}{
		{"target", true, name, "    panic: bad input\n", Fail},
		{"regular run", false, name, "    panic: bad input\n", NoResult},
		{"package", true, "", "panic: package did not complete\n", NoResult},
		{"unselected", true, "FuzzUnselected", "panic: bad input\n", NoResult},
		{"dead model", true, name, "    panic: read from model: EOF\n", NoResult},
		{"Go 1.27.3", true, name, "    testing.go:2078: panic: boom\n", Fail},
	} {
		t.Run(tc.label, func(t *testing.T) {
			out := output("fail", name, goEvent{Action: "output", Test: tc.owner, Output: tc.trace})
			if got, _ := Go(out, []string{name}, checkPackage, tc.fuzz, false); got.Status != tc.want || got.Counterexample != (tc.want == Fail) {
				t.Fatalf("%+v, want %s", got, tc.want)
			}
		})
	}
}
