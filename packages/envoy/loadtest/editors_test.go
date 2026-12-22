package main

import (
	"io"
	"log"
	"math/rand/v2"
	"strconv"
	"testing"
	"time"
)

// TestEditorSchedulesAreNoOtherGenerators: under one -rng-seed, each editor's schedule is its own.
// A schedule's first arrival is the first number its stream draws, so two schedules on one
// stream, at one rate from one start, first arrive at one instant. With every schedule of a
// two-population step with unit sessions and three editors at one rate, no two first arrive
// together: editor 0 does not first type when the unit sessions first start, nor editors 1 and 2
// when the loop population first writes and first reads, as they did when editor i drew stream
// 3+i. Editor 0 and the unit sessions each draw one number at an arrival, so on one stream they
// would arrive together throughout; editor 0 types at none of the instants a unit session starts.
func TestEditorSchedulesAreNoOtherGenerators(t *testing.T) {
	t.Parallel()
	sf, ls := planFixtureSeed(8), loopTestSeed(t)
	mix, err := parseEventMix(defaultEventMix)
	if err != nil {
		t.Fatal(err)
	}
	loopMix, err := parseEventMix(loopEventMix)
	if err != nil {
		t.Fatal(err)
	}
	loopRoutes, err := loadRouteMix(specLoopRouteMixName)
	if err != nil {
		t.Fatal(err)
	}
	baselineRoutes, err := loadRouteMix("")
	if err != nil {
		t.Fatal(err)
	}
	const rate = 5.0
	cfg := runConfig{
		bothSeeds: true, seedPath: "/loadtest/seed.json", loopSeedPath: "/loadtest/loopseed.seed.json", loop: ls,
		sessions: 4, events: 2 * rate, requests: 2 * rate, baselineEvents: rate, baselineRequests: rate,
		warmup: 10 * time.Second, duration: 30 * time.Second,
		mix: mix, loopMix: loopMix, routes: loopRoutes, baselineRoutes: baselineRoutes,
		human: 0.1, rngSeed: 5, unitStarts: rate, unitLife: time.Second,
		editors: editorConfig{editors: 3, rate: rate, docs: 1},
	}
	st := newStep(cfg, sf, log.New(io.Discard, "", 0), 0)
	st.openWindow(time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC))

	// Each schedule is walked as the step walks it: a population's writes and reads as
	// runEvents and runRequests do, the unit sessions' starts as runUnits does, and each
	// editor's updates as startEditors does.
	type first struct {
		name string
		at   time.Time
	}
	var firsts []first
	for _, p := range st.pops {
		for _, s := range []struct {
			what   string
			stream uint64
			rate   float64
		}{{"writes", p.eventStream, p.events}, {"reads", p.requestStream, p.requests}} {
			openLoopPlan(st.cfg.rngSeed, s.stream, st.ratePlan(s.rate), st.winStart, st.winEnd, func(_ *rand.Rand, at time.Time, _ bool) bool {
				firsts = append(firsts, first{"the " + p.name + " population's " + s.what, at})
				return false
			})
		}
	}
	var units []time.Time
	planUnitStarts(cfg.rngSeed, cfg.unitStarts, cfg.unitLife, newUnitPlacer(ls, unitCapPerProposal), st.start, st.winStart, st.winEnd,
		func(u unitStart) bool {
			units = append(units, u.At)
			return true
		})
	if len(units) == 0 {
		t.Fatal("the unit sessions start none")
	}
	firsts = append(firsts, first{"the unit sessions' starts", units[0]})
	editors := make([][]time.Time, cfg.editors.editors)
	for i := range editors {
		st.planEditor(i, func(at time.Time, _ bool, _ string) bool {
			editors[i] = append(editors[i], at)
			return true
		})
		if len(editors[i]) == 0 {
			t.Fatalf("editor %d types nothing", i)
		}
		firsts = append(firsts, first{"editor " + strconv.Itoa(i) + "'s updates", editors[i][0]})
	}
	if len(firsts) != 8 {
		t.Fatalf("walked %d schedules, want both populations' writes and reads, the unit sessions' starts and three editors", len(firsts))
	}
	for i, a := range firsts {
		for _, b := range firsts[i+1:] {
			if a.at.Equal(b.at) {
				t.Errorf("%s and %s first arrive together, at %s: they draw one stream of -rng-seed %d",
					a.name, b.name, a.at.Format(time.RFC3339Nano), cfg.rngSeed)
			}
		}
	}
	starts := map[int64]bool{}
	for _, at := range units {
		starts[at.UnixNano()] = true
	}
	shared := 0
	for _, at := range editors[0] {
		if starts[at.UnixNano()] {
			shared++
		}
	}
	if shared > 0 {
		t.Errorf("editor 0 types at %d of its %d instants when a unit session starts", shared, len(editors[0]))
	}
}
