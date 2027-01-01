package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const fixedCalculationRecord = `[
  {"when": "before", "where": "database", "at": ["2026-12-01T11:00:00Z", "2026-12-01T11:00:04Z"], "seconds": [3.25, 3.5]},
  {"when": "before", "where": "dispatch-a", "node": "node-1", "at": ["2026-12-01T11:00:10Z"], "seconds": [1.125]},
  {"when": "after", "where": "database", "at": [], "seconds": [], "error": "connect to the instance: connection refused"},
  {"when": "after", "where": "dispatch-a", "node": "node-1", "at": ["2026-12-01T12:40:00Z"], "seconds": [1.75], "error": "ended with 137"}]`

func TestTheReportShowsEveryTimeOfTheFixedCalculation(t *testing.T) {
	t.Parallel()
	dir := judgeInputFixture(t)
	measures := func() []measure {
		readAssembledInput(t, dir)
		in, _, err := readJudgeInput(dir)
		if err != nil {
			t.Fatal(err)
		}
		return runJudgeMeasures(in)
	}
	without := measures()
	if got := reportOfStep(t, dir); !strings.Contains(got, "\n## The fixed calculation\n\nNot read: the run's files hold no "+fixedCalculationFile) {
		t.Errorf("the report of a step without the file does not say so:\n%s", got)
	}
	file := filepath.Join(dir, fixedCalculationFile)
	if err := os.WriteFile(file, []byte(fixedCalculationRecord), 0o600); err != nil {
		t.Fatal(err)
	}
	if with := measures(); !reflect.DeepEqual(with, without) {
		t.Errorf("the fixed calculation changed the measures from %+v to %+v", without, with)
	}
	got := reportOfStep(t, dir)
	for _, want := range []string{
		"| before | database |  | 3.250, 3.500 |  |", "| before | dispatch-a | node-1 | 1.125 |  |",
		"| after | database |  |  | connect to the instance: connection refused |", "| after | dispatch-a | node-1 | 1.750 | ended with 137 |",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the report lacks the line %q:\n%s", want, got)
		}
	}
	if err := os.WriteFile(file, []byte(`[{"when": "bef`), 0o600); err != nil {
		t.Fatal(err)
	}
	if with := measures(); !reflect.DeepEqual(with, without) {
		t.Errorf("a file cut short changed the measures")
	}
	if got := reportOfStep(t, dir); !strings.Contains(got, "\n## The fixed calculation\n\nNot read: ") || !strings.Contains(got, "is not a list of fixed calculations") {
		t.Errorf("the report of a file cut short does not say so:\n%s", got)
	}
}
