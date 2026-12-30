package cievents

import (
	"math"
	"slices"
	"time"

	"github.com/sjawhar/envoy/githubrate"
)

const (
	never           = time.Duration(math.MaxInt64)
	anyAccount      = -1
	anyKind         = limitKind(-1)
	countRetryEvery = 10 * time.Second
	countRetries    = 6
)

var modelStart = time.Date(2026, 12, 18, 13, 0, 0, 0, time.UTC)

type limitKind int

const (
	restReads limitKind = iota
	statusReads
)

type lostObject struct {
	account      int
	kind         limitKind
	lossRange    int
	refusedUntil time.Duration
	failsQuery   bool
	expires      time.Duration
}

type gitHubFault struct {
	from, to    time.Duration
	account     int
	kind        limitKind
	takes       time.Duration
	onlyBatches bool
	empty       bool
}

type countFault struct {
	from, to     time.Duration
	otherCounter bool
}

type callersBurst struct {
	at       time.Duration
	requests int
}

type callersUse struct {
	limit  int
	resets time.Duration
	hourly []int
	bursts []callersBurst
}

func (u *callersUse) window(at time.Duration) int {
	return int((at + gitHubRateWindow - u.resets) / gitHubRateWindow)
}

func (u *callersUse) reset(window int) time.Duration {
	return u.resets + time.Duration(window)*gitHubRateWindow
}

func (u *callersUse) used(at time.Duration, window int) int {
	began := u.reset(window) - gitHubRateWindow
	perHour := u.hourly[min(window, len(u.hourly)-1)]
	used := int((int64(perHour)*int64(at-began) + int64(gitHubRateWindow) - 1) / int64(gitHubRateWindow))
	for _, b := range u.bursts {
		if b.at >= began && b.at <= at {
			used += b.requests
		}
	}
	return min(used, u.limit)
}

type recoveryHistory struct {
	passes      []leasedPass
	objects     []lostObject
	accounts    int
	use         [2][2]callersUse
	faults      []gitHubFault
	countFaults []countFault
	takes       [2]time.Duration
	inOrder     [2][2][]int32
}

func (h *recoveryHistory) order() {
	h.inOrder = [2][2][]int32{}
	for i, o := range h.objects {
		h.inOrder[o.account][o.kind] = append(h.inOrder[o.account][o.kind], int32(i))
	}
}

func (h *recoveryHistory) ends() time.Duration {
	return h.passes[len(h.passes)-1].at + reconcileInterval
}

type gitHubSend struct {
	object   int32
	pass     int32
	at       time.Duration
	answered time.Duration
	applied  bool
}

type modelClaim struct {
	object int32
	until  time.Duration
}

type recoveryCounts struct {
	requests, queries     int
	failed, cut           int
	uncounted, pastTheCap int
	leaseTaken, atCeiling int
	longest               time.Duration
	pastCeiling           bool
	uncountedSend         bool
	mostPasses            int
}

type recoveryRun struct {
	history     *recoveryHistory
	rule        recoveryRule
	applied     []time.Duration
	asked       []bool
	lost        []int32
	next        [2][2]int
	again       [2][2][]int32
	claims      []modelClaim
	own         [2][2]struct{ window, used int }
	began       []time.Duration
	passesAlone []time.Duration
	servedUntil time.Duration
	busyUntil   time.Duration
	news        []int32
	newsAfter   []int
	sends       []gitHubSend
	counts      recoveryCounts
	readAgain   []int32
}

func newRecoveryRun(h *recoveryHistory, rule recoveryRule) *recoveryRun {
	r := &recoveryRun{history: h, rule: rule, applied: make([]time.Duration, len(h.objects)),
		asked: make([]bool, len(h.objects))}
	for i := range r.applied {
		r.applied[i] = never
	}
	return r
}

func runMain(h *recoveryHistory) *recoveryRun {
	main := newRecoveryRun(h, mainRule())
	for i := range h.passes {
		main.pass(i)
	}
	return main
}

type modelPass struct {
	index       int
	at, until   time.Duration
	passesBegun int
	total       int
	sent        [2]int
	extras      [2]int
	last        [2][2]time.Duration
	slot        [2]time.Duration
	ready       [2]time.Duration
	counted     [2]bool
	stopped     [2][2]bool
	found       [2]githubrate.Window
	foundOwn    [2]int
	served      bool
	periodEnds  time.Duration
	goesAlone   bool
}

func (r *recoveryRun) pass(index int) {
	defer func() { r.newsAfter = append(r.newsAfter, len(r.news)) }()
	leased := r.history.passes[index]
	if leased.at < r.busyUntil || leased.at < r.servedUntil {
		r.counts.leaseTaken++
		return
	}
	r.giveBack(leased.at)
	p := &modelPass{index: index, at: leased.at, until: leased.at + reconcileInterval, periodEnds: leased.periodEnds()}
	if leased.cut != 0 {
		p.until = min(p.until, leased.cut)
	}
	r.began = slices.DeleteFunc(r.began, func(b time.Duration) bool { return leased.at-b >= CIRepairPassWindow })
	p.passesBegun = len(r.began)
	if !r.rule.isMain && p.passesBegun >= CIRepairPassesPerHour && r.owes() {
		r.counts.pastTheCap++
	}
	for account := range r.history.accounts {
		r.count(p, account)
	}
	ended := leased.at
	for _, accounts := range r.groups() {
		if r.rule.batches {
			ended = max(ended, r.readInBatches(p, accounts))
		} else {
			ended = max(ended, r.read(p, accounts))
		}
	}
	if r.rule.extra != nil && !r.rule.afterTheLease {
		began := ended
		for _, accounts := range r.groups() {
			ended = max(ended, r.readExtras(p, accounts, began))
		}
	}
	if p.total > 0 {
		r.began = append(r.began, leased.at)
		r.counts.mostPasses = max(r.counts.mostPasses, len(r.began))
	}
	r.counts.longest = max(r.counts.longest, ended-leased.at)
	r.busyUntil = ended
	if leased.cut != 0 {
		r.busyUntil = leased.cut
		return
	}
	r.servedUntil = p.periodEnds
	if r.rule.extra != nil && r.rule.afterTheLease {
		p.served, p.until = true, never
		for _, accounts := range r.groups() {
			r.readExtras(p, accounts, ended)
		}
	}
}

func (r *recoveryRun) groups() [][]int {
	switch {
	case r.history.accounts == 1:
		return [][]int{{0}}
	case r.rule.form.wholePass:
		return [][]int{{0, 1}}
	default:
		return [][]int{{0}, {1}}
	}
}

func (r *recoveryRun) count(p *modelPass, account int) {
	use, at := &r.history.use[account][restReads], p.at
	window := use.window(at)
	used := min(use.used(at, window)+r.ownUsed(account, restReads, window), use.limit)
	p.found[account] = githubrate.Window{Resource: githubrate.Core, Limit: use.limit, Used: used, Remaining: use.limit - used,
		Reset: modelStart.Add(use.reset(window))}
	p.foundOwn[account] = r.ownUsed(account, restReads, window)
	p.ready[account], p.counted[account] = at, true
	if r.rule.isMain {
		return
	}
	for try := 0; ; try++ {
		i := slices.IndexFunc(r.history.countFaults, func(f countFault) bool {
			return p.ready[account] >= f.from && p.ready[account] < f.to
		})
		if i < 0 {
			return
		}
		if r.history.countFaults[i].otherCounter || r.rule.asksOnce || try == countRetries {
			p.counted[account] = false
			r.counts.uncounted++
			return
		}
		p.ready[account] += countRetryEvery
	}
}

func (r *recoveryRun) ownUsed(account int, kind limitKind, window int) int {
	if own := r.own[account][kind]; own.window == window {
		return own.used
	}
	return 0
}

func (r *recoveryRun) owes() bool {
	for account := range r.history.accounts {
		for _, kind := range []limitKind{restReads, statusReads} {
			if _, ok := r.oldest(account, kind); ok {
				return true
			}
		}
	}
	return false
}

func (r *recoveryRun) oldest(account int, kind limitKind) (object int32, ok bool) {
	object = math.MaxInt32
	if again := r.again[account][kind]; len(again) != 0 {
		object = again[0]
	}
	if order := r.history.inOrder[account][kind]; r.next[account][kind] < len(order) {
		object = min(object, order[r.next[account][kind]])
	}
	return object, object != math.MaxInt32
}

func (r *recoveryRun) take(object int32) {
	o := r.history.objects[object]
	if list := r.again[o.account][o.kind]; len(list) != 0 && list[0] == object {
		r.again[o.account][o.kind] = list[1:]
		return
	}
	r.next[o.account][o.kind]++
}

func (r *recoveryRun) putBack(object int32) {
	o := r.history.objects[object]
	list := slices.Clone(r.again[o.account][o.kind])
	at, _ := slices.BinarySearch(list, object)
	r.again[o.account][o.kind] = slices.Insert(list, at, object)
}

func (r *recoveryRun) giveBack(at time.Duration) {
	r.claims = slices.DeleteFunc(r.claims, func(c modelClaim) bool {
		if c.until > at {
			return false
		}
		r.putBack(c.object)
		return true
	})
}

func (r *recoveryRun) hold(object int32, until time.Duration) {
	if r.rule.isMain {
		r.lost = append(r.lost, object)
		return
	}
	r.claims = append(r.claims, modelClaim{object: object, until: until})
}

func (r *recoveryRun) moment(p *modelPass, account int, kind limitKind, at time.Duration, onTheirWay int) ruleMoment {
	use := &r.history.use[account][kind]
	window := use.window(at)
	others, own := use.used(at, window), r.ownUsed(account, kind, window)
	used, reset := min(others+own, use.limit), use.reset(window)
	m := ruleMoment{
		repairMoment: repairMoment{
			window: githubrate.Window{Limit: use.limit, Used: used - onTheirWay, Reset: modelStart.Add(reset)}, counted: p.counted[account],
			outstanding: int64(onTheirWay), sent: p.sent[account], passesBegun: p.passesBegun,
		},
		now: modelStart.Add(at), rest: kind == restReads, share: p.sent[account] + CIRepairReadsPerPass - p.total, extras: p.extras[account],
		began: modelStart.Add(p.at), found: p.found[account], foundOwn: p.foundOwn[account], served: p.served,
		periodEnds: modelStart.Add(p.periodEnds),
	}
	if r.rule.foresees {
		m.othersToGo = use.used(reset-1, window) - others
	}
	return m
}

func (r *recoveryRun) charge(p *modelPass, account int, kind limitKind, at time.Duration, places int) {
	use := &r.history.use[account][kind]
	window := use.window(at)
	if r.own[account][kind].window != window {
		r.own[account][kind] = struct{ window, used int }{window: window}
	}
	if (use.used(at, window)+r.own[account][kind].used)*100 >= use.limit*CIRepairUsedCeiling {
		r.counts.pastCeiling = true
	}
	r.counts.uncountedSend = r.counts.uncountedSend || !p.counted[account]
	r.own[account][kind].used++
	p.sent[account] += places
	p.total += places
	p.last[account][kind] = at
	if kind == statusReads {
		r.counts.queries++
	} else {
		r.counts.requests++
	}
}

func (h *recoveryHistory) faultAt(at time.Duration, account int, kind limitKind, batch bool) (gitHubFault, bool) {
	for _, f := range h.faults {
		if at >= f.from && at < f.to && (f.account == anyAccount || f.account == account) && (f.kind == anyKind || f.kind == kind) &&
			(batch || !f.onlyBatches) {
			return f, true
		}
	}
	return gitHubFault{}, false
}

func (r *recoveryRun) readOne(p *modelPass, object int32, at time.Duration, places int, extra bool) (answered time.Duration, applied bool) {
	o := r.history.objects[object]
	r.charge(p, o.account, o.kind, at, places)
	takes := r.history.takes[o.kind]
	fault, failed := r.history.faultAt(at, o.account, o.kind, false)
	if failed {
		takes = fault.takes
	}
	failed = failed || at < o.refusedUntil || o.failsQuery
	answered = at + takes
	until := at + CIRepairClaimLease
	if extra {
		until = at
	}
	switch {
	case answered > p.until:
		r.counts.cut++
		answered, failed = p.until, true
		r.hold(object, until)
	case failed:
		r.counts.failed++
		r.hold(object, until)
	default:
		r.apply(object, answered)
	}
	r.record(p, object, at, answered, !failed)
	return answered, !failed
}

func (r *recoveryRun) record(p *modelPass, object int32, at, answered time.Duration, applied bool) {
	if r.asked[object] {
		r.readAgain = append(r.readAgain, object)
	}
	r.asked[object] = true
	r.sends = append(r.sends, gitHubSend{object: object, pass: int32(p.index), at: at, answered: answered, applied: applied})
}

func (r *recoveryRun) apply(object int32, at time.Duration) {
	r.applied[object] = at
	r.news = append(r.news, object)
}

func (r *recoveryRun) nextOf(p *modelPass, accounts []int, kinds []limitKind, at time.Duration) (object int32, waits time.Duration, ok bool) {
	object, waits = math.MaxInt32, never
	for _, account := range accounts {
		for _, kind := range kinds {
			if p.stopped[account][kind] {
				continue
			}
			oldest, owed := r.oldest(account, kind)
			switch {
			case !owed:
			case p.ready[account] > at:
				waits = min(waits, p.ready[account])
			default:
				object = min(object, oldest)
			}
		}
	}
	return object, waits, object != math.MaxInt32
}

var bothKinds, restAlone = []limitKind{restReads, statusReads}, []limitKind{restReads}

func (r *recoveryRun) read(p *modelPass, accounts []int) (ended time.Duration) {
	type worker struct {
		free    time.Duration
		account int
		kind    limitKind
	}
	workers := make([]worker, r.rule.form.readers)
	for i := range workers {
		workers[i].free = p.at
	}
	ended = p.at
	for {
		w := &workers[0]
		for i := range workers[1:] {
			if workers[i+1].free < w.free {
				w = &workers[i+1]
			}
		}
		if w.free >= p.until {
			return ended
		}
		object, waits, ok := r.nextOf(p, accounts, bothKinds, w.free)
		if !ok {
			if waits == never {
				return ended
			}
			w.free = waits
			continue
		}
		o := r.history.objects[object]
		at := r.paced(p, o.account, o.kind, w.free)
		if !r.rule.isMain && o.kind == statusReads {
			at = max(at, p.slot[o.account])
		}
		if at >= p.until {
			w.free = never
			continue
		}
		onTheirWay := 0
		for i := range workers {
			if other := &workers[i]; other != w && other.free > at && other.free != never && other.account == o.account && other.kind == o.kind {
				onTheirWay++
			}
		}
		m := r.moment(p, o.account, o.kind, at, onTheirWay)
		if r.rule.room(m) <= 0 {
			if m.counted && roomUnder(m, CIRepairUsedCeiling) == 0 {
				r.counts.atCeiling++
			}
			p.stopped[o.account][o.kind] = true
			if r.rule.stopsWhole {
				p.stopped[o.account] = [2]bool{true, true}
			}
			continue
		}
		r.take(object)
		answered, _ := r.readOne(p, object, at, 1, false)
		*w = worker{free: answered, account: o.account, kind: o.kind}
		if o.kind == statusReads {
			p.slot[o.account] = answered
		}
		ended = max(ended, answered)
	}
}

func (r *recoveryRun) paced(p *modelPass, account int, kind limitKind, at time.Duration) time.Duration {
	if r.rule.isMain || p.sent[account] < r.rule.form.readers {
		return at
	}
	return max(at, p.last[account][kind]+CIRepairReadPace)
}

func (r *recoveryRun) readExtras(p *modelPass, accounts []int, from time.Duration) (ended time.Duration) {
	at := from
	for _, account := range accounts {
		p.stopped[account] = [2]bool{}
		at = max(at, p.ready[account])
	}
	for {
		object, _, ok := r.nextOf(p, accounts, restAlone, at)
		if !ok {
			return at
		}
		account := r.history.objects[object].account
		at = max(at, p.last[account][restReads]+CIRepairReadPace)
		if at >= p.until {
			return at
		}
		if r.rule.extra(r.moment(p, account, restReads, at, 0)) <= 0 {
			p.stopped[account][restReads] = true
			continue
		}
		r.take(object)
		answered, applied := r.readOne(p, object, at, 0, true)
		p.extras[account]++
		at = answered
		if !applied {
			return at
		}
	}
}
