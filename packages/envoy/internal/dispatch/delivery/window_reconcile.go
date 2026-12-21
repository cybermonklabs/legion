package delivery

// Ordinary window collection repairs the current head, stack, queue, issue links and
// CI settlement. A shallow list reads 100 pulls per page. It keeps possible holders
// and reads every open head on the Legion bot route. A missing or changed head row
// is repaired through the attribution API with its pull request body and branches.
// GitHub admission reads its own observations on a separate lease.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// WindowReconcileInterval is the ordinary repository reconcile's period.
const WindowReconcileInterval = 5 * time.Minute

// WindowGraphQLTimePerMinute is the ordinary reconcile's 20-second share of GitHub's
// 60 seconds of GraphQL processing time per minute. CI rollups use 10 seconds, the
// readiness sweep uses 18, and readiness repair uses 6, leaving 6 for other callers.
// These are pacing targets, not a cap. GitHub's rate-limit response still stops calls
// on a spike. See the measured allocation by windowReadinessSweepShare.
const WindowGraphQLTimePerMinute = 20 * time.Second

// windowRulePages is the most pages of a branch's rules a pass reads: GitHub answers 100 rules a
// page, and a branch with more than a thousand is no answer the window can use.
const windowRulePages = 10

// windowReplayHorizon is how long Dispatch's webhook redelivery can bring a GitHub event back:
// GitHub lists and redelivers a delivery for 72 hours (redeliver's retention). A destroyed merge
// group, and the checks of a head that is no open pull request's head, are kept that long, so a
// late delivery finds them and does not record them afresh.
const windowReplayHorizon = 72 * time.Hour

// CIRecords is what the reconcile reads failed checks from, and the intake a merged head's runs
// (keepMergedHeadCI): the listener's CI record bucket (cistore.ClientReader) in the server, a fake
// in a test. Head answers false where the bucket holds no record of the head, and an error for a
// read that failed.
type CIRecords interface {
	Head(ctx context.Context, owner, repo, number, sha string) (cistore.State, bool, error)
}

// WindowReconcile is the merge window's reconcile pass over the repositories of
// DISPATCH_MERGE_WINDOW_REPOS.
type WindowReconcile struct {
	pool   *store.Pool
	github *githubapp.Client
	ci     CIRecords
	repos  []string
	// every is the repositories whose window judges every open pull request that is not a draft
	// (WithEveryPullRequest), each as repos names it.
	every     []string
	readiness []string // repositories for which the reconcile records the new GitHub facts
	logger    *slog.Logger
	// attributor and broker write the head row of a pull request no event reached (headRow), and
	// read a pull request an issue link changed (readLinkedHeads): the process's own, which
	// WithHeads hands over, else an attributor of its own and no broker.
	attributor *Attributor
	broker     *events.Broker
	// clock sets ordinary deadlines, GitHub pacing and wake timing. Write fences
	// instead read the database's clock, shared with event writes (windowClock).
	clock clock.Clock
	// share is the GraphQL time a minute the reconcile paces itself to (githubapp.GraphQLWait),
	// WindowGraphQLTimePerMinute; a test of the pace replaces it with another share to show what
	// that share would cost.
	share time.Duration
	// waiting is told each time Run's woken loop is about to wait (duty.WokenLoop.Waiting): the
	// moment its one timer is armed for. Nil in production; a test reads through it where the
	// loop's timer stands.
	waiting             func(at time.Time, ok bool)
	waitingReadiness    func() // records an idle fast-repair loop in tests
	rulesMu             sync.Mutex
	rulesCache          map[string]windowRulesRead // One entry per configured repository.
	mergeableReadSince  time.Time
	mergeableLiveWindow time.Duration
	mergeableMore       bool
	// events is the delivery durable's state the repair pass reads (WithEventFeed), nil for none.
	events WindowEventFeed
}

// NewWindowReconcile builds the reconcile of repos. A nil logger is the default logger. Its
// attributor, until WithHeads gives it the process's own, is one of its own whose merge window is
// repos (Attributor.WithMergeWindow).
func NewWindowReconcile(pool *store.Pool, github *githubapp.Client, ci CIRecords, repos []string, logger *slog.Logger) *WindowReconcile {
	return &WindowReconcile{pool: pool, github: github, ci: ci, repos: slices.Clone(repos), logger: cmp.Or(logger, slog.Default()),
		attributor: NewAttributor().WithMergeWindow(repos), clock: clock.Real(), share: WindowGraphQLTimePerMinute,
		mergeableLiveWindow: processes.LiveWindow}
}

// WithHeads has the reconcile write the head rows it writes (headRow) by the process's own
// attribution, with its merge window, and append their attribution events through broker.
func (r *WindowReconcile) WithHeads(attributor *Attributor, broker *events.Broker) *WindowReconcile {
	r.attributor, r.broker = attributor, broker
	return r
}

// WithEveryPullRequest records all open pull requests of the named repositories,
// where Legion can publish a verdict regardless of approval.
func (r *WindowReconcile) WithEveryPullRequest(repos []string) *WindowReconcile {
	r.every = slices.Clone(repos)
	return r
}

// WithGitHubReadiness records the GitHub facts for every open subject of these repositories,
// without changing which subjects the evaluator admits.
func (r *WindowReconcile) WithGitHubReadiness(repos []string) *WindowReconcile {
	r.readiness = slices.Clone(repos)
	return r
}

// windowRepo is a repository of the setting: full as the setting names it, which keys the
// window's rows, and owner and name as the read at hand spells them: the setting's spelling for a
// read, which GitHub matches without case, and GitHub's own (spelledAs) for what is recorded of the
// read's answer, since the listener keys its CI records by GitHub's spelling.
type windowRepo struct{ full, owner, name string }

// gitHubName is the repository as GitHub spells it.
func (repo windowRepo) gitHubName() string { return repo.owner + "/" + repo.name }

// settingRepo is full, a repository of the setting, spelled as the setting spells it.
func settingRepo(full string) (windowRepo, error) {
	owner, name, err := refs.SplitGitHubRepo(full)
	if err != nil {
		return windowRepo{}, err
	}
	return windowRepo{full: full, owner: owner, name: name}, nil
}

// spelledAs is repo spelled as nameWithOwner, the name GitHub answered in the read whose answer is
// recorded; a read that answered no such name is refused.
func (repo windowRepo) spelledAs(nameWithOwner string) (windowRepo, error) {
	owner, name, err := refs.SplitGitHubRepo(nameWithOwner)
	if err != nil {
		return windowRepo{}, fmt.Errorf("the repository's name could not be read: %w", err)
	}
	return windowRepo{full: repo.full, owner: owner, name: name}, nil
}

// windowPassCost is what a pass spent, and what it could not read, for its log lines.
type windowPassCost struct {
	readinessRules                            map[windowReadinessRuleKey]windowReadinessRuleResult
	queryShare                                time.Duration
	queries, checksUnread, queueEntriesUnread int
	missingPullAliases                        int
	points                                    int64
	// openPages counts answered pages of GitHub's list of open pull requests.
	openPages                                                  int
	readinessSubjects, readinessCandidates, readinessRuleReads int
	readinessRuleTime                                          time.Duration
	// headsWritten is the head rows read for a pull request that had none, headsRepaired the open
	// rows read again because the window's read of the pull request disagreed with them or found
	// it closed or merged, and linkedHeadsRead the rows read for an issue link (readLinkedHeads).
	// They count attribution lookups that returned without error, not all HTTP requests or retries.
	headsWritten, headsRepaired, linkedHeadsRead int
	github, wait                                 time.Duration
	requests                                     githubapp.RequestCounter
	// unread is, by pull request, each fact a read left unread and the whole answer that left it
	// so, for one WARN line of each pull request (WindowReconcile.logUnread).
	unread map[PullRequestKey]map[string]string
}

// leftUnread records that a read left facts of repo's pull request number unread, for cause; a
// later record of a fact keeps the later cause.
func (c *windowPassCost) leftUnread(repo string, number int, cause string, facts ...string) {
	pull := PullRequestKey{Repo: repo, Number: number}
	if c.unread == nil {
		c.unread = map[PullRequestKey]map[string]string{}
	}
	if c.unread[pull] == nil {
		c.unread[pull] = map[string]string{}
	}
	for _, fact := range facts {
		c.unread[pull][fact] = cause
	}
}

// logUnread writes one WARN line for each pull request cost holds a fact of left unread, in
// repository and number order: the repository, the number and, under unread, each fact with the
// whole answer that left it unread.
func (r *WindowReconcile) logUnread(cost *windowPassCost) {
	pulls := slices.SortedFunc(maps.Keys(cost.unread), func(a, b PullRequestKey) int {
		return cmp.Or(strings.Compare(a.Repo, b.Repo), cmp.Compare(a.Number, b.Number))
	})
	for _, pull := range pulls {
		facts := cost.unread[pull]
		attrs := make([]any, 0, len(facts))
		for _, fact := range slices.Sorted(maps.Keys(facts)) {
			attrs = append(attrs, slog.String(fact, facts[fact]))
		}
		r.logger.Warn("dispatch: merge window reconcile: a pull request's facts are left unread",
			"repo", pull.Repo, "number", pull.Number, slog.Group("unread", attrs...))
	}
}

const (
	// windowReconcileLease is the lease every complete pass and every refresh between them runs
	// under.
	windowReconcileLease = "merge-window-reconcile"
	// windowPassTimeout bounds the ordinary repository pass and refresh.
	windowPassTimeout = 4 * time.Minute
	// Leave the rest of the pass or refresh for repository and event reads.
	windowMergeableTimeout = time.Minute
	// windowWakeGap is the least time from the start of one pass or refresh to the start of the
	// next, whatever woke it: the moves of a busy queue fold into one read every two seconds.
	windowWakeGap = 2 * time.Second
	// windowHeadReads is the most pull requests an issue link owes the window a read of that one
	// complete pass or one refresh reads in a repository (readLinkedHeads), the longest owed first.
	// A refresh that reads that many asks for the next while reads it was owed are still due.
	windowHeadReads = 20
	// windowLinkRetryAfter is how long a read an issue link owes waits after GitHub refused it
	// before a refresh asks for it again; a complete pass asks for it whatever its wait.
	windowLinkRetryAfter = time.Minute
)

// Run runs the reconcile until ctx ends, as one woken loop (duty.RunWoken) on this goroutine and
// the one lease connection leases reserves for it, so the complete passes and the refreshes share
// one connection, one lease and one GraphQL pace (query, githubapp.GraphQLWait), and never run at
// once. No attempt starts sooner than windowWakeGap after the last one began. Its due times, its
// retries and the loop's timer and gaps run on the reconcile's clock.
//
//   - A Repair at start and every WindowReconcileInterval after, under duty.Exclusive with that
//     period, so one process serves each period: a repository's cold start where one is owed, and
//     otherwise its bounded repair (window_repair.go). A tick whose pass this process could not
//     run stays owed until a pass of its own runs or the period's record says another process
//     served it (duty.PeriodServed): the lease is shared with the refreshes, so a lease held
//     elsewhere may be a sibling's refresh, which serves no period. While a pass is owed this
//     process tries the pass again a gap later and makes no refresh, so no refresh of its own
//     consumes the period either.
//   - Between them, on each wake (the hub's on MergeWindowRefreshChannel, which a queue move, a
//     submitted approval or request for changes, a dismissal, a writers-only read an event fenced
//     off, an issue write that owes the window the read of a pull request whose link it changed and
//     a checks settlement that asks a read of the approval check (recordWindowChecks) notify, and
//     which the hub also signals after each LISTEN), one Refresh under the same lease
//     with no period. A wake during a pass or a refresh is kept, so a move a running read began
//     too early for is read after it. A complete pass that succeeds serves every wake before it
//     began, since it reads all a refresh reads; one that fails is followed by a refresh a gap
//     later, and a period another process served by a refresh at once. An attempt that runs
//     neither, its lease held elsewhere, is tried again a gap later, each try writing
//     duty.Exclusive's skip line, as every leased woken loop's does. A refresh selects what is due
//     from the facts rows and the reads links owe (pull_request_link_reads), so a wake whose
//     refresh did not run is not lost, and neither is a wake no process heard. A refresh that
//     fails is not tried again on its own. An approval it did not read has its reviews unread
//     until a repair pass reads it; another read waits for the next wake or pass.
//   - A stale-mergeability batch that leaves more candidates brings the next attempt one gap
//     later, even without a wake. A repair pass due sooner takes precedence.
func (r *WindowReconcile) Run(ctx context.Context, leases, readinessLeases, sweepLeases duty.Leases, wake <-chan struct{}) {
	if r == nil || len(r.repos) == 0 {
		return
	}
	if len(r.readiness) != 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		if r.events != nil && wake != nil {
			wake = r.splitReadinessWake(ctx, readinessLeases, wake)
		}
		go r.runGitHubReadinessSweep(ctx, sweepLeases, r.clock.Now().Add(windowReadinessSweepInterval))
	}
	var passFailed bool
	pass := func(ctx context.Context) {
		err := r.Repair(ctx)
		if passFailed = err != nil; passFailed {
			r.logger.Error("dispatch: merge window reconcile", "error", err)
		}
	}
	refresh := func(ctx context.Context) {
		if err := r.Refresh(ctx); err != nil {
			r.logger.Error("dispatch: merge window refresh", "error", err)
		}
	}
	// due is the next tick; owed is the tick of a pass not yet served, the zero time for none.
	due := r.clock.Now()
	var owed time.Time
	retry := func() time.Time {
		if again := r.clock.Now().Add(duty.Jittered(windowWakeGap)); again.Before(due) {
			return again
		}
		return due
	}
	next := func() time.Time {
		if r.mergeableMore {
			return retry()
		}
		return due
	}
	duty.RunWoken(ctx, duty.WokenLoop{
		Wake:    wake,
		MinGap:  windowWakeGap,
		Clock:   r.clock,
		Waiting: r.waiting,
		Pass: func(ctx context.Context) time.Time {
			if now := r.clock.Now(); !now.Before(due) {
				owed = due
				for !due.After(now) {
					due = due.Add(WindowReconcileInterval)
				}
			}
			if !owed.IsZero() {
				if duty.Exclusive(ctx, r.logger, leases, windowReconcileLease, owed, WindowReconcileInterval, pass) {
					owed = time.Time{}
					if passFailed {
						return retry()
					}
					return next()
				}
				if served, err := duty.PeriodServed(ctx, r.pool, windowReconcileLease, owed, WindowReconcileInterval); err != nil || !served {
					if err != nil && ctx.Err() == nil {
						r.logger.Error("dispatch: merge window reconcile: read whether the period was served", "error", err)
					}
					return retry()
				}
				owed = time.Time{}
			}
			if duty.Exclusive(ctx, r.logger, leases, windowReconcileLease, time.Time{}, 0, refresh) {
				return next()
			}
			return retry()
		},
	})
}

// Refresh repairs ordinary mergeability, queue state and issue links. A separate
// readiness reader handles GitHub's review and required-check observations.
func (r *WindowReconcile) Refresh(ctx context.Context) error {
	if r == nil || len(r.repos) == 0 {
		return nil
	}
	ctx, cancel := r.clock.WithTimeout(githubrate.WithCaller(ctx, mergewindow.GitHubCaller), windowPassTimeout)
	defer cancel()
	var errs []error
	var cost windowPassCost
	if err := r.readBoundedStaleMergeability(ctx, &cost); err != nil {
		errs = append(errs, err)
	}
	for _, full := range r.repos {
		repo, err := settingRepo(full)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		var queueDue bool
		if err := r.pool.QueryRow(ctx, `
			select exists (select from pull_request_window_facts where repo = $1 and queue_request is not null)
				and not exists (select from pull_request_window_facts where repo = $1 and queue_retry_at > clock_timestamp())`,
			full).Scan(&queueDue); err != nil {
			errs = append(errs, fmt.Errorf("merge window refresh %s: %w", full, err))
			if ctx.Err() != nil {
				break
			}
			continue
		}
		errs = append(errs, r.refreshReads(cost.requests.Observe(ctx, repo.full), repo, queueDue, &cost)...)
		if ctx.Err() != nil {
			break
		}
	}
	r.logUnread(&cost)
	if requests := cost.requests.Counts(); len(requests) > 0 || cost.queries > 0 || cost.linkedHeadsRead > 0 {
		r.logger.Info("dispatch: merge window refresh", "failed", len(errs), "queries", cost.queries, "points", cost.points,
			"github_time", cost.github, "wait", cost.wait, "checks_unread", cost.checksUnread,
			"queue_entries_unread", cost.queueEntriesUnread, "heads_written", cost.headsWritten,
			"heads_repaired", cost.headsRepaired, "heads_read", cost.linkedHeadsRead, "missing_pull_aliases", cost.missingPullAliases,
			"requests", requests)
	}
	return errors.Join(errs...)
}

// refreshReads reads the queue when due, then outstanding issue links. A rate
// limit or a cancelled context ends this repository's reads.
func (r *WindowReconcile) refreshReads(ctx context.Context, repo windowRepo, queueDue bool, cost *windowPassCost) []error {
	var errs []error
	// failed keeps err, naming what failed to read, and answers whether it ends the reads.
	failed := func(what string, err error) bool {
		errs = append(errs, fmt.Errorf("merge window %s %s: %w", what, repo.full, err))
		_, limited := githubapp.AsRateLimit(err)
		return limited || ctx.Err() != nil
	}
	if queueDue {
		if _, err := r.readQueue(ctx, repo, cost); err != nil && failed("queue", err) {
			return errs
		}
	}
	if err := r.readLinkedHeads(ctx, repo, cost, false); err != nil {
		failed("linked pull requests", err)
	}
	return errs
}

// Pass reads each repository whole (sweep with complete): the merge window's harness and tests
// read through it, and Repair reads so where no event feed is set.
func (r *WindowReconcile) Pass(ctx context.Context) error {
	return r.sweep(ctx, true)
}

// repositoriesByAttempt orders repositories by their shared last first-turn time, with those
// never first in configuration order. The reconcile lease covers the read and attempt writes,
// so a later replica continues the rotation.
func (r *WindowReconcile) repositoriesByAttempt(ctx context.Context) ([]string, error) {
	rows, err := r.pool.Query(ctx, `
		select configured.repo
		from unnest($1::text[]) with ordinality as configured(repo, position)
		left join merge_window_reconcile_attempts attempts on attempts.repo = configured.repo
		order by attempts.first_at nulls first, configured.position`, r.repos)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// readRepository reads one repository, records the read in merge_window_repositories, and answers
// whether it read the repository whole. Both of its kinds read the merge queue (readQueue), which
// also answers the default branch and its head. The ordinary pass reads rules,
// issue links and CI settlement, and repairs only what the event stream left owed
// after the first complete list. A base move without an event forces a whole read.
// The ordinary read_at does not renew GitHub readiness coverage.
func (r *WindowReconcile) readRepository(ctx context.Context, full string, wantWhole bool, through *windowEventsThrough, cost *windowPassCost) (whole bool, err error) {
	stage := "repository setup"
	begin := r.clock.Now()
	defer func() {
		if err != nil {
			err = fmt.Errorf("%s: %w", stage, err)
		}
		message := "dispatch: merge window repository repair"
		if whole {
			message = "dispatch: merge window repository read"
		}
		r.logger.Info(message, "repo", full, "complete", err == nil, "stage", stage, "error", err, "wall", r.clock.Now().Sub(begin))
	}()
	whole = wantWhole
	repo, err := settingRepo(full)
	if err != nil {
		return whole, err
	}
	// Count the Attributor's reads and token requests under the setting's spelling.
	ctx = cost.requests.Observe(ctx, repo.full)
	var prior string
	var unknownBase *string
	var unknownReads int64
	var baseMoved bool
	if err := r.pool.QueryRow(ctx, `
		select base_sha, coalesce(base_moved_at >= complete_read_at, complete_read_at is null),
			mergeable_unknown_base, mergeable_unknown_reads
		from merge_window_repositories where repo = $1`, full).Scan(&prior, &baseMoved, &unknownBase, &unknownReads); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return whole, err
	}
	stage = "queue"
	queue, err := r.readQueue(ctx, repo, cost)
	if err != nil {
		return whole, err
	}
	if repo, err = repo.spelledAs(queue.nameWithOwner); err != nil {
		return whole, err
	}
	// A base that moved with no push event the window applied (a lost push) leaves each mergeable
	// answer the old base's: the read is a complete read, as a push event's base move owes
	// (windowColdStartOwed).
	if prior != "" && queue.base != prior {
		whole, baseMoved = true, true
	}
	// The run of complete reads an unknown mergeable answer owes counts for the base it was owed at
	// (mergeable_unknown_base): a read at the same base goes on counting it, and a base move begins
	// a run of its own.
	retrying := unknownReads > 0 && unknownBase != nil && *unknownBase == queue.base
	stage = "branch rules"
	rules, err := r.readRules(ctx, repo, queue.branch)
	if err != nil {
		return whole, err
	}
	// Read previously owed attributions before a new head repair can discover an incomplete one.
	stage = "linked heads"
	if err := r.readLinkedHeads(ctx, repo, cost, true); err != nil {
		return whole, err
	}
	owedRead := true
	if whole {
		if stage, err = r.completePullRequests(ctx, repo, cost); err != nil {
			return whole, err
		}
	} else {
		stage = "repairs"
		if owedRead, err = r.repairPullRequests(ctx, repo, cost); err != nil {
			return whole, err
		}
	}
	complete := whole
	// The checks of a head that is no open pull request's head are kept only as long as a late
	// push could still make it one, and a debt of a pull request no longer open owes nothing.
	stage = "prune checks"
	if _, err := r.pool.Exec(ctx, `
		delete from pull_request_window_checks c
		where c.repo = $1 and c.updated_at < $2::timestamptz - $3::interval
			and not exists (select 1 from pull_request_heads h
				where lower(h.repo) = lower(c.repo) and h.number = c.number and h.head_sha = c.head_sha and h.state = 'open')`,
		full, queue.started, windowReplayHorizon); err != nil {
		return whole, err
	}
	if _, err := r.pool.Exec(ctx, `
		delete from merge_window_repairs d where d.repo = $1
			and exists (select from pull_request_heads h where lower(h.repo) = lower(d.repo) and h.number = d.number and h.state <> 'open')`,
		full); err != nil {
		return whole, err
	}
	// A complete read soon after a base move finds GitHub still computing the merges: it records
	// UNKNOWN, which keeps no answer, so the repository owes another complete read, up to
	// windowUnknownReads more at that base (windowColdStartOwed). One measurement on agent-infra:
	// 87 of 100 open pull requests read UNKNOWN 12 s after a push to main, none 78 s after it. Only
	// a read that follows a base move, or one that goes on the run of that base, owes another: a
	// pull request GitHub answers for at no base move is one the reads cannot help. And only a pull
	// request this read answered with no answer at its head counts (its mergeable_read_at, which
	// every read of a pull request stamps with its own start, at or after the queue read's start): a
	// pull request the list records nothing of, unapproved outside WithEveryPullRequest or pushed
	// since, is no answer another complete read would bring.
	unknown := false
	if complete && (baseMoved || retrying) {
		stage = "unanswered mergeability"
		if err := r.pool.QueryRow(ctx, `
			select exists (select from pull_request_heads h
				join pull_request_window_facts f on f.repo = $1 and f.number = h.number
				where lower(h.repo) = lower($1) and h.state = 'open' and f.head_sha = h.head_sha
					and f.mergeable_read_at >= $2
					and f.mergeable_head is distinct from f.head_sha and f.conflicting_head is distinct from f.head_sha)`,
			full, queue.started).Scan(&unknown); err != nil {
			return whole, err
		}
	}
	var readAt *time.Time
	switch {
	case complete:
		readAt = &queue.started
	case owedRead && r.caughtUp(ctx, through):
		readAt = &through.at
	}
	apps := rules.checkApps
	if apps == nil {
		apps = map[string][]int64{}
	}
	reviews := rules.reviews
	stage = "record repository"
	_, err = r.pool.Exec(ctx, `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at, required_check_apps, merge_queue,
			required_approving_review_count, require_code_owner_review, require_last_push_approval, required_review_thread_resolution,
			required_reviewers, reviews_read, complete_read_at)
		values ($1, $2, $3, $4, coalesce($5, $15::timestamptz), $7::jsonb, $8, $9, $10, $11, $12, $13, true, case when $14 then $15::timestamptz end)
		on conflict (repo) do update set default_branch = excluded.default_branch,
			base_sha = case when merge_window_repositories.base_sha = $6 or merge_window_repositories.default_branch <> excluded.default_branch
				then excluded.base_sha else merge_window_repositories.base_sha end,
			required_checks = excluded.required_checks, read_at = coalesce($5::timestamptz, merge_window_repositories.read_at),
			required_check_apps = excluded.required_check_apps, merge_queue = excluded.merge_queue,
			required_approving_review_count = excluded.required_approving_review_count,
			require_code_owner_review = excluded.require_code_owner_review,
			require_last_push_approval = excluded.require_last_push_approval,
			required_review_thread_resolution = excluded.required_review_thread_resolution,
			required_reviewers = excluded.required_reviewers, reviews_read = true,
			complete_read_at = coalesce(excluded.complete_read_at, merge_window_repositories.complete_read_at),
			repair_passes = case when $14 then 0 else merge_window_repositories.repair_passes + 1 end,
			mergeable_unknown_reads = case when not $14 then merge_window_repositories.mergeable_unknown_reads
				when not $16 then 0
				when merge_window_repositories.mergeable_unknown_base is not distinct from $3 then merge_window_repositories.mergeable_unknown_reads + 1
				else 1 end,
			mergeable_unknown_base = case when not $14 then merge_window_repositories.mergeable_unknown_base when $16 then $3 end`,
		full, queue.branch, queue.base, rules.required, readAt, prior, apps, rules.mergeQueue,
		reviews.Approvals, reviews.CodeOwners, reviews.LastPushApproval, reviews.ThreadResolution, reviews.RequiredReviewers,
		complete, queue.started, unknown)
	return whole, err
}

// completePullRequests is a complete read's read of repo's pull requests: GitHub's list of open
// pull requests (readOpen), then each retained one the list did not record (readRetained). It
// answers the stage that failed with its error. A list that went on past a pull request whose read
// failed still reads the retained pull requests, so one that fails on every pass keeps none of
// them unread; the repository's read still fails, and read_at stays at its last complete read. A
// rate limit, the end of ctx, or a list that answered no numbers stops it at the list.
func (r *WindowReconcile) completePullRequests(ctx context.Context, repo windowRepo, cost *windowPassCost) (string, error) {
	stage := "open pull requests"
	seen, err := r.readOpen(ctx, repo, cost)
	if ctx.Err() != nil {
		if err == nil {
			err = ctx.Err()
		}
		return stage, err
	}
	if _, limited := githubapp.AsRateLimit(err); seen == nil || limited {
		return stage, err
	}
	retainedErr := r.readRetained(ctx, repo, seen, cost)
	if err == nil && retainedErr != nil {
		return "retained pull requests", retainedErr
	}
	if err != nil {
		if retainedErr != nil {
			retainedErr = fmt.Errorf("retained pull requests: %w", retainedErr)
		}
		return stage, errors.Join(err, retainedErr)
	}
	return stage, nil
}

// windowGraphQLError is one entry of a GraphQL answer's errors.
type windowGraphQLError struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Path    []any  `json:"path"`
}

// query sends one GraphQL query for repo, decodes its data into dest, and waits its share of
// the minute (githubapp.GraphQLWait) after it, a refused query too: the query's time and the wait
// are the reconcile's clock's. It answers when the read began on the database's clock, which
// fences the writes made from it. A refusal GitHub answers at a status other than 200 is the
// client's error for it, a rate limit's included. An error GitHub returns beside the data refuses
// the whole read unless it names one pull request's part of it (acceptWindowErrors).
func (r *WindowReconcile) query(ctx context.Context, repo windowRepo, query string, vars map[string]any, dest any, cost *windowPassCost) (time.Time, error) {
	token, err := r.github.RepositoryToken(ctx, repo.owner, repo.name)
	if err != nil {
		if ctx.Err() != nil {
			err = fmt.Errorf("installation token before POST /graphql: %w", err)
		}
		return time.Time{}, err
	}
	started, err := r.windowClock(ctx)
	if err != nil {
		return time.Time{}, err
	}
	begin := r.clock.Now()
	body, status, header, err := r.github.GraphQL(ctx, token, query, vars)
	elapsed := r.clock.Now().Sub(begin)
	share := cmp.Or(cost.queryShare, r.share)
	wait := githubapp.GraphQLWait(elapsed, share)
	cost.queries++
	cost.github += elapsed
	cost.wait += wait
	// GitHub's received charge is evidence even when the data is refused or
	// the following pacing sleep is canceled. Never substitute query counts.
	if points, priced := githubrate.GraphQLCost(body); priced {
		cost.points += points
	}
	if waitErr := r.clock.Sleep(ctx, wait); waitErr != nil {
		waitErr = fmt.Errorf("pacing after POST /graphql: %w", waitErr)
		if err != nil {
			return started, errors.Join(fmt.Errorf("POST /graphql: %w", err), waitErr)
		}
		return started, waitErr
	}
	if err != nil {
		return started, fmt.Errorf("POST /graphql: %w", err)
	}
	if err := githubapp.CheckResponse(status, header, body); err != nil {
		return started, fmt.Errorf("window GraphQL: %w", err)
	}
	var result struct {
		Data   json.RawMessage      `json:"data"`
		Errors []windowGraphQLError `json:"errors"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return started, fmt.Errorf("window GraphQL: %w", err)
	}
	if len(result.Data) == 0 || string(result.Data) == "null" {
		if len(result.Errors) > 0 {
			return started, windowGraphQLRefusal(result.Errors[0])
		}
		return started, errors.New("window GraphQL returned no data")
	}
	if err := json.Unmarshal(result.Data, dest); err != nil {
		return started, fmt.Errorf("window GraphQL: %w", err)
	}
	return started, acceptWindowErrors(dest, result.Errors)
}

func windowGraphQLRefusal(e windowGraphQLError) error {
	return fmt.Errorf("window GraphQL %s: %s", e.Type, e.Message)
}

// answer is e as the cause of a fact it left unread names it.
func (e windowGraphQLError) answer() string {
	return fmt.Sprintf("GitHub answered %s: %s", e.Type, e.Message)
}

// windowClock is the database's clock now: the clock every event write stamps updated_at on,
// so a fence compares two readings of one clock.
func (r *WindowReconcile) windowClock(ctx context.Context) (time.Time, error) {
	var now time.Time
	err := r.pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now)
	return now, err
}

// windowRulesRead is a read of a repository's rules on branch: the names they require, the Apps
// each required status check is pinned to, whether a merge_queue rule applies, and what their
// pull_request rules require of reviews (githubapp.BranchRuleResult).
type windowRulesRead struct {
	branch, scope, etag string
	required            []string
	checkApps           map[string][]int64
	mergeQueue          bool
	reviews             mergewindow.ReviewRules
}

// readRules reads the default branch's rules, at most windowRulePages pages, and answers the
// names they require, each required_status_checks context and each code_scanning rule's tools,
// with the Apps each context is pinned to, whether a merge_queue rule applies and what the
// pull_request rules require of reviews. A rate limit comes back as the client's
// *githubapp.RateLimitError, which ends the repository's read (Pass).
func (r *WindowReconcile) readRules(ctx context.Context, repo windowRepo, branch string) (windowRulesRead, error) {
	token, err := r.github.RepositoryToken(ctx, repo.owner, repo.name)
	if err != nil {
		return windowRulesRead{}, err
	}
	scope := r.github.TokenScope(token)
	r.rulesMu.Lock()
	cached := r.rulesCache[repo.full]
	r.rulesMu.Unlock()
	if scope == "" || scope != cached.scope || branch != cached.branch {
		cached = windowRulesRead{}
	}
	result, err := r.github.BranchRuleChecks(ctx, token, repo.owner, repo.name, branch, windowRulePages, cached.etag, func() {
		r.rulesMu.Lock()
		delete(r.rulesCache, repo.full)
		r.rulesMu.Unlock()
	})
	if err != nil {
		return windowRulesRead{}, err
	}
	if result.NotModified {
		return cached, nil
	}
	read := windowRulesRead{branch: branch, scope: scope, etag: result.ETag, required: result.Required, checkApps: result.CheckApps,
		mergeQueue: result.MergeQueue, reviews: mergewindow.ReviewRules(result.Reviews)}
	r.rulesMu.Lock()
	if scope != "" && result.ETag != "" {
		if r.rulesCache == nil {
			r.rulesCache = make(map[string]windowRulesRead, len(r.repos))
		}
		r.rulesCache[repo.full] = read
	} else {
		delete(r.rulesCache, repo.full)
	}
	r.rulesMu.Unlock()
	return read, nil
}

// windowCorePullSelection is the ordinary shallow census and head repair input.
const windowCorePullSelection = `number state updatedAt headRefOid headRefName baseRefName isCrossRepository isDraft mergeable reviewDecision stack{number baseRefName}`

type windowPage struct {
	HasNextPage bool   `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}

type windowStack struct {
	Number  int    `json:"number"`
	BaseRef string `json:"baseRefName"`
}

// windowGitHubPull carries the fields shared by the shallow census, head
// repair and the readiness collector. A refused stack is distinct from no stack.
type windowGitHubPull struct {
	Number         int             `json:"number"`
	State          string          `json:"state"`
	UpdatedAt      *time.Time      `json:"updatedAt"`
	Head           string          `json:"headRefOid"`
	HeadRef        string          `json:"headRefName"`
	BaseRef        string          `json:"baseRefName"`
	Cross          *bool           `json:"isCrossRepository"`
	Draft          bool            `json:"isDraft"`
	Mergeable      string          `json:"mergeable"`
	ReviewDecision json.RawMessage `json:"reviewDecision"`
	ReadinessBase  *struct {
		Target windowReadinessOID `json:"target"`
	} `json:"baseRef"`
	ReadinessHead  json.RawMessage       `json:"readinessHead"`
	ReadinessMerge *windowReadinessMerge `json:"potentialMergeCommit"`
	Stack          *windowStack          `json:"stack"`
	StackUnread    bool                  `json:"-"`
	Causes         map[string]string     `json:"-"`
	Refused        string                `json:"-"`
}

// leave records cause as the answer that left fact of p unread.
func (p *windowGitHubPull) leave(fact, cause string) {
	if p.Causes == nil {
		p.Causes = map[string]string{}
	}
	p.Causes[fact] = cause
}

type windowOpenRead struct {
	Repository *struct {
		NameWithOwner string `json:"nameWithOwner"`
		PullRequests  *struct {
			PageInfo windowPage         `json:"pageInfo"`
			Nodes    []windowGitHubPull `json:"nodes"`
		} `json:"pullRequests"`
	} `json:"repository"`
}

// windowDirectRead is a direct read's answer: the repository's name as GitHub spells it, and each
// aliased pull request, nil where GitHub answered null, with GitHub's answer for it in refusals,
// and the error of each pull request GitHub refused a part of in failures (acceptWindowErrors).
type windowDirectRead struct {
	Repository *windowDirectRepository `json:"repository"`
}

type windowDirectRepository struct {
	NameWithOwner string
	Pulls         map[string]*windowGitHubPull
	refusals      map[string]string
	failures      map[string]error
}

// UnmarshalJSON reads the repository's nameWithOwner and every other field as an aliased pull
// request.
func (d *windowDirectRepository) UnmarshalJSON(raw []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	d.Pulls = make(map[string]*windowGitHubPull, len(fields))
	for key, field := range fields {
		if key == "nameWithOwner" {
			if err := json.Unmarshal(field, &d.NameWithOwner); err != nil {
				return err
			}
			continue
		}
		var pull *windowGitHubPull
		if err := json.Unmarshal(field, &pull); err != nil {
			return err
		}
		d.Pulls[key] = pull
	}
	return nil
}

// readOpen reads every page of GitHub's list of the repository's open pull requests, 100 a page,
// the most GitHub answers on one page. It leaves individual refusals unread and
// continues processing the other subjects. The retained read retries fenced
// possible holders. Neither list nor retained read asks for check rollups.
func (r *WindowReconcile) readOpen(ctx context.Context, repo windowRepo, cost *windowPassCost) (seen map[int]bool, err error) {
	query := `query($owner:String!,$name:String!,$cursor:String){repository(owner:$owner,name:$name){nameWithOwner pullRequests(states:OPEN,first:100,after:$cursor){pageInfo{hasNextPage endCursor} nodes{` + windowCorePullSelection + `}}}rateLimit{cost}}`
	seen = map[int]bool{}
	every := slices.Contains(r.every, repo.full)
	// failed holds the error of each pull request whose read failed and that the list went on past.
	var failed []error
	defer func() {
		if len(failed) > 0 {
			err = errors.Join(append(failed, err)...)
		}
	}()
	var cursor *string
	for {
		var data windowOpenRead
		started, err := r.query(ctx, repo, query,
			map[string]any{"owner": repo.owner, "name": repo.name, "cursor": cursor}, &data, cost)
		if err != nil {
			return nil, err
		}
		cost.openPages++
		if data.Repository == nil || data.Repository.PullRequests == nil {
			return nil, errors.New("the open pull request list answered no repository")
		}
		answered, err := repo.spelledAs(data.Repository.NameWithOwner)
		if err != nil {
			return nil, err
		}
		pulls := data.Repository.PullRequests
		for _, pull := range pulls.Nodes {
			if pull.Refused != "" {
				if pull.Number <= 0 {
					failed = append(failed, fmt.Errorf("the list's read of a pull request: %s", pull.Refused))
					continue
				}
				failed = append(failed, fmt.Errorf("the list's read of #%d: %s", pull.Number, pull.Refused))
				seen[pull.Number] = true
				marked, err := r.markUnread(ctx, answered, pull.Number, started, pull.Refused, mergewindow.UnreadState)
				if err != nil {
					failed = append(failed, err)
				} else if marked {
					cost.leftUnread(answered.full, pull.Number, pull.Refused, mergewindow.UnreadState)
				}
				continue
			}
			if pull.Number <= 0 {
				return nil, errors.New("the open pull request list returned a node that is no pull request")
			}
			if review := windowReadinessReview(pull.ReviewDecision); !every &&
				(review == "CHANGES_REQUESTED" || review == "REVIEW_REQUIRED") {
				continue
			}
			wrote, err := r.readPull(ctx, answered, pull, started, cost)
			if !wrote && err == nil {
				// An event fenced the write. The retained read may have a newer answer.
				continue
			}
			seen[pull.Number] = true
			if err == nil {
				continue
			}
			if _, limited := githubapp.AsRateLimit(err); limited || ctx.Err() != nil {
				return seen, err
			}
			failed = append(failed, err)
		}
		if !pulls.PageInfo.HasNextPage {
			return seen, nil
		}
		if cursor, err = nextWindowCursor(cursor, pulls.PageInfo); err != nil {
			return nil, err
		}
	}
}

// readRetained directly reads possible holders and queue entries the list did not
// record. The Legion route also reads open head rows the list did not answer.
func (r *WindowReconcile) readRetained(ctx context.Context, repo windowRepo, seen map[int]bool, cost *windowPassCost) error {
	statement := `select number from pull_request_window_facts where repo=$1 and
		(queued or $2 = any(unread) or
			(closed_head is distinct from head_sha and github_readiness->>'review' in ('APPROVED','NONE')))`
	if slices.Contains(r.every, repo.full) {
		statement += windowRetainedOpenArm
	}
	rows, err := r.pool.Query(ctx, statement+windowRetainedTail, repo.full, mergewindow.UnreadQueue)
	if err != nil {
		return err
	}
	retained, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return err
	}
	return r.readDirect(ctx, repo, slices.DeleteFunc(retained, func(n int) bool { return seen[n] }), cost)
}

const windowRetainedTail = `
		except select number from pull_request_heads where lower(repo) = lower($1) and state <> 'open'
		order by number`

// The Legion route publishes on every non-draft open head.
const windowRetainedOpenArm = `
		union select number from pull_request_heads where lower(repo) = lower($1) and state = 'open'`

// readDirect records ordinary state in batches of 20. A refused aliased subject
// leaves its state unread without treating other responses as failures.
func (r *WindowReconcile) readDirect(ctx context.Context, repo windowRepo, numbers []int, cost *windowPassCost) error {
	const perQuery = 20
	var failed []error
	for start := 0; start < len(numbers); start += perQuery {
		batch := numbers[start:min(start+perQuery, len(numbers))]
		vars := map[string]any{"owner": repo.owner, "name": repo.name}
		var declared, fields strings.Builder
		for i, number := range batch {
			fmt.Fprintf(&declared, ",$n%d:Int!", i)
			fmt.Fprintf(&fields, " p%d:pullRequest(number:$n%d){%s}", i, i, windowCorePullSelection)
			vars["n"+strconv.Itoa(i)] = number
		}
		var data windowDirectRead
		started, err := r.query(ctx, repo, `query($owner:String!,$name:String!`+declared.String()+`){repository(owner:$owner,name:$name){nameWithOwner`+fields.String()+`}rateLimit{cost}}`, vars, &data, cost)
		var answered windowRepo
		switch {
		case err != nil:
			if ctx.Err() != nil {
				err = fmt.Errorf("read pull requests %v: %w", batch, err)
			}
		case data.Repository == nil:
			err = errors.New("the direct read answered no repository")
		default:
			answered, err = repo.spelledAs(data.Repository.NameWithOwner)
		}
		if err != nil {
			if _, limited := githubapp.AsRateLimit(err); limited || ctx.Err() != nil {
				return errors.Join(append(failed, err)...)
			}
			failed = append(failed, err)
			continue
		}
		for i, number := range batch {
			alias := "p" + strconv.Itoa(i)
			pull := data.Repository.Pulls[alias]
			if pull == nil {
				if failure := data.Repository.failures[alias]; failure != nil {
					failed = append(failed, fmt.Errorf("the direct read of #%d: %w", number, failure))
				}
				cause := cmp.Or(data.Repository.refusals[alias], "GitHub answered no pull request")
				marked, err := r.markUnread(ctx, repo, number, started, cause, mergewindow.UnreadState)
				if err != nil {
					return errors.Join(append(failed, err)...)
				}
				if marked {
					cost.leftUnread(repo.full, number, cause, mergewindow.UnreadState)
				}
				continue
			}
			if pull.Number != number {
				err := fmt.Errorf("the direct read of #%d answered #%d", number, pull.Number)
				return errors.Join(append(failed, err)...)
			}
			if _, err := r.readPull(ctx, answered, *pull, started, cost); err != nil {
				failed = append(failed, err)
				if _, limited := githubapp.AsRateLimit(err); limited || ctx.Err() != nil {
					return errors.Join(failed...)
				}
			}
		}
	}
	return errors.Join(failed...)
}

// readPull records ordinary head and stack facts and keeps the settlement for
// direct issue checks. It does not collect eligibility votes.
func (r *WindowReconcile) readPull(ctx context.Context, repo windowRepo, p windowGitHubPull, started time.Time, cost *windowPassCost) (bool, error) {
	open := p.State == "" || strings.EqualFold(p.State, "OPEN")
	// A stack without its number or trunk is no answer about the stack.
	if p.Stack != nil && (p.Stack.Number <= 0 || p.Stack.BaseRef == "") {
		p.Stack, p.StackUnread = nil, true
		p.leave(mergewindow.UnreadStack, "GitHub answered a stack with no number or trunk")
	}
	wrote, err := r.writePull(ctx, repo, p, open, started)
	if open && wrote {
		for fact, cause := range p.Causes {
			cost.leftUnread(repo.full, p.Number, cause, fact)
		}
	}
	if err != nil {
		return wrote, err
	}
	if err := r.headRow(ctx, repo, p, open, wrote, cost); err != nil || !open {
		return wrote, err
	}
	review := windowReadinessReview(p.ReviewDecision)
	if wrote && (review == "APPROVED" || review == "NONE") {
		return true, r.readChecks(ctx, repo, p.Number, p.Head, cost)
	}
	return wrote, nil
}

// writePull records facts read at started if no newer event reached the row.
func (r *WindowReconcile) writePull(ctx context.Context, repo windowRepo, p windowGitHubPull, open bool, started time.Time) (wrote bool, err error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	inserted, err := tx.Exec(ctx, `
		insert into pull_request_window_facts (repo, number, head_sha) values ($1, $2, $3)
		on conflict do nothing`, repo.full, p.Number, p.Head)
	if err != nil {
		return false, err
	}
	// A row this read inserted is its own; an existing one must predate the read.
	var older, queueBaseChanged, headApart bool
	if err := tx.QueryRow(ctx, `
		select updated_at < $3,
			(queued or queue_request is not null) and stack_base <> '' and stack_base <> $4,
			not exists (select from pull_request_heads h
				where lower(h.repo) = lower($1) and h.number = $2 and h.state = 'open' and h.head_sha = $5)
		from pull_request_window_facts where repo = $1 and number = $2 for update`,
		repo.full, p.Number, started, p.BaseRef, p.Head).Scan(&older, &queueBaseChanged, &headApart); err != nil {
		return false, err
	}
	if !older && inserted.RowsAffected() == 0 {
		return false, tx.Commit(ctx)
	}
	var number *int
	var trunk *string
	if p.Stack != nil {
		number, trunk = &p.Stack.Number, &p.Stack.BaseRef
	}
	// An unread stack is not the absence of a stack. Only the queue read changes membership.
	keepStack := !open || p.StackUnread
	// The base can be read even when GitHub refuses the stack field.
	refreshQueue := queueBaseChanged && open && p.BaseRef != ""
	add, clear := windowNames(), windowNames()
	if !open || !headApart {
		clear = append(clear, mergewindow.UnreadState)
	}
	if open && p.StackUnread {
		add = append(add, mergewindow.UnreadStack)
	} else if open {
		clear = append(clear, mergewindow.UnreadStack)
	}
	causes := map[string]string{}
	for _, fact := range add {
		if cause := p.Causes[fact]; cause != "" {
			causes[fact] = windowStoredCause(cause)
		}
	}
	if _, err := tx.Exec(ctx, `
		with stamp as materialized (select clock_timestamp() as written_at)
		update pull_request_window_facts
		set head_sha = $3, draft = $4, updated_at = stamp.written_at,
			event_at = greatest(event_at, $5),
			changed_files = case when head_sha = $3 then changed_files end,
			additions = case when head_sha = $3 then additions end,
			deletions = case when head_sha = $3 then deletions end,
			stack_head = case when $6 then stack_head else $3 end,
			stack_base = case when $6 then stack_base else $7 end,
			stack_number = case when $6 then stack_number else $8 end,
			stack_base_ref = case when $6 then stack_base_ref else $9 end,
			queue_request = case when $13 then nextval('merge_window_queue_requests') else queue_request end,
			cross_repository = coalesce($10, cross_repository),
			closed_head = case when $14 then null else $3 end,
			`+unreadSet("$11", "$12", "$15")+`
		from stamp where repo = $1 and number = $2`,
		repo.full, p.Number, p.Head, p.Draft, p.UpdatedAt, keepStack, p.BaseRef, number, trunk, p.Cross, add, clear, refreshQueue, open,
		causes); err != nil {
		return false, err
	}
	if err := writeWindowMergeableRead(ctx, tx, repo.full, p.Number, p.Head, p.BaseRef, p.Mergeable, started); err != nil {
		return false, err
	}
	// A refresh may have checked for queue work before it saw the new base.
	if refreshQueue {
		if _, err := tx.Exec(ctx, `select pg_notify($1, $2)`, MergeWindowRefreshChannel, repo.full); err != nil {
			return false, err
		}
	}
	return true, tx.Commit(ctx)
}

// headRow writes the head row of an open pull request the read returned and no open head row
// holds, and repairs an open row whose head, head branch or base branch this read disagrees
// with, or whose pull request this read found closed or merged, all through the App, as the
// delivery reconcile writes one (Attributor.RefreshPullRequestHead), stamped with the reconcile's
// clock's moment and its page reads waiting between their tries on that clock
// (refreshPullRequestHead). ReadWindow starts from the
// open head rows, so a pull request whose events never wrote one (a rate limit during its
// attribution, a delivery the listener lost) would otherwise be no subject and no holder; one
// whose push or retarget no event carried would be judged at the head and the base its last event
// left, since this pass moves the window's own facts (writePull) and no read of GitHub moves that
// row; and one whose close or merge no event carried would stay a layer that a chain stacked on
// its branch steps onto, though it can land nothing. The first two apart leave the pull request's
// state unread (ApprovalReadiness) and every pull request it would hold Not judged; the third
// lands the chain above it through it, where a chain that reaches no open pull request is broken.
// No later pass mends any of them: an open row a read has reached is none the delivery
// reconcile reads again (ListStalePullRequestHeads).
//
// The repair is a read of the pull request, never this read's own fields: the row carries the
// attribution inputs the window's GraphQL selection does not read (the pull request's title,
// body and URL, from which its issue comes), and its merge (the merge commit and time), and only
// that read answers the head, the state and them together. A pull request no longer open with no
// open row gets no row: the window reads none such.
//
// Three disagreements wait for another read, so that no pass reads GitHub twice for one row:
//
//   - one this read did not write (wrote false), which an event newer than the read fenced off
//     (writePull): the row holds what that event carried, and this read is the older observation
//     of the two;
//   - a pull request with a pending attribution read (pull_request_link_reads).
//     The pass already tried due attribution reads before this repair.
//     The window treats the rank as unread while a read remains pending
//     (WindowPullRequest.LinkReadOwed);
//   - one of an open pull request where the read carries no head, head branch or base to
//     disagree with, which is an answer GitHub refused a part of (acceptWindowErrors), not an
//     answer about the row.
//
// A rate limit ends the repository's read (Pass). Any other failure of the repair of an open pull
// request's row, while the row and the facts this read wrote hold different heads, marks the
// state unread with that failure as its reason, and that pull request's next read writes its
// facts with the state and its reason as they are (writePull), so the reason stands until a repair
// succeeds or the head row agrees with a read, either of which takes the state and its reason
// from unread; the same failure on a later pass writes nothing. Any other failure is logged. The
// next pass tries an open pull request again, since the list or the direct read returns it again.
// Outside a repository WithEveryPullRequest names, a pull request this read answered closed or
// merged is not read again: its reviews went with this read. So a read that leaves its open row as
// it is (refused, a 404, a server error) or writes it open stays as it is until an event, and the
// window holds this read's own answer instead (closed_head, writePull), which keeps the pull
// request out of every chain. In a repository WithEveryPullRequest names, the open row brings the
// pull request back to the next pass's direct read (readRetained), which tries the repair again. A
// read that answers a head other than this read's leaves the row and the facts apart, which the
// window reads as a state it has not read whole, never as a verdict.
//
// In a repository whose merge bot reads claims (Attributor.WithMergeBotClaims, the same list the
// read that stores a claim reads), a row whose claim is not current at this read's update time is
// read again, and a failed repair owes the window a retry of the claim (windowClaimRetryOwed) only
// where the stored open row still disagrees with this read when the failure is written: a claim an
// event published while the read was in flight owes nothing.
func (r *WindowReconcile) headRow(ctx context.Context, repo windowRepo, p windowGitHubPull, open, wrote bool, cost *windowPassCost) error {
	var differs, linkOwed bool
	needsClaim := open && r.attributor.readsMergeBotClaims(repo.full)
	err := r.pool.QueryRow(ctx, `
		select `+windowHeadDisagrees+`,
			exists (select from pull_request_link_reads l where l.repo = lower($1) and l.number = $2)
		from pull_request_heads h
		where lower(h.repo) = lower($1) and h.number = $2 and h.state = 'open'
		limit 1`, repo.full, p.Number, p.Head, p.HeadRef, p.BaseRef, needsClaim, p.UpdatedAt).Scan(&differs, &linkOwed)
	// An open row is stored: past the switch below, this read disagrees with it, so the read of
	// the pull request that follows repairs it rather than writing the pull request's first row.
	stored := err == nil
	switch {
	case errors.Is(err, pgx.ErrNoRows): // No open row holds the pull request.
		if !open {
			return nil
		}
	case err != nil:
		return err
	case !wrote || linkOwed:
		return nil
	case open && (!differs || p.Head == "" || p.HeadRef == "" || p.BaseRef == ""):
		return nil
	}
	started, err := r.windowClock(ctx)
	if err != nil {
		return err
	}
	read, err := r.attributor.freshPullRequestHead(ctx, r.clock, r.pool, r.github, r.broker, nil, repo.gitHubName(), p.Number, r.clock.Now(), false)
	failure := errors.Join(err, read.refusal)
	if failure != nil {
		marked := false
		if open {
			cause := fmt.Sprintf("the read of its head row failed: %v", failure)
			writeCtx, cancel := r.clock.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			if needsClaim {
				if _, claimErr := r.pool.Exec(writeCtx, windowClaimRetryOwed, repo.full, p.Number, p.Head, p.HeadRef,
					p.BaseRef, needsClaim, p.UpdatedAt, windowLinkRetryAfter, mergewindow.MergeWindowChannel); claimErr != nil {
					return errors.Join(failure, claimErr)
				}
			}
			markErr := r.pool.QueryRow(writeCtx, `
				with apart as (
					select f.repo, f.number from pull_request_window_facts f
					where f.repo = $1 and f.number = $2 and f.head_sha = $3 and f.updated_at < $4
						and not exists (
							select from pull_request_heads h where lower(h.repo) = lower(f.repo)
								and h.number = f.number and h.state = 'open' and h.head_sha = f.head_sha)
				), marked as (
					update pull_request_window_facts f set `+unreadSetOf("f.", "$5", "'{}'", "$6")+`
					from apart where f.repo = apart.repo and f.number = apart.number
						and (not ($7 = any(f.unread)) or f.unread_causes->>$7 is distinct from $8)
				)
				select exists (select from apart)`,
				repo.full, p.Number, p.Head, started, windowNames(mergewindow.UnreadState), windowCauses(cause, mergewindow.UnreadState),
				mergewindow.UnreadState, windowStoredCause(cause)).Scan(&marked)
			if markErr != nil {
				return errors.Join(err, markErr)
			}
			if marked {
				cost.leftUnread(repo.full, p.Number, cause, mergewindow.UnreadState)
			}
		}
		if _, limited := githubapp.AsRateLimit(err); limited {
			return err
		}
		if marked {
			return nil
		}
		message := "dispatch: merge window reconcile: write the head row of a pull request no event reached"
		if stored {
			message = "dispatch: merge window reconcile: repair the head row of a pull request an event left behind"
		}
		r.logger.Warn(message, "repo", repo.full, "number", p.Number, "error", failure)
		return nil
	}
	if stored {
		cost.headsRepaired++
	} else {
		cost.headsWritten++
	}
	if open {
		if err := r.answerState(ctx, repo, p.Number); err != nil {
			return err
		}
		// The facts write can wake the window before the canonical head is readable.
		// Wake it again only if the head row now agrees. A refused read can stamp a row
		// without changing it.
		_, err = r.pool.Exec(ctx, `
			select pg_notify($6, ''), (
				select pg_notify($7, lower($1)) from pull_request_link_reads
				where repo = lower($1) and number = $2 and due_at <= clock_timestamp()
			) where exists (
				select from pull_request_heads
				where lower(repo) = lower($1) and number = $2 and state = 'open'
				and head_sha = $3 and head_ref = $4 and base_ref = $5)`,
			repo.full, p.Number, p.Head, p.HeadRef, p.BaseRef, mergewindow.MergeWindowChannel, MergeWindowRefreshChannel)
	}
	return err
}

// windowHeadDisagrees is whether the open head row h disagrees with a list read of it ($3 head,
// $4 head branch, $5 base): where $6, a repository whose merge bot reads claims, also where its
// claim is not current at the read's update time $7.
const windowHeadDisagrees = `h.head_sha <> $3 or h.head_ref <> $4 or h.base_ref <> $5
			or ($6 and merge_bot_claimed_issue(h, $7::timestamptz) is null)`

// windowClaimRetryOwed owes the window a retry ($8 ahead) of pull request $2 of $1 after a failed
// repair of its head row (headRow), only where its open row still disagrees with the list read
// (windowHeadDisagrees) as the statement reads it, and notifies $9. It keeps the due time of a read
// already owed, as incompleteWindowAttribution does.
const windowClaimRetryOwed = `
	with owed as (
		insert into pull_request_link_reads (repo, number, generation, due_at)
		select lower($1), $2, nextval('pull_request_link_read_generations'), clock_timestamp() + $8::interval
		where exists (
			select from pull_request_heads h
			where lower(h.repo) = lower($1) and h.number = $2 and h.state = 'open' and (` + windowHeadDisagrees + `))
		on conflict (repo, number) do update set generation = excluded.generation
		returning repo
	)
	select pg_notify($9, '') from owed`

// answerState takes the state of #number's facts, and its reason, from unread, where a read of
// it wrote its facts and a repair of its open head row succeeded since: no failed repair keeps the
// state unread then (writePull leaves the state to headRow while no open head row holds the read's
// head). It leaves updated_at as it is: the write is no read of the pull request.
func (r *WindowReconcile) answerState(ctx context.Context, repo windowRepo, number int) error {
	_, err := r.pool.Exec(ctx, `
		update pull_request_window_facts set `+unreadSet("'{}'", "$3", "null")+`
		where repo = $1 and number = $2 and ($4 = any(unread) or unread_causes ? $4)`,
		repo.full, number, windowNames(mergewindow.UnreadState), mergewindow.UnreadState)
	return err
}

// windowLinkRead is one pending attribution. Its headRepo is the stored repository
// name for an open pull request, or empty for a merged pull request.
type windowLinkRead struct {
	repo       string
	number     int
	generation int64
	headRepo   string
}

const parkableLinkReads = `
	select l.number from pull_request_link_reads l
	where l.repo = lower($1) and l.due_at < 'infinity'
		and not exists (select from pull_request_heads h
			where lower(h.repo) = l.repo and h.number = l.number and ` + linkReadHeadState + `)`

// The park takes the same transaction advisory lock as the head writer, in lock-key order
// for all candidates before locking any owed row. A fresh snapshot then sees any head writes
// that committed first. If the park commits first, the head writer can see the parked entry.
// The park does not lock head rows or owners. Where it locks owed rows, it uses the same number
// order as an issue PATCH.
func (r *WindowReconcile) parkLinkReads(ctx context.Context, repo windowRepo) error {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	rows, err := tx.Query(ctx, parkableLinkReads, repo.full)
	if err != nil {
		return err
	}
	numbers, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return err
	}
	if len(numbers) > 0 {
		if _, err := tx.Exec(ctx, refs.PullRequestHeadsLock, repo.full, numbers); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			with locked as materialized (`+parkableLinkReads+`
				and l.number = any($2::bigint[])
				order by l.number for no key update of l)
			update pull_request_link_reads l set due_at = 'infinity'
			from locked where l.repo = lower($1) and l.number = locked.number`,
			repo.full, numbers); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// readLinkedHeads reads through the App, as the delivery reconcile reads a head row
// (Attributor.RefreshPullRequestHead), on the reconcile's clock (refreshPullRequestHead), pull
// requests of repo an issue link owes the window a read of (pull_request_link_reads, which the
// issue write's own transaction writes,
// Attributor.QueueLinkedReads), the longest owed first and at most windowHeadReads of them, and no
// other: a head row left unread by any other write is the delivery reconcile's to read. A link is
// the first source of a pull request's issue, and the window ranks the pull request by that issue.
// The head row holds none of the other facts the attribution reads. The link reaches the row
// through this read, and the row keeps the issue of its last read until then. The window takes
// that issue as not read meanwhile
// (WindowPullRequest.LinkReadOwed). The link's commit wakes a refresh, so the read follows the
// link within a refresh's gap rather than at the delivery reconcile's next pass. A refresh (all
// false) takes at most windowHeadReads due entries. A complete pass (all true) takes up to
// the same limit without waiting for a retry's due time, so missed wakes do not strand entries.
//
// A read that GitHub answers with the pull request, and whose write of the head row from that
// answer succeeded (Attributor.refreshPullRequestHead's attributed), ends the read the link owed
// only where its row still holds the generation this read selected, and in the same statement
// wakes the evaluator, which then takes the row's issue as read (answerLinkRead): a link that
// changed since wrote a newer generation, and its own read stays owed.
// A merged pull request's read ends without GitHub. A complete pass parks debts with no open
// or merged head. Neither selection spends a batch place on them.
// An answer with nothing to attribute (no installation, a non-rate-limit 403,
// or a pull request that is gone) only stamps the head row. The read stays owed
// and waits windowLinkRetryAfter with the same generation. Other row failures
// use the same delay. A rate limit or deadline ends the repository's reads; rows it did not
// settle remain owed and it requests nothing more. The read
// selects and ends rows of pull_request_link_reads alone, each statement on its own, after the
// head row's write has committed, so it holds no head row or owner while it writes them.
//
// A read that took windowHeadReads reads and stopped at none asks for another refresh
// (MergeWindowRefreshChannel) while a read that was due when it began is still owed and due: one
// issue write can change more links than one read takes, and its one wake would otherwise leave
// the rest to the next repair pass. The runner holds the next refresh a windowWakeGap after this
// one began (WindowReconcile.Run). Each read takes the oldest due reads, and ends each one it takes,
// puts it ahead or leaves it to a later link's own wake, so every read owed and due when the first
// began is taken within ceil(n / windowHeadReads) refreshes, and none is taken twice by them.
func (r *WindowReconcile) readLinkedHeads(ctx context.Context, repo windowRepo, cost *windowPassCost, all bool) error {
	if all {
		if err := r.parkLinkReads(ctx, repo); err != nil {
			return err
		}
	}
	started, err := r.windowClock(ctx)
	if err != nil {
		return err
	}
	rows, err := r.pool.Query(ctx, `
		select l.repo, l.number, l.generation, case when h.state = 'open' then h.repo else '' end
		from pull_request_link_reads l
		join lateral (
			select h.repo, h.state from pull_request_heads h
			where lower(h.repo) = l.repo and h.number = l.number and `+linkReadHeadState+`
			order by (h.state = 'open') desc limit 1
		) h on true
		where l.repo = lower($1) and l.due_at < 'infinity'
			and l.due_at <= case when $3 then 'infinity'::timestamptz else $2 end
		order by l.due_at, l.generation limit $4`, repo.full, started, all, windowHeadReads)
	if err != nil {
		return err
	}
	owed, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (windowLinkRead, error) {
		var read windowLinkRead
		err := row.Scan(&read.repo, &read.number, &read.generation, &read.headRepo)
		return read, err
	})
	if err != nil {
		return err
	}
	for _, read := range owed {
		if read.headRepo == "" {
			if err := r.answerLinkRead(ctx, read, true); err != nil {
				return err
			}
			continue
		}
		attributed, err := r.attributor.refreshPullRequestHead(ctx, r.clock, r.pool, r.github, r.broker, read.headRepo, read.number, r.clock.Now(), true)
		if _, limited := githubapp.AsRateLimit(err); limited {
			return err
		}
		if ctx.Err() != nil {
			return errors.Join(err, ctx.Err())
		}
		switch {
		case err != nil:
			r.logger.Warn("dispatch: merge window reconcile: read a pull request an issue link changed",
				"repo", read.headRepo, "number", read.number, "error", err)
		case !attributed:
			r.logger.Warn("dispatch: merge window reconcile: GitHub answered a pull request an issue link changed with nothing to attribute",
				"repo", read.headRepo, "number", read.number)
		default:
			cost.linkedHeadsRead++
		}
		if err := r.answerLinkRead(ctx, read, attributed && err == nil); err != nil {
			return err
		}
	}
	if len(owed) < windowHeadReads {
		return nil
	}
	_, err = r.pool.Exec(ctx, `
		select pg_notify($3, lower($1))
		where exists (
			select from pull_request_link_reads l where l.repo = lower($1) and l.due_at <= $2
				and exists (select from pull_request_heads h where lower(h.repo) = l.repo
					and h.number = l.number and `+linkReadHeadState+`))`,
		repo.full, started, MergeWindowRefreshChannel)
	return err
}

// answerLinkRead ends the read an issue link owed, where answered, and wakes the window's
// evaluator (mergewindow.MergeWindowChannel) in the same statement, whether or not the read changed the row's
// issue: the evaluator took the row's rank as not read while the read was owed. A read not
// answered puts the read windowLinkRetryAfter ahead, keeping its generation, and wakes nothing,
// since the rank stays not read. Either only where the row still holds the generation the read
// selected, so it never ends or delays a newer link's read. It writes on a context of its own,
// bounded by a second on the reconcile's clock, as markReviewsUnread does, so a read whose answer
// is in does not lose its end to the pass's deadline.
func (r *WindowReconcile) answerLinkRead(ctx context.Context, read windowLinkRead, answered bool) error {
	writeCtx, cancel := r.clock.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	var err error
	if answered {
		_, err = r.pool.Exec(writeCtx, `
			with ended as (
				delete from pull_request_link_reads where repo = $1 and number = $2 and generation = $3 returning repo
			)
			select pg_notify($4, '') from ended`,
			read.repo, read.number, read.generation, mergewindow.MergeWindowChannel)
	} else {
		_, err = r.pool.Exec(writeCtx, `
			update pull_request_link_reads set due_at = clock_timestamp() + $4::interval
			where repo = $1 and number = $2 and generation = $3 and due_at < 'infinity'`,
			read.repo, read.number, read.generation, windowLinkRetryAfter)
	}
	return err
}

// readChecks reads a head's checks from the listener's CI record: the view of the head's checks
// the record renders (cistore.SummaryOf), which gives the window the head's failed, passed and
// running check names (windowCheckResults) and, from the record's check_runs_by_app, the newest
// run of each check name by each App (windowAppRuns). A record's view is reduced into that head's
// checks fact (recordWindowObservation); an absent record, one past its 7 days included, or a
// failed read writes no checks fact and marks checks unread, since absence is no proof that
// nothing failed. Its reason is keyed by the head even before a checks row exists. The checks
// row's write version is taken before the CI read, so a failure yields to any answer committed
// during it. A successful read takes the checks reasons out in the answer's own transaction, so
// checks the answer leaves unread keep their reason.
func (r *WindowReconcile) readChecks(ctx context.Context, repo windowRepo, number int, head string, cost *windowPassCost) error {
	held, err := r.windowChecksVersion(ctx, repo, number, head)
	if err != nil {
		return err
	}
	state, present, err := r.ci.Head(ctx, repo.owner, repo.name, strconv.Itoa(number), head)
	if err == nil && present {
		_, err = recordWindowObservation(ctx, r.pool, repo.full, number, head, cistore.SummaryOf(state), func(tx pgx.Tx) error {
			return clearChecksReasons(ctx, tx, repo, number)
		})
		return err
	}
	cause := "no CI record of the head"
	if err != nil {
		cause = fmt.Sprintf("the read of its head's CI record failed: %v", err)
	}
	cost.checksUnread++
	cost.leftUnread(repo.full, number, cause, mergewindow.UnreadChecks)
	return r.keepChecksFailure(ctx, repo, number, head, held, windowStoredCause(cause))
}

// windowChecksRow is a head's checks row as a CI record read found it before the read: whether the
// row was there, and its write version, null on a row no write has touched since the column came.
type windowChecksRow struct {
	found   bool
	version *int64
}

func (r *WindowReconcile) windowChecksVersion(ctx context.Context, repo windowRepo, number int, head string) (windowChecksRow, error) {
	var row windowChecksRow
	err := r.pool.QueryRow(ctx, `
		select version from pull_request_window_checks where repo = $1 and number = $2 and head_sha = $3`,
		repo.full, number, head).Scan(&row.version)
	if errors.Is(err, pgx.ErrNoRows) {
		return row, nil
	}
	row.found = err == nil
	return row, err
}

// windowChecksVersionLock locks a head's checks row and answers whether its write version is still
// $4, the one a read of its CI record took before it read.
const windowChecksVersionLock = `select version is not distinct from $4::bigint from pull_request_window_checks
	where repo = $1 and number = $2 and head_sha = $3 for update`

// windowFactsLock locks a pull request's facts row.
const windowFactsLock = `select from pull_request_window_facts where repo = $1 and number = $2 for update`

// windowChecksCauses is #$2's checks reasons (keys with prefix $4) replaced by $3's reason $5.
const windowChecksCauses = `(coalesce(unread_causes, '{}'::jsonb)
	- array(select k from jsonb_object_keys(coalesce(unread_causes, '{}'::jsonb)) k where starts_with(k, $4)))
	|| case when $5::text is null then '{}'::jsonb else jsonb_build_object($3::text, $5::text) end`

// windowChecksCausesSet writes windowChecksCauses into #$2's facts row where that changes it.
const windowChecksCausesSet = `
		update pull_request_window_facts set unread_causes = ` + windowChecksCauses + `
		where repo = $1 and number = $2 and coalesce(unread_causes, '{}'::jsonb) is distinct from ` + windowChecksCauses

// keepChecksFailure leaves a head's checks unread with failure, unless an answer of those checks
// committed after the read took held. Where the row was there, the row's lock makes an open answer
// commit first; a changed version stops both the mark and the reason. Where none was, the facts
// lock waits out a settlement whose approval check ask holds that row, and only then is the checks
// row looked for, since the statement that waited reads from before the wait. An insert still in
// flight takes the reason out when it commits (pull_request_window_checks_cause). The reason
// replaces the pull request's other checks reasons, so only the read head's stands.
func (r *WindowReconcile) keepChecksFailure(ctx context.Context, repo windowRepo, number int, head string, held windowChecksRow, failure string) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if held.found {
		var unchanged bool
		err := tx.QueryRow(ctx, windowChecksVersionLock, repo.full, number, head, held.version).Scan(&unchanged)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if !unchanged {
			return nil
		}
		if _, err := tx.Exec(ctx, `
			update pull_request_window_checks set unread = true
			where repo = $1 and number = $2 and head_sha = $3 and not unread`, repo.full, number, head); err != nil {
			return err
		}
	} else {
		if _, err := tx.Exec(ctx, windowFactsLock, repo.full, number); err != nil {
			return err
		}
		var inserted bool
		if err := tx.QueryRow(ctx, `
			select exists (select from pull_request_window_checks where repo = $1 and number = $2 and head_sha = $3)`,
			repo.full, number, head).Scan(&inserted); err != nil {
			return err
		}
		if inserted {
			return nil
		}
	}
	if _, err := tx.Exec(ctx, windowChecksCausesSet,
		repo.full, number, windowChecksCauseKey(head), windowChecksCauseKey(""), failure); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// clearChecksReasons takes every checks reason, any head's, out of #number's facts row: a read of
// its head's CI record answered. It runs in the transaction that answers the checks row.
func clearChecksReasons(ctx context.Context, tx pgx.Tx, repo windowRepo, number int) error {
	_, err := tx.Exec(ctx, windowChecksCausesSet, repo.full, number, "", windowChecksCauseKey(""), nil)
	return err
}

// markUnread adds entries to a pull request's unread facts, each with cause, unless an event
// reached its row after started. It locks the row first and decides against the locked version in
// a later statement, as writePull does: a single statement decides from its snapshot, and an event
// that commits while that statement waits on the row lock is in neither the version its update
// rechecks nor the snapshot its fence reads. A missing facts row remains unchanged.
func (r *WindowReconcile) markUnread(ctx context.Context, repo windowRepo, number int, started time.Time, cause string, entries ...string) (bool, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	var older bool
	switch err := tx.QueryRow(ctx, `
		select updated_at < $3 from pull_request_window_facts where repo = $1 and number = $2 for update`,
		repo.full, number, started).Scan(&older); {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, err
	}
	switch {
	case older:
		_, err = tx.Exec(ctx, `
			update pull_request_window_facts set `+unreadSet("$3", "$4", "$5")+`, updated_at = now()
			where repo = $1 and number = $2`, repo.full, number, windowNames(entries...), windowNames(), windowCauses(cause, entries...))
	}
	if err != nil {
		return false, err
	}
	return older, tx.Commit(ctx)
}

// nextWindowCursor is the cursor of the page after page, refusing one that does not advance.
func nextWindowCursor(cursor *string, page windowPage) (*string, error) {
	if page.EndCursor == "" || (cursor != nil && *cursor == page.EndCursor) {
		return nil, errors.New("a page cursor did not advance")
	}
	return new(page.EndCursor), nil
}

// acceptWindowErrors keeps a read whose errors name one pull request's part of it, so GitHub's
// refusal of one pull request leaves the others read. A refused stack field marks that pull
// request's stack unread. Any other refusal, including a null list node, retains
// GitHub's answer as the node's Refused; readOpen takes it as no read. A direct
// read's null pull request stays nil, with GitHub's answer for it kept, and readDirect marks it
// unread, with the refusal kept as a failure of the read unless GitHub answered that no such pull
// request exists (NOT_FOUND); so does one GitHub refused any other part of, at any depth, whose
// refusal is always a failure of the read. Any other error, one that names no pull request of the
// read, refuses the read.
func acceptWindowErrors(dest any, errs []windowGraphQLError) error {
	for _, e := range errs {
		part := func(i int) string {
			if len(e.Path) > i {
				field, _ := e.Path[i].(string)
				return field
			}
			return ""
		}
		var pull *windowGitHubPull
		var refused string
		switch data := dest.(type) {
		case *windowOpenRead:
			if len(e.Path) >= 4 && e.Path[0] == "repository" && e.Path[1] == "pullRequests" && e.Path[2] == "nodes" &&
				data.Repository != nil && data.Repository.PullRequests != nil {
				if i, ok := e.Path[3].(float64); ok && i >= 0 && int(i) < len(data.Repository.PullRequests.Nodes) {
					pull, refused = &data.Repository.PullRequests.Nodes[int(i)], part(4)
				}
			}
			switch {
			case pull == nil:
				return windowGraphQLRefusal(e)
			case pull.Refused != "":
				continue
			case pull.Number <= 0 || refused != "stack":
				pull.Refused = e.answer()
				continue
			}
		case *windowDirectRead:
			alias, ok := "", len(e.Path) >= 2 && e.Path[0] == "repository" && data.Repository != nil
			if ok {
				alias, ok = e.Path[1].(string)
			}
			if !ok {
				return windowGraphQLRefusal(e)
			}
			var named bool
			pull, named = data.Repository.Pulls[alias]
			refused = part(2)
			switch {
			case data.Repository.failures[alias] != nil:
				continue
			case pull != nil && refused == "stack":
			case len(e.Path) == 2 && pull == nil:
				// GitHub's answer that no such pull request exists is an answer; any other
				// refusal of the whole pull request is a failure of the read.
				var failure error
				if e.Type != "NOT_FOUND" {
					failure = windowGraphQLRefusal(e)
				}
				data.Repository.refuse(alias, e.answer(), failure)
				continue
			case named:
				data.Repository.refuse(alias, e.answer(), windowGraphQLRefusal(e))
				continue
			default:
				return windowGraphQLRefusal(e)
			}
		default:
			return windowGraphQLRefusal(e)
		}
		pull.StackUnread = true
		pull.leave(mergewindow.UnreadStack, e.answer())
	}
	return nil
}

// refuse takes the pull request of alias as null, for GitHub's answer, with failure, where it is
// not nil, as the read's failure of it.
func (d *windowDirectRepository) refuse(alias, answer string, failure error) {
	if d.refusals == nil {
		d.refusals = map[string]string{}
	}
	d.Pulls[alias], d.refusals[alias] = nil, answer
	if failure != nil {
		if d.failures == nil {
			d.failures = map[string]error{}
		}
		d.failures[alias] = failure
	}
}
