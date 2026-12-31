package main

import (
	"fmt"
	"io"
	"log"
	"math"
	"slices"
	"testing"
	"time"
)

func readTarget(t *testing.T, cfg runConfig, factors string) (perS, windowS float64) {
	t.Helper()
	sched, err := parseSchedule(factors)
	if err != nil {
		t.Fatal(err)
	}
	cfg.duration, cfg.schedule = sched.total(), sched
	st := newStep(cfg, seedFile{}, log.New(io.Discard, "", 0), 0)
	st.openWindow(time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC))
	return st.requestTarget(), sched.total().Seconds()
}

func parsedRouteMix(t *testing.T, text string) routeMix {
	t.Helper()
	mix, err := parseRouteMix("test", text)
	if err != nil {
		t.Fatal(err)
	}
	return mix
}

func wantReadsCriterion(t *testing.T, reads requestsSummary, want verdict) {
	t.Helper()
	step := curveStep{stepData: stepData{sum: summary{Requests: reads}}}
	step.judge()
	if got := step.verdicts[critRequests]; got != want {
		t.Errorf("criterion (b) is %v for a step that sent %v of %v requests/s, want %v", got, reads.SentPerS, reads.TargetPerS, want)
	}
}

func wantReadsJudged(t *testing.T, sent int, target, windowS float64, below bool) {
	t.Helper()
	reads := summarizeRequests(slices.Repeat([]reqRec{{route: "GET /api/v1/projects", status: 200}}, sent), 0, nil, target, windowS)
	if reads.BelowTarget != below {
		t.Errorf("the step sent %v of %v requests/s and reports below_target %t, want %t", reads.SentPerS, reads.TargetPerS, reads.BelowTarget, below)
	}
	want := verdictOK
	if below {
		want = verdictFail
	}
	wantReadsCriterion(t, reads, want)
}

func TestAConstantReadRatePassesAtNinetyFivePercentHoweverItsScheduleIsSplit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		requests float64
		factors  string
		sent     int
		below    bool
	}{
		{"unsplit-855", 100, "1x:9s", 855, false},
		{"split-855", 100, "1x:7s,1x:1s,1x:1s", 855, false},
		{"fractional-split-855", 100, "1x:8.3s,1x:700ms", 855, false},
		{"unsplit-854", 100, "1x:9s", 854, true},
		{"split-854", 100, "1x:7s,1x:1s,1x:1s", 854, true},
		{"fractional-split-854", 100, "1x:8.3s,1x:700ms", 854, true},
		{"decimal-rate-unsplit-1121", 11.8, "1x:100s", 1121, false},
		{"decimal-rate-split-1121", 11.8, "1x:89s,1x:11s", 1121, false},
		{"decimal-rate-unsplit-1120", 11.8, "1x:100s", 1120, true},
		{"decimal-rate-split-1120", 11.8, "1x:89s,1x:11s", 1120, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			target, windowS := readTarget(t, runConfig{requests: tc.requests}, tc.factors)
			wantReadsJudged(t, tc.sent, target, windowS, tc.below)
		})
	}
}

func TestAReadRateHeldForTheWholeWindowIsItsOwnTarget(t *testing.T) {
	t.Parallel()
	total, baseline := 150.8, 60.0
	loop := total - baseline
	target, windowS := readTarget(t, runConfig{requests: loop}, "1x:100s")
	sent := slices.Repeat([]reqRec{{route: "GET /api/v1/projects", status: 200}}, 8626)
	reads := summarizeRequests(sent, 0, nil, target, windowS)
	if reads.TargetPerS != loop || reads.BelowTarget {
		t.Errorf("a step of %v requests/s that sent %v has target %v and below_target %t, want its own rate and false", loop, reads.SentPerS, reads.TargetPerS, reads.BelowTarget)
	}
}

func TestAStepPassesAtNinetyFivePercentOfWhatItsJudgedSpansPlan(t *testing.T) {
	t.Parallel()
	const warmup = 20 * time.Second
	shared := parsedRouteMix(t, "10 loop agent GET /api/v1/issues/{key}/comments\n45 loop agent GET /api/v1/projects group=1\n45 loop agent GET /api/v1/issues/{key} group=2")
	unequal := parsedRouteMix(t, "1 loop agent GET /api/v1/projects group=1\n3 loop agent GET /api/v1/issues/{key} group=2")
	twoPopulations := runConfig{bothSeeds: true, loop: &loopSeed{}, requests: 12.4, baselineRequests: 4.3}
	routeGroups := runConfig{requests: 100, warmup: warmup, groupWarmup: warmup, routes: shared}
	besideGroups := runConfig{bothSeeds: true, loop: &loopSeed{}, requests: 11.8, baselineRequests: 11.8,
		warmup: warmup, groupWarmup: warmup, routes: shared}
	for _, tc := range []struct {
		name    string
		cfg     runConfig
		factors string
		enough  int
	}{
		{"two-populations", twoPopulations, "1x:100s", 1178},
		{"two-populations-split", twoPopulations, "1x:89s,1x:11s", 1178},
		{"varying-rate", runConfig{requests: 11.8}, "1x:89s,2x:5.5s", 1121},
		{"route-groups-one-factor", routeGroups, "1x:100s", 4180},
		{"route-groups-equal-factors", routeGroups, "1x:89s,1x:11s", 4180},
		{"route-groups-varying-without-warm-up", runConfig{requests: 100, routes: unequal}, "1x:50s,2x:50s", 8313},
		{"beside-route-groups-equal-factors", besideGroups, "1x:44.5s,1x:70s,1x:5.5s", 1121},
		{"beside-route-groups-varying", besideGroups, "1x:44.5s,1x:5.5s,3x:20s,1x:44.5s,1x:5.5s", 1121},
	} {
		for _, end := range []struct {
			sent  int
			below bool
		}{{tc.enough, false}, {tc.enough - 1, true}} {
			t.Run(fmt.Sprintf("%s-%d", tc.name, end.sent), func(t *testing.T) {
				t.Parallel()
				target, windowS := readTarget(t, tc.cfg, tc.factors)
				wantReadsJudged(t, end.sent, target, windowS, end.below)
			})
		}
	}
}

func TestAStepJudgedForItsWholeWindowKeepsItsConfiguredTarget(t *testing.T) {
	t.Parallel()
	const (
		perS    = 1846.4
		warmup  = 20 * time.Second
		factors = "3x:397s,1x:261s,0.5x:138s,1x:104s"
		enough  = 2850380
	)
	one := parsedRouteMix(t, "1 loop agent GET /api/v1/projects group=1")
	two := parsedRouteMix(t, "1 loop agent GET /api/v1/projects group=1\n1 loop agent GET /api/v1/issues/{key} group=2")
	oneToTwo := parsedRouteMix(t, "1 loop agent GET /api/v1/projects group=1\n2 loop agent GET /api/v1/issues/{key} group=2")
	for _, tc := range []struct {
		name    string
		cfg     runConfig
		factors string
		enough  int
	}{
		{"one-route-group", runConfig{requests: perS, warmup: warmup, groupWarmup: warmup, routes: one}, factors, enough},
		{"beside-one-route-group", runConfig{bothSeeds: true, loop: &loopSeed{}, requests: perS, baselineRequests: perS,
			warmup: warmup, groupWarmup: warmup, routes: one}, factors, enough},
		{"beside-route-groups-without-warm-up", runConfig{bothSeeds: true, loop: &loopSeed{}, requests: perS, baselineRequests: perS, routes: two}, factors, enough},
		{"equal-route-groups-without-warm-up", runConfig{requests: 2 * perS, routes: two}, factors, enough},
		{"unequal-route-groups-with-one-mean-factor", runConfig{requests: 100.4, routes: oneToTwo}, "1x:100s,2x:350s,1x:100s,2x:350s", 76304},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			target, windowS := readTarget(t, tc.cfg, tc.factors)
			for sent, want := range map[int]verdict{tc.enough: verdictOK, tc.enough - 1: verdictFail} {
				wantReadsCriterion(t, requestsSummary{TargetPerS: target, Sent: sent, OK2xx: sent, SentPerS: float64(sent) / windowS}, want)
			}
		})
	}
}

func TestRequestTargetsKeepNonfiniteDerivedArithmeticExplicit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		routes   string
		factors  string
		requests float64
		want     float64
	}{
		{"scheduled-rate", "1e-300 loop agent GET /api/v1/projects group=1\n1e30 loop agent GET /api/v1/issues/{key} group=2", "2e307x:1s,1x:1s", 10, 5e307},
		{"running-weight", "1e308 loop agent GET /api/v1/projects group=1\n1e308 loop agent GET /api/v1/issues/{key} group=1", "", 0, math.NaN()},
		{"total-weight", "1e308 loop agent GET /api/v1/projects group=1\n1.5e308 loop agent GET /api/v1/issues/{key} group=2", "1x:1s,2x:1s", 0, math.NaN()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sched, err := parseSchedule(tc.factors)
			if err != nil {
				t.Fatal(err)
			}
			st := newStep(runConfig{requests: tc.requests, routes: parsedRouteMix(t, tc.routes),
				duration: 2 * time.Second, schedule: sched}, seedFile{}, log.New(io.Discard, "", 0), 0)
			st.openWindow(time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC))
			for _, target := range []float64{st.populationRequestTarget(st.pops[0]), st.requestTarget()} {
				if target != tc.want && !(math.IsNaN(target) && math.IsNaN(tc.want)) {
					t.Errorf("target %v, want %v", target, tc.want)
				}
			}
		})
	}
}
