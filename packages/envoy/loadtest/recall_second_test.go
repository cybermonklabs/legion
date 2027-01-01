package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/loadtest/recallsecond"
)

func TestRecallSecondExitCodes(t *testing.T) {
	t.Parallel()
	const identity = `{"kind":"identity","value":{"version":"v"}}` + "\n"
	for _, c := range []struct {
		name, evidence, output string
		exit, want             int
		verdict, first         string
	}{
		{"a stopped check without a miss has no verdict in both", identity, "P|issue|none|every|20|1.0000|1.00|0\n", 5, 0, "none", "none"},
		{"a miss that the evidence does not show differs", identity, "P|issue|none|every|20|0.9000|0.50|1\n", 5, 3, "none", "miss"},
		{"a cut line is unusable", identity + `{"kind":"queries"`, "V|pass\n", 0, 4, "none", "pass"},
		{"a finished check without its rows is unusable", identity, "V|pass\n", 0, 4, "none", "pass"},
		{"no exit code is a wrong call", identity, "V|pass\n", -1, 2, "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			evidence, output, out := filepath.Join(dir, "evidence.jsonl"), filepath.Join(dir, "stdout"), filepath.Join(dir, "second.json")
			for path, text := range map[string]string{evidence: c.evidence, output: c.output} {
				if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var stdout, stderr bytes.Buffer
			code, _ := runLoadgen([]string{"recall-second", "-evidence", evidence, "-first-output", output, "-exit", strconv.Itoa(c.exit), "-out", out}, &stdout, &stderr)
			if code != c.want {
				t.Fatalf("exit %d, want %d: %s", code, c.want, &stderr)
			}
			data, err := os.ReadFile(out)
			if c.verdict == "" {
				if !os.IsNotExist(err) {
					t.Fatalf("a wrong call wrote a verdict: %v", err)
				}
				return
			}
			var report recallsecond.Report
			if err != nil || json.Unmarshal(data, &report) != nil {
				t.Fatalf("no second verdict: %v", err)
			}
			if report.Verdict != c.verdict || report.First != c.first || report.Same != (c.want == 0) {
				t.Errorf("verdict %q, first %q, same %t", report.Verdict, report.First, report.Same)
			}
		})
	}
}
