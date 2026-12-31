package cievents

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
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
	graphQL, lostOwed bool
	published         int
}

func needRoom(m needMoment) int {
	if !mayPublishMore(m.published, needBytesPerPass) {
		return 0
	}
	room := passRoom(m.sent, m.passesBegun)
	if m.lostOwed {
		room = min(room, NeedReadsPerPass-m.needs)
	}
	if m.graphQL {
		room = min(room, NeedGraphQLReadsPerPass-m.queries)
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
	runs, suites, checks, jobs int
	startedAgain               bool
}

func requestFor(kind string, beside owedBeside) repairRequest {
	request, owed := readAlone, 0
	switch {
	case kind == contracts.GithubWorkflowRun && !beside.startedAgain:
		request, owed = listRuns, beside.runs
	case kind == contracts.GithubCheckSuite:
		request, owed = listSuites, beside.suites
	case kind == contracts.GithubWorkflowJob && beside.startedAgain:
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

func (t repairTurns) next(has turnOffer, openOfSix int) (turn repairTurn, after repairTurns, ok bool) {
	needsTurn := t.lost > 0
	switch lost := has.openHead || has.oldest; {
	case !lost && !has.need:
		return 0, t, false
	case has.need && (needsTurn || !lost):
		if t.lost -= lostTurnsOfTen; !needsTurn {
			t.lost = 0
		}
		return forNeed, t, true
	case needsTurn:
		t.lost = 0
	default:
		t.lost += needTurnsOfTen
	}
	oldestTurn := t.openHeads > 0
	switch {
	case has.oldest && (oldestTurn || !has.openHead):
		if t.openHeads -= openOfSix; !oldestTurn {
			t.openHeads = 0
		}
		return forOldest, t, true
	case oldestTurn:
		t.openHeads = 0
	default:
		t.openHeads += lostTurnsOfTen - openOfSix
	}
	return forOpenHead, t, true
}

func restGoesNext(restSends, graphQLSends, restWentLast bool) bool {
	return restSends && !(graphQLSends && restWentLast)
}

const (
	lostBytesPerPass = 6_000_000
	needBytesPerPass = 4_000_000
)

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
	if kind == contracts.GithubStatusKind {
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
	account      string
	installation int64
	window       githubrate.Window
	allowance    int
	scanned      int
	seen         map[lanerepair.Object]bool
	grouped      map[lanerepair.Object]bool
	runOf        map[int64]int64
	attempts     map[int64]int
	repos        map[string]repoState
	counted      map[string]bool
	ctx          context.Context
	deadline     time.Time
	pace         time.Duration
	turnTaken    func()
	admit        func(id int64, resource string, ceiling func(githubrate.Window) int, freshFor time.Duration, probed bool) (*githubrate.Ticket, githubrate.AdmitResult)
	mu           sync.Mutex
	admitted     int
	before       int
	needs        bool
	counts       *passCounts
	last         time.Time
	readQuota    func(id int64) (quotaReading, error)
	streamRoom   func(ctx context.Context) error
	holds        *staleHolds
	pass         *repairPass
	log          *slog.Logger
	sent         atomic.Int64
	pastDeadline bool
	stopped      atomic.Bool
	mismatched   atomic.Bool
	restFull     atomic.Bool
	graphQLFull  atomic.Bool
}

func (r *installationReads) halted() bool {
	return r.stopped.Load() || r.mismatched.Load() || r.pastDeadline || r.full() == gitHubLimits{rest: true, graphQL: true}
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

func (r *installationReads) rowsLeft() int {
	return lossReceiptRowsPerRead*r.allowance - r.scanned
}

var (
	errPastDeadline        = errors.New("the pass's deadline comes before this request's turn")
	errAtCeiling           = errors.New("the installation's GitHub window is at the ceiling the repair stops at")
	errPassSpent           = errors.New("the installation's requests of this pass are spent")
	errInstallationStopped = errors.New("the installation's reads stopped for this pass")
	errNoWindow            = errors.New("the pass knows no GitHub window of the installation's counter, so it sends no read under a count it cannot see")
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

func (r *installationReads) permit(ctx context.Context, attempt githubapp.RequestAttempt, held func() error) (func(bool, githubrate.WindowSample), *githubrate.Ticket, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if r.stopped.Load() {
		return nil, nil, errInstallationStopped
	}
	if r.guards(attempt) && r.fullFlag(attempt.Resource).Load() {
		return nil, nil, atCeiling(attempt.Resource)
	}
	if !time.Now().Before(r.deadline) {
		return nil, nil, errPastDeadline
	}
	if r.admitted+r.before >= CIRepairReadWorkers {
		turn := r.last.Add(r.pace)
		if !turn.Before(r.deadline) {
			return nil, nil, errPastDeadline
		}
		if wait := time.Until(turn); wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return nil, nil, ctx.Err()
			}
		}
		if r.turnTaken != nil {
			r.turnTaken()
		}
	}
	if err := held(); err != nil {
		return nil, nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if r.streamRoom != nil {
		if err := r.streamRoom(ctx); err != nil {
			return nil, nil, err
		}
	}
	now := time.Now()
	if !now.Before(r.deadline) {
		return nil, nil, errPastDeadline
	}
	if r.stopped.Load() {
		return nil, nil, errInstallationStopped
	}
	moment := repairMoment{counted: true, sent: r.admitted, passesBegun: r.pass.begunBefore()}
	need := needMoment{needs: r.admitted, lostOwed: true}
	graphQL := attempt.Resource == githubrate.GraphQL
	if r.counts != nil {
		moment.sent = int(r.counts.requests.Add(1)) - 1
		if r.needs {
			need.needs = int(r.counts.needs.Add(1)) - 1
		}
		if r.needs && graphQL {
			need.queries = int(r.counts.queries.Add(1)) - 1
		}
	}
	need.sent, need.passesBegun = moment.sent, moment.passesBegun
	admitted := false
	defer func() {
		if admitted {
			r.admitted++
			r.last = now
		} else if r.counts != nil {
			r.counts.requests.Add(-1)
			if r.needs {
				r.counts.needs.Add(-1)
			}
			if r.needs && graphQL {
				r.counts.queries.Add(-1)
			}
		}
	}()
	if passRoom(moment.sent, moment.passesBegun) == 0 || r.needs && needRoom(need) == 0 {
		r.stopped.Store(true)
		return nil, nil, errPassSpent
	}
	if need.graphQL = graphQL; r.needs && needRoom(need) == 0 {
		r.graphQLFull.Store(true)
		return nil, nil, atCeiling(attempt.Resource)
	}
	if !r.guards(attempt) {
		admitted = true
		return func(bool, githubrate.WindowSample) {}, nil, nil
	}
	ceiling := func(w githubrate.Window) int {
		moment.window = w
		if repairRoom(moment) == 0 {
			return 0
		}
		return repairCeiling(w)
	}
	limit := installationLimit{attempt.Installation, attempt.Resource}
	ticket, res := r.admit(limit.installation, limit.resource, ceiling, CIRepairQuotaAskAfter, false)
	var failed error
	if res.Verdict == githubrate.NeedProbe {
		if r.readQuota != nil {
			_, failed = r.readQuota(limit.installation)
		}
		if _, limited := githubapp.AsRateLimit(failed); limited {
			r.stopped.Store(true)
			return nil, nil, failed
		}
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if now = time.Now(); !now.Before(r.deadline) {
			return nil, nil, errPastDeadline
		}
		if r.stopped.Load() {
			return nil, nil, errInstallationStopped
		}
		if err := held(); err != nil {
			return nil, nil, err
		}
		ticket, res = r.admit(limit.installation, limit.resource, ceiling, CIRepairQuotaFresh, true)
	}
	switch res.Verdict {
	case githubrate.Admitted:
	case githubrate.AtCeiling:
		r.fullFlag(limit.resource).Store(true)
		return nil, nil, atCeiling(limit.resource)
	default:
		return nil, nil, r.heldStale(limit, res, now, failed)
	}
	r.holds.admitted(limit)
	admitted = true
	return func(sent bool, _ githubrate.WindowSample) { ticket.End(sent) }, ticket, nil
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
	counts   map[int64]*passCounts
	needs    map[string]*installationReads

	lostStop, needsStop streamStop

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
		counts: map[int64]*passCounts{}, needs: map[string]*installationReads{},
		lostStop:  streamStop{reads: "lost", percent: CIRepairStreamCeiling},
		needsStop: streamStop{reads: "owed", percent: CIRepairNeedsStreamCeiling}}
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
		if _, limited := githubapp.AsRateLimit(err); err == nil || limited || !again.Before(until) || r.countsKnown(id) {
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
	var taken int
	var last time.Time
	if needs := p.needs[account]; needs != nil {
		taken, last = needs.admitted, needs.last
	}
	r := s.readsOf(ctx, p, account, s.readsPerPass()-taken, &p.lostStop)
	r.before, r.last = taken, last
	p.reads[account] = r
	return r
}

func (s *RepairStep) readsPerPass() int {
	if s.ReadsPerPass > 0 {
		return s.ReadsPerPass
	}
	return CIRepairReadsPerPass
}

func (s *RepairStep) readsOf(ctx context.Context, p *repairPass, account string, allowance int, stop *streamStop) *installationReads {
	r := &installationReads{account: account, allowance: allowance, deadline: p.start.Add(p.interval),
		pace: s.readPace(), turnTaken: s.turnTaken, seen: map[lanerepair.Object]bool{}, repos: map[string]repoState{},
		grouped: map[lanerepair.Object]bool{}, runOf: map[int64]int64{}, attempts: map[int64]int{},
		counted: map[string]bool{}, admit: s.Publisher.GitHub.RateAdmit, holds: &s.staleHolds, pass: p, log: s.log(),
		streamRoom: func(ctx context.Context) error { return s.streamRoom(ctx, stop) }}
	r.readQuota = func(id int64) (quotaReading, error) {
		return p.quota(id, func() (quotaReading, error) { return s.readCountInTime(ctx, r, id) })
	}
	r.ctx = githubapp.WithRESTRequestPermit(githubreads.WithBudget(githubrate.WithCaller(ctx, RepairCaller), r.allowance), r.permit)
	return r
}

func (s *RepairStep) settle(p *repairPass, r *installationReads, id int64) {
	r.installation = id
	r.window, _, _ = s.Publisher.GitHub.RateRepairCount(id, githubrate.Core)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.counts = p.countsOf(id)
	r.counts.requests.Add(int64(r.admitted))
	if r.needs {
		r.counts.needs.Add(int64(r.admitted))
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
	case limited, errors.Is(err, errStreamFull):
		r.stopped.Store(true)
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
	if r.counted[resource] = true; r.stopped.Load() {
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
		var err error
		id, err = s.Publisher.GitHub.RepositoryInstallation(r.ctx, owner, name)
		switch {
		case r.deferred(err):
			return 0, 0, true
		case errors.Is(err, githubapp.ErrNoInstallation), errors.Is(err, githubapp.ErrInstallationSuspended):
			r.repos[repo] = repoUnreadable
			s.log().Warn(r.unread("dispatch ci loss recovery: receipts of a repository remain unread"), "account", r.account,
				"repo", repo, "error", err)
			return 0, repoUnreadable, false
		case err != nil:
			r.repos[repo] = repoUnreadable
			s.log().Warn(r.unread("dispatch ci loss recovery: receipt remains unread"), "account", r.account,
				"repo", repo, "error", err)
			return 0, repoUnreadable, false
		}
	}
	if r.installation != 0 && id != r.installation {
		r.mismatched.Store(true)
		s.log().Warn("dispatch ci loss recovery: a repository names another installation than the pass's; the account waits for the next pass",
			"account", r.account, "repo", repo, "installation", id, "pass_installation", r.installation)
		return 0, 0, true
	}
	if r.installation == 0 {
		s.settle(p, r, id)
	}
	return id, 0, false
}

func (s *RepairStep) readableInTurn(ctx context.Context, p *repairPass, sc *accountScan, o lanerepair.Object) (state repoState, deferred bool) {
	state, deferred = s.readable(ctx, p, sc.reads, o)
	for deferred && sc.waitForRoom(ctx) {
		state, deferred = s.readable(ctx, p, sc.reads, o)
	}
	return state, deferred
}

type readJob struct {
	debt     receiptDebt
	ctx      context.Context
	interior bool
	at       int
	started  bool
	retry    bool
	sent     bool
	err      error
}

type accountScan struct {
	reads     *installationReads
	page      []lossReceipt
	end       bool
	processed int
	blocked   bool
	jobs      []*readJob
	queue     chan *readJob
	done      atomic.Int64
	released  chan struct{}
	over      atomic.Bool
	err       error

	gathered      []*readJob
	gatheredPlace context.Context

	heads  map[headKey]*knownHead
	runs   map[string]repositoryRuns
	proved []int64
	noted  int

	leftOut bool
	leftAt  lossPosition

	retryBefore        int
	unknownConstrained bool
	databaseFailed     bool
}

func (sc *accountScan) leaveOut(at lossPosition) {
	at.guid = ""
	if sc.leftOut {
		at = earlierPosition(sc.leftAt, at)
	}
	sc.leftOut, sc.leftAt = true, at
}

func (sc *accountScan) handled() int {
	handled := sc.processed
	for _, j := range sc.jobs {
		if !j.started || j.retry {
			handled = min(handled, j.at)
		}
	}
	return handled
}

func (sc *accountScan) settleInterior() {
	for _, j := range sc.jobs {
		if !j.started || j.err == nil {
			continue
		}
		var databaseErr *receiptDatabaseError
		if errors.As(j.err, &databaseErr) {
			sc.databaseFailed = true
		}
		if !j.sent {
			sc.retryBefore = min(sc.retryBefore, j.at)
		}
	}
}

func (sc *accountScan) give(j *readJob) {
	sc.jobs = append(sc.jobs, j)
	sc.queue <- j
}

func (sc *accountScan) ended(jobs ...*readJob) {
	sc.jobs = append(sc.jobs, jobs...)
	sc.done.Add(int64(len(jobs)))
}

func (sc *accountScan) readsEnded(ctx context.Context) bool {
	for int(sc.done.Load()) < len(sc.jobs) {
		select {
		case <-sc.released:
		case <-ctx.Done():
			return false
		}
	}
	return ctx.Err() == nil
}

func (sc *accountScan) finish(j *readJob) {
	githubreads.Release(j.ctx)
	sc.done.Add(1)
	select {
	case sc.released <- struct{}{}:
	default:
	}
}

func (sc *accountScan) reserve(requests int) (context.Context, bool) {
	least := 1
	if int(sc.done.Load()) < len(sc.jobs) {
		least = requests
	}
	return githubreads.Reserve(sc.reads.ctx, requests, least)
}

func (sc *accountScan) reserveInTurn(ctx context.Context, requests int) (context.Context, bool) {
	reserved, ok := sc.reserve(requests)
	for !ok && sc.waitForRoom(ctx) {
		reserved, ok = sc.reserve(requests)
	}
	return reserved, ok
}

func (sc *accountScan) waitForRoom(ctx context.Context) bool {
	if ctx.Err() != nil || sc.reads.halted() || !time.Now().Before(sc.reads.deadline) {
		return false
	}
	if int(sc.done.Load()) >= len(sc.jobs) {
		return sc.reads.left() > 0
	}
	select {
	case <-sc.released:
		return true
	case <-ctx.Done():
		return false
	}
}

func (s *RepairStep) startReads(ctx context.Context, sc *accountScan) (wait func()) {
	sc.queue = make(chan *readJob, sc.reads.allowance)
	sc.released = make(chan struct{}, 1)
	var wg sync.WaitGroup
	for range CIRepairReadWorkers {
		wg.Go(func() {
			for j := range sc.queue {
				if sc.mayRead(ctx, j) {
					j.started = true
					sent, err := s.readExpiredReceipt(j.ctx, &sc.reads.pass.lostStop, j.debt, j.interior, func() { sc.reads.stopped.Store(true) })
					if sent {
						sc.reads.sent.Add(1)
					}
					s.noteRead(ctx, sc, j, sent, err)
				}
				sc.finish(j)
			}
		})
	}
	return wg.Wait
}

func (sc *accountScan) mayRead(ctx context.Context, j *readJob) bool {
	return !sc.over.Load() && !sc.reads.stopped.Load() && ctx.Err() == nil && !sc.reads.fullFlag(limitOf(j.debt.object.Kind)).Load()
}

func endsThePass(err error) bool {
	_, limited := githubapp.AsRateLimit(err)
	return limited || errors.Is(err, errPastDeadline) || errors.Is(err, errPassSpent) ||
		errors.Is(err, errInstallationStopped) || errors.Is(err, errStreamFull)
}

func (s *RepairStep) noteRead(ctx context.Context, sc *accountScan, j *readJob, sent bool, err error) {
	j.sent, j.err = sent, err
	over, full := endsThePass(err), stopsItsLimit(err)
	j.retry = over || full || !j.interior && errors.Is(err, githubreads.ErrBudgetSpent) || !sent && err != nil && ctx.Err() != nil
	if over || ctx.Err() != nil {
		sc.over.Store(true)
		if _, limited := githubapp.AsRateLimit(err); limited {
			sc.reads.stopped.Store(true)
		}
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

const unclaimedReceipt = `u.raw_seq > u.claimed_through and not u.recovery_checked
	and not exists (select 1 from ci_event_parked x where x.delivery = u.delivery_guid and x.kind = u.kind and x.reason in ('no_handler', 'lock_conflict'))
	and not exists (select 1 from ci_receipt_debts prior
		where prior.stream_epoch = u.stream_epoch and prior.raw_stream = u.raw_stream and prior.repo = u.repo and prior.kind = u.kind
			and (u.kind <> 'status' or prior.head_sha = u.head_sha) and prior.object_id = u.object_id
			and prior.context = u.context and prior.attempt = u.attempt
			and prior.claimed_through > 0 and prior.claimed_through >= u.raw_seq)`

const owedObjects = `select o.account, min(o.repo), count(*) from (
		select distinct split_part(u.repo, '/', 1) as account, u.repo, u.kind, u.object_id, u.context, u.attempt,
			case when u.kind = 'status' then u.head_sha else '' end as head
		from ci_loss_recovery l join ci_receipt_uncovered u
			on u.stream_epoch = l.stream_epoch and u.raw_seq between l.first_seq and l.last_seq
		where l.phase in ('waiting', 'ready') and u.raw_stream = $1
			and ` + unclaimedReceipt + `
	) o group by o.account order by o.account`

func (s *RepairStep) reportOwed(ctx context.Context, p *repairPass) {
	if errors.Is(ctx.Err(), context.Canceled) {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), owedReportTimeout)
	defer cancel()
	type owedRow struct {
		account, repo string
		objects       int
	}
	rows, err := collect(ctx, s.Pool, owedObjects, func(r *owedRow) []any {
		return []any{&r.account, &r.repo, &r.objects}
	}, s.Publisher.CopyStream())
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
