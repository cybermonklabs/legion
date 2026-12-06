package manifest

import (
	"math/big"
	"slices"
	"testing"
	"time"
)

// rowsSource keeps the fixture's first lines, which its fault patches, and adds what a second
// selector group, an Apalache check and a temporal property read.
const rowsSource = "module fixture {\n  invariant mutex = true\n  val bothEntered = false\n  var x: int\n" +
	"  action init = all { x' = 0 }\n  action step = all { x' = x + 1 }\n  action altInit = all { x' = 1 }\n" +
	"  invariant guard = true\n  val bounded = true\n  val started = true\n  temporal live = always(mutex)\n}\n"

const loosePatch = fixtureDir + "/faults/loose.patch"

// rowsFixture is a model with a selector group of two holds whose fault observes a hold of a
// second group in exhaustive and one of its own in simulate, a witness, the second group's hold at
// a heap of its own, a temporal property, and an Apalache hold at its own heap with a fault.
func rowsFixture(t *testing.T) *fixture {
	f := newFixture(t)
	f.write(fixtureMain, rowsSource)
	f.write(loosePatch, "--- a/"+fixtureMain+"\n+++ b/"+fixtureMain+"\n@@ -8,3 +8,3 @@\n   invariant guard = true\n-  val bounded = true\n+  val bounded = false\n   val started = true\n")
	addProperty(f.model, fields{"name": "guard", "kind": "hold"})
	addProperty(f.model, fields{"name": "started", "kind": "hold", "stage": "exhaustive", "heap": "3G", "quint": fields{"init": "altInit"}})
	addProperty(f.model, fields{"name": "live", "kind": "hold", "temporal": true})
	addProperty(f.model, fields{"name": "bounded", "kind": "hold", "stage": "exhaustive", "timeout": "7m", "heap": "5G", "quint": fields{"backend": "apalache", "steps": 2}})
	f.fault()["checks"] = []fields{{"property": "started", "stage": "exhaustive"}, {"property": "guard", "stage": "simulate"}}
	f.model["faults"] = append(f.model["faults"].([]fields), fields{"name": "loose", "patch": loosePatch, "violates": "bounded"})
	deep := f.depth("deep")
	deep["simulate"].(fields)["timeout"] = "45m"
	deep["exhaustive"].(fields)["timeouts"] = fields{"hold": "1m", "temporal": "2m", "witness": "3m", "fault": "4m", "transpile": "10s"}
	return f
}

type rowWant struct {
	name                                     string
	properties, faults, exhaustive, simulate []string
	heap                                     string
	bound                                    time.Duration
	continues                                bool
}

func checkRows(t *testing.T, got []Row, want []rowWant) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("rows %+v, want %d", got, len(want))
	}
	for i, w := range want {
		g := got[i]
		if g.Name != w.name || !slices.Equal(g.Properties, w.properties) || !slices.Equal(g.Faults, w.faults) || !slices.Equal(g.Exhaustive, w.exhaustive) ||
			!slices.Equal(g.Simulate, w.simulate) || g.Heap != w.heap || g.Bound.Cmp(big.NewInt(int64(w.bound))) != 0 || g.Continues != w.continues {
			t.Errorf("row %d: %s %v faults %v exhaustive %v simulate %v heap %s bound %v continues %t\nwant %+v",
				i, g.Name, g.Properties, g.Faults, g.Exhaustive, g.Simulate, g.Heap, time.Duration(g.Bound.Int64()), g.Continues, w)
		}
	}
}

// A row is a selector group of TLC holds or one other check, with its faults, their observations
// and the baselines those stand on in each stage; its heap is the largest of its runs', and its
// bound counts its TLC runs and transpiles as the deep budget does without simulation, each
// Apalache run at its own timeout, and each simulation at the depth's simulate timeout.
func TestRowsAreSelectorGroupsAndLoneChecksWithTheirFaultsAndBaselines(t *testing.T) {
	f := rowsFixture(t)
	m := f.load().Models()[0]
	checkRows(t, m.Rows("deep"), []rowWant{
		// The group's run, the fault's and its observation of started at their bounds, and four
		// transpiles: each group's entry and the fault tree's two. Two simulations: guard's own
		// sample and the fault's sample of it.
		{"holds:fixture.qnt:fixture", []string{"mutex", "guard"}, []string{"no-guard"}, []string{"mutex", "guard", "started"}, []string{"guard"},
			"3G", 10*time.Minute + 40*time.Second + 90*time.Minute, true},
		{"bothEntered", []string{"bothEntered"}, nil, []string{"bothEntered"}, nil, "1G", 3*time.Minute + 10*time.Second, true},
		{"holds:fixture.qnt:fixture:altInit:step", []string{"started"}, nil, []string{"started"}, nil, "3G", time.Minute + 10*time.Second, true},
		{"live", []string{"live"}, nil, []string{"live"}, nil, "1G", 2*time.Minute + 10*time.Second, true},
		// The property and its fault at its timeout, with no transpile.
		{"bounded", []string{"bounded"}, []string{"loose"}, []string{"bounded"}, nil, "5G", 14 * time.Minute, true},
	})
	// The run of the first row checks guard in both stages, started in exhaustive and the rest of
	// its own in exhaustive, and runs its fault in exhaustive.
	run, row, ok := m.RowRun("deep", "holds:fixture.qnt:fixture")
	var stages []string
	for _, p := range run.Properties {
		stages = append(stages, p.Name+":"+p.Stage)
	}
	if !ok || !slices.Equal(stages, []string{"mutex:exhaustive", "guard:", "started:exhaustive"}) || len(run.Faults) != 1 || run.Faults[0].Stage != "exhaustive" ||
		!slices.Equal(row.Stages(), []string{"simulate", "exhaustive"}) {
		t.Fatalf("run %v faults %+v stages %v", stages, run.Faults, row.Stages())
	}
	if _, _, ok := m.RowRun("deep", "mutex"); ok {
		t.Fatal("a hold of a group has a row of its own")
	}
}

// Without a simulate timeout, each simulation counts the default 10 minutes.
func TestRowBoundCountsTheDefaultSimulateTimeout(t *testing.T) {
	f := rowsFixture(t)
	delete(f.depth("deep")["simulate"].(fields), "timeout")
	if got := f.load().Models()[0].Rows("deep")[0].Bound; got.Cmp(big.NewInt(int64(10*time.Minute+40*time.Second+20*time.Minute))) != 0 {
		t.Fatalf("bound %s", time.Duration(got.Int64()))
	}
}

// Each deep row needs a Job route: its bound with the Job's setup within a Job's 86,400s, or a row
// that continues in the next Job: each of its TLC checks continues from TLC's checkpoint, and each
// other check, a simulation or an Apalache run, fits in one Job alone with the setup, so the row's
// Jobs run each whole. A row with a check that does not is refused, by name and bound, naming the
// check.
func TestDeepRowsEachNeedAJobRoute(t *testing.T) {
	f := newFixture(t)
	deep := f.depth("deep")
	delete(deep, "simulate")
	// The group's run, its fault's and two transpiles: 24h + 30m + 2 x 30m with the defaults.
	deep["exhaustive"].(fields)["timeouts"] = fields{"hold": "24h"}
	f.valid(1)
	if r := f.load().Models()[0].Rows("deep")[0]; r.Name != "holds:fixture.qnt:fixture" || !r.Continues || r.Bound.Cmp(big.NewInt(int64(25*time.Hour+30*time.Minute))) != 0 {
		t.Fatalf("row %+v", r)
	}
	// Two simulations of 23h each, the baseline of guard and the fault's observation of it: their
	// sum passes a Job, but each fits in one.
	f.write(fixtureMain, rowsSource)
	addProperty(f.model, fields{"name": "guard", "kind": "hold"})
	deep["simulate"] = fields{"samples": 1, "steps": 1, "timeout": "23h"}
	f.fault()["checks"] = []fields{{"property": "guard", "stage": "simulate"}}
	f.valid(1)
	if r := f.load().Models()[0].Rows("deep")[0]; !r.Continues || r.Bound.Cmp(big.NewInt(int64(71*time.Hour+30*time.Minute))) != 0 {
		t.Fatalf("row %+v", r)
	}
	deep["simulate"].(fields)["timeout"] = "23h30m1s"
	f.refused("depths.deep", "row holds:fixture.qnt:fixture needs 261002s, with the 1800s Job setup 262802s, past the 86400s a build Job may run, and it cannot continue in another Job: its simulation of guard has a 84601s bound, which with the 1800s setup passes the 86400s a Job may run")
	deep["simulate"].(fields)["timeout"] = "2562047h47m16.854775807s"
	f.refused("depths.deep", "its simulation of guard")
	deep["simulate"].(fields)["timeout"] = "1m"
	deep["exhaustive"].(fields)["timeouts"] = fields{"hold": "1m"}
	f.valid(1)
	// An Apalache check and its fault, each 23h30m, fit one Job each.
	addProperty(f.model, fields{"name": "bounded", "kind": "hold", "stage": "exhaustive", "timeout": "23h30m", "quint": fields{"backend": "apalache", "steps": 2}})
	f.model["faults"] = append(f.model["faults"].([]fields), fields{"name": "loose", "patch": loosePatch, "violates": "bounded"})
	f.write(loosePatch, "--- a/"+fixtureMain+"\n+++ b/"+fixtureMain+"\n@@ -8,3 +8,3 @@\n   invariant guard = true\n-  val bounded = true\n+  val bounded = false\n   val started = true\n")
	f.valid(1)
	f.prop(3)["timeout"] = "23h30m1s"
	f.refused("depths.deep", "row bounded needs 169202s, with the 1800s Job setup 171002s, past the 86400s a build Job may run, and it cannot continue in another Job: its Apalache check of bounded has a 84601s bound, which with the 1800s setup passes the 86400s a Job may run")
}

// A property bound to exhaustive names its own JVM heap with the stage heap's syntax; the holds
// of one selector group share one TLC run, so they name one heap or none.
func TestPropertyHeapIsItsOwnExhaustiveRunsHeap(t *testing.T) {
	f := rowsFixture(t)
	f.valid(1)
	if p := f.load().Models()[0].Properties[3]; p.Name != "started" || p.Heap != "3G" {
		t.Fatalf("property %+v", p)
	}
	f.prop(3)["heap"] = "3X"
	f.refused("properties[3].heap", "expected a JVM heap size such as 2G")
	f.prop(3)["heap"] = "3G"
	f.prop(2)["heap"] = "3G"
	f.refused("properties[2].heap", "needs a Quint definition with stage exhaustive")
	f.fault()["checks"] = []fields{{"property": "started", "stage": "exhaustive"}}
	f.prop(2)["stage"] = "exhaustive"
	f.refused("properties[2].heap", "the holds of one selector group share one TLC run at ci, so they name one heap or none: mutex names none, guard names 3G")
}

// depths.<depth>.simulate.timeout is a positive Go duration that the runner reads.
func TestSimulateTimeoutIsAPositiveDuration(t *testing.T) {
	f := newFixture(t)
	f.depth("deep")["simulate"].(fields)["timeout"] = "0s"
	f.refused("depths.deep.simulate.timeout", "expected a positive Go duration")
	f.depth("deep")["simulate"].(fields)["timeout"] = "45m"
	if got := f.load().Models()[0].Depths["deep"].Simulate.Timeout; got != "45m" {
		t.Fatalf("timeout %q", got)
	}
	if SimulateBound("") != 10*time.Minute || SimulateBound("45m") != 45*time.Minute {
		t.Fatal("simulate bound")
	}
}
