package manifest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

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

func TestFixtureNeedsNoGoTests(t *testing.T) { newFixture(t).valid(1) }

func TestSimLimitIsOptionalAndMustBePositive(t *testing.T) {
	f := newFixture(t)
	f.valid(1)
	depths := f.model["depths"].(fields)
	depths["sim"] = fields{"limit": "2s"}
	if got := f.load().Models()[0].Depths["sim"].Limit; got != "2s" {
		t.Fatalf("sim limit = %q", got)
	}
	depths["sim"] = fields{"limit": "0s"}
	f.refused("depths.sim.limit", "expected a positive Go duration")
}

func TestGoTestPostgresRequiresTrue(t *testing.T) {
	f := newFixture(t)
	test := f.addGo(f.model, "replay")
	addComparison(f.model, "agrees", "replay")
	for _, value := range []any{false, "true", 1, nil, []any{}, fields{}} {
		t.Run(fmt.Sprintf("%T-%v", value, value), func(t *testing.T) {
			test["postgres"] = value
			f.refused("go_tests[0].postgres", "expected true")
		})
	}
	test["postgres"] = true
	if got := f.load().Models()[0].GoTests[0].Postgres; !got {
		t.Fatal("postgres true missing from runner settings")
	}
}

func TestQuintMainAcceptsUniversalNewlines(t *testing.T) {
	f := newFixture(t)
	// The line comment ends at the lone CR, before the invariant.
	f.write(fixtureMain, "module fixture {\r\n// note\r  invariant mutex = true\n  val bothEntered = false\n}\n")
	// The patch checks the actual file bytes, not the normalized source.
	f.model["faults"] = []fields{}
	f.valid(1)
}

func TestNonObjectManifestReportsNoField(t *testing.T) {
	f := newFixture(t)
	f.write(Path, "[]")
	_, err := Load(t.Context(), f.root)
	var refusal *Error
	if !errors.As(err, &refusal) || err.Error() != "manifest: expected an object" {
		t.Fatalf("got %v", err)
	}
}

func TestModelIDWithWhitespaceUsesAnonymousPrefix(t *testing.T) {
	f := newFixture(t)
	f.model["id"] = "bad id"
	f.refused("id", "expected [a-z][a-z0-9]*(-[a-z0-9]+)*", "models[0] (?)")
}

func TestProtocolIsRequiredAndNonempty(t *testing.T) {
	f := newFixture(t)
	delete(f.model, "protocol")
	f.refused("protocol", "required")
	for _, value := range []any{"", " ", "\n", 1} {
		f.model["protocol"] = value
		f.refused("protocol", "expected a non-empty string")
	}
}

func TestOwnerIsRequiredAndIsAnIssueKey(t *testing.T) {
	f := newFixture(t)
	delete(f.model, "owner")
	f.refused("owner", "required")
	for _, value := range []any{"fixture", "demo-1", "DEMO-0", nil} {
		f.model["owner"] = value
		f.refused("owner", "expected a Dispatch issue key")
	}
}

func TestCILimitIsRequiredForBothModelKinds(t *testing.T) {
	f := newFixture(t)
	delete(depth(f.addLean(), "ci"), "limit")
	f.refused("depths.ci.limit", "required", "models[1] (lean)")
	delete(f.depth("ci"), "limit")
	f.refused("depths.ci.limit", "required")
}

func TestCILimitCannotExceedFiveMinutes(t *testing.T) {
	f := newFixture(t)
	f.depth("ci")["limit"] = "300s"
	f.valid(1)
	f.depth("ci")["limit"] = "5m1ns"
	f.refused("depths.ci.limit", "must be at most 5 minutes")
}

func TestLimitMustBeAPositiveDuration(t *testing.T) {
	f := newFixture(t)
	for _, name := range []string{"ci", "deep"} {
		for _, value := range []any{"tomorrow", "0s", "-1m", 60, nil} {
			f.depth(name)["limit"] = value
			f.refused("depths."+name+".limit", "expected a positive Go duration")
		}
		f.depth(name)["limit"] = "1m"
	}
}

func TestSeedsMustBeANonemptyArrayOfNonnegativeIntegerStrings(t *testing.T) {
	f := newFixture(t)
	d := f.depth("deep")
	d["seeds"] = "0"
	f.refused("depths.deep.seeds", "expected an array")
	d["seeds"] = []any{}
	f.refused("depths.deep.seeds", "expected a non-empty array")
	for _, value := range []any{"-1", "1.5", 0, true, ""} {
		d["seeds"] = []any{"0", value}
		f.refused("depths.deep.seeds[1]", "expected a nonnegative integer string")
	}
}

func TestGoSeedMustFitUint64(t *testing.T) {
	f := newFixture(t)
	seeds := []string{"18446744073709551615", "0xffffffffffffffff", "00018446744073709551615", "000"}
	f.depth("ci")["seeds"] = seeds
	f.valid(1)
	for _, seed := range []string{"18446744073709551616", "0x10000000000000000"} {
		seeds[1] = seed
		f.refused("depths.ci.seeds[1]", "must fit in an unsigned 64-bit integer")
	}
}

func TestModelsExposeDecimalSeedsForBothDepths(t *testing.T) {
	f := newFixture(t)
	f.depth("ci")["seeds"] = []string{"0x51a7", "00020", "0O17", "0B101"}
	model := f.load().Models()[0]
	if got, want := model.Depths["ci"].Seeds, []string{"20903", "20", "15", "5"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ci seeds = %v, want %v", got, want)
	}
	if deep, ok := model.Depths["deep"]; !ok || len(deep.Seeds) != 0 {
		t.Fatalf("deep seeds = %v, depth present = %t", deep.Seeds, ok)
	}
}

func TestDeepSimulateRefusesFixedSeed(t *testing.T) {
	f := newFixture(t)
	f.depth("deep")["simulate"].(fields)["seed"] = "0x51a7"
	f.refused("depths.deep.simulate.seed", "unknown field")
}

func TestCasesMustBeAPositiveInteger(t *testing.T) {
	f := newFixture(t)
	for _, value := range []any{0, -1, true, "1", 1.5} {
		f.depth("ci")["cases"] = value
		f.refused("depths.ci.cases", "expected a positive integer")
	}
}

func TestInvalidExhaustiveTimeoutNamesField(t *testing.T) {
	f := newFixture(t)
	for _, value := range []any{"tomorrow", "0s", "-1m", 1800, nil} {
		f.depth("deep")["exhaustive"].(fields)["timeout"] = value
		f.refused("depths.deep.exhaustive.timeout", "expected a positive Go duration")
	}
}

func TestUnknownTimeoutKindNamesField(t *testing.T) {
	f := newFixture(t)
	f.depth("deep")["exhaustive"].(fields)["timeouts"] = fields{"retry": "5m"}
	f.refused("depths.deep.exhaustive.timeouts.retry", "unknown field")
}

func TestInvalidTimeoutOverrideNamesField(t *testing.T) {
	f := newFixture(t)
	for _, value := range []any{"1d", "0.5ns", "0s", "-1m", "9223372036854775808ns", []any{}, 60} {
		f.depth("deep")["exhaustive"].(fields)["timeouts"] = fields{"fault": value}
		f.refused("depths.deep.exhaustive.timeouts.fault", "expected a positive Go duration")
	}
}

func TestHoldPropertyCannotNameItsOwnTimeout(t *testing.T) {
	f := newFixture(t)
	f.prop(0)["timeout"] = "90s"
	f.refused("properties[0].timeout", "the hold properties share one run")
}

func TestInvalidPerRunTimeoutNamesField(t *testing.T) {
	f := newFixture(t)
	for _, value := range []any{"tomorrow", "0s", "-1m", "9223372036854775808ns", 90, nil} {
		f.prop(1)["timeout"] = value
		f.refused("properties[1].timeout", "expected a positive Go duration")
	}
	delete(f.prop(1), "timeout")
	for _, value := range []any{"tomorrow", "0s", "-1m", "9223372036854775808ns", 90, nil} {
		f.fault()["timeout"] = value
		f.refused("faults[0].timeout", "expected a positive Go duration")
	}
}

func TestTimeoutRefusedWhereNoTLCRunReadsIt(t *testing.T) {
	t.Run("witness in simulate", func(t *testing.T) {
		f := newFixture(t)
		f.prop(1)["stage"], f.prop(1)["timeout"] = "simulate", "90s"
		f.refused("properties[1].timeout", "a property checked only in simulate has no TLC run")
	})
	t.Run("go property", func(t *testing.T) {
		f := newFixture(t)
		f.addGo(f.model, "replay")
		addComparison(f.model, "replayed", "replay")
		f.prop(2)["timeout"] = "90s"
		f.refused("properties[2].timeout", "a Go or Lean property has no TLC run")
	})
	t.Run("lean theorem", func(t *testing.T) {
		f := newFixture(t)
		lean := f.addLean()
		lean["properties"].([]fields)[0]["timeout"] = "90s"
		f.refused("properties[0].timeout", "a Go or Lean property has no TLC run", "models[1] (lean)")
	})
	t.Run("fault in simulate", func(t *testing.T) {
		f := newFixture(t)
		f.fault()["stage"], f.fault()["timeout"] = "simulate", "90s"
		f.refused("faults[0].timeout", "this fault has no TLC run")
	})
	t.Run("fault on a property checked only in simulate", func(t *testing.T) {
		f := newFixture(t)
		f.prop(0)["stage"], f.fault()["timeout"] = "simulate", "90s"
		f.refused("faults[0].timeout", "this fault has no TLC run")
	})
	t.Run("fault on a Go property", func(t *testing.T) {
		f := newFixture(t)
		f.addGo(f.model, "replay")
		addComparison(f.model, "replayed", "replay")
		f.model["faults"] = append(f.model["faults"].([]fields), fields{"name": "go-fault", "patch": fixturePatch, "violates": "replayed", "timeout": "90s"})
		f.refused("faults[1].timeout", "this fault has no TLC run")
	})
	t.Run("fault in a Lean model", func(t *testing.T) {
		f := newFixture(t)
		lean := f.addLean()
		lean["faults"] = []fields{{"name": "lean-fault", "patch": fixturePatch, "violates": "verified", "timeout": "90s"}}
		f.refused("faults[0].timeout", "this fault has no TLC run", "models[1] (lean)")
	})
	t.Run("violate property at no depth with exhaustive", func(t *testing.T) {
		f := newFixture(t)
		f.prop(1)["kind"], f.prop(1)["timeout"], f.prop(1)["depths"] = "violate", "90s", []string{"ci"}
		delete(f.depth("ci"), "exhaustive")
		f.refused("properties[1].timeout", "no depth that checks this property runs it in TLC")
		delete(f.prop(1), "depths")
		f.valid(1)
		delete(f.depth("deep"), "exhaustive")
		f.refused("properties[1].timeout", "no depth that checks this property runs it in TLC")
	})
	t.Run("fault at no depth with exhaustive", func(t *testing.T) {
		f := newFixture(t)
		f.fault()["timeout"], f.prop(0)["depths"] = "90s", []string{"ci"}
		delete(f.depth("ci"), "exhaustive")
		f.refused("faults[0].timeout", "no depth that checks this fault runs it in TLC")
		delete(f.prop(0), "depths")
		f.valid(1)
		delete(f.depth("deep"), "exhaustive")
		f.refused("faults[0].timeout", "no depth that checks this fault runs it in TLC")
	})
}

func TestDeepBudgetIsPerModel(t *testing.T) {
	f := newFixture(t)
	// Each model's budget also counts the one transpile of its entry, here 1ns of the total.
	f.depth("deep")["exhaustive"].(fields)["timeouts"] = fields{"hold": "200m", "transpile": "1ns"}
	var second fields
	data, err := json.Marshal(f.model)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &second); err != nil {
		t.Fatal(err)
	}
	second["id"] = "second"
	f.add(second)
	f.valid(2)
	depth(second, "deep")["exhaustive"].(fields)["timeouts"].(fields)["hold"] = "350m"
	f.refused("depths.deep", "21000.000000001s, exceeding the 350-minute job limit (21000s)", "models[1] (second)")
}

func TestLeanProofsAcceptUniversalNewlines(t *testing.T) {
	f := newFixture(t)
	f.addLean()
	f.write(fixtureDir+"/Proofs.lean", "-- note\rtheorem verified : True := by trivial\r\n")
	f.valid(2)
}

func TestLinesNormalizesLineEndings(t *testing.T) {
	got := slices.Collect(Lines("first\r\nsecond\r\n\rthird\nlast\n"))
	want := []string{"first", "second", "", "third", "last"}
	if !slices.Equal(got, want) {
		t.Fatalf("lines = %q, want %q", got, want)
	}
}

func TestLeanProofsWithInvalidUTF8NameField(t *testing.T) {
	for _, row := range []struct {
		data   string
		offset int
	}{
		{"\xff", 0},
		{"\xc0", 0},
		{"a\xc2x", 1},
		{"\r\n\xff", 2},
		{"\xf0\x90x", 0},
		{"\xed\xa0", 0},
		{"\xf4\x8f\xbf", 0},
	} {
		t.Run(fmt.Sprintf("%q", row.data), func(t *testing.T) {
			f := newFixture(t)
			f.addLean()
			f.write(fixtureDir+"/Proofs.lean", row.data)
			f.refused("lean.proofs", fmt.Sprintf("invalid UTF-8 at byte offset %d", row.offset), "models[1] (lean)")
		})
	}
}

func TestLeanTheoremRequiresHold(t *testing.T) {
	f := newFixture(t)
	lean := f.addLean()
	for _, kind := range []string{"violate", "witness"} {
		lean["properties"].([]fields)[0]["kind"] = kind
		f.refused("properties[0].kind", "a Lean theorem must be a hold property", "models[1] (lean)")
	}
}

func TestLeanAcceptsIndentedPrivateTheorem(t *testing.T) {
	f := newFixture(t)
	f.addLean()
	f.write(fixtureDir+"/Proofs.lean", " private\ttheorem verified {\n")
	f.valid(2)
}

func TestLeanWithoutFuzzTargetsRefusesFuzz(t *testing.T) {
	f := newFixture(t)
	lean := f.addLean()
	f.valid(2)
	f.addGo(lean, "compare")
	addComparison(lean, "goAgrees", "compare")
	f.valid(2)
	for _, name := range []string{"ci", "deep"} {
		d := depth(lean, name)
		d["fuzz"] = "1s"
		f.refused("depths."+name+".fuzz", "unknown field", "models[1] (lean)")
		delete(d, "fuzz")
	}
}

func TestLeanWithFuzzTargetRequiresFuzzAtEachDepth(t *testing.T) {
	f := newFixture(t)
	lean := f.addLean()
	f.addGo(lean, "compare")["fuzz"] = "FuzzCompare"
	addComparison(lean, "goAgrees", "compare")
	for _, name := range []string{"ci", "deep"} {
		depth(lean, name)["fuzz"] = "1s"
	}
	f.valid(2)
	for _, name := range []string{"ci", "deep"} {
		d := depth(lean, name)
		delete(d, "fuzz")
		f.refused("depths."+name+".fuzz", "required", "models[1] (lean)")
		d["fuzz"] = "1s"
	}
}

func TestLeanDeepBudgetCountsFuzzPerTarget(t *testing.T) {
	f := newFixture(t)
	lean := f.addLean()
	f.addGo(lean, "one")["fuzz"] = "FuzzOne"
	addComparison(lean, "compareOne", "one")
	depth(lean, "ci")["fuzz"] = "1s"
	depth(lean, "deep")["fuzz"] = "200m"
	f.valid(2)
	f.addGo(lean, "two")["fuzz"] = "FuzzTwo"
	addComparison(lean, "compareTwo", "two")
	f.refused("depths.deep", "24000s, exceeding the 350-minute job limit (21000s)", "models[1] (lean)")
}

func TestDepthWithoutSearchNamesDepth(t *testing.T) {
	f := newFixture(t)
	for _, name := range []string{"ci", "deep"} {
		d := f.model["depths"].(fields)
		old := d[name]
		d[name] = fields{}
		if name == "ci" {
			f.depth(name)["limit"] = "1m"
		}
		f.refused("depths."+name, "needs simulate or exhaustive")
		d[name] = old
	}
}

func TestTemporalPropertyAndFaultRequireExhaustive(t *testing.T) {
	f := newFixture(t)
	f.declareTemporal()
	f.fault()["violates"] = "live"
	for _, name := range []string{"ci", "deep"} {
		d := f.depth(name)
		old := d["exhaustive"]
		delete(d, "exhaustive")
		f.refused("depths."+name+".exhaustive", "properties[2].temporal, faults[0].violates")
		d["exhaustive"] = old
	}
	f.model["faults"] = []fields{}
	delete(f.depth("ci"), "exhaustive")
	f.refused("depths.ci.exhaustive", "properties[2].temporal")
}

func TestFaultOnWitnessRequiresExhaustive(t *testing.T) {
	f := newFixture(t)
	f.fault()["violates"] = "bothEntered"
	f.valid(1)
	delete(f.depth("ci"), "exhaustive")
	f.refused("depths.ci.exhaustive", "faults[0].violates")
	f.model["faults"] = []fields{}
	f.valid(1)
}

func TestTemporalFlagMustMatchDeclaration(t *testing.T) {
	f := newFixture(t)
	f.prop(0)["temporal"] = true
	f.refused("properties[0].temporal", "must not be true for a non-temporal declaration")
	delete(f.prop(0), "temporal")
	f.declareTemporal()
	f.valid(1)
	delete(f.prop(2), "temporal")
	f.refused("properties[2].temporal", "must be true for a temporal declaration")
	f.prop(2)["temporal"] = false
	f.refused("properties[2].temporal", "must be true for a temporal declaration")
}

func TestStageOverrideMustMatchTemporalFlag(t *testing.T) {
	f := newFixture(t)
	f.declareTemporal()
	f.write(fixtureDir+"/override.qnt", strings.TrimSuffix(fixtureSource, "}\n")+"  invariant live = mutex\n}\n")
	f.depth("ci")["exhaustive"].(fields)["main"] = "override.qnt"
	f.refused("depths.ci.exhaustive.module", "live does not match its temporal flag")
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

func TestJSONListingKeepsUTF8AndHTMLCharacters(t *testing.T) {
	f := newFixture(t)
	f.model["protocol"] = "Café <𐐷> & tea"
	m := f.load()
	var out bytes.Buffer
	if err := m.List(&out, true); err != nil {
		t.Fatal(err)
	}
	const want = `"protocol": "Café <𐐷> & tea"`
	if !strings.Contains(out.String(), want) {
		t.Fatalf("listing does not contain %s:\n%s", want, out.String())
	}
}

func TestGoTestWithoutPropertyNamesGoTests(t *testing.T) {
	f := newFixture(t)
	f.addGo(f.model, "replay")
	f.refused("go_tests", "each Go test must be named by a property")
}

func TestGoTestRequiresHold(t *testing.T) {
	f := newFixture(t)
	f.addGo(f.model, "replay")
	addComparison(f.model, "compare", "replay")
	for _, kind := range []string{"violate", "witness"} {
		f.prop(2)["kind"] = kind
		f.refused("properties[2].go_test", "only hold properties can name a Go test")
	}
}

func TestQuintGoTestCannotFuzz(t *testing.T) {
	f := newFixture(t)
	f.addGo(f.model, "replay")["fuzz"] = "FuzzReplay"
	addComparison(f.model, "compare", "replay")
	f.refused("go_tests[0].fuzz", "only Lean models can fuzz Go tests")
}

func TestBuildTagNamesInvalidElement(t *testing.T) {
	f := newFixture(t)
	test := f.addGo(f.model, "replay")
	addComparison(f.model, "compare", "replay")
	tags := []any{"go1.27", "integration_2", "Local"}
	test["tags"] = tags
	f.valid(1)
	for _, value := range []any{"bad-tag", "a,b", "a b", "", 1} {
		tags[1] = value
		f.refused("go_tests[0].tags[1]", "expected a Go build tag")
	}
}

func TestMissingDirectoryNamesDir(t *testing.T) {
	f := newFixture(t)
	f.model["dir"] = "tests/models/missing"
	f.refused("dir", "does not exist")
}

func TestModelDirectoryRequiresARegularREADME(t *testing.T) {
	f := newFixture(t)
	path := filepath.Join(f.root, fixtureDir, "README.md")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	f.refused("dir", "no regular README.md")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	f.refused("dir", "no regular README.md")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("fixture.qnt", path); err != nil {
		t.Fatal(err)
	}
	f.refused("dir", "no regular README.md")
}

func TestNonapplyingPatchNamesPatch(t *testing.T) {
	f := newFixture(t)
	path := fixtureDir + "/faults/bad.patch"
	f.write(path, fmt.Sprintf("--- a/%s\n+++ b/%s\n@@ -1,1 +1,1 @@\n-a line the fixture model does not hold\n+a line in its place\n", fixtureMain, fixtureMain))
	f.fault()["patch"] = path
	f.refused("faults[0].patch", "patch does not apply")
}

// A fault may retarget only a relative link: the scratch tree copies no
// absolute link, and such a patch holds a path of the machine that wrote it.
func TestFaultOnAbsoluteLinkNamesPatch(t *testing.T) {
	f := newFixture(t)
	f.write("lib/go.mod", "module example.com/lib\n")
	f.write("lib-two/go.mod", "module example.com/lib\n")
	old, retarget := filepath.Join(f.root, "lib"), filepath.Join(f.root, "lib-two")
	if err := os.Symlink(old, filepath.Join(f.root, "choice")); err != nil {
		t.Fatal(err)
	}
	path := fixtureDir + "/faults/retarget.patch"
	f.write(path, fmt.Sprintf("--- a/choice\n+++ b/choice\n@@ -1 +1 @@\n-%s\n\\ No newline at end of file\n+%s\n\\ No newline at end of file\n", old, retarget))
	f.fault()["patch"] = path
	f.refused("faults[0].patch", "retargets choice, a symlink whose target "+old+" is absolute; a fault may retarget only a relative link")
}

func TestPatchLineEndingsReachGitApply(t *testing.T) {
	for _, row := range []struct{ name, sep string }{
		{"LF", "\n"},
		{"CR", "\r"},
		{"CRLF", "\r\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newFixture(t)
			f.write(fixturePatch, strings.Join([]string{
				"--- a/" + fixtureMain, "+++ b/" + fixtureMain, "@@ -1 +1 @@", "-old", "+new", "",
			}, row.sep))
			f.refused("faults[0].patch", "patch does not apply")
		})
	}
}

func TestFaultWithoutPropertyNamesViolates(t *testing.T) {
	f := newFixture(t)
	f.fault()["violates"] = "missing"
	f.refused("faults[0].violates", "must name a hold or witness property")
}

func TestPackageModelWithOtherProductNamesCode(t *testing.T) {
	f := newFixture(t)
	f.model["dir"] = "packages/first/fixture"
	f.write("packages/first/fixture/README.md", "")
	f.write("packages/first/fixture/fixture.qnt", fixtureSource)
	f.write("packages/second/file", "")
	f.model["code"] = []string{"packages/second"}
	f.refused("code[0]", "code must be under packages/first/")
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
