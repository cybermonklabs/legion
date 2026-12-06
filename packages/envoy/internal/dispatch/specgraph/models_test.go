package specgraph

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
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
}

// modelChecks is the tree of testdata/trees/program-check-test-part with checks in the place of
// its one check: each a copy of it with its own id, procedure and test part.
func modelChecks(t *testing.T, checks ...Check) Tree {
	t.Helper()
	tree := parseDir(t, "testdata/trees/program-check-test-part")
	base := tree.Checks[0]
	tree.Checks = nil
	for _, c := range checks {
		check := base
		check.ID, check.Procedure, check.Test = c.ID, c.Procedure, c.Test
		tree.Checks = append(tree.Checks, check)
	}
	return tree
}

func modelCheck(id string, procedure Procedure, runner, selector string) Check {
	return Check{ID: id, Procedure: procedure, Test: &Test{Runner: runner, Selector: selector, Job: "formal-models"}}
}

// Each property of the manifest of a repository's standard layout needs a program check whose
// models selector names it. testdata/models/repo's manifest lists fixture mutex and lockAgrees and
// another-model otherProperty: with no program check whose models selector is "fixture
// lockAgrees", Validate gives one problem, at line 10 of the manifest, which lists lockAgrees, by
// the manifest's path from the spec directory. A go check, a malformed models selector or a check
// that no program runs names no property.
func TestValidateRefusesAManifestPropertyThatNoProgramCheckNames(t *testing.T) {
	t.Parallel()
	at := parseDir(t, "testdata/trees/program-check-test-part").Checks[0].Pos
	mutex := modelCheck("mutex-check", ProcedureProgram, "models", "fixture mutex")
	other := modelCheck("other-check", ProcedureProgram, "models", "another-model otherProperty")
	lockAgrees := Problem{Pos: Position{File: "../../tests/models/manifest.json", Line: 10}, Node: "-", Rule: "unchecked-model-property",
		Detail: fmt.Sprintf(ruleKinds[ruleUncheckedModelProperty], "fixture lockAgrees")}
	badSelector := func(runner, form string) Problem {
		return Problem{Pos: at, Node: "lock-check", Rule: "bad-selector", Detail: fmt.Sprintf(ruleKinds[ruleBadSelector], runner, form)}
	}
	for _, row := range []struct {
		name string
		lock Check
		want []Problem
	}{
		{"a models check names it", modelCheck("lock-check", ProcedureProgram, "models", "fixture lockAgrees"), nil},
		{"another property is named in its place", modelCheck("lock-check", ProcedureProgram, "models", "fixture mutex"), []Problem{lockAgrees}},
		{"a go check", modelCheck("lock-check", ProcedureProgram, "go", "fixture lockAgrees"),
			[]Problem{lockAgrees, badSelector("go", "<import path> <TopLevelTestName>")}},
		{"a malformed models selector", modelCheck("lock-check", ProcedureProgram, "models", "fixture  lockAgrees"),
			[]Problem{lockAgrees, badSelector("models", "<model id> <property>")}},
		{"a check that no program runs", modelCheck("lock-check", ProcedureAgent, "models", "fixture lockAgrees"), []Problem{lockAgrees}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			code := &ModelCode{Dir: "testdata/models/repo"}
			got := Validate(modelChecks(t, mutex, row.lock, other), Options{ModelCode: code, ModelManifest: code})
			if !reflect.DeepEqual(got, row.want) {
				t.Errorf("Validate:\n got %+v\nwant %+v", got, row.want)
			}
		})
	}
}

// Validate judges no property of a manifest that Options does not give, as Dispatch's importer
// gives none, and none of a repository with no manifest, which has no models.
func TestValidateJudgesNoPropertyWithoutAManifest(t *testing.T) {
	t.Parallel()
	tree := modelChecks(t, modelCheck("mutex-check", ProcedureProgram, "models", "fixture mutex"))
	if got := Validate(tree, Options{ModelCode: &ModelCode{Dir: "testdata/models/repo"}}); len(got) != 0 {
		t.Errorf("Validate with no ModelManifest: %+v; want no problems", got)
	}
	none := &ModelCode{Dir: t.TempDir()}
	if got := Validate(parseDir(t, "testdata/trees/program-check-test-part"), Options{ModelCode: none, ModelManifest: none}); len(got) != 0 {
		t.Errorf("Validate of a repository with no manifest: %+v; want no problems", got)
	}
}

// A manifest that exists and cannot be read is one fault, so one model-manifest problem: at the
// first models check whose lookup fails, however many checks look it up, or at the manifest when
// no check does, and no problem of a property it lists.
func TestValidateGivesOneProblemForAManifestItCannotRead(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, ModelManifestPath)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"models": [`), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name string
		tree Tree
		at   Position
		node string
	}{
		{"two checks look it up", modelChecks(t, modelCheck("mutex-check", ProcedureProgram, "models", "fixture mutex"),
			modelCheck("lock-check", ProcedureProgram, "models", "fixture lockAgrees")), Position{File: "spec.yaml", Line: 7}, "mutex-check"},
		{"no check looks it up", parseDir(t, "testdata/trees/program-check-test-part"), Position{File: "../../tests/models/manifest.json", Line: 1}, "-"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			code := &ModelCode{Dir: dir}
			got := Validate(row.tree, Options{ModelCode: code, ModelManifest: code})
			if len(got) != 1 || got[0].Rule != "model-manifest" || got[0].Pos != row.at || got[0].Node != row.node {
				t.Errorf("Validate: %+v; want one model-manifest problem of %s at %+v", got, row.node, row.at)
			}
		})
	}
}
