package tools

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/quality/internal/run"
)

// The captures these tests read (tscCaptured) were made in a scratch composite project: an
// options-only tsconfig.base.json that the others extend; a solution tsconfig.json of
// `"files": []` that references web/tsconfig.app.json, web/tsconfig.test.json,
// web/tsconfig.scripts.json and the directory e2e; four composite programs that write declarations
// only, under .tsbuild/: web/tsconfig.app.json over web/src/**/*.ts but the tests,
// web/tsconfig.test.json over web/src/**/*.test.ts, referencing ./tsconfig.app.json and
// ./tsconfig.scripts.json, web/tsconfig.scripts.json over web/scripts, referencing
// ./tsconfig.app.json, and e2e/tsconfig.json, referencing the three under ../web; and a plain
// program, plain/tsconfig.json over plain/src. web/src/values.test.ts imports ./values, an app
// file.

func TestTscShowConfigReadsCompositeAndReferences(t *testing.T) {
	// showconfig-composite.json.out: e2e/tsconfig.json; exit 0. Its references are written
	// relative to e2e/, and each is read as a path from the repository root, wherever the program
	// sits.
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
	// showconfig-plain.json.out: plain/tsconfig.json, which is not composite and references
	// nothing; exit 0.
	got, err := tscConfigParse("plain/tsconfig.json", tscCaptured(t, "showconfig-plain.json.out"))
	if err != nil {
		t.Fatal(err)
	}
	if want := (tscConfig{}); !reflect.DeepEqual(got, want) {
		t.Fatalf("tscConfigParse(plain/tsconfig.json) = %+v, want %+v", got, want)
	}
	// A capture cut short is refused, not read as a program with fewer references.
	if _, err := tscConfigParse("e2e/tsconfig.json", shown[:len(shown)/2]); err == nil {
		t.Fatal("tscConfigParse read half of a --showConfig capture")
	}
}

func TestTscSolutionProgramIsNotRun(t *testing.T) {
	// showconfig-solution.json.out: tsconfig.json, `"files": []` with the four references, e2e's
	// by its directory; exit 0.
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
	// The solution is not checked, and nothing is built or cleaned for it: what is built is what
	// e2e/tsconfig.json references.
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
	// A chain in which each program references only the one before it, a solution over all of
	// them (showconfig-solution.json.out), and a program outside the chain.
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

func TestTscCompositeProgramRunsWithoutIncrementalFalse(t *testing.T) {
	composite, err := tscConfigParse("e2e/tsconfig.json", tscCaptured(t, "showconfig-composite.json.out"))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := tscConfigParse("plain/tsconfig.json", tscCaptured(t, "showconfig-plain.json.out"))
	if err != nil {
		t.Fatal(err)
	}
	steps := tscStepsFor([]string{"e2e/tsconfig.json", "plain/tsconfig.json"}, map[string]tscConfig{
		"e2e/tsconfig.json":   composite,
		"plain/tsconfig.json": plain,
	})
	want := tscSteps{
		Build: []string{"web/tsconfig.app.json", "web/tsconfig.scripts.json", "web/tsconfig.test.json"},
		Check: []tscCheck{
			{Program: "e2e/tsconfig.json", Flags: []string{
				"--noEmit", "--pretty", "false", "--noErrorTruncation",
				"--strict", "--noUncheckedIndexedAccess", "--exactOptionalPropertyTypes", "--noImplicitOverride",
			}},
			// The plain program is checked with tscFlags.
			{Program: "plain/tsconfig.json", Flags: []string{
				"--noEmit", "--pretty", "false", "--incremental", "false", "--noErrorTruncation",
				"--strict", "--noUncheckedIndexedAccess", "--exactOptionalPropertyTypes", "--noImplicitOverride",
			}},
		},
		Clean: []string{"e2e/tsconfig.json", "web/tsconfig.app.json", "web/tsconfig.scripts.json", "web/tsconfig.test.json"},
	}
	if !reflect.DeepEqual(steps, want) {
		t.Fatalf("tscStepsFor =\n%+v\nwant\n%+v", steps, want)
	}
}

func TestTscTS6379IsUnreadable(t *testing.T) {
	// ts6379.out: web/tsconfig.test.json checked with --incremental false, which tsc refuses for a
	// composite program; exit 2.
	_, err := tscParse(output{Stdout: tscCaptured(t, "ts6379.out"), Exit: 2})
	var u *run.Unreadable
	if !errors.As(err, &u) || !strings.Contains(u.Reason, "TS6379") || !strings.Contains(u.Reason, "web/tsconfig.test.json") {
		t.Fatalf("err = %v, want *run.Unreadable naming TS6379 and web/tsconfig.test.json", err)
	}
}

func TestTscTS6305IsUnreadable(t *testing.T) {
	// ts6305.out: web/tsconfig.test.json checked without --incremental false before
	// web/tsconfig.app.json was built, so the import of ./values in web/src/values.test.ts reads
	// no declaration; exit 2.
	_, err := tscParse(output{Stdout: tscCaptured(t, "ts6305.out"), Exit: 2})
	var u *run.Unreadable
	if !errors.As(err, &u) || !strings.Contains(u.Reason, "TS6305") || !strings.Contains(u.Reason, "web/src/values.test.ts") {
		t.Fatalf("err = %v, want *run.Unreadable naming TS6305 and web/src/values.test.ts", err)
	}
}
