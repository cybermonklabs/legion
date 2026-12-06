package runner

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

// selectorsOf is the initializer and step a transpile names, as "<init>/<step>", quint's defaults
// where it names none.
func selectorsOf(c checker.Command) string {
	init, step := manifest.DefaultInit, manifest.DefaultStep
	if i := slices.Index(c.Args, "--init"); i >= 0 && i+1 < len(c.Args) {
		init = c.Args[i+1]
	}
	if i := slices.Index(c.Args, "--step"); i >= 0 && i+1 < len(c.Args) {
		step = c.Args[i+1]
	}
	return init + "/" + step
}

// selectorTranspile answers a transpile with a module that carries the selectors it was given, so
// that a TLC run on it can be traced back to the initializer and step it checks.
func selectorTranspile(c checker.Command) checker.Output {
	module := c.Args[slices.Index(c.Args, "--main")+1]
	return checker.Output{Text: "---- MODULE " + module + " ----\n\\* source: " + selectorsOf(c) + "\n====\n"}
}

// A property's own initializer and step reach its transpile, and a transpile is the translation of
// those selectors alone: an ordinary hold from init, a hold that anyInit breaks in one step, and
// a step that stays clean from the same start each run TLC on the module of their own selectors,
// whichever of them reaches the entry's file first. Each hold's selector group is one combined run.
func TestEachSelectorPairGetsItsOwnTranslationInEitherOrder(t *testing.T) {
	ordinary := manifest.Property{Name: "ordinary", Kind: "hold"}
	induction := manifest.Property{Name: "induction", Kind: "hold", Stage: "exhaustive", Quint: manifest.Invocation{Init: "anyInit"}}
	staying := manifest.Property{Name: "staying", Kind: "hold", Stage: "exhaustive", Quint: manifest.Invocation{Init: "anyInit", Step: "stay"}}
	for _, tc := range []struct {
		name       string
		props      []manifest.Property
		transpiles []string
	}{
		{"ordinary first", []manifest.Property{ordinary, induction, staying}, []string{"init/step", "anyInit/step", "anyInit/stay"}},
		{"induction first", []manifest.Property{induction, staying, ordinary}, []string{"anyInit/step", "anyInit/stay", "init/step"}},
		{"staying first", []manifest.Property{staying, ordinary, induction}, []string{"anyInit/stay", "init/step", "anyInit/step"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m := searchFixture(t)
			m.Properties = tc.props
			var transpiles, runs []string
			s.Capture = func(_ context.Context, c checker.Command) checker.Output {
				if isTranspile(c) {
					transpiles = append(transpiles, selectorsOf(c))
					return selectorTranspile(c)
				}
				source := tlcSourceOf(t, c)
				runs = append(runs, source+" "+tlcCheckOf(t, c))
				if source == "anyInit/step" {
					return checker.Output{Text: tlcBad, Code: 12}
				}
				return checker.Output{Text: tlcOK}
			}
			s.runSearchForTest(t, *m, []string{"exhaustive"})
			if !slices.Equal(transpiles, tc.transpiles) {
				t.Fatalf("transpiles %q, want one per selector pair, in check order %q", transpiles, tc.transpiles)
			}
			want := map[string]string{"ordinary": "init/step q_inv == ordinary", "induction": "anyInit/step q_inv == induction", "staying": "anyInit/stay q_inv == staying"}
			if len(runs) != len(want) {
				t.Fatalf("TLC runs %q, want one per selector group", runs)
			}
			for _, run := range runs {
				name := run[strings.LastIndex(run, " ")+1:]
				if want[name] != run {
					t.Errorf("TLC run %q, want %q", run, want[name])
				}
			}
			rows := map[string]string{}
			for _, row := range s.results.Rows {
				rows[row.Property] = row.Verdict.Status + " " + row.Verdict.Detail
			}
			if rows["ordinary"] != "PASS no violation of ordinary found" || rows["staying"] != "PASS no violation of staying found" ||
				rows["induction"] != "FAIL induction was violated" || len(s.results.Rows) != 3 {
				t.Fatalf("rows %v", rows)
			}
		})
	}
}

// Holds share a combined TLC run only within one selector group, and each group's run has the
// whole hold bound: the reruns after a group's violation share what that group's run left of it,
// and another group's run spends none of it.
func TestHoldRerunsShareWhatTheirOwnGroupsRunLeft(t *testing.T) {
	s, m := searchFixture(t)
	from := func(name string) manifest.Property {
		return manifest.Property{Name: name, Kind: "hold", Stage: "exhaustive", Quint: manifest.Invocation{Init: "anyInit"}}
	}
	m.Properties = []manifest.Property{{Name: "a", Kind: "hold"}, from("c"), {Name: "b", Kind: "hold"}, from("d")}
	m.Depths["ci"].Exhaustive.Timeouts["hold"] = "10s"
	var calls []string
	s.Capture = func(_ context.Context, c checker.Command) checker.Output {
		if isTranspile(c) {
			out := selectorTranspile(c)
			out.Elapsed = new(time.Minute) // Not part of any hold bound.
			return out
		}
		source, op := tlcSourceOf(t, c), tlcCheckOf(t, c)
		calls = append(calls, source+" "+op+" "+c.Timeout.String())
		switch op {
		case "q_inv == a /\\ b":
			return checker.Output{Text: tlcOK, Elapsed: new(7 * time.Second)}
		case "q_inv == c /\\ d", "q_inv == c":
			return checker.Output{Text: tlcBad, Code: 12, Elapsed: new(4 * time.Second)}
		}
		return checker.Output{Text: tlcOK, Elapsed: new(time.Second)}
	}
	s.runSearchForTest(t, *m, []string{"exhaustive"})
	want := []string{"init/step q_inv == a /\\ b 10s", "anyInit/step q_inv == c /\\ d 10s", "anyInit/step q_inv == c 3s", "anyInit/step q_inv == d 3s"}
	if !slices.Equal(calls, want) {
		t.Fatalf("TLC runs %q, want %q", calls, want)
	}
	var rows []string
	for _, row := range s.results.Rows {
		rows = append(rows, row.Property+" "+row.Verdict.Status)
	}
	if !slices.Equal(rows, []string{"a PASS", "c FAIL", "b PASS", "d PASS"}) {
		t.Fatalf("rows %q", rows)
	}
}

// A module that only a property's own Quint call names is copied into the scratch tree, checked
// for types beside the model's main file, and checked in exhaustive: its type error fails its own
// typecheck row, and its property's TLC run reads the transpile of that file and module.
func TestAPropertysOwnEntryIsCopiedTypecheckedAndRun(t *testing.T) {
	s, sm := quintFixture(t)
	m := &sm.Model
	s.java, s.apalache = true, "0.62.4"
	m.Depths["ci"] = manifest.Depth{Exhaustive: &manifest.Search{Workers: "1", Heap: "1G"}}
	file(t, s.Root, "model/checks.qnt", "checks\n")
	m.Properties = append(m.Properties, manifest.Property{Name: "checked", Kind: "hold", Stage: "exhaustive",
		Quint: manifest.Invocation{Main: "checks.qnt", Module: "checks", Init: "checksInit"}})
	var typechecked, transpiled []string
	s.Capture = func(_ context.Context, c checker.Command) checker.Output {
		switch {
		case c.Args[1] == "typecheck":
			source, err := os.ReadFile(c.Args[2])
			if err != nil {
				t.Fatalf("typecheck of a file the tree does not hold: %v", err)
			}
			rel, _ := filepath.Rel(c.Dir, c.Args[2])
			typechecked = append(typechecked, rel)
			result := `{"stage":"typechecking","modules":[{}],"types":{}}`
			if strings.TrimSpace(string(source)) == "checks" {
				result = `{"stage":"typechecking","errors":[{"explanation":"[QNT000] broken","locs":[]}]}`
			}
			if err := os.WriteFile(c.Args[4], []byte(result), 0o600); err != nil {
				t.Fatal(err)
			}
			return checker.Output{}
		case isTranspile(c):
			rel, _ := filepath.Rel(c.Dir, c.Args[len(c.Args)-1])
			transpiled = append(transpiled, rel+" "+c.Args[slices.Index(c.Args, "--main")+1]+" "+selectorsOf(c))
			return transpiledFrom(t, c)
		}
		return checker.Output{Text: tlcOK}
	}
	s.model(t.Context(), selected(*m, "typecheck", "exhaustive"), nil)
	if !slices.Equal(typechecked, []string{"model.qnt", "checks.qnt"}) {
		t.Fatalf("typechecked %q, want the model's main file and the property's own", typechecked)
	}
	if !slices.Equal(transpiled, []string{"model.qnt main init/step", "checks.qnt checks checksInit/step"}) {
		t.Fatalf("transpiled %q", transpiled)
	}
	var rows []string
	for _, row := range s.results.Rows {
		rows = append(rows, row.Verdict.Status+" "+row.Stage+" "+row.Property+" "+row.Bounds)
	}
	if len(rows) != 4 || rows[0] != "PASS typecheck  main=model.qnt" || rows[1] != "FAIL typecheck  main=checks.qnt" ||
		!strings.HasPrefix(rows[3], "PASS exhaustive checked ") || !strings.HasSuffix(rows[3], " main=checks.qnt module=checks init=checksInit step=step") {
		t.Fatalf("rows %q", rows)
	}
	if s.results.Rows[1].Verdict.Status != verdict.Fail {
		t.Fatal(s.results.Rows[1])
	}
}
