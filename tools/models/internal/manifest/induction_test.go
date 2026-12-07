package manifest

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// inductionSource keeps the fixture's first lines, which its fault patches, and adds the actions
// and definitions the proofs of mutex's induction read.
const inductionSource = "module fixture {\n  invariant mutex = true\n  val bothEntered = false\n  var x: int\n" +
	"  action init = all { x' = 0 }\n  action step = all { x' = x + 1 }\n  action indInit = all { x' = 1 }\n" +
	"  action stepUp = all { x' = x + 1 }\n  action stepDown = all { x' = x - 1 }\n" +
	"  val atInit = true\n  val up = true\n  val down = true\n  val implied = true\n  invariant guard = true\n}\n"

// proof is a property that Apalache checks within steps steps from init, or from the stage's
// initializer where init is empty, with step, or the stage's step.
func proof(name, init, step string, steps int) fields {
	call := fields{"backend": "apalache", "steps": steps}
	if init != "" {
		call["init"] = init
	}
	if step != "" {
		call["step"] = step
	}
	return fields{"name": name, "kind": "hold", "stage": "exhaustive", "timeout": "1m", "quint": call}
}

// inductionFixture is the fixture whose hold mutex, with its fault no-guard, names an induction:
// atInit from mutex's initializer, up and down from indInit, each one step, and implied from
// indInit. Properties 2 to 5 are the proofs.
func inductionFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	f.write(fixtureMain, inductionSource)
	f.prop(0)["induction"] = fields{"init": "atInit", "steps": []any{"up", "down"}, "implies": "implied"}
	addProperty(f.model, proof("atInit", "", "", 0))
	addProperty(f.model, proof("up", "indInit", "stepUp", 1))
	addProperty(f.model, proof("down", "indInit", "stepDown", 1))
	addProperty(f.model, proof("implied", "indInit", "", 0))
	return f
}

func induction0(f *fixture) fields { return f.prop(0)["induction"].(fields) }

func TestAHoldNamesItsInductionProofs(t *testing.T) {
	f := inductionFixture(t)
	m := f.load().Models()[0]
	in := m.Properties[0].Induction
	if in == nil || in.Init != "atInit" || !slices.Equal(in.Steps, []string{"up", "down"}) || in.Implies != "implied" ||
		!slices.Equal(in.Proofs(), []string{"atInit", "up", "down", "implied"}) {
		t.Fatalf("induction %+v", in)
	}
	for _, p := range m.Properties[1:] {
		if p.Induction != nil {
			t.Fatalf("%s has an induction it does not name", p.Name)
		}
	}
}

// Only a non-temporal Quint hold that TLC checks in exhaustive has a TLC search for induction
// proofs to replace.
func TestInductionNeedsAHoldThatTLCChecks(t *testing.T) {
	t.Run("temporal", func(t *testing.T) {
		f := inductionFixture(t)
		f.write(fixtureMain, strings.TrimSuffix(inductionSource, "}\n")+"  temporal live = always(mutex)\n}\n")
		addProperty(f.model, fields{"name": "live", "kind": "hold", "temporal": true, "induction": induction0(f)})
		f.refused("properties[6].induction", "a temporal property has no invariant for induction proofs to prove")
	})
	t.Run("Go", func(t *testing.T) {
		f := inductionFixture(t)
		f.addGo(f.model, "replay")
		addComparison(f.model, "agrees", "replay")
		f.prop(6)["induction"] = induction0(f)
		f.refused("properties[6].induction", "only a Quint definition has induction proofs")
	})
	t.Run("witness", func(t *testing.T) {
		f := inductionFixture(t)
		f.prop(1)["induction"] = induction0(f)
		f.refused("properties[1].induction", "only a hold has induction proofs: a witness property has no invariant to prove")
	})
	t.Run("Apalache", func(t *testing.T) {
		f := inductionFixture(t)
		f.prop(5)["induction"] = fields{"init": "atInit", "steps": []any{"up"}, "implies": "down"}
		f.refused("properties[5].induction", "Apalache checks this property itself, so it has no TLC search for induction proofs to replace")
	})
	t.Run("simulate", func(t *testing.T) {
		f := inductionFixture(t)
		f.prop(0)["stage"] = "simulate"
		f.refused("properties[0].induction", "a property checked only in simulate has no TLC search for induction proofs to replace")
	})
	t.Run("no exhaustive depth", func(t *testing.T) {
		f := inductionFixture(t)
		f.prop(0)["depths"] = []any{"ci"}
		for i := 2; i <= 5; i++ {
			f.prop(i)["depths"] = []any{"deep"}
		}
		delete(f.depth("ci"), "exhaustive")
		f.refused("properties[0].induction", "no depth that checks this property runs it in TLC, so its induction proofs replace no search")
	})
	t.Run("empty steps", func(t *testing.T) {
		f := inductionFixture(t)
		induction0(f)["steps"] = []any{}
		f.refused("properties[0].induction.steps", "expected a non-empty array of step proofs")
	})
}

// Each part names another property of the model, once, with no induction of its own.
func TestInductionProofsAreOtherPropertiesNamedOnce(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		f := inductionFixture(t)
		induction0(f)["steps"] = []any{"up", "sideways"}
		f.refused("properties[0].induction.steps[1]", "names no property of this model")
	})
	t.Run("itself", func(t *testing.T) {
		f := inductionFixture(t)
		induction0(f)["implies"] = "mutex"
		f.refused("properties[0].induction.implies", "names mutex itself: a proof is another property")
	})
	t.Run("repeated", func(t *testing.T) {
		f := inductionFixture(t)
		induction0(f)["steps"] = []any{"up", "up"}
		f.refused("properties[0].induction.steps[1]", "names up again: each part of an induction is a proof of its own")
	})
	t.Run("an induction of its own", func(t *testing.T) {
		f := inductionFixture(t)
		addProperty(f.model, fields{"name": "guard", "kind": "hold", "induction": fields{"init": "atInit", "steps": []any{"up"}, "implies": "implied"}})
		induction0(f)["implies"] = "guard"
		f.refused("properties[0].induction.implies", "guard has induction proofs of its own; a proof is checked by Apalache, not by another induction")
	})
}

// Each part is a non-temporal hold that Apalache checks in exhaustive.
func TestInductionProofsAreApalacheHolds(t *testing.T) {
	for _, tc := range []struct {
		name  string
		proof fields
	}{
		{"a TLC hold", fields{"name": "guard", "kind": "hold"}},
		{"a violate", fields{"name": "guard", "kind": "violate", "stage": "exhaustive", "timeout": "1m", "quint": fields{"backend": "apalache", "steps": 0}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := inductionFixture(t)
			addProperty(f.model, tc.proof)
			induction0(f)["implies"] = "guard"
			f.refused("properties[0].induction.implies", "guard must be a non-temporal hold with stage exhaustive and quint.backend apalache")
		})
	}
}

// The init proof and the implication check initial states alone, and a step proof one step.
func TestInductionProofsHaveTheirPartsStepBound(t *testing.T) {
	t.Run("init", func(t *testing.T) {
		f := inductionFixture(t)
		f.prop(2)["quint"].(fields)["steps"] = 1
		f.refused("properties[0].induction.init", "atInit checks the initial states alone, so it needs quint.steps 0, not 1")
	})
	t.Run("implies", func(t *testing.T) {
		f := inductionFixture(t)
		f.prop(5)["quint"].(fields)["steps"] = 2
		f.refused("properties[0].induction.implies", "implied checks the initial states alone, so it needs quint.steps 0, not 2")
	})
	t.Run("step", func(t *testing.T) {
		f := inductionFixture(t)
		f.prop(4)["quint"].(fields)["steps"] = 0
		f.refused("properties[0].induction.steps[1]", "down checks one step, so it needs quint.steps 1, not 0")
	})
}

// At each depth that checks the hold in exhaustive, the proofs are of the hold's own instance:
// the depth checks each, each reads the hold's main file and module, the init proof starts where
// the hold does, the steps and the implication from one initializer, and no two steps take one
// action. No input family checks the hold there.
func TestInductionProofsAreOfTheHoldsInstanceAtEachDepth(t *testing.T) {
	t.Run("a depth without the proof", func(t *testing.T) {
		f := inductionFixture(t)
		f.prop(4)["depths"] = []any{"ci"}
		f.refused("properties[0].induction.steps[1]", "deep checks mutex in exhaustive but not its proof down")
	})
	t.Run("another instance", func(t *testing.T) {
		f := inductionFixture(t)
		f.write(fixtureDir+"/other.qnt", strings.Replace(inductionSource, "module fixture", "module other", 1))
		f.prop(3)["quint"].(fields)["main"] = "other.qnt"
		f.prop(3)["quint"].(fields)["module"] = "other"
		f.refused("properties[0].induction.steps[0]", "up reads other.qnt module other at ci, but mutex reads fixture.qnt module fixture: a proof is of the hold's own instance")
	})
	t.Run("another start", func(t *testing.T) {
		f := inductionFixture(t)
		f.prop(2)["quint"].(fields)["init"] = "indInit"
		f.refused("properties[0].induction.init", "the init proof atInit starts from indInit at ci, but mutex starts from init")
	})
	t.Run("steps from two starts", func(t *testing.T) {
		f := inductionFixture(t)
		f.prop(4)["quint"].(fields)["init"] = "init"
		f.refused("properties[0].induction.steps[1]", "the step proofs up and down start from indInit and init at ci: the steps preserve one invariant from one initializer")
	})
	t.Run("an implication from another start", func(t *testing.T) {
		f := inductionFixture(t)
		delete(f.prop(5)["quint"].(fields), "init")
		f.refused("properties[0].induction.implies", "the implication implied starts from init at ci, but the step proofs start from indInit")
	})
	t.Run("one step twice", func(t *testing.T) {
		f := inductionFixture(t)
		f.prop(4)["quint"].(fields)["step"] = "stepUp"
		f.refused("properties[0].induction.steps[1]", "the step proofs up and down both take the step stepUp at ci")
	})
	t.Run("an input family", func(t *testing.T) {
		f := inductionFixture(t)
		f.model["inputs"] = []fields{familyInput()}
		f.refused("properties[0].induction", "depths.deep runs the input family approved, whose TLC shard checks mutex itself, as it checks every hold that names no Quint call")
	})
}

// A hold's row runs the proofs its induction names, before its faults, and no other row runs
// them: a proof forms no row of its own, so it runs once in the row's Job, also where two holds of
// the row name it. A proof's own fault runs in that row too. The hold's row runs no TLC search of
// a hold with induction: its bound counts the proofs at their timeouts and the holds' faults.
func TestAnInductionHoldsRowRunsItsProofsAndNoOtherRowDoes(t *testing.T) {
	f := inductionFixture(t)
	addProperty(f.model, fields{"name": "guard", "kind": "hold", "induction": fields{"init": "atInit", "steps": []any{"up", "down"}, "implies": "implied"}})
	f.write(loosePatch, "--- a/"+fixtureMain+"\n+++ b/"+fixtureMain+"\n@@ -10,3 +10,3 @@\n   val atInit = true\n-  val up = true\n+  val up = false\n   val down = true\n")
	f.model["faults"] = append(f.model["faults"].([]fields), fields{"name": "loose", "patch": loosePatch, "violates": "up"})
	f.depth("deep")["exhaustive"].(fields)["timeouts"] = fields{"hold": "1m", "witness": "3m", "fault": "4m", "transpile": "10s"}
	m := f.load().Models()[0]
	proofs := []string{"atInit", "up", "down", "implied"}
	checkRows(t, m.Rows("deep"), []rowWant{
		// No hold run: four proofs at 1m, the fault of mutex at 4m with its tree's transpile, and
		// the fault of up at up's timeout.
		{"holds:fixture.qnt:fixture", []string{"mutex", "atInit", "up", "down", "implied", "guard"}, []string{"no-guard", "loose"},
			[]string{"mutex", "atInit", "up", "down", "implied", "guard"}, nil, "1G", 4*time.Minute + 4*time.Minute + 10*time.Second + time.Minute, true},
		{"bothEntered", []string{"bothEntered"}, nil, []string{"bothEntered"}, nil, "1G", 3*time.Minute + 10*time.Second, true},
	})
	for _, name := range proofs {
		var in []string
		for _, r := range m.Rows("deep") {
			if r.Name == name {
				t.Errorf("proof %s forms a row of its own", name)
			}
			if slices.Contains(r.Exhaustive, name) {
				in = append(in, r.Name)
			}
		}
		if len(in) != 1 {
			t.Errorf("proof %s runs in rows %q, want one", name, in)
		}
	}
	run, _, ok := m.RowRun("deep", "holds:fixture.qnt:fixture")
	var stages []string
	for _, p := range run.Properties {
		stages = append(stages, p.Name+":"+p.Stage)
	}
	if !ok || !slices.Equal(stages, []string{"mutex:exhaustive", "atInit:exhaustive", "up:exhaustive", "down:exhaustive", "implied:exhaustive", "guard:exhaustive"}) || len(run.Faults) != 2 {
		t.Fatalf("run %v faults %+v", stages, run.Faults)
	}
}
