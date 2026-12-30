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
)

const (
	reconcileLeasePeriod = reconcileInterval - reconcileInterval/10
	gitHubReadTimeout    = 20 * time.Second
	gitHubRateWindow     = time.Hour
	readersInAControl    = 6
	mainReadsPerPass     = 100
	ceilingOnMain        = 60
)

type ruleMoment struct {
	repairMoment
	total int
}

type recoveryRule struct {
	name              string
	openOfSix         int
	places            int
	readers           int
	isMain            bool
	lists             bool
	batches           bool
	needs             bool
	neverAlone        bool
	listsForOne       bool
	dropsAFailedQuery bool
	mostPublished     int
	countRule
}

func (r recoveryRule) String() string {
	name := r.name
	if !r.isMain && r.openOfSix > 0 {
		name += fmt.Sprintf(", %d of 6 for open pull requests", r.openOfSix)
	}
	if !r.isMain && r.places != CIRepairReadsPerPass {
		name += fmt.Sprintf(", %d places", r.places)
	}
	return name
}

func (r recoveryRule) room(m ruleMoment) int {
	if r.isMain {
		return min(m.window.Limit*ceilingOnMain/100-m.window.Used, r.places-m.total)
	}
	m.sent += CIRepairReadsPerPass - r.places
	return repairRoom(m.repairMoment)
}

func (r recoveryRule) placesLeft(p *modelPass, account int) int {
	if r.isMain {
		return r.places - p.total
	}
	return passRoom(p.sent[account]+CIRepairReadsPerPass-r.places, p.passesBegun)
}

func mainRule() recoveryRule {
	return recoveryRule{name: "main", isMain: true, places: mainReadsPerPass, readers: 1}
}

func singleReads() recoveryRule {
	return recoveryRule{name: "single reads", places: CIRepairReadsPerPass, readers: 1, needs: true, countRule: theCountRule()}
}

func theCountRule() countRule {
	return countRule{life: knownCountLife, stopsAt: countStopsAt}
}

func theRule() recoveryRule {
	return listsAndBatches(openTurnsOfSix)
}

func listsAndBatches(openOfSix int) recoveryRule {
	return recoveryRule{name: "lists and batches", openOfSix: openOfSix, places: CIRepairReadsPerPass, readers: 1, lists: true, batches: true, needs: true,
		mostPublished: lostBytesPerPass, countRule: theCountRule()}
}

func withPlaces(rule recoveryRule, places int) recoveryRule {
	rule.places = places
	return rule
}

// The bytes of one published message in its short form. Nobody measured a status, which has the most
// bytes that another kind has.
var messageBytes = [...]int{workflowRun: 1618, checkSuite: 1561, checkRun: 1603, workflowJob: 1402, commitStatus: 1618}

func withMostPublished(rule recoveryRule, most int) recoveryRule {
	rule.name += fmt.Sprintf(", %d bytes in a pass", most)
	rule.mostPublished = most
	return rule
}

func listsForOne(rule recoveryRule) recoveryRule {
	rule.name += ", a list for one lost object"
	rule.listsForOne = true
	return rule
}

func dropsAFailedQuery(rule recoveryRule) recoveryRule {
	rule.name += ", a failed query drops its statuses"
	rule.dropsAFailedQuery = true
	return rule
}

func listFor(kind objectKind) repairRequest {
	return [...]repairRequest{workflowRun: listRuns, checkSuite: listSuites, checkRun: listChecks, workflowJob: listChecks}[kind]
}

func neverAlone(rule recoveryRule) recoveryRule {
	rule.name += ", a failed group never alone"
	rule.neverAlone = true
	return rule
}

func sixReaders(rule recoveryRule) recoveryRule {
	rule.name += ", six readers"
	rule.readers = readersInAControl
	return rule
}

func withCountRule(rule recoveryRule, name string, change func(*countRule)) recoveryRule {
	rule.name += ", " + name
	change(&rule.countRule)
	return rule
}

func seconds(of ...float64) (times []time.Duration) {
	for _, s := range of {
		times = append(times, time.Duration(s*float64(time.Second)))
	}
	return times
}

var measuredTimes = [statusQuery + 1][]time.Duration{
	readAlone:   seconds(0.3),
	listRuns:    seconds(1.62, 1.81, 1.82, 1.90, 1.90, 2.00, 2.08, 2.18, 2.22, 2.49),
	listSuites:  seconds(0.29, 0.32, 0.33, 0.38, 0.38, 0.39, 0.42, 0.49, 0.60, 0.73),
	listChecks:  seconds(0.32, 0.40, 0.42, 0.49, 0.51, 0.62, 0.69, 0.70, 0.79, 1.20),
	listJobs:    seconds(0.49, 0.97, 1.10, 1.15, 1.39, 1.51, 1.69, 1.80, 1.98, 3.09),
	statusQuery: seconds(0.5),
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
	secondsOf := func(text string) time.Duration {
		at, err := strconv.ParseFloat(text, 64)
		if err != nil {
			t.Fatalf("testdata/repair_passes.txt: %v", err)
		}
		return time.Duration(at * float64(time.Second))
	}
	var passes []leasedPass
	for line := range strings.Lines(recordedPasses) {
		began, cut, wasCut := strings.Cut(strings.TrimSpace(line), " cut ")
		pass := leasedPass{at: secondsOf(began)}
		if wasCut {
			pass.cut = secondsOf(cut)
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
	graphQLLimitA = 12500
	graphQLLimitB = 10000
)

var beyondDispatch = timedCaller{every: 15 * time.Minute, lasts: 4 * time.Minute, requests: 750}

var servingLoad = callersLoad{name: "the callers that run while the lane serves", restA: 1520, restB: 2359, graphQLA: 684, graphQLB: 1971, decides: true}

var recoveryLoads = []callersLoad{
	servingLoad,
	{name: "the same hours with the CI loops of a lane that does not serve", restA: 8342, restB: 5391},
	{name: "the running build with results that read CI from GitHub", restA: 6853, restB: 7950},
	{name: "the seven days' peak with a one-off import", restA: 4159, restB: 15652},
	{name: "the seven days' peak of an older build", restA: 4159, restB: 13192},
}

type outageRow struct {
	Rule          string         `json:"rule"`
	Places        int            `json:"places"`
	Load          string         `json:"load"`
	Decides       bool           `json:"decides"`
	Runs          int            `json:"runs"`
	LateRuns      int            `json:"late_runs"`
	FirstLate     string         `json:"first_late,omitempty"`
	Undrained     int            `json:"runs_not_drained"`
	OpenHours     [2]float64     `json:"open_heads_read_after_hours"`
	AllHours      [2]float64     `json:"all_read_after_hours"`
	LeftHours     [2]float64     `json:"hours_left_at_the_last_object"`
	LeastLeft     float64        `json:"least_hours_left"`
	Unfinished    int            `json:"most_passes_with_places_left"`
	Passes        int            `json:"most_passes"`
	RESTPerHour   [2]float64     `json:"rest_an_hour"`
	GraphQL       [2]float64     `json:"graphql_an_hour"`
	MostREST      [2]int         `json:"most_rest_in_an_hour"`
	MostGraphQL   [2]int         `json:"most_graphql_in_an_hour"`
	FullestWindow [2]int         `json:"fullest_rest_window"`
	MostPublished int            `json:"most_bytes_published_in_a_pass"`
	MostUsed      [2][2]int      `json:"most_used_at_a_request_rest_and_graphql"`
	SinceNamed    sentSinceNamed `json:"sent_since_the_known_count_was_named"`
}

type outageStart struct {
	resume, into time.Duration
}

func outageStarts(phases ...time.Duration) (starts []outageStart) {
	for _, resume := range []time.Duration{0, 48 * time.Hour} {
		for _, into := range phases {
			starts = append(starts, outageStart{resume: resume, into: into})
		}
	}
	return starts
}

func everyTwelveHours() (starts []outageStart) {
	for resume := time.Duration(0); resume < recordedPassesLast; resume += 12 * time.Hour {
		starts = append(starts, outageStart{resume: resume}, outageStart{resume: resume, into: 30 * time.Minute})
	}
	return starts
}

func everyPass(recorded []leasedPass) (starts []outageStart) {
	for i, pass := range recorded {
		starts = append(starts, outageStart{resume: pass.at, into: time.Duration(i%60) * time.Minute})
	}
	return starts
}

func drainFrom(outage *lostObjects, rules []recoveryRule, recorded []leasedPass, load callersLoad, starts []outageStart) (rows []outageRow, drains [][]outageDrain) {
	drains = make([][]outageDrain, len(rules))
	for i := range drains {
		drains[i] = make([]outageDrain, len(starts))
	}
	eachInParallel(len(rules)*len(starts), func(i int) {
		start := starts[i%len(starts)]
		drains[i/len(starts)][i%len(starts)] = drainOutage(outageHistory(outage, recorded, start.resume, start.into, load), rules[i/len(starts)])
	})
	for i, rule := range rules {
		row := outageRow{Rule: rule.String(), Places: rule.places, Load: load.name, Decides: load.decides, LeastLeft: math.Inf(1),
			LeftHours: [2]float64{math.Inf(1), math.Inf(1)}}
		for _, d := range drains[i] {
			row.Runs++
			if d.late != "" {
				if row.LateRuns++; row.FirstLate == "" {
					row.FirstLate = d.late
				}
			}
			if !d.done {
				row.Undrained++
			}
			for account := range d.all {
				row.OpenHours[account] = max(row.OpenHours[account], hours(d.open[account]))
				row.AllHours[account] = max(row.AllHours[account], hours(d.all[account]))
				row.LeftHours[account] = min(row.LeftHours[account], hours(d.leftAtLast[account]))
				row.RESTPerHour[account] = max(row.RESTPerHour[account], math.Round(d.perHour[account][restReads]))
				row.GraphQL[account] = max(row.GraphQL[account], math.Round(d.perHour[account][statusReads]))
				row.MostREST[account] = max(row.MostREST[account], d.mostInHour[account][restReads])
				row.MostGraphQL[account] = max(row.MostGraphQL[account], d.mostInHour[account][statusReads])
				row.FullestWindow[account] = max(row.FullestWindow[account], d.fullest[account])
				for limit, used := range d.counts.mostUsed[account] {
					row.MostUsed[account][limit] = max(row.MostUsed[account][limit], used)
				}
			}
			row.LeastLeft = min(row.LeastLeft, hours(d.leastLeft))
			row.MostPublished = max(row.MostPublished, d.counts.mostPublished)
			row.SinceNamed.add(d.counts.sinceNamed)
			row.Unfinished, row.Passes = max(row.Unfinished, d.counts.unfinished), max(row.Passes, d.passes)
		}
		rows = append(rows, row)
	}
	return rows, drains
}

func hours(d time.Duration) float64 {
	return math.Round(d.Hours()*10) / 10
}

// What the recovery leaves unread of the outage of
// TestAPeakOutageDrainsInsideTheReceiptsLifeAndTheOldCapDoesNot, one line of JSON for each order of
// the reads, number of places in a pass and load of the other callers. The hours are the worst of the
// starts: two resume times, or with CI_REPAIR_HISTORIES above 1 also four places in the hour of
// GitHub's limit. Then the same outage at ten times has its lines too, which decide nothing.
//
// The rules differ in how many of six requests for lost objects go to the heads of open pull requests,
// one head after the other: four in the repair's rule, then two, then none, which reads by age alone.
//
// testdata/repair_outage.txt holds one head a line, in the order of its first run: the installation and
// the number of the repository, "!" where a pull request with that head was open when Dispatch came
// back, "+suites:checks" of other Apps, "~statuses", and a word for each run: the seconds since the run
// before it (since 11:00Z for the first), ":" and its jobs, "/attempts" above 1, "*runs" for several
// such runs in a row. To read it again, list each repository's runs of those hours (GET actions/runs,
// created=), each run's jobs and each head's suites, and the statuses by GraphQL, and take the heads of
// open pull requests from Dispatch's table pull_request_heads.
//
// testdata/repair_passes.txt holds one pass a line, in seconds from the first one's start: "at", or
// "at cut end" for a pass that a deploy cut short. To read such a file again, take Dispatch's log lines
// "dispatch duty: leased pass ran" with lease=delivery-reconcile, whose due is the start, and "dispatch
// duty: leased pass cut short by shutdown", whose own time is the cut. A cut pass logs no start: it is
// the process's earlier line of this lease and the wait of 4 minutes 30 seconds to 5 minutes, here the
// middle of those. The first pass began 267 seconds into its lease period.
//
// testdata/repair_counts.txt has a line for each pass and limit whose reading named the lower one of
// GitHub's two counts: the number of the pass in repair_passes.txt, the installation, the limit, the
// seconds since the last reading of the same process that named the higher one, or -1, and how many
// bunches of answers to other callers named the higher one in a minute. To read it again, take
// Dispatch's log lines github_rate_reading and github_rate_conflict of the process that ran the pass: a
// reading is a lower one where another count of the same limit, whose window has not ended, is higher.
// The answers are those in the reading's own counts by caller, without the callers that stop once the CI
// lane serves, and come in bunches of 5.11 for REST, and of 1.49 for A and 2 for B for GraphQL. The first
// 51 passes have no log of readings and take the lines of the pass one day later.
//
// A load is what the other callers send GitHub's REST core limit in their busiest hour, for
// installations A and B, spread evenly over the hour: the increase over 1 hour of
// envoy_dispatch_github_requests_total{resource="core"}. The first load decides whether the rule drains
// in time: the hours to 18:20Z for A and 17:05Z for B on 29 December 2026, without the callers that stop
// once the CI lane serves (ci_reconcile, ci_verify, ci_results_repair), and with 30 requests for
// results, which then reads CI from the record. Beside each load, a program outside Dispatch uses A's
// REST limit (beyondDispatch): 750 requests within 4 minutes, every 15 minutes, the most that a run of
// it may send.
//
// The times of the lists are those of 237 real pages of both installations, read one after the other
// over one connection: ten steps of each kind's measured times, from its quickest answers to its
// slowest.
//
// The test fails if a request leaves at the stop of the count that its pass knows, if a pass publishes
// more for an installation than lostBytesPerPass and one page of check runs with their jobs, or if an
// order at the load that decides leaves an object owed past its receipt's life with CIRepairReadsPerPass
// places, or if the repair's order takes over half the hours of the order by age for the objects of the
// heads of open pull requests. It fails too if main, or a rule that reads each object alone, drains in
// time: then the rows could not tell the rules apart.
func TestWhatEachRecoveryPolicyLeavesUnread(t *testing.T) {
	t.Parallel()
	recorded, outage := productionPasses(t), outageOf(t, 1)
	var rules, atAHundred []recoveryRule
	for _, openOfSix := range []int{openTurnsOfSix, 2, 0} {
		atAHundred = append(atAHundred, listsAndBatches(openOfSix))
		for places := CIRepairReadsPerPass; places > NeedReadsPerPass; places -= 10 {
			rules = append(rules, withPlaces(listsAndBatches(openOfSix), places))
		}
	}
	print := func(row outageRow) {
		line, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		t.Log(string(line))
	}
	starts := outageStarts(0)
	if recoveryDraws(t) > 1 {
		starts = outageStarts(0, 15*time.Minute, 30*time.Minute, 45*time.Minute)
	}
	for _, load := range recoveryLoads {
		of := atAHundred
		if load.decides {
			of = rules
		}
		rows, drains := drainFrom(outage, of, recorded, load, starts)
		for i, row := range rows {
			print(row)
			for _, d := range drains[i] {
				if d.counts.atTheStop {
					t.Errorf("%s, %s: a request of the repair left while the count that its pass knew was at %d%% of the limit", row.Rule, row.Load, countStopsAt)
				}
			}
			if page := objectsPerPage * (messageBytes[checkRun] + messageBytes[workflowJob]); row.MostPublished >= lostBytesPerPass+page {
				t.Errorf("%s, %s: a pass published %d bytes for an installation, over its %d and the %d of one page", row.Rule, row.Load, row.MostPublished, lostBytesPerPass, page)
			}
			if row.Decides && row.Places == CIRepairReadsPerPass && row.LateRuns > 0 {
				t.Errorf("%s is late in %d of %d runs. The first: %s", row.Rule, row.LateRuns, row.Runs, row.FirstLate)
			}
		}
		if ours, inOrder := rows[0].OpenHours, rows[len(rows)/len(atAHundred)*2].OpenHours; load.decides && (2*ours[0] > inOrder[0] || 2*ours[1] > inOrder[1]) {
			t.Errorf("the objects of the heads of open pull requests take %.1f h, want at most half of the %.1f h that they take by age alone", ours, inOrder)
		}
	}
	controls := []recoveryRule{mainRule(), singleReads()}
	rows, _ := drainFrom(outage, controls, recorded, servingLoad, outageStarts(0))
	for _, row := range rows {
		print(row)
		if row.LateRuns != row.Runs {
			t.Errorf("control: %s answered every object in time in %d of %d runs", row.Rule, row.Runs-row.LateRuns, row.Runs)
		}
	}
	if recoveryDraws(t) > 1 {
		rows, _ := drainFrom(outageOf(t, 10), atAHundred, recorded, servingLoad, outageStarts(0)[:1])
		for _, row := range rows {
			row.Load = "ten times the outage, " + row.Load
			print(row)
		}
	}
}
