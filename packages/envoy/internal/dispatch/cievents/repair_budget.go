package cievents

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/metrics"
)

const gitHubRateWindow = time.Hour

const owedReportTimeout = 10 * time.Second

func repairAllowance(w githubrate.Window, own int, now time.Time, interval time.Duration) int {
	if w.Limit <= 0 || w.Used <= 0 || !w.Reset.After(now) || interval <= 0 {
		return CIRepairReadsPerPass
	}
	headroom := float64(usedCeiling(w.Limit) - w.Used)
	if headroom <= 0 {
		return 0
	}
	until := w.Reset.Sub(now)
	elapsed := max(gitHubRateWindow-until, interval)
	reserve := float64(max(w.Used-own, 0)) * float64(until) / float64(elapsed)
	passes := math.Ceil(float64(until) / float64(interval))
	spend := math.Floor((headroom - reserve) / passes)
	return int(min(max(spend, CIRepairReadsPerPass), CIRepairMostReadsPerPass, headroom))
}

func usedCeiling(limit int) int {
	return limit/100*CIRepairUsedCeiling + limit%100*CIRepairUsedCeiling/100
}

func atCeiling(w githubrate.Window, outstanding int64, now time.Time) bool {
	return w.Limit > 0 && w.Reset.After(now) && int64(w.Used)+outstanding >= int64(usedCeiling(w.Limit))
}

// unsettledKey names one installation's GitHub rate window: the installation and the window's
// resource.
type unsettledKey struct {
	installation int64
	resource     string
}

// unsettledEntry holds, for one window, the repair's requests that window's count has not shown
// yet, the highest used count the repair has already read or claimed for a request of its own, and
// the reset that count came with. A used count below that one, from a window that resets later, is
// GitHub's count of a later window, which owes nothing.
type unsettledEntry struct {
	count   int64
	taken   int
	reset   time.Time
	pending int
	touched time.Time
}

func (e *unsettledEntry) empty() bool {
	return e.count == 0 && e.taken == 0 && e.reset.IsZero() && e.pending == 0
}

// unsettledRequests counts, for each window, the requests the repair sent whose cost the window's
// count has not shown. Each is one request GitHub may have charged with no answer to say so, and
// the repair counts it against what the window leaves until the window resets. ended counts, for
// each window, the requests of the repair that have ended, for as long as the process runs.
type unsettledRequests struct {
	mu    sync.Mutex
	open  map[unsettledKey]*unsettledEntry
	ended map[unsettledKey]uint64
}

func (u *unsettledRequests) entry(key unsettledKey) *unsettledEntry {
	if u.open == nil {
		u.open = map[unsettledKey]*unsettledEntry{}
	}
	e := u.open[key]
	if e == nil {
		e = &unsettledEntry{}
		u.open[key] = e
	}
	e.touched = time.Now()
	return e
}

func (u *unsettledRequests) retire(now time.Time) {
	if u == nil {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	for key, e := range u.open {
		if e.pending == 0 && !e.reset.After(now) && now.Sub(e.touched) >= gitHubRateWindow {
			delete(u.open, key)
		}
	}
}

// count answers the requests of key's window the repair holds unsettled.
func (u *unsettledRequests) count(key unsettledKey) int64 {
	if u == nil {
		return 0
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if e := u.open[key]; e != nil {
		return e.count
	}
	return 0
}

// reconcile drops the charges of a window that GitHub's newest answer shows has reset, and answers
// what that window still owes. It does not take the count the answer reports: a rise an answer of
// the repair's own request could still claim stays unclaimed, so no request of the repair is
// charged for a request the window has already counted.
func (u *unsettledRequests) reconcile(key unsettledKey, used int, reset time.Time) int64 {
	if u == nil {
		return 0
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	e := u.entry(key)
	if used < e.taken && reset.After(e.reset) {
		*e = unsettledEntry{reset: reset, pending: e.pending, touched: e.touched}
	}
	if e.empty() {
		delete(u.open, key)
	}
	return e.count
}

// seen tells the ledger the used count and reset of key's window as GitHub's newest answer names
// them, and answers the requests the repair holds unsettled after it. A count below the highest the
// ledger has read or claimed, whose window resets later than that one's, is a later window's, which
// the repair's earlier requests cannot have spent, so the ledger drops them. A lower count at the
// same reset is an older answer of the one window, and drops nothing.
func (u *unsettledRequests) seen(key unsettledKey, used int, reset time.Time) int64 {
	if u == nil {
		return 0
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	e := u.entry(key)
	e.see(used, reset)
	if e.empty() {
		delete(u.open, key)
	}
	return e.count
}

func (e *unsettledEntry) see(used int, reset time.Time) {
	if used < e.taken && reset.After(e.reset) {
		*e = unsettledEntry{pending: e.pending, touched: e.touched}
	}
	if reset.After(e.reset) {
		e.reset = reset
	}
	e.taken = max(e.taken, used)
}

// ends answers how many requests of key's window have ended. A check reads it before it reads the
// window, so admit can count each request that ended after that read: its rise need not be in the
// window the check read.
func (u *unsettledRequests) ends(key unsettledKey) uint64 {
	if u == nil {
		return 0
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.ended[key]
}

// admit tells the ledger window w of key, as seen does, and admits one more request of the
// repair's unless the window's used count, the requests whose cost it has not shown, those in
// flight, and those that ended since the check read ends (since) reach the ceiling the repair stops
// at. The used count is the highest the ledger holds for the window, which any owner group of the
// installation may have read or claimed after w was read, not w's alone. A request that ended
// after that read may have left the in-flight count with its rise newer than w, so it counts once
// here; one whose cost the ledger also holds counts twice for that moment, which can stop the pass
// one request early. It counts an admitted request in flight before it unlocks: the ledger is the
// step's, so every owner group whose repositories one installation signs checks and charges the
// one count, and no two of them both send the request that fills it.
func (u *unsettledRequests) admit(key unsettledKey, w githubrate.Window, since uint64, now time.Time) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	e := u.entry(key)
	e.see(w.Used, w.Reset)
	checked := w
	checked.Used, checked.Reset = e.taken, e.reset
	if atCeiling(checked, e.count+int64(e.pending)+int64(u.ended[key]-since), now) {
		if e.empty() {
			delete(u.open, key)
		}
		return false
	}
	e.pending++
	return true
}

// inFlight answers the requests of key's window the repair has admitted and not seen end.
func (u *unsettledRequests) inFlight(key unsettledKey) int64 {
	if u == nil {
		return 0
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if e := u.open[key]; e != nil {
		return int64(e.pending)
	}
	return 0
}

// claim takes the rise in key's window that the answer to one of the repair's requests reports, as
// the cost of that request. Two requests GitHub charged whose answers report the same count rise
// once between them, so only the first claims it; the second stays unsettled.
func (u *unsettledRequests) claim(key unsettledKey, used int) bool {
	if u == nil {
		return false
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	e := u.entry(key)
	if used <= e.taken {
		if e.empty() {
			delete(u.open, key)
		}
		return false
	}
	e.taken = used
	return true
}

// add counts one request of key's window the repair sent and no answer has shown.
func (u *unsettledRequests) add(key unsettledKey) {
	if u == nil {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.entry(key).count++
}

func (u *unsettledRequests) begin(key unsettledKey) {
	if u == nil {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.entry(key).pending++
}

func (u *unsettledRequests) end(key unsettledKey) {
	if u == nil {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	e := u.entry(key)
	e.pending = max(e.pending-1, 0)
	if u.ended == nil {
		u.ended = map[unsettledKey]uint64{}
	}
	u.ended[key]++
	if e.empty() {
		delete(u.open, key)
	}
}

type installationReads struct {
	account      string
	settled      bool
	installation int64
	window       githubrate.Window
	allowance    int
	scanned      int
	seen         map[lanerepair.Object]bool
	repos        map[string]repoState
	ctx          context.Context
	deadline     time.Time
	pace         time.Duration
	// turnTaken, set by a test alone, runs when a request past the first CIRepairReadWorkers has
	// waited its turn, before the check of the recorded holds.
	turnTaken  func()
	rateWindow func(id int64, resource string) (githubrate.Window, bool)
	// windowNamed answers when one of GitHub's answers last named installation id's window of
	// resource; nil, or false, is no answer within CIRepairQuotaFresh.
	windowNamed func(id int64, resource string) (time.Time, bool)
	unsettled   *unsettledRequests
	mu          sync.Mutex
	admitted    int
	last        time.Time
	// readQuota answers installation id's GitHub counts as GitHub named them, read at most once in
	// the pass, by the first read whose window no answer named within CIRepairQuotaFresh
	// (repairPass.quota).
	readQuota    func(id int64) (quotaReading, error)
	sent         atomic.Int64
	pastDeadline bool
	stopped      atomic.Bool
	mismatched   atomic.Bool
}

func (r *installationReads) most() int {
	if !r.settled {
		return CIRepairReadsPerPass
	}
	return r.allowance
}

func (r *installationReads) left() int {
	left, _ := githubreads.Remaining(r.ctx)
	return left
}

func (r *installationReads) rowsLeft() int {
	return lossReceiptRowsPerRead*r.most() - r.scanned
}

var (
	errPastDeadline        = errors.New("the pass's deadline comes before this request's turn")
	errAtCeiling           = errors.New("the installation's GitHub window is at the ceiling the repair stops at")
	errInstallationStopped = errors.New("the installation's reads stopped for this pass")
	errNoWindow            = errors.New("the pass knows no GitHub window of the installation's counter, so it sends no read under a count it cannot see")
)

func (r *installationReads) settles(key unsettledKey, sample githubrate.WindowSample) bool {
	if !sample.Taken || sample.Resource != key.resource ||
		sample.Installation != strconv.FormatInt(key.installation, 10) {
		return false
	}
	_, ok := r.rateWindow(key.installation, key.resource)
	return ok
}

// fresh answers whether one of GitHub's answers named key's window within CIRepairQuotaFresh.
func (r *installationReads) fresh(key unsettledKey, now time.Time) bool {
	if r.windowNamed == nil {
		return false
	}
	named, ok := r.windowNamed(key.installation, key.resource)
	return ok && now.Sub(named) < CIRepairQuotaFresh
}

func (r *installationReads) permit(ctx context.Context, attempt githubapp.RequestAttempt, held func() error) (func(bool, githubrate.WindowSample), error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if r.stopped.Load() {
		return nil, errInstallationStopped
	}
	if !time.Now().Before(r.deadline) {
		return nil, errPastDeadline
	}
	if r.admitted >= CIRepairReadWorkers {
		turn := r.last.Add(r.pace)
		if !turn.Before(r.deadline) {
			return nil, errPastDeadline
		}
		if wait := time.Until(turn); wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			}
		}
		if r.turnTaken != nil {
			r.turnTaken()
		}
	}
	if err := held(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	now := time.Now()
	if !now.Before(r.deadline) {
		return nil, errPastDeadline
	}
	if r.stopped.Load() {
		return nil, errInstallationStopped
	}
	key := unsettledKey{attempt.Installation, attempt.Resource}
	guarded := key.installation != 0 && r.rateWindow != nil && (key.resource == githubrate.Core || key.resource == githubrate.GraphQL)
	if !guarded {
		r.admitted++
		r.last = now
		return func(bool, githubrate.WindowSample) {}, nil
	}
	// The requests that end from here on count in admit: a window read below can predate their rises.
	since := r.unsettled.ends(key)
	w, ok := r.rateWindow(key.installation, key.resource)
	if !(ok && r.fresh(key, now)) && r.readQuota != nil {
		reading, err := r.readQuota(key.installation)
		if err != nil {
			r.stopped.Store(true)
			return nil, fmt.Errorf("%w: %w", errNoWindow, err)
		}
		// The reading reached the Counter, so the window is read again. Where GitHub's reading and
		// the Counter's window name different counts, as when the Counter refused the reading for a
		// reset that conflicts with its window's, the read goes out under the higher count. A window
		// the Counter does not keep is GitHub's reading, as one with nothing used.
		w, ok = r.rateWindow(key.installation, key.resource)
		if read, named := reading.window(key.resource, now); named && (!ok || read.Used > w.Used) {
			w, ok = read, true
		}
	}
	if !ok {
		r.stopped.Store(true)
		return nil, errNoWindow
	}
	if r.stopped.Load() {
		// Another worker can stop the installation while this one reads the window.
		return nil, errInstallationStopped
	}
	// The transport sends as soon as the permit answers, so a hold another request recorded while
	// this one read its window or GitHub's count refuses it here.
	if err := held(); err != nil {
		return nil, err
	}
	if !r.unsettled.admit(key, w, since, now) {
		r.stopped.Store(true)
		return nil, errAtCeiling
	}
	r.admitted++
	r.last = now
	return func(sent bool, sample githubrate.WindowSample) {
		// The charge moves from in flight to the ledger before the request leaves the count of those
		// in flight, so a check that runs between the two counts the request once, never not at all.
		if sent && !(r.settles(key, sample) && r.unsettled.claim(key, sample.Used)) {
			r.unsettled.add(key)
		}
		r.unsettled.end(key)
	}, nil
}

// quotaReading is an installation's REST core and GraphQL counters as one GET /rate_limit answer
// of GitHub's named them, each with GitHub's reset.
type quotaReading struct {
	core, graphql githubrate.Bucket
}

func (q quotaReading) window(resource string, now time.Time) (githubrate.Window, bool) {
	b := q.core
	if resource == githubrate.GraphQL {
		b = q.graphql
	}
	if b.Limit <= 0 || !b.Reset.After(now) {
		return githubrate.Window{}, false
	}
	return githubrate.Window{Resource: resource, Limit: b.Limit, Used: b.Used, Remaining: max(b.Limit-b.Used, 0), Reset: b.Reset}, true
}

type repoState int

const (
	repoReadable repoState = iota + 1
	repoUnreadable
)

type repairPass struct {
	start    time.Time
	interval time.Duration
	reads    map[string]*installationReads
	quotaMu  sync.Mutex
	quotas   map[int64]*passQuota
	// lost holds the error of the first read that lost the NATS connection, which ends the pass's
	// reads (connectionLost).
	lost atomic.Pointer[error]
}

// loseConnection records err, a read's that lost the NATS connection, unless one is recorded.
func (p *repairPass) loseConnection(err error) {
	p.lost.CompareAndSwap(nil, &err)
}

// connectionLost answers the error of the first read of the pass that lost the NATS connection, or
// nil: no read of the pass starts after it.
func (p *repairPass) connectionLost() error {
	if lost := p.lost.Load(); lost != nil {
		return *lost
	}
	return nil
}

type passQuota struct {
	once    sync.Once
	reading quotaReading
	err     error
}

func newRepairPass(start time.Time, interval time.Duration) *repairPass {
	return &repairPass{start: start, interval: interval, reads: map[string]*installationReads{}, quotas: map[int64]*passQuota{}}
}

// quota reads installation id's GitHub counts at most once in the pass, by read, for the first read
// the installation's token signs whose window no answer named within CIRepairQuotaFresh, whichever
// owner group asks first; the others wait for that reading. A window no answer named that recently
// can lag what another process has spent since, so the pass reads GitHub's count rather than trust
// it. A failed reading stands for the whole pass.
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

func (s *RepairStep) installationOf(ctx context.Context, p *repairPass, account string) *installationReads {
	if r, ok := p.reads[account]; ok {
		return r
	}
	quotaCtx := githubrate.WithCaller(ctx, RepairCaller)
	r := &installationReads{account: account, allowance: CIRepairReadsPerPass, deadline: p.start.Add(p.interval),
		pace: s.readPace(), turnTaken: s.turnTaken, seen: map[lanerepair.Object]bool{}, repos: map[string]repoState{}, unsettled: &s.unsettled,
		rateWindow: func(id int64, resource string) (githubrate.Window, bool) {
			w, _, ok := s.Publisher.GitHub.RateWindow(id, resource, RepairCaller)
			return w, ok
		},
		windowNamed: func(id int64, resource string) (time.Time, bool) {
			return s.Publisher.GitHub.RateWindowNamed(id, resource)
		},
		// The reading goes out on the pass's context, which no read permit wraps, so it does not
		// wait for the permit that asks for it.
		readQuota: func(id int64) (quotaReading, error) {
			return p.quota(id, func() (quotaReading, error) {
				core, graphql, err := s.Publisher.GitHub.ReadRateLimit(quotaCtx, id)
				return quotaReading{core: core, graphql: graphql}, err
			})
		}}
	if s.ReadsPerPass > 0 {
		r.allowance, r.settled = s.ReadsPerPass, true
	}
	r.ctx = githubapp.WithRESTRequestPermit(githubreads.WithBudget(githubrate.WithCaller(ctx, RepairCaller), r.most()), r.permit)
	p.reads[account] = r
	return r
}

func (s *RepairStep) settle(p *repairPass, r *installationReads, id int64) {
	r.installation = id
	window, own, _ := s.Publisher.GitHub.RateWindow(id, githubrate.Core, RepairCaller)
	r.window = window
	if !r.settled {
		r.allowance, r.settled = repairAllowance(window, own, p.start, p.interval), true
		githubreads.Raise(r.ctx, r.allowance-CIRepairReadsPerPass)
	}
}

func (r *installationReads) deferred(err error) bool {
	_, limited := githubapp.AsRateLimit(err)
	switch {
	case err == nil:
		return false
	case errors.Is(err, errPastDeadline):
		r.pastDeadline = true
	case limited, errors.Is(err, errAtCeiling), errors.Is(err, errNoWindow):
		r.stopped.Store(true)
	case errors.Is(err, errInstallationStopped), errors.Is(err, githubreads.ErrBudgetSpent), r.ctx.Err() != nil:
	default:
		return false
	}
	return true
}

func (s *RepairStep) readable(p *repairPass, r *installationReads, repo string) (state repoState, deferred bool) {
	if state, checked := r.repos[repo]; checked {
		return state, false
	}
	owner, name, _ := strings.Cut(repo, "/")
	id, known := s.Publisher.GitHub.KnownRepositoryInstallation(owner, name)
	if !known {
		var err error
		id, err = s.Publisher.GitHub.RepositoryInstallation(r.ctx, owner, name)
		switch {
		case r.deferred(err):
			return 0, true
		case errors.Is(err, githubapp.ErrNoInstallation), errors.Is(err, githubapp.ErrInstallationSuspended):
			r.repos[repo] = repoUnreadable
			s.log().Warn("dispatch ci loss recovery: receipts of a repository remain unread", "account", r.account,
				"repo", repo, "error", err)
			return repoUnreadable, false
		case err != nil:
			r.repos[repo] = repoUnreadable
			s.log().Warn("dispatch ci loss recovery: receipt remains unread", "account", r.account,
				"repo", repo, "error", err)
			return repoUnreadable, false
		}
	}
	if r.installation != 0 && id != r.installation {
		r.mismatched.Store(true)
		s.log().Warn("dispatch ci loss recovery: a repository names another installation than the pass's; the account waits for the next pass",
			"account", r.account, "repo", repo, "installation", id, "pass_installation", r.installation)
		return 0, true
	}
	if r.installation == 0 {
		s.settle(p, r, id)
	}
	if w, ok := r.rateWindow(id, githubrate.Core); ok &&
		atCeiling(w, r.unsettled.inFlight(unsettledKey{id, githubrate.Core})+
			r.unsettled.reconcile(unsettledKey{id, githubrate.Core}, w.Used, w.Reset), time.Now()) {
		r.stopped.Store(true)
		return 0, true
	}
	if _, err := s.Publisher.GitHub.RepositoryToken(r.ctx, owner, name); r.deferred(err) {
		return 0, true
	} else if err != nil {
		r.repos[repo] = repoUnreadable
		s.log().Warn("dispatch ci loss recovery: receipt remains unread", "account", r.account, "repo", repo, "error", err)
		return repoUnreadable, false
	}
	r.repos[repo] = repoReadable
	return repoReadable, false
}

type readJob struct {
	debt     receiptDebt
	ctx      context.Context
	interior bool
	at       int
	started  bool
	retry    bool
}

type accountScan struct {
	pass      *repairPass
	reads     *installationReads
	page      []lossReceipt
	end       bool
	processed int
	blocked   bool
	jobs      []*readJob
	queue     chan *readJob
	done      atomic.Int64
	released  chan struct{}
	err       error
}

func (sc *accountScan) handled() int {
	for _, j := range sc.jobs {
		if !j.started || j.retry {
			return min(sc.processed, j.at)
		}
	}
	return sc.processed
}

func (sc *accountScan) give(j *readJob) {
	sc.jobs = append(sc.jobs, j)
	sc.queue <- j
}

func (sc *accountScan) finish(j *readJob) {
	githubreads.Release(j.ctx)
	sc.done.Add(1)
	select {
	case sc.released <- struct{}{}:
	default:
	}
}

func (sc *accountScan) reserve() (context.Context, bool) {
	least := 1
	if int(sc.done.Load()) < len(sc.jobs) {
		least = readRequests
	}
	return githubreads.Reserve(sc.reads.ctx, readRequests, least)
}

func (sc *accountScan) waitForRoom(ctx context.Context) bool {
	if ctx.Err() != nil || sc.reads.pastDeadline || sc.reads.stopped.Load() || sc.reads.mismatched.Load() ||
		sc.pass.connectionLost() != nil || !time.Now().Before(sc.reads.deadline) {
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
	sc.queue = make(chan *readJob, CIRepairMostReadsPerPass)
	sc.released = make(chan struct{}, 1)
	var wg sync.WaitGroup
	var stopped atomic.Bool
	for range CIRepairReadWorkers {
		wg.Go(func() {
			for j := range sc.queue {
				if stopped.Load() || sc.reads.stopped.Load() || sc.pass.connectionLost() != nil || ctx.Err() != nil {
					sc.finish(j)
					continue
				}
				j.started = true
				sent, err := s.readExpiredReceipt(j.ctx, j.debt, j.interior, func() { sc.reads.stopped.Store(true) })
				if sent {
					sc.reads.sent.Add(1)
				}
				_, limited := githubapp.AsRateLimit(err)
				if lostConnection(err) {
					sc.pass.loseConnection(err)
				}
				halted := limited || errors.Is(err, errPastDeadline) || errors.Is(err, errAtCeiling) ||
					errors.Is(err, errNoWindow) || errors.Is(err, errInstallationStopped) || lostConnection(err)
				j.retry = halted || errors.Is(err, githubreads.ErrBudgetSpent) || !sent && err != nil && ctx.Err() != nil
				sc.finish(j)
				if halted || ctx.Err() != nil {
					stopped.Store(true)
					if limited {
						sc.reads.stopped.Store(true)
					}
					continue
				}
				if err != nil {
					o := j.debt.object
					s.log().Warn("dispatch ci loss recovery: receipt remains unread", "kind", o.Kind,
						"repo", o.Repo, "sha", o.HeadSHA, "object_id", o.ID,
						"attempt", o.Attempt, "context", o.Name, "error", err)
				}
			}
		})
	}
	return wg.Wait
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

const owedObjects = `select split_part(u.repo, '/', 1), min(u.repo),
	count(distinct (u.repo, u.kind, u.object_id, u.context, u.attempt, case when u.kind = 'status' then u.head_sha else '' end))
	from ci_loss_recovery l join ci_receipt_uncovered u
		on u.stream_epoch = l.stream_epoch and u.raw_seq between l.first_seq and l.last_seq
	where l.phase in ('waiting', 'ready') and u.raw_stream = $1
		and u.raw_seq > u.claimed_through and not u.recovery_checked
		and not exists (select 1 from ci_event_parked x where x.delivery = u.delivery_guid and x.kind = u.kind and x.reason = 'no_handler')
		and not exists (select 1 from ci_receipt_debts prior
			where prior.stream_epoch = u.stream_epoch and prior.raw_stream = u.raw_stream and prior.repo = u.repo and prior.kind = u.kind
				and (u.kind <> 'status' or prior.head_sha = u.head_sha) and prior.object_id = u.object_id
				and prior.context = u.context and prior.attempt = u.attempt
				and prior.claimed_through > 0 and prior.claimed_through >= u.raw_seq)
	group by 1 order by 1`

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
			// The report names the installation of an account the pass did not reach from the
			// mapping the process already holds; it sends nothing to learn one.
			if owner, name, ok := strings.Cut(row.repo, "/"); ok {
				if id, known := s.Publisher.GitHub.KnownRepositoryInstallation(owner, name); known {
					s.settle(p, r, id)
				}
			}
		}
		reads, wait := r.allowance, time.Duration(0)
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
			"owed_objects", row.objects, "allowance", r.allowance, "read", r.sent.Load(),
			"pass_spacing_seconds", int64(math.Ceil(spacing.Seconds())), "drain_seconds_estimate", drain,
			"used", r.window.Used, "limit", r.window.Limit, "reset", r.window.Reset)
	}
	s.mu.Lock()
	s.owed = report
	s.mu.Unlock()
}

// RegisterMetrics registers on registry the gauges of what the step's last pass left owed, each by
// account and installation: envoy_dispatch_ci_repair_owed_objects, the distinct objects that unread
// receipts in a proven loss range name, and envoy_dispatch_ci_repair_drain_seconds_estimate, the
// seconds they take to read at that pass's allowance, one pass spacing for each allowance's worth,
// counted at an allowance of 0 from the installation's reset at CIRepairReadsPerPass a pass. The
// spacing is the longer of the time between this process's last two passes and the pass interval
// plus the pass's own time. An installation owed nothing has no series, an installation the pass has
// not named has an empty installation label, and a process whose last pass began two pass intervals
// ago reports none; while the delivery reconcile's lease moves between processes, two can report,
// and the newer pass is the one to read.
func (s *RepairStep) RegisterMetrics(registry *metrics.Registry) {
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
