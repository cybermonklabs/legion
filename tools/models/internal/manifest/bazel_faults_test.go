package manifest

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func leggedLean(f *fixture) fields {
	lean := f.addLean()
	comparison := f.addGo(lean, "comparison")
	comparison["run"], comparison["tags"] = "^TestComparison$", []any{"leanlink"}
	addComparison(lean, "agrees", "comparison")
	f.write(fixtureDir+"/lean.patch", "--- a/"+fixtureDir+"/Proofs.lean\n+++ b/"+fixtureDir+"/Proofs.lean\n@@ -1 +1 @@\n-theorem verified : True := by trivial\n+theorem verified : True := by sorry\n")
	f.write(fixtureDir+"/go.patch", "--- a/"+fixtureDir+"/go.mod\n+++ b/"+fixtureDir+"/go.mod\n@@ -1 +1 @@\n-module example.com/fixture\n+module example.com/other\n")
	lean["faults"] = []fields{
		{"name": "bad-proof", "patch": fixtureDir + "/lean.patch", "violates": "verified"},
		{"name": "bad-copy", "patch": fixtureDir + "/go.patch", "violates": "agrees"},
	}
	depth(lean, "ci")["legs"] = []fields{
		{"name": "proofs", "stages": []any{"build", "axioms"}},
		{"name": "compare", "stages": []any{"go-tests"}, "go_tests": []any{"comparison"}},
	}
	return lean
}

func listed(f *fixture, name string, report any) string {
	f.t.Helper()
	data, err := json.Marshal(report)
	if err != nil {
		f.t.Fatal(err)
	}
	path := filepath.Join(f.root, name)
	if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
		f.t.Fatal(err)
	}
	return path
}

func whole(t *testing.T) (Manifest, *fixture) {
	t.Helper()
	f := newFixture(t)
	leggedLean(f)
	return f.load(), f
}

func TestBazelTargetsOfALeanModelMatchItsLegsAndEachKindOfFault(t *testing.T) {
	m, f := whole(t)
	good := fields{"model": "lean", "legs": []any{"compare", "proofs"}, "lean_faults": []any{"bad-proof"}, "go_faults": []any{"bad-copy"}}
	if err := m.CheckBazelFaults([]string{listed(f, "good.json", good)}, true); err != nil {
		t.Fatalf("the model's own targets: %v", err)
	}
	for name, want := range map[string]string{
		"legs":       "its Bazel legs are [compare] and the manifest's are [compare, proofs]",
		"kind":       "its Bazel Lean faults are [bad-copy] and the manifest's are [bad-proof]",
		"extra":      "its Bazel Go faults are [bad-copy, stale] and the manifest's are [bad-copy]",
		"unknown":    `lists the Bazel targets of "absent", a model the manifest does not hold`,
		"incomplete": "divides its ci depth into legs, and no Bazel list names it",
	} {
		report := fields{"model": "lean", "legs": []any{"compare", "proofs"}, "lean_faults": []any{"bad-proof"}, "go_faults": []any{"bad-copy"}}
		switch name {
		case "legs":
			report["legs"] = []any{"compare"}
		case "kind":
			report["lean_faults"], report["go_faults"] = []any{"bad-copy"}, []any{"bad-proof"}
		case "extra":
			report["go_faults"] = []any{"bad-copy", "stale"}
		case "unknown":
			report["model"] = "absent"
		}
		paths := []string{listed(f, name+".json", report)}
		if name == "incomplete" {
			paths = nil
		}
		err := m.CheckBazelFaults(paths, true)
		var refusal *Error
		if !errors.As(err, &refusal) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want a refusal holding %q", name, err, want)
		}
	}
}

func TestTwoBazelListsOfOneModelAreRefusedAndNoneIsAskedOfAModelWithoutLegs(t *testing.T) {
	m, f := whole(t)
	report := fields{"model": "lean", "legs": []any{"compare", "proofs"}, "lean_faults": []any{"bad-proof"}, "go_faults": []any{"bad-copy"}}
	twice := []string{listed(f, "one.json", report), listed(f, "two.json", report)}
	err := m.CheckBazelFaults(twice, true)
	var refusal *Error
	if !errors.As(err, &refusal) || !strings.Contains(err.Error(), `both list the Bazel targets of "lean"`) {
		t.Errorf("two lists of one model: got %v", err)
	}
	if err := m.CheckBazelFaults(nil, false); err != nil {
		t.Errorf("a run that names no list: %v", err)
	}
}
