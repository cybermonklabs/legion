package manifest

import (
	"cmp"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"time"
)

// Row is one row of a depth's exhaustive stage: the smallest unit `run` decides alone, which one
// build Job runs (`run --row`). It is a selector group of non-temporal holds that TLC checks, which
// share one run, or one temporal, violate, witness or Apalache property; with its planted faults
// that run in exhaustive, their observations, and each unpatched check an observation stands on,
// so that no observation of the row lacks its baseline. A group's row also holds the proofs that
// its holds' inductions name, which form no row of their own, and their faults.
type Row struct {
	Name string
	// Properties are the row's own checks and Faults its planted faults, in manifest order.
	Properties, Faults []string
	// Exhaustive and Simulate are the properties the row's run checks in each stage, in manifest
	// order: its own in exhaustive, each property that an observation of its faults stands on, in
	// that observation's stage, and each proof of a hold with induction it checks in exhaustive.
	Exhaustive, Simulate []string
	// Heap is the largest JVM heap of the row's TLC and Apalache runs: each property's own heap,
	// else the stage's.
	Heap string
	// Bound is the sum of the bounds of every command the row's run makes: its TLC runs,
	// transpiles and Apalache checks, counted as the deep budget counts them without simulation,
	// and each simulation at the depth's simulate timeout.
	Bound *big.Int
	// Continues reports a row that continues across build Jobs: each of its TLC checks continues
	// from TLC's checkpoint in the row's next Job, and each other check, a simulation or an
	// Apalache run, fits in one Job alone with the setup, so the row's Jobs run it whole; stays
	// names the check that keeps a row that does not.
	Continues bool
	stays     string
}

// Stages are the search stages a run of the row selects.
func (r Row) Stages() []string {
	if len(r.Simulate) != 0 {
		return []string{"simulate", "exhaustive"}
	}
	return []string{"exhaustive"}
}

// RowRun returns what a run of the depth's row named name checks: the row's properties, each in
// the stages the row checks it in alone, and its faults, each in exhaustive alone, where its
// primary detection is part of the row. The stage a property or fault is bound to here narrows the
// run, never the manifest, which validated every stage the row names.
func (m Model) RowRun(depth, name string) (Model, Row, bool) {
	i := slices.IndexFunc(m.rows[depth], func(r Row) bool { return r.Name == name })
	if i < 0 {
		return Model{}, Row{}, false
	}
	r, run := m.rows[depth][i], m
	run.Properties, run.Faults = nil, nil
	for _, p := range m.Properties {
		exhaustive, simulate := slices.Contains(r.Exhaustive, p.Name), slices.Contains(r.Simulate, p.Name)
		switch {
		case exhaustive && simulate: // Unstaged: validation refuses an observation in a stage the property is not checked in.
		case exhaustive:
			p.Stage = "exhaustive"
		case simulate:
			p.Stage = "simulate"
		default:
			continue
		}
		run.Properties = append(run.Properties, p)
	}
	for _, f := range m.Faults {
		if slices.Contains(r.Faults, f.Name) {
			f.Stage = "exhaustive"
			run.Faults = append(run.Faults, f)
		}
	}
	return run, r, true
}

// modelRows returns the rows of a validated model's exhaustive stage at depth.
func modelRows(model object, depth string) []Row {
	if model.text("kind") != "quint" {
		return nil
	}
	props := slices.DeleteFunc(array(model, "properties", rawProperty), func(p property) bool { return !p.routing().ChecksAt(depth) })
	return rows(model.obj("quint"), model.obj("depths").obj(depth), props, array(model, "faults", rawFault))
}

// rows splits the exhaustive stage of depth into its rows, for props, the properties the depth
// checks.
func rows(config, depth object, props []property, faults []fault) []Row {
	if !depth.has("exhaustive") {
		return nil
	}
	bounds, cfg := entryBounds(depth.obj("exhaustive")), entryConfig(config)
	// A proof that a hold's induction names runs in the row of the first hold, in manifest order,
	// that names it, and forms no row of its own, so no other row runs it for that hold.
	owners := map[string]property{}
	for _, p := range props {
		if p.induction == nil || !p.routing().ChecksStage("exhaustive") {
			continue
		}
		for _, proof := range p.induction.Proofs() {
			if _, ok := owners[proof]; !ok {
				owners[proof] = p
			}
		}
	}
	var result []Row
	var groups []QuintEntry // The selector group of each row of holds, the zero entry for another row.
	group := func(e QuintEntry, name string) {
		if i := slices.IndexFunc(groups, func(g QuintEntry) bool { return g != (QuintEntry{}) && g.Same(e) }); i >= 0 {
			result[i].Properties = append(result[i].Properties, name)
			return
		}
		result, groups = append(result, Row{Name: holdsName(e), Properties: []string{name}}), append(groups, e)
	}
	for _, p := range props {
		r := p.routing()
		if !r.ChecksStage("exhaustive") {
			continue
		}
		owner, proof := owners[p.name]
		switch {
		case proof:
			group(bounds.Entry(cfg, "exhaustive", owner.routing()), p.name)
		case p.kind == "hold" && !p.temporal && !p.call.Bounded():
			group(bounds.Entry(cfg, "exhaustive", r), p.name)
		default:
			result, groups = append(result, Row{Name: p.name, Properties: []string{p.name}}), append(groups, QuintEntry{})
		}
	}
	for i := range result {
		result[i].complete(config, depth, props, faults)
	}
	return result
}

// holdsName names the row of a selector group of holds by its entry: holds:<main>:<module>, and
// :<init>:<step> where the group starts or steps otherwise than Quint's default.
func holdsName(e QuintEntry) string {
	name := "holds:" + e.Main + ":" + e.Module
	if e.Init != DefaultInit || e.Step != DefaultStep {
		name += ":" + e.Init + ":" + e.Step
	}
	return name
}

// complete gives the row its faults, its baselines, its heap and its bound.
func (r *Row) complete(config, depth object, props []property, faults []fault) {
	var own []fault
	exhaustive, simulate := set{}, set{}
	for _, name := range r.Properties {
		exhaustive[name] = true
	}
	observations := 0 // Each simulated observation is one simulation in the fault's tree.
	for _, f := range faults {
		if !slices.Contains(r.Properties, f.violates) || f.stage == "simulate" {
			continue
		}
		own = append(own, f)
		r.Faults = append(r.Faults, f.name)
		for _, c := range f.checks {
			if c.Stage == "exhaustive" {
				exhaustive[c.Property] = true
			} else {
				simulate[c.Property] = true
				observations++
			}
		}
	}
	// A hold with induction stands on its proofs' rows, so a row that checks it in exhaustive, as
	// its own or as an observation's baseline, runs its proofs too.
	for _, p := range props {
		if exhaustive[p.name] && p.induction != nil {
			for _, proof := range p.induction.Proofs() {
				exhaustive[proof] = true
			}
		}
	}
	stageHeap := depth.obj("exhaustive").text("heap")
	var checked []property
	for _, p := range props {
		if exhaustive[p.name] {
			checked = append(checked, p)
			r.Exhaustive = append(r.Exhaustive, p.name)
			if heap := cmp.Or(p.heap, stageHeap); r.Heap == "" || HeapBytes(heap).Cmp(HeapBytes(r.Heap)) > 0 {
				r.Heap = heap
			}
		}
		if simulate[p.name] {
			r.Simulate = append(r.Simulate, p.name)
		}
	}
	runs := tlcRuns(config, depth, checked, own, []string{"exhaustive"})
	r.Bound = runsBudget(depth, runs)
	// A simulated baseline's hold runs in its group's one simulation, and alone after a violation
	// that left it undecided, so each such hold counts one simulation.
	simulation := SimulateBound(depth.obj("simulate").text("timeout"))
	r.Bound.Add(r.Bound, new(big.Int).Mul(big.NewInt(int64(len(r.Simulate)+observations)), big.NewInt(int64(simulation))))
	// A check that is not a TLC run cannot continue from a checkpoint, so it must run whole in one
	// Job, with the setup.
	fits := func(check string, bound time.Duration) bool {
		// Subtract setup from the limit: adding it to a valid duration can overflow.
		if bound <= JobLimit-JobSetup {
			return true
		}
		r.stays = fmt.Sprintf("%s has a %ss bound, which with the %ds setup passes the %ds a Job may run",
			check, seconds(big.NewInt(int64(bound))), int64(JobSetup/time.Second), int64(JobLimit/time.Second))
		return false
	}
	for _, run := range runs {
		if run.apalache && !fits("its Apalache check of "+run.check, duration(run.timeout)) {
			return
		}
	}
	// Every simulated observation has a baseline in Simulate, at the same depth-wide bound.
	if len(r.Simulate) != 0 && !fits("its simulation of "+r.Simulate[0], simulation) {
		return
	}
	r.Continues = true
}

// SimulateBound is the bound of each simulation command at a depth whose simulate stage names
// timeout, or names none.
func SimulateBound(timeout string) time.Duration {
	if timeout == "" {
		return DefaultSimulateTimeout
	}
	return duration(timeout)
}

// HeapBytes is the size of a validated JVM heap such as 2G, in bytes.
func HeapBytes(heap string) *big.Int {
	last := len(heap) - 1
	n, _ := new(big.Int).SetString(heap[:last], 10)
	switch strings.ToLower(heap[last:]) {
	case "g":
		return n.Lsh(n, 30)
	case "m":
		return n.Lsh(n, 20)
	}
	return n.Lsh(n, 10)
}
