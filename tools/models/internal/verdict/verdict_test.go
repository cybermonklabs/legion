package verdict

import (
	"encoding/json"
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
		{"errors", `{"errors":[{"message":"wrong type"}]}`, Fail, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.data != "" {
				if err := os.WriteFile(path, []byte(tc.data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if got := Typecheck(checker.Output{Code: tc.code}, path); got.Status != tc.want {
				t.Fatalf("%+v, want %s", got, tc.want)
			}
		})
	}
}

func TestTruthyJSON(t *testing.T) {
	for _, tc := range []struct {
		json string
		want bool
	}{
		{"", false}, {"null", false}, {"false", false}, {"true", true},
		{`""`, false}, {`"0"`, true}, {"0", false}, {"-0.0", false},
		{"1e-999", false}, {"-1e999", true},
		{"[ \r\n ]", false}, {"[null]", true}, {"{ }", false}, {`{"key":false}`, true},
	} {
		if got := truthyJSON(json.RawMessage(tc.json)); got != tc.want {
			t.Errorf("truthyJSON(%q) = %t, want %t", tc.json, got, tc.want)
		}
	}
}

func TestQuintTestsRequireCompletionAndRefuseFetch(t *testing.T) {
	for _, tc := range []struct{ text, want string }{
		{"done\n", NoResult}, {"  1 passing (3ms)\n", Pass}, {"  1 failed\n", Fail},
		{"Fetching Rust evaluator\n  1 passing (3ms)\n", NoResult},
	} {
		if got := QuintTest(checker.Output{Text: tc.text}); got.Status != tc.want {
			t.Errorf("%q: %+v, want %s", tc.text, got, tc.want)
		}
	}
}

func TestLeanAttributesOnlyProofFileErrors(t *testing.T) {
	dir, proofs := t.TempDir(), "Proofs.lean"
	path := filepath.Join(dir, proofs)
	const source = "theorem first : True := by\r\n  trivial\rprivate theorem second : True := by\n  trivial\n"
	if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	out := checker.Output{Text: "error: Proofs.lean:4:2: unsolved goals\n", Code: 1}
	baseline, err := LeanBuild(out, proofs, dir)
	if err != nil || baseline.Status != NoResult || baseline.Detail != "build failed in second" {
		t.Fatalf("baseline = %+v, %v", baseline, err)
	}
	// The diagnosis is complete; reading the proof files again would now fail.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, want string }{{"M.first", NoResult}, {"M.second", Fail}} {
		if got, err := TheoremBuild(out, baseline, proofs, dir, tc.name); err != nil || got.Status != tc.want {
			t.Fatalf("%s: %+v %v, want %s", tc.name, got, err, tc.want)
		}
	}
	out.Text += "error: Model.lean:4:2: type mismatch\n"
	if got, err := TheoremBuild(out, Verdict{}, proofs, dir, "M.second"); err != nil || got.Status != NoResult || !strings.Contains(got.Detail, "outside Proofs.lean") {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestTheoremBuildKeepsMissingExecutableVerdict(t *testing.T) {
	out := checker.Output{Text: "Build completed successfully.\n"}
	baseline := Verdict{Status: NoResult, Detail: "lake build did not make an executable model"}
	if got, err := TheoremBuild(out, baseline, "Proofs.lean", t.TempDir(), "M.T1"); err != nil || got != baseline {
		t.Fatalf("got %+v, %v; want %+v", got, err, baseline)
	}
}

func TestAxiomsAreCheckedByTheorem(t *testing.T) {
	out := checker.Output{Text: "'M.T1' depends on axioms: [propext, Classical.choice, Quot.sound]\n'M.T2' depends on axioms: [sorryAx]\n", Code: 1, Stderr: "axiom outside the three: sorryAx"}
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
