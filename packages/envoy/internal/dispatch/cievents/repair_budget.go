package cievents

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/metrics"
)

const owedReportTimeout = 30 * time.Second

func usedCeiling(limit int) int {
	return limit/100*CIRepairUsedCeiling + limit%100*CIRepairUsedCeiling/100
}

func repairCeiling(w githubrate.Window) int {
	return usedCeiling(w.Limit)
}

type repairMoment struct {
	window      githubrate.Window
	counted     bool
	outstanding int64
	sent        int
	passesBegun int
}

func repairRoom(m repairMoment) int {
	if !m.counted {
		return 0
	}
	under := int64(repairCeiling(m.window)-m.window.Used) - m.outstanding
	return int(max(min(under, int64(passRoom(m.sent, m.passesBegun))), 0))
}

type needMoment struct {
	sent, passesBegun int
	needs, queries    int
	question          bool
	questions         int
	graphQL, lostOwed bool
	published, most   int
}

func needRoom(m needMoment) int {
	if !mayPublishMore(m.published, cmp.Or(m.most, CIRepairNeedAnswerBytesPerPass)) {
		return 0
	}
	room := passRoom(m.sent, m.passesBegun)
	if m.lostOwed {
		room = min(room, NeedReadsPerPass-m.needs)
	}
	if m.graphQL {
		room = min(room, NeedGraphQLReadsPerPass-m.queries)
	}
	if m.question {
		room = min(room, QuestionsPerPass-m.questions)
	}
	return max(room, 0)
}

const (
	objectsPerPage          = 100
	suitesPerPage           = 30
	jobsPerPage             = 30
	statusesPerQuery        = 20
	statusQueriesPerPass    = 13
	passesWithStatusesAlone = 4
)

type repairRequest int

const (
	readAlone repairRequest = iota
	listRuns
	listSuites
	listChecks
	listJobs
)

type owedBeside struct {
	runs, suites, checks, jobs    int
	startedAgain, attemptUnproved bool
}

func requestFor(kind string, beside owedBeside) repairRequest {
	request, owed := readAlone, 0
	switch {
	case kind == contracts.GithubWorkflowRun && !beside.startedAgain:
		request, owed = listRuns, beside.runs
	case kind == contracts.GithubCheckSuite:
		request, owed = listSuites, beside.suites
	case kind == contracts.GithubWorkflowJob && beside.attemptUnproved:
		request, owed = listJobs, beside.jobs
	case kind == contracts.GithubCheckRun, kind == contracts.GithubWorkflowJob:
		request, owed = listChecks, beside.checks
	}
	if owed < 2 {
		return readAlone
	}
	return request
}

func (r repairRequest) onPage() int {
	switch r {
	case listSuites:
		return suitesPerPage
	case listJobs:
		return jobsPerPage
	default:
		return objectsPerPage
	}
}

func (r repairRequest) pageThatShows(before int) int {
	return before/r.onPage() + 1
}

const (
	needTurnsOfTen = 4
	lostTurnsOfTen = 10 - needTurnsOfTen
	openTurnsOfSix = 4
)

type repairTurn int

const (
	forOpenHead repairTurn = iota
	forOldest
	forNeed
)

type turnOffer struct {
	openHead, oldest, need bool
}

type repairTurns struct {
	lost, openHeads int
}

type turnStep struct {
	lost, openHeads             int
	lostUnused, openHeadsUnused bool
}

func (t repairTurns) choose(has turnOffer, openOfSix int) (turn repairTurn, step turnStep, ok bool) {
	needsTurn, oldestTurn, lost := t.lost > 0, t.openHeads > 0, has.openHead || has.oldest
	switch {
	case !lost && !has.need:
		return 0, turnStep{}, false
	case has.need && (needsTurn || !lost):
		return forNeed, turnStep{lost: -lostTurnsOfTen, lostUnused: !needsTurn}, true
	case has.oldest && (oldestTurn || !has.openHead):
		return forOldest, turnStep{lost: needTurnsOfTen, lostUnused: needsTurn, openHeads: -openOfSix, openHeadsUnused: !oldestTurn}, true
	}
	return forOpenHead, turnStep{lost: needTurnsOfTen, lostUnused: needsTurn, openHeads: lostTurnsOfTen - openOfSix, openHeadsUnused: oldestTurn}, true
}

func (t repairTurns) after(step turnStep) repairTurns {
	t.lost, t.openHeads = t.lost+step.lost, t.openHeads+step.openHeads
	if step.lostUnused {
		t.lost = 0
	}
	if step.openHeadsUnused {
		t.openHeads = 0
	}
	return t
}

func restGoesNext(restSends, graphQLSends, restWentLast bool) bool {
	return restSends && !(graphQLSends && restWentLast)
}

type repairLimit int

const (
	onREST repairLimit = iota
	onGraphQL
)

func (l repairLimit) resource() string {
	if l == onGraphQL {
		return githubrate.GraphQL
	}
	return githubrate.Core
}

func (l repairLimit) alone() gitHubLimits {
	return gitHubLimits{rest: l != onREST, graphQL: l != onGraphQL}
}

type limitTurns struct {
	on           [2]repairTurns
	restWentLast bool
}

type readMoment struct {
	turns         limitTurns
	takes         [3][2]int
	question      int
	questionFirst bool
	room          [2]int
	needs         needMoment
	openOfSix     int
}

func fitsIn(requests, room int) bool {
	return requests > 0 && requests <= room
}

func (m readMoment) lostOwed() bool {
	for limit, room := range m.room {
		if fitsIn(m.takes[forOpenHead][limit], room) || fitsIn(m.takes[forOldest][limit], room) {
			return true
		}
	}
	return false
}

func (m readMoment) needRoom(limit repairLimit, question bool) int {
	needs := m.needs
	needs.graphQL, needs.question, needs.lostOwed = limit == onGraphQL, question, m.lostOwed()
	return min(m.room[limit], needRoom(needs))
}

func (m readMoment) needsThatFit() (fit [2]bool, question bool) {
	for limit, requests := range m.takes[forNeed] {
		fit[limit] = fitsIn(requests, m.needRoom(repairLimit(limit), false))
	}
	if !fit[onGraphQL] || m.questionFirst {
		question = fitsIn(m.question, m.needRoom(onGraphQL, true))
		fit[onGraphQL] = fit[onGraphQL] || question
	}
	return fit, question
}

type chosenRead struct {
	turn     repairTurn
	limit    repairLimit
	question bool
	step     turnStep
}

func nextRead(m readMoment) (read chosenRead, ok bool) {
	var offers [2]turnOffer
	needs, question := m.needsThatFit()
	for limit, room := range m.room {
		offers[limit] = turnOffer{openHead: fitsIn(m.takes[forOpenHead][limit], room), oldest: fitsIn(m.takes[forOldest][limit], room),
			need: needs[limit]}
	}
	read.limit = onGraphQL
	if restGoesNext(offers[onREST] != turnOffer{}, offers[onGraphQL] != turnOffer{}, m.turns.restWentLast) {
		read.limit = onREST
	}
	read.turn, read.step, ok = m.turns.on[read.limit].choose(offers[read.limit], m.openOfSix)
	read.question = question && read.turn == forNeed && read.limit == onGraphQL
	return read, ok
}

func (t *limitTurns) went(read chosenRead) {
	t.on[read.limit] = t.on[read.limit].after(read.step)
	t.restWentLast = read.limit == onREST
}

func mayPublishMore(published, most int) bool {
	return published < most
}

func mayAskTogether(queries int, oneFailedWhole bool) bool {
	return !oneFailedWhole && queries < statusQueriesPerPass
}

func mayAskAlone(passesAlone int) bool {
	return passesAlone < passesWithStatusesAlone
}

type gitHubLimits struct {
	rest, graphQL bool
}

func limitOf(kind string) string {
	if kind == contracts.GithubStatusKind || kind == commitSuites {
		return githubrate.GraphQL
	}
	return githubrate.Core
}

type installationLimit struct {
	installation int64
	resource     string
}

type staleHolds struct {
	mu   sync.Mutex
	runs map[installationLimit]staleRun
}

type staleRun struct {
	passes int
	last   *repairPass
}

func (h *staleHolds) held(limit installationLimit, p *repairPass) (passes int, first bool) {
	if h == nil {
		return 0, true
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.runs == nil {
		h.runs = map[installationLimit]staleRun{}
	}
	run := h.runs[limit]
	if first = p == nil || run.last != p; first {
		run.passes++
		run.last = p
	}
	h.runs[limit] = run
	return run.passes, first
}

func (h *staleHolds) admitted(limit installationLimit) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.runs, limit)
}

type installationReads struct {
	uninstalled   []string
	account       string
	installation  int64
	window        githubrate.Window
	allowance     int
	seen          map[lanerepair.Object]bool
	busy          map[lanerepair.Object]bool
	alone         map[lanerepair.Object]bool
	runs          knownRuns
	repos         map[string]repoState
	counted       map[string]bool
	ctx           context.Context
	deadline      time.Time
	pace          time.Duration
	turnTaken     func()
	admit         func(id int64, resource string, ceiling func(githubrate.Window) int, freshFor time.Duration, probed bool) (*githubrate.Ticket, githubrate.AdmitResult)
	own           passPlaces
	unnamed       passPlaces
	drawn         [2]int
	needs         bool
	question      bool
	lostOwed      bool
	counts        *passCounts
	last          time.Time
	coverageAsked bool
	listsFailed   bool
	readQuota     func(id int64) (quotaReading, error)
	streamRoom    func(ctx context.Context) error
	holds         *staleHolds
	pass          *repairPass
	log           *slog.Logger
	sent          atomic.Int64
	pastDeadline  bool
	stopped       atomic.Bool
	needsStopped  atomic.Bool
	lostStopped   atomic.Bool
	restFull      atomic.Bool
	graphQLFull   atomic.Bool
	mostLostBytes int
	mostNeedBytes int
}

func (r *installationReads) mayReadLost() bool {
	return !r.lostStopped.Load() && (r.counts == nil || mayPublishMore(int(r.counts.lostBytes.Load()), r.mostLostBytes))
}

func (r *installationReads) halted() bool {
	return r.stopped.Load() || r.pastDeadline || r.full() == gitHubLimits{rest: true, graphQL: true}
}

func (r *installationReads) kindStopped() *atomic.Bool {
	if r.needs {
		return &r.needsStopped
	}
	return &r.lostStopped
}

func (r *installationReads) full() gitHubLimits {
	return gitHubLimits{rest: r.restFull.Load(), graphQL: r.graphQLFull.Load()}
}

func (r *installationReads) fullFlag(resource string) *atomic.Bool {
	if resource == githubrate.GraphQL {
		return &r.graphQLFull
	}
	return &r.restFull
}

func (r *installationReads) unread(receipts string) string {
	if r.needs {
		return "dispatch ci repair: a repository's owed objects remain unread"
	}
	return receipts
}

func (r *installationReads) left() int {
	left, _ := githubreads.Remaining(r.ctx)
	return left
}

func (r *installationReads) ready(o lanerepair.Object) bool {
	return r.repos[o.Repo] == repoReadable && r.counted[limitOf(o.Kind)]
}

func (r *installationReads) unreadable() []string {
	repos := []string{}
	for repo, state := range r.repos {
		if state == repoUnreadable {
			repos = append(repos, repo)
		}
	}
	return repos
}

func (r *installationReads) drawnOn(limit repairLimit) int {
	r.pass.mu.Lock()
	defer r.pass.mu.Unlock()
	return r.drawn[limit]
}

func (r *installationReads) taken() needMoment {
	r.pass.mu.Lock()
	defer r.pass.mu.Unlock()
	places := r.placesTaken()
	taken := needMoment{sent: places.requests, needs: places.needs, queries: places.queries, questions: places.questions}
	if r.counts != nil {
		taken.published, taken.most = int(r.counts.needBytes.Load()), r.mostNeedBytes
	}
	return taken
}

func (r *installationReads) roomOn(limit repairLimit) int {
	resource, sent := limit.resource(), r.taken().sent
	if r.fullFlag(resource).Load() {
		return 0
	}
	room := min(r.left(), passRoom(sent, 0))
	if room == 0 || !r.counted[resource] {
		return room
	}
	count, known := r.knownCount(installationLimit{r.installation, resource})
	if !known {
		return 0
	}
	under := repairRoom(repairMoment{window: count.Window, counted: true, outstanding: count.Charges, sent: sent})
	if under == 0 {
		r.fullFlag(resource).Store(true)
	}
	return min(room, under)
}

var (
	errPastDeadline        = errors.New("the pass's deadline comes before this request's turn")
	errAtCeiling           = errors.New("the installation's GitHub window is at the ceiling the repair stops at")
	errPassSpent           = errors.New("the installation's requests of this pass are spent")
	errInstallationStopped = errors.New("the installation's reads stopped for this pass")
	errNoWindow            = errors.New("the pass knows no GitHub window of the installation's counter, so it sends no read under a count it cannot see")
	errTurnTaken           = errors.New("another owner name of the installation took the turn")
	errStaleCount          = errors.New("the installation's highest count is too old, so the pass sends no read under a count it cannot see")
)

func stopsItsLimit(err error) bool {
	return errors.Is(err, errAtCeiling) || errors.Is(err, errNoWindow) || errors.Is(err, errStaleCount)
}

func (r *installationReads) heldStale(limit installationLimit, res githubrate.AdmitResult, now time.Time, failed error) error {
	r.fullFlag(limit.resource).Store(true)
	unknown := errStaleCount
	if res.Named.IsZero() {
		unknown = errNoWindow
	}
	if failed != nil {
		unknown = fmt.Errorf("%w: %w", unknown, failed)
	}
	passes, first := r.holds.held(limit, r.pass)
	if r.log == nil || !first {
		return unknown
	}
	attrs := []any{"account", r.account, "installation", limit.installation, "resource", limit.resource,
		"passes_held", passes}
	if !res.Named.IsZero() {
		attrs = append(attrs, "stale_reset", res.Window.Reset.UTC().Format(time.RFC3339), "stale_used", res.Window.Used,
			"stale_age", now.Sub(res.Named).Round(time.Second).String())
	}
	if failed != nil {
		attrs = append(attrs, "probe_error", failed.Error())
	}
	r.log.Warn("dispatch ci repair: no recent answer of GitHub names the highest count of this limit; the reads that draw on it wait for the next pass",
		attrs...)
	return unknown
}

func (r *installationReads) permit(ctx context.Context, attempt githubapp.RequestAttempt, held func() error) (func(bool), *githubrate.Ticket, error) {
	guarded, limit := r.guards(attempt), installationLimit{attempt.Installation, attempt.Resource}
	freshFor, probed := CIRepairQuotaAskAfter, false
	var failed error
	for {
		if err := r.awaitTurn(ctx, held, guarded, limit.resource); err != nil {
			return nil, nil, err
		}
		now := time.Now()
		ticket, res, err := r.takePlace(now, limit, guarded, freshFor, probed)
		switch {
		case errors.Is(err, errTurnTaken):
			continue
		case err != nil:
			return nil, nil, err
		case !guarded:
			return func(bool) {}, nil, nil
		}
		switch {
		case res.Verdict == githubrate.Admitted:
			r.holds.admitted(limit)
			return ticket.End, ticket, nil
		case res.Verdict == githubrate.AtCeiling:
			r.fullFlag(limit.resource).Store(true)
			return nil, nil, atCeiling(limit.resource)
		case res.Verdict != githubrate.NeedProbe || probed:
			return nil, nil, r.heldStale(limit, res, now, failed)
		}
		if r.readQuota != nil {
			_, failed = r.readQuota(limit.installation)
		}
		if _, limited := githubapp.AsRateLimit(failed); limited {
			r.stopped.Store(true)
			return nil, nil, failed
		}
		freshFor, probed = CIRepairQuotaFresh, true
	}
}

func (r *installationReads) permitToken(ctx context.Context, attempt githubapp.RequestAttempt, held func() error) (func(bool), *githubrate.Ticket, error) {
	if attempt.Installation != 0 {
		return func(bool) {}, nil, held()
	}
	return r.permit(ctx, attempt, held)
}

func (r *installationReads) awaitTurn(ctx context.Context, held func() error, guarded bool, resource string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.stopped.Load() {
		return errInstallationStopped
	}
	if guarded && r.fullFlag(resource).Load() {
		return atCeiling(resource)
	}
	if !time.Now().Before(r.deadline) {
		return errPastDeadline
	}
	r.pass.mu.Lock()
	turn := r.nextTurn()
	r.pass.mu.Unlock()
	if !turn.IsZero() {
		if !turn.Before(r.deadline) {
			return errPastDeadline
		}
		if wait := time.Until(turn); wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			}
		}
		if r.turnTaken != nil {
			r.turnTaken()
		}
	}
	if err := held(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.streamRoom != nil {
		if err := r.streamRoom(ctx); err != nil {
			return err
		}
	}
	if !time.Now().Before(r.deadline) {
		return errPastDeadline
	}
	if r.stopped.Load() {
		return errInstallationStopped
	}
	return nil
}

func (r *installationReads) takePlace(now time.Time, limit installationLimit, guarded bool, freshFor time.Duration, probed bool) (ticket *githubrate.Ticket, res githubrate.AdmitResult, err error) {
	r.pass.mu.Lock()
	defer r.pass.mu.Unlock()
	if now.Before(r.nextTurn()) {
		return nil, res, errTurnTaken
	}
	before := r.placesTaken()
	moment := repairMoment{counted: true, sent: before.requests, passesBegun: r.pass.begunBefore()}
	if passRoom(moment.sent, moment.passesBegun) == 0 {
		r.stopped.Store(true)
		return nil, res, errPassSpent
	}
	place := passPlaces{requests: 1}
	if r.needs {
		need := needMoment{sent: moment.sent, passesBegun: moment.passesBegun, needs: before.needs, queries: before.queries,
			question: r.question && limit.resource == githubrate.GraphQL, questions: before.questions, lostOwed: r.lostOwed,
			graphQL: limit.resource == githubrate.GraphQL}
		if needRoom(need) == 0 {
			return nil, res, errPassSpent
		}
		place.needs = 1
		if need.graphQL {
			place.queries = 1
		}
		if need.question {
			place.questions = 1
		}
	}
	if guarded {
		ticket, res = r.admit(limit.installation, limit.resource, func(w githubrate.Window) int {
			moment.window = w
			if repairRoom(moment) == 0 {
				return 0
			}
			return repairCeiling(w)
		}, freshFor, probed)
		if res.Verdict != githubrate.Admitted {
			return nil, res, nil
		}
		on := onREST
		if limit.resource == githubrate.GraphQL {
			on = onGraphQL
		}
		r.drawn[on]++
	}
	r.own = r.own.plus(place)
	if r.counts != nil {
		r.counts.places, r.counts.last = r.counts.places.plus(place), now
	} else {
		r.unnamed, r.pass.unnamed, r.last = r.unnamed.plus(place), r.pass.unnamed.plus(place), now
	}
	return ticket, res, nil
}

func (r *installationReads) nextTurn() time.Time {
	last := r.last
	if r.counts != nil {
		last = r.counts.last
	}
	if last.IsZero() {
		return last
	}
	return last.Add(r.pace)
}

func (r *installationReads) placesTaken() passPlaces {
	var named passPlaces
	if r.counts != nil {
		named = r.counts.places
	} else {
		for _, counts := range r.pass.counts {
			named = named.most(counts.places)
		}
	}
	return named.plus(r.pass.unnamed).most(r.own)
}

func (r *installationReads) giveBack(before passPlaces, ofNoInstallation bool) {
	r.pass.mu.Lock()
	defer r.pass.mu.Unlock()
	back := r.own.less(before)
	back.requests = 0
	r.own = r.own.less(back)
	if r.counts != nil {
		r.counts.places = r.counts.places.less(back)
		return
	}
	if ofNoInstallation {
		back.requests = r.own.requests - before.requests
	}
	r.unnamed, r.pass.unnamed = r.unnamed.less(back), r.pass.unnamed.less(back)
}

func (r *installationReads) keepToItself(before passPlaces) {
	r.pass.mu.Lock()
	defer r.pass.mu.Unlock()
	if r.counts == nil {
		taken := r.own.less(before)
		r.unnamed, r.pass.unnamed = r.unnamed.less(taken), r.pass.unnamed.less(taken)
	}
}

func (r *installationReads) guards(attempt githubapp.RequestAttempt) bool {
	return attempt.Installation != 0 && r.admit != nil &&
		(attempt.Resource == githubrate.Core || attempt.Resource == githubrate.GraphQL)
}

func atCeiling(resource string) error {
	return fmt.Errorf("%s: %w", resource, errAtCeiling)
}

func (r *installationReads) countNamedWithin(limit installationLimit, age time.Duration) (githubrate.AdmitResult, bool) {
	_, res := r.admit(limit.installation, limit.resource, func(githubrate.Window) int { return 0 }, age, true)
	return res, res.Verdict == githubrate.AtCeiling
}

func (r *installationReads) knownCount(limit installationLimit) (count githubrate.AdmitResult, known bool) {
	var failed error
	if _, fresh := r.countNamedWithin(limit, CIRepairQuotaAskAfter); !fresh {
		_, failed = r.readQuota(limit.installation)
	}
	if _, limited := githubapp.AsRateLimit(failed); limited {
		r.stopped.Store(true)
		return count, false
	}
	count, known = r.countNamedWithin(limit, CIRepairQuotaFresh)
	if !known {
		_ = r.heldStale(limit, count, time.Now(), failed)
	}
	return count, known
}

func (r *installationReads) countsKnown(id int64) bool {
	for _, resource := range []string{githubrate.Core, githubrate.GraphQL} {
		if _, known := r.countNamedWithin(installationLimit{id, resource}, CIRepairQuotaFresh); !known && !r.fullFlag(resource).Load() {
			return false
		}
	}
	return true
}

type quotaReading struct {
	core, graphql githubrate.Bucket
}

type repoState int

const (
	repoReadable repoState = iota + 1
	repoUnreadable
	repoLimitFull
)

type repairPass struct {
	start    time.Time
	interval time.Duration
	reads    map[string]*installationReads
	quotaMu  sync.Mutex
	quotas   map[int64]*passQuota
	mu       sync.Mutex
	unnamed  passPlaces
	counts   map[int64]*passCounts
	turns    map[int64]*installationTurns
	due      []owed
	silent   *silentWork

	lostStop, needsStop, outboxStop streamStop

	beginOnce   sync.Once
	passesBegun int
	sends       bool
	recordedAt  time.Time
}

type passQuota struct {
	once    sync.Once
	reading quotaReading
	err     error
}

func newRepairPass(start time.Time, interval time.Duration) *repairPass {
	return &repairPass{start: start, interval: interval, reads: map[string]*installationReads{}, quotas: map[int64]*passQuota{},
		counts: map[int64]*passCounts{}, turns: map[int64]*installationTurns{}, silent: &silentWork{},
		lostStop:  streamStop{reads: "lost", percent: CIRepairStreamCeiling},
		needsStop: streamStop{reads: "owed", percent: CIRepairNeedsStreamCeiling}, outboxStop: streamStop{reads: "lost_stored"}}
}

func (p *repairPass) quota(id int64, read func() (quotaReading, error)) (quotaReading, error) {
	p.quotaMu.Lock()
	if p.quotas == nil {
		p.quotas = map[int64]*passQuota{}
	}
	q := p.quotas[id]
	if q == nil {
		q = &passQuota{}
		p.quotas[id] = q
	}
	p.quotaMu.Unlock()
	q.once.Do(func() { q.reading, q.err = read() })
	return q.reading, q.err
}

func (s *RepairStep) readPace() time.Duration {
	if s.ReadPace > 0 {
		return s.ReadPace
	}
	return CIRepairReadPace
}

func (s *RepairStep) readCount(ctx context.Context, id int64) (quotaReading, error) {
	core, graphql, err := s.Publisher.GitHub.ReadRateLimit(githubrate.WithCaller(ctx, RepairCaller), id)
	return quotaReading{core: core, graphql: graphql}, err
}

func (s *RepairStep) readCountInTime(ctx context.Context, r *installationReads, id int64) (quotaReading, error) {
	pace := cmp.Or(s.CountRetryPace, CIRepairCountRetryPace)
	until := time.Now().Add(cmp.Or(s.CountRetryFor, CIRepairCountRetryFor))
	for {
		again := time.Now().Add(pace)
		reading, err := s.readCount(ctx, id)
		if err == nil || endsThePass(err) || !again.Before(until) || r.countsKnown(id) {
			return reading, err
		}
		timer := time.NewTimer(time.Until(again))
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return reading, err
		}
	}
}

func (s *RepairStep) installationOf(ctx context.Context, p *repairPass, account string) *installationReads {
	if r, ok := p.reads[account]; ok {
		return r
	}
	r := s.readsOf(ctx, p, account)
	p.reads[account] = r
	return r
}

func (s *RepairStep) readsPerPass() int {
	if s.ReadsPerPass > 0 {
		return s.ReadsPerPass
	}
	return CIRepairReadsPerPass
}

func (s *RepairStep) readsOf(ctx context.Context, p *repairPass, account string) *installationReads {
	r := &installationReads{account: account, allowance: s.readsPerPass(), deadline: p.start.Add(p.interval),
		pace: s.readPace(), turnTaken: s.turnTaken, seen: map[lanerepair.Object]bool{}, repos: map[string]repoState{},
		busy: map[lanerepair.Object]bool{}, alone: s.goAloneNow(), runs: s.knownRuns(ctx),
		counted: map[string]bool{}, admit: s.Publisher.GitHub.RateAdmit, holds: &s.staleHolds, pass: p, log: s.log(),
		mostLostBytes: cmp.Or(s.answerBytes, CIRepairAnswerBytesPerPass), mostNeedBytes: s.needAnswerBytes}
	r.streamRoom = func(ctx context.Context) error {
		if r.needs {
			return s.streamRoom(ctx, &p.needsStop)
		}
		return s.streamRoom(ctx, &p.lostStop)
	}
	r.readQuota = func(id int64) (quotaReading, error) {
		return p.quota(id, func() (quotaReading, error) {
			return s.readCountInTime(githubapp.WithRESTRequestPermit(ctx, r.permitToken), r, id)
		})
	}
	r.ctx = githubapp.WithRESTRequestPermit(githubreads.WithBudget(githubrate.WithCaller(ctx, RepairCaller), r.allowance), r.permit)
	r.ctx = notingRuns(r.ctx, r.runs)
	return r
}

func (s *RepairStep) settle(p *repairPass, r *installationReads, id int64) {
	r.installation = id
	r.window, _, _ = s.Publisher.GitHub.RateRepairCount(id, githubrate.Core)
	p.mu.Lock()
	defer p.mu.Unlock()
	r.counts = p.countsOf(id)
	r.counts.places = r.counts.places.plus(r.unnamed)
	p.unnamed, r.unnamed = p.unnamed.less(r.unnamed), passPlaces{}
	if r.last.After(r.counts.last) {
		r.counts.last = r.last
	}
}

func (s *RepairStep) limitFull(r *installationReads, id int64, resource string) bool {
	full := r.fullFlag(resource)
	if window, charges, ok := s.Publisher.GitHub.RateRepairCount(id, resource); ok &&
		repairRoom(repairMoment{window: window, counted: true, outstanding: charges}) == 0 {
		full.Store(true)
	}
	return full.Load()
}

func (r *installationReads) deferred(err error) bool {
	_, limited := githubapp.AsRateLimit(err)
	switch {
	case err == nil:
		return false
	case errors.Is(err, errPastDeadline):
		r.pastDeadline = true
	case limited:
		r.stopped.Store(true)
	case errors.Is(err, errStreamFull):
		r.kindStopped().Store(true)
	case errors.Is(err, errInstallationStopped), errors.Is(err, errPassSpent), stopsItsLimit(err),
		errors.Is(err, githubreads.ErrBudgetSpent), r.ctx.Err() != nil:
	default:
		return false
	}
	return true
}

func (s *RepairStep) readable(ctx context.Context, p *repairPass, r *installationReads, o lanerepair.Object) (state repoState, deferred bool) {
	repo, resource := o.Repo, limitOf(o.Kind)
	switch state := r.repos[repo]; {
	case state == repoUnreadable:
		return repoUnreadable, false
	case r.fullFlag(resource).Load():
		return repoLimitFull, false
	case state == repoReadable && r.counted[resource]:
		return repoReadable, false
	}
	id, state, deferred := s.installationNamed(p, r, repo)
	if deferred || state == repoUnreadable {
		return state, deferred
	}
	if s.limitFull(r, id, resource) {
		return repoLimitFull, false
	}
	if !s.beginPass(p, r) {
		return 0, true
	}
	owner, name, _ := strings.Cut(repo, "/")
	if _, err := s.Publisher.GitHub.RepositoryToken(r.ctx, owner, name); r.deferred(err) {
		return 0, true
	} else if err != nil {
		r.repos[repo] = repoUnreadable
		s.log().Warn(r.unread("dispatch ci loss recovery: receipt remains unread"), "account", r.account, "repo", repo, "error", err)
		return repoUnreadable, false
	}
	r.repos[repo] = repoReadable
	_, known := r.knownCount(installationLimit{id, resource})
	r.counted[resource] = true
	if r.stopped.Load() {
		return 0, true
	}
	if !known || s.limitFull(r, id, resource) {
		return repoLimitFull, false
	}
	return repoReadable, false
}

func (s *RepairStep) installationNamed(p *repairPass, r *installationReads, repo string) (id int64, state repoState, deferred bool) {
	owner, name, _ := strings.Cut(repo, "/")
	id, known := s.Publisher.GitHub.KnownRepositoryInstallation(owner, name)
	if !known {
		if !s.beginPass(p, r) {
			return 0, 0, true
		}
		before := r.own
		var err error
		id, err = s.Publisher.GitHub.RepositoryInstallation(r.ctx, owner, name)
		switch {
		case r.deferred(err):
			return 0, 0, true
		case errors.Is(err, githubapp.ErrNoInstallation), errors.Is(err, githubapp.ErrInstallationSuspended):
			r.repos[repo] = repoUnreadable
			r.uninstalled = append(r.uninstalled, repo)
			s.log().Warn(r.unread("dispatch ci loss recovery: receipts of a repository remain unread"), "account", r.account,
				"repo", repo, "error", err)
			if r.listsFailed {
				r.keepToItself(before)
			} else {
				r.giveBack(before, true)
			}
			if r.needs && !r.coverageAsked {
				r.coverageAsked = true
				before := r.own
				r.listsFailed = !s.leaveUncovered(p, r)
				r.giveBack(before, false)
			}
			return 0, repoUnreadable, false
		case err != nil:
			r.repos[repo] = repoUnreadable
			s.log().Warn(r.unread("dispatch ci loss recovery: receipt remains unread"), "account", r.account,
				"repo", repo, "error", err)
			return 0, repoUnreadable, false
		}
	}
	if r.installation != 0 && id != r.installation {
		r.kindStopped().Store(true)
		s.log().Warn("dispatch ci loss recovery: a repository names another installation than the pass's; the account waits for the next pass",
			"account", r.account, "repo", repo, "installation", id, "pass_installation", r.installation)
		return 0, 0, true
	}
	if r.installation == 0 {
		s.settle(p, r, id)
	}
	return id, 0, false
}

func (s *RepairStep) leaveUncovered(p *repairPass, r *installationReads) (listed bool) {
	uncovered, err := s.uncoveredRepositories(p, r)
	if err != nil {
		if !r.deferred(err) {
			s.log().Warn("dispatch ci repair: the App's repositories of an account were not listed; each of them that owes an object is asked for",
				"account", r.account, "error", err)
		}
		return false
	}
	for _, repo := range uncovered {
		r.repos[repo] = repoUnreadable
	}
	if len(uncovered) != 0 {
		s.log().Warn("dispatch ci repair: the App does not cover some repositories of an account; their owed objects remain unread",
			"account", r.account, "repos", strings.Join(uncovered, ","), "count", len(uncovered))
	}
	return true
}

const repositoriesNotCovered = `select repo from unnest($1::text[]) as missing(repo)
	where (coalesce(ci_evidence_repository_id(repo), (
		select repository_id from ci_commit_statuses s where lower(s.repo) = lower(missing.repo) and repository_id <> 0
		order by lower(s.repo), head_sha limit 1)) = any($2::bigint[])) is not true`

func (s *RepairStep) uncoveredRepositories(p *repairPass, r *installationReads) ([]string, error) {
	covered, err := s.coveredRepositories(p, r)
	if err != nil {
		return nil, err
	}
	names, ids := map[string]bool{}, make([]int64, len(covered))
	for i, repository := range covered {
		names[strings.ToLower(repository.FullName)], ids[i] = true, repository.ID
	}
	var missing []string
	for _, n := range p.due {
		repo := n.object.Repo
		owner, name, _ := strings.Cut(repo, "/")
		_, known := s.Publisher.GitHub.KnownRepositoryInstallation(owner, name)
		if strings.EqualFold(owner, r.account) && !known && r.repos[repo] == 0 && !names[strings.ToLower(repo)] && !slices.Contains(missing, repo) {
			missing = append(missing, repo)
		}
	}
	if len(missing) == 0 {
		return nil, nil
	}
	uncovered, err := collect(r.ctx, s.Pool, repositoriesNotCovered, func(repo *string) []any { return []any{repo} }, missing, ids)
	if err != nil {
		return nil, fmt.Errorf("read the stored ids of %d repositories: %w", len(missing), err)
	}
	return uncovered, nil
}

func (s *RepairStep) coveredRepositories(p *repairPass, r *installationReads) (covered []githubapp.InstallationRepository, err error) {
	installations, err := s.Publisher.GitHub.ListInstallations(r.ctx)
	if err != nil {
		return nil, err
	}
	for _, installation := range installations {
		if !installation.Live() || !strings.EqualFold(installation.AccountLogin, r.account) {
			continue
		}
		if r.installation == 0 {
			s.settle(p, r, installation.ID)
		}
		repositories, err := s.Publisher.GitHub.InstallationRepositories(r.ctx, installation.ID)
		if err != nil {
			return nil, err
		}
		covered = append(covered, repositories...)
	}
	return covered, nil
}

type readJob struct {
	debt  receiptDebt
	row   lossReceipt
	from  *lossWalk
	retry bool
	sent  bool
	err   error
}

func endsThePass(err error) bool {
	_, limited := githubapp.AsRateLimit(err)
	return limited || errors.Is(err, errPastDeadline) || errors.Is(err, errPassSpent) ||
		errors.Is(err, errInstallationStopped) || errors.Is(err, errStreamFull)
}

func (s *RepairStep) noteRead(ctx context.Context, sc *accountScan, j *readJob, sent bool, err error) {
	j.sent, j.err = sent, err
	over, full := endsThePass(err), stopsItsLimit(err)
	j.retry = over || full || errors.Is(err, githubreads.ErrBudgetSpent) || !sent && err != nil && ctx.Err() != nil
	if sent && err == nil && j.debt.object.Kind == contracts.GithubWorkflowRun {
		sc.reads.noteAttempt(j.debt.object.ID, j.debt.object.Attempt)
	}
	sc.ended(j)
	if over || ctx.Err() != nil {
		sc.reads.deferred(err)
		return
	}
	if err != nil && !full {
		o := j.debt.object
		s.log().Warn("dispatch ci loss recovery: receipt remains unread", "kind", o.Kind,
			"repo", o.Repo, "sha", o.HeadSHA, "object_id", o.ID,
			"attempt", o.Attempt, "context", o.Name, "error", err)
	}
}

type owedAccount struct {
	account      string
	installation int64
	objects      int
	drainSeconds int64
}

type owedReport struct {
	accounts []owedAccount
	until    time.Time
}

var unclaimedReceipt = `u.raw_seq > u.claimed_through and not u.recovery_checked
	and not exists (select 1 from ci_event_parked x where x.delivery = u.delivery_guid and x.kind = u.kind and x.reason in ('no_handler', 'lock_conflict'))
	and not exists (select 1 from ci_receipt_debts prior
		where prior.stream_epoch = u.stream_epoch and prior.raw_stream = u.raw_stream and prior.repo = u.repo and prior.kind = u.kind
			and (u.kind <> 'status' or prior.head_sha = u.head_sha) and prior.object_id = u.object_id
			and prior.context = u.context and prior.attempt = u.attempt and ` + claimCovers("prior", "u") + `
			and prior.claimed_through > 0 and prior.claimed_through >= u.raw_seq)`

var owedObjects = `select o.account, min(o.repo), count(*) from (
		select distinct split_part(u.repo, '/', 1) as account, u.repo, u.kind, u.object_id, u.context, u.attempt,
			case when u.kind = 'status' then u.head_sha else '' end as head
		from ci_loss_recovery l join ci_receipt_debts u
			on u.stream_epoch = l.stream_epoch and ` + inLossRange("u", "l") + `
		where l.phase in ('waiting', 'ready') and u.raw_stream = $1
			and ` + unclaimedReceipt + ` and ` + uncoveredReceipt + `
	) o group by o.account order by o.account`

func (s *RepairStep) reportOwed(stop context.Context, p *repairPass) {
	ctx, cancel := context.WithTimeout(stop, owedReportTimeout)
	defer cancel()
	type owedRow struct {
		account, repo string
		objects       int
	}
	rows, err := collect(ctx, s.Pool, owedObjects, func(r *owedRow) []any {
		return []any{&r.account, &r.repo, &r.objects}
	}, s.Publisher.CopyStream())
	if stop.Err() != nil {
		return
	}
	if err != nil {
		s.log().Error("dispatch ci loss recovery: count owed objects", "error", err)
		return
	}
	spacing := p.interval + time.Since(p.start)
	s.mu.Lock()
	if previous := s.lastPass; !previous.IsZero() && p.start.Sub(previous) <= 3*p.interval {
		spacing = max(spacing, p.start.Sub(previous))
	}
	s.lastPass = p.start
	s.mu.Unlock()
	report := owedReport{until: p.start.Add(2 * p.interval)}
	for _, row := range rows {
		r := s.installationOf(ctx, p, row.account)
		if r.installation == 0 {
			if owner, name, ok := strings.Cut(row.repo, "/"); ok {
				if id, known := s.Publisher.GitHub.KnownRepositoryInstallation(owner, name); known {
					s.settle(p, r, id)
				}
			}
		}
		allowance := r.allowance
		if r.window.Limit > 0 {
			allowance = min(allowance, repairRoom(repairMoment{window: r.window, counted: true}))
		}
		reads, wait := allowance, time.Duration(0)
		if reads <= 0 {
			reads = CIRepairReadsPerPass
			if r.window.Reset.After(p.start) {
				wait = r.window.Reset.Sub(p.start)
			}
		}
		passes := (row.objects + reads - 1) / reads
		drain := int64(math.Ceil((wait + time.Duration(passes)*spacing).Seconds()))
		report.accounts = append(report.accounts, owedAccount{account: row.account, installation: r.installation,
			objects: row.objects, drainSeconds: drain})
		s.log().Info("dispatch ci loss recovery: owed", "account", row.account, "installation", r.installation,
			"owed_objects", row.objects, "allowance", allowance, "read", r.sent.Load(),
			"pass_spacing_seconds", int64(math.Ceil(spacing.Seconds())), "drain_seconds_estimate", drain,
			"used", r.window.Used, "limit", r.window.Limit, "reset", r.window.Reset)
	}
	s.mu.Lock()
	s.owed = report
	s.mu.Unlock()
}

func (s *RepairStep) registerOwed(registry *metrics.Registry) {
	registry.NewGaugeGroupFunc([]metrics.GaugeFamily{
		{Name: "envoy_dispatch_ci_repair_owed_objects",
			Help: "Distinct objects that unread receipts in a proven CI loss range name, by installation, after the CI repair's last pass"},
		{Name: "envoy_dispatch_ci_repair_drain_seconds_estimate",
			Help: "Seconds the CI repair takes to read the objects it owes an installation at its last pass's allowance and spacing"},
	}, func() [][]metrics.GaugeSample {
		s.mu.Lock()
		report := s.owed
		s.mu.Unlock()
		samples := [][]metrics.GaugeSample{{}, {}}
		if !time.Now().Before(report.until) {
			return samples
		}
		for _, a := range report.accounts {
			installation := ""
			if a.installation != 0 {
				installation = strconv.FormatInt(a.installation, 10)
			}
			labels := [][2]string{{"account", a.account}, {"installation", installation}}
			samples[0] = append(samples[0], metrics.GaugeSample{Labels: labels, Value: int64(a.objects)})
			samples[1] = append(samples[1], metrics.GaugeSample{Labels: labels, Value: a.drainSeconds})
		}
		return samples
	})
}
