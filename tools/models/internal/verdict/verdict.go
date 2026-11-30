// Package verdict reads checker output without running checkers or printing reports.
package verdict

import (
	"bytes"
	"encoding/json"
	"os"
	"regexp"
	"unicode/utf8"

	"github.com/sjawhar/legion/tools/models/internal/checker"
)

const (
	Pass     = "PASS"
	Fail     = "FAIL"
	NoResult = "NORESULT"
	NotRun   = "NOTRUN"
)

type Verdict struct {
	Status, Detail, Trace    string
	Counterexample, Searched bool
	leanBuild                *leanDiagnosis
}

func Unavailable(out checker.Output, detail string) Verdict {
	if out.Problem != "" {
		detail = out.Problem
	}
	return Verdict{Status: NoResult, Detail: detail, Trace: out.Text + out.Stderr}
}

var (
	fetch       = regexp.MustCompile(`(?m)^\s*(?:Fetching (Rust evaluator)|Downloading (Apalache))\b`)
	quintFailed = regexp.MustCompile(`(?m)^\s*[1-9][0-9]* failed\s*$`)
	quintPassed = regexp.MustCompile(`(?m)^\s*[1-9][0-9]* passing \([0-9]+ms\)`)
)

func quintProblem(out checker.Output) Verdict {
	if m := fetch.FindStringSubmatch(out.Text + out.Stderr); m != nil {
		return Verdict{Status: NoResult, Detail: "Quint tried to fetch " + m[1] + m[2]}
	}
	if out.Incomplete() {
		return Unavailable(out, "Quint did not complete")
	}
	return Verdict{}
}

func Typecheck(out checker.Output, resultPath string) Verdict {
	if v := quintProblem(out); v.Status != "" {
		return v
	}
	var result map[string]json.RawMessage
	data, err := os.ReadFile(resultPath)
	if err == nil && utf8.Valid(data) && json.Unmarshal(data, &result) == nil {
		if errors := result["errors"]; truthyJSON(errors) {
			var trace bytes.Buffer
			if err := json.Indent(&trace, errors, "", "  "); err == nil {
				return Verdict{Status: Fail, Detail: "Quint reported errors", Trace: trace.String()}
			}
		}
		if string(result["stage"]) == `"typechecking"` && truthyJSON(result["modules"]) && result["types"] != nil {
			return Verdict{Status: Pass, Detail: "Quint checked types and effects"}
		}
	}
	return Unavailable(out, "Quint did not write a typecheck result")
}

func truthyJSON(data json.RawMessage) bool {
	// The enclosing JSON object has already been decoded, so data is valid JSON.
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	value, err := d.Token()
	if err != nil {
		return false
	}
	switch v := value.(type) {
	case bool:
		return v
	case string:
		return v != ""
	case json.Number:
		n, _ := v.Float64()
		return n != 0
	case json.Delim:
		return (v == '[' || v == '{') && d.More()
	default:
		return false
	}
}

func QuintTest(out checker.Output) Verdict {
	if v := quintProblem(out); v.Status != "" {
		return v
	}
	if quintFailed.MatchString(out.Text) {
		return Verdict{Status: Fail, Detail: "Quint tests failed", Trace: out.Text}
	}
	if quintPassed.MatchString(out.Text) {
		return Verdict{Status: Pass, Detail: "Quint tests passed"}
	}
	return Unavailable(out, "Quint reported no completed tests")
}
