package cievents

import (
	"context"
	"errors"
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
	headroom := math.Floor(float64(w.Limit-w.Used) - keptShare(w.Limit))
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

func keptShare(limit int) float64 {
	return math.Ceil(float64(limit) * CIRepairLimitKept / 100)
}

func atKeptShare(w githubrate.Window, now time.Time) bool {
	return w.Limit > 0 && w.Reset.After(now) && float64(w.Limit-w.Used) <= keptShare(w.Limit)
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
	coreWindow   func(int64) (githubrate.Window, bool)
	mu           sync.Mutex
	admitted     int
	last         time.Time
	sent         atomic.Int64
	pastDeadline bool
	stopped      atomic.Bool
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
	errAtKeptShare         = errors.New("the installation's REST core budget is down to the share the repair keeps")
	errInstallationStopped = errors.New("the installation's reads stopped for this pass")
)

func (r *installationReads) permit(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.stopped.Load() {
		return errInstallationStopped
	}
	if !time.Now().Before(r.deadline) {
		return errPastDeadline
	}
	if r.admitted >= CIRepairReadWorkers {
		turn := r.last.Add(r.pace)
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
		if err := ctx.Err(); err != nil {
			return err
		}
		if !time.Now().Before(r.deadline) {
			return errPastDeadline
		}
		if r.stopped.Load() {
			return errInstallationStopped
		}
	}
	if r.installation != 0 && r.coreWindow != nil {
		if w, ok := r.coreWindow(r.installation); ok && atKeptShare(w, time.Now()) {
			r.stopped.Store(true)
			return errAtKeptShare
		}
	}
	r.admitted++
	r.last = time.Now()
	return nil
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
}

func newRepairPass(start time.Time, interval time.Duration) *repairPass {
	return &repairPass{start: start, interval: interval, reads: map[string]*installationReads{}}
}

func (s *RepairStep) readPace() time.Duration {
	if s.ReadPace > 0 {
		return s.ReadPace
	}
	return CIRepairReadPace
}

func (s *RepairStep) installationOf(ctx context.Context, p *repairPass, account, repo string) *installationReads {
	if r, ok := p.reads[account]; ok {
		return r
	}
	r := &installationReads{account: account, allowance: CIRepairReadsPerPass, deadline: p.start.Add(p.interval),
		pace: s.readPace(), seen: map[lanerepair.Object]bool{}, repos: map[string]repoState{},
		coreWindow: func(id int64) (githubrate.Window, bool) {
			w, _, ok := s.Publisher.GitHub.CoreWindow(id, RepairCaller)
			return w, ok
		}}
	if s.ReadsPerPass > 0 {
		r.allowance, r.settled = s.ReadsPerPass, true
	}
	r.ctx = githubapp.WithRESTRequestPermit(githubreads.WithBudget(githubrate.WithCaller(ctx, RepairCaller), r.most()), r.permit)
	if owner, name, ok := strings.Cut(repo, "/"); ok {
		if id, known := s.Publisher.GitHub.KnownRepositoryInstallation(owner, name); known {
			s.settle(p, r, id)
		}
	}
	p.reads[account] = r
	return r
}

func (s *RepairStep) settle(p *repairPass, r *installationReads, id int64) {
	r.installation = id
	window, own, _ := s.Publisher.GitHub.CoreWindow(id, RepairCaller)
	r.window = window
	if !r.settled {
		r.allowance, r.settled = repairAllowance(window, own, p.start, p.interval), true
		githubreads.Raise(r.ctx, r.allowance-CIRepairReadsPerPass)
	}
}

func (s *RepairStep) readable(p *repairPass, r *installationReads, repo string) (state repoState, spent bool) {
	if state, checked := r.repos[repo]; checked {
		return state, false
	}
	owner, name, _ := strings.Cut(repo, "/")
	id, known := s.Publisher.GitHub.KnownRepositoryInstallation(owner, name)
	if !known {
		var err error
		id, err = s.Publisher.GitHub.RepositoryInstallation(r.ctx, owner, name)
		switch {
		case errors.Is(err, errPastDeadline):
			r.pastDeadline = true
			return 0, true
		case errors.Is(err, githubreads.ErrBudgetSpent):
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
	if _, err := s.Publisher.GitHub.RepositoryToken(r.ctx, owner, name); errors.Is(err, errPastDeadline) {
		r.pastDeadline = true
		return 0, true
	} else if errors.Is(err, githubreads.ErrBudgetSpent) {
		return 0, true
	} else if err != nil {
		r.repos[repo] = repoUnreadable
		s.log().Warn("dispatch ci loss recovery: receipt remains unread", "account", r.account, "repo", repo, "error", err)
		return repoUnreadable, false
	}
	r.repos[repo] = repoReadable
	if r.installation == 0 {
		s.settle(p, r, id)
	}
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
	if ctx.Err() != nil || sc.reads.pastDeadline || sc.reads.stopped.Load() || !time.Now().Before(sc.reads.deadline) {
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
				if stopped.Load() || sc.reads.stopped.Load() || ctx.Err() != nil {
					sc.finish(j)
					continue
				}
				j.started = true
				sent, err := s.readExpiredReceipt(j.ctx, j.debt, j.interior)
				if sent {
					sc.reads.sent.Add(1)
				}
				_, limited := githubapp.AsRateLimit(err)
				halted := limited || errors.Is(err, errPastDeadline) || errors.Is(err, errAtKeptShare) ||
					errors.Is(err, errInstallationStopped)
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
		r := s.installationOf(ctx, p, row.account, row.repo)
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
