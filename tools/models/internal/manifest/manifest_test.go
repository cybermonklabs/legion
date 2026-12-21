package manifest

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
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

func textSettings(t *testing.T, m Manifest) fields {
	t.Helper()
	var out bytes.Buffer
	if err := m.List(&out, false); err != nil {
		t.Fatal(err)
	}
	settings := fields{}
	for _, line := range strings.Split(out.String(), "\n") {
		if !strings.HasPrefix(line, "  ") {
			continue
		}
		key, data, _ := strings.Cut(line[2:], ": ")
		var value any
		if err := json.Unmarshal([]byte(data), &value); err != nil {
			t.Fatalf("%s: %v", line, err)
		}
		settings[key] = value
	}
	return settings
}

func TestTextListingShowsPerKindBounds(t *testing.T) {
	f := newFixture(t)
	bounds := f.depth("deep")["exhaustive"].(fields)
	bounds["timeout"] = "1h"
	bounds["timeouts"] = fields{"hold": "2h", "fault": "30s"}
	m := textSettings(t, f.load())
	for _, row := range []struct {
		name string
		want fields
	}{
		{"ci", fields{"hold": "1800s", "violate": "1800s", "temporal": "1800s", "witness": "1800s", "fault": "1800s", "transpile": "1800s"}},
		{"deep", fields{"hold": "2h", "violate": "1h", "temporal": "1h", "witness": "1h", "fault": "30s", "transpile": "1h"}},
	} {
		got := depth(m, row.name)["exhaustive"].(fields)["timeouts"]
		if !reflect.DeepEqual(got, row.want) {
			t.Errorf("%s timeouts=%v, want %v", row.name, got, row.want)
		}
	}
}

func TestTextListingShowsModelMetadataAndDepthFields(t *testing.T) {
	f := newFixture(t)
	f.depth("ci")["seeds"] = []string{"0", "26449"}
	f.depth("ci")["cases"] = 4000
	f.depth("deep")["limit"] = "6m"
	m := textSettings(t, f.load())
	if m["protocol"] != f.model["protocol"] || m["owner"] != f.model["owner"] {
		t.Errorf("metadata: %v", m)
	}
	ci, deep := depth(m, "ci"), depth(m, "deep")
	if ci["limit"] != "1m" || !reflect.DeepEqual(ci["seeds"], []any{"0", "26449"}) || ci["cases"] != float64(4000) || deep["limit"] != "6m" {
		t.Errorf("depths: %v", m["depths"])
	}
}

func TestJSONListingPreservesManifest(t *testing.T) {
	f := newFixture(t)
	m := f.load()
	var out, compact bytes.Buffer
	if err := m.List(&out, true); err != nil {
		t.Fatal(err)
	}
	if err := json.Compact(&compact, out.Bytes()); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(f.root, Path))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(compact.Bytes(), data) {
		t.Fatalf("listing changed manifest: %s", out.String())
	}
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
