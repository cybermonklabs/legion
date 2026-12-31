package cievents

import (
	"cmp"
	_ "embed"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

//go:embed testdata/repair_outage.txt
var recordedOutage string

const (
	outageLasted    = 13 * time.Hour
	oldestHasLeft   = 47 * time.Hour
	drainHorizon    = 300 * time.Hour
	underPercent    = 70
	openShare       = 0.18
	placesInAList   = 3000
	runsBetweenEach = 1_000_000
)

type lostObjects struct {
	objects      []lostObject
	heads        []lostHead
	runs         []lostRun
	runsOf       [][]int32
	accountOf    []uint8
	repositories int
	inOrder      [2][2][2][]int32
}

func (l *lostObjects) sort() {
	place := func(a, b int32) int {
		return cmp.Or(cmp.Compare(l.objects[a].place, l.objects[b].place), cmp.Compare(a, b))
	}
	for i := range l.heads {
		slices.SortFunc(l.heads[i].suites, place)
		slices.SortFunc(l.heads[i].checks, place)
	}
	l.runsOf = make([][]int32, l.repositories)
	for i := range l.runs {
		run := &l.runs[i]
		slices.SortFunc(run.jobs, place)
		if run.object >= 0 && !run.startedAgain {
			repository := l.heads[l.objects[run.object].head].repository
			l.runsOf[repository] = append(l.runsOf[repository], int32(i))
		}
	}
	for _, runs := range l.runsOf {
		slices.SortFunc(runs, func(a, b int32) int { return cmp.Compare(l.runs[a].number, l.runs[b].number) })
	}
	l.inOrder = [2][2][2][]int32{}
	for i, o := range l.objects {
		of := &l.inOrder[o.account][o.kind.limit()]
		of[everyObject] = append(of[everyObject], int32(i))
		if l.heads[o.head].open {
			of[ofOpenHeads] = append(of[ofOpenHeads], int32(i))
		}
	}
	for account := range l.inOrder {
		for limit := range l.inOrder[account] {
			slices.SortFunc(l.inOrder[account][limit][ofOpenHeads], l.turnIn(ofOpenHeads))
		}
	}
}

func (l *lostObjects) turnIn(group objectGroup) func(a, b int32) int {
	if group == everyObject {
		return cmp.Compare[int32]
	}
	return func(a, b int32) int {
		return cmp.Or(cmp.Compare(l.objects[a].head, l.objects[b].head), cmp.Compare(a, b))
	}
}

func (l *lostObjects) add(o lostObject) {
	object := int32(len(l.objects))
	l.objects = append(l.objects, o)
	head := &l.heads[o.head]
	switch o.kind {
	case workflowRun:
		l.runs[o.run].object = object
	case checkSuite:
		head.suites = append(head.suites, object)
	case checkRun:
		head.checks = append(head.checks, object)
	case workflowJob:
		head.checks = append(head.checks, object)
		l.runs[o.run].jobs = append(l.runs[o.run].jobs, object)
	}
}

type outageRun struct {
	head, jobs, attempts int
	stored               int
	place, firstJob      int
	first, last          bool
}

type outageHead struct {
	account, repository      int
	open                     bool
	suites, checks, statuses int
	runs                     []outageRun
}

func readOutage() (heads []outageHead, accountOf []uint8, err error) {
	repositories := map[string]int{}
	number := func(text string) int {
		n, wrong := strconv.Atoi(text)
		if wrong != nil && err == nil {
			err = fmt.Errorf("testdata/repair_outage.txt: %w", wrong)
		}
		return n
	}
	for line := range strings.Lines(recordedOutage) {
		words := strings.Fields(line)
		var h outageHead
		name, statuses, hasStatuses := strings.Cut(words[0], "~")
		if hasStatuses {
			h.statuses = number(statuses)
		}
		name, others, hasOthers := strings.Cut(name, "+")
		if hasOthers {
			suites, checks, _ := strings.Cut(others, ":")
			h.suites, h.checks = number(suites), number(checks)
		}
		name, h.open = strings.CutSuffix(name, "!")
		h.account = int(name[0] - 'A')
		if _, known := repositories[name]; !known {
			repositories[name] = len(repositories)
			accountOf = append(accountOf, uint8(h.account))
		}
		h.repository = repositories[name]
		stored := 0
		for _, word := range words[1:] {
			word, times, repeated := strings.Cut(word, "*")
			word, attempts, again := strings.Cut(word, "/")
			after, jobs, _ := strings.Cut(word, ":")
			run, same := outageRun{head: len(heads), jobs: number(jobs), attempts: 1}, 1
			if repeated {
				same = number(times)
			}
			if again {
				run.attempts = number(attempts)
			}
			stored += number(after)
			run.stored = stored
			for range same {
				h.runs = append(h.runs, run)
			}
		}
		h.runs[0].first, h.runs[len(h.runs)-1].last = true, true
		newer := 0
		for i := len(h.runs) - 1; i >= 0; i-- {
			h.runs[i].place, h.runs[i].firstJob = i, newer
			newer += h.runs[i].jobs
		}
		heads = append(heads, h)
	}
	return heads, accountOf, err
}

func outageTimes(copies int) (*lostObjects, error) {
	heads, accountOf, err := readOutage()
	if err != nil {
		return nil, err
	}
	l := &lostObjects{accountOf: accountOf, repositories: len(accountOf)}
	var runs []outageRun
	for _, h := range heads {
		runs = append(runs, h.runs...)
		for range copies {
			l.heads = append(l.heads, lostHead{repository: int32(h.repository), open: h.open})
		}
	}
	slices.SortStableFunc(runs, func(a, b outageRun) int { return cmp.Compare(a.stored, b.stored) })
	made := make([]int32, l.repositories)
	for _, r := range runs {
		h := &heads[r.head]
		for copied := range copies {
			o := lostObject{head: int32(r.head*copies + copied), run: int32(len(l.runs)), account: uint8(h.account), stored: int32(r.stored)}
			l.runs = append(l.runs, lostRun{number: made[h.repository], firstJob: int32(r.firstJob), object: -1, startedAgain: r.attempts > 1, unnamed: true,
				unlisted: r.place < len(h.runs)-suitesInAList})
			made[h.repository]++
			put := func(kind objectKind, run int32, place int) {
				o.kind, o.run, o.place = kind, run, int32(place)
				l.add(o)
			}
			run := o.run
			for range r.attempts {
				put(workflowRun, run, 0)
			}
			put(checkSuite, run, r.place)
			for job := range r.jobs {
				put(checkRun, run, r.firstJob+job)
				o.late = job == 0
				put(workflowJob, run, r.firstJob+job)
				o.late = false
			}
			if r.first {
				oldest := h.runs[0].firstJob + h.runs[0].jobs
				for suite := range h.suites {
					put(checkSuite, -1, len(h.runs)+suite)
				}
				for check := range h.checks {
					put(checkRun, -1, oldest+check)
				}
			}
			if r.last {
				for range h.statuses {
					put(commitStatus, -1, 0)
				}
			}
		}
	}
	l.sort()
	return l, nil
}

var theOutage = sync.OnceValues(func() (*lostObjects, error) { return outageTimes(1) })

func outageOf(t *testing.T, copies int) *lostObjects {
	t.Helper()
	l, err := theOutage()
	if copies > 1 {
		l, err = outageTimes(copies)
	}
	if err != nil {
		t.Fatal(err)
	}
	return l
}

type lossDraw struct {
	lostObjects
	from          *lostObjects
	rng           *rand.Rand
	headOf, runOf map[int32]int32
	at            [2]int
	share         float64
	each          int32
}

func drawLoss(from *lostObjects, rng *rand.Rand, share float64, most int) *lossDraw {
	d := &lossDraw{from: from, rng: rng, headOf: map[int32]int32{}, runOf: map[int32]int32{}, share: share}
	d.accountOf, d.repositories = from.accountOf, from.repositories
	for account := range d.at {
		d.at[account] = rng.IntN(max(len(from.inOrder[account][restReads][everyObject])-int(float64(most)/share), 1))
	}
	return d
}

func (d *lossDraw) head(repository int32) int32 {
	d.heads = append(d.heads, lostHead{repository: repository, open: d.rng.Float64() < openShare})
	return int32(len(d.heads) - 1)
}

func (d *lossDraw) ofTheOutage(account int, lossRange int32) bool {
	order := d.from.inOrder[account][restReads][everyObject]
	for ; d.at[account] < len(order); d.at[account]++ {
		if d.share < 1 && d.rng.Float64() >= d.share {
			continue
		}
		o := d.from.objects[order[d.at[account]]]
		head, known := d.headOf[o.head]
		if !known {
			head = d.head(d.from.heads[o.head].repository)
			d.headOf[o.head] = head
		}
		if o.run >= 0 {
			run, known := d.runOf[o.run]
			if !known {
				run = int32(len(d.runs))
				made := d.from.runs[o.run]
				made.object, made.jobs, made.unnamed = -1, nil, d.rng.IntN(2) == 0
				d.runs = append(d.runs, made)
				d.runOf[o.run] = run
			}
			o.run = run
		}
		o.head, o.lossRange = head, lossRange
		d.add(o)
		d.at[account]++
		return true
	}
	return false
}

func (d *lossDraw) onItsOwnHead(account int, kind objectKind, lossRange int32) {
	repository := int32(d.rng.IntN(d.repositories))
	for int(d.accountOf[repository]) != account {
		repository = int32(d.rng.IntN(d.repositories))
	}
	o := lostObject{head: d.head(repository), run: -1, account: uint8(account), kind: kind, lossRange: lossRange, place: int32(d.rng.IntN(placesInAList))}
	if kind == workflowRun || kind == workflowJob {
		d.each += objectsPerPage
		o.run, o.late = int32(len(d.runs)), kind == workflowJob
		d.runs = append(d.runs, lostRun{number: runsBetweenEach + d.each, firstJob: o.place, object: -1, unnamed: d.rng.IntN(2) == 0})
	}
	d.add(o)
}

type outageDrain struct {
	done       bool
	open, all  [2]time.Duration
	leftAtLast [2]time.Duration
	leastLeft  time.Duration
	late       string
	passes     int
	perHour    [2][2]float64
	mostInHour [2][2]int
	fullest    [2]int
	pastLine   bool
	counts     recoveryCounts
}

func (l *lostObjects) deadline(object int32) time.Duration {
	return oldestHasLeft + time.Duration(l.objects[object].stored)*time.Second
}

func outageHistory(l *lostObjects, recorded []leasedPass, resume, into time.Duration, load callersLoad) *recoveryHistory {
	first := slices.IndexFunc(recorded, func(p leasedPass) bool { return p.at >= resume })
	passes := recordedAgain(recorded, first, 2*len(recorded))
	for i := range passes {
		passes[i].at -= resume
		if passes[i].cut != 0 {
			passes[i].cut -= resume
		}
	}
	passes = slices.DeleteFunc(passes, func(p leasedPass) bool { return p.at > drainHorizon })
	h := &recoveryHistory{lostObjects: *l, passes: passes, accounts: 2, slower: 1, answered: len(l.objects), recorded: recorded, clock: resume, drawn: uint64(resume + into)}
	for account, hourly := range [2][2]int{{load.restA, load.graphQLA}, {load.restB, load.graphQLB}} {
		for limit := range hourly {
			h.use[account][limit] = callersUse{limit: gitHubLimit, resets: gitHubRateWindow - into, hourly: []int{hourly[limit]}}
		}
	}
	h.use[0][statusReads].limit, h.use[1][statusReads].limit = graphQLLimitA, graphQLLimitB
	h.use[0][restReads].timed = beyondDispatch
	return h
}

func drainOutage(h *recoveryHistory, rule recoveryRule) outageDrain {
	l, run, passes := &h.lostObjects, newRecoveryRun(h, rule), h.passes
	d := outageDrain{leastLeft: never}
	seen := 0
	for i := 0; i < len(passes) && !run.done(); i++ {
		run.pass(i)
		d.passes++
		for ; seen < len(run.news); seen++ {
			object := run.news[seen]
			o, at, deadline := &l.objects[object], run.applied[object], l.deadline(object)
			if d.all[o.account] = max(d.all[o.account], at); l.heads[o.head].open {
				d.open[o.account] = max(d.open[o.account], at)
			}
			d.leftAtLast[o.account] = deadline - at
			d.leastLeft = min(d.leastLeft, deadline-at)
			if at > deadline && d.late == "" {
				d.late = fmt.Sprintf("%s, stored %s into the %s of lost copies, was read %s after its receipt expired",
					h.objectName(object), time.Duration(o.stored)*time.Second, outageLasted, at-deadline)
			}
		}
		for account := range h.accounts {
			for _, limit := range bothLimits {
				if object, owed := run.oldest(account, limit, everyObject); owed && l.deadline(object) < passes[i].at && d.late == "" {
					d.late = fmt.Sprintf("%s, stored %s into the %s of lost copies, was still owed when its receipt expired %s after the resume",
						h.objectName(object), time.Duration(l.objects[object].stored)*time.Second, outageLasted, l.deadline(object))
				}
			}
		}
		if rule.isMain && d.late != "" {
			break
		}
	}
	d.done, d.counts = run.done(), run.counts
	for account := range h.accounts {
		for limit, sent := range run.sentFor(account) {
			d.mostInHour[account][limit] = mostInAnHour(sent)
			if ended := d.all[account]; ended > 0 {
				until, _ := slices.BinarySearch(sent, ended)
				d.perHour[account][limit] = float64(until) / ended.Hours()
			}
			for _, own := range run.own[account][limit] {
				total := own + h.use[account][limit].hourly[0] + h.use[account][limit].timed.inAWindow()
				if limit == int(restReads) {
					d.fullest[account] = max(d.fullest[account], total)
				}
				d.pastLine = d.pastLine || own > 0 && total*100 >= h.use[account][limit].limit*underPercent
			}
		}
	}
	return d
}
