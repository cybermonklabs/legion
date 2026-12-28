package cievents

import (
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

// repairCeiling is the used count of counter window w at which the repair stops: CIRepairUsedCeiling
// of the limit, rounded down.
func repairCeiling(w githubrate.Window) int {
	return usedCeiling(w.Limit)
}

func atCeiling(w githubrate.Window, outstanding int64, now time.Time) bool {
	return w.Limit > 0 && w.Reset.After(now) && int64(w.Used)+outstanding >= int64(usedCeiling(w.Limit))
}

// staleHolds counts, for each installation, the passes in a row that stopped its reads because the
// pass's reading of GitHub's count left its highest count older than CIRepairQuotaFresh, or no count
// at all (installationReads.permit). The installation's first admitted read ends the run.
type staleHolds struct {
	mu   sync.Mutex
	runs map[int64]staleRun
}

type staleRun struct {
	passes int
	last   *repairPass
}

// held counts pass p as one more that stopped installation id, once however many of its permits
// stop, and answers how many passes in a row did. A nil p counts each call.
func (h *staleHolds) held(id int64, p *repairPass) int {
	if h == nil {
		return 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.runs == nil {
		h.runs = map[int64]staleRun{}
	}
	run := h.runs[id]
	if p == nil || run.last != p {
		run.passes++
		run.last = p
	}
	h.runs[id] = run
	return run.passes
}

// admitted ends installation id's run of stopped passes.
func (h *staleHolds) admitted(id int64) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.runs, id)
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
	turnTaken func()
	// admit admits one attempt of installation id against its counter of resource under the
	// process's Counter's lock (githubapp.Client.RateAdmit): the one place the permit reads a count.
	admit    func(id int64, resource string, ceiling func(githubrate.Window) int, freshFor time.Duration, probed bool) (*githubrate.Ticket, githubrate.AdmitResult)
	mu       sync.Mutex
	admitted int
	last     time.Time
	// readQuota answers installation id's GitHub counts as GitHub named them, and gives them to the
	// process's Counter, read at most once in the pass, by the first read whose highest count no
	// answer named within CIRepairQuotaFresh (repairPass.quota).
	readQuota func(id int64) (quotaReading, error)
	// holds, pass and log, where set, count and log each pass that stops an installation on a count
	// its reading left stale.
	holds        *staleHolds
	pass         *repairPass
	log          *slog.Logger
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
	errStaleCount          = errors.New("the pass's reading of GitHub's count left the installation's highest count stale, so it sends no read under a count it cannot see")
)

// heldStale stops installation id's reads for the pass on res, the count the pass's reading left
// stale or absent, and logs the installation, that count's reset and age, the reading's error where
// the reading failed (failed), and the passes in a row that stopped it so.
func (r *installationReads) heldStale(attempt githubapp.RequestAttempt, res githubrate.AdmitResult, now time.Time, failed error) {
	r.stopped.Store(true)
	passes := r.holds.held(attempt.Installation, r.pass)
	if r.log == nil {
		return
	}
	attrs := []any{"account", r.account, "installation", attempt.Installation, "resource", attempt.Resource,
		"passes_held", passes}
	if !res.Named.IsZero() {
		attrs = append(attrs, "stale_reset", res.Window.Reset.UTC().Format(time.RFC3339), "stale_used", res.Window.Used,
			"stale_age", now.Sub(res.Named).Round(time.Second).String())
	}
	if failed != nil {
		attrs = append(attrs, "probe_error", failed.Error())
	}
	r.log.Warn("dispatch ci loss recovery: the pass's reading of GitHub's count left the installation's highest count stale; its reads wait for the next pass",
		attrs...)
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
	if !time.Now().Before(r.deadline) {
		return nil, nil, errPastDeadline
	}
	if r.admitted >= CIRepairReadWorkers {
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
	now := time.Now()
	if !now.Before(r.deadline) {
		return nil, nil, errPastDeadline
	}
	if r.stopped.Load() {
		return nil, nil, errInstallationStopped
	}
	guarded := attempt.Installation != 0 && r.admit != nil &&
		(attempt.Resource == githubrate.Core || attempt.Resource == githubrate.GraphQL)
	if !guarded {
		r.admitted++
		r.last = now
		return func(bool, githubrate.WindowSample) {}, nil, nil
	}
	ticket, res := r.admit(attempt.Installation, attempt.Resource, repairCeiling, CIRepairQuotaFresh, false)
	if res.Verdict == githubrate.NeedProbe {
		if r.readQuota == nil {
			r.heldStale(attempt, res, now, nil)
			return nil, nil, errNoWindow
		}
		if _, err := r.readQuota(attempt.Installation); err != nil {
			r.heldStale(attempt, res, now, err)
			return nil, nil, fmt.Errorf("%w: %w", errNoWindow, err)
		}
		// The reading took time, so the checks before it run again: the transport sends as soon as
		// the permit answers, and a hold another request recorded meanwhile refuses this one.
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
		ticket, res = r.admit(attempt.Installation, attempt.Resource, repairCeiling, CIRepairQuotaFresh, true)
	}
	switch res.Verdict {
	case githubrate.Admitted:
	case githubrate.AtCeiling:
		r.stopped.Store(true)
		return nil, nil, errAtCeiling
	case githubrate.NeedProbe:
		r.heldStale(attempt, res, now, nil)
		return nil, nil, errNoWindow
	default:
		r.heldStale(attempt, res, now, nil)
		return nil, nil, errStaleCount
	}
	r.holds.admitted(attempt.Installation)
	r.admitted++
	r.last = now
	return func(sent bool, _ githubrate.WindowSample) { ticket.End(sent) }, ticket, nil
}

// quotaReading is an installation's REST core and GraphQL counters as one GET /rate_limit answer
// of GitHub's named them, each with GitHub's reset.
type quotaReading struct {
	core, graphql githubrate.Bucket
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
		pace: s.readPace(), turnTaken: s.turnTaken, seen: map[lanerepair.Object]bool{}, repos: map[string]repoState{},
		admit: s.Publisher.GitHub.RateAdmit, holds: &s.staleHolds, pass: p, log: s.log(),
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
	case limited, errors.Is(err, errAtCeiling), errors.Is(err, errNoWindow), errors.Is(err, errStaleCount):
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
	if w, charges, ok := s.Publisher.GitHub.RateRepairCount(id, githubrate.Core); ok && atCeiling(w, charges, time.Now()) {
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
					errors.Is(err, errNoWindow) || errors.Is(err, errStaleCount) || errors.Is(err, errInstallationStopped) ||
					lostConnection(err)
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
