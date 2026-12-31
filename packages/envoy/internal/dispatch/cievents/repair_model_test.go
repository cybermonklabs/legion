package cievents

import (
	"math"
	"slices"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	never           = time.Duration(math.MaxInt64)
	anyAccount      = -1
	anyLimit        = limitKind(-1)
	countRetryEvery = 10 * time.Second
	countRetries    = 6
	suitesInAList   = 1000
	credential      = int32(-1)
	need            = int32(-2)
)

const (
	redirectsPerRequest = 21.0 / 390055
	tokenLife           = time.Hour
	lookupLife          = 10 * time.Minute
)

var modelStart = time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)

type limitKind int

const (
	restReads limitKind = iota
	statusReads
)

type objectKind uint8

const (
	workflowRun objectKind = iota
	checkSuite
	checkRun
	workflowJob
	commitStatus
)

var kindsOfObjects = [...]string{contracts.GithubWorkflowRun, contracts.GithubCheckSuite, contracts.GithubCheckRun,
	contracts.GithubWorkflowJob, contracts.GithubStatusKind}

func (k objectKind) limit() limitKind {
	if k == commitStatus {
		return statusReads
	}
	return restReads
}

const statusQuery = listJobs + 1

type lostObject struct {
	head, run  int32
	place      int32
	stored     int32
	lossRange  int32
	kind       objectKind
	account    uint8
	failsQuery bool
	leftOut    bool
	late       bool
}

type lostHead struct {
	repository int32
	open       bool
	tooLarge   bool
	suites     []int32
	checks     []int32
}

type lostRun struct {
	number       int32
	firstJob     int32
	object       int32
	startedAgain bool
	unlisted     bool
	unnamed      bool
	jobs         []int32
}

type gitHubFault struct {
	from, to    time.Duration
	account     int
	limit       limitKind
	takes       time.Duration
	onlySeveral bool
	empty       bool
}

type countFault struct {
	from, to, age time.Duration
}

type callersBurst struct {
	at       time.Duration
	requests int
}

type timedCaller struct {
	every, lasts time.Duration
	requests     int
}

func (c timedCaller) sentUntil(at time.Duration) int {
	if c.every == 0 {
		return 0
	}
	at += gitHubRateWindow
	return int(at/c.every)*c.requests + int(min(at%c.every, c.lasts)*time.Duration(c.requests)/c.lasts)
}

func (c timedCaller) inAWindow() int {
	return c.sentUntil(gitHubRateWindow) - c.sentUntil(0)
}

type callersUse struct {
	timed  timedCaller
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
	used += u.timed.sentUntil(at) - u.timed.sentUntil(began)
	for _, b := range u.bursts {
		if b.at >= began && b.at <= at {
			used += b.requests
		}
	}
	return min(used, u.limit)
}

type recoveryHistory struct {
	lostObjects
	passes           []leasedPass
	accounts         int
	use              [2][2]callersUse
	faults           []gitHubFault
	countFaults      []countFault
	refused          map[int32]time.Duration
	leaves           int
	lostAt           []time.Duration
	slower           float64
	answered         int
	recorded         []leasedPass
	clock            time.Duration
	drawn            uint64
	noOrdinaryAnswer bool
}

func (h *recoveryHistory) takes(request repairRequest, number int) time.Duration {
	of := measuredTimes[request]
	return time.Duration(h.slower * float64(of[number%len(of)]))
}

func (h *recoveryHistory) lostBy(object int32, at time.Duration) bool {
	return int(object) >= len(h.lostAt) || h.lostAt[object] <= at
}

func (h *recoveryHistory) countAnswered() {
	h.answered = 0
	for _, o := range h.objects {
		if !o.failsQuery {
			h.answered++
		}
	}
}

type gitHubSend struct {
	object   int32
	pass     int32
	objects  int32
	account  uint8
	limit    limitKind
	request  repairRequest
	at       time.Duration
	answered time.Duration
	applied  bool
}

const (
	processOfEachPass = "aaabbbbbbaaaaaaaaaabbbbbbbbbbbaaabbbbbbbbbbbbbbaabbbbbbbbbbbbaaaaaaaaabbbaabbbbaabbbbbbbbbabbaaaabbbbaaaba" +
		"bbbbbbabbaaaaaaabaaaabbbbbbbaaaaaaaaababaaabbbbbbbbbbaaabbbbbabbbbabbbabbbbbbbbaabaabbabbbbbbabbbbaaabbbbb" +
		"bbbbbbbbbbbabbbbbbbbbbbbbbaaabaaaaaaaaaaaaaaaabbaaaaaaaaaaaccccccccdcccccccccceffffeffffffffeefffggggggggg"
	passesOfAProcess = 150
)

func processOf(pass int) [3]int {
	day, at := pass/len(processOfEachPass), pass%len(processOfEachPass)
	return [3]int{pass / passesOfAProcess, day, int(processOfEachPass[at])}
}

func (h *recoveryHistory) receivedAt(object int32) time.Duration {
	return time.Duration(h.objects[object].stored)*time.Second + oldestHasLeft - contracts.GitHubCIReceiptTTL
}

func (h *recoveryHistory) jobSince(job int32) time.Time {
	since := modelStart.Add(h.receivedAt(job))
	if h.objects[job].late {
		since = since.Add(time.Second)
	}
	return since
}

func (h *recoveryHistory) firstAttempts() []firstAttempt {
	first := make([]firstAttempt, len(h.runs))
	for object, o := range h.objects {
		if o.run >= 0 {
			first[o.run] = first[o.run].updated(modelStart.Add(h.receivedAt(int32(object))))
		}
	}
	return first
}

type modelClaim struct {
	object int32
	until  time.Duration
}

type sentSinceNamed struct {
	Requests           int `json:"requests_of_the_repair"`
	MostByOthers       int `json:"most_by_other_callers"`
	AfterOthers        int `json:"requests_after_any_by_other_callers"`
	MostByEarlierPass  int `json:"most_by_earlier_passes"`
	AfterEarlierPasses int `json:"requests_after_any_by_earlier_passes"`
}

func (s *sentSinceNamed) add(of sentSinceNamed) {
	s.Requests, s.AfterOthers, s.AfterEarlierPasses = s.Requests+of.Requests, s.AfterOthers+of.AfterOthers, s.AfterEarlierPasses+of.AfterEarlierPasses
	s.MostByOthers, s.MostByEarlierPass = max(s.MostByOthers, of.MostByOthers), max(s.MostByEarlierPass, of.MostByEarlierPass)
}

type recoveryCounts struct {
	failed, cut           int
	uncounted, pastTheCap int
	leaseTaken, atCeiling int
	unfinished            int
	longest               time.Duration
	uncountedSend         bool
	mostPasses            int
	mostUsed              [2][2]int
	mostPublished         int
	atTheStop             bool
	sinceNamed            sentSinceNamed
}

type objectState uint8

const (
	owedNow objectState = iota
	claimed
	answered
)

type scanCursor struct {
	next  int
	again []int32
}

type recoveryRun struct {
	history     *recoveryHistory
	rule        recoveryRule
	applied     []time.Duration
	state       []objectState
	goesAlone   []int32
	named       []int32
	lastAsked   []int32
	cursors     [2][2][2]scanCursor
	claims      []modelClaim
	own         [2][2]map[int]int
	charged     [2][2][]time.Duration
	redirects   float64
	minted      [2]time.Duration
	looked      []time.Duration
	began       []time.Duration
	passesAlone [2][]time.Duration
	turns       [2][2]repairTurns
	restLast    [2]bool
	published   [2]int
	now         time.Duration
	servedUntil time.Duration
	busyUntil   time.Duration
	asked       [statusQuery + 1]int
	news        []int32
	newsAfter   []int
	sends       []gitHubSend
	counts      recoveryCounts
	readAgain   []int32
	first       []firstAttempt
	listed      map[[3]int]map[int32]time.Duration
}

func newRecoveryRun(h *recoveryHistory, rule recoveryRule) *recoveryRun {
	n := len(h.objects)
	r := &recoveryRun{history: h, rule: rule, applied: make([]time.Duration, n), state: make([]objectState, n),
		goesAlone: make([]int32, n), named: make([]int32, n), lastAsked: make([]int32, n), minted: [2]time.Duration{-tokenLife, -tokenLife},
		looked: make([]time.Duration, h.repositories), first: h.firstAttempts(), listed: map[[3]int]map[int32]time.Duration{}}
	for i := range r.applied {
		r.applied[i], r.lastAsked[i] = never, -1
	}
	for i := range r.looked {
		r.looked[i] = -lookupLife
	}
	for account := range r.own {
		r.own[account] = [2]map[int]int{{}, {}}
	}
	return r
}

func runRule(h *recoveryHistory, rule recoveryRule) *recoveryRun {
	r := newRecoveryRun(h, rule)
	for i := 0; i < len(h.passes) && !r.done(); i++ {
		r.pass(i)
	}
	return r
}

func (r *recoveryRun) done() bool {
	if !r.rule.isMain {
		return len(r.news) == r.history.answered
	}
	for account := range r.history.accounts {
		if r.owes(account) {
			return false
		}
	}
	return true
}

func (r *recoveryRun) owes(account int) bool {
	for _, limit := range bothLimits {
		_, ok := r.oldest(account, limit, everyObject)
		if ok || r.cursors[account][limit][everyObject].next < len(r.history.inOrder[account][limit][everyObject]) {
			return true
		}
	}
	return false
}

type modelPass struct {
	index       int
	at, until   time.Duration
	passesBegun int
	total       int
	sent        [2]int
	drawn       [2][2]int
	last        [2][2]time.Duration
	ready       [2]time.Duration
	held        [2][2]heldCount
	stale       [2]bool
	stopped     [2][2]bool
}

func (r *recoveryRun) pass(index int) {
	defer func() { r.newsAfter = append(r.newsAfter, len(r.news)) }()
	leased := r.history.passes[index]
	r.now = leased.at
	if leased.at < r.busyUntil || leased.at < r.servedUntil {
		r.counts.leaseTaken++
		return
	}
	r.giveBack(leased.at)
	r.published = [2]int{}
	p := &modelPass{index: index, at: leased.at, until: leased.at + reconcileInterval}
	if leased.cut != 0 {
		p.until = min(p.until, leased.cut)
	}
	r.began = passesWithin(r.began, leased.at)
	p.passesBegun = len(r.began)
	if !r.rule.isMain && p.passesBegun >= CIRepairPassesPerHour && !r.done() {
		r.counts.pastTheCap++
	}
	for account := range r.history.accounts {
		r.count(p, account)
	}
	ended, sent := leased.at, len(r.sends)
	if r.rule.isMain {
		ended = r.readAsMain(p)
	} else {
		for account := range r.history.accounts {
			ended = max(ended, r.scan(p, account))
		}
	}
	if len(r.sends) > sent {
		r.began = append(r.began, leased.at)
		r.counts.mostPasses = max(r.counts.mostPasses, len(r.began))
	}
	r.counts.longest = max(r.counts.longest, ended-leased.at)
	r.busyUntil = ended
	if leased.cut != 0 {
		r.busyUntil = leased.cut
		return
	}
	r.servedUntil = leased.periodEnds()
}

func passesWithin(began []time.Duration, at time.Duration) []time.Duration {
	return slices.DeleteFunc(began, func(b time.Duration) bool { return at-b >= CIRepairPassWindow })
}

func (r *recoveryRun) count(p *modelPass, account int) {
	p.ready[account] = p.at
	if r.rule.isMain {
		return
	}
	for try := 0; ; try++ {
		at := p.ready[account]
		fails := slices.IndexFunc(r.history.countFaults, func(f countFault) bool { return at >= f.from && at < f.to })
		knowsBoth := true
		for _, limit := range bothLimits {
			held := r.history.heldFrom(at, p.until, account, limit)
			if fails >= 0 && held.known {
				f := r.history.countFaults[fails]
				held = heldCount{ownAnswersName: true, named: []time.Duration{f.from - f.age}}
			}
			p.held[account][limit] = held
			_, counted := r.known(p, account, limit, at)
			knowsBoth = knowsBoth && counted
		}
		if fails < 0 || knowsBoth || try == countRetries {
			return
		}
		p.ready[account] += countRetryEvery
	}
}

type objectGroup int

const (
	everyObject objectGroup = iota
	ofOpenHeads
)

var bothLimits = []limitKind{restReads, statusReads}

func (r *recoveryRun) oldest(account int, limit limitKind, group objectGroup) (object int32, ok bool) {
	c, order := &r.cursors[account][limit][group], r.history.inOrder[account][limit][group]
	for len(c.again) != 0 && r.state[c.again[0]] != owedNow {
		c.again = c.again[1:]
	}
	for c.next < len(order) && r.state[order[c.next]] != owedNow {
		c.next++
	}
	none := c.next == len(order) || !r.history.lostBy(order[c.next], r.now)
	switch {
	case len(c.again) == 0 && none:
		return 0, false
	case len(c.again) == 0:
		return order[c.next], true
	case none || r.history.turnIn(group)(c.again[0], order[c.next]) < 0:
		return c.again[0], true
	}
	return order[c.next], true
}

func (r *recoveryRun) oweAgain(objects ...int32) {
	for _, object := range objects {
		r.state[object] = owedNow
		o := &r.history.objects[object]
		groups := []objectGroup{everyObject, ofOpenHeads}
		if !r.history.heads[o.head].open {
			groups = groups[:1]
		}
		for _, group := range groups {
			c := &r.cursors[o.account][o.kind.limit()][group]
			at, _ := slices.BinarySearchFunc(c.again, object, r.history.turnIn(group))
			c.again = slices.Insert(slices.Clone(c.again), at, object)
		}
	}
}

func (r *recoveryRun) giveBack(at time.Duration) {
	r.claims = slices.DeleteFunc(r.claims, func(c modelClaim) bool {
		if c.until > at {
			return false
		}
		r.oweAgain(c.object)
		return true
	})
}

func (r *recoveryRun) hold(object int32, from time.Duration) {
	r.state[object] = claimed
	if !r.rule.isMain {
		r.claims = append(r.claims, modelClaim{object: object, until: from + CIRepairClaimLease})
	}
}

func (r *recoveryRun) moment(p *modelPass, account int, limit limitKind, at time.Duration) ruleMoment {
	use := &r.history.use[account][limit]
	window := use.window(at)
	used, counted := r.known(p, account, limit, at)
	if !r.rule.isMain {
		used += use.limit * (CIRepairUsedCeiling - r.rule.stopsAt) / 100
	}
	if r.history.leaves > 0 {
		used = max(used, usedCeiling(use.limit)-max(r.history.leaves-p.drawn[account][limit], 0))
	}
	return ruleMoment{
		repairMoment: repairMoment{
			window:  githubrate.Window{Limit: use.limit, Used: used, Reset: modelStart.Add(use.reset(window))},
			counted: counted, sent: p.sent[account], passesBegun: p.passesBegun,
		},
		total: p.total,
	}
}

func (r *recoveryRun) charge(p *modelPass, account int, limit limitKind, at time.Duration) {
	p.drawn[account][limit]++
	use, places := &r.history.use[account][limit], 1
	window := use.window(at)
	if !r.rule.isMain {
		r.judge(p, account, limit, at)
	}
	r.own[account][limit][window]++
	r.charged[account][limit] = append(r.charged[account][limit], at)
	if r.redirects += redirectsPerRequest; r.redirects >= 1 {
		r.redirects--
		r.own[account][limit][window]++
		r.charged[account][limit] = append(r.charged[account][limit], at)
		places++
	}
	p.sent[account] += places
	p.total += places
	p.last[account][limit] = at
}

func (f gitHubFault) covers(account int, limit limitKind) bool {
	return (f.account == anyAccount || f.account == account) && (f.limit == anyLimit || f.limit == limit)
}

func (h *recoveryHistory) faultAt(at time.Duration, account int, limit limitKind, several bool) (gitHubFault, bool) {
	for _, f := range h.faults {
		if at >= f.from && at < f.to && f.covers(account, limit) && (several || !f.onlySeveral) {
			return f, true
		}
	}
	return gitHubFault{}, false
}

func (r *recoveryRun) send(p *modelPass, account int, request repairRequest, leading int32, objects []int32, at time.Duration) (ended time.Duration, fault gitHubFault, failed, cut bool) {
	limit := restReads
	if leading >= 0 {
		limit = r.history.objects[leading].kind.limit()
	}
	if leading == credential {
		p.sent[account]++
		p.total++
		p.last[account][limit] = at
	} else {
		r.charge(p, account, limit, at)
	}
	r.asked[request]++
	takes := r.history.takes(request, r.asked[request])
	fault, failed = r.history.faultAt(at, account, limit, len(objects) > 1)
	if failed {
		takes = fault.takes
	}
	ended = at + takes
	if ended > p.until {
		ended, cut = p.until, true
		r.counts.cut++
	}
	for _, object := range objects {
		if r.lastAsked[object] >= 0 {
			r.readAgain = append(r.readAgain, object)
		}
		r.lastAsked[object] = int32(len(r.sends))
	}
	r.sends = append(r.sends, gitHubSend{object: leading, pass: int32(p.index), objects: int32(len(objects)), account: uint8(account), limit: limit,
		request: request, at: at, answered: ended, applied: !failed && !cut})
	return ended, fault, failed, cut
}

func (r *recoveryRun) readOne(p *modelPass, object int32, at time.Duration) (ended time.Duration) {
	o := &r.history.objects[object]
	ended, _, failed, cut := r.send(p, int(o.account), readAloneAs(o.kind), object, []int32{object}, at)
	if failed || cut || at < r.history.refused[object] || o.failsQuery {
		if !cut {
			r.counts.failed++
		}
		r.sends[len(r.sends)-1].applied = false
		r.hold(object, at)
		return ended
	}
	r.apply(object, ended)
	return ended
}

func readAloneAs(kind objectKind) repairRequest {
	if kind == commitStatus {
		return statusQuery
	}
	return readAlone
}

func (r *recoveryRun) apply(object int32, at time.Duration) {
	r.applied[object], r.state[object] = at, answered
	o := &r.history.objects[object]
	r.published[o.account] += messageBytes[o.kind]
	r.counts.mostPublished = max(r.counts.mostPublished, r.published[o.account])
	r.news = append(r.news, object)
}

func (r *recoveryRun) credentials(p *modelPass, account int, repository int32, at time.Duration) (ended time.Duration, asked, refused bool) {
	mints, looks := at-r.minted[account] >= tokenLife, at-r.looked[repository] >= lookupLife
	switch {
	case (mints || looks) && r.rule.placesLeft(p, account) <= 0:
		return at, false, true
	case mints:
		r.minted[account] = at
	case looks:
		r.looked[repository] = at
	default:
		return at, false, false
	}
	ended, _, _, _ = r.send(p, account, readAlone, credential, nil, at)
	return ended, true, false
}

func (r *recoveryRun) readAsMain(p *modelPass) (ended time.Duration) {
	at := p.at
	for at < p.until {
		object := int32(math.MaxInt32)
		for account := range r.history.accounts {
			for _, limit := range bothLimits {
				if p.stopped[account][limit] {
					continue
				}
				if oldest, ok := r.oldest(account, limit, everyObject); ok {
					object = min(object, oldest)
				}
			}
		}
		if object == math.MaxInt32 {
			return at
		}
		o := &r.history.objects[object]
		account, limit := int(o.account), o.kind.limit()
		if r.rule.room(r.moment(p, account, limit, at)) <= 0 {
			p.stopped[account][limit] = true
			continue
		}
		if ended, asked, refused := r.credentials(p, account, r.history.heads[o.head].repository, at); asked || refused {
			at, p.stopped[account][limit] = ended, refused
			continue
		}
		at = r.readOne(p, object, at)
	}
	return at
}

func (r *recoveryRun) paced(p *modelPass, account int, limit limitKind, at time.Duration) time.Duration {
	if p.sent[account] < r.rule.readers {
		return at
	}
	return max(at, p.last[account][limit]+CIRepairReadPace)
}
