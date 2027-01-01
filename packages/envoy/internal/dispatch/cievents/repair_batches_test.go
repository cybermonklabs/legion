package cievents

import (
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"
)

type installationScan struct {
	*recoveryRun
	pass           *modelPass
	account        int
	at             time.Duration
	free           []time.Duration
	worker         int
	needs, queries int
	needQueries    int
	needBytes      int
	failed         bool
	alone          bool
}

func (r *recoveryRun) scan(p *modelPass, account int) (ended time.Duration) {
	s := &installationScan{recoveryRun: r, pass: p, account: account, free: make([]time.Duration, r.rule.readers)}
	from := p.ready[account]
	for i := range s.free {
		s.free[i] = from
	}
	for !r.done() {
		s.worker = 0
		for i, free := range s.free {
			if free < s.free[s.worker] {
				s.worker = i
			}
		}
		if s.at = s.free[s.worker]; s.at >= p.until {
			if r.owes(account) && r.rule.room(r.moment(p, account, restReads, p.until-1)) > 0 {
				r.counts.unfinished++
			}
			break
		}
		if !s.step() {
			break
		}
	}
	return min(max(slices.Max(s.free), from), p.until)
}

func (s *installationScan) sends(ended time.Duration) {
	s.free[s.worker] = ended
}

func (s *installationScan) lostIn(limit limitKind, group objectGroup) (object int32, ok bool) {
	if s.pass.stopped[s.account][limit] || limit == statusReads && s.rule.batches && !s.together() && !s.mayGoAlone() {
		return 0, false
	}
	return s.oldest(s.account, limit, group)
}

func (s *installationScan) offers() (m readMoment, lost [2][2]int32) {
	m = readMoment{turns: limitTurns{on: s.turns[s.account], restWentLast: s.restLast[s.account]}, openOfSix: s.rule.openOfSix,
		needs: needMoment{sent: s.pass.sent[s.account], passesBegun: s.pass.passesBegun, needs: s.needs, queries: s.needQueries, published: s.needBytes}}
	bytesLeft := s.rule.mostPublished <= 0 || mayPublishMore(s.published[s.account], s.rule.mostPublished)
	for _, limit := range bothLimits {
		if s.pass.stopped[s.account][limit] {
			continue
		}
		m.room[limit] = CIRepairReadsPerPass
		if s.rule.needs {
			m.takes[forNeed][limit] = 1
		}
		for turn, group := range [2]objectGroup{forOpenHead: ofOpenHeads, forOldest: everyObject} {
			if repairTurn(turn) == forOpenHead && s.rule.openOfSix == 0 || !bytesLeft {
				continue
			}
			if object, ok := s.lostIn(limit, group); ok {
				lost[turn][limit], m.takes[turn][limit] = object, 1
			}
		}
	}
	return m, lost
}

func (s *installationScan) step() bool {
	m, lost := s.offers()
	next, ok := nextRead(m)
	if !ok {
		return false
	}
	limit := limitKind(next.limit)
	at := s.paced(s.pass, s.account, limit, s.at)
	if at >= s.pass.until {
		s.free[s.worker] = s.pass.until
		return true
	}
	if m := s.moment(s.pass, s.account, limit, at); s.rule.room(m) <= 0 {
		if m.sent < CIRepairReadsPerPass && m.passesBegun < CIRepairPassesPerHour && m.counted {
			s.counts.atCeiling++
		}
		s.pass.stopped[s.account][limit] = true
		if !m.counted {
			if !s.pass.stale[s.account] {
				s.pass.stale[s.account] = true
				s.counts.uncounted++
			}
			if s.rule.stopsBothLimits {
				s.pass.stopped[s.account] = [2]bool{true, true}
			}
		}
		return true
	}
	if next.turn == forNeed {
		s.take(next)
		s.readNeed(limit, at)
		return true
	}
	object := lost[next.turn][limit]
	if ended, asked, refused := s.credentials(s.pass, s.account, s.history.heads[s.history.objects[object].head].repository, at); asked || refused {
		s.pass.stopped[s.account][limit] = refused
		s.sends(ended)
		return true
	}
	s.take(next)
	switch {
	case limit == restReads:
		s.readREST(object, at)
	case s.rule.batches && s.together():
		s.sendBatch(s.queryFrom(object, next.turn), at)
	default:
		if s.rule.batches && !s.alone {
			s.alone = true
			s.passesAlone[s.account] = append(s.passesAlone[s.account], s.pass.at)
		}
		s.sends(s.readOne(s.pass, object, at))
	}
	return true
}

func (s *installationScan) take(next chosenRead) {
	turns := limitTurns{on: s.turns[s.account], restWentLast: s.restLast[s.account]}
	turns.went(next)
	s.turns[s.account], s.restLast[s.account] = turns.on, turns.restWentLast
}

func (s *installationScan) readNeed(limit limitKind, at time.Duration) {
	request := readAlone
	if limit == statusReads {
		request = statusQuery
		s.needQueries++
	}
	s.needs++
	s.charge(s.pass, s.account, limit, at)
	takes := s.history.takes(request, 0)
	if fault, failed := s.history.faultAt(at, s.account, limit, false); failed {
		takes = fault.takes
	}
	ended := min(at+takes, s.pass.until)
	s.needBytes += messageBytes[workflowRun]
	s.recoveryRun.sends = append(s.recoveryRun.sends, gitHubSend{object: need, pass: int32(s.pass.index), account: uint8(s.account), limit: limit,
		request: request, at: at, answered: ended, applied: true})
	s.sends(ended)
}

func (s *installationScan) together() bool {
	return mayAskTogether(s.queries, s.failed)
}

func (s *installationScan) mayGoAlone() bool {
	if s.rule.neverAlone {
		return false
	}
	if s.alone {
		return true
	}
	of := &s.passesAlone[s.account]
	*of = passesWithin(*of, s.pass.at)
	return mayAskAlone(len(*of))
}

func (s *installationScan) queryFrom(leading int32, turn repairTurn) []int32 {
	groups, query := []objectGroup{ofOpenHeads, everyObject}, []int32{leading}
	if turn == forOldest {
		groups = groups[1:]
	}
	for _, group := range groups {
		c, order := &s.cursors[s.account][statusReads][group], s.history.inOrder[s.account][statusReads][group]
		for _, from := range [][]int32{c.again, order[c.next:]} {
			for _, object := range from {
				if !s.history.lostBy(object, s.now) || len(query) == statusesPerQuery {
					break
				}
				if s.state[object] != owedNow || slices.Contains(query, object) {
					continue
				}
				if s.history.objects[object].lossRange != s.history.objects[leading].lossRange {
					break
				}
				query = append(query, object)
			}
		}
	}
	return query
}

func (s *installationScan) readREST(object int32, at time.Duration) {
	object, request, shown := s.requestOf(object)
	if request == readAlone && s.rule.listsForOne {
		request, shown = listFor(s.history.objects[object].kind), []int32{object}
	}
	if request == readAlone {
		s.sends(s.readOne(s.pass, object, at))
		return
	}
	ended, _, failed, cut := s.send(s.pass, s.account, request, object, shown, at)
	s.sends(ended)
	if cut {
		return
	}
	failed = failed || request == listSuites && s.history.heads[s.history.objects[object].head].tooLarge
	if failed {
		s.counts.failed++
	}
	for _, shows := range shown {
		if failed || s.history.objects[shows].leftOut || at < s.history.refused[shows] {
			s.goesAlone[shows] = int32(s.pass.index) + 1
			continue
		}
		if request == listChecks && s.history.objects[shows].kind == workflowJob {
			if s.named[shows] = int32(s.pass.index) + 1; !s.listAnswers(shows) {
				continue
			}
		}
		s.apply(shows, ended)
		if request == listRuns {
			process := processOf(s.pass.index)
			if s.listed[process] == nil {
				s.listed[process] = map[int32]time.Duration{}
			}
			s.listed[process][s.history.objects[shows].run] = at
		}
	}
	if s.rule.neverAlone && failed {
		for _, shows := range shown {
			s.hold(shows, at-CIRepairClaimLease)
		}
	}
}

func (s *installationScan) requestOf(object int32) (leading int32, request repairRequest, shown []int32) {
	h, o := s.history, &s.history.objects[object]
	if !s.rule.lists || s.readsAlone(object) {
		return object, readAlone, nil
	}
	head, beside := &h.heads[o.head], owedBeside{}
	var run *lostRun
	if o.run >= 0 {
		run = &h.runs[o.run]
		beside.startedAgain = run.startedAgain
		beside.attemptUnproved = o.kind == workflowJob && (run.unlisted && s.names(object) || !s.mayComeFromTheHead(object))
	}
	switch {
	case o.kind == workflowRun && !run.startedAgain:
		shown = s.owedOn(h.runsOf[head.repository], int(run.number), int(run.number)+listRuns.onPage(), func(run int32) (int32, int32) {
			return h.runs[run].number, h.runs[run].object
		})
		beside.runs = len(shown)
	case o.kind == checkSuite && (run == nil || !run.unlisted):
		shown = s.owedOnPage(listSuites, head.suites, int(o.place), 0)
		beside.suites = len(shown)
	case o.kind == workflowJob && beside.attemptUnproved:
		shown = s.owedOnPage(listJobs, run.jobs, int(o.place-run.firstJob), int(run.firstJob))
		beside.jobs = len(shown)
	case (o.kind == checkRun || o.kind == workflowJob) && (run == nil || !run.unlisted):
		shown = s.owedOnPage(listChecks, head.checks, int(o.place), 0)
		unread := int32(-1)
		shown = slices.DeleteFunc(shown, func(object int32) bool {
			c := &h.objects[object]
			if c.kind != workflowJob {
				return false
			}
			of := &h.runs[c.run]
			switch {
			case s.names(object) && !s.listAnswers(object):
				return true
			case of.object >= 0 && s.state[of.object] == owedNow && (unread < 0 || of.object < unread):
				unread = of.object
			}
			return false
		})
		beside.checks = len(shown)
		if unread >= 0 && len(shown) >= 2 {
			return s.requestOf(unread)
		}
	}
	return object, requestFor(kindsOfObjects[o.kind], beside), shown
}

func (s *installationScan) mayComeFromTheHead(job int32) bool {
	of := s.history.objects[job].run
	run, first := &s.history.runs[of], firstAttempt{}
	if !run.startedAgain {
		first = s.first[of]
		if at, listed := s.listed[processOf(s.pass.index)][of]; listed {
			first = first.listed(modelStart.Add(at), DefaultWaits.G)
		}
	}
	unread := !run.startedAgain && run.object >= 0 && s.state[run.object] != answered
	return mayComeFromTheHead(s.names(job), unread, first, s.history.jobSince(job))
}

func (s *installationScan) names(job int32) bool {
	return !s.history.runs[s.history.objects[job].run].unnamed || s.named[job] == int32(s.pass.index)+1
}

func (s *installationScan) listAnswers(job int32) bool {
	run := s.history.runs[s.history.objects[job].run].object
	return s.mayComeFromTheHead(job) && (run < 0 || s.state[run] != claimed)
}

func (s *installationScan) readsAlone(object int32) bool {
	return s.goesAlone[object] == int32(s.pass.index)+1
}

func (s *installationScan) owedOnPage(list repairRequest, listed []int32, before, first int) []int32 {
	from := first + (list.pageThatShows(before)-1)*list.onPage()
	return s.owedOn(listed, from, from+list.onPage(), func(object int32) (int32, int32) { return s.history.objects[object].place, object })
}

func (s *installationScan) owedOn(listed []int32, from, below int, at func(int32) (place, object int32)) (owed []int32) {
	first, _ := slices.BinarySearchFunc(listed, from, func(entry int32, from int) int {
		place, _ := at(entry)
		return int(place) - from
	})
	for _, entry := range listed[first:] {
		place, object := at(entry)
		if int(place) >= below {
			break
		}
		if s.state[object] == owedNow && !s.readsAlone(object) {
			owed = append(owed, object)
		}
	}
	return owed
}

func (s *installationScan) sendBatch(batch []int32, at time.Duration) {
	s.queries++
	ended, fault, failed, cut := s.send(s.pass, s.account, statusQuery, batch[0], batch, at)
	s.sends(ended)
	switch {
	case cut:
	case failed && !fault.empty || slices.ContainsFunc(batch, func(object int32) bool { return s.history.objects[object].failsQuery }):
		s.counts.failed++
		s.recoveryRun.sends[len(s.recoveryRun.sends)-1].applied = false
		s.failed = true
		if s.rule.dropsAFailedQuery {
			for _, object := range batch {
				s.state[object] = answered
			}
		}
	default:
		for _, object := range batch {
			if failed || at < s.history.refused[object] {
				s.counts.failed++
				s.hold(object, at)
				continue
			}
			s.apply(object, ended)
		}
	}
}

const (
	firstBatchFails = "the first query of a pass fails"
	listsFail       = "every list fails for a minute"
)

func passesTenSecondsIntoEachLease() []leasedPass {
	passes := make([]leasedPass, passesInAHistory)
	for i := range passes {
		passes[i].at = leasePeriodStart(i+1) + 10*time.Second
	}
	return passes
}

func everyRequestForSeveralFailsIn(passes int, limit limitKind) func(*rand.Rand, int, *recoveryHistory) {
	return func(_ *rand.Rand, _ int, h *recoveryHistory) {
		h.faults = []gitHubFault{{from: h.passes[0].at, to: h.passes[passes-1].at + 4*time.Minute, account: anyAccount, limit: limit,
			takes: h.takes(readAlone, 0), onlySeveral: true}}
	}
}

func cutWhileSeveralAreOnTheirWay(limit limitKind) func(int, *recoveryHistory, *recoveryRun, recoveryRule) (*recoveryHistory, bool) {
	return func(_ int, h *recoveryHistory, _ *recoveryRun, rule recoveryRule) (*recoveryHistory, bool) {
		run := newRecoveryRun(h, rule)
		run.pass(0)
		first := slices.IndexFunc(run.sends, func(s gitHubSend) bool { return s.limit == limit && s.objects > 1 })
		if first < 0 {
			return h, false
		}
		aimed, cut := *h, h.passes[0]
		cut.cut = run.sends[first].answered - 1
		aimed.passes = append([]leasedPass{cut, {at: cut.cut + 10*time.Second}}, h.passes[1:]...)
		return &aimed, true
	}
}

func singleReadsFillTheGraphQLLimit(_ *rand.Rand, _ int, h *recoveryHistory) {
	use, at := &h.use[0][statusReads], h.passes[0].at
	window := use.window(at)
	fills := use.limit*countStopsAt/100 - use.used(at, window) - CIRepairReadsPerPass/4
	use.bursts = []callersBurst{{at: use.reset(window) - gitHubRateWindow, requests: fills}}
}

func groupHistories() []historyKind {
	oneFailure := func(h *recoveryHistory, at time.Duration) gitHubFault {
		return gitHubFault{from: at, to: at + h.takes(statusQuery, 0), account: anyAccount, limit: statusReads, takes: h.takes(statusQuery, 0)}
	}
	statuses, lists := []int{statusesAlone, mixedWork}, []int{outageSlice, mixedWork}
	kinds := []historyKind{
		{name: firstBatchFails, works: statuses, draw: func(_ *rand.Rand, _ int, h *recoveryHistory) {
			fault := oneFailure(h, h.passes[0].at)
			fault.to, fault.onlySeveral = h.passes[0].at+time.Minute, true
			h.faults = []gitHubFault{fault}
		}},
		{name: "every query for several statuses fails in 4 passes of 65 minutes", works: statuses, draw: everyRequestForSeveralFailsIn(4, statusReads)},
		{name: "every query for several statuses fails in 5 passes of 65 minutes", works: statuses, draw: everyRequestForSeveralFailsIn(5, statusReads)},
		{name: "one status makes its query fail each time", works: statuses, draw: func(_ *rand.Rand, _ int, h *recoveryHistory) {
			h.objects[h.inOrder[0][statusReads][everyObject][6]].failsQuery = true
			h.countAnswered()
		}},
		{name: "GitHub fails twice in a pass, the second time for a status that goes alone", works: []int{statusesAlone}, draw: func(_ *rand.Rand, _ int, h *recoveryHistory) {
			at := h.passes[0].at
			h.faults = []gitHubFault{oneFailure(h, at), oneFailure(h, at+6*h.takes(statusQuery, 0))}
		}},
		{name: "a deploy cuts the pass while a query is on its way", works: statuses, aim: cutWhileSeveralAreOnTheirWay(statusReads)},
		{name: "a fourteenth query is needed in each pass", works: []int{shortRanges}},
		{name: "single reads fill the GraphQL limit in a pass", works: []int{mixedWork}, draw: singleReadsFillTheGraphQLLimit},
		{name: listsFail, works: lists, draw: func(_ *rand.Rand, _ int, h *recoveryHistory) {
			h.faults = []gitHubFault{{from: h.passes[0].at, to: h.passes[0].at + time.Minute, account: anyAccount, limit: restReads, takes: h.takes(readAlone, 0), onlySeveral: true}}
		}},
		{name: "every list fails in 5 passes", works: lists, draw: everyRequestForSeveralFailsIn(5, restReads)},
		{name: "a list leaves out one object in twenty", works: lists, draw: func(rng *rand.Rand, _ int, h *recoveryHistory) {
			for i := range h.objects {
				h.objects[i].leftOut = rng.IntN(20) == 0
			}
		}},
		{name: "one head in five has a list of suites over the client's limit", works: []int{outageSlice}, draw: func(rng *rand.Rand, _ int, h *recoveryHistory) {
			for i := range h.heads {
				h.heads[i].tooLarge = rng.IntN(5) == 0
			}
		}},
		{name: "a deploy cuts the pass while a list is on its way", works: lists, aim: cutWhileSeveralAreOnTheirWay(restReads)},
	}
	for i := range kinds {
		kinds[i].passes = passesTenSecondsIntoEachLease
	}
	return kinds
}

// Which request answers an owed object, by what else is owed on the page of the list that shows it: a
// list from two owed objects on, and a single read for one. The attempts of a run that was started
// again are read alone, because the repository's list shows only its newest one, under the time of the
// first. A job comes from the head's list of check runs only where times prove that it is of the first
// attempt: neither its receipt nor that list names one. Any other comes from the run's own list of jobs.
func TestAListAnswersWhatIsOwedOnItsPage(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		kind   objectKind
		beside owedBeside
		want   repairRequest
	}{
		{"one run", workflowRun, owedBeside{runs: 1}, readAlone},
		{"two runs of the repository", workflowRun, owedBeside{runs: 2}, listRuns},
		{"a run that was started again", workflowRun, owedBeside{runs: 2, startedAgain: true}, readAlone},
		{"one suite", checkSuite, owedBeside{suites: 1, checks: 9}, readAlone},
		{"two suites of a head", checkSuite, owedBeside{suites: 2}, listSuites},
		{"one check run", checkRun, owedBeside{checks: 1, suites: 9}, readAlone},
		{"a check run and its job", checkRun, owedBeside{checks: 2}, listChecks},
		{"a job of a first attempt", workflowJob, owedBeside{checks: 2, jobs: 9}, listChecks},
		{"two jobs whose attempt nothing proves", workflowJob, owedBeside{jobs: 2, attemptUnproved: true}, listJobs},
		{"one job whose attempt nothing proves", workflowJob, owedBeside{jobs: 1, checks: 9, attemptUnproved: true}, readAlone},
		{"a status", commitStatus, owedBeside{runs: 9, suites: 9, checks: 9, jobs: 9}, readAlone},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := requestFor(kindsOfObjects[c.kind], c.beside); got != c.want {
				t.Errorf("requestFor(%s, %+v) = %d, want %d", kindsOfObjects[c.kind], c.beside, got, c.want)
			}
		})
	}
}

// The page of a list that shows an object, by the number of the list's entries before it. A list of
// suites or of a run's jobs has 30 on a page, the others 100.
func TestThePageOfAListThatShowsAnObject(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		list   repairRequest
		before int
		want   int
	}{
		{listRuns, 0, 1}, {listRuns, 99, 1}, {listRuns, 100, 2},
		{listChecks, 99, 1}, {listChecks, 100, 2}, {listChecks, 250, 3},
		{listSuites, 29, 1}, {listSuites, 30, 2}, {listSuites, 60, 3},
		{listJobs, 29, 1}, {listJobs, 30, 2},
	} {
		if got := c.list.pageThatShows(c.before); got != c.want {
			t.Errorf("list %d shows the object after %d others on page %d, want %d", c.list, c.before, got, c.want)
		}
	}
}

// The turns of one of GitHub's two limits, from pass to pass. Of ten requests four are for needs and six
// for lost objects, and of those six openOfSix for the heads of open pull requests, the others for what
// is owed longest. A kind that has nothing to send at its turn leaves it to the other and keeps no claim
// to it: its counter starts again at 0.
func TestEveryKindGetsItsTurn(t *testing.T) {
	t.Parallel()
	all, needsAlone, lostAlone := turnOffer{openHead: true, oldest: true, need: true}, turnOffer{need: true}, turnOffer{oldest: true}
	for _, c := range []struct {
		name      string
		openOfSix int
		offers    []turnOffer
		want      string
	}{
		{"2 of 6 for open heads", 2, slices.Repeat([]turnOffer{all}, 20), "PNONOPNONOPNONOPNONO"},
		{"4 of 6 for open heads", 4, slices.Repeat([]turnOffer{all}, 20), "PNONPPNONPPNONPPNONP"},
		{"no open head", 2, slices.Repeat([]turnOffer{{oldest: true, need: true}}, 10), "ONONOONONO"},
		{"nothing owed", 2, slices.Repeat([]turnOffer{{}}, 3), "---"},
		{"a lost object after a long time of needs alone", 2, append(slices.Repeat([]turnOffer{needsAlone}, 9), all), "NNNNNNNNNP"},
		{"needs after a long time of lost objects alone", 2, append(slices.Repeat([]turnOffer{lostAlone}, 10), all, all, all, all), "OOOOOOOOOOPNON"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var turns repairTurns
			var got strings.Builder
			for _, offer := range c.offers {
				turn, after, ok := turns.next(offer, c.openOfSix)
				if turns = after; !ok {
					got.WriteByte('-')
					continue
				}
				got.WriteByte("PON"[turn])
			}
			if got.String() != c.want {
				t.Errorf("the requests go in the order %s, want %s", got.String(), c.want)
			}
		})
	}
}

// However the kinds come and go, one that has something to send waits for at most two, three or four
// requests of the others: every state that the counters can reach is tried with every offer.
func TestNoKindWaitsForMoreThanFourRequests(t *testing.T) {
	t.Parallel()
	type state struct {
		turns  repairTurns
		waited [3]int
	}
	for _, c := range []struct {
		openOfSix int
		want      [3]int
	}{
		{2, [3]int{forOpenHead: 4, forOldest: 3, forNeed: 2}},
		{4, [3]int{forOpenHead: 3, forOldest: 4, forNeed: 2}},
	} {
		var most [3]int
		states, seen := []state{{}}, map[state]bool{{}: true}
		for i := 0; i < len(states) && slices.Max(most[:]) <= 10; i++ {
			for offered := range 8 {
				has := [3]bool{forOpenHead: offered&1 > 0, forOldest: offered&2 > 0, forNeed: offered&4 > 0}
				turn, after, ok := states[i].turns.next(turnOffer{openHead: has[forOpenHead], oldest: has[forOldest], need: has[forNeed]}, c.openOfSix)
				if ok != (offered > 0) || ok && !has[turn] {
					t.Fatalf("offered %v at %+v, the turn is %d, %t", has, states[i].turns, turn, ok)
				}
				next := state{turns: after}
				for kind := range has {
					if has[kind] && turn != repairTurn(kind) {
						next.waited[kind] = states[i].waited[kind] + 1
						most[kind] = max(most[kind], next.waited[kind])
					}
				}
				if !seen[next] {
					seen[next] = true
					states = append(states, next)
				}
			}
		}
		if most != c.want {
			t.Errorf("%d of 6 for open heads: an open head, the oldest and a need wait for at most %v requests, want %v", c.openOfSix, most, c.want)
		}
	}
}

// Needs take every request that they can, one lost object is owed, and the other callers leave a pass few
// requests of GitHub's limits. Wherever the turns of the pass before stopped, the object is read in the
// first pass where five requests are left, and in the second where one is.
func TestNeedsLeaveALostObjectItsTurnWhenRequestsAreScarce(t *testing.T) {
	t.Parallel()
	outage, rule := outageOf(t, 1), theRule()
	reached := []repairTurns{{}}
	for i := 0; i < len(reached); i++ {
		for offered := range 8 {
			offer := turnOffer{openHead: offered&1 > 0, oldest: offered&2 > 0, need: offered&4 > 0}
			if _, after, ok := reached[i].next(offer, rule.openOfSix); ok && !slices.Contains(reached, after) {
				reached = append(reached, after)
			}
		}
	}
	for _, c := range []struct{ leaves, passes int }{{5, 1}, {1, 2}} {
		for _, work := range []int{eachAlone, statusesAlone} {
			for n, turns := range reached {
				for _, restLast := range []bool{false, true} {
					h := owedWorks[work].history(outage, seededFor(105, work, n), passesTenSecondsIntoEachLease(), 1, 0, 1)
					h.leaves = c.leaves
					run := newRecoveryRun(h, rule)
					run.turns[0], run.restLast[0] = [2]repairTurns{turns, turns}, restLast
					for pass := range c.passes {
						run.pass(pass)
					}
					if !run.done() {
						t.Errorf("%s, %d requests left to a pass, turns %+v, REST last %t: the object is still owed after pass %d", owedWorks[work].name, c.leaves, turns, restLast, c.passes)
					}
				}
			}
		}
	}
}

// The limits that a pass meets within itself. GitHub's two limits go in turn, REST first, and where one
// of them has nothing to send the other goes on. Statuses go together in at most 13 queries, and after a
// query that failed as a whole no more do. They then go alone in at most 4 passes of 65 minutes. Needs
// have a share of the pass that ends them while a lost object is owed, and one of GraphQL and one of
// bytes in any case.
func TestThePassEndsEachKindOfAskingAtItsLimit(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		got, want bool
	}{
		{"REST before the first request", restGoesNext(true, true, false), true},
		{"REST after a REST request", restGoesNext(true, true, true), false},
		{"REST after a REST request, with nothing to send by GraphQL", restGoesNext(true, false, true), true},
		{"REST with nothing to send", restGoesNext(false, true, false), false},
		{"a need past its share while a lost object is owed", needRoom(needMoment{needs: NeedReadsPerPass, lostOwed: true}) > 0, false},
		{"a need past its share with nothing lost", needRoom(needMoment{needs: NeedReadsPerPass}) > 0, true},
		{"the last need of its share", needRoom(needMoment{needs: NeedReadsPerPass - 1, lostOwed: true}) > 0, true},
		{"a need by GraphQL past its share with nothing lost", needRoom(needMoment{queries: NeedGraphQLReadsPerPass, graphQL: true}) > 0, false},
		{"a need just below the most bytes of needs", needRoom(needMoment{published: CIRepairNeedAnswerBytesPerPass - 1}) > 0, true},
		{"a need at the most bytes of needs with nothing lost", needRoom(needMoment{published: CIRepairNeedAnswerBytesPerPass}) > 0, false},
		{"a need after the pass has sent all it may", needRoom(needMoment{sent: CIRepairReadsPerPass}) > 0, false},
		{"a lost object just below the most bytes that a pass publishes", mayPublishMore(99, 100), true},
		{"a lost object at the most bytes that a pass publishes", mayPublishMore(100, 100), false},
		{"a thirteenth query", mayAskTogether(12, false), true},
		{"a fourteenth query", mayAskTogether(13, false), false},
		{"a query after one that failed as a whole", mayAskTogether(1, true), false},
		{"statuses alone in a fourth pass", mayAskAlone(3), true},
		{"statuses alone in a fifth pass", mayAskAlone(4), false},
	} {
		if c.got != c.want {
			t.Errorf("%s: %t, want %t", c.name, c.got, c.want)
		}
	}
}
