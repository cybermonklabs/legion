package tools

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/quality/internal/run"
)

func TestTscShowConfigReadsCompositeAndReferences(t *testing.T) {
	shown := tscCaptured(t, "showconfig-composite.json.out")
	for program, references := range map[string][]string{
		"e2e/tsconfig.json": {"web/tsconfig.app.json", "web/tsconfig.test.json", "web/tsconfig.scripts.json"},
		"packages/dispatch/e2e/tsconfig.json": {
			"packages/dispatch/web/tsconfig.app.json", "packages/dispatch/web/tsconfig.test.json", "packages/dispatch/web/tsconfig.scripts.json",
		},
	} {
		got, err := tscConfigParse(program, shown)
		if err != nil {
			t.Fatal(err)
		}
		if want := (tscConfig{Composite: true, References: references}); !reflect.DeepEqual(got, want) {
			t.Fatalf("tscConfigParse(%s) = %+v, want %+v", program, got, want)
		}
	}
	got, err := tscConfigParse("plain/tsconfig.json", tscCaptured(t, "showconfig-plain.json.out"))
	if err != nil {
		t.Fatal(err)
	}
	if want := (tscConfig{}); !reflect.DeepEqual(got, want) {
		t.Fatalf("tscConfigParse(plain/tsconfig.json) = %+v, want %+v", got, want)
	}
	if _, err := tscConfigParse("e2e/tsconfig.json", shown[:len(shown)/2]); err == nil {
		t.Fatal("tscConfigParse read half of a --showConfig capture")
	}
}

func TestTscSolutionProgramIsNotRun(t *testing.T) {
	solution, err := tscConfigParse("tsconfig.json", tscCaptured(t, "showconfig-solution.json.out"))
	if err != nil {
		t.Fatal(err)
	}
	want := tscConfig{
		References: []string{"web/tsconfig.app.json", "web/tsconfig.test.json", "web/tsconfig.scripts.json", "e2e/tsconfig.json"},
		Solution:   true,
	}
	if !reflect.DeepEqual(solution, want) {
		t.Fatalf("tscConfigParse(tsconfig.json) = %+v, want %+v", solution, want)
	}
	e2e, err := tscConfigParse("e2e/tsconfig.json", tscCaptured(t, "showconfig-composite.json.out"))
	if err != nil {
		t.Fatal(err)
	}
	configs := map[string]tscConfig{"e2e/tsconfig.json": e2e, "tsconfig.json": solution}
	programs := []string{"e2e/tsconfig.json", "tsconfig.json"}
	if got := tscChecked(programs, configs); !reflect.DeepEqual(got, []string{"e2e/tsconfig.json"}) {
		t.Fatalf("tscChecked = %v, want e2e/tsconfig.json alone: the solution is listed by nothing", got)
	}
	steps := tscStepsFor(programs, configs)
	if want := []string{"web/tsconfig.app.json", "web/tsconfig.scripts.json", "web/tsconfig.test.json"}; !reflect.DeepEqual(steps.Build, want) {
		t.Fatalf("build %v, want %v", steps.Build, want)
	}
	if len(steps.Check) != 1 || steps.Check[0].Program != "e2e/tsconfig.json" {
		t.Fatalf("checks %+v, want e2e/tsconfig.json alone", steps.Check)
	}
	if alone := tscStepsFor([]string{"tsconfig.json"}, configs); !reflect.DeepEqual(alone, tscSteps{}) {
		t.Fatalf("the steps of the solution alone are %+v, want none", alone)
	}
}

func TestTscSelectionAddsTheProgramsThatReferenceASelectedOne(t *testing.T) {
	solution, err := tscConfigParse("tsconfig.json", tscCaptured(t, "showconfig-solution.json.out"))
	if err != nil {
		t.Fatal(err)
	}
	configs := map[string]tscConfig{
		"web/tsconfig.app.json":     {Composite: true},
		"web/tsconfig.scripts.json": {Composite: true, References: []string{"web/tsconfig.app.json"}},
		"web/tsconfig.test.json":    {Composite: true, References: []string{"web/tsconfig.scripts.json"}},
		"e2e/tsconfig.json":         {Composite: true, References: []string{"web/tsconfig.test.json"}},
		"tsconfig.json":             solution,
		"plain/tsconfig.json":       {},
	}
	for _, c := range []struct {
		selected, want []string
	}{
		{[]string{"web/tsconfig.app.json"}, []string{"e2e/tsconfig.json", "web/tsconfig.app.json", "web/tsconfig.scripts.json", "web/tsconfig.test.json"}},
		{[]string{"web/tsconfig.test.json"}, []string{"e2e/tsconfig.json", "web/tsconfig.test.json"}},
		{[]string{"e2e/tsconfig.json", "plain/tsconfig.json"}, []string{"e2e/tsconfig.json", "plain/tsconfig.json"}},
		{nil, nil},
	} {
		if got := tscReferrers(configs, c.selected); !reflect.DeepEqual(got, c.want) {
			t.Errorf("tscReferrers(%v) = %v, want %v", c.selected, got, c.want)
		}
	}
}

func TestTscPlanListsOnlyTheProgramsWhoseSelectionIsOpen(t *testing.T) {
	solution, err := tscConfigParse("tsconfig.json", tscCaptured(t, "showconfig-solution.json.out"))
	if err != nil {
		t.Fatal(err)
	}
	configs := map[string]tscConfig{
		"web/tsconfig.app.json":     {Composite: true},
		"web/tsconfig.scripts.json": {Composite: true, References: []string{"web/tsconfig.app.json"}},
		"web/tsconfig.test.json":    {Composite: true, References: []string{"web/tsconfig.scripts.json"}},
		"e2e/tsconfig.json":         {Composite: true, References: []string{"web/tsconfig.test.json"}},
		"tsconfig.json":             solution,
		"plain/tsconfig.json":       {},
	}
	checked := tscChecked([]string{"e2e/tsconfig.json", "plain/tsconfig.json", "tsconfig.json", "web/tsconfig.app.json", "web/tsconfig.scripts.json", "web/tsconfig.test.json"}, configs)
	for _, c := range []struct {
		units, want []string
	}{
		{nil, checked},
		{[]string{"web/tsconfig.app.json", "web/tsconfig.scripts.json"}, checked},
		{[]string{"e2e/tsconfig.json", "web/tsconfig.app.json", "web/tsconfig.scripts.json", "web/tsconfig.test.json"}, []string{"plain/tsconfig.json"}},
		{[]string{"e2e/tsconfig.json", "plain/tsconfig.json"}, []string{"web/tsconfig.app.json", "web/tsconfig.scripts.json", "web/tsconfig.test.json"}},
	} {
		if got := tscUnsettled(checked, configs, c.units); !reflect.DeepEqual(got, c.want) {
			t.Errorf("tscUnsettled with units %v = %v, want %v", c.units, got, c.want)
		}
	}
}

func TestTscTS6379IsUnreadable(t *testing.T) {
	_, err := tscParse(output{Stdout: tscCaptured(t, "ts6379.out"), Exit: 2})
	var u *run.Unreadable
	if !errors.As(err, &u) || !strings.Contains(u.Reason, "TS6379") || !strings.Contains(u.Reason, "web/tsconfig.test.json") {
		t.Fatalf("err = %v, want *run.Unreadable naming TS6379 and web/tsconfig.test.json", err)
	}
}

func TestTscTS6305IsUnreadable(t *testing.T) {
	_, err := tscParse(output{Stdout: tscCaptured(t, "ts6305.out"), Exit: 2})
	var u *run.Unreadable
	if !errors.As(err, &u) || !strings.Contains(u.Reason, "TS6305") || !strings.Contains(u.Reason, "web/src/values.test.ts") {
		t.Fatalf("err = %v, want *run.Unreadable naming TS6305 and web/src/values.test.ts", err)
	}
}
