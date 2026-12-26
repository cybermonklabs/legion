package main

import (
	"errors"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"
)

var documentedID = regexp.MustCompile(`\b(?:decide|record|gate):[0-9]+:[0-9]+:[a-z0-9-]+\b`)

func mutateRoot(t *testing.T) string {
	t.Helper()
	root, err := findRoot(rootMarkers...)
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func everyMutant(t *testing.T, root string) []Mutant {
	t.Helper()
	var all []Mutant
	for _, targets := range [][]Target{DecisionTargets, HarnessTargets} {
		mutants, err := Mutants(root, targets)
		if err != nil {
			t.Fatal(err)
		}
		if len(mutants) == 0 {
			t.Fatalf("the mutator makes no mutant of %+v", targets)
		}
		all = append(all, mutants...)
	}
	return all
}

// TestEachMutantChangesOneSpanAndStillParses holds every mutant of the real decision and the real
// harness to what its id says it does: the mutated source differs from the original at the span
// the mutant names and nowhere else, and it still parses.
func TestEachMutantChangesOneSpanAndStillParses(t *testing.T) {
	t.Parallel()
	root := mutateRoot(t)
	sources := map[string][]byte{}
	for _, mutant := range everyMutant(t, root) {
		src, held := sources[mutant.File]
		if !held {
			data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(mutant.File)))
			if err != nil {
				t.Fatal(err)
			}
			sources[mutant.File], src = data, data
		}
		mutated := mutant.Apply(src)
		if want := mutant.Start + len(mutant.After) + len(src) - mutant.End; len(mutated) != want {
			t.Errorf("%s makes a file of %d bytes, the span it names makes one of %d", mutant.ID, len(mutated), want)
			continue
		}
		if string(mutated[:mutant.Start]) != string(src[:mutant.Start]) {
			t.Errorf("%s changes the file before the position it names", mutant.ID)
		}
		if string(mutated[mutant.Start+len(mutant.After):]) != string(src[mutant.End:]) {
			t.Errorf("%s changes the file after the span it names", mutant.ID)
		}
		if _, err := parser.ParseFile(token.NewFileSet(), mutant.File, mutated, parser.SkipObjectResolution); err != nil {
			t.Errorf("%s does not parse: %v", mutant.ID, err)
		}
	}
}

// TestTheDocumentsNameMutantsTheMutatorMakes holds CONTROLS.md and EQUIVALENT.md to the mutants
// the mutator makes now, so a renamed line or a moved function fails here instead of leaving a
// document naming a mutant that no longer exists.
func TestTheDocumentsNameMutantsTheMutatorMakes(t *testing.T) {
	t.Parallel()
	root := mutateRoot(t)
	made := map[string]bool{}
	for _, mutant := range everyMutant(t, root) {
		made[mutant.ID] = true
	}
	for _, document := range []struct {
		name  string
		least int
	}{{name: "CONTROLS.md", least: 4}, {name: "EQUIVALENT.md"}} {
		data, err := os.ReadFile(filepath.Join(root, "reuse", "mutate", document.name))
		if err != nil {
			t.Fatal(err)
		}
		named := slices.Compact(slices.Sorted(slices.Values(documentedID.FindAllString(string(data), -1))))
		for _, id := range named {
			if !made[id] {
				t.Errorf("%s names %s, which the mutator does not make now", document.name, id)
			}
		}
		if len(named) < document.least {
			t.Errorf("%s names %d mutants, the check it answers names %d controls", document.name, len(named), document.least)
		}
	}
}

// TestARefusedMutantIsReadByAnyPathToIt holds the verdict of a failed build to the file the build
// names, however the compiler spelled its path. Go prints a path relative to the directory it built
// in when that is the shorter one, and a refused mutant read as one nothing could judge enters the
// denominator of the score.
func TestARefusedMutantIsReadByAnyPathToIt(t *testing.T) {
	t.Parallel()
	dir, root := t.TempDir(), t.TempDir()
	mutated, other := filepath.Join(dir, "decide.go"), filepath.Join(dir, "record.go")
	for _, path := range []string{mutated, other} {
		if err := os.WriteFile(path, []byte("package reuse\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	relative, err := filepath.Rel(root, mutated)
	if err != nil {
		t.Fatal(err)
	}
	const header = "# github.com/sjawhar/legion/tools/reuse\n"
	for name, failure := range map[string]struct{ out, state string }{
		"the mutant by an absolute path": {out: header + mutated + ":24:1: missing return\n", state: stateNoCompile},
		"the mutant by a relative path":  {out: header + relative + ":24:1: missing return\n", state: stateNoCompile},
		"another file of the build":      {out: header + other + ":3:1: undefined: x\n", state: stateUnresolved},
		"no file at all":                 {out: "go: go.mod file not found in the current directory\n", state: stateUnresolved},
	} {
		if got := failedBuild(failure.out, errors.New("exit status 1"), mutated, root); got.state != failure.state {
			t.Errorf("a failed build that names %s is %q, want %q", name, got.state, failure.state)
		}
	}
}
