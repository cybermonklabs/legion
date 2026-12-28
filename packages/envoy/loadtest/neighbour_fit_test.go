package main

import (
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type fitTestDatabase struct {
	name, group  string
	work, factor float64
}

const (
	fitTestTargetPerWork = 2.0
	fitTestCallsPerWork  = 1000.0
)

func fitTestDatabases() []fitTestDatabase {
	return []fitTestDatabase{{"broker", neighbourGroupBroker, 1, 1.2}, {"legion_infra", neighbourGroupDaemons, 5, 1.2},
		{"legion_vlx", neighbourGroupDaemons, 3, 1.2}, {"legion_linux_k8s", neighbourGroupDaemons, 1, 1.2}}
}

// fitTestTrial is a profile whose every minute is alike and a trial of it: each database is to do its
// work in seconds a second, at 2 CPU seconds each by its group's target and in 1,000 calls each in
// production, which the trial sent, none of it in writes. The trial sets it its factor, and each second
// of work at 1.05 of that costs perWork, so the forecast is 1.05 x perWork / 2 of each group's target in
// every minute.
func fitTestTrial(t *testing.T, perWork float64, dbs []fitTestDatabase) (neighbourProfile, neighbourTrial) {
	t.Helper()
	p := neighbourProfile{TrialWindow: neighbourTrialWindow{Minutes: neighbourTrialMinutes, Distances: map[string]float64{}}}
	trial := neighbourTrial{Aim: neighbourTrialAim, Minutes: 10, FactorMinutes: 10}
	for _, name := range neighbourGroups {
		g := neighbourGroup{Name: name}
		for _, d := range dbs {
			if d.group == name {
				g.Databases = append(g.Databases, d.name)
				for m := range g.CPUTarget {
					g.CPUTarget[m] += fitTestTargetPerWork * d.work
				}
			}
		}
		p.Groups = append(p.Groups, g)
	}
	for _, d := range dbs {
		p.Databases = append(p.Databases, neighbourDatabase{Name: d.name, Group: d.group, Source: neighbourSourceOwn,
			Target:     neighbourDatabaseTarget{ExecMs: everyNeighbourMinute(60e3 * d.work), Calls: everyNeighbourMinute(60 * fitTestCallsPerWork * d.work)},
			Statements: []neighbourStatement{{Hash: "s", Calls: everyNeighbourMinute(600)}}})
		p.TrialWindow.Distances[d.name] = 0
		work := neighbourTrialAim * d.work / d.factor
		trial.Databases = append(trial.Databases, neighbourTrialDatabase{Name: d.name, CPU: perWork * work, Work: work, Calls: fitTestCallsPerWork * d.work, Blocks: neighbourCallBlocks{Calls: 1, Within: true}})
	}
	if err := trial.setFactors(p); err != nil {
		t.Fatal(err)
	}
	return p, trial
}

// ranAlone gives the trial an idle minute of 0.5 CPU s/s and each database's run alone, which cost that
// and work and call for each second of its work and each of its calls. The trial's own CPU becomes what
// its work cost beside the forecast's by those costs, so the forecast stays.
func (t neighbourTrial) ranAlone(work, call float64) neighbourTrial {
	var ran, aimed, calls float64
	for _, d := range t.Databases {
		ran, aimed, calls = ran+d.Work, aimed+d.Work*d.Factor, calls+d.Calls
	}
	cost := func(w float64) float64 { return 0.5 + work*w + call*calls }
	t.Databases = slices.Clone(t.Databases)
	for i := range t.Databases {
		t.Databases[i].CPU *= cost(ran) / cost(aimed) * aimed / ran
	}
	t.Idle = &neighbourIdleMinute{CPU: 0.5}
	t.Alone = nil
	for _, r := range []neighbourAloneRun{{Database: "broker", neighbourAloneMeans: neighbourAloneMeans{Work: 0.5, Calls: 2000}}, {Database: "legion_infra", neighbourAloneMeans: neighbourAloneMeans{Work: 4, Calls: 900}},
		{Database: "legion_vlx", neighbourAloneMeans: neighbourAloneMeans{Work: 3, Calls: 1500}}, {Database: "legion_linux_k8s", neighbourAloneMeans: neighbourAloneMeans{Work: 1, Calls: 2200}}} {
		r.FitMinutes, r.CPU = 5, 0.5+work*r.Work+call*r.Calls
		t.Alone = append(t.Alone, r)
	}
	return t
}

// TestTheRunsAloneGiveTheCostOfWorkAndOfACall: runs that cost 1.5 CPU seconds a second of work and
// 600 µs a call above the idle minute give both back, each run on its fitted cost. Runs that two such
// numbers do not describe are no fit, named with why: one that cost 20% more and is then over 10% from
// its fitted cost, a cost that comes out negative, databases that all do the same work a call, one that
// cost no more than the idle minute, and one with no minute in memory.
func TestTheRunsAloneGiveTheCostOfWorkAndOfACall(t *testing.T) {
	p, base := fitTestTrial(t, 2, fitTestDatabases())
	for _, c := range []struct {
		what  string
		edit  func(t *neighbourTrial)
		noFit []string
	}{
		{"runs that two costs describe", func(*neighbourTrial) {}, nil},
		{"a run 5% off", func(t *neighbourTrial) { t.Alone[1].CPU = 0.5 + 1.05*(t.Alone[1].CPU-0.5) }, nil},
		{"a run 20% off", func(t *neighbourTrial) { t.Alone[2].CPU = 0.5 + 1.2*(t.Alone[2].CPU-0.5) }, []string{"legion_vlx", "12.9%", "10%"}},
		{"calls that cost less than nothing", func(t *neighbourTrial) {
			for i := range t.Alone {
				t.Alone[i].CPU = 0.5 + 2*t.Alone[i].Work - 2e-4*t.Alone[i].Calls
			}
		}, []string{"negative", "-200.0"}},
		{"the same work a call in each", func(t *neighbourTrial) {
			for i := range t.Alone {
				t.Alone[i].Calls = 1000 * t.Alone[i].Work
			}
		}, []string{"same work"}},
		{"a run that cost no more than the idle minute", func(t *neighbourTrial) { t.Alone[2].CPU = 0.5 }, []string{"legion_vlx", "0.500"}},
		{"a run with no minute in memory", func(t *neighbourTrial) { t.Alone[3].FitMinutes = 0 }, []string{"legion_linux_k8s", "in memory"}},
	} {
		trial := base.ranAlone(1.5, 6e-4)
		c.edit(&trial)
		trial.fit(p)
		if trial.Fit == nil {
			t.Errorf("%s: no fit was tried", c.what)
			continue
		}
		if (trial.Fit.NoFit != "") != (c.noFit != nil) {
			t.Errorf("%s: %+v on %+v, want a fit %t", c.what, *trial.Fit, trial.Alone, c.noFit == nil)
		}
		for _, want := range c.noFit {
			if !strings.Contains(trial.Fit.NoFit, want) {
				t.Errorf("%s is no fit for %q, want it to name %q", c.what, trial.Fit.NoFit, want)
			}
		}
	}
	trial := base.ranAlone(1.5, 6e-4)
	trial.fit(p)
	if trial.Fit == nil || !nearRel(trial.Fit.WorkCPU, 1.5) || !nearRel(1e6*trial.Fit.CallCPU, 600) {
		t.Fatalf("the runs give %+v, want 1.5 CPU seconds a second of work and 600 µs a call", trial.Fit)
	}
	for _, r := range trial.Alone {
		if !nearRel(r.Fitted, r.CPU-0.5) || !nearRel(r.Miss, 0) {
			t.Errorf("%s fits %g s/s, %g off, want its own %g above the idle minute", r.Database, r.Fitted, r.Miss, r.CPU-0.5)
		}
	}
	for _, c := range []struct {
		what string
		edit func(t *neighbourTrial)
	}{{"no idle minute", func(t *neighbourTrial) { t.Idle = nil }}, {"no run of one database", func(t *neighbourTrial) { t.Alone = t.Alone[:3] }}} {
		trial := base.ranAlone(1.5, 6e-4)
		c.edit(&trial)
		if trial.fit(p); trial.Fit != nil || trial.ProductionCost != nil {
			t.Errorf("a trial with %s gave the fit %+v", c.what, trial.Fit)
		}
	}
}

// TestASmallDatabasesRunMayMissTheFitByMore: the run alone of a database with under a tenth of the work
// may lie up to 15% from its fitted cost, a larger one's 10%. The hour then runs only with every large
// database's factor within its bounds and the forecast within its limits by the costs of the runs alone
// and of the trial's minutes.
func TestASmallDatabasesRunMayMissTheFitByMore(t *testing.T) {
	small := func() []fitTestDatabase {
		dbs := fitTestDatabases()
		dbs[3].work = 0.8
		return dbs
	}
	dear := small()
	dear[1].factor = 1.7
	same := neighbourCosts{1.5, 6e-4}
	for _, c := range []struct {
		what    string
		dbs     []fitTestDatabase
		perWork float64
		run     int
		off     float64
		minutes *neighbourCosts
		stop    []string
		noFit   string
	}{
		{"legion_linux_k8s 13% off", small(), 2, 3, 1.17, &same, nil, ""},
		{"legion_linux_k8s 17% off", small(), 2, 3, 1.24, &same, nil, "over 15%"},
		{"legion_vlx 13% off", small(), 2, 2, 1.2, &same, nil, "over 10%"},
		{"it and a large factor of 1.7", dear, 2, 3, 1.17, &same, []string{"legion_linux_k8s alone cost", "legion_infra's is 1.7"}, ""},
		{"it and a trial of too few minutes to price a call", small(), 2, 3, 1.17, nil, []string{"legion_linux_k8s alone cost", "do not tell the two costs apart"}, ""},
		{"it and a forecast outside by the trial's minutes", small(), 2.07, 3, 1.17, &neighbourCosts{2.2, 1e-5}, []string{"legion_linux_k8s alone cost", "by the trial's minutes it is"}, ""},
	} {
		p, base := fitTestTrial(t, c.perWork, c.dbs)
		trial := base.ranAlone(1.5, 6e-4)
		trial.Alone[c.run].CPU = 0.5 + c.off*(trial.Alone[c.run].CPU-0.5)
		if c.minutes != nil {
			for i := range 10 {
				r := neighbourAloneMeans{Work: 8 + 0.3*float64(i), Calls: 9800 + 100*float64(i%3)}
				r.CPU = 0.5 + c.minutes.of(r.Work, r.Calls)
				trial.MinuteReadings = append(trial.MinuteReadings, r)
			}
		}
		trial.fit(p)
		trial.raise(p)
		stop := trial.settle(p)
		if c.noFit != "" {
			if !strings.Contains(trial.Fit.NoFit, c.noFit) {
				t.Errorf("%s: the fit is refused for %q, want %q", c.what, trial.Fit.NoFit, c.noFit)
			}
			continue
		}
		if m := trial.Alone[c.run].Miss; trial.Fit.NoFit != "" || m <= 0.1 || m > 0.15 {
			t.Errorf("%s: the run lies %g from the fit, refused for %q, want it over 10%% and taken", c.what, m, trial.Fit.NoFit)
		}
		if (stop != "") != (c.stop != nil) {
			t.Errorf("%s: the trial stops for %q, by %s", c.what, stop, neighbourForecastsText(trial.Forecast))
		}
		for _, want := range c.stop {
			if !strings.Contains(stop, want) {
				t.Errorf("%s stops for %q, want it to name %q", c.what, stop, want)
			}
		}
	}
}

// TestTheFitWeighsEachRunByItsOwnCost: the two costs are the least squares of each run's relative
// error, so a small database's run counts as a large one's: at the fit, moving either cost up or down
// makes the sum of the squares larger.
func TestTheFitWeighsEachRunByItsOwnCost(t *testing.T) {
	p, base := fitTestTrial(t, 2, fitTestDatabases())
	trial := base.ranAlone(1.5, 6e-4)
	for i, off := range []float64{1.04, 0.97, 1.02, 0.95} {
		trial.Alone[i].CPU = 0.5 + off*(trial.Alone[i].CPU-0.5)
	}
	trial.fit(p)
	if trial.Fit == nil || trial.Fit.WorkCPU <= 0 {
		t.Fatalf("the runs give %+v, want a fit", trial.Fit)
	}
	squares := func(work, call float64) float64 {
		var sum float64
		for _, r := range trial.Alone {
			off := (work*r.Work+call*r.Calls)/(r.CPU-0.5) - 1
			sum += off * off
		}
		return sum
	}
	a, b := trial.Fit.WorkCPU, trial.Fit.CallCPU
	for _, by := range []float64{0.999, 1.001} {
		if squares(a*by, b) <= squares(a, b) || squares(a, b*by) <= squares(a, b) {
			t.Errorf("%g and %g give %g, and moving one by %g gives %g and %g, want the least at the fit", a, b, squares(a, b), by, squares(a*by, b), squares(a, b*by))
		}
	}
}

// TestProductionsOwnWorkAndCallsCostBesideTheTarget: at 1.5 CPU seconds a second of work and 600 µs a
// call, a database's 5 s/s in 5,000 calls cost 10.5 of its target of 10. A database of the group with
// no statement to drive counts too, as it does in the target, and in a minute whose reads are moved
// up, the work is the moved work and the calls are production's own.
func TestProductionsOwnWorkAndCallsCostBesideTheTarget(t *testing.T) {
	p, base := fitTestTrial(t, 2, fitTestDatabases())
	undriven := neighbourDatabase{Name: "legion_bet_v2", Group: neighbourGroupDaemons, Target: neighbourDatabaseTarget{ExecMs: everyNeighbourMinute(60e3), Calls: everyNeighbourMinute(60 * 3000)}}
	p.Databases = append(p.Databases, undriven)
	scale := everyNeighbourMinute(1)
	scale[7] = 2
	p.Databases[1].ReadsScale = &scale
	daemons := &p.Groups[1]
	daemons.Databases = append(daemons.Databases, "legion_bet_v2")
	for m := range daemons.CPUTarget {
		daemons.CPUTarget[m] += 2
	}
	daemons.CPUTarget[7] = 30
	trial := base.ranAlone(1.5, 6e-4)
	trial.fit(p)
	if len(trial.ProductionCost) != 2 {
		t.Fatalf("the trial costs production's own work and calls at %+v, want one for each group", trial.ProductionCost)
	}
	broker, own := trial.ProductionCost[0], trial.ProductionCost[1]
	if broker.Group != neighbourGroupBroker || !nearRel(broker.CPU[3], 2.1) || !nearRel(broker.Hour, 1.05) || !nearRel(broker.P95, 1.05) || !nearRel(broker.Peak, 1.05) {
		t.Errorf("broker's own work and calls cost %+v, want 2.1 s/s, 1.05 of its target throughout", broker)
	}
	each, seventh := 1.5*10+6e-4*12000, 1.5*15+6e-4*12000
	if own.Group != neighbourGroupDaemons || !nearRel(own.CPU[3], each) || !nearRel(own.CPU[7], seventh) || !nearRel(own.Hour, (59*each+seventh)/(59*20+30)) || !nearRel(own.P95, each/20) || !nearRel(own.Peak, seventh/30) {
		t.Errorf("the daemons' own work and calls cost %+v, want %g s/s and %g in minute 7, beside 20 and 30", own, each, seventh)
	}
}

// TestEachOutcomeOfATrial: the forecast is 1.05 of each target where a second of work cost 2 CPU
// seconds in the trial, as production's does, and 1.155, over the limit, where it cost 2.2; production's
// own work and calls cost 1.05 of the target at 600 µs a call.
func TestEachOutcomeOfATrial(t *testing.T) {
	const work, call = 1.5, 6e-4
	factors := func(broker, infra, vlx, k8s float64) []fitTestDatabase {
		dbs := fitTestDatabases()
		dbs[0].factor, dbs[1].factor, dbs[2].factor, dbs[3].factor = broker, infra, vlx, k8s
		return dbs
	}
	alone := func(call float64) func(neighbourTrial) neighbourTrial {
		return func(t neighbourTrial) neighbourTrial { return t.ranAlone(work, call) }
	}
	none := func(t neighbourTrial) neighbourTrial { return t }
	ruled := func(names ...string) func(neighbourTrial) neighbourTrial {
		return func(t neighbourTrial) neighbourTrial {
			for _, name := range names {
				t.of(name).Ruling = "dispatch://EX-1/comment/7"
			}
			return t
		}
	}
	for _, c := range []struct {
		what    string
		perWork float64
		dbs     []fitTestDatabase
		with    func(neighbourTrial) neighbourTrial
		outcome string
		stop    []string
	}{
		{"every factor at a bound, none of the runs", 2, factors(1.6, 0.65, 1.6, 1.2), none, neighbourOutcomeBounds, nil},
		{"every factor in bounds, the forecast over a limit", 2.2, factors(1.6, 0.65, 1.6, 1.2), none, neighbourOutcomeBounds, nil},
		{"every factor in bounds, runs that fit nothing", 2, factors(1.2, 1.2, 1.2, 1.2), func(t neighbourTrial) neighbourTrial {
			t = t.ranAlone(work, call)
			t.Alone[1].CPU *= 1.3
			return t
		}, neighbourOutcomeBounds, nil},
		{"a factor of 1.601, the forecast within", 2, factors(1.2, 1.601, 1.2, 1.2), alone(call), neighbourOutcomeStands, nil},
		{"a factor of 2.5, the forecast within", 2, factors(1.2, 2.5, 1.2, 1.2), alone(call), neighbourOutcomeStands, nil},
		{"a factor above 2.5", 2, factors(1.2, 2.501, 1.2, 1.2), alone(call), neighbourOutcomeStop, []string{"legion_infra's is 2.501", "2.5"}},
		{"a factor below 0.65", 2, factors(1.2, 1.2, 0.649, 1.2), alone(call), neighbourOutcomeStop, []string{"legion_vlx's is 0.649", "0.65"}},
		{"no idle minute", 2, factors(1.2, 2, 1.2, 1.2), func(t neighbourTrial) neighbourTrial {
			t = t.ranAlone(work, call)
			t.Idle = nil
			return t
		}, neighbourOutcomeStop, []string{"legion_infra's is 2.000", "minute with no load"}},
		{"a database that did not run alone", 2, factors(1.2, 2, 1.2, 1.2), func(t neighbourTrial) neighbourTrial {
			t = t.ranAlone(work, call)
			t.Alone = t.Alone[:3]
			return t
		}, neighbourOutcomeStop, []string{"legion_linux_k8s alone"}},
		{"none of the runs", 2, factors(1.2, 2, 1.2, 1.2), none, neighbourOutcomeStop, []string{"minute with no load", "broker alone", "legion_vlx alone"}},
		{"no fit, the forecast within", 2, factors(1.2, 2, 1.2, 1.2), func(t neighbourTrial) neighbourTrial {
			t = t.ranAlone(work, call)
			t.Alone[1].CPU *= 1.3
			return t
		}, neighbourOutcomeStop, []string{"no fit", "legion_infra"}},
		{"production's own cost over the target too", 2.2, factors(2, 2, 2, 2), alone(9e-4), neighbourOutcomeStop, []string{"1.200", "1.155", "900.0"}},
		{"production's own cost under the target", 2.2, factors(2, 2, 2, 2), alone(3e-4), neighbourOutcomeStop, []string{"0.900", "1.155"}},
		{"production's own cost at the target", 2.2, factors(2, 2, 2, 2), alone(5e-4), neighbourOutcomeLowered, nil},
		{"production's own cost 10% above it", 2.2, factors(2, 2, 2, 2), alone(7e-4), neighbourOutcomeLowered, nil},
		{"a group over a limit with no factor to lower", 2.2, factors(1.2, 2, 2, 2), alone(call), neighbourOutcomeStop, []string{"no common share", "1.155"}},
		{"a factor below 0.65 once lowered", 5.5, factors(1.7, 1.7, 1.7, 1.7), alone(call), neighbourOutcomeStop, []string{"no common share"}},
		{"a ruling, none of the runs", 2.2, factors(1.2, 3, 1.2, 1.2), ruled("legion_infra"), neighbourOutcomeRuled, nil},
		{"a ruling on one factor of two", 2, factors(1.2, 3, 2, 1.2), ruled("legion_infra"), neighbourOutcomeStop, []string{"legion_vlx's is 2.000"}},
	} {
		p, trial := fitTestTrial(t, c.perWork, c.dbs)
		trial = c.with(trial)
		trial.fit(p)
		stop := trial.settle(p)
		if trial.Outcome != c.outcome || (stop != "") != (c.stop != nil) || (trial.Lowered != nil) != (c.outcome == neighbourOutcomeLowered) {
			t.Errorf("%s: the outcome is %q (%q) with factors lowered %+v, want %q", c.what, trial.Outcome, stop, trial.Lowered, c.outcome)
		}
		for _, want := range c.stop {
			if !strings.Contains(stop, want) {
				t.Errorf("%s stops for %q, want it to name %q", c.what, stop, want)
			}
		}
		if trial.Outcome == neighbourOutcomeLowered {
			continue
		}
		for _, d := range c.dbs {
			if got := trial.of(d.name); !nearRel(got.Factor, d.factor) || !nearRel(got.MinuteFactors[9], d.factor) {
				t.Errorf("%s: %s's factor is %g, want it left at %g", c.what, d.name, got.Factor, d.factor)
			}
		}
	}
}

// TestTheFactorsAboveTheirBoundAreLoweredByOneShare: with a second of work at 2.2 CPU seconds the
// forecast is 1.155 of each target. Broker's factor of 2 takes 1.1 / 1.155 of itself to reach the
// limit of 1.1. The daemons' group holds 1.8 of its 9 s/s of work in databases whose factors stay, so
// the others, one of them too small to have a bound, take a smaller share, and all of them take it. The
// calls stay, so a second of work costs more the less of it there is, and the share is below the
// (1.1 x 9 / 1.155 - 1.8) / 7.2 of a constant cost. Each then does 1.05 times that share of its work,
// and what is missing of production's is said for each and of all the databases' work.
func TestTheFactorsAboveTheirBoundAreLoweredByOneShare(t *testing.T) {
	dbs := []fitTestDatabase{{"broker", neighbourGroupBroker, 1, 2}, {"legion_infra", neighbourGroupDaemons, 6.7, 2},
		{"legion_vlx", neighbourGroupDaemons, 1.8, 1.6}, {"legion_linux_k8s", neighbourGroupDaemons, 0.5, 4}}
	p, trial := fitTestTrial(t, 2.2, dbs)
	trial = trial.ranAlone(1.5, 6e-4)
	trial.fit(p)
	if stop := trial.settle(p); stop != "" || trial.Outcome != neighbourOutcomeLowered || trial.Lowered == nil {
		t.Fatalf("the outcome is %q (%q), want the factors lowered", trial.Outcome, stop)
	}
	low := *trial.Lowered
	share := low.Share
	if share >= (1.1*9/1.155-1.8)/7.2 || share < 0.8 || len(low.ForecastBefore) != 2 || !nearRel(low.ForecastBefore[0].Hour, 1.155) || len(low.Databases) != 3 {
		t.Fatalf("the factors were lowered by %+v, want a share of less than %g of three databases' and the forecast of 1.155 before it", low, (1.1*9/1.155-1.8)/7.2)
	}
	missing := max(0, 1-1.05*share)
	for _, d := range dbs {
		want := d.factor
		if d.factor > neighbourFactorMost {
			want *= share
			i := slices.IndexFunc(low.Databases, func(m neighbourMissingWork) bool { return m.Name == d.name })
			if i < 0 {
				t.Errorf("no missing work is recorded for %s: %+v", d.name, low.Databases)
			} else if m := low.Databases[i]; !nearRel(m.FactorBefore, d.factor) || !nearRel(m.WorkTarget, d.work) ||
				!nearRel(m.Work, 1.05*share*d.work) || !nearRel(m.Missing, missing*d.work) || !nearRel(m.MissingShare, missing) {
				t.Errorf("%s records %+v, want a factor of %g before, %g of its %g s/s of work and %g of it missing", d.name, m, d.factor, 1.05*share*d.work, d.work, missing)
			}
		}
		if got := trial.of(d.name); !nearRel(got.Factor, want) || !nearRel(got.MinuteFactors[30], want) {
			t.Errorf("%s's factor is %g, want %g", d.name, got.Factor, want)
		}
	}
	if !nearRel(low.Missing, missing*8.2) || !nearRel(low.MissingShare, missing*8.2/10) {
		t.Errorf("%g s/s of work is missing, %g of all, want %g and %g", low.Missing, low.MissingShare, missing*8.2, missing*8.2/10)
	}
	if f := trial.Forecast; !nearRel(max(f[1].Hour, f[1].P95, f[1].Peak), 1.1) || f[0].Hour >= f[1].Hour || f[0].least() < 1 {
		t.Errorf("the forecast with the lowered factors is %+v, want the daemons at the limit of 1.1 and broker under it", f)
	}
}

// TestEveryReadIsRaisedByOneShareWhereTheCPUFallsShort: production's own work and calls would cost 0.9
// of the target by the trial, so every read is raised by the one share that brings the CPU to 1.05 of
// it. A tenth of the work is writes, which stay. The calls stay too, so only the work that the reads add
// costs more, at the fit's 1.5 CPU seconds a second. The share is no part of a factor, and goes to every
// minute's reads. A load within its limits takes none, and one that needs more than 1.3 takes 1.3 where
// that brings it to its target. One that stays short of it, or whose runs alone give no fit, stops with
// the reason.
func TestEveryReadIsRaisedByOneShareWhereTheCPUFallsShort(t *testing.T) {
	short := func(of float64) (neighbourProfile, neighbourTrial) {
		p, trial := fitTestTrial(t, 2, fitTestDatabases())
		trial = trial.ranAlone(1.5, 6e-4)
		var ran, calls float64
		for i := range trial.Databases {
			trial.Databases[i].WritesWork = 0.1 * trial.Databases[i].Work
			ran, calls = ran+trial.Databases[i].Work, calls+trial.Databases[i].Calls
		}
		cost := func(work float64) float64 { return 0.5 + 1.5*work + 6e-4*calls }
		for i := range trial.Databases {
			trial.Databases[i].CPU = of * 20 * cost(ran) / cost(10) * trial.Databases[i].Work / ran
		}
		if err := trial.setFactors(p); err != nil {
			t.Fatal(err)
		}
		return p, trial
	}
	p, trial := short(0.9)
	trial.fit(p)
	trial.raise(p)
	if stop := trial.settle(p); stop != "" || trial.Outcome != neighbourOutcomeBounds || trial.Raised == nil {
		t.Fatalf("the outcome is %q (%q) with the reads raised by %+v, want them raised", trial.Outcome, stop, trial.Raised)
	}
	run := 0.9 * 20 / (0.5 + 1.5*10 + 6e-4*10000)
	ran := 1.05 * 10 / 1.2
	share := 1 + (1.05-0.9)*20/run/1.5/(10-0.1*ran)
	if !nearRel(trial.Raised.Share, share) || !nearRel(trial.Raised.ForecastBefore[1].Hour, 0.9) || !nearRel(trial.Forecast[0].Hour, 1.05) || !nearRel(trial.Forecast[1].Peak, 1.05) || trial.Aim != 1 {
		t.Errorf("the reads are raised by %+v to a forecast of %+v, want a share of %g from 0.9 of the target to 1.05", *trial.Raised, trial.Forecast, share)
	}
	for _, d := range trial.Databases {
		if factor := (d.WorkTarget - d.WritesWork) / (d.Work - d.WritesWork); !nearRel(d.Factor, factor) || !nearRel(d.MinuteFactors[30], factor*share) {
			t.Errorf("%s's factor is %g and minute 30's %g, want %g, which makes its work production's, and %g of it", d.Name, d.Factor, d.MinuteFactors[30], factor, share)
		}
	}
	scale := everyNeighbourMinute(1)
	scale[7] = 1.1
	p.Trial, p.Databases[1].ReadsScale = &trial, &scale
	if change := neighbourReadsChange(p); !nearRel(change[0], 0) || !nearRel(change[1], 0.1) {
		t.Errorf("a minute's reads change by %v beside the hour's, want 0 to 0.1, the share left out", change)
	}

	p, trial = short(0.87)
	trial.fit(p)
	trial.raise(p)
	if stop := trial.settle(p); stop != "" || trial.Raised == nil || !nearRel(trial.Raised.Share, 1.3) || trial.Raised.Needed < 1.31 || trial.Forecast[1].Hour < 1.02 || trial.Forecast[1].Hour > 1.049 {
		t.Errorf("a load that needs a little over 1.3 stops for %q with the reads raised by %+v to %+v, want 1.3 and a forecast between its target and 1.05", stop, trial.Raised, trial.Forecast)
	}

	for _, c := range []struct {
		what string
		of   float64
		edit func(t *neighbourTrial)
		stop []string
	}{
		{"production's own cost at its target", 1, func(*neighbourTrial) {}, nil},
		{"a share above 1.3 that stays short of the target", 0.7, func(*neighbourTrial) {}, []string{"0.700", "1.300", "1.785"}},
		{"runs alone that give no fit", 0.9, func(t *neighbourTrial) { t.Alone[1].CPU *= 1.3 }, []string{"no fit"}},
		{"no idle minute", 0.9, func(t *neighbourTrial) { t.Idle = nil }, []string{"minute with no load"}},
	} {
		p, trial := short(c.of)
		c.edit(&trial)
		trial.fit(p)
		trial.raise(p)
		stop := trial.settle(p)
		if trial.Raised != nil || (stop != "") != (c.stop != nil) {
			t.Errorf("%s: the reads are raised by %+v and the trial stops for %q", c.what, trial.Raised, stop)
		}
		for _, want := range c.stop {
			if !strings.Contains(stop, want) {
				t.Errorf("%s stops for %q, want it to name %q", c.what, stop, want)
			}
		}
	}
}

// fitTestBusyMinutes is a load that falls short of its target, whose minutes 40 to 44 have half as much
// work and CPU target again and no more calls. A quarter of broker's work is writes. Its runs alone cost 1.5 CPU seconds a second of work and
// 600 µs a call, and ten of its trial's minutes the costs given.
func fitTestBusyMinutes(t *testing.T, own neighbourCosts) (neighbourProfile, neighbourTrial) {
	t.Helper()
	p, trial := fitTestTrial(t, 2, fitTestDatabases())
	for m := 40; m < 45; m++ {
		for i := range p.Groups {
			p.Groups[i].CPUTarget[m] *= 1.5
		}
		for i := range p.Databases {
			p.Databases[i].Target.ExecMs[m] *= 1.5
		}
	}
	trial = trial.ranAlone(1.5, 6e-4)
	for i := range trial.Databases {
		trial.Databases[i].CPU *= 0.88
	}
	trial.Databases[0].WritesWork = 0.25 * trial.Databases[0].Work
	for i := range 10 {
		r := neighbourAloneMeans{Work: 8 + 0.3*float64(i), Calls: 9800 + 100*float64(i%3)}
		r.CPU = 0.5 + own.of(r.Work, r.Calls)
		trial.MinuteReadings = append(trial.MinuteReadings, r)
	}
	if err := trial.setFactors(p); err != nil {
		t.Fatal(err)
	}
	return p, trial
}

// TestEachMinuteIsRaisedToOneShareOfItsTarget: a busy minute's calls do not rise with its CPU, so its
// reads rise by more than a usual minute's, and the hour, the p95 minute and the highest come to one
// share of their targets, in broker's group too, whose writes stay: its reads make up for them. Where
// the trial's minutes give a call another cost than the runs alone, the minutes are set by a cost
// between the two, and the lowest and the highest figure by either lie equally far from 1.05.
// Costs so far apart that none between them does stop the calibration with both. A call costs nothing
// where the trial's minutes would have it below that.
func TestEachMinuteIsRaisedToOneShareOfItsTarget(t *testing.T) {
	for _, c := range []struct {
		what string
		own  neighbourCosts
		stop []string
	}{
		{"the same costs by both", neighbourCosts{1.5, 6e-4}, nil},
		{"calls at two thirds of the cost in the trial", neighbourCosts{1.7, 4e-4}, nil},
		{"calls at nearly nothing in the trial, and in the runs alone dear", neighbourCosts{2.1, 1e-6}, []string{"the trial's minutes", "the runs alone", "and 1.0 µs a call", "and 600.0 µs a call"}},
		{"calls below nothing in the trial", neighbourCosts{2.2, -1e-4}, []string{"and 0.0 µs a call", "the trial's minutes"}},
	} {
		p, trial := fitTestBusyMinutes(t, c.own)
		trial.fit(p)
		trial.raise(p)
		stop := trial.settle(p)
		if c.stop != nil {
			if trial.Raised != nil || stop == "" {
				t.Errorf("%s: the reads are raised by %+v and the trial stops for %q", c.what, trial.Raised, stop)
			}
			for _, want := range c.stop {
				if !strings.Contains(stop, want) {
					t.Errorf("%s stops for %q, want it to name %q", c.what, stop, want)
				}
			}
			continue
		}
		if stop != "" || trial.Raised == nil || len(trial.Raised.Under) != 2 {
			t.Fatalf("%s: the trial stops for %q with the reads raised by %+v", c.what, stop, trial.Raised)
		}
		for _, f := range trial.Forecast {
			if !nearRel(f.Hour, f.P95) || !nearRel(f.Peak, f.P95) {
				t.Errorf("%s: the forecast is %s, want one share in each", c.what, f)
			}
		}
		r := trial.Raised
		if lowest, highest := neighbourForecastEnds(r.Under); !nearRel(1.05-lowest+1, highest-1.05+1) {
			t.Errorf("%s: the forecasts by both costs go from %g to %g, want the two equally far from 1.05", c.what, lowest, highest)
		}
		if low, high := min(c.own.CallCPU, 6e-4), max(c.own.CallCPU, 6e-4); r.Costs.CallCPU < low-1e-12 || r.Costs.CallCPU > high+1e-12 {
			t.Errorf("%s: the minutes are set by %s, want a call's cost between the two", c.what, r.Costs)
		}
		for _, u := range r.Under {
			for _, f := range u.Forecast {
				if f.least() < 1 || f.over() {
					t.Errorf("%s: by the costs of %s the forecast is %s, outside its limits", c.what, u.What, f)
				}
			}
		}
		var raised, before float64
		for _, d := range trial.Databases {
			for m, k := range d.MinuteFactors {
				work := d.WorkTarget
				if m >= 40 && m < 45 {
					work *= 1.5
				}
				reads := (d.Work - d.WritesWork) / d.WorkTarget * work
				raised, before = raised+k*reads, before+work-d.WritesWork
			}
		}
		broker, infra := trial.Databases[0], trial.Databases[1]
		if !nearRel(raised/before, r.Share) || infra.MinuteFactors[42] <= 1.02*infra.MinuteFactors[30] || broker.MinuteFactors[30]/broker.Factor <= infra.MinuteFactors[30]/infra.Factor {
			t.Errorf("%s: the reads rise by %g over the hour, legion_infra's by %g in a usual minute and %g in a busy one and broker's by %g in a usual one, want the hour's share of %g, more in the busy one and more for broker", c.what, raised/before, infra.MinuteFactors[30]/infra.Factor, infra.MinuteFactors[42]/infra.Factor, broker.MinuteFactors[30]/broker.Factor, r.Share)
		}
	}
}

// TestASecondTrialSetsEachMinuteByTheCostAtItsOwnLoad: a server on which the same load costs 10 or 20%
// more at the hour's CPU than at the first trial's is forecast short of its target by the first trial at
// any share up to 1.3. A second trial at that load tells the growth, what a minute whose statements are
// dearer than the others' costs, and which group's work grows more than the other's. Each group's hour, p95
// minute and highest minute then cost what the forecast says, their middle at the hour's aim. A load that
// stays short at 1.3 stops, by what it cost, as does one of a group that takes too much of the CPU.
func TestASecondTrialSetsEachMinuteByTheCostAtItsOwnLoad(t *testing.T) {
	own := neighbourCosts{1.5, 6e-4}
	for _, c := range []struct {
		what           string
		cost           float64
		grows          float64
		minute, broker float64
		stop           string
	}{
		{"a cost that grows by a tenth", 0.8, 0.1, 1, 1, ""},
		{"one that grows by a seventh", 0.76, 0.14, 1, 1, ""},
		{"one that does not grow", 0.88, 0, 1, 1, ""},
		{"a minute that costs a tenth more", 0.8, 0.1, 1.1, 1, ""},
		{"a group whose work grows by 6% more", 0.8, 0.1, 1, 1.06, ""},
		{"a group whose work grows by a fifth more", 0.8, 0.1, 1, 1.2, "leave a group outside its limits"},
		{"one that grows and stays short", 0.55, 0.1, 1, 1, "a common share of 1.300"},
	} {
		p, trial := fitTestBusyMinutes(t, own)
		for i := range trial.Databases {
			trial.Databases[i].CPU *= c.cost / 0.88
		}
		for i := range trial.MinuteReadings {
			trial.MinuteReadings[i].CPU = c.cost / 0.88 * trial.MinuteReadings[i].CPU
		}
		if err := trial.setFactors(p); err != nil {
			t.Fatal(err)
		}
		trial.fit(p)
		trial.raise(p)
		load, err := trial.forSecond(p)
		if err != nil {
			t.Fatalf("%s: no load for a second trial: %v", c.what, err)
		}
		if c.grows > 0 && (trial.notRaised == "" || !nearRel(load.commonShare(), neighbourCommonShareMost)) {
			t.Errorf("%s: the first trial raises the reads by %g and says %q, want the most and a forecast that is short", c.what, load.commonShare(), trial.notRaised)
		}
		first := 0.0
		for _, r := range trial.MinuteReadings {
			first += r.CPU / float64(len(trial.MinuteReadings))
		}
		var target neighbourMinutes
		for _, g := range p.Groups {
			for m, v := range g.CPUTarget {
				target[m] += v
			}
		}
		perCPU := c.grows / (0.25 * target.sum() / 60)
		grown := neighbourGrowth{FirstCPU: first, LowestCPU: first, HighestCPU: 1e3 * first, Base: 1 - perCPU*first, PerCPU: perCPU, StartMinute: 42, OfLine: []float64{c.minute}}
		costs := func(of neighbourTrial, m int) float64 {
			var work, calls float64
			for _, d := range p.Databases {
				work, calls = work+of.hourWork(d)[m], calls+d.Target.Calls[m]/60
			}
			return grown.cpu(m, trial.loadOf(&own, work, calls))
		}
		second := neighbourSecondTrial{StartMinute: 38, Minutes: 10}
		for m := 38; m < 48; m++ {
			second.Readings = append(second.Readings, neighbourAloneMeans{CPU: costs(load, m)})
		}
		ran := func(of neighbourTrial, d neighbourDatabase) neighbourMinutes {
			if slices.Contains(p.Groups[0].Databases, d.Name) {
				return of.hourWork(d).scaled(c.broker)
			}
			return of.hourWork(d)
		}
		for _, d := range p.Databases {
			at := neighbourSecondDatabase{Name: d.Name}
			for m := 38; m < 48; m++ {
				at.Work, at.WorkTarget = at.Work+ran(load, d)[m]/10, at.WorkTarget+d.workTarget()[m]/10
			}
			second.Databases = append(second.Databases, at)
		}
		trial.takeSecond(p, load, second)
		stop := trial.settle(p)
		if c.stop != "" {
			if !strings.Contains(stop, c.stop) {
				t.Errorf("%s stops for %q, want it to name %q", c.what, stop, c.stop)
			}
			continue
		}
		if stop != "" || trial.Raised == nil || trial.Raised.Growth == nil {
			t.Fatalf("%s: the trial stops for %q with the reads raised by %+v", c.what, stop, trial.Raised)
		}
		lowest, highest := math.Inf(1), 0.0
		for i, g := range p.Groups {
			var cost neighbourMinutes
			for m := range cost {
				var own, all float64
				for _, d := range p.Databases {
					work := ran(trial, d)[m]
					all += work
					if slices.Contains(g.Databases, d.Name) {
						own += work
					}
				}
				cost[m] = costs(trial, m) * own / all
			}
			f := trial.Forecast[i]
			for what, of := range map[string][2]float64{"hour": {cost.sum() / g.CPUTarget.sum(), f.Hour}, "highest minute": {cost[42] / g.CPUTarget[42], f.Peak}} {
				if math.Abs(of[0]-of[1]) > 0.005 {
					t.Errorf("%s: %s's %s then costs %.4f of its target, forecast as %.4f", c.what, g.Name, what, of[0], of[1])
				}
				lowest, highest = min(lowest, of[0]), max(highest, of[0])
			}
		}
		if middle := (lowest + highest) / 2; math.Abs(middle-neighbourTrialAim) > 0.005 && trial.commonShare() < neighbourCommonShareMost-neighbourLimitSlack || lowest < 1 || highest > 1.1 {
			t.Errorf("%s: the hour then costs from %.4f to %.4f of a target, want the middle at %g", c.what, lowest, highest, neighbourTrialAim)
		}
		if share := trial.commonShare(); share < 1 || share > neighbourCommonShareMost+neighbourLimitSlack {
			t.Errorf("%s: the common share is %g, want it from 1 to %g", c.what, share, neighbourCommonShareMost)
		}
	}
}

// TestAProfileTakesASecondTrial: neighbour-profile writes the load of a second trial where the first
// alone stops, takes that run's file, records it, and recomputes the profile from what it holds. A run
// of another load, one with calls unsent and one without the minutes that the hour is judged by are refused.
func TestAProfileTakesASecondTrial(t *testing.T) {
	dir := fitTestSeries(t)
	snapshots, _, _ := neighbourTestSnapshots(t, nil)
	given, _, err := runNeighbourTestProfile(t, dir, storedTestHour, "-catalog-snapshots", snapshots)
	if err != nil {
		t.Fatalf("neighbour-profile: %v", err)
	}
	args := append([]string{"-catalog-snapshots", snapshots, "-trial", neighbourTestTrial(t, given, fitTestWork(t, given, 42, nil))}, fitTestRuns(t, given, nil)...)
	if _, _, err := runNeighbourTestProfile(t, dir, storedTestHour, args...); err == nil || !strings.Contains(err.Error(), "fall short") {
		t.Fatalf("the first trial alone answers %v, want it to stop as short", err)
	}
	load, _, err := runNeighbourTestProfile(t, dir, storedTestHour, append(args, "-for-second-trial")...)
	if err != nil {
		t.Fatalf("neighbour-profile -for-second-trial: %v", err)
	}
	if got := load.Trial.commonShare(); !nearRel(got, neighbourCommonShareMost) {
		t.Errorf("the load of the second trial has a common share of %g, want %g", got, neighbourCommonShareMost)
	}
	ran := func(edit func(f *neighbourCPUFile)) string {
		f := neighbourCPUFile{ProfileSHA256: "the-seconds-profile", Hour: given.Hour, Multiple: given.Multiple, Trial: load.Trial, Minutes: 10, ShareSource: neighbourShareInsights}
		for _, set := range load.Trial.Databases {
			target := neighbourDatabaseRunOf(profileDatabase(t, given, set.Name), given.Instance).CPUTarget
			d := neighbourCPUDatabase{Name: set.Name}
			work := load.Trial.hourWork(profileDatabase(t, given, set.Name))
			for m := range 10 {
				d.CPU[m] = 1.02 * target[m]
				d.WorkUs[m], d.WorkTarget[m] = 1.2*60e6*work[m], 1
				d.CallsScheduled[m], d.CallsSent[m], d.BufferCache[m] = 100, 100, 1000
				f.MeasuredCPU[m] += d.CPU[m]
				f.SentShare[m] = 1
			}
			f.Databases = append(f.Databases, d)
		}
		if edit != nil {
			edit(&f)
		}
		path := filepath.Join(t.TempDir(), "second-cpu.json")
		if err := writeIndentedJSON(path, f); err != nil {
			t.Fatal(err)
		}
		return path
	}
	p, out, err := runNeighbourTestProfile(t, dir, storedTestHour, append(args, "-second-trial", ran(nil))...)
	if err != nil {
		t.Fatalf("neighbour-profile -second-trial: %v", err)
	}
	s := p.Trial.Second
	if s == nil || len(s.Readings) != 10 || !nearRel(s.CommonShare, neighbourCommonShareMost) || s.SHA256 == "" || len(s.Databases) != 4 || !nearRel(s.Databases[0].Work, 1.2*s.Databases[0].WorkForecast) {
		t.Fatalf("the profile records the second trial %+v", s)
	}
	for _, f := range p.Trial.Forecast {
		if f.least() < 1 || f.over() {
			t.Errorf("the forecast is %s, want it within the hour's limits", f)
		}
	}
	check := func() error {
		return runNeighbourProfile([]string{"-series", dir, "-hour", storedTestHour.Format(time.RFC3339), "-check", out, "-catalog-snapshots", snapshots})
	}
	if err := check(); err != nil {
		t.Errorf("the profile does not recompute: %v", err)
	}
	s.Readings[4].CPU *= 0.8
	if err := writeCompactJSON(out, p); err != nil {
		t.Fatal(err)
	}
	if err := check(); err == nil {
		t.Error("a profile whose second trial cost less than it did recomputes")
	}
	for what, edit := range map[string]func(f *neighbourCPUFile){
		"another trial's load": func(f *neighbourCPUFile) {
			other := *f.Trial
			other.Databases = slices.Clone(other.Databases)
			other.Databases[0].MinuteFactors[3] *= 1.1
			f.Trial = &other
		},
		"were sent and answered": func(f *neighbourCPUFile) { f.Databases[0].CallsSent = everyNeighbourMinute(90) },
		"of minute 4's calls":    func(f *neighbourCPUFile) { f.SentShare[4] = 0.9 },
		"all of the server was slow": func(f *neighbourCPUFile) {
			for m := range 10 {
				f.SlowMinutes = append(f.SlowMinutes, neighbourSlowMinute{Minute: m})
			}
		},
		"without minute":              func(f *neighbourCPUFile) { f.StartMinute, f.Minutes = 8, 2 },
		"carries no factor":           func(f *neighbourCPUFile) { f.Trial = nil },
		"blocks came from disk":       func(f *neighbourCPUFile) { f.Databases[0].Disk[4] = 5000 },
		"Cloud Monitoring gives a mi": func(f *neighbourCPUFile) { f.MeasuredCPU[9] = 0 },
	} {
		if _, _, err := runNeighbourTestProfile(t, dir, storedTestHour, append(args, "-second-trial", ran(edit))...); err == nil || !strings.Contains(err.Error(), what) {
			t.Errorf("a second trial that should be refused for %q answers %v", what, err)
		}
	}
}

// TestAProfileHoldsTheMinutesItsTrialSet: neighbour-profile takes the costs of the trial's own minutes
// from its file, writes each statement's calls at its minute's share, and recomputes them from what the
// profile holds, a changed cost refused. Cloud Monitoring's work is even over minutes whose load is not,
// since it covers parts of two, so the work of each is told by the server's time in it. Minute 9, in
// which all of the server was slow, tells no cost.
func TestAProfileHoldsTheMinutesItsTrialSet(t *testing.T) {
	dir := fitTestSeries(t)
	snapshots, _, _ := neighbourTestSnapshots(t, nil)
	given, _, err := runNeighbourTestProfile(t, dir, storedTestHour, "-catalog-snapshots", snapshots)
	if err != nil {
		t.Fatalf("neighbour-profile: %v", err)
	}
	trial := neighbourTestTrial(t, given, func(f *neighbourCPUFile) {
		fitTestWork(t, given, 55, nil)(f)
		var work, calls neighbourMinutes
		for i := range f.Databases {
			d := &f.Databases[i]
			for m := 3; m < 10; m++ {
				uneven := 1 + 0.03*float64(m-6)
				work[m], calls[m] = work[m]+d.WorkUs[m]/60e6*uneven, calls[m]+d.CallsSent[m]
				d.ReadsServerMs[m], d.WritesServerMs[m] = d.ReadsServerMs[m]*uneven, d.WritesServerMs[m]*uneven
			}
		}
		f.SlowMinutes = []neighbourSlowMinute{{Minute: 9, OfOthers: 2.4, Statements: 12}}
		var ran float64
		for _, d := range f.Databases {
			ran += d.CPU[5]
		}
		for i := range f.Databases {
			d := &f.Databases[i]
			for m := 3; m < 10; m++ {
				d.CPU[m] *= (2 + 44*work[m] + 0.1*calls[m]) / ran
			}
			d.CPU[9] *= 1.2
		}
	})
	p, out, err := runNeighbourTestProfile(t, dir, storedTestHour, append([]string{"-catalog-snapshots", snapshots, "-trial", trial}, fitTestRuns(t, given, nil)...)...)
	if err != nil {
		t.Fatalf("neighbour-profile: %v", err)
	}
	r := p.Trial.Raised
	if r == nil || len(r.Under) != 2 || !nearRel(r.Under[0].Costs.CallCPU, 0.14) || !nearRel(r.Under[1].Costs.CallCPU, 0.1) || !nearRel(r.Under[1].Costs.WorkCPU, 44) {
		t.Fatalf("the reads are raised by %+v, want the runs' 50 and 0.14 beside the trial's minutes' 44 and 0.1", r)
	}
	for _, name := range []string{"broker", "legion_infra"} {
		set := trialDatabase(t, p.Trial.Databases, name)
		checkReadsTimesEach(t, profileDatabase(t, given, name), profileDatabase(t, p, name), func(m int) float64 { return set.MinuteFactors[m] })
	}
	if err := runNeighbourProfile([]string{"-series", dir, "-hour", storedTestHour.Format(time.RFC3339), "-check", out, "-catalog-snapshots", snapshots}); err != nil {
		t.Errorf("the profile does not recompute: %v", err)
	}
	p.Trial.Raised.Under[1].Costs.CallCPU *= 2
	if err := writeCompactJSON(out, p); err != nil {
		t.Fatal(err)
	}
	if err := runNeighbourProfile([]string{"-series", dir, "-hour", storedTestHour.Format(time.RFC3339), "-check", out, "-catalog-snapshots", snapshots}); err == nil || !strings.Contains(err.Error(), "the CPU of a call by the trial's minutes") {
		t.Errorf("a profile with another cost of a call answers %v, want it refused by that cost", err)
	}
}

// fitTestSeries has each of the four databases that carry work run statements of its own, so each is a
// large one that runs alone, and doubles the calls of the minute whose CPU is double.
func fitTestSeries(t *testing.T) string {
	t.Helper()
	return writeNeighbourTestSeries(t, func(f *storedTestFixture) {
		for db, exec := range neighbourTestExec {
			f.insights(neighbourSeriesAggCalls, db, map[string]string{"user": "busy-minute"}, everyMinute(0).with(exec/1e4, 7))
		}
		for db, exec := range map[string]float64{"legion_bet_v2": 1e6, "legion_linux_k8s": 0.5e6} {
			labels := map[string]string{"user": db, "query_hash": "own-" + db, "querystring": "select token from claims where token = $1"}
			for file, v := range map[string]float64{neighbourSeriesQueryCalls: 10, neighbourSeriesQueryExec: exec, neighbourSeriesQueryIO: 0, neighbourSeriesQueryLock: 0, neighbourSeriesQueryBlocks: 100, neighbourSeriesQueryRows: 30} {
				f.insights(file, db, labels, everyMinute(v))
			}
		}
	})
}

// fitTestRuns writes the neighbour-cpu files of an idle minute of 2 CPU s/s and of each database alone
// for five minutes, the first of them cold, at 50 CPU seconds a second of work and 0.14 a call, and
// gives the flags that name them. In production the daemons' databases make 100 calls in each second
// of their work, and twice that in the minute of double CPU, so their own work and calls cost
// 50 + 14 x 61/60 of the target's 61 CPU seconds.
func fitTestRuns(t *testing.T, p neighbourProfile, edit func(idle *neighbourCPUFile, alone map[string]*neighbourCPUFile)) []string {
	t.Helper()
	dir := t.TempDir()
	at := time.Date(2026, 12, 22, 17, 0, 0, 0, time.UTC)
	idle := neighbourCPUFile{ProfileSHA256: "the-trials-profile", Hour: p.Hour, Multiple: p.Multiple, Idle: true, WindowStart: at, WindowEnd: at.Add(time.Minute), Minutes: 1}
	idle.CPUSecondsPerSecond[0] = 2
	alone := map[string]*neighbourCPUFile{}
	for db, ran := range map[string][2]float64{"broker": {0.1, 40}, "legion_infra": {0.4, 20}, "legion_bet_v2": {0.3, 60}, "legion_linux_k8s": {0.2, 35}} {
		f := &neighbourCPUFile{ProfileSHA256: "the-trials-profile", Hour: p.Hour, Multiple: p.Multiple, StartMinute: 5, Minutes: 5, Only: []string{db}, ShareSource: neighbourShareInsights}
		d := neighbourCPUDatabase{Name: db}
		for m := 5; m < 10; m++ {
			d.WorkUs[m], d.CallsSent[m], d.Disk[m], d.BufferCache[m] = 60e6*ran[0], ran[1], 10, 990
			f.CPUSecondsPerSecond[m] = 2 + 50*ran[0] + 0.14*ran[1]
			f.MeasuredCPU[m] = f.CPUSecondsPerSecond[m]
		}
		d.Disk[5], d.BufferCache[5], f.CPUSecondsPerSecond[5] = 50, 950, 90
		f.Databases = []neighbourCPUDatabase{d}
		alone[db] = f
	}
	if edit != nil {
		edit(&idle, alone)
	}
	write := func(name string, f neighbourCPUFile) string {
		path := filepath.Join(dir, name)
		if err := writeIndentedJSON(path, f); err != nil {
			t.Fatal(err)
		}
		return path
	}
	var paths []string
	for _, db := range []string{"broker", "legion_infra", "legion_bet_v2", "legion_linux_k8s"} {
		if alone[db] != nil {
			paths = append(paths, write("alone-"+db+".json", *alone[db]))
		}
	}
	return []string{"-idle", write("idle.json", idle), "-alone", strings.Join(paths, ",")}
}

// fitTestWork sets what each database's work was in the trial, by the CPU it is to cost at 61 CPU
// seconds each, and has it send p's calls. By the costs of fitTestRuns, each second of the work that the
// factors aim at then costs perWork in a minute of p's usual calls.
func fitTestWork(t *testing.T, p neighbourProfile, perWork float64, work map[string]float64) func(f *neighbourCPUFile) {
	return func(f *neighbourCPUFile) {
		var ran, aimed, mean, calls float64
		for i := range f.Databases {
			d := &f.Databases[i]
			at61, ok := work[d.Name]
			if !ok {
				at61 = trialReading(t, f, d.Name).CPU[5]
			}
			d.WorkUs = everyNeighbourMinute(at61 / neighbourTestCPUPerWork * 60e6)
			d.CallsSent = profileDatabase(t, p, d.Name).Target.Calls.scaled(1.0 / 60)
			ran += at61 / neighbourTestCPUPerWork
			calls += d.CallsSent[5]
			for m := 3; m < 10; m++ {
				mean += d.CallsSent[m] / 7
			}
			aimed += neighbourTrialAim * d.CPUTarget[5] / neighbourTestCPUPerWork
		}
		cost := func(work, calls float64) float64 { return 2 + 50*work + 0.14*calls }
		for i := range f.Databases {
			d := &f.Databases[i]
			for m := 3; m < 10; m++ {
				d.CPU[m] = d.WorkUs[m] / 60e6 / ran * perWork * aimed * cost(ran, mean) / cost(aimed, calls)
			}
		}
	}
}

// TestATrialTakesItsIdleMinuteAndRunsAlone: with their files, a factor of 20/12 stands without a
// ruling and the profile records each file, what it read over its minutes in memory, and the fit.
// Without them the file holds a stop that names what is missing, with the trial's figures. A file of
// another profile, of no idle minute, of no database alone, of one given twice or with a minute Cloud
// Monitoring had not given is refused by name, and so are the flags without -trial.
func TestATrialTakesItsIdleMinuteAndRunsAlone(t *testing.T) {
	dir := fitTestSeries(t)
	given, _, err := runNeighbourTestProfile(t, dir, storedTestHour)
	if err != nil {
		t.Fatalf("neighbour-profile: %v", err)
	}
	if len(given.TrialWindow.Distances) != 4 {
		t.Fatalf("the fixture's large databases are %v, want four", given.TrialWindow.Distances)
	}
	trial := []string{"-trial", neighbourTestTrial(t, given, fitTestWork(t, given, neighbourTestCPUPerWork, map[string]float64{"legion_infra": 16}))}
	p, _, err := runNeighbourTestProfile(t, dir, storedTestHour, append(trial, fitTestRuns(t, given, nil)...)...)
	if err != nil {
		t.Fatalf("neighbour-profile with the runs alone: %v", err)
	}
	got := p.Trial
	if got.Outcome != neighbourOutcomeStands || !nearRel(trialDatabase(t, got.Databases, "legion_infra").Factor, 20.0/12) || got.Lowered != nil {
		t.Errorf("the trial's outcome is %q with %+v, want legion_infra's 20/12 to stand", got.Outcome, got.Databases)
	}
	if got.Idle == nil || got.Idle.CPU != 2 || got.Idle.SHA256 == "" || got.Idle.WindowEnd.Sub(got.Idle.WindowStart) != time.Minute || len(got.Alone) != 4 || got.Fit == nil ||
		!nearRel(got.Fit.WorkCPU, 50) || !nearRel(got.Fit.CallCPU, 0.14) || len(got.ProductionCost) != 2 || !nearRel(got.ProductionCost[1].Hour, (50+14*61.0/60)/61) {
		t.Fatalf("the profile records the idle minute %+v, runs %+v, fit %+v and production's own cost %+v; want 2 s/s, four runs, 50 and 0.14 and 64/61 of the target", got.Idle, got.Alone, got.Fit, got.ProductionCost)
	}
	for _, r := range got.Alone {
		if r.FitStartMinute != 6 || r.FitMinutes != 4 || r.StartMinute != 5 || r.Minutes != 5 || len(r.DiskShares) != 5 || r.SHA256 == "" || r.CPU > 89 {
			t.Errorf("%s's run records %+v, want its four minutes in memory from minute 6", r.Database, r)
		}
	}

	_, out, err := runNeighbourTestProfile(t, dir, storedTestHour, trial...)
	if err == nil {
		t.Fatal("a factor of 20/12 with none of the runs wrote a profile")
	}
	held, _, err := readStepFile[neighbourTrialHeld](out, "stop", "a stop", false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(held.Stop, "minute with no load") || !strings.Contains(held.Stop, "legion_infra's is 1.667") || held.Trial.Outcome != neighbourOutcomeStop || len(held.Trial.Databases) != 4 {
		t.Errorf("the file holds %+v, want a stop that names the factor and the missing minute, with the trial's figures", held)
	}

	for _, c := range []struct {
		what string
		edit func(idle *neighbourCPUFile, alone map[string]*neighbourCPUFile)
		want []string
	}{
		{"an idle minute of another profile", func(idle *neighbourCPUFile, _ map[string]*neighbourCPUFile) { idle.ProfileSHA256 = "other" }, []string{"-idle", "other"}},
		{"an idle minute that is none", func(idle *neighbourCPUFile, _ map[string]*neighbourCPUFile) { idle.Idle = false }, []string{"-idle", "no idle minute"}},
		{"a run alone of another profile", func(_ *neighbourCPUFile, alone map[string]*neighbourCPUFile) { alone["broker"].ProfileSHA256 = "other" }, []string{"-alone", "other"}},
		{"a run of two databases", func(_ *neighbourCPUFile, alone map[string]*neighbourCPUFile) {
			alone["broker"].Only = []string{"broker", "legion_infra"}
		}, []string{"-alone", "one database alone"}},
		{"one database twice", func(_ *neighbourCPUFile, alone map[string]*neighbourCPUFile) {
			alone["legion_infra"].Only, alone["legion_infra"].Databases[0].Name = []string{"broker"}, "broker"
		}, []string{"-alone", "broker", "twice"}},
		{"a minute with no CPU yet", func(_ *neighbourCPUFile, alone map[string]*neighbourCPUFile) { alone["broker"].MeasuredCPU[9] = 0 }, []string{"-alone", "[9]"}},
		{"work that Query Insights did not give", func(_ *neighbourCPUFile, alone map[string]*neighbourCPUFile) {
			alone["broker"].ShareSource = neighbourShareStatements
		}, []string{"-alone", "Query Insights"}},
	} {
		_, out, err := runNeighbourTestProfile(t, dir, storedTestHour, append(trial, fitTestRuns(t, given, c.edit)...)...)
		if err == nil {
			t.Errorf("%s was taken", c.what)
			continue
		}
		for _, want := range c.want {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%s answered %v, want a refusal naming %q", c.what, err, want)
			}
		}
		if _, err := os.Stat(out); err == nil {
			t.Errorf("%s wrote %s", c.what, out)
		}
	}
	if _, _, err := runNeighbourTestProfile(t, dir, storedTestHour, fitTestRuns(t, given, nil)...); err == nil || !strings.Contains(err.Error(), "go with -trial") {
		t.Errorf("the runs with no trial answered %v, want them refused", err)
	}
}

// TestARunAloneLeavesOutOneMinuteInWhichTheServerWasSlow: a minute in which all of the server was slow,
// and whose CPU no statement explains, leaves the fit as the other minutes give it, where a ruling
// allows it, and the post names it with the fit it would give. It stays in and gives no fit with no
// ruling, where the server was not slow, where its run would keep fewer than three minutes, and where a
// second minute is slow, in that run or another. A slow minute before the blocks are in memory, which
// no fit takes, counts for neither.
func TestARunAloneLeavesOutOneMinuteInWhichTheServerWasSlow(t *testing.T) {
	dir := fitTestSeries(t)
	given, _, err := runNeighbourTestProfile(t, dir, storedTestHour)
	if err != nil {
		t.Fatalf("neighbour-profile: %v", err)
	}
	trial := neighbourTestTrial(t, given, fitTestWork(t, given, neighbourTestCPUPerWork, map[string]float64{"legion_infra": 16}))
	burst := func(minutes ...int) func(f *neighbourCPUFile) {
		return func(f *neighbourCPUFile) {
			for _, m := range minutes {
				f.CPUSecondsPerSecond[m] += 30
				f.SlowMinutes = append(f.SlowMinutes, neighbourSlowMinute{Minute: m, CPU: f.CPUSecondsPerSecond[m], OfOthers: 2.1, Statements: 45})
			}
		}
	}
	const ruling = "dispatch://INFRA-7170/comment/slow"
	snapshots, _, _ := neighbourTestSnapshots(t, nil)
	for _, c := range []struct {
		what   string
		ruling string
		edit   func(f *neighbourCPUFile)
		other  func(f *neighbourCPUFile)
		left   int
	}{
		{"one slow minute", ruling, burst(7), burst(), 7},
		{"one slow minute and one before the fit's", ruling, burst(7), burst(5), 7},
		{"one slow minute with no ruling", "", burst(7), burst(), 0},
		{"CPU that nothing explains at the statements' usual times", ruling, func(f *neighbourCPUFile) { f.CPUSecondsPerSecond[7] += 30 }, burst(), 0},
		{"two slow minutes of one run", ruling, burst(7, 8), burst(), 0},
		{"a slow minute in each of two runs", ruling, burst(7), burst(8), 0},
		{"a slow minute of three", ruling, func(f *neighbourCPUFile) {
			f.Databases[0].Disk[6] = 500
			burst(8)(f)
		}, burst(), 0},
	} {
		runs := fitTestRuns(t, given, func(_ *neighbourCPUFile, alone map[string]*neighbourCPUFile) {
			c.edit(alone["broker"])
			c.other(alone["legion_bet_v2"])
		})
		p, out, err := runNeighbourTestProfile(t, dir, storedTestHour, append([]string{"-trial", trial, "-slow-minute-ruling", c.ruling, "-catalog-snapshots", snapshots}, runs...)...)
		if c.left == 0 {
			if err == nil || !strings.Contains(err.Error(), "no fit") {
				t.Errorf("%s answered %v, want no fit", c.what, err)
			}
			held, _, err := readStepFile[neighbourTrialHeld](out, "stop", "a stop", false)
			if err != nil {
				t.Fatal(err)
			}
			if r := held.Trial.alone("broker"); r.Whole != nil || held.Trial.SlowMinuteRuling != "" {
				t.Errorf("%s left a minute out: %+v by %q", c.what, r, held.Trial.SlowMinuteRuling)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", c.what, err)
		}
		r := p.Trial.alone("broker")
		if r.Whole == nil || len(r.SlowMinutes) != 1 || p.Trial.SlowMinuteRuling != ruling {
			t.Fatalf("%s: the run records %+v by %q, want its one slow minute left out by the ruling", c.what, r, p.Trial.SlowMinuteRuling)
		}
		if m := r.SlowMinutes[0]; m.Minute != c.left || !nearRel(m.CPU, 2+50*0.1+0.14*40+30) || !nearRel(m.OfOthers, 2.1) || !nearRel(r.CPU, 2+50*0.1+0.14*40) || !nearRel(r.Whole.CPU, r.CPU+30.0/4) ||
			!nearRel(p.Trial.Fit.WorkCPU, 50) || !nearRel(p.Trial.Fit.CallCPU, 0.14) || p.Trial.Fit.Whole == nil || p.Trial.Fit.Whole.NoFit == "" {
			t.Fatalf("%s: the run %+v and the fit %+v, want minute %d out, 50 and 0.14, and no fit with it", c.what, r, p.Trial.Fit, c.left)
		}
		if err := runNeighbourProfile([]string{"-series", dir, "-hour", storedTestHour.Format(time.RFC3339), "-check", out,
			"-seed-sizes", neighbourTestFile(t, "seed.csv", neighbourTestSeedSizesCSV), "-catalog-snapshots", snapshots}); err != nil {
			t.Errorf("the profile that leaves the minute out does not recompute: %v", err)
		}
		md := &markdown{}
		renderNeighbourFit(md, neighbourFile{Trial: p.Trial, Groups: p.Groups, Hour: p.Hour, Multiple: p.Multiple})
		for _, want := range []string{"minute 7", "42.600 CPU", "45 statements", "2.1 times", ruling, "that would be no fit"} {
			if !strings.Contains(md.String(), want) {
				t.Errorf("the post of the fit does not name %q:\n%s", want, md)
			}
		}
	}
}

// TestTheCheckRecomputesTheFitTheShareAndTheOutcome: a profile whose factors were lowered by a common
// share holds against its series, and does not where a stored figure of the runs alone, the fit, the
// cost of production's own work and calls, the share, the missing work or the outcome was changed.
func TestTheCheckRecomputesTheFitTheShareAndTheOutcome(t *testing.T) {
	dir := fitTestSeries(t)
	snapshots, _, _ := neighbourTestSnapshots(t, nil)
	seed := neighbourTestFile(t, "seed.csv", neighbourTestSeedSizesCSV)
	given, _, err := runNeighbourTestProfile(t, dir, storedTestHour, "-catalog-snapshots", snapshots)
	if err != nil {
		t.Fatalf("neighbour-profile: %v", err)
	}
	args := append([]string{"-catalog-snapshots", snapshots, "-trial", neighbourTestTrial(t, given, fitTestWork(t, given, 65, map[string]float64{"legion_infra": 16, "broker": 7}))}, fitTestRuns(t, given, nil)...)
	p, path, err := runNeighbourTestProfile(t, dir, storedTestHour, args...)
	if err != nil {
		t.Fatalf("neighbour-profile with a forecast of 1.05 x 65 / 61: %v", err)
	}
	if p.Trial.Outcome != neighbourOutcomeLowered || p.Trial.Lowered.Share >= 1 || len(p.Trial.Lowered.Databases) != 2 {
		t.Fatalf("the trial's outcome is %q, lowered %+v, want legion_infra's and broker's factors lowered", p.Trial.Outcome, p.Trial.Lowered)
	}
	for _, name := range []string{"legion_infra", "broker"} {
		set := trialDatabase(t, p.Trial.Databases, name)
		checkReadsTimesEach(t, profileDatabase(t, given, name), profileDatabase(t, p, name), func(m int) float64 { return set.MinuteFactors[m] })
	}
	check := func(path string) error {
		return runNeighbourProfile([]string{"-series", dir, "-hour", storedTestHour.Format(time.RFC3339), "-check", path, "-seed-sizes", seed, "-catalog-snapshots", snapshots})
	}
	if err := check(path); err != nil {
		t.Fatalf("the profile's own check: %v", err)
	}
	for _, c := range []struct {
		what string
		edit func(t *neighbourTrial)
		want string
	}{
		{"a run's CPU", func(t *neighbourTrial) { t.Alone[0].CPU *= 1.02 }, "CPU of a second of work"},
		{"the idle minute's CPU", func(t *neighbourTrial) { t.Idle.CPU = 3 }, "CPU of a second of work"},
		{"the cost of a call", func(t *neighbourTrial) { t.Fit.CallCPU *= 1.001 }, "CPU of a call"},
		{"a run's miss", func(t *neighbourTrial) { t.Alone[1].Miss = 0.05 }, "legion_infra's run alone"},
		{"production's own cost", func(t *neighbourTrial) { t.ProductionCost[1].Hour = 1.01 }, "daemons's own work and calls"},
		{"the share", func(t *neighbourTrial) { t.Lowered.Share *= 1.01 }, "common share"},
		{"the missing work", func(t *neighbourTrial) { t.Lowered.MissingShare += 0.01 }, "missing"},
		{"the outcome", func(t *neighbourTrial) { t.Outcome = neighbourOutcomeStands }, neighbourOutcomeStands},
		{"runs that no longer fit", func(t *neighbourTrial) { t.Alone[1].CPU *= 1.5 }, "lets no profile be written"},
	} {
		stored, _, err := readNeighbourProfile(path)
		if err != nil {
			t.Fatal(err)
		}
		c.edit(stored.Trial)
		edited := filepath.Join(t.TempDir(), "edited.json")
		if err := writeCompactJSON(edited, stored); err != nil {
			t.Fatal(err)
		}
		if err := check(edited); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("the check of a profile with %s changed answered %v, want a refusal naming %q", c.what, err, c.want)
		}
	}
}

// TestTheComparisonPostsTheFitAndTheMissingWork: what the calibration's hour posts holds each run
// alone beside its fitted cost, the two costs, production's own work and calls beside each group's
// target with what they count, and, where the factors were lowered, the share, the missing work and the
// forecast before it, which the command's log says too.
func TestTheComparisonPostsTheFitAndTheMissingWork(t *testing.T) {
	dbs := fitTestDatabases()
	for i := range dbs {
		dbs[i].factor = 2
	}
	p, trial := fitTestTrial(t, 2.4, dbs)
	trial = trial.ranAlone(1.5, 6e-4)
	trial.fit(p)
	if stop := trial.settle(p); stop != "" {
		t.Fatalf("the trial stops: %s", stop)
	}
	md := renderNeighbourComparison(neighbourFile{Multiple: 10, Groups: p.Groups, Trial: &trial}, neighbourCPUFile{})
	section := neighbourPostSection(t, md, "The cost")
	for _, want := range []string{"1.500 CPU seconds", "600.0 µs", "not drive", "| legion_vlx | 5 | 5.900 | 3.000 | 1500.0 | 5.400 |",
		"| daemons | 18.900 of 18.000 (1.050) | 18.900 of 18.000 (1.050) | 18.900 of 18.000 (1.050) |"} {
		if !strings.Contains(section, want) {
			t.Errorf("the section does not hold %q:\n%s", want, section)
		}
	}
	lowered := neighbourPostSection(t, md, "The lowered")
	share := (1.1/1.26*(0.5+1.5*10.5+6e-4*10000) - 0.5 - 6e-4*10000) / 1.5 / 10.5
	const before = "daemons's 1.260 of its target over the hour"
	for _, want := range []string{"0.821", "| legion_infra | 2.000 | 1.641 | 5.000 | 4.308 | 0.692 | 13.8% |", "13.8% of all", before} {
		if !strings.Contains(lowered, want) {
			t.Errorf("the section does not hold %q (a share of %g):\n%s", want, share, lowered)
		}
	}
	if log := strings.Join(trial.lines(), "\n"); !strings.Contains(log, before) {
		t.Errorf("the log does not hold %q:\n%s", before, log)
	}
	if !nearRel(trial.Lowered.Share, share) {
		t.Errorf("the share is %g, want %g", trial.Lowered.Share, share)
	}
}
