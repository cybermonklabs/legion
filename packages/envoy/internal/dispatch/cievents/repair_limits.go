package cievents

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
)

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
	turnHooks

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
	admit         func(id int64, resource string, ceiling func(githubrate.Window) int, freshFor time.Duration, probed bool) (*githubrate.Ticket, githubrate.AdmitResult)
	own           passPlaces
	unnamed       passPlaces
	drawn         [2]int
	needs         bool
	silent        bool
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
	taken := needMoment{sent: places.requests, needs: places.needs, queries: places.queries, silentNeeds: places.silent}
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

// asking puts the pass's permit on ctx, and its deadline as the send-by of each admitted call
// (githubapp.WithRESTSendBy): a shared installation lookup runs detached from the pass, so a wait
// for the App holds' slot after its place still ends by the deadline, and sends nothing after it.
func (r *installationReads) asking(ctx context.Context) context.Context {
	return githubapp.WithRESTSendBy(githubapp.WithRESTRequestPermit(ctx, r.permit), r.deadline, errPastDeadline)
}

// untaken gives back the place an admitted attempt took where the attempt ended unsent at or after
// the pass's deadline (githubapp.WithRESTSendBy): the pass takes no place after it, so the place
// lets no other request out, and the pass's places count only what it sent.
func (r *installationReads) untaken(place passPlaces, end func(bool)) func(bool) {
	return func(sent bool) {
		end(sent)
		if sent || time.Now().Before(r.deadline) {
			return
		}
		r.pass.mu.Lock()
		defer r.pass.mu.Unlock()
		r.own = r.own.less(place)
		if r.counts != nil {
			r.counts.places = r.counts.places.less(place)
			return
		}
		r.unnamed, r.pass.unnamed = r.unnamed.less(place), r.pass.unnamed.less(place)
	}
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
		ticket, res, place, err := r.takePlace(now, limit, guarded, freshFor, probed)
		switch {
		case errors.Is(err, errTurnTaken):
			continue
		case err != nil:
			return nil, nil, err
		case !guarded:
			return r.untaken(place, func(bool) {}), nil, nil
		}
		switch {
		case res.Verdict == githubrate.Admitted:
			r.holds.admitted(limit)
			return r.untaken(place, ticket.End), ticket, nil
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
			if err := clock.Real().Sleep(ctx, wait); err != nil {
				return err
			}
		}
		r.runAfterTurn()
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

func (r *installationReads) takePlace(now time.Time, limit installationLimit, guarded bool, freshFor time.Duration, probed bool) (ticket *githubrate.Ticket, res githubrate.AdmitResult, taken passPlaces, err error) {
	r.pass.mu.Lock()
	defer r.pass.mu.Unlock()
	if now.Before(r.nextTurn()) {
		return nil, res, taken, errTurnTaken
	}
	before := r.placesTaken()
	moment := repairMoment{counted: true, sent: before.requests, passesBegun: r.pass.begunBefore()}
	if passRoom(moment.sent, moment.passesBegun) == 0 {
		r.stopped.Store(true)
		return nil, res, taken, errPassSpent
	}
	place := passPlaces{requests: 1}
	if r.needs {
		need := needMoment{sent: moment.sent, passesBegun: moment.passesBegun, needs: before.needs, queries: before.queries, silent: r.silent,
			silentNeeds: before.silent, lostOwed: r.lostOwed, graphQL: limit.resource == githubrate.GraphQL}
		if needRoom(need) == 0 {
			return nil, res, taken, errPassSpent
		}
		place.needs = 1
		if need.graphQL {
			place.queries = 1
		}
		if need.silent {
			place.silent = 1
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
			return nil, res, taken, nil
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
	return ticket, res, place, nil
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
		counts: map[int64]*passCounts{}, turns: map[int64]*installationTurns{},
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
