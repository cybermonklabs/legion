// Package verdict reads checker output without running checkers or printing reports.
package verdict

import (
	"bytes"
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/tools/models/internal/checker"
	"github.com/cybermonklabs/legion/tools/models/internal/manifest"
)

const (
	Pass     = "PASS"
	Fail     = "FAIL"
	NoResult = "NORESULT"
	NotRun   = "NOTRUN"
	Deferred = "DEFERRED"
)

type Verdict struct {
	Status, Detail, Trace    string
	Counterexample, Searched bool
	Exploration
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

// Fetched names the tool a Quint command tried to download, or "" when it fetched none.
func Fetched(out checker.Output) string {
	if m := fetch.FindStringSubmatch(manifest.NormalizeLines(out.Text) + manifest.NormalizeLines(out.Stderr)); m != nil {
		return m[1] + m[2]
	}
	return ""
}

func quintProblem(out checker.Output) Verdict {
	if tool := Fetched(out); tool != "" {
		return Verdict{Status: NoResult, Detail: "Quint tried to fetch " + tool}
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
	var result struct {
		Stage           string
		Errors, Modules []json.RawMessage
		Types           json.RawMessage
	}
	data, err := os.ReadFile(resultPath)
	if err == nil && utf8.Valid(data) && json.Unmarshal(data, &result) == nil {
		if len(result.Errors) != 0 {
			var trace bytes.Buffer
			encoder := json.NewEncoder(&trace)
			encoder.SetEscapeHTML(false)
			encoder.SetIndent("", "  ")
			_ = encoder.Encode(result.Errors) // The raw messages were validated by Unmarshal.
			return Verdict{Status: Fail, Detail: "Quint reported errors", Trace: strings.TrimSuffix(trace.String(), "\n")}
		}
		if result.Stage == "typechecking" && len(result.Modules) != 0 && len(result.Types) != 0 {
			return Verdict{Status: Pass, Detail: "Quint checked types and effects"}
		}
	}
	return Unavailable(out, "Quint did not write a typecheck result")
}

func QuintTest(out checker.Output) Verdict {
	text := manifest.NormalizeLines(out.Text)
	if v := quintProblem(out); v.Status != "" {
		return v
	}
	if quintFailed.MatchString(text) {
		return Verdict{Status: Fail, Detail: "Quint tests failed", Trace: out.Text}
	}
	if quintPassed.MatchString(text) {
		return Verdict{Status: Pass, Detail: "Quint tests passed"}
	}
	return Unavailable(out, "Quint reported no completed tests")
}
