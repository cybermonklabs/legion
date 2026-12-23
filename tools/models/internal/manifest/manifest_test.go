package manifest

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/internal/testcheckout"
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
			"deep": fields{"simulate": fields{"samples": 1, "steps": 1, "timeout": "1m"}, "exhaustive": fields{"workers": 1, "heap": "1G"}},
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
func (f *fixture) prop(i int) fields        { return f.model["properties"].([]fields)[i] }
func (f *fixture) fault() fields            { return f.model["faults"].([]fields)[0] }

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

func (f *fixture) declareTemporal() {
	f.write(fixtureMain, strings.TrimSuffix(fixtureSource, "}\n")+"  temporal live = always(mutex)\n}\n")
	addProperty(f.model, fields{"name": "live", "kind": "hold", "temporal": true})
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

// A view is a definition of the module TLC checks: the exhaustive stage's own module and main file.
func TestViewMustBeDeclared(t *testing.T) {
	f := newFixture(t)
	bounds := f.depth("ci")["exhaustive"].(fields)
	bounds["view"] = "SymView"
	f.refused("depths.ci.exhaustive.view", "fixture declares no SymView")
	f.write(fixtureDir+"/override.qnt", strings.TrimSuffix(fixtureSource, "}\n")+"  val SymView = 0\n}\n")
	bounds["main"] = "override.qnt"
	f.valid(1)
	if got := f.load().Models()[0].Depths["ci"].Exhaustive.View; got != "SymView" {
		t.Fatalf("view %q, want SymView", got)
	}
	delete(bounds, "main")
	f.write(fixtureMain, strings.TrimSuffix(fixtureSource, "}\n")+"  temporal SymView = always(mutex)\n}\n")
	f.refused("depths.ci.exhaustive.view", "SymView is temporal")
	for _, value := range []any{"", "Sym View", 1, nil} {
		bounds["view"] = value
		f.refused("depths.ci.exhaustive.view", "expected a Quint definition name")
	}
}

// A depth that checks a temporal property in TLC takes no view.
func TestViewRefusedWithTemporal(t *testing.T) {
	f := newFixture(t)
	f.write(fixtureMain, strings.TrimSuffix(fixtureSource, "}\n")+"  val SymView = 0\n  temporal live = always(mutex)\n}\n")
	addProperty(f.model, fields{"name": "live", "kind": "hold", "temporal": true, "depths": []string{"ci"}})
	f.depth("deep")["exhaustive"].(fields)["view"] = "SymView"
	f.valid(1)
	f.prop(2)["depths"] = []string{"ci", "deep"}
	f.refused("depths.deep.exhaustive.view", "properties[2] (live) is temporal")
}

func TestRepositoryManifest(t *testing.T) {
	root := repositoryRoot(t)
	if _, err := Load(t.Context(), root); err != nil {
		t.Fatal(err)
	}
}

// TestMain runs the tests in the checkout's directory of this package, as go test does. Under Bazel
// the test starts in its runfiles tree, whose files are links into the checkout, which the
// manifest's checks refuse as no regular file; this file's link resolves to the checkout's copy.
func TestMain(m *testing.M) {
	testcheckout.Main(m, "manifest_test.go")
}

// repositoryRoot is the repository Root finds from this package's directory of the checkout, the
// directory the tests run in (TestMain).
func repositoryRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	root, err := Root(dir)
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func TestCIPartsRequireEachWitnessAndFaultOnce(t *testing.T) {
	f := newFixture(t)
	ci := f.depth("ci")
	delete(ci, "exhaustive")
	ci["simulate"].(fields)["samples"] = 10000
	legs := []fields{
		{"name": "scripted", "part": "scripted"},
		{"name": "hold-one", "part": "hold"},
		{"name": "hold-two", "part": "hold"},
		{"name": "witness-one", "part": "witness", "members": []string{"bothEntered"}},
		{"name": "witness-two", "part": "witness"},
		{"name": "controls", "part": "faults", "members": []string{"no-guard"}},
	}
	ci["legs"] = legs
	f.valid(1)
	delete(legs[3], "members")
	f.refused("depths.ci.legs", "no witness part requires bothEntered")
	legs[3]["members"] = []string{"bothEntered"}
	legs[4]["members"] = []string{"bothEntered"}
	f.refused("depths.ci.legs[4].members", "bothEntered is already assigned")
	delete(legs[4], "members")
	ci["legs"] = legs[:5]
	f.refused("depths.ci.legs", "no fault part checks no-guard")
	ci["legs"] = legs
	ci["simulate"].(fields)["seed"] = "18446744073709551615"
	f.refused("depths.ci.legs", "sample shard seed would overflow uint64")
}
