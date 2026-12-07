package specgraph

import (
	"errors"
	"os"
	"slices"
	"testing"
)

func TestTheModelsRunnerTakesItsSelectorBesideGo(t *testing.T) {
	t.Parallel()
	// testdata/models/report.jsonl is a report in go test -json form with one test for each
	// property of the fixture model, in package models:fixture.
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
	for selector, want := range map[string][2]string{
		"lock-fixture2 _goAgrees_2":  {"lock-fixture2", "_goAgrees_2"},
		"fixture fixture-typecheck":  {"fixture", "fixture-typecheck"},
		"fixture both-entered":       {"fixture", "both-entered"},
		"fixture fixture-simulate-2": {"fixture", "fixture-simulate-2"},
	} {
		if id, name, err := ParseModelSelector(selector); id != want[0] || name != want[1] || err != nil {
			t.Errorf("ParseModelSelector(%q) = %q, %q, %v; want %q, %q, nil", selector, id, name, err, want[0], want[1])
		}
	}
	for _, selector := range []string{"", "fixture", "fixture  mutex", "fixture\tmutex", " fixture mutex", "fixture mutex ", "fixture mutex\n", "Fixture mutex", "Fixture x", "lock--fixture mutex", "lock_fixture mutex", "fixture 2mutex", "fixture -x", "fixture a b", "fixture mutex/sub"} {
		if _, _, err := ParseModelSelector(selector); !errors.Is(err, ErrSelector) {
			t.Errorf("ParseModelSelector(%q) = %v; want ErrSelector", selector, err)
		}
		if got, err := MatchTests(Test{Runner: "models", Selector: selector}, nil); got != nil || !errors.Is(err, ErrSelector) {
			t.Errorf("MatchTests(%q) = %+v, %v; want nil, ErrSelector", selector, got, err)
		}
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
	if got := Validate(tree, Options{}); len(got) != 1 || got[0].Rule != "bad-selector" {
		t.Errorf("Validate with a malformed models selector: %+v; want bad-selector", got)
	}
}
