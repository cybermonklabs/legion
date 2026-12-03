package specgraph

import (
	"errors"
	"os"
	"slices"
	"testing"
)

func TestTheModelsRunnerTakesItsSelectorBesideGo(t *testing.T) {
	t.Parallel()
	// From the repository root:
	// go -C tools run ./models/cmd/models run fixture --depth sim --seed 0x51a7 --samples 10000 --steps 12 --jobs 1 --report ../packages/envoy/internal/dispatch/specgraph/testdata/models/report.jsonl
	f, err := os.Open("testdata/models/report.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	ran, err := ReadGoTestJSON(f)
	if err != nil {
		t.Fatal(err)
	}
	ran = append(ran, TestOutcome{Package: "example.com/fixture", Test: "TestMutex", Outcome: "pass"})
	for _, row := range []struct {
		runner, selector string
		want             []string
	}{
		{"go", "example.com/fixture TestMutex", []string{"example.com/fixture TestMutex pass"}},
		{"models", "fixture mutex", []string{"models:fixture mutex pass"}},
		{"models", "fixture lockAgrees", []string{"models:fixture lockAgrees could_not_run"}},
		{"models", "other-fixture mutex", nil},
	} {
		got, err := MatchTests(Test{Runner: row.runner, Selector: row.selector}, ran)
		if err != nil || !slices.Equal(outcomes(got), row.want) {
			t.Errorf("MatchTests(%q, %q) = %q, %v (ErrSelector: %t); want %q, nil", row.runner, row.selector, outcomes(got), err, errors.Is(err, ErrSelector), row.want)
		}
	}
}

func TestParseModelSelector(t *testing.T) {
	t.Parallel()
	if id, name, err := ParseModelSelector("lock-fixture2 _goAgrees_2"); id != "lock-fixture2" || name != "_goAgrees_2" || err != nil {
		t.Errorf("ParseModelSelector = %q, %q, %v; want lock-fixture2, _goAgrees_2, nil", id, name, err)
	}
	for _, selector := range []string{"", "fixture", "fixture  mutex", "fixture\tmutex", " fixture mutex", "fixture mutex ", "fixture mutex\n", "Fixture mutex", "lock--fixture mutex", "lock_fixture mutex", "fixture 2mutex", "fixture both-entered", "fixture mutex/sub"} {
		if _, _, err := ParseModelSelector(selector); !errors.Is(err, ErrSelector) {
			t.Errorf("ParseModelSelector(%q) = %v; want ErrSelector", selector, err)
		}
		if got, err := MatchTests(Test{Runner: "models", Selector: selector}, nil); got != nil || !errors.Is(err, ErrSelector) {
			t.Errorf("MatchTests(%q) = %+v, %v; want nil, ErrSelector", selector, got, err)
		}
	}
}

func TestModelCodeFindsOnlyTheNamedProperty(t *testing.T) {
	t.Parallel()
	code := RunnerCode{"models": &ModelCode{Dir: "testdata/models/repo"}, "go": citationCode}
	for _, row := range []struct {
		runner, selector string
		want             int
	}{
		{"models", "fixture mutex", 1},
		{"models", "fixture lockAgrees", 1},
		{"models", "fixture otherProperty", 0},
		{"models", "another-model mutex", 0},
		{"models", "missing-model mutex", 0},
		{"go", "example.com/citations/a TestA", 1},
	} {
		if got, err := code.Find(Test{Runner: row.runner, Selector: row.selector}); got != row.want || err != nil {
			t.Errorf("Find(%q, %q) = %d, %v; want %d, nil", row.runner, row.selector, got, err, row.want)
		}
	}
	test := Test{Runner: "models", Selector: "fixture mutex"}
	missing := ModelCode{Dir: t.TempDir()}
	if n, err := missing.Find(test); n != 0 || !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Find without a manifest = %d, %v; want 0, ErrNotExist", n, err)
	}
	if _, err := code.Find(Test{Runner: "other", Selector: test.Selector}); !errors.Is(err, ErrSelector) {
		t.Errorf("Find for another runner = %v; want ErrSelector", err)
	}
}

func TestValidateRefusesAMalformedModelsSelector(t *testing.T) {
	t.Parallel()
	tree := parseDir(t, "testdata/trees/program-check-test-part")
	tree.Checks[0].Test = &Test{Runner: "models", Selector: "fixture mutex", Job: "formal-models"}
	if got := Validate(tree, Options{}); len(got) != 0 {
		t.Fatalf("Validate with a models selector: %+v; want no problems", got)
	}
	tree.Checks[0].Test.Selector = "fixture  mutex"
	code := &ModelCode{Dir: t.TempDir()}
	if got := Validate(tree, Options{ModelCode: code}); len(got) != 1 || got[0].Rule != "bad-selector" {
		t.Errorf("Validate with a malformed models selector: %+v; want bad-selector", got)
	}
	if code.readErr != nil {
		t.Errorf("Validate read the manifest for a malformed selector: %v", code.readErr)
	}
}

func TestValidateDoesNotLookUpModelPropertiesForNonProgramChecks(t *testing.T) {
	t.Parallel()
	tree := parseDir(t, "testdata/trees/program-check-test-part")
	// Parse can keep a test part while reporting that the schema refuses it.
	tree.Checks[0].Procedure = ProcedureAgent
	tree.Checks[0].Test = &Test{Runner: "models", Selector: "fixture absent", Job: "formal-models"}
	code := &ModelCode{Dir: t.TempDir()}
	if got := Validate(tree, Options{ModelCode: code}); len(got) != 0 {
		t.Fatalf("Validate with a model selector on an agent check: %+v; want no lookup problem", got)
	}
	if code.readErr != nil {
		t.Errorf("Validate read the manifest for an agent check: %v", code.readErr)
	}
}
