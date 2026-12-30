package cievents

import (
	"fmt"
	"math/rand/v2"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	recoverySeed      = 13935
	drawnPasses       = 40
	objectsPerPass    = 130
	slowFailure       = 11 * time.Second
	periodsWithNoPass = 172.0 / 2241
	receiptSpacing    = 13 * time.Hour / 96275
	failsThenFills    = "a read that main did not send fails, then other callers fill the window"
	failingMinute     = "a minute in which every read fails"
)

type owedWork struct {
	name     string
	statuses float64
	accounts int
}

var owedWorks = []owedWork{
	{name: "REST objects, 1 installation", accounts: 1},
	{name: "statuses, 1 installation", statuses: 1, accounts: 1},
	{name: "both, 1 installation", statuses: 0.5, accounts: 1},
	{name: "REST objects, 2 installations", accounts: 2},
	{name: "statuses, 2 installations", statuses: 1, accounts: 2},
	{name: "both, 2 installations", statuses: 0.5, accounts: 2},
}

type historyKind struct {
	name  string
	draws int
	draw  func(rng *rand.Rand, draw int, h *recoveryHistory)
	aim   func(draw int, h *recoveryHistory, main *recoveryRun, rule recoveryRule) (*recoveryHistory, bool)
	apart bool
}

func recoveryDraws(t *testing.T) int {
	t.Helper()
	value := os.Getenv("CI_REPAIR_HISTORIES")
	if value == "" {
		return 1
	}
	draws, err := strconv.Atoi(value)
	if err != nil || draws < 1 {
		t.Fatalf("CI_REPAIR_HISTORIES=%q is not a count of at least 1", value)
	}
	return draws
}

func (w owedWork) history(rng *rand.Rand, passes []leasedPass, shareOfB float64) *recoveryHistory {
	h := &recoveryHistory{passes: passes, accounts: w.accounts, takes: [2]time.Duration{300 * time.Millisecond, 500 * time.Millisecond}}
	for account, load := range [2][2]int{{servingLoad.restA, servingLoad.graphQLA}, {servingLoad.restB, servingLoad.graphQLB}} {
		for kind := range load {
			h.use[account][kind] = callersUse{limit: gitHubLimit, resets: 20*time.Minute + drawnTime(rng, 40*time.Minute), hourly: []int{load[kind]}}
		}
	}
	h.use[0][statusReads].limit, h.use[1][statusReads].limit = graphQLLimitA, graphQLLimitB
	h.objects = make([]lostObject, objectsPerPass*len(passes))
	for i := range h.objects {
		o := &h.objects[i]
		if w.accounts == 2 && rng.Float64() < shareOfB {
			o.account = 1
		}
		if rng.Float64() < w.statuses {
			o.kind = statusReads
		}
	}
	h.order()
	return h
}

func drawnTime(rng *rand.Rand, below time.Duration) time.Duration {
	return time.Duration(rng.Int64N(int64(below)))
}

func leasePeriodStart(period int) time.Duration {
	return time.Duration(period)*reconcileLeasePeriod - firstPassIntoLease
}

func passesAtAnyTime(rng *rand.Rand, cutShare float64) []leasedPass {
	var passes []leasedPass
	for period := 1; len(passes) < drawnPasses; period++ {
		if rng.Float64() < periodsWithNoPass {
			continue
		}
		pass, ends := leasedPass{at: leasePeriodStart(period) + drawnTime(rng, reconcileLeasePeriod)}, leasePeriodStart(period+1)
		for rng.Float64() < cutShare {
			pass.cut = pass.at + drawnTime(rng, []time.Duration{time.Minute, 4 * time.Minute}[rng.IntN(2)])
			passes = append(passes, pass)
			if pass.cut >= ends {
				break
			}
			pass = leasedPass{at: pass.cut + drawnTime(rng, ends-pass.cut)}
		}
		if pass.cut == 0 {
			passes = append(passes, pass)
		}
	}
	return passes
}

func passesOfProduction(rng *rand.Rand, recorded []leasedPass) []leasedPass {
	for {
		from := rng.IntN(len(recorded) - drawnPasses)
		passes := slices.Clone(recorded[from : from+drawnPasses])
		if slices.ContainsFunc(passes, func(p leasedPass) bool { return p.cut != 0 }) {
			continue
		}
		back := passes[0].periodEnds() - 2*reconcileLeasePeriod + firstPassIntoLease
		for i := range passes {
			passes[i].at -= back
		}
		return passes
	}
}

func eighteenPassesInTheWindow() []leasedPass {
	var passes []leasedPass
	for period := 1; period <= drawnPasses; period++ {
		pass := leasedPass{at: leasePeriodStart(period) + 10*time.Second}
		if period%3 == 0 && period <= 12 {
			pass.cut = pass.at + 150*time.Second
			passes = append(passes, pass)
			pass = leasedPass{at: pass.cut + 10*time.Second}
		}
		passes = append(passes, pass)
	}
	return passes
}

func hasEighteenthPass(passes []leasedPass) bool {
	for i := CIRepairPassesPerHour; i < len(passes); i++ {
		if passes[i].at-passes[i-CIRepairPassesPerHour].at < CIRepairPassWindow {
			return true
		}
	}
	return false
}

func readsThatMainDidNotSend(h *recoveryHistory, main *recoveryRun, rule recoveryRule) (found []gitHubSend) {
	run := newRecoveryRun(h, rule)
	sentByMain := make([]int32, len(h.objects))
	for i := range sentByMain {
		sentByMain[i] = -1
	}
	for _, s := range main.sends {
		sentByMain[s.object] = s.pass
	}
	for i := range min(8, len(h.passes)) {
		run.pass(i)
	}
	for _, s := range run.sends {
		if sentByMain[s.object] != s.pass {
			found = append(found, s)
		}
	}
	return found
}

func failsAt(s gitHubSend, o lostObject, takes time.Duration, empty bool) gitHubFault {
	return gitHubFault{from: s.at, to: s.at + 1, account: o.account, kind: o.kind, takes: takes, empty: empty}
}

func fillAfter(h *recoveryHistory, main *recoveryRun, s gitHubSend) bool {
	o := h.objects[s.object]
	use := &h.use[o.account][o.kind]
	window, own := use.window(s.at), 0
	var last gitHubSend
	for _, m := range main.sends {
		if mo := h.objects[m.object]; mo.account != o.account || mo.kind != o.kind || use.window(m.at) != window {
			continue
		}
		if m.pass <= s.pass+1 {
			own++
			last = m
		}
	}
	if last.pass != s.pass+1 {
		return false
	}
	size := use.limit*CIRepairUsedCeiling/100 - use.used(last.at, window) - own
	if size <= 0 {
		return false
	}
	use.bursts = append(slices.Clone(use.bursts), callersBurst{at: s.at + 1, requests: size})
	return true
}

func aimedAt(fails, fills bool) func(int, *recoveryHistory, *recoveryRun, recoveryRule) (*recoveryHistory, bool) {
	return func(draw int, h *recoveryHistory, main *recoveryRun, rule recoveryRule) (*recoveryHistory, bool) {
		for _, s := range readsThatMainDidNotSend(h, main, rule) {
			aimed := *h
			if fills && !fillAfter(&aimed, main, s) {
				continue
			}
			if fails {
				aimed.faults = []gitHubFault{failsAt(s, h.objects[s.object], h.takes[h.objects[s.object].kind], draw%2 == 1)}
			}
			return &aimed, true
		}
		return h, false
	}
}

func countFaultsAt(lasts func(*rand.Rand) time.Duration, otherCounter bool) func(*rand.Rand, int, *recoveryHistory) {
	return func(rng *rand.Rand, draw int, h *recoveryHistory) {
		for i := range 1 + draw%3 {
			at := h.passes[3+9*i+rng.IntN(5)].at
			h.countFaults = append(h.countFaults, countFault{from: at, to: at + lasts(rng), otherCounter: otherCounter})
		}
	}
}

func recoveryHistories(recorded []leasedPass) []historyKind {
	return []historyKind{
		{name: "production's passes of seven days", draws: 1, draw: func(_ *rand.Rand, _ int, h *recoveryHistory) { h.passes = recorded }},
		{name: "passes at any time that the lease allows, cut and repeated", draw: func(rng *rand.Rand, _ int, h *recoveryHistory) {
			h.passes = passesAtAnyTime(rng, 0.06)
		}},
		{name: "other callers up to the whole limit", draw: func(rng *rand.Rand, draw int, h *recoveryHistory) {
			for account := range h.use {
				for kind := range h.use[account] {
					use := &h.use[account][kind]
					use.hourly = make([]int, 6)
					for window := range use.hourly {
						if total := rng.IntN(use.limit + 1); (draw+window)%2 == 0 {
							use.hourly[window] = total
						} else {
							for range 2 {
								use.bursts = append(use.bursts, callersBurst{at: use.reset(window) - gitHubRateWindow + drawnTime(rng, gitHubRateWindow), requests: total / 2})
							}
						}
					}
				}
			}
		}},
		{name: "other callers send a burst right after a read that main did not send", aim: aimedAt(false, true)},
		{name: "reads fail at a moment", draw: func(rng *rand.Rand, draw int, h *recoveryHistory) {
			for range 1 + rng.IntN(6) {
				from := h.passes[rng.IntN(drawnPasses/2)].at + drawnTime(rng, 40*time.Second)
				h.faults = append(h.faults, gitHubFault{from: from, to: from + 100*time.Millisecond + drawnTime(rng, 3*time.Second),
					account: rng.IntN(3) - 1, kind: limitKind(rng.IntN(3) - 1), empty: rng.IntN(2) == 0,
					takes: []time.Duration{h.takes[restReads], slowFailure, gitHubReadTimeout}[rng.IntN(3)]})
			}
		}},
		{name: "a read that main did not send fails", aim: aimedAt(true, false)},
		{name: "a failed read is owed again after its claim", draw: func(rng *rand.Rand, draw int, h *recoveryHistory) {
			if draw == 0 {
				h.objects[5].refusedUntil = h.passes[0].at + 10*time.Minute
				return
			}
			share := []float64{0.001, 0.01, 0.05}[draw%3]
			for i := range h.objects {
				if rng.Float64() < share {
					h.objects[i].refusedUntil = h.passes[0].at + drawnTime(rng, 2*time.Hour)
				}
			}
		}},
		{name: "the reading of the count fails once", draw: countFaultsAt(func(*rand.Rand) time.Duration { return 5 * time.Second }, false)},
		{name: "the reading of the count fails for a whole pass", draw: countFaultsAt(func(*rand.Rand) time.Duration { return 2 * time.Minute }, false)},
		{name: "the reading names GitHub's other counter", draw: countFaultsAt(func(rng *rand.Rand) time.Duration { return drawnTime(rng, time.Hour) }, true)},
		{name: failsThenFills, aim: aimedAt(true, true)},
		{name: failingMinute, draw: func(rng *rand.Rand, draw int, h *recoveryHistory) {
			from := h.passes[1+rng.IntN(8)].at + 10*time.Second
			h.faults = []gitHubFault{{from: from, to: from + time.Minute, account: anyAccount, kind: anyKind, takes: slowFailure}}
			for i := range h.objects {
				h.objects[i].expires = h.passes[0].at + 80*time.Minute + time.Duration(i)*receiptSpacing
			}
		}},
		{name: "an eighteenth pass within 65 minutes", apart: true, draws: 1, draw: func(_ *rand.Rand, _ int, h *recoveryHistory) {
			h.passes = eighteenPassesInTheWindow()
		}},
	}
}

type recoveryVerdict struct {
	late           []int32
	by             time.Duration
	unread         int
	first          string
	firstRefused   string
	readAll        int
	readInTime     int
	mainReadAll    int
	mainReadInTime int
	counts         recoveryCounts
}

func readInTime(h *recoveryHistory, r *recoveryRun) (all, inTime int) {
	for _, o := range r.news {
		if h.objects[o].expires == 0 || r.applied[o] <= h.objects[o].expires {
			inTime++
		}
	}
	return len(r.news), inTime
}

func (h *recoveryHistory) objectName(object int32) string {
	o := h.objects[object]
	return fmt.Sprintf("%s %d of %s", []string{"REST object", "status"}[o.kind], object+1, "AB"[o.account:o.account+1])
}

func clockTime(at time.Duration) string {
	return at.Round(100 * time.Millisecond).String()
}

func (r *recoveryRun) lastSend(object int32) (last gitHubSend, sent bool) {
	for _, s := range r.sends {
		if s.object == object {
			last, sent = s, true
		}
	}
	return last, sent
}

func causeOf(h *recoveryHistory, main, run *recoveryRun, pass int, object int32) string {
	var why []string
	if s, sent := run.lastSend(object); sent {
		what := "failed"
		if h.passes[s.pass].cut != 0 && s.answered == h.passes[s.pass].cut {
			what = "was cut off by the deploy"
		}
		why = append(why, fmt.Sprintf("its own read at %s %s", clockTime(s.at), what))
	}
	c := run.counts
	if c.pastTheCap > 0 {
		why = append(why, fmt.Sprintf("passes that the rule refused after the 17th: %d", c.pastTheCap))
	}
	if c.uncounted > 0 {
		why = append(why, fmt.Sprintf("passes in which the rule did not know GitHub's count: %d", c.uncounted))
	}
	if c.leaseTaken > main.leaseTakenBy(pass) {
		why = append(why, "a pass did not run, because the one before it was still reading")
	}
	if len(run.readAgain) > 0 {
		reread := run.readAgain[0]
		by := "which main never applied"
		if main.applied[reread] <= h.passes[pass].at+reconcileInterval {
			by = "which main had applied"
		}
		why = append(why, fmt.Sprintf("objects read a second time, each on a place of a hundred: %d, the first %s, %s", len(run.readAgain), h.objectName(reread), by))
	}
	if c.failed+c.cut > 0 {
		for _, s := range run.sends {
			if !s.applied {
				why = append(why, fmt.Sprintf("failed requests: %d, the first at %s for %s", c.failed+c.cut, clockTime(s.at), h.objectName(s.object)))
				break
			}
		}
	}
	if c.atCeiling > 0 {
		why = append(why, fmt.Sprintf("passes that met a limit at 60%%: %d", c.atCeiling))
	}
	if len(why) == 0 {
		return "the rule sent fewer requests"
	}
	return strings.Join(why, "; ")
}

func (r *recoveryRun) leaseTakenBy(pass int) int {
	taken, servedUntil, busyUntil, sends := 0, time.Duration(0), time.Duration(0), r.sends
	for i := range pass + 1 {
		p := r.history.passes[i]
		if p.at < servedUntil || p.at < busyUntil {
			taken++
			continue
		}
		busyUntil = p.at
		for ; len(sends) > 0 && int(sends[0].pass) == i; sends = sends[1:] {
			busyUntil = max(busyUntil, sends[0].answered)
		}
		if p.cut == 0 {
			servedUntil = p.periodEnds()
		}
	}
	return taken
}

func lateSentence(h *recoveryHistory, main, run *recoveryRun, pass int, object int32) string {
	return fmt.Sprintf("after the pass at %s main had applied %s and the rule had not: %s", clockTime(h.passes[pass].at),
		h.objectName(object), causeOf(h, main, run, pass, object))
}

func delays(late []int32, run *recoveryRun, before ...*recoveryRun) (longest time.Duration, unread int) {
	for _, object := range late {
		if run.applied[object] == never {
			unread++
			continue
		}
		for _, other := range before {
			longest = max(longest, run.applied[object]-other.applied[object])
		}
	}
	return longest, unread
}

func delayText(by time.Duration, unread int) string {
	text := ""
	if by > 0 {
		text = by.Round(time.Second).String()
	}
	if unread > 0 {
		text = strings.TrimPrefix(fmt.Sprintf("%s; %d still owed when the history ends", text, unread), "; ")
	}
	return text
}

func compareWithMain(h *recoveryHistory, main *recoveryRun, rule recoveryRule) recoveryVerdict {
	run := newRecoveryRun(h, rule)
	var v recoveryVerdict
	seen := 0
	for i := range h.passes {
		run.pass(i)
		for ; seen < main.newsAfter[i]; seen++ {
			object := main.news[seen]
			if run.applied[object] != never {
				continue
			}
			if len(v.late) == 0 {
				v.first = lateSentence(h, main, run, i, object)
			}
			if v.firstRefused == "" && run.counts.pastTheCap > 0 {
				v.firstRefused = lateSentence(h, main, run, i, object)
			}
			v.late = append(v.late, object)
		}
	}
	v.by, v.unread = delays(v.late, run, main)
	v.counts = run.counts
	v.readAll, v.readInTime = readInTime(h, run)
	v.mainReadAll, v.mainReadInTime = readInTime(h, main)
	return v
}

type recoveryRow struct {
	rule, history  string
	apart          bool
	histories      int
	failed         map[string]int
	runs           map[string]int
	first          string
	most           int
	by             time.Duration
	unread         int
	pastCeiling    bool
	uncountedSend  bool
	mostPasses     int
	longest        time.Duration
	readAll        int
	readInTime     int
	mainReadAll    int
	mainReadInTime int
}

func (row *recoveryRow) add(work string, v recoveryVerdict) {
	row.histories++
	row.runs[work]++
	row.pastCeiling = row.pastCeiling || v.counts.pastCeiling
	row.uncountedSend = row.uncountedSend || v.counts.uncountedSend
	row.mostPasses = max(row.mostPasses, v.counts.mostPasses)
	row.longest = max(row.longest, v.counts.longest)
	row.readAll, row.readInTime = row.readAll+v.readAll, row.readInTime+v.readInTime
	row.mainReadAll, row.mainReadInTime = row.mainReadAll+v.mainReadAll, row.mainReadInTime+v.mainReadInTime
	if len(v.late) == 0 {
		return
	}
	if row.first == "" && !row.apart {
		row.first = work + ": " + v.first
	}
	if row.first == "" && v.firstRefused != "" {
		row.first = work + ": " + v.firstRefused
	}
	row.failed[work]++
	row.most = max(row.most, len(v.late))
	row.by, row.unread = max(row.by, v.by), max(row.unread, v.unread)
}

func (row *recoveryRow) lateRuns() (runs int) {
	for _, n := range row.failed {
		runs += n
	}
	return runs
}

func (row *recoveryRow) String() string {
	verdict := "passes"
	switch {
	case row.histories == 0:
		verdict = "no such read"
	case row.apart && len(row.failed) > 0:
		verdict = "late (apart)"
	case row.apart:
		verdict = "not late (apart)"
	case len(row.failed) > 0:
		verdict = "**fails**"
	}
	var where []string
	for _, work := range owedWorks {
		if row.runs[work.name] > 0 {
			where = append(where, fmt.Sprintf("%s: %d of %d", work.name, row.failed[work.name], row.runs[work.name]))
		}
	}
	return fmt.Sprintf("| %s | %s | %s | %s | %s | %d | %s |", row.rule, row.history, verdict, strings.Join(where, "; "), row.first, row.most,
		delayText(row.by, row.unread))
}

func seededFor(kind, work, draw int) *rand.Rand {
	return rand.New(rand.NewPCG(recoverySeed, uint64(kind)<<40|uint64(work)<<32|uint64(draw)))
}

type recoveryJob struct{ kind, work, draw int }

func recoveryJobs(kinds []historyKind, works []int, draws int) (jobs []recoveryJob) {
	for k, kind := range kinds {
		of := kind.draws
		if of == 0 {
			of = 4 * draws
		}
		for _, w := range works {
			for d := range of {
				jobs = append(jobs, recoveryJob{k, w, d})
			}
		}
	}
	return jobs
}

func (j recoveryJob) history(kind historyKind, recorded []leasedPass) *recoveryHistory {
	rng := seededFor(j.kind, j.work, j.draw)
	passes := recorded
	if kind.draws != 1 {
		passes = passesOfProduction(rng, recorded)
	}
	h := owedWorks[j.work].history(rng, passes, []float64{0.125, 0.5}[j.draw%2])
	if j.draw%4 >= 2 {
		slower := 0.5 + 1.5*rng.Float64()
		for kind := range h.takes {
			h.takes[kind] = time.Duration(slower * float64(h.takes[kind]))
		}
	}
	if kind.draw != nil {
		kind.draw(rng, j.draw, h)
	}
	return h
}

func eachInParallel(n int, do func(i int)) {
	next := make(chan int)
	var wg sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for i := range next {
				do(i)
			}
		})
	}
	for i := range n {
		next <- i
	}
	close(next)
	wg.Wait()
}

func sameAsOneEach(h *recoveryHistory, rule recoveryRule) bool {
	return h.accounts == 1 && rule.form.wholePass
}

func compareRecoveryRules(kinds []historyKind, recorded []leasedPass, rules []recoveryRule, draws int) [][]*recoveryRow {
	apart := slices.IndexFunc(kinds, func(k historyKind) bool { return k.apart })
	rows := make([][]*recoveryRow, len(rules))
	for i, rule := range rules {
		for _, kind := range kinds {
			rows[i] = append(rows[i], &recoveryRow{rule: rule.String(), history: kind.name, apart: kind.apart, failed: map[string]int{}, runs: map[string]int{}})
		}
	}
	type compared struct {
		kind    int
		found   bool
		verdict recoveryVerdict
	}
	jobs := recoveryJobs(kinds, []int{0, 1, 2, 3, 4, 5}, draws)
	results := make([][]compared, len(jobs))
	eachInParallel(len(jobs), func(i int) {
		j, kind := jobs[i], kinds[jobs[i].kind]
		h := j.history(kind, recorded)
		main, into := runMain(h), j.kind
		if !kind.apart && hasEighteenthPass(h.passes) {
			into = apart
		}
		for r, rule := range rules {
			if sameAsOneEach(h, rule) {
				results[i] = append(results[i], results[i][r-1])
				continue
			}
			if kind.aim == nil {
				results[i] = append(results[i], compared{into, true, compareWithMain(h, main, rule)})
				continue
			}
			aimed, found := kind.aim(j.draw, h, main, rule)
			c := compared{kind: into, found: found}
			if found {
				c.verdict = compareWithMain(aimed, runMain(aimed), rule)
			}
			results[i] = append(results[i], c)
		}
	})
	for i, of := range results {
		for rule, c := range of {
			if c.found {
				rows[rule][c.kind].add(owedWorks[jobs[i].work].name, c.verdict)
			}
		}
	}
	return rows
}

func compareBatches(kinds []historyKind, recorded []leasedPass, rules []recoveryRule, draws int) (rows []*batchRow) {
	jobs := recoveryJobs(kinds, []int{1, 2, 4, 5}, draws)
	results := make([][]batchRow, len(jobs))
	eachInParallel(len(jobs), func(i int) {
		j, kind := jobs[i], kinds[jobs[i].kind]
		h := j.history(kind, recorded)
		main := runMain(h)
		results[i] = make([]batchRow, len(rules))
		for r, rule := range rules {
			if sameAsOneEach(h, rule) {
				results[i][r] = results[i][r-1]
				continue
			}
			aimed, of := h, main
			if kind.aim != nil {
				found := false
				if aimed, found = kind.aim(j.draw, h, main, rule); !found {
					continue
				}
				of = runMain(aimed)
			}
			results[i][r].add(owedWorks[j.work].name, aimed, of, rule)
		}
	})
	for r, rule := range rules {
		for _, c := range batchCases() {
			rows = append(rows, runBatchCase(c, rule))
		}
		drawn := make([]*batchRow, len(kinds))
		for k, kind := range kinds {
			drawn[k] = &batchRow{rule: rule.String(), history: kind.name, apart: kind.apart}
		}
		for i, of := range results {
			drawn[jobs[i].kind].join(of[r])
		}
		rows = append(rows, drawn...)
	}
	return rows
}

// Runs each recovery rule beside main on the same histories and prints a table: after each pass, a
// rule must have applied every object that main has. main reads one object after the other, one
// hundred a pass for all installations, and never reads an object again whose read failed. A rule
// holds such an object for CIRepairClaimLease, and then reads it on a place of a later hundred. Every
// request has a start and an answer: a REST read takes 0.3 seconds and a status query 0.5, in half of
// the draws half to twice as long, and a failed one what its history says.
//
// Each kind of history has a subtest for the rule that this branch holds, one read at a time for each
// installation, and it fails where that rule is later than main. The other rules are only printed, as
// is a history whose passes are more than CIRepairPassesPerHour in a CIRepairPassWindow: main runs
// such a pass and the rule refuses it. Two controls must be late: 60 extras after each hundred where
// an extra fails and other callers then fill the window, and six reads side by side in a minute in
// which every read fails. A third table compares each rule with itself when 20 statuses go in one
// query. It fails nothing, but its control must be late: a model that does not send the statuses of a
// failed query alone.
//
// The draws have a fixed seed. CI_REPAIR_HISTORIES multiplies their number.
func TestNoObjectIsReadLaterThanOnMain(t *testing.T) {
	t.Parallel()
	recorded, draws := productionPasses(t), recoveryDraws(t)
	kinds, rules := recoveryHistories(recorded), comparedRules()
	rows := compareRecoveryRules(kinds, recorded, rules, draws)
	var table strings.Builder
	table.WriteString("\n| Rule | History | Result | Late histories | First failure | Most late objects | Latest by |\n| --- | --- | --- | --- | --- | --- | --- |\n")
	var held, extras, six []*recoveryRow
	for r, of := range rows {
		switch rules[r].String() {
		case branchRule(oneEach).String():
			held = of
		case extrasAfterEachHundred(oneEach).String():
			extras = of
		case branchRule(sixEach).String():
			six = of
		}
		for _, row := range of {
			fmt.Fprintln(&table, row)
			if row.pastCeiling {
				t.Errorf("%s, %s: a request of the repair left at 60%% of a limit or more", row.rule, row.history)
			}
			if row.uncountedSend {
				t.Errorf("%s, %s: a request of the repair left while the pass did not know GitHub's count", row.rule, row.history)
			}
		}
	}
	table.WriteString("\n| Rule | Longest pass in production's seven days | Longest pass in any history |\n| --- | --- | --- |\n")
	for _, of := range rows {
		longest := time.Duration(0)
		for _, row := range of {
			longest = max(longest, row.longest)
		}
		fmt.Fprintf(&table, "| %s | %s | %s |\n", of[0].rule, clockTime(of[0].longest), clockTime(longest))
	}
	table.WriteString("\n| Rule | Objects applied in the histories with a failing minute | Of them before their receipts expired | main applied | Of them in time |\n| --- | --- | --- | --- | --- |\n")
	minute := slices.IndexFunc(kinds, func(k historyKind) bool { return k.name == failingMinute })
	for _, of := range rows {
		row := of[minute]
		fmt.Fprintf(&table, "| %s | %d | %d | %d | %d |\n", row.rule, row.readAll, row.readInTime, row.mainReadAll, row.mainReadInTime)
	}
	table.WriteString(batchTableHead)
	for _, row := range compareBatches(kinds, recorded, rulesThatMayServe(), draws) {
		fmt.Fprintln(&table, row)
		if row.pastCeiling {
			t.Errorf("%s in batches, %s: a request of the repair left at 60%% of a limit or more", row.rule, row.history)
		}
	}
	t.Log(table.String())
	for _, row := range held {
		if row.mostPasses > CIRepairPassesPerHour || row.apart && row.mostPasses < CIRepairPassesPerHour {
			t.Errorf("%s, %s: %d passes within 65 minutes sent requests, and the rule allows %d", row.rule, row.history, row.mostPasses, CIRepairPassesPerHour)
		}
		if row.apart {
			continue
		}
		t.Run("the branch's rule/"+row.history, func(t *testing.T) {
			t.Parallel()
			if row.histories == 0 {
				t.Fatal("no history of this kind was drawn")
			}
			if late := row.lateRuns(); late > 0 {
				t.Errorf("%s is later than main in %d of %d histories. The first: %s", row.rule, late, row.histories, row.first)
			}
		})
	}
	t.Run("the branch's rule/a failed read is read again after its claim", func(t *testing.T) {
		t.Parallel()
		h := owedWorks[0].history(seededFor(101, 0, 0), passesTenSecondsIntoEachLease(), 0)
		h.objects[5].refusedUntil = h.passes[0].at + 10*time.Minute
		run := newRecoveryRun(h, branchRule(oneEach))
		for i := range h.passes {
			run.pass(i)
		}
		claimed := h.passes[0].at + CIRepairClaimLease
		if at := run.applied[5]; at < claimed || at > claimed+2*reconcileInterval {
			t.Errorf("object 6 failed in the first pass and was applied at %s, want within two passes of the end of its claim at %s", clockTime(at), clockTime(claimed))
		}
	})
	t.Run("the 60 extras/the first that fails ends them and is owed in the next pass", func(t *testing.T) {
		t.Parallel()
		h := owedWorks[0].history(seededFor(102, 0, 0), passesTenSecondsIntoEachLease(), 0)
		h.objects[119].refusedUntil = h.passes[0].at + time.Minute
		run := newRecoveryRun(h, extrasAfterEachHundred(oneEach))
		run.pass(0)
		sent := len(run.sends)
		run.pass(1)
		if next := run.sends[sent]; sent != 120 || next.object != 119 || next.pass != 1 {
			t.Errorf("the first pass sent %d requests and the second began with object %d, want 120 and object 120", sent, next.object+1)
		}
	})
	t.Run("main/one hundred in a pass for both installations", func(t *testing.T) {
		t.Parallel()
		h := owedWorks[3].history(seededFor(103, 0, 0), passesTenSecondsIntoEachLease(), 0.5)
		sent := map[int32]int{}
		for _, s := range runMain(h).sends {
			sent[s.pass]++
		}
		for pass := range h.passes {
			if n := sent[int32(pass)]; n != CIRepairReadsPerPass {
				t.Fatalf("main sent %d requests in pass %d, want %d", n, pass+1, CIRepairReadsPerPass)
			}
		}
	})
	t.Run("control/an extra read fails and other callers fill the window", func(t *testing.T) {
		t.Parallel()
		row, work := extras[slices.IndexFunc(kinds, func(k historyKind) bool { return k.name == failsThenFills })], owedWorks[0].name
		if row.failed[work] == 0 {
			t.Errorf("%s is never late in the %d histories of %s: the model cannot show this failure", row.rule, row.runs[work], work)
		}
	})
	t.Run("control/six reads side by side in a failing minute", func(t *testing.T) {
		t.Parallel()
		if row := six[minute]; row.lateRuns() == 0 {
			t.Errorf("%s is never late in %d histories: the model cannot show this failure", row.rule, row.histories)
		}
	})
	t.Run("control/the statuses of a failed batch are never sent alone", func(t *testing.T) {
		t.Parallel()
		for _, c := range batchCases() {
			if c.name != firstBatchFails {
				continue
			}
			if row := runBatchCase(c, neverAlone(branchRule(oneEach))); row.laterThanMain == 0 {
				t.Errorf("%s is never later than main where %s: the model cannot show this failure", row.rule, c.name)
			}
		}
	})
}
