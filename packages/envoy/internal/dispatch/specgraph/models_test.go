package specgraph

import (
	"errors"
	"os"
	"slices"
	"testing"
)

func TestTheModelsRunnerTakesItsSelectorBesideGo(t *testing.T) {
	t.Parallel()
	// testdata/models/report.jsonl is a report in go test -json form: package models:fixture, with
	// a test for each property of the fixture model.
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

func TestModelSelectorsFindATestByTheSelectorsShape(t *testing.T) {
	t.Parallel()
	code := RunnerCode{"models": ModelSelectors{}, "go": citationCode}
	for _, row := range []struct{ runner, selector string }{
		{"models", "fixture mutex"},
		{"models", "another-model lockAgrees"},
		{"go", "example.com/citations/a TestA"},
	} {
		if got, err := code.Find(Test{Runner: row.runner, Selector: row.selector}); got != 1 || err != nil {
			t.Errorf("Find(%q, %q) = %d, %v; want 1, nil", row.runner, row.selector, got, err)
		}
	}
	for _, row := range []struct {
		code CodeTests
		test Test
	}{
		{code, Test{Runner: "models", Selector: "fixture  mutex"}},
		{code, Test{Runner: "other", Selector: "fixture mutex"}},
		{ModelSelectors{}, Test{Runner: "go", Selector: "example.com/citations/a TestA"}},
	} {
		if n, err := row.code.Find(row.test); n != 0 || !errors.Is(err, ErrSelector) {
			t.Errorf("Find(%q, %q) = %d, %v; want 0, ErrSelector", row.test.Runner, row.test.Selector, n, err)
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
