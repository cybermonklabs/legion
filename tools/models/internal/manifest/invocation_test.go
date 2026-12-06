package manifest

import "testing"

// invocationSource declares the actions and invariants the per-property Quint call tests select.
const invocationSource = "module fixture {\n" +
	"  var x: int\n" +
	"  action init = all { x' = 0 }\n" +
	"  action step = all { x' = x + 1 }\n" +
	"  action altInit = all { x' = 1 }\n" +
	"  invariant mutex = true\n" +
	"  invariant guard = true\n" +
	"  val bothEntered = false\n" +
	"}\n"

// invocationFixture rewrites the fixture main with actions, drops the fault whose patch targets the
// original source, and adds a hold property named guard that carries the Quint call under test.
func invocationFixture(t *testing.T, call fields) *fixture {
	t.Helper()
	f := newFixture(t)
	f.write(fixtureMain, invocationSource)
	f.model["faults"] = []fields{}
	addProperty(f.model, fields{"name": "guard", "kind": "hold", "stage": "exhaustive", "quint": call})
	return f
}

func TestPropertyQuintCallAccepted(t *testing.T) {
	for _, call := range []fields{
		{"init": "altInit", "step": "step"},
		{"init": "altInit"},
		{"step": "step"},
		{"backend": "tlc", "init": "altInit"},
		{"backend": "apalache", "steps": 1},
		{"backend": "apalache", "steps": 0},
	} {
		f := invocationFixture(t, call)
		if call["backend"] == "apalache" {
			f.prop(2)["timeout"] = "30s"
		}
		f.valid(1)
	}
}

// An Apalache check is a run of its own with no kind's bound, so it names its own timeout, the
// bound of the whole check; a TLC hold may not, as the holds share one run.
func TestApalacheCallNeedsATimeoutOfItsOwn(t *testing.T) {
	f := invocationFixture(t, fields{"backend": "apalache", "steps": 1})
	f.refused("properties[2].timeout", "required with quint.backend apalache")
	f.prop(2)["timeout"] = "30s"
	f.valid(1)
	f.prop(2)["timeout"] = "0s"
	f.refused("properties[2].timeout", "expected a positive Go duration")
}

// A plain TLC hold still shares one run and may not name its own timeout.
func TestTLCHoldStillSharesOneRun(t *testing.T) {
	f := invocationFixture(t, fields{"init": "altInit"})
	f.prop(2)["timeout"] = "30s"
	f.refused("properties[2].timeout", "the hold properties share one run")
}

// A property's Quint call may name its own main file and module; its predicate, init and step are
// resolved there, not in the model's main module.
func TestPropertyQuintCallSelectsItsOwnEntry(t *testing.T) {
	f := newFixture(t)
	f.write(fixtureMain, invocationSource)
	f.model["faults"] = []fields{}
	f.write(fixtureDir+"/other.qnt", "module other {\n  import fixture.* from \"./fixture\"\n  action otherInit = all { x' = 2 }\n  val guard2 = true\n}\n")
	addProperty(f.model, fields{"name": "guard2", "kind": "hold", "stage": "exhaustive",
		"quint": fields{"main": "other.qnt", "module": "other", "init": "otherInit"}})
	f.valid(1)
}

// A property's Quint call is resolved in the entry each depth's exhaustive stage gives it, as the
// runner runs it: an initializer that only the deep stage's module declares is valid where deep
// alone checks the property, and refused where ci, whose entry is the main module, checks it too.
func TestPropertyQuintCallIsResolvedInEachDepthsEntry(t *testing.T) {
	f := invocationFixture(t, fields{"init": "deepInit"})
	f.write(fixtureDir+"/deep.qnt", "module deep {\n  var x: int\n  action init = all { x' = 0 }\n  action step = all { x' = x + 1 }\n"+
		"  action deepInit = all { x' = 3 }\n  invariant mutex = true\n  invariant guard = true\n  val bothEntered = false\n}\n")
	ex := f.depth("deep")["exhaustive"].(fields)
	ex["main"], ex["module"] = "deep.qnt", "deep"
	f.prop(2)["depths"] = []string{"deep"}
	f.valid(1)
	delete(f.prop(2), "depths")
	f.refused("properties[2].quint.init", "expected an action of the main module")
}

// A file that only a property's own Quint call names is read where validation reads the property:
// its removal is refused by name.
func TestPropertyQuintCallsMissingFileIsRefused(t *testing.T) {
	f := invocationFixture(t, fields{"main": "gone.qnt", "module": "gone"})
	f.refused("properties[2].quint.main", "gone.qnt")
}

func TestPropertyQuintCallRefusals(t *testing.T) {
	// A Quint call needs a property fixed to the exhaustive stage.
	t.Run("needs exhaustive stage", func(t *testing.T) {
		f := newFixture(t)
		f.write(fixtureMain, invocationSource)
		f.model["faults"] = []fields{}
		addProperty(f.model, fields{"name": "guard", "kind": "hold", "quint": fields{"init": "altInit"}})
		f.refused("properties[2].quint", "needs stage exhaustive")
	})
	// An Apalache invariant may not be temporal or a witness.
	t.Run("apalache on a witness", func(t *testing.T) {
		f := newFixture(t)
		f.write(fixtureMain, invocationSource)
		f.model["faults"] = []fields{}
		f.prop(1)["stage"] = "exhaustive"
		f.prop(1)["quint"] = fields{"backend": "apalache", "steps": 1}
		f.refused("properties[1].quint.backend", "a temporal property or a witness runs in TLC")
	})
	// A Go property runs no Quint check, so it carries no Quint call.
	t.Run("quint call on a Go property", func(t *testing.T) {
		f := newFixture(t)
		f.addGo(f.model, "replay")
		addComparison(f.model, "replayed", "replay")
		f.prop(2)["quint"] = fields{"init": "altInit"}
		f.refused("properties[2].quint", "only a Quint definition has a Quint call")
	})
	// An own entry that does not declare the property is refused there, not in the main module.
	t.Run("own entry missing the predicate", func(t *testing.T) {
		f := newFixture(t)
		f.write(fixtureMain, invocationSource)
		f.model["faults"] = []fields{}
		f.write(fixtureDir+"/other.qnt", "module other {\n  action otherInit = all { x' = 2 }\n}\n")
		addProperty(f.model, fields{"name": "guard", "kind": "hold", "stage": "exhaustive",
			"quint": fields{"main": "other.qnt", "module": "other"}})
		f.refused("properties[2].name", "no such definition in other.qnt module other")
	})
	for _, tc := range []struct {
		name, field, reason string
		call                fields
	}{
		{"empty", "properties[2].quint", "expected main, module, init, step or backend", fields{}},
		{"bad backend", "properties[2].quint.backend", "expected tlc or apalache", fields{"backend": "foo"}},
		{"apalache without steps", "properties[2].quint.steps", "required with backend apalache", fields{"backend": "apalache"}},
		{"tlc with steps", "properties[2].quint.steps", "only backend apalache takes a step bound", fields{"backend": "tlc", "steps": 1}},
		{"negative steps", "properties[2].quint.steps", "expected a nonnegative integer", fields{"backend": "apalache", "steps": -1}},
		{"init not an action", "properties[2].quint.init", "expected an action of the main module", fields{"init": "mutex"}},
		{"step not an action", "properties[2].quint.step", "expected an action of the main module", fields{"step": "guard"}},
		{"bad init name", "properties[2].quint.init", "expected a Quint name", fields{"init": "1bad"}},
		{"parent path", "properties[2].quint.main", "expected a relative path without ..", fields{"main": "../x.qnt"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			invocationFixture(t, tc.call).refused(tc.field, tc.reason)
		})
	}
}
