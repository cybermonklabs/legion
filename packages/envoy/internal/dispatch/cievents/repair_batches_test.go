package cievents

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	statusesPerQuery    = 20
	batchQueriesPerPass = 13
	passesThatGoAlone   = 4
	restReadPlaces      = 11
)

type batchScan struct {
	*recoveryRun
	pass     *modelPass
	at       time.Duration
	gathered [2][]int32
	alone    [2]bool
	queries  [2]int
}

func (r *recoveryRun) readInBatches(p *modelPass, accounts []int) (ended time.Duration) {
	s := &batchScan{recoveryRun: r, pass: p, at: p.at}
	for s.at < p.until {
		object, waits, ok := r.nextOf(p, accounts, bothKinds, s.at)
		if s.flush(accounts, object, ok) {
			continue
		}
		if !ok {
			if waits == never {
				break
			}
			s.at = waits
			continue
		}
		o := r.history.objects[object]
		at, gathered := r.paced(p, o.account, o.kind, s.at), len(s.gathered[o.account])
		if at >= p.until {
			break
		}
		m := r.moment(p, o.account, o.kind, at, 0)
		m.sent += gathered
		places := restReadPlaces
		if o.kind == statusReads {
			m.outstanding += int64(gathered)
			places = 1
		}
		room := r.rule.room(m)
		if gathered > 0 && room < places {
			s.sendBatch(o.account)
			continue
		}
		if room <= 0 {
			p.stopped[o.account][o.kind] = true
			continue
		}
		if o.kind == statusReads {
			if !s.alone[o.account] && s.queries[o.account] < batchQueriesPerPass {
				r.take(object)
				if s.gathered[o.account] = append(s.gathered[o.account], object); gathered+1 == statusesPerQuery {
					s.sendBatch(o.account)
				}
				continue
			}
			if !s.mayGoAlone() {
				p.stopped[o.account][statusReads] = true
				continue
			}
		}
		r.take(object)
		s.at, _ = r.readOne(p, object, at, 1, false)
	}
	for _, account := range accounts {
		s.giveBackNow(s.gathered[account])
	}
	return s.at
}

func (s *batchScan) flush(accounts []int, next int32, more bool) (sent bool) {
	objects := s.history.objects
	for _, account := range accounts {
		if batch := s.gathered[account]; len(batch) > 0 && (!more || objects[batch[0]].lossRange != objects[next].lossRange) {
			s.sendBatch(account)
			return true
		}
	}
	return false
}

func (s *batchScan) giveBackNow(objects []int32) {
	for _, object := range objects {
		s.putBack(object)
	}
}

func (s *batchScan) mayGoAlone() bool {
	if s.rule.neverAlone {
		return false
	}
	if s.pass.goesAlone {
		return true
	}
	s.passesAlone = slices.DeleteFunc(s.passesAlone, func(b time.Duration) bool { return s.pass.at-b >= CIRepairPassWindow })
	if len(s.passesAlone) >= passesThatGoAlone {
		return false
	}
	s.passesAlone = append(s.passesAlone, s.pass.at)
	s.pass.goesAlone = true
	return true
}

func (s *batchScan) sendBatch(account int) {
	p, batch := s.pass, s.gathered[account]
	s.gathered[account] = nil
	at := s.paced(p, account, statusReads, s.at)
	if at >= p.until || s.rule.room(s.moment(p, account, statusReads, at, 0)) <= 0 {
		s.giveBackNow(batch)
		p.stopped[account][statusReads] = true
		return
	}
	s.charge(p, account, statusReads, at, len(batch))
	s.queries[account]++
	takes := s.history.takes[statusReads]
	fault, failed := s.history.faultAt(at, account, statusReads, true)
	if failed {
		takes = fault.takes
	}
	whole := failed && !fault.empty || slices.ContainsFunc(batch, func(object int32) bool { return s.history.objects[object].failsQuery })
	s.at = at + takes
	if s.at > p.until {
		s.at = p.until
		s.counts.cut++
		for _, object := range batch {
			s.record(p, object, at, s.at, false)
		}
		s.giveBackNow(batch)
		return
	}
	if !whole {
		for _, object := range batch {
			answers := !failed && at >= s.history.objects[object].refusedUntil
			if answers {
				s.apply(object, s.at)
			} else {
				s.counts.failed++
				s.hold(object, at+CIRepairClaimLease)
			}
			s.record(p, object, at, s.at, answers)
		}
		return
	}
	s.counts.failed++
	s.alone[account] = true
	for i, object := range batch {
		at := s.paced(p, account, statusReads, s.at)
		m := s.moment(p, account, statusReads, at, 0)
		m.sent -= len(batch) - i
		if at >= p.until || !s.mayGoAlone() || s.rule.room(m) <= 0 {
			s.giveBackNow(batch[i:])
			p.stopped[account][statusReads] = true
			return
		}
		s.at, _ = s.readOne(p, object, at, 0, false)
	}
}

func inBatches(rule recoveryRule) recoveryRule {
	rule.batches = true
	return rule
}

func neverAlone(rule recoveryRule) recoveryRule {
	rule.batches, rule.neverAlone = true, true
	return rule
}

type batchCase struct {
	name  string
	works []owedWork
	build func(h *recoveryHistory, rule recoveryRule) *recoveryHistory
}

const firstBatchFails = "the first query of a pass fails"

func passesTenSecondsIntoEachLease() []leasedPass {
	passes := make([]leasedPass, drawnPasses)
	for i := range passes {
		passes[i].at = leasePeriodStart(i+1) + 10*time.Second
	}
	return passes
}

func everyBatchFailsIn(passes int) func(*recoveryHistory, recoveryRule) *recoveryHistory {
	return func(h *recoveryHistory, _ recoveryRule) *recoveryHistory {
		h.faults = []gitHubFault{{from: h.passes[0].at, to: h.passes[passes-1].at + 4*time.Minute, account: anyAccount, kind: statusReads,
			takes: h.takes[statusReads], onlyBatches: true}}
		return h
	}
}

func cutWhileABatchIsOnItsWay(h *recoveryHistory, rule recoveryRule) *recoveryHistory {
	run := newRecoveryRun(h, inBatches(rule))
	run.pass(0)
	first := slices.IndexFunc(run.sends, func(s gitHubSend) bool { return h.objects[s.object].kind == statusReads })
	if first < 0 {
		return h
	}
	cut := h.passes[0]
	cut.cut = run.sends[first].answered - 1
	h.passes = append([]leasedPass{cut, {at: cut.cut + 10*time.Second}}, h.passes[1:]...)
	return h
}

func fourteenthBatchInEachPass(h *recoveryHistory, _ recoveryRule) *recoveryHistory {
	for i := range h.objects {
		o := &h.objects[i]
		o.kind = limitKind(i % 2)
		o.lossRange = i/CIRepairReadsPerPass*9 + max(i%CIRepairReadsPerPass-1, 0)/11
	}
	h.order()
	return h
}

func singleReadsFillTheGraphQLLimit(h *recoveryHistory, _ recoveryRule) *recoveryHistory {
	use, at := &h.use[0][statusReads], h.passes[0].at
	fills := use.limit*CIRepairUsedCeiling/100 - use.used(at, use.window(at)) - CIRepairReadsPerPass/4
	use.bursts = []callersBurst{{at: at, requests: fills}}
	return h
}

func batchCases() []batchCase {
	statuses, both := []owedWork{owedWorks[1]}, []owedWork{owedWorks[2]}
	either := []owedWork{owedWorks[1], owedWorks[2]}
	oneFailure := func(h *recoveryHistory, at time.Duration) gitHubFault {
		return gitHubFault{from: at, to: at + h.takes[statusReads], account: anyAccount, kind: statusReads, takes: h.takes[statusReads]}
	}
	return []batchCase{
		{name: firstBatchFails, works: either, build: func(h *recoveryHistory, _ recoveryRule) *recoveryHistory {
			fault := oneFailure(h, h.passes[0].at)
			fault.to = h.passes[0].at + time.Minute
			fault.onlyBatches = true
			h.faults = []gitHubFault{fault}
			return h
		}},
		{name: "every query for several statuses fails in 4 passes of 65 minutes", works: either, build: everyBatchFailsIn(4)},
		{name: "every query for several statuses fails in 5 passes of 65 minutes", works: either, build: everyBatchFailsIn(5)},
		{name: "one status makes its query fail each time", works: either, build: func(h *recoveryHistory, _ recoveryRule) *recoveryHistory {
			h.objects[h.inOrder[0][statusReads][6]].failsQuery = true
			return h
		}},
		{name: "GitHub fails twice in a pass, the second time for a status that goes alone", works: statuses, build: func(h *recoveryHistory, _ recoveryRule) *recoveryHistory {
			at := h.passes[0].at
			h.faults = []gitHubFault{oneFailure(h, at), oneFailure(h, at+6*h.takes[statusReads])}
			return h
		}},
		{name: "a deploy cuts the pass while a query is on its way", works: either, build: cutWhileABatchIsOnItsWay},
		{name: "a fourteenth query is needed in each pass, a fifth pass included", works: both, build: fourteenthBatchInEachPass},
		{name: "single reads fill the GraphQL limit in a pass", works: both, build: singleReadsFillTheGraphQLLimit},
	}
}

func objectNames(h *recoveryHistory, objects []int32) string {
	byWork := map[string][]string{}
	var order []string
	sorted := slices.Sorted(slices.Values(objects))
	for i := 0; i < len(sorted); i++ {
		o := h.objects[sorted[i]]
		of := fmt.Sprintf("%s of %s", []string{"REST objects", "statuses"}[o.kind], []string{"A", "B"}[o.account])
		if byWork[of] == nil {
			order = append(order, of)
		}
		first := sorted[i]
		for i+1 < len(sorted) && sorted[i+1] == sorted[i]+1 && h.objects[sorted[i+1]].account == o.account && h.objects[sorted[i+1]].kind == o.kind {
			i++
		}
		if first == sorted[i] {
			byWork[of] = append(byWork[of], fmt.Sprint(first+1))
		} else {
			byWork[of] = append(byWork[of], fmt.Sprintf("%d to %d", first+1, sorted[i]+1))
		}
	}
	var names []string
	for _, of := range order {
		names = append(names, of+": "+strings.Join(byWork[of], ", "))
	}
	return strings.Join(names, "; ")
}

type batchRow struct {
	rule, history            string
	apart                    bool
	histories, lateHistories int
	laterThanMain, laterThan int
	lateAlone                int
	by                       time.Duration
	unread                   int
	first                    string
	mainLoses                int
	mainLosesFirst           string
	single, batched          recoveryCounts
	pastCeiling              bool
}

func (row *batchRow) add(work string, h *recoveryHistory, main *recoveryRun, rule recoveryRule) {
	single, batched := newRecoveryRun(h, rule), newRecoveryRun(h, inBatches(rule))
	if rule.neverAlone {
		batched = newRecoveryRun(h, rule)
		single = newRecoveryRun(h, branchRule(rule.form))
	}
	var late, alsoAlone []int32
	pass := -1
	seenMain, seenSingle := 0, 0
	seen := make([]bool, len(h.objects))
	owes := func(object int32, i int) {
		if seen[object] {
			return
		}
		seen[object] = true
		late = append(late, object)
		if single.applied[object] == never {
			alsoAlone = append(alsoAlone, object)
		}
		if pass < 0 {
			pass = i
		}
	}
	for i := range h.passes {
		single.pass(i)
		batched.pass(i)
		for ; seenMain < main.newsAfter[i]; seenMain++ {
			if object := main.news[seenMain]; batched.applied[object] == never {
				row.laterThanMain++
				owes(object, i)
			}
		}
		for ; seenSingle < single.newsAfter[i]; seenSingle++ {
			if object := single.news[seenSingle]; batched.applied[object] == never {
				row.laterThan++
				owes(object, i)
			}
		}
	}
	latest, unread := delays(late, batched, main, single)
	row.histories++
	row.lateAlone += len(alsoAlone)
	row.mainLoses += len(main.lost)
	if row.mainLosesFirst == "" && len(main.lost) > 0 {
		row.mainLosesFirst = objectNames(h, main.lost)
	}
	row.pastCeiling = row.pastCeiling || single.counts.pastCeiling || batched.counts.pastCeiling
	row.single.requests, row.single.queries = row.single.requests+single.counts.requests, row.single.queries+single.counts.queries
	row.batched.requests, row.batched.queries = row.batched.requests+batched.counts.requests, row.batched.queries+batched.counts.queries
	if len(late) == 0 {
		return
	}
	row.lateHistories++
	if row.first == "" {
		row.first = fmt.Sprintf("%s: after the pass at %s, %s", work, clockTime(h.passes[pass].at), objectNames(h, late))
	}
	row.by, row.unread = max(row.by, latest), max(row.unread, unread)
}

func (row *batchRow) join(other batchRow) {
	row.histories += other.histories
	row.lateHistories += other.lateHistories
	row.laterThanMain += other.laterThanMain
	row.laterThan += other.laterThan
	row.lateAlone += other.lateAlone
	row.mainLoses += other.mainLoses
	row.single.requests, row.single.queries = row.single.requests+other.single.requests, row.single.queries+other.single.queries
	row.batched.requests, row.batched.queries = row.batched.requests+other.batched.requests, row.batched.queries+other.batched.queries
	row.pastCeiling = row.pastCeiling || other.pastCeiling
	if row.first == "" {
		row.first = other.first
	}
	if row.mainLosesFirst == "" {
		row.mainLosesFirst = other.mainLosesFirst
	}
	row.by, row.unread = max(row.by, other.by), max(row.unread, other.unread)
}

func (row *batchRow) String() string {
	verdict := "never later"
	switch {
	case row.histories == 0:
		verdict = "no such read"
	case row.lateHistories > 0:
		verdict = "**later**"
	}
	if row.apart {
		verdict += " (apart)"
	}
	first := row.first
	if len(first) > 600 {
		first = first[:600] + " ..."
	}
	loses := row.mainLosesFirst
	if len(loses) > 200 {
		loses = loses[:200] + " ..."
	}
	return fmt.Sprintf("| %s | %s | %s | %d of %d | %d | %d | %d | %s | %s | %d (%s) | %d + %d | %d + %d |", row.rule, row.history, verdict,
		row.lateHistories, row.histories, row.laterThanMain, row.laterThan, row.lateAlone, delayText(row.by, row.unread), first, row.mainLoses, loses,
		row.single.requests, row.single.queries, row.batched.requests, row.batched.queries)
}

const batchTableHead = "\n| Rule | History | Statuses in batches | Late histories | Objects later than main | Later than with single reads |" +
	" Of both, late with single reads too | Latest by | First late objects | main loses | Single reads: REST + GraphQL | Batches: REST + GraphQL |\n" +
	"| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |\n"

func runBatchCase(c batchCase, rule recoveryRule) *batchRow {
	row := &batchRow{rule: rule.String(), history: c.name}
	for i, work := range c.works {
		h := c.build(work.history(seededFor(100, i, 0), passesTenSecondsIntoEachLease(), 0.5), rule)
		row.add(work.name, h, runMain(h), rule)
	}
	return row
}
