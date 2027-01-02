package cievents

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/metrics"
)

const owedReportTimeout = 30 * time.Second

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
		if clock.Real().Sleep(ctx, time.Until(again)) != nil {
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
		pace: s.readPace(), turnHooks: s.turnHooks, seen: map[lanerepair.Object]bool{}, repos: map[string]repoState{},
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
