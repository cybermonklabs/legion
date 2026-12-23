package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestTheContinuationJudgeRequiresEveryCounterPair(t *testing.T) {
	dir := t.TempDir()
	linesPath := filepath.Join(dir, "dispatch.log")
	template := strings.SplitN(string(readContinuationFixture(t, "access-log.txt")), "\n", 2)[0]
	var lines strings.Builder
	for _, form := range continuationForms {
		line := withFields(template, map[string]string{"user_agent": continuationAgent + form}) + "\n"
		lines.WriteString(strings.Repeat(line, continuationRequests))
	}
	if err := os.WriteFile(linesPath, []byte(lines.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	captured, err := readCounterReadings(bytes.NewReader(readContinuationFixture(t, "table-counters.tsv")))
	if err != nil {
		t.Fatal(err)
	}
	var complete []counterReading
	for _, list := range []string{"issues", "project"} {
		for _, reading := range captured {
			if reading.Window == "second" || reading.Window == "last" {
				reading.Window = "measure-" + reading.Window + "-" + list
				complete = append(complete, reading)
			}
		}
	}
	for _, tc := range []struct {
		name string
		drop []string
		want string
	}{
		{"header only", []string{"measure-second-issues", "measure-last-issues", "measure-second-project", "measure-last-project"}, "issues"},
		{"issues pair absent", []string{"measure-second-issues", "measure-last-issues"}, "issues"},
		{"project pair absent", []string{"measure-second-project", "measure-last-project"}, "project"},
		{"issues second absent", []string{"measure-second-issues"}, "issues"},
		{"issues last absent", []string{"measure-last-issues"}, "issues"},
		{"project second absent", []string{"measure-second-project"}, "project"},
		{"project last absent", []string{"measure-last-project"}, "project"},
		{"both pairs present", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			readings := slices.DeleteFunc(slices.Clone(complete), func(r counterReading) bool {
				return slices.Contains(tc.drop, r.Window)
			})
			var counters bytes.Buffer
			if err := writeCounterReadings(&counters, readings, true); err != nil {
				t.Fatal(err)
			}
			countersPath := filepath.Join(t.TempDir(), "table-counters.tsv")
			if err := os.WriteFile(countersPath, counters.Bytes(), 0o600); err != nil {
				t.Fatal(err)
			}
			stdout, err := os.Create(filepath.Join(t.TempDir(), "stdout"))
			if err != nil {
				t.Fatal(err)
			}
			runErr := func() error {
				original := os.Stdout
				os.Stdout = stdout
				defer func() { os.Stdout = original }()
				return runContinuationJudge([]string{"-lines", linesPath, "-by", "form", "-counters", countersPath, "-chunk-row-bytes", "2600"})
			}()
			if err := stdout.Close(); err != nil {
				t.Fatal(err)
			}
			output, err := os.ReadFile(stdout.Name())
			if err != nil {
				t.Fatal(err)
			}
			if tc.want != "" {
				if runErr == nil || !strings.Contains(runErr.Error(), "measure-second-"+tc.want) || !strings.Contains(runErr.Error(), "measure-last-"+tc.want) {
					t.Errorf("incomplete counters returned %v, want an error naming both required %s windows", runErr, tc.want)
				}
				if strings.Contains(string(output), "continuation-judge: PASS") {
					t.Errorf("incomplete counters printed PASS:\n%s", output)
				}
				return
			}
			if runErr != nil {
				t.Fatalf("complete counter pairs failed: %v\n%s", runErr, output)
			}
			for _, want := range []string{"- issues:", "- project:", "continuation-judge: PASS"} {
				if !strings.Contains(string(output), want) {
					t.Errorf("the complete counter verdict omits %q:\n%s", want, output)
				}
			}
		})
	}
}

func TestTheContinuationGrowthLimitsFailIndependently(t *testing.T) {
	second := pageRead{Keys: tableRead{Rows: 1, Bytes: 24_576}}
	for _, tc := range []struct {
		name          string
		chunkRowBytes int64
		last          tableRead
		wantFailure   string
	}{
		{"both limits exact", 2_600, tableRead{Rows: 3, Bytes: 32_768}, ""},
		{"rows only", 2_600, tableRead{Rows: 4, Bytes: 32_768}, "key rows"},
		{"bytes only", 2_600, tableRead{Rows: 3, Bytes: 32_769}, "bytes"},
		{"rounded chunk exact", 8_193, tableRead{Rows: 3, Bytes: 40_960}, ""},
		{"rounded chunk exceeded", 8_193, tableRead{Rows: 3, Bytes: 40_961}, "bytes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			growth := judgeGrowth("issues", second, pageRead{Keys: tc.last}, tc.chunkRowBytes)
			verdict := continuationVerdict{}
			verdict.addGrowth([]continuationGrowth{growth})
			if tc.wantFailure == "" {
				if !verdict.Passed {
					t.Errorf("growth at the allowed limits failed: %v", growth.Failures)
				}
				return
			}
			if verdict.Passed || len(growth.Failures) != 1 || !strings.Contains(growth.Failures[0], tc.wantFailure) {
				t.Errorf("growth returned failures %v and passed=%t, want only a %s failure", growth.Failures, verdict.Passed, tc.wantFailure)
			}
		})
	}
}
