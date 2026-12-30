package cievents

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
)

const (
	reconcileLeasePeriod = reconcileInterval - reconcileInterval/10
	gitHubReadTimeout    = 20 * time.Second
	extrasUnder          = 40
	extrasPerPass        = 60
	lateExtrasPerWindow  = 3000
	readersOfTheForecast = 6
	mostOfTheForecast    = 1000
	gitHubRateWindow     = time.Hour
)

type ruleMoment struct {
	repairMoment
	now        time.Time
	rest       bool
	share      int
	extras     int
	began      time.Time
	found      githubrate.Window
	foundOwn   int
	othersToGo int
	served     bool
	periodEnds time.Time
}

type readForm struct {
	name      string
	readers   int
	wholePass bool
}

var (
	oneInThePass      = readForm{name: "one read in the whole pass", readers: 1, wholePass: true}
	oneEach           = readForm{name: "one read for each installation", readers: 1}
	sixEach           = readForm{name: "six reads for each installation", readers: readersOfTheForecast}
	formsThatMayServe = []readForm{oneEach, oneInThePass}
)

type recoveryRule struct {
	name          string
	form          readForm
	room          func(ruleMoment) int
	extra         func(ruleMoment) int
	afterTheLease bool
	foresees      bool
	isMain        bool
	asksOnce      bool
	stopsWhole    bool
	batches       bool
	neverAlone    bool
}

func (r recoveryRule) String() string {
	if r.isMain {
		return r.name
	}
	name := r.name + ", " + r.form.name
	if r.batches {
		name += ", statuses in batches"
	}
	if r.neverAlone {
		name += " and never alone"
	}
	return name
}

func roomUnder(m ruleMoment, percent int) int {
	if !m.counted {
		return 0
	}
	return max(m.window.Limit*percent/100-m.window.Used-int(m.outstanding), 0)
}

func mainRule() recoveryRule {
	return recoveryRule{name: "main", form: oneInThePass, isMain: true, room: func(m ruleMoment) int {
		return min(roomUnder(m, CIRepairUsedCeiling), max(m.share-m.sent, 0))
	}}
}

func branchRule(form readForm) recoveryRule {
	return recoveryRule{name: "this branch", form: form, room: func(m ruleMoment) int { return repairRoom(m.repairMoment) }}
}

func extrasAfterEachHundred(form readForm) recoveryRule {
	rule := branchRule(form)
	rule.name = "60 extras after each hundred"
	rule.extra = func(m ruleMoment) int {
		if !m.rest || m.passesBegun >= CIRepairPassesPerHour {
			return 0
		}
		return min(roomUnder(m, extrasUnder), extrasPerPass-m.extras)
	}
	return rule
}

func extrasBeforeTheReset(form readForm) recoveryRule {
	rule := branchRule(form)
	rule.name = "extras after the last pass before the reset"
	rule.afterTheLease = true
	rule.extra = func(m ruleMoment) int {
		if !m.rest || m.passesBegun >= CIRepairPassesPerHour || !m.served || m.window.Reset.After(m.periodEnds) ||
			!m.now.Before(m.window.Reset.Add(-gitHubReadTimeout)) {
			return 0
		}
		return min(roomUnder(m, extrasUnder), lateExtrasPerWindow-m.extras)
	}
	return rule
}

func everyWindowUnder(percent int) recoveryRule {
	return recoveryRule{name: fmt.Sprintf("every window under %d%%", percent), form: sixEach, foresees: true, room: func(m ruleMoment) int {
		return max(roomUnder(m, percent)-m.othersToGo, 0)
	}}
}

func forecastRoom(w githubrate.Window, own int, now time.Time, interval time.Duration) int {
	if w.Limit <= 0 || w.Used <= 0 || !w.Reset.After(now) || interval <= 0 {
		return CIRepairReadsPerPass
	}
	headroom := float64(repairCeiling(w) - w.Used)
	if headroom <= 0 {
		return 0
	}
	until := w.Reset.Sub(now)
	elapsed := max(gitHubRateWindow-until, interval)
	reserve := float64(max(w.Used-own, 0)) * float64(until) / float64(elapsed)
	passes := math.Ceil(float64(until) / float64(interval))
	spend := math.Floor((headroom - reserve) / passes)
	return int(min(max(spend, CIRepairReadsPerPass), mostOfTheForecast, headroom))
}

func forecastRule() recoveryRule {
	return recoveryRule{name: "100 to 1,000 by a forecast", form: sixEach, asksOnce: true, stopsWhole: true, room: func(m ruleMoment) int {
		return min(roomUnder(m, CIRepairUsedCeiling), max(forecastRoom(m.found, m.foundOwn, m.began, reconcileInterval)-m.sent, 0))
	}}
}

func rulesThatMayServe() []recoveryRule {
	var rules []recoveryRule
	for _, rule := range []func(readForm) recoveryRule{branchRule, extrasBeforeTheReset, extrasAfterEachHundred} {
		for _, form := range formsThatMayServe {
			rules = append(rules, rule(form))
		}
	}
	return rules
}

func comparedRules() []recoveryRule {
	return append(rulesThatMayServe(), branchRule(sixEach), everyWindowUnder(40), everyWindowUnder(50), forecastRule())
}

//go:embed testdata/repair_passes.txt
var recordedPasses string

const (
	recordedPassesLast = 7 * 24 * time.Hour
	firstPassIntoLease = 267 * time.Second
)

type leasedPass struct {
	at, cut time.Duration
}

func (p leasedPass) periodEnds() time.Duration {
	return ((p.at+firstPassIntoLease)/reconcileLeasePeriod+1)*reconcileLeasePeriod - firstPassIntoLease
}

func productionPasses(t *testing.T) []leasedPass {
	t.Helper()
	seconds := func(text string) time.Duration {
		at, err := strconv.ParseFloat(text, 64)
		if err != nil {
			t.Fatalf("testdata/repair_passes.txt: %v", err)
		}
		return time.Duration(at * float64(time.Second))
	}
	var passes []leasedPass
	for line := range strings.Lines(recordedPasses) {
		began, cut, wasCut := strings.Cut(strings.TrimSpace(line), " cut ")
		pass := leasedPass{at: seconds(began)}
		if wasCut {
			pass.cut = seconds(cut)
		}
		passes = append(passes, pass)
	}
	return passes
}

type callersLoad struct {
	name     string
	restA    int
	restB    int
	decides  bool
	graphQLA int
	graphQLB int
}

const (
	graphQLLimitA = 10000
	graphQLLimitB = 12500
)

var servingLoad = callersLoad{name: "the callers that run while the lane serves", restA: 2359, restB: 1520, graphQLA: 1971, graphQLB: 684, decides: true}

var recoveryLoads = []callersLoad{
	servingLoad,
	{name: "the same hours with the CI loops of a lane that does not serve", restA: 5391, restB: 8342},
	{name: "the running build with results that read CI from GitHub", restA: 7950, restB: 6853},
	{name: "the seven days' peak with a one-off import", restA: 15652, restB: 4159},
	{name: "the seven days' peak of an older build", restA: 13192, restB: 4159},
}

type recoveryDrainRow struct {
	Rule              string   `json:"rule"`
	Load              string   `json:"load"`
	Decides           bool     `json:"decides"`
	OthersA           int      `json:"others_a_per_hour"`
	OthersB           int      `json:"others_b_per_hour"`
	OthersPastCeiling bool     `json:"others_alone_pass_60_percent"`
	Runs              int      `json:"runs"`
	LateRuns          int      `json:"late_runs"`
	FirstLate         string   `json:"first_late,omitempty"`
	LeastLeftHours    *float64 `json:"least_left_hours,omitempty"`
	LongestDrainHours float64  `json:"longest_drain_hours"`
	Undrained         int      `json:"runs_not_drained_in_200_hours"`
	FullestA          int      `json:"fullest_window_a"`
	FullestB          int      `json:"fullest_window_b"`
	OwnA              int      `json:"most_own_in_a_window_a"`
	OwnB              int      `json:"most_own_in_a_window_b"`
	RequestsPerObject float64  `json:"requests_per_object"`
}

// What each recovery rule leaves unread of the outage of
// TestAPeakOutageDrainsInsideTheReceiptsLifeAndTheOldCapDoesNot, one line of JSON for each rule and
// load. The passes run when production's delivery reconcile ran them in seven days
// (testdata/repair_passes.txt), from two resume times and two places in the hour of GitHub's limit,
// or from twelve and four with CI_REPAIR_HISTORIES above 1. After the seven days the same passes come
// again.
//
// The file holds one pass a line, in seconds from the first one's start: "at", or "at cut end" for a
// pass that a deploy cut short. To read such a file again, take Dispatch's log lines "dispatch duty:
// leased pass ran" with lease=delivery-reconcile, whose due is the start, and "dispatch duty: leased
// pass cut short by shutdown", whose own time is the cut. A cut pass logs no start: it is the
// process's earlier line of this lease and the wait of 4 minutes 30 seconds to 5 minutes, here the
// middle of those. The first pass began 267 seconds into its lease period.
//
// A load is what the other callers send GitHub's REST core limit in their busiest hour, for
// installations A and B, spread evenly over the hour: the increase over 1 hour of
// envoy_dispatch_github_requests_total{resource="core"}. The first load decides whether a rule drains
// in time: the hours to 17:05Z for A and 18:20Z for B on 29 December 2026, without the callers that
// stop once the CI lane serves (ci_reconcile, ci_verify, ci_results_repair), and with 30 requests for
// results, which then reads CI from the record. No commit status is among the lost objects, so the
// drain says nothing about GraphQL.
//
// The rules "every window under 40%" and "every window under 50%" know what the other callers will
// send before the reset, which no pass can know: they show the most that such a line can give.
//
// The test fails if a request leaves at 60% of the limit or more, or if main, which reads one hundred
// for both installations, drains in time: then the rows could not tell the rules apart.
func TestWhatEachRecoveryPolicyLeavesUnread(t *testing.T) {
	t.Parallel()
	const oldest, lost = 72*time.Hour - 24*time.Hour - time.Hour, 13 * time.Hour
	passes := productionPasses(t)
	resumes, phases := []time.Duration{0, 48 * time.Hour}, []time.Duration{0, 30 * time.Minute}
	if recoveryDraws(t) > 1 {
		resumes, phases = nil, []time.Duration{0, 15 * time.Minute, 30 * time.Minute, 45 * time.Minute}
		for at := time.Duration(0); at < 96*time.Hour; at += 8 * time.Hour {
			resumes = append(resumes, at)
		}
	}
	rules := append([]recoveryRule{mainRule()}, comparedRules()...)
	rows, pastCeiling := make([]recoveryDrainRow, len(recoveryLoads)*len(rules)), make([]bool, len(recoveryLoads)*len(rules))
	eachInParallel(len(rows), func(i int) {
		load, rule := recoveryLoads[i/len(rules)], rules[i%len(rules)]
		installations := []drainInstallation{
			{name: "A", objects: 96275, othersPerHour: load.restA, repositories: 22},
			{name: "B", objects: 13725, othersPerHour: load.restB, repositories: 4},
		}
		row, leastLeft := recoveryDrainRow{Rule: rule.String(), Load: load.name, Decides: load.decides, OthersA: load.restA, OthersB: load.restB,
			OthersPastCeiling: load.restA >= ceilingUsed || load.restB >= ceilingUsed}, math.Inf(1)
		for _, resume := range resumes {
			for _, into := range phases {
				got := drainOutage(installations, rule, recordedDrain(passes, resume), into, oldest, lost)
				row.Runs++
				if got.late != "" {
					row.LateRuns++
					if row.FirstLate == "" {
						row.FirstLate = got.late
					}
				}
				if !got.done {
					row.Undrained++
				}
				leastLeft = min(leastLeft, hours(got.leastLeft))
				row.LongestDrainHours = max(row.LongestDrainHours, hours(got.took))
				row.FullestA, row.FullestB = max(row.FullestA, got.peakTotal[0]), max(row.FullestB, got.peakTotal[1])
				row.OwnA, row.OwnB = max(row.OwnA, got.peakOwn[0]), max(row.OwnB, got.peakOwn[1])
				row.RequestsPerObject = max(row.RequestsPerObject, math.Round(got.requestsPerObject()*1e4)/1e4)
				pastCeiling[i] = pastCeiling[i] || got.pastCeiling
			}
		}
		if row.Undrained == 0 {
			row.LeastLeftHours = &leastLeft
		}
		rows[i] = row
	})
	for i, row := range rows {
		line, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		t.Log(string(line))
		if pastCeiling[i] {
			t.Errorf("%s, %s: a request of the repair left at or past 60%% of 15,000", row.Rule, row.Load)
		}
		if rules[i%len(rules)].isMain && row.LateRuns != row.Runs {
			t.Errorf("control: main applied every object in time in %d of %d runs of %s", row.Runs-row.LateRuns, row.Runs, row.Load)
		}
	}
}

func hours(d time.Duration) float64 {
	return math.Round(d.Hours()*10) / 10
}

func recordedDrain(passes []leasedPass, resume time.Duration) drainPasses {
	next := 0
	for passes[next].at < resume {
		next++
	}
	return drainPasses{readTakes: 300 * time.Millisecond, next: func(ended time.Duration) drainPass {
		for {
			round := time.Duration(next/len(passes)) * recordedPassesLast
			pass := passes[next%len(passes)]
			next++
			if at := pass.at + round - resume; at >= ended {
				found := drainPass{at: at, periodEnds: pass.periodEnds() + round - resume}
				if pass.cut != 0 {
					found.cut = pass.cut + round - resume
				}
				return found
			}
		}
	}}
}
