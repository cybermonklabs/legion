package manifest

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fields = map[string]any

const fixtureDir = "tests/models/fixture"
const fixturePatch = fixtureDir + "/faults/guard.patch"
const fixtureMain = fixtureDir + "/fixture.qnt"
const fixtureSource = "module fixture {\n  invariant mutex = true\n  val bothEntered = false\n}\n"

type fixture struct {
	t           *testing.T
	root        string
	model, data fields
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, root: t.TempDir(), model: fields{
		"id": "fixture", "kind": "quint", "dir": fixtureDir, "code": []any{}, "protocol": "This fixture models a lock.", "owner": "DEMO-1",
		"quint":      fields{"main": "fixture.qnt", "module": "fixture", "tests": []any{}},
		"properties": []fields{{"name": "mutex", "kind": "hold"}, {"name": "bothEntered", "kind": "witness"}},
		"faults":     []fields{{"name": "no-guard", "patch": fixturePatch, "violates": "mutex"}}, "inputs": []any{},
		"depths": fields{
			"ci":   fields{"limit": "1m", "simulate": fields{"seed": "0", "samples": 1, "steps": 1}, "exhaustive": fields{"workers": 1, "heap": "1G"}},
			"deep": fields{"simulate": fields{"samples": 1, "steps": 1}, "exhaustive": fields{"workers": 1, "heap": "1G"}},
		},
	}}
	f.data = fields{"schema": 1, "models": []fields{f.model}}
	f.write(fixtureDir+"/README.md", "")
	f.write(fixtureMain, fixtureSource)
	f.write(fixturePatch, "--- a/"+fixtureMain+"\n+++ b/"+fixtureMain+"\n@@ -1,3 +1,3 @@\n module fixture {\n-  invariant mutex = true\n+  invariant mutex = false\n   val bothEntered = false\n")
	return f
}

func (f *fixture) write(path, data string) {
	f.t.Helper()
	full := filepath.Join(f.root, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(data), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) save() {
	f.t.Helper()
	data, err := json.Marshal(f.data)
	if err != nil {
		f.t.Fatal(err)
	}
	f.write(Path, string(data))
}

func (f *fixture) load() Manifest {
	f.t.Helper()
	f.save()
	m, err := Load(f.t.Context(), f.root)
	if err != nil {
		f.t.Fatal(err)
	}
	return m
}

func (f *fixture) valid(count int) {
	f.t.Helper()
	if n := f.load().Len(); n != count {
		f.t.Fatalf("model count = %d, want %d", n, count)
	}
}

func (f *fixture) refused(field, reason string, model ...string) {
	f.t.Helper()
	f.save()
	_, err := Load(f.t.Context(), f.root)
	var refusal *Error
	if !errors.As(err, &refusal) {
		f.t.Fatalf("expected a manifest refusal, got %v", err)
	}
	name := "models[0] (fixture)"
	if len(model) > 0 {
		name = model[0]
	}
	prefix := "manifest: " + name + "." + field + ": "
	if !strings.HasPrefix(err.Error(), prefix) || !strings.Contains(err.Error(), reason) || strings.Contains(err.Error(), "\n") {
		f.t.Fatalf("got %q, want prefix %q and reason %q", err, prefix, reason)
	}
}

func TestMissingDirectoryNamesDir(t *testing.T) {
	f := newFixture(t)
	f.model["dir"] = "tests/models/missing"
	f.refused("dir", "does not exist")
}

func (f *fixture) add(m fields)             { f.data["models"] = append(f.data["models"].([]fields), m) }
func depth(m fields, name string) fields    { return m["depths"].(fields)[name].(fields) }
func (f *fixture) depth(name string) fields { return depth(f.model, name) }

func addProperty(m fields, p fields) { m["properties"] = append(m["properties"].([]fields), p) }
func addComparison(m fields, name, test string) {
	addProperty(m, fields{"name": name, "kind": "hold", "go_test": test})
}

func (f *fixture) addLean() fields {
	f.write(fixtureDir+"/Proofs.lean", "theorem verified : True := by trivial\n")
	lean := fields{"id": "lean", "kind": "lean", "dir": fixtureDir, "code": []any{}, "protocol": "This model proves a trivial theorem.", "owner": "DEMO-1",
		"lean":       fields{"exe": "proof", "proofs": "Proofs.lean", "axioms_script": fixtureMain, "exe_env": "PROOF"},
		"properties": []fields{{"name": "verified", "kind": "hold", "theorem": "Proofs.verified"}}, "faults": []fields{}, "inputs": []fields{},
		"depths": fields{"ci": fields{"limit": "1m"}, "deep": fields{}}}
	f.add(lean)
	return lean
}

func (f *fixture) addGo(m fields, name string) fields {
	f.write(fixtureDir+"/go.mod", "module example.com/fixture\n")
	test := fields{"name": name, "module": fixtureDir, "package": ".", "run": "^TestReplay$"}
	tests, _ := m["go_tests"].([]fields)
	m["go_tests"] = append(tests, test)
	return test
}

func TestSimulateTimeoutMustBeAPositiveDuration(t *testing.T) {
	f := newFixture(t)
	f.depth("deep")["simulate"].(fields)["timeout"] = "30m"
	depths := f.load().Models()[0].Depths
	if got := depths["deep"].Simulate.SimulateTimeout; got != 30*time.Minute {
		t.Fatalf("deep simulate timeout = %s, want 30m", got)
	}
	if got := depths["ci"].Simulate.SimulateTimeout; got != 0 {
		t.Fatalf("ci simulate timeout = %s, want none", got)
	}
	for _, value := range []any{"tomorrow", "0s", "-1m", "9223372036854775808ns", 1800, nil} {
		f.depth("deep")["simulate"].(fields)["timeout"] = value
		f.refused("depths.deep.simulate.timeout", "expected a positive Go duration")
	}
}

func TestAGoTestBinaryIsTheNameOfAnEnvironmentVariable(t *testing.T) {
	f := newFixture(t)
	test := f.addGo(f.model, "replay")
	addComparison(f.model, "goAgrees", "replay")
	test["binary"] = "MODELS_FIXTURE_REPLAY_TEST"
	if got := f.load().Models()[0].GoTests[0].Binary; got != "MODELS_FIXTURE_REPLAY_TEST" {
		t.Fatalf("binary = %q, want the variable's name", got)
	}
	for _, value := range []any{"", "1REPLAY", "REPLAY-TEST", "REPLAY TEST", "$REPLAY", "/bin/replay.test", 7, true, nil} {
		test["binary"] = value
		f.refused("go_tests[0].binary", "expected an environment variable name")
	}
}

func TestAGoFuzzTargetNamesNoPrebuiltBinary(t *testing.T) {
	f := newFixture(t)
	lean := f.addLean()
	test := f.addGo(lean, "compare")
	addComparison(lean, "agrees", "compare")
	test["fuzz"], test["binary"] = "FuzzCompare", "MODELS_LEAN_COMPARE_TEST"
	f.refused("go_tests[0].binary", "an entry with fuzz builds its test binary with go test -fuzz, so it cannot name a prebuilt one", "models[1] (lean)")
}

func TestOnlyAFaultOfAGoTestNamesABinaryVariable(t *testing.T) {
	f := newFixture(t)
	f.addGo(f.model, "replay")
	addComparison(f.model, "goAgrees", "replay")
	fault := f.model["faults"].([]fields)[0]
	fault["binary"] = "MODELS_FIXTURE_NO_GUARD"
	f.refused("faults[0].binary", "mutex names no go_test, so the fault runs no Go test binary")
	fault["violates"] = "goAgrees"
	if got := f.load().Models()[0].Faults[0].Binary; got != "MODELS_FIXTURE_NO_GUARD" {
		t.Fatalf("binary = %q, want the variable's name", got)
	}
	for _, value := range []any{"", "1GUARD", "NO-GUARD", "NO GUARD", "$GUARD", "/bin/guard.test", 7, true, nil} {
		fault["binary"] = value
		f.refused("faults[0].binary", "expected an environment variable name")
	}
}

func TestEachFaultBinaryVariableHoldsOnlyItsOwnPatch(t *testing.T) {
	f := newFixture(t)
	test := f.addGo(f.model, "replay")
	addComparison(f.model, "goAgrees", "replay")
	test["binary"] = "MODELS_FIXTURE_REPLAY_TEST"
	first := fields{"name": "no-guard", "patch": fixturePatch, "violates": "goAgrees", "binary": "MODELS_FIXTURE_NO_GUARD"}
	second := fields{"name": "no-guard-again", "patch": fixturePatch, "violates": "goAgrees", "binary": "MODELS_FIXTURE_NO_GUARD_AGAIN"}
	f.model["faults"] = []fields{first, second}
	f.valid(1)
	second["binary"] = first["binary"]
	f.refused("faults[1].binary", "another fault names MODELS_FIXTURE_NO_GUARD, and each fault's binary must be built from its own patch")
	second["binary"] = test["binary"]
	f.refused("faults[1].binary", "a go_tests entry names MODELS_FIXTURE_REPLAY_TEST for its unpatched binary")
}
