package specgraph

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestTheModelsRunnerTakesItsSelectorBesideGo(t *testing.T) {
	t.Parallel()
	// python3 tests/models/models.py run fixture --depth sim --seed 0x51a7 --samples 10000 --steps 12 --report report.jsonl
	// The fixture omits the planted fault's output. Both properties and the package end remain.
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
		{"models", "fixture lockAgrees", nil},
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
	code := RunnerCode{"models": &ModelCode{Dir: "testdata/models/repo"}, "go": citationsRepo()}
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

func TestModelTieIncludesTheModelReadsAndGoClosure(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("testdata/models/repo")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"tests/models/fixture", "pkg/dependency", "data/traces", "faults"} {
		if err := os.MkdirAll(filepath.Join(dir, path), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{"pkg/lock.go", "faults/guard.patch"} {
		if err := os.WriteFile(filepath.Join(dir, path), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	code := ModelCode{Dir: dir}
	test := Test{Runner: "models", Selector: "fixture mutex"}
	var calls []readsCall
	got := code.Tie(test, stubReads(&calls, map[string][]string{"./replay": {"pkg/replay/*", "pkg/go.mod"}}, nil))
	want := []string{"data/traces/**", "faults/guard.patch", "pkg/dependency/**", "pkg/go.mod", "pkg/lock.go", "pkg/replay/*", "tests/models/fixture/**", "tests/models/manifest.json", "tests/models/models.py"}
	if !got.Known || !slices.Equal(got.Paths, want) {
		t.Errorf("Tie = %+v; want known tie %q", got, want)
	}
	if want := []readsCall{{"pkg", []string{"./replay"}, []string{"GOWORK=off"}}}; !reflect.DeepEqual(calls, want) {
		t.Errorf("Go reads were asked %+v; want %+v", calls, want)
	}
	got = code.Tie(test, stubReads(&calls, nil, errors.New("go list failed")))
	if got.Known || len(got.Paths) != 0 || !strings.Contains(got.Why, "go list failed") {
		t.Errorf("Tie when Go reads fail = %+v; want an unknown tie with the cause", got)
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
