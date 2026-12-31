//envoyboundary:allow import github.com/sjawhar/envoy/internal/cistore dispatch://INFRA-7179
package delivery

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// WindowReconcileInterval is the default period (Run) of the merge window's bounded repair pass. A
// pass takes at most windowPassMost, which leaves windowPassMargin before the next tick.
const WindowReconcileInterval = 5 * time.Minute

const windowRulePages = 10

const windowReviewPages = 10

const windowReplayHorizon = 72 * time.Hour

// WindowReconcile is the merge window's reconcile pass over the repositories of
// DISPATCH_MERGE_WINDOW_REPOS.
type WindowReconcile struct {
	pool                *store.Pool
	github              *githubapp.Client
	ci                  cievents.Reader
	legacyCI            CIRecords
	repos               []string
	every               []string
	readiness           []string
	logger              *slog.Logger
	attributor          *Attributor
	broker              *events.Broker
	clock               clock.Clock
	waiting             func(at time.Time, ok bool)
	fileChoosing        func()
	fileRecoveryMu      sync.Mutex
	fileRecoveryThrough map[windowFileRecoveryKey]time.Time
	fileBaseProof       func(context.Context, conflicts.FileListBaseRequest) ([]conflicts.FileListBaseStatus, error)
	rulesMu             sync.Mutex
	rulesCache          map[string]windowRulesRead
	approvalCheck       mergewindow.ApprovalCheck
	selection           string
	mergeableReadSince  time.Time
	mergeableLiveWindow time.Duration
	mergeableMore       bool
	events              WindowEventFeed
	verdictAppID        string
	refreshBranches     bool
	branchRefreshScope  string
	list                windowListLimits
	checksAfter         map[string]int
	partFiles           map[string]time.Time
	repairsFailed       map[string]bool
	fillsFailed         int
}

// NewWindowReconcile builds the reconcile of repos, reading each head's checks from ci, Dispatch's
// CI record (cievents.StoreReader in the server). A nil logger is the default logger. Its
// attributor, until WithHeads gives it the process's own, is one of its own whose merge window is
// repos (Attributor.WithMergeWindow).
func NewWindowReconcile(pool *store.Pool, github *githubapp.Client, ci cievents.Reader, repos []string, logger *slog.Logger) *WindowReconcile {
	return &WindowReconcile{pool: pool, github: github, ci: ci, repos: slices.Clone(repos), logger: cmp.Or(logger, slog.Default()),
		attributor: NewAttributor().WithMergeWindow(repos), clock: clock.Real(),
		selection: windowPullSelection, mergeableLiveWindow: processes.LiveWindow,
		list: windowListLimits{whole: windowListWhole, pages: windowListPages, conflicts: windowApprovedMergeableReads, points: windowListPoints, time: windowListTime}}
}

// WithHeads has the reconcile write the head rows it writes (headRow) by the process's own
// attribution, with its merge window, and append their attribution events through broker.
func (r *WindowReconcile) WithHeads(attributor *Attributor, broker *events.Broker) *WindowReconcile {
	r.attributor, r.broker = attributor, broker
	return r
}

func (r *WindowReconcile) WithRepositoryBranchRefresh(repository string) *WindowReconcile {
	r.refreshBranches = true
	r.branchRefreshScope = repository
	return r
}

func (r *WindowReconcile) WithFileListBaseWorker(worker *conflicts.Client) *WindowReconcile {
	if worker != nil {
		r.fileBaseProof = worker.FileListBases
	}
	return r
}

// WithVerdictApp has the reconcile's view of a head's checks keep the tester and architect runs of
// the App appID alone (DISPATCH_VERDICT_APP_ID), as contracts.ReviewerVerdictDecision says; "" keeps
// none of them.
func (r *WindowReconcile) WithVerdictApp(appID string) *WindowReconcile {
	r.verdictAppID = appID
	return r
}

func (r *WindowReconcile) WithLegacyCI(reader CIRecords) *WindowReconcile {
	r.legacyCI = reader
	return r
}

// WithApprovalCheck has the reconcile read check, the deployment's approval check
// (DISPATCH_MERGE_WINDOW_APPROVAL_CHECK and DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID), from GitHub's
// check runs in the fields of each pull request's reviews (windowApprovalCheckSelection), and
// write it with them (writePull). In a repository whose rules require it, it also reads the pull
// requests the head's checks name a run of it for (readRetained) and those the CI intake asks a
// read of (Refresh). Name "" reads nothing more, and asks GitHub what a reconcile without it asks.
func (r *WindowReconcile) WithApprovalCheck(check mergewindow.ApprovalCheck) *WindowReconcile {
	r.approvalCheck, r.selection = check, windowPullSelection
	if check.Name != "" {
		r.selection += " " + windowApprovalCheckSelection(check)
	}
	return r
}

// WithEveryPullRequest sets the repositories where the window judges every open pull request
// that is not a draft, approved or not (Attributor.LoadEveryWindowSnapshot). A complete read
// records each open pull request the list answers (readOpen) and reads directly each open head
// row the list did not answer (readRetained). A bounded repair can also choose an open head row
// with no window facts (windowRepairsDue).
// When the list includes all of a pull request's reviews, that pull request needs no extra query
// for its head, draft flag, mergeable answer or stack.
func (r *WindowReconcile) WithEveryPullRequest(repos []string) *WindowReconcile {
	r.every = slices.Clone(repos)
	return r
}

// WithGitHubReadiness records GitHub readiness for these repositories without changing
// which pull requests the evaluator admits.
func (r *WindowReconcile) WithGitHubReadiness(repos []string) *WindowReconcile {
	r.readiness = slices.Clone(repos)
	return r
}

type windowRepo struct{ full, owner, name string }

func (repo windowRepo) gitHubName() string { return repo.owner + "/" + repo.name }

func settingRepo(full string) (windowRepo, error) {
	owner, name, err := refs.SplitGitHubRepo(full)
	if err != nil {
		return windowRepo{}, err
	}
	return windowRepo{full: full, owner: owner, name: name}, nil
}

func (repo windowRepo) spelledAs(nameWithOwner string) (windowRepo, error) {
	owner, name, err := refs.SplitGitHubRepo(nameWithOwner)
	if err != nil {
		return windowRepo{}, fmt.Errorf("the repository's name could not be read: %w", err)
	}
	return windowRepo{full: repo.full, owner: owner, name: name}, nil
}

type windowPassCost struct {
	lane                                           githubapp.GraphQLLane
	queries, checksUnread, queueEntriesUnread      int
	missingPullAliases                             int
	points                                         int64
	openPages, listParts                           int
	headsWritten, headsRepaired, linkedHeadsRead   int
	filesRead, filesCapped, filesFailed, filesLeft int
	filesByREST                                    map[string]int
	filesChoosing, filesLongest                    time.Duration
	github, wait                                   time.Duration
	requests                                       githubapp.RequestCounter
	unread                                         map[PullRequestKey]map[string]string
	checked                                        map[PullRequestKey]bool
	heads                                          *windowHeadBudget

	queryShare            time.Duration
	queryBudget           *windowQueryBudget
	readinessRules        map[windowReadinessRuleKey]windowReadinessRuleResult
	readinessReviewFences map[string]map[int]windowReadinessReviewFences
	readinessSubjects     int
	readinessRuleReads    int
	readinessRuleTime     time.Duration
}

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
	windowReconcileLease    = "merge-window-reconcile"
	windowPassTimeout       = 4 * time.Minute
	windowMergeableTimeout  = time.Minute
	windowFileReadsLeast    = 45 * time.Second
	windowFileChooseTimeout = 10 * time.Second
	windowPassMost          = windowPassTimeout + windowFileChooseTimeout + windowFileReadsLeast
	windowPassMargin        = WindowReconcileInterval - windowPassMost
	windowWakeGap           = 2 * time.Second
	windowHeadReads         = 20
	windowLinkRetryAfter    = time.Minute
)

// Run runs the reconcile until ctx ends. The ordinary repair passes and refreshes share one
// woken loop (duty.RunWoken) and one lease. A nonzero interval, which only a test sets (the
// server's DISPATCH_TEST_LEASE_INTERVAL), sets the repair-pass period, the minimum attempt gap on
// that loop and the period of the readiness repair, but no bound of a pass. Zero uses
// WindowReconcileInterval for the period, windowWakeGap for the gap and
// windowReadinessRepairInterval for the readiness repair: attempts on that loop start at least the
// gap apart. The schedule and retries use the reconcile's clock. The lease is
// duty.ExclusiveFenced's, and each write of a pass or a refresh is fenced by its generation
// (duty.BeginFenced), so a holder that lost the lease writes nothing once a later holder has taken
// it.
//
//   - A Repair at start and every interval after, under duty.ExclusiveFenced with that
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
//     the CI intake's ask of a read of the approval check (CIWindow.RecordHead) notify, and
//     which the hub also signals after each LISTEN), one Refresh under the same lease
//     with no period. A wake during a pass or a refresh is kept, so a move a running read began
//     too early for is read after it. A complete pass that succeeds serves every wake before it
//     began, since it reads all a refresh reads. A failed pass or a pass that made a bounded repair
//     is followed by a refresh a gap later. A period another process served is followed by a
//     refresh at once. An attempt that runs neither, its lease held elsewhere, is tried again a gap
//     later, each try writing duty.Exclusive's skip line, as every leased woken loop's does.
//     A refresh selects what is due from the facts rows and the reads links owe
//     (pull_request_link_reads), so a wake whose refresh did not run is not lost, and neither is a
//     wake no process heard. A refresh that fails is not tried again on its own. An approval it did
//     not read has its reviews unread until a repair pass reads it; another read waits for the next wake or pass.
//   - A stale-mergeability batch that leaves more candidates brings the next attempt one gap
//     later, even without a wake. A repair pass due sooner takes precedence.
//   - With readiness enabled and the event feed wired, splitReadinessWake gives each wake to
//     the ordinary loop and a separate bounded reader under repairLeases. It repairs the
//     observations of the pull requests that the sweep reads, without waiting for the ordinary
//     census. It looks once a minute without a wake, and reads nothing where nothing is owed. A
//     wake brings the read of a pull request that has an event, that a launch, a report or a plan
//     has just made a task or a merger wait for (OweReviewedReadiness), or that is a member of a
//     staging that lands on a new base; the one that has waited longest is read first. A subject
//     whose read is incomplete, also because GitHub does not say whether it conflicts, waits 1, 2,
//     4, 8 and then 15 minutes for the next one, or for one of these.
//   - With readiness enabled, runGitHubReadinessSweep uses sweepLeases on its own schedule. It reads
//     by number the open pull requests that a decision waits for: those of a review that runs, those
//     of a passed review whose next task, merger or retro has not reported or that a plan of another
//     issue needs, that of a merger that runs, and the members of a staging that lands. It drops the
//     observation of every other open pull request, so one that comes back is read before it counts.
//     It takes the pull requests asked longest ago first and sends at most
//     windowReadinessSweepQueries queries, so a large set takes several sweeps. The repository's
//     coverage is the oldest of these reads once each member has a complete one.
func (r *WindowReconcile) Run(ctx context.Context, leases, repairLeases, sweepLeases duty.Leases, wake <-chan struct{}, interval time.Duration) {
	if r == nil || (len(r.repos) == 0 && !r.refreshBranches) {
		return
	}
	gap, readinessPeriod := interval, interval
	if interval == 0 {
		interval, gap, readinessPeriod = WindowReconcileInterval, windowWakeGap, windowReadinessRepairInterval
	}
	if len(r.readiness) != 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		if r.events != nil && wake != nil {
			wake = r.splitReadinessWake(ctx, repairLeases, wake, readinessPeriod)
		}
		go r.runGitHubReadinessSweep(ctx, sweepLeases, r.clock.Now().Add(windowReadinessSweepInterval))
	}
	var refreshAfterPass bool
	pass := func(ctx context.Context) {
		whole, err := r.sweep(ctx, r.events == nil)
		refreshAfterPass = err != nil || !whole
		if err != nil {
			r.logger.Error("dispatch: merge window reconcile", "error", err)
		}
		if r.refreshBranches && ctx.Err() == nil {
			if err := refreshRepositoryBranches(ctx, r.pool, r.broker, r.github, r.branchRefreshScope); err != nil && ctx.Err() == nil {
				r.logger.Warn("dispatch: refresh repository default branches", "error", err)
			}
		}
	}
	refresh := func(ctx context.Context) {
		if err := r.Refresh(ctx); err != nil {
			r.logger.Error("dispatch: merge window refresh", "error", err)
		}
	}
	due := r.clock.Now()
	var owed time.Time
	retry := func() time.Time {
		if again := r.clock.Now().Add(duty.Jittered(gap)); again.Before(due) {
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
		MinGap:  gap,
		Clock:   r.clock,
		Waiting: r.waiting,
		Pass: func(ctx context.Context) time.Time {
			if now := r.clock.Now(); !now.Before(due) {
				owed = due
				for !due.After(now) {
					due = due.Add(interval)
				}
			}
			if !owed.IsZero() {
				if duty.ExclusiveFenced(ctx, r.logger, leases, windowReconcileLease, owed, interval, pass) {
					owed = time.Time{}
					if refreshAfterPass {
						return retry()
					}
					return next()
				}
				if served, err := duty.PeriodServed(ctx, r.pool, windowReconcileLease, owed, interval); err != nil || !served {
					if err != nil && ctx.Err() == nil {
						r.logger.Error("dispatch: merge window reconcile: read whether the period was served", "error", err)
					}
					return retry()
				}
				owed = time.Time{}
			}
			if duty.ExclusiveFenced(ctx, r.logger, leases, windowReconcileLease, time.Time{}, 0, refresh) {
				return next()
			}
			return retry()
		},
	})
}

// Refresh first repairs stale mergeability across its repositories: at most windowMergeableReads
// candidates, the stalest of their last read and last repair attempt first (readStaleMergeability).
// It then reads what events and issue links left due between complete passes, in this order:
//
//   - directly (readDirect), with the writers-only read of every pass, each open pull request that
//     holds an approval a review event recorded and no writers-only read has answered
//     (recordWindowReview), so a writer's approval counts once GitHub says the reviewer can write
//     to the repository, and an approval of an account that cannot write never does; and in the
//     same reads, where an approval check is configured, each open pull request the CI intake
//     asked a read of that check for
//     (approval_check_asked_at, CIWindow.RecordHead), so a run of it counts at the refresh the
//     ask wakes rather than at the next repair pass. The read ends each ask it took,
//     whether it wrote, GitHub answered no pull request or it failed, and an ask it did not answer
//     ends with the check marked unread (answerApprovalCheckAsks), which the repair pass reads
//     (windowRepairsDue) rather than each wake. Only an ask an event's fence stamped again (writePull)
//     or a later CI batch asked again stays due;
//   - the merge queue, where a queue move waits for a read (pull_request_window_facts.queue_request)
//     and no failed read holds the repository's refreshes off (queue_retry_at): readQueue's read,
//     which answers every move recorded before it began;
//   - each pull request an issue link owes the window a read of and whose read is due
//     (readLinkedHeads), which an issue write that linked or unlinked it owed in its transaction
//     (Attributor.QueueLinkedReads), at most windowHeadReads of a repository, asking for
//     another refresh while reads it was owed are still due.
//
// A pull request whose reviews are unread can be selected by a bounded repair (windowRepairsDue)
// or read on a complete pass. A failed, refused or over-limit review read is not retried on every
// wake. A link read that GitHub refused waits windowLinkRetryAfter before a refresh asks for it
// again, but the next repair pass can read it without waiting.
// One deadline (windowPassTimeout, on the reconcile's clock), one pace and one log line cover the
// whole refresh. A due query that fails, the selection of a repository's queue move and approvals,
// marks that repository's unconfirmed approvals unread and the refresh goes on to the next
// repository; one the refresh's end cuts short marks that repository's and every later
// repository's. A rate limit at a read ends that repository's part of the refresh (refreshReads),
// as it ends a complete pass's read of it (Pass), and the refresh goes on to the next repository:
// the direct read marks each approval of its repository it did not write, and every link's read
// it did not end stays owed. The deadline at a read ends the refresh: every unconfirmed approval
// of the repositories after it has its reviews marked unread as well. Any other failure of one
// read leaves the other reads to run. Every call it makes to GitHub is counted under the window's
// caller (mergewindow.GitHubCaller), but for the REST reads that ask for the first time whether a
// pull request merges without a conflict (MergeableReadCaller). Run calls it under the lease; a
// caller that runs no Run, a test harness, may call it directly.
func (r *WindowReconcile) Refresh(ctx context.Context) error {
	if r == nil || len(r.repos) == 0 {
		return nil
	}
	outer := githubapp.WithInstallationReadRetry(githubrate.WithCaller(ctx, mergewindow.GitHubCaller), pageRetry(r.clock))
	ctx, cancel := r.clock.WithTimeout(outer, windowPassTimeout)
	defer cancel()
	var errs []error
	var cost windowPassCost
	var stopped []string
	var catchUp []windowFileBatch
	if err := r.readBoundedStaleMergeability(ctx, &cost); err != nil {
		errs = append(errs, err)
	}
	for i, full := range r.repos {
		repo, err := settingRepo(full)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		var queueDue bool
		var approvals []int
		if err := r.pool.QueryRow(ctx, `
			select exists (select from pull_request_window_facts where repo = $1 and queue_request is not null)
				and not exists (select from pull_request_window_facts where repo = $1 and queue_retry_at > clock_timestamp()),
				array(`+windowApprovalsDue+`)`, full, mergewindow.UnreadReviews).Scan(&queueDue, &approvals); err != nil {
			errs = append(errs, fmt.Errorf("merge window refresh %s: %w", full, err))
			if ctx.Err() != nil {
				stopped = r.repos[i:]
				break
			}
			if err := r.markApprovalsUnread(ctx, &cost, fmt.Sprintf("the refresh could not select what to read: %v", err), full); err != nil {
				errs = append(errs, fmt.Errorf("merge window approvals %s: %w", full, err))
			}
			continue
		}
		asks, err := r.approvalCheckAsks(ctx, full)
		if err != nil {
			errs = append(errs, fmt.Errorf("merge window approval check reads %s: %w", full, err))
			if ctx.Err() != nil {
				stopped = r.repos[i:]
				break
			}
		}
		errs = append(errs, r.refreshReads(cost.requests.Observe(ctx, repo.full), repo, asks, approvals, queueDue, &catchUp, &cost)...)
		if ctx.Err() != nil {
			stopped = r.repos[i+1:]
			break
		}
	}
	if len(stopped) > 0 {
		if err := r.markApprovalsUnread(ctx, &cost, fmt.Sprintf("the refresh stopped before it read them: %v", context.Cause(ctx)), stopped...); err != nil {
			errs = append(errs, fmt.Errorf("merge window approvals left unread: %w", err))
		}
	}
	errs = append(errs, r.readFileBatches(ctx, catchUp, nil, false, make(map[string]bool), &cost)...)
	r.logUnread(&cost)
	if requests := cost.requests.Counts(); len(requests) > 0 || cost.queries > 0 || cost.linkedHeadsRead > 0 {
		r.logger.Info("dispatch: merge window refresh", "failed", len(errs), "queries", cost.queries, "points", cost.points,
			"github_time", cost.github, "wait", cost.wait, "checks_unread", cost.checksUnread,
			"queue_entries_unread", cost.queueEntriesUnread, "heads_written", cost.headsWritten,
			"heads_repaired", cost.headsRepaired, "heads_read", cost.linkedHeadsRead, "missing_pull_aliases", cost.missingPullAliases,
			"files_read", cost.filesRead, "files_capped", cost.filesCapped, "files_failed", cost.filesFailed, "files_left", cost.filesLeft,
			"files_by_rest", cost.filesByREST, "requests", requests)
	}
	return errors.Join(errs...)
}

const windowApprovalsDue = `select distinct r.number from pull_request_reviews r
					where r.repo = $1 and ` + unconfirmedReview + `
						and not exists (select from pull_request_window_facts f
							where f.repo = r.repo and f.number = r.number and $2 = any(f.unread))
						and not exists (select from pull_request_heads h
							where lower(h.repo) = lower(r.repo) and h.number = r.number and h.state <> 'open')
					order by r.number`

func (r *WindowReconcile) refreshReads(ctx context.Context, repo windowRepo, asks windowApprovalCheckAsks, approvals []int, queueDue bool, catchUp *[]windowFileBatch, cost *windowPassCost) []error {
	var errs []error
	failed := func(what string, err error) bool {
		errs = append(errs, fmt.Errorf("merge window %s %s: %w", what, repo.full, err))
		_, limited := githubapp.AsRateLimit(err)
		return limited || ctx.Err() != nil
	}
	var deferred []PullRequestHead
	if direct := asks.with(approvals); len(direct) > 0 {
		var ended bool
		if ended, errs = r.readApprovals(ctx, repo, asks, direct, &deferred, cost); ended {
			return errs
		}
	}
	if queueDue {
		if _, err := r.readQueue(ctx, repo, cost); err != nil && failed("queue", err) {
			cost.filesLeft += len(deferred)
			return errs
		}
	}
	if err := r.readLinkedHeads(ctx, repo, cost, false); err != nil && failed("linked pull requests", err) {
		cost.filesLeft += len(deferred)
		return errs
	}
	if len(deferred) != 0 {
		*catchUp = append(*catchUp, windowFileBatch{repo, deferred})
	}
	return errs
}

func (r *WindowReconcile) readApprovals(ctx context.Context, repo windowRepo, asks windowApprovalCheckAsks, numbers []int, deferred *[]PullRequestHead, cost *windowPassCost) (ended bool, errs []error) {
	failed := func(what string, err error) bool {
		errs = append(errs, fmt.Errorf("merge window %s %s: %w", what, repo.full, err))
		_, limited := githubapp.AsRateLimit(err)
		return limited || ctx.Err() != nil
	}
	names, err := r.approvalFileNames(ctx, repo, numbers)
	if err != nil {
		failed("missing file lists", err)
	}
	err = r.readDirect(ctx, repo, numbers, names, cost)
	if answerErr := r.answerApprovalCheckAsks(ctx, repo.full, asks, cost); answerErr != nil {
		errs = append(errs, fmt.Errorf("merge window approval check reads %s: %w", repo.full, answerErr))
	}
	if err != nil && failed("approvals", err) {
		return true, errs
	}
	if err := r.readApprovedFiles(ctx, repo, numbers, names, deferred, cost); err != nil && failed("approved pull requests' files", err) {
		cost.filesLeft += len(*deferred)
		return true, errs
	}
	return false, errs
}

type windowApprovalCheckAsks struct {
	numbers []int
	at      []time.Time
}

func (asks windowApprovalCheckAsks) of(numbers []int) windowApprovalCheckAsks {
	var some windowApprovalCheckAsks
	for i, number := range asks.numbers {
		if slices.Contains(numbers, number) {
			some.numbers, some.at = append(some.numbers, number), append(some.at, asks.at[i])
		}
	}
	return some
}

func (asks windowApprovalCheckAsks) with(approvals []int) []int {
	if len(asks.numbers) == 0 {
		return approvals
	}
	numbers := slices.Concat(approvals, asks.numbers)
	slices.Sort(numbers)
	return slices.Compact(numbers)
}

func (r *WindowReconcile) approvalCheckAsks(ctx context.Context, repo string) (windowApprovalCheckAsks, error) {
	var asks windowApprovalCheckAsks
	if r.approvalCheck.Name == "" {
		return asks, nil
	}
	rows, err := r.pool.Query(ctx, `
		select f.number, f.approval_check_asked_at from pull_request_window_facts f
		where f.repo = $1 and f.approval_check_asked_at is not null
			and not exists (select from pull_request_heads h where lower(h.repo) = lower(f.repo) and h.number = f.number and h.state <> 'open')
		order by f.number`, repo)
	if err != nil {
		return asks, err
	}
	var number int
	var at time.Time
	_, err = pgx.ForEachRow(rows, []any{&number, &at}, func() error {
		asks.numbers, asks.at = append(asks.numbers, number), append(asks.at, at)
		return nil
	})
	if err != nil {
		return windowApprovalCheckAsks{}, err
	}
	return asks, nil
}

func (r *WindowReconcile) answerApprovalCheckAsks(ctx context.Context, repo string, asks windowApprovalCheckAsks, cost *windowPassCost) error {
	if len(asks.numbers) == 0 {
		return nil
	}
	causes := make(map[int]string, len(asks.numbers))
	stored := make([]string, len(asks.numbers))
	for i, number := range asks.numbers {
		causes[number] = "GitHub answered no open pull request for it"
		if failure := cost.unread[PullRequestKey{Repo: repo, Number: number}][mergewindow.UnreadReviews]; failure != "" {
			causes[number] = "the read of it failed: " + failure
		}
		stored[i] = windowStoredCause(causes[number])
	}
	writeCtx, cancel := r.clock.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	marked, err := duty.CollectFenced(writeCtx, r.pool, pgx.RowTo[int], `
		update pull_request_window_facts f set approval_check_asked_at = null, `+unreadSetOf("f.", "$4", "$5", "jsonb_build_object($6::text, asked.cause)")+`
		from unnest($2::integer[], $3::timestamptz[], $7::text[]) as asked(number, at, cause)
		where f.repo = $1 and f.number = asked.number and f.approval_check_asked_at = asked.at
		returning f.number`,
		repo, asks.numbers, asks.at, windowNames(mergewindow.UnreadApprovalCheck), windowNames(), mergewindow.UnreadApprovalCheck, stored)
	for _, number := range marked {
		cost.leftUnread(repo, number, causes[number], mergewindow.UnreadApprovalCheck)
	}
	return err
}

func (r *WindowReconcile) markApprovalsUnread(ctx context.Context, cost *windowPassCost, cause string, repos ...string) error {
	writeCtx, cancel := r.clock.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	marked, err := duty.CollectFenced(writeCtx, r.pool, pgx.RowToStructByPos[PullRequestKey], `
		with candidates as (
			select f.repo, f.number from pull_request_window_facts f
			where f.repo = any($1::text[]) and `+unconfirmedApproval+`
				and not exists (select from pull_request_heads h
					where lower(h.repo) = lower(f.repo) and h.number = f.number and h.state <> 'open')
		), marked as (
			update pull_request_window_facts f set `+unreadSet("$2", "$3", "$5")+`
			from candidates c where f.repo = c.repo and f.number = c.number
				and (not ($4 = any(f.unread)) or f.unread_causes->>$4 is distinct from $6)
		)
		select repo, number from candidates`,
		repos, windowNames(mergewindow.UnreadReviews), windowNames(), mergewindow.UnreadReviews,
		windowCauses(cause, mergewindow.UnreadReviews), windowStoredCause(cause))
	for _, pull := range marked {
		cost.leftUnread(pull.Repo, pull.Number, cause, mergewindow.UnreadReviews)
	}
	return err
}

// Pass reads each repository, then repairs stale mergeability with what time is left, within one
// windowPassTimeout, so the first repository of a pass has the whole budget; the repair also runs
// at each refresh. Then it reads the changed files of each repository it read completely
// (readPassFiles), with time of their own past that deadline, so no backlog of file lists keeps a
// later repository from its read and no repository read leaves the file reads no time. It gives
// the first turn to the repository whose last first turn was longest ago, from a shared record, so
// a repository started near a deadline still gets a full first turn after a lease handoff; the file
// reads take the same order. An attempt is recorded before its read starts and is not a complete
// read. Where the order cannot be read, the repositories are read in configuration order. The reads
// remain sequential. The queries of a repository's read use the bulk GraphQL slot, and those for
// the names of changed files the targeted one. A failure does not stop another unless the deadline
// ends. A repository the deadline left unstarted is a failure of the pass, logged as not started,
// while file reads their end left undone are none. Each repository logs its result and failed
// stage; the pass's line counts the repositories read completely (complete). The reads of the pull
// requests are counted under mergewindow.GitHubListCaller, and every other call under
// mergewindow.GitHubCaller.
func (r *WindowReconcile) Pass(ctx context.Context) error {
	_, err := r.sweep(ctx, true)
	return err
}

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

func (r *WindowReconcile) readRepository(ctx context.Context, full string, wantWhole bool, turn windowTurn, cost *windowPassCost) (whole bool, err error) {
	stage := "repository setup"
	begin := r.clock.Now()
	var left []string
	defer func() {
		if err != nil {
			err = fmt.Errorf("%s: %w", stage, err)
		}
		message := "dispatch: merge window repository repair"
		if whole {
			message = "dispatch: merge window repository read"
		}
		attrs := []any{"repo", full, "complete", err == nil, "stage", stage, "error", err, "wall", r.clock.Now().Sub(begin)}
		if !whole && err == nil {
			attrs = append(attrs, "uncounted", append([]string{}, left...))
		}
		r.logger.Info(message, attrs...)
	}()
	whole = wantWhole
	repo, err := settingRepo(full)
	if err != nil {
		return whole, err
	}
	ctx = cost.requests.Observe(ctx, repo.full)
	var prior string
	var unknownBase *string
	var unknownReads int64
	codeOwnersOwed, baseMoved, first := true, false, true
	if err := r.pool.QueryRow(ctx, `
		select base_sha, code_owners_owed, coalesce(base_moved_at >= complete_read_at, complete_read_at is null),
			mergeable_unknown_base, mergeable_unknown_reads, complete_read_at is null
		from merge_window_repositories where repo = $1`, full).Scan(&prior, &codeOwnersOwed, &baseMoved, &unknownBase, &unknownReads, &first); err != nil && !errors.Is(err, pgx.ErrNoRows) {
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
	stage = "base moves"
	if prior != "" && queue.base != prior {
		whole, baseMoved = true, true
		contained, err := askGitHubCommitOnBranch(ctx, r.github, full, queue.base, prior)
		if errors.Is(err, githubapp.ErrCompareNotFound) {
			if held, heldErr := RepositoryHoldsCommit(ctx, r.github, full, prior); held || heldErr != nil {
				return whole, errors.Join(err, heldErr)
			}
		} else if err != nil {
			return whole, err
		}
		if !contained {
			if _, err := markWindowLostBaseMove(ctx, r.pool, full, queue.branch, prior); err != nil {
				return whole, err
			}
		}
	}
	if err := markWindowOwedBaseMoves(ctx, r.pool, full); err != nil {
		return whole, err
	}
	retrying := unknownReads > 0 && unknownBase != nil && *unknownBase == queue.base
	stage = "branch rules"
	rules, err := r.readRules(ctx, repo, queue.branch)
	if err != nil {
		return whole, err
	}
	stage = "linked heads"
	if err := r.readLinkedHeads(ctx, repo, cost, true); err != nil {
		return whole, err
	}
	checkMode := r.approvalCheck.CheckMode(rules.required)
	var recovery *windowFileRecoveryBatch
	var round *windowRound
	if whole {
		if rules.reviews.CodeOwners && !checkMode {
			stage = "invalidated files"
			if recovery, err = r.pendingWindowFileRecovery(ctx, repo.full, queue.branch, queue.base); err != nil {
				return whole, err
			}
		}
		start := windowRound{started: queue.started, pass: queue.started, base: queue.base, first: first}
		round, stage, err = r.completePullRequests(ctx, repo, checkMode, start, recovery, turn, cost)
		if whole = round == nil; err != nil {
			delete(r.partFiles, full)
			return whole, err
		}
		if recovery != nil {
			r.proveWindowFileBases(ctx, repo.full, recovery)
		}
	} else {
		stage = "repairs"
		if left, err = r.repairPullRequests(ctx, repo, checkMode, cost); err != nil {
			return whole, err
		}
	}
	complete, began := whole, queue.started
	var moved *time.Time
	var filesKept bool
	stage = "code owners"
	readFile := complete || codeOwnersOwed
	if round != nil {
		complete, began, left = round.last, round.started, round.uncounted()
		if complete {
			moved = round.moved
		}
		filesKept = r.takePartFiles(full, round)
		codeOwnersOwed = codeOwnersOwed && prior != ""
		if readFile = complete || codeOwnersOwed || prior != "" && queue.base != prior; !readFile {
			if err := r.pool.QueryRow(ctx, `select not exists (select from merge_window_code_owners where repo = $1 and unread = '')`, full).Scan(&readFile); err != nil {
				return whole, err
			}
		}
	}
	codeOwnersRead, err := r.readCodeOwners(ctx, repo, queue.base, rules, readFile, cost)
	if err != nil {
		return whole, err
	}
	stage = "prune files"
	if err := r.pruneWindowFiles(ctx, repo); err != nil {
		return whole, err
	}
	if readFile && !codeOwnersRead {
		left = append(left, windowLeftCodeOwners)
	}
	stage = "prune checks"
	if _, err := duty.ExecFenced(ctx, r.pool, `
		delete from pull_request_window_checks c
		where c.repo = $1 and c.updated_at < $2::timestamptz - $3::interval
			and not exists (select 1 from pull_request_heads h
				where lower(h.repo) = lower(c.repo) and h.number = c.number and h.head_sha = c.head_sha and h.state = 'open')`,
		full, queue.started, windowReplayHorizon); err != nil {
		return whole, err
	}
	if _, err := duty.ExecFenced(ctx, r.pool, `
		delete from merge_window_repairs d where d.repo = $1
			and exists (select from pull_request_heads h where lower(h.repo) = lower(d.repo) and h.number = d.number and h.state <> 'open')`,
		full); err != nil {
		return whole, err
	}
	unknown := false
	if complete && (baseMoved || retrying || round != nil) {
		stage = "unanswered mergeability"
		if err := r.pool.QueryRow(ctx, `
			select exists (select from pull_request_heads h
				join pull_request_window_facts f on f.repo = $1 and f.number = h.number
				where lower(h.repo) = lower($1) and h.state = 'open' and f.head_sha = h.head_sha
					and f.mergeable_read_at >= $2
					and f.mergeable_head is distinct from f.head_sha and f.conflicting_head is distinct from f.head_sha)`,
			full, began).Scan(&unknown); err != nil {
			return whole, err
		}
	}
	var readAt *time.Time
	switch {
	case whole:
		if codeOwnersRead {
			readAt = &queue.started
		}
	case !r.caughtUp(ctx, turn.through):
		left = append(left, windowLeftEvents)
	case len(left) > 0:
	case round != nil:
		readAt = &turn.through.at
	default:
		stage = "check outstanding repairs"
		outstanding, err := r.windowRepairsOutstanding(ctx, repo, checkMode)
		if err != nil {
			return whole, err
		}
		if outstanding {
			left = append(left, windowLeftUnproved)
		} else {
			readAt = &turn.through.at
		}
	}
	forced := 0
	if !slices.Contains(left, windowLeftCodeOwners) && (slices.Contains(left, windowLeftBound) || slices.Contains(left, windowLeftEvents)) {
		forced = windowColdReadPeriods - 1
	}
	if _, err := duty.ExecFenced(ctx, r.pool, `
		delete from pull_request_event_window_checks c
		where c.repo = $1 and c.updated_at < $2::timestamptz - $3::interval
			and not exists (select 1 from pull_request_heads h
				where lower(h.repo) = lower(c.repo) and h.number = c.number and h.head_sha = c.head_sha and h.state = 'open')`,
		full, queue.started, windowReplayHorizon); err != nil {
		return whole, err
	}
	if round != nil && round.first && !round.last {
		return whole, nil
	}
	apps := rules.checkApps
	if apps == nil {
		apps = map[string][]int64{}
	}
	reviews := rules.reviews
	stage = "record repository"
	var recoveredFiles, filesPending int
	var recoveryCurrent bool
	err = writeRepositoryBranch(ctx, r.pool, r.broker, full, queue.branch, queue.started, func(writeCtx context.Context, tx pgx.Tx) (bool, error) {
		var changed bool
		err := tx.QueryRow(writeCtx, `
		with prior as (
			select `+store.RepositoryDefaultBranch+` as effective
			from (values ($1::text)) h(repo) `+store.PullRequestDefaultBranchJoins+`
		), written as (
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at, required_check_apps, merge_queue,
			required_approving_review_count, require_code_owner_review, require_last_push_approval, required_review_thread_resolution,
			required_reviewers, reviews_read, private, complete_read_at, code_owners_owed, base_moved_at)
		values ($1, $2, $3, $4, coalesce($5, $16::timestamptz), $7::jsonb, $8, $9, $10, $11, $12, $13, true, $18, case when $15 then $16::timestamptz end, not $14, $21)
		on conflict (repo) do update set default_branch = excluded.default_branch,
			base_sha = case when merge_window_repositories.base_sha = $6 or merge_window_repositories.default_branch <> excluded.default_branch
				then excluded.base_sha else merge_window_repositories.base_sha end,
			required_checks = excluded.required_checks, read_at = coalesce($5::timestamptz, merge_window_repositories.read_at),
			required_check_apps = excluded.required_check_apps, merge_queue = excluded.merge_queue,
			required_approving_review_count = excluded.required_approving_review_count,
			require_code_owner_review = excluded.require_code_owner_review,
			require_last_push_approval = excluded.require_last_push_approval,
			required_review_thread_resolution = excluded.required_review_thread_resolution,
			required_reviewers = excluded.required_reviewers, reviews_read = true, private = excluded.private,
			complete_read_at = coalesce(excluded.complete_read_at, merge_window_repositories.complete_read_at),
			repair_passes = case when $15 then 0 else greatest(merge_window_repositories.repair_passes + 1, $19::bigint) end,
			mergeable_unknown_reads = case when not $15 then merge_window_repositories.mergeable_unknown_reads
				when not $17 then 0
				when merge_window_repositories.mergeable_unknown_base is not distinct from $3 then merge_window_repositories.mergeable_unknown_reads + 1
				else 1 end,
			mergeable_unknown_base = case when not $15 then merge_window_repositories.mergeable_unknown_base when $17 then $3 end,
			code_owners_owed = case when $14 and merge_window_repositories.base_sha = $6 then false
				when $20 then true else merge_window_repositories.code_owners_owed end,
			base_moved_at = greatest(merge_window_repositories.base_moved_at, excluded.base_moved_at)
		returning repo, default_branch, read_at
		)
		select prior.effective is distinct from `+store.RepositoryDefaultBranch+`
		from prior cross join written r left join repository_default_branches b using (repo)`,
			full, queue.branch, queue.base, rules.required, readAt, prior, apps, rules.mergeQueue,
			reviews.Approvals, reviews.CodeOwners, reviews.LastPushApproval, reviews.ThreadResolution, reviews.RequiredReviewers, codeOwnersRead,
			complete, began, unknown, queue.private, forced, readFile && !codeOwnersRead, moved).Scan(&changed)
		if err == nil && complete {
			_, err = tx.Exec(writeCtx, `
				update merge_window_reconcile_attempts set `+windowListPlaceClear+` where repo = $1 and list_started_at is not null`, full)
		}
		if err == nil && recovery != nil {
			recoveredFiles, filesPending, recoveryCurrent, err = storeWindowFileRecovery(writeCtx, tx, full, recovery)
		}
		return changed, err
	})
	filesStored := recovery == nil || recovery.complete && recoveryCurrent
	if err == nil && round != nil && filesKept && filesStored && !round.last {
		r.keepPartFiles(full, round)
	}
	if err == nil && recovery != nil {
		if filesStored && (round == nil || filesKept && round.last && round.started.After(recovery.through)) {
			r.finishWindowFileRecovery(full, recovery.branch, recovery.through)
		}
		if recovery.complete && recoveredFiles < len(recovery.lists) {
			recovery.fallbacks["facts_changed_or_policy_unread"] += len(recovery.lists) - recoveredFiles
		}
		r.logger.Info("dispatch: merge window file-list recovery", "repo", full,
			"graphql_recovered", recoveredFiles, "rest_pending", filesPending,
			"base_changed", recovery.baseChanged, "pull_base_mismatches", recovery.baseMismatches,
			"fallbacks", recovery.fallbacks)
	}
	if err != nil || queue.base == prior {
		return whole, err
	}
	stage = "end the readiness waits of the old base"
	_, err = duty.ExecFenced(ctx, r.pool, `
		update pull_request_window_facts f set readiness_retries = 0, readiness_retry_at = null
		from (`+windowReadinessLandingMembers+`) l where f.repo = $1 and f.number = l.number and f.readiness_retries > 0`, full)
	return whole, err
}

func (r *WindowReconcile) completePullRequests(ctx context.Context, repo windowRepo, checkMode bool, begin windowRound, files *windowFileRecoveryBatch, turn windowTurn, cost *windowPassCost) (*windowRound, string, error) {
	ctx = githubrate.WithCaller(ctx, mergewindow.GitHubListCaller)
	repairs, err := r.loadWindowRepairs(ctx, repo.full, nil)
	if err != nil {
		return nil, "read repairs owed", err
	}
	list := &windowOpenList{files: files}
	if turn.parts {
		parts, err := r.loadRound(ctx, repo.full, &begin)
		if err != nil {
			return nil, "place in the list", err
		}
		if !parts {
			page := r.nextOpenPage(ctx, repo, list, cost)
			list.page, parts = &page, page.total() > r.list.whole
		}
		if parts {
			stage, err := r.readRound(ctx, repo, &begin, list, turn, checkMode, repairs, cost)
			return &begin, stage, err
		}
	}
	stage, _, err := r.readListed(ctx, repo, list, 0, checkMode, repairs, cost)
	return nil, stage, err
}

func (r *WindowReconcile) readListed(ctx context.Context, repo windowRepo, list *windowOpenList, after int, checkMode bool, repairs *windowRepairBatch, cost *windowPassCost) (stage string, listed bool, err error) {
	seen, err := r.readOpen(ctx, repo, list, cost, repairs)
	var retainedErr error
	if _, limited := githubapp.AsRateLimit(err); ctx.Err() == nil && seen != nil && !limited {
		if cost.heads != nil {
			cost.heads.ends = false
		}
		retainedErr = r.readRetained(ctx, repo, seen, after, list, checkMode, cost, repairs)
	}
	if err == nil && retainedErr == nil {
		err = ctx.Err()
	}
	retireErr := r.endListedRepairs(ctx, repo.full, repairs, checkMode)
	if err == nil && retainedErr == nil {
		return "retire repairs", true, retireErr
	}
	if retireErr != nil {
		retireErr = fmt.Errorf("retire repairs: %w", retireErr)
	}
	if err == nil {
		return "retained pull requests", false, errors.Join(retainedErr, retireErr)
	}
	if retainedErr != nil {
		retainedErr = fmt.Errorf("retained pull requests: %w", retainedErr)
	}
	return "open pull requests", false, errors.Join(err, retainedErr, retireErr)
}

func (r *WindowReconcile) endListedRepairs(ctx context.Context, repo string, repairs *windowRepairBatch, checkMode bool) error {
	if ctx.Err() != nil {
		var cancel context.CancelFunc
		ctx, cancel = r.clock.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
	}
	return r.endWindowRepairs(ctx, repo, repairs, checkMode)
}

type windowGraphQLError struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Path    []any  `json:"path"`
}

func (r *WindowReconcile) query(ctx context.Context, repo windowRepo, query string, vars any, dest any, cost *windowPassCost) (time.Time, error) {
	return r.send(ctx, repo, query, vars, dest, cost, true)
}

func (r *WindowReconcile) send(ctx context.Context, repo windowRepo, query string, vars any, dest any, cost *windowPassCost, again bool) (time.Time, error) {
	token, err := r.github.RepositoryToken(ctx, repo.owner, repo.name)
	if err != nil {
		if ctx.Err() != nil {
			err = fmt.Errorf("installation token before POST /graphql: %w", err)
		}
		return time.Time{}, err
	}
	var started time.Time
	body, status, header, err := askGitHubGraphQLPage(ctx, r.clock, again, func(asked context.Context) ([]byte, int, http.Header, githubapp.GraphQLTimes, error) {
		at, err := r.windowClock(asked)
		if err != nil {
			started = time.Time{}
			return nil, 0, nil, githubapp.GraphQLTimes{}, err
		}
		started = at
		if cost.queryBudget != nil && cost.queryBudget.left <= 0 {
			return nil, 0, nil, githubapp.GraphQLTimes{}, errWindowQueryBudget
		}
		body, status, header, times, err := r.askGraphQL(asked, token, query, vars, cost.lane, dest)
		if times.Sent {
			cost.queries++
			if cost.queryBudget != nil {
				cost.queryBudget.left--
			}
		}
		cost.github += times.GitHub
		cost.wait += times.Wait
		if points, priced := githubrate.GraphQLCost(body); priced {
			cost.points += points
		}
		if err != nil {
			err = fmt.Errorf("POST /graphql: %w", err)
		}
		if err == nil && cost.queryShare > 0 {
			wait := githubapp.GraphQLWait(times.GitHub, cost.queryShare)
			cost.wait += wait
			if waitErr := r.clock.Sleep(asked, wait); waitErr != nil {
				err = fmt.Errorf("pacing after POST /graphql: %w", waitErr)
			}
		}
		return body, status, header, times, err
	})
	if err != nil {
		return started, err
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

type windowRefusal struct{ kind, message string }

func (e *windowRefusal) Error() string { return "window GraphQL " + e.kind + ": " + e.message }

func windowGraphQLRefusal(e windowGraphQLError) error {
	return &windowRefusal{e.Type, e.Message}
}

func (e windowGraphQLError) answer() string {
	return fmt.Sprintf("GitHub answered %s: %s", e.Type, e.Message)
}

func (r *WindowReconcile) windowClock(ctx context.Context) (time.Time, error) {
	var now time.Time
	err := r.pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now)
	return now, err
}

type windowRulesRead struct {
	branch, scope, etag string
	required            []string
	checkApps           map[string][]int64
	mergeQueue          bool
	reviews             mergewindow.ReviewRules
	byRuleset           map[int64][]githubapp.BranchRuleEvidence
}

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
	result, err := r.github.BranchRuleChecks(ctx, token, repo.owner, repo.name, branch, windowRulePages, cached.etag, pageRetry(r.clock), func() {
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
		mergeQueue: result.MergeQueue, reviews: mergewindow.ReviewRules(result.Reviews), byRuleset: result.ByRuleset}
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

const windowReviewArgs = `first:20,writersOnly:true`

const windowReviewPageInfo = `pageInfo{hasNextPage endCursor}`

const windowReviewNodes = windowReviewPageInfo + ` nodes{databaseId state submittedAt author{login} commit{oid}}`

const windowPullSelection = `number state updatedAt headRefOid headRefName baseRefName isCrossRepository isDraft lastEditedAt mergeable reviewDecision stack{number baseRefName} labels(first:100){pageInfo{hasNextPage} nodes{name}} latestOpinionatedReviews(` + windowReviewArgs + `){` + windowReviewNodes + `}`

const windowClaimSelection = ` body headRepository{nameWithOwner}`

const windowClaimsByREST = 100

// A page of 100 pull requests' texts was up to 2.9 MB in a busy repository, past the client's own
// limit of 1 MiB.
const windowClaimPageLimit = 8 << 20

const windowApprovalCheckPage = 2

func windowApprovalCheckSelection(check mergewindow.ApprovalCheck) string {
	name, _ := json.Marshal(check.Name)
	return fmt.Sprintf(`approvalCheck:commits(last:1){nodes{commit{oid checkSuites(first:%d,filterBy:{appId:%d}){pageInfo{hasNextPage} nodes{app{databaseId} commit{oid} checkRuns(first:%d,filterBy:{checkName:%s,checkType:LATEST}){pageInfo{hasNextPage} nodes{databaseId name status conclusion completedAt}}}}}}}`,
		windowApprovalCheckPage, check.AppID, windowApprovalCheckPage, name)
}

type windowApprovalCheckAnswer struct {
	Nodes []*struct {
		Commit *struct {
			OID    string `json:"oid"`
			Suites *struct {
				PageInfo windowPage                  `json:"pageInfo"`
				Nodes    []*windowApprovalCheckSuite `json:"nodes"`
			} `json:"checkSuites"`
		} `json:"commit"`
	} `json:"nodes"`
}

type windowApprovalCheckSuite struct {
	App *struct {
		DatabaseID int64 `json:"databaseId"`
	} `json:"app"`
	Commit *struct {
		OID string `json:"oid"`
	} `json:"commit"`
	Runs *struct {
		PageInfo windowPage `json:"pageInfo"`
		Nodes    []*struct {
			DatabaseID  int64      `json:"databaseId"`
			Name        string     `json:"name"`
			Status      string     `json:"status"`
			Conclusion  string     `json:"conclusion"`
			CompletedAt *time.Time `json:"completedAt"`
		} `json:"nodes"`
	} `json:"checkRuns"`
}

func windowApprovalCheckOf(p windowGitHubPull, check mergewindow.ApprovalCheck) (*mergewindow.ApprovalCheckRun, string) {
	answer := p.ApprovalCheck
	switch {
	case p.ApprovalCheckUnread:
		return nil, cmp.Or(p.Causes[mergewindow.UnreadApprovalCheck], "GitHub refused a part of the approval check's read")
	case p.Head == "":
		return nil, "GitHub answered no head"
	case answer == nil || len(answer.Nodes) == 0 || answer.Nodes[len(answer.Nodes)-1] == nil || answer.Nodes[len(answer.Nodes)-1].Commit == nil:
		return nil, "GitHub answered no last commit of its head branch"
	}
	last := answer.Nodes[len(answer.Nodes)-1].Commit
	switch {
	case last.OID != p.Head:
		return nil, fmt.Sprintf("GitHub answered %s as the last commit of its head branch, not its head %s", last.OID, p.Head)
	case last.Suites == nil:
		return nil, "GitHub answered no check suites at its head"
	case last.Suites.PageInfo.HasNextPage:
		return nil, fmt.Sprintf("GitHub answered more than %d check suites of the App at its head", windowApprovalCheckPage)
	}
	var newest *mergewindow.ApprovalCheckRun
	for _, suite := range last.Suites.Nodes {
		switch {
		case suite == nil:
			return nil, "GitHub answered a null check suite at its head"
		case suite.App == nil || suite.App.DatabaseID != check.AppID || suite.Commit == nil || suite.Commit.OID != p.Head:
			continue
		case suite.Runs == nil:
			return nil, "GitHub answered no runs of the App's check suite at its head"
		case suite.Runs.PageInfo.HasNextPage:
			return nil, fmt.Sprintf("GitHub answered more than %d runs of the check in the App's check suite at its head", windowApprovalCheckPage)
		}
		for _, run := range suite.Runs.Nodes {
			switch {
			case run == nil:
				return nil, "GitHub answered a null check run at its head"
			case run.Name != check.Name:
				continue
			case run.DatabaseID <= 0:
				return nil, "GitHub answered a run of the check with no id"
			case newest != nil && run.DatabaseID <= newest.ID:
				continue
			}
			newest = &mergewindow.ApprovalCheckRun{Head: suite.Commit.OID, AppID: suite.App.DatabaseID, ID: run.DatabaseID}
			if run.Status == "COMPLETED" && run.Conclusion != "" && run.CompletedAt != nil {
				newest.Conclusion, newest.CompletedAt = strings.ToLower(run.Conclusion), *run.CompletedAt
			}
		}
	}
	return newest, ""
}

type windowPage struct {
	HasNextPage bool   `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}

type windowReview struct {
	DatabaseID  int64     `json:"databaseId"`
	State       string    `json:"state"`
	SubmittedAt time.Time `json:"submittedAt"`
	Author      *struct {
		ID    string `json:"id"`
		Login string `json:"login"`
	} `json:"author"`
	Commit *struct {
		OID string `json:"oid"`
	} `json:"commit"`
}

func (v windowReview) opinion() bool {
	switch v.State {
	case "APPROVED", "CHANGES_REQUESTED", "DISMISSED":
	default:
		return false
	}
	return v.Author != nil && v.Commit != nil && v.DatabaseID != 0 && !v.SubmittedAt.IsZero()
}

type windowReviews struct {
	PageInfo windowPage     `json:"pageInfo"`
	Nodes    []windowReview `json:"nodes"`
}

type windowStack struct {
	Number  int    `json:"number"`
	BaseRef string `json:"baseRefName"`
}

type windowGitHubPull struct {
	Number         int             `json:"number"`
	State          string          `json:"state"`
	UpdatedAt      *time.Time      `json:"updatedAt"`
	LastEditedAt   *time.Time      `json:"lastEditedAt"`
	Head           string          `json:"headRefOid"`
	HeadRef        string          `json:"headRefName"`
	BaseRef        string          `json:"baseRefName"`
	Cross          *bool           `json:"isCrossRepository"`
	Draft          bool            `json:"isDraft"`
	Mergeable      string          `json:"mergeable"`
	ReviewDecision json.RawMessage `json:"reviewDecision"`
	ReviewRequests *struct {
		TotalCount *int `json:"totalCount"`
	} `json:"reviewRequests"`
	PullDatabaseID json.Number `json:"fullDatabaseId"`
	Repository     struct {
		DatabaseID json.Number `json:"fullDatabaseId"`
	} `json:"repository"`
	Body           *string `json:"body"`
	HeadRepository *struct {
		NameWithOwner string `json:"nameWithOwner"`
	} `json:"headRepository"`
	ReadinessBase *struct {
		Target windowReadinessOID `json:"target"`
	} `json:"baseRef"`
	ReadinessBaseOID    string                         `json:"baseRefOid"`
	ReadinessHead       json.RawMessage                `json:"readinessHead"`
	ReadinessMerge      windowReadinessMergeProjection `json:"potentialMergeCommit"`
	ReadinessBaseChange *windowReadinessBaseChange     `json:"baseChange"`
	Reviews             windowReviews                  `json:"latestOpinionatedReviews"`
	Stack               *windowStack                   `json:"stack"`
	StackUnread         bool                           `json:"-"`
	ReviewsUnread       bool                           `json:"-"`
	ApprovalCheck       *windowApprovalCheckAnswer     `json:"approvalCheck"`
	ApprovalCheckUnread bool                           `json:"-"`
	Causes              map[string]string              `json:"-"`
	Refused             string                         `json:"-"`
	Labels              *windowLabels                  `json:"labels"`
	ChangedFiles        int                            `json:"changedFiles"`
	Additions           int                            `json:"additions"`
	Deletions           int                            `json:"deletions"`
	Files               *windowFilesAnswer             `json:"files"`
}

func (p windowGitHubPull) approved() bool {
	return slices.ContainsFunc(p.Reviews.Nodes, func(v windowReview) bool { return v.opinion() && v.State == "APPROVED" })
}

func (p *windowGitHubPull) leave(fact, cause string) {
	if p.Causes == nil {
		p.Causes = map[string]string{}
	}
	p.Causes[fact] = cause
}

type windowOpenRead struct {
	Repository *struct {
		NameWithOwner string `json:"nameWithOwner"`
		DefaultBranch *struct {
			Name   string             `json:"name"`
			Target windowReadinessOID `json:"target"`
		} `json:"defaultBranchRef"`
		PullRequests *struct {
			TotalCount int                `json:"totalCount"`
			PageInfo   windowPage         `json:"pageInfo"`
			Nodes      []windowGitHubPull `json:"nodes"`
		} `json:"pullRequests"`
	} `json:"repository"`
	withClaims bool
}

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

func (r *WindowReconcile) askGraphQL(ctx context.Context, token, query string, vars any, lane githubapp.GraphQLLane, dest any) ([]byte, int, http.Header, githubapp.GraphQLTimes, error) {
	if list, ok := dest.(*windowOpenRead); ok && list.withClaims {
		return r.github.GraphQLTimedWithin(ctx, token, query, vars, lane, windowClaimPageLimit)
	}
	return r.github.GraphQLTimed(ctx, token, query, vars, lane)
}

func (r *WindowReconcile) listBringsClaims(ctx context.Context, repo windowRepo) (bool, error) {
	if !r.attributor.readsMergeBotClaims(repo.full) {
		return false, nil
	}
	var many bool
	err := r.pool.QueryRow(ctx, `
		select count(*) > $2::integer from (
			select from pull_request_heads h
			where lower(h.repo) = lower($1) and h.state = 'open' and merge_bot_claimed_issue(h) is null
				and not exists (select from pull_request_link_reads l where l.repo = lower($1) and l.number = h.number)
			limit $2::integer + 1) missing`, repo.full, windowClaimsByREST).Scan(&many)
	if err != nil {
		return false, fmt.Errorf("count the merge bot claims that are missing: %w", err)
	}
	return many, nil
}

func (r *WindowReconcile) queryOpenPage(ctx context.Context, repo windowRepo, cursor *string, withClaims, withFiles bool, cost *windowPassCost) (windowOpenRead, time.Time, error) {
	data, tip, fields := windowOpenRead{withClaims: withClaims}, "", r.selection
	if withFiles {
		tip, fields = `defaultBranchRef{name target{oid}} `, fields+windowFileRecoverySelection
	}
	if withClaims {
		fields += windowClaimSelection
	}
	started, err := r.query(ctx, repo, `query($owner:String!,$name:String!,$cursor:String){repository(owner:$owner,name:$name){nameWithOwner `+tip+`pullRequests(states:OPEN,first:100,after:$cursor){totalCount pageInfo{hasNextPage endCursor} nodes{`+fields+`}}}rateLimit{cost}}`,
		windowPageVariables{Owner: repo.owner, Name: repo.name, Cursor: cursor}, &data, cost)
	if tooLarge := (*githubapp.ResponseTooLargeError)(nil); withClaims && errors.As(err, &tooLarge) {
		return r.queryOpenPage(ctx, repo, cursor, false, withFiles, cost)
	}
	return data, started, err
}

func (r *WindowReconcile) readOpen(ctx context.Context, repo windowRepo, list *windowOpenList, cost *windowPassCost, repairs *windowRepairBatch) (seen map[int]bool, err error) {
	seen = map[int]bool{}
	every := slices.Contains(r.every, repo.full)
	var failed []error
	defer func() {
		if len(failed) > 0 {
			err = errors.Join(append(failed, err)...)
		}
	}()
	for {
		page := r.nextOpenPage(ctx, repo, list, cost)
		data, started, err := page.data, page.started, page.err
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
		recovery := list.files
		if recovery != nil {
			tip := data.Repository.DefaultBranch
			if tip == nil || tip.Name != recovery.branch || tip.Target.OID != recovery.base {
				recovery.baseChanged = true
			}
		}
		for _, pull := range pulls.Nodes {
			if recovery != nil && pull.BaseRef == recovery.branch && pull.ReadinessBaseOID != recovery.base {
				recovery.baseMismatches++
			}
			if pull.Refused != "" {
				if pull.Number <= 0 {
					failed = append(failed, fmt.Errorf("the list's read of a pull request: %s", pull.Refused))
					continue
				}
				failed = append(failed, fmt.Errorf("the list's read of #%d: %s", pull.Number, pull.Refused))
				seen[pull.Number] = true
				marked, err := r.markUnread(ctx, answered, pull.Number, started, pull.Refused, mergewindow.UnreadState, mergewindow.UnreadReviews)
				if err != nil {
					failed = append(failed, err)
				} else if marked {
					cost.leftUnread(answered.full, pull.Number, pull.Refused, mergewindow.UnreadState, mergewindow.UnreadReviews)
				}
				continue
			}
			if pull.Number <= 0 {
				return nil, errors.New("the open pull request list returned a node that is no pull request")
			}
			if recovery != nil {
				recovery.collect(pull, started)
			}
			if !every && !pull.approved() && !pull.Reviews.PageInfo.HasNextPage {
				if repairs.owed[pull.Number].canReuseMergeability(pull) && strings.EqualFold(answered.full, answered.gitHubName()) {
					target := windowMergeableTarget{repo: answered.full, number: pull.Number, head: pull.Head, base: pull.BaseRef}
					if err := r.writeMergeableTarget(ctx, target, pull.Mergeable, started); err != nil {
						failed = append(failed, fmt.Errorf("store #%d's mergeability: %w", pull.Number, err))
					} else {
						repairs.record(answered, pull, started)
						repairs.answered(pull.Number)
					}
				}
				continue
			}
			wrote, err := r.readPull(ctx, answered, pull, started, cost)
			if !wrote && err == nil {
				var marked bool
				err = r.pool.QueryRow(ctx, `select coalesce(bool_or($3 = any(unread)), false) from pull_request_window_facts where repo = $1 and number = $2`,
					answered.full, pull.Number, mergewindow.UnreadReviews).Scan(&marked)
				if err != nil {
					err = fmt.Errorf("read whether #%d's reviews are marked unread: %w", pull.Number, err)
				} else if marked {
					continue
				}
			}
			seen[pull.Number] = true
			if err == nil {
				if wrote {
					repairs.record(answered, pull, started)
				}
				repairs.answered(pull.Number)
				continue
			}
			if errors.Is(err, errWindowHeadReadsSpent) {
				return seen, nil
			}
			if _, limited := githubapp.AsRateLimit(err); limited || ctx.Err() != nil {
				return seen, err
			}
			failed = append(failed, err)
		}
		for _, pull := range pulls.Nodes {
			list.high = max(list.high, pull.Number)
		}
		if recovery != nil {
			recovery.complete = !recovery.baseChanged
		}
		if !pulls.PageInfo.HasNextPage {
			list.ended = true
			return seen, nil
		}
		if list.cursor, err = nextWindowCursor(list.cursor, pulls.PageInfo); err != nil {
			return nil, err
		}
		if list.full != nil && list.full(page) {
			return seen, nil
		}
	}
}

func (r *WindowReconcile) readRetained(ctx context.Context, repo windowRepo, seen map[int]bool, after int, list *windowOpenList, checkMode bool, cost *windowPassCost, repairs *windowRepairBatch) error {
	statement, args := windowRetainedHead, []any{repo.full, mergewindow.UnreadReviews}
	if checkMode {
		statement += "\n\t\tunion " + windowCheckModeSelect("$3", "$4", false)
		args = append(args, mergewindow.UnreadApprovalCheck, r.approvalCheck.Name)
	}
	if slices.Contains(r.every, repo.full) {
		statement += windowRetainedOpenArm
	}
	rows, err := r.pool.Query(ctx, statement+windowRetainedTail, args...)
	if err != nil {
		return err
	}
	retained, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return err
	}
	return r.readDirectWithRepairs(ctx, repo, slices.DeleteFunc(retained, func(n int) bool {
		return seen[n] || n <= after || !list.ended && n > list.high
	}), windowPullsPerQuery, nil, cost, repairs)
}

const (
	windowRetainedHead = `
		select number from pull_request_reviews where repo = $1 and state = 'APPROVED'
		union select number from pull_request_window_facts where repo = $1 and (queued or $2 = any(unread))`
	windowRetainedTail = `
		except select number from pull_request_heads where lower(repo) = lower($1) and state <> 'open'
		order by number`
)

const windowRetainedOpenArm = `
		union select number from pull_request_heads where lower(repo) = lower($1) and state = 'open'`

func windowCheckModeSelect(unread, name string, coverage bool) string {
	current := `f.approval_check_head is not distinct from h.head_sha and f.approval_check_name is not distinct from ` + name
	mismatch := `not coalesce(` + current + ` and f.approval_check_run_id = (run->>'id')::bigint
		and f.approval_check_conclusion is not distinct from run->>'conclusion', false)`
	if coverage {
		mismatch = `not (` + current + `)
			or (run->>'unresolved')::boolean is true
			or (run->>'id')::bigint > greatest(coalesce(f.approval_check_run_id, 0), coalesce(f.approval_check_answered, 0))
			or ((run->>'id')::bigint = f.approval_check_run_id
				and coalesce(run->>'conclusion', '') <> coalesce(f.approval_check_conclusion, ''))`
	}
	return fmt.Sprintf(`select number from pull_request_window_facts where repo = $1 and %[1]s = any(unread)
		union select f.number from pull_request_window_facts f
			join pull_request_heads h on lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open'
			where f.repo = $1 and (
				f.approval_check_run_id is not null and (f.approval_check_head is distinct from h.head_sha or f.approval_check_name is distinct from %[2]s)
				or exists (select from pull_request_serving_window_checks c
					cross join jsonb_array_elements(case jsonb_typeof(c.settlement->'check_runs') when 'array' then c.settlement->'check_runs' else '[]' end) run
					where c.repo = f.repo and c.number = f.number and c.head_sha = h.head_sha and run->>'name' = %[2]s
						and (%[3]s)))`, unread, name, mismatch)
}

func (r *WindowReconcile) readDirect(ctx context.Context, repo windowRepo, numbers []int, names map[int]*windowFileNames, cost *windowPassCost) error {
	return r.readDirectWithRepairs(ctx, repo, numbers, windowPullsPerQuery, names, cost, nil)
}

func (r *WindowReconcile) readDirectWithRepairs(ctx context.Context, repo windowRepo, numbers []int, perQuery int, names map[int]*windowFileNames, cost *windowPassCost, repairs *windowRepairBatch) error {
	var failed []error
	for start := 0; start < len(numbers); start += perQuery {
		batch := numbers[start:min(start+perQuery, len(numbers))]
		var data windowDirectRead
		started, err := r.queryDirect(ctx, repo, batch, names, &data, cost)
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
				return errors.Join(append(failed, err, r.markReviewsUnread(ctx, repo, cost, err.Error(), numbers[start:]...))...)
			}
			failed = append(failed, err)
			if len(batch) <= windowPullsPerQuery {
				failed = append(failed, r.markReviewsUnread(ctx, repo, cost, err.Error(), batch...))
			}
			continue
		}
		for i, number := range batch {
			rest := numbers[start+i+1:]
			alias := "p" + strconv.Itoa(i)
			pull := data.Repository.Pulls[alias]
			if pull == nil {
				if failure := data.Repository.failures[alias]; failure != nil {
					failed = append(failed, fmt.Errorf("the direct read of #%d: %w", number, failure))
				}
				cause := cmp.Or(data.Repository.refusals[alias], "GitHub answered no pull request")
				marked, err := r.markUnread(ctx, repo, number, started, cause, mergewindow.UnreadState, mergewindow.UnreadReviews)
				if err != nil {
					return errors.Join(append(failed, err, r.markReviewsUnread(ctx, repo, cost, windowReadStopped(number, err), numbers[start+i:]...))...)
				}
				if marked {
					cost.leftUnread(repo.full, number, cause, mergewindow.UnreadState, mergewindow.UnreadReviews)
				}
				if data.Repository.failures[alias] == nil {
					repairs.answered(number)
				}
				continue
			}
			if pull.Number != number {
				err := fmt.Errorf("the direct read of #%d answered #%d", number, pull.Number)
				return errors.Join(append(failed, err, r.markReviewsUnread(ctx, repo, cost, err.Error(), numbers[start+i:]...))...)
			}
			if wrote, err := r.readPull(ctx, answered, *pull, started, cost); err != nil {
				failed = append(failed, err)
				if _, limited := githubapp.AsRateLimit(err); limited || ctx.Err() != nil {
					return errors.Join(append(failed, r.markReviewsUnread(ctx, repo, cost, windowReadStopped(number, err), rest...))...)
				}
			} else {
				if wrote {
					repairs.record(answered, *pull, started)
				}
				repairs.answered(number)
			}
		}
	}
	return errors.Join(failed...)
}

func windowReadStopped(number int, err error) string {
	return fmt.Sprintf("the read stopped at #%d: %v", number, err)
}

func (r *WindowReconcile) markReviewsUnread(ctx context.Context, repo windowRepo, cost *windowPassCost, cause string, numbers ...int) error {
	if len(numbers) == 0 {
		return nil
	}
	for _, number := range numbers {
		cost.leftUnread(repo.full, number, cause, mergewindow.UnreadReviews)
	}
	writeCtx, cancel := r.clock.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	_, err := duty.ExecFenced(writeCtx, r.pool, `
		update pull_request_window_facts set `+unreadSet("$3", "$4", "$5")+`
		where repo = $1 and number = any($2::integer[])
			and (not (unread && $3::text[]) or unread_causes->>$6 is distinct from $7)`,
		repo.full, numbers, windowNames(mergewindow.UnreadReviews), windowNames(), windowCauses(cause, mergewindow.UnreadReviews),
		mergewindow.UnreadReviews, windowStoredCause(cause))
	return err
}

func (r *WindowReconcile) readPull(ctx context.Context, repo windowRepo, p windowGitHubPull, started time.Time, cost *windowPassCost) (bool, error) {
	failed := finishWindowReviews(&p, func(cursor string) (*windowGitHubPull, error) {
		return r.nextWindowReviewPage(ctx, repo, p.Number, cursor, cost)
	})
	open := p.State == "" || strings.EqualFold(p.State, "OPEN")
	if p.Stack != nil && (p.Stack.Number <= 0 || p.Stack.BaseRef == "") {
		p.Stack, p.StackUnread = nil, true
		p.leave(mergewindow.UnreadStack, "GitHub answered a stack with no number or trunk")
	}
	var checkRun *mergewindow.ApprovalCheckRun
	var checkAnswered bool
	if r.approvalCheck.Name != "" {
		var unread string
		checkRun, unread = windowApprovalCheckOf(p, r.approvalCheck)
		if checkAnswered = unread == ""; !checkAnswered {
			p.leave(mergewindow.UnreadApprovalCheck, unread)
		}
	}
	writeCtx := ctx
	if p.ReviewsUnread {
		var cancel context.CancelFunc
		writeCtx, cancel = r.clock.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
	}
	wrote, err := r.writePull(writeCtx, repo, p, open, started, checkRun, checkAnswered)
	if open && wrote {
		for fact, cause := range p.Causes {
			cost.leftUnread(repo.full, p.Number, cause, fact)
		}
	}
	if failed != nil {
		errs := []error{failed, err, r.markReviewsUnread(ctx, repo, cost, p.Causes[mergewindow.UnreadReviews], p.Number)}
		if _, limited := githubapp.AsRateLimit(failed); !limited && err == nil && ctx.Err() == nil {
			errs = append(errs, r.headRow(ctx, repo, p, open, wrote, cost))
		}
		return wrote, errors.Join(errs...)
	}
	if err != nil {
		if open {
			err = errors.Join(err, r.markReviewsUnread(ctx, repo, cost, err.Error(), p.Number))
		}
		return wrote, err
	}
	if err := r.headRow(ctx, repo, p, open, wrote, cost); err != nil || !open {
		return wrote, err
	}
	if wrote && (checkRun != nil || p.approved()) {
		return true, r.readChecks(ctx, repo, p.Number, p.Head, cost)
	}
	return wrote, nil
}

func finishWindowReviews(p *windowGitHubPull, read func(cursor string) (*windowGitHubPull, error)) error {
	var cursor *string
	var failed error
	for page := 1; p.Reviews.PageInfo.HasNextPage; page++ {
		if page >= windowReviewPages {
			p.ReviewsUnread = true
			p.leave(mergewindow.UnreadReviews, fmt.Sprintf("GitHub answered more than %d pages of its reviews, the most one read takes", windowReviewPages))
			break
		}
		var err error
		if cursor, err = nextWindowCursor(cursor, p.Reviews.PageInfo); err != nil {
			p.ReviewsUnread = true
			p.leave(mergewindow.UnreadReviews, fmt.Sprintf("GitHub answered page %d of its reviews: %v", page, err))
			break
		}
		var next *windowGitHubPull
		next, failed = read(*cursor)
		if failed != nil {
			p.ReviewsUnread = true
			p.leave(mergewindow.UnreadReviews, fmt.Sprintf("the read of page %d of its reviews failed: %v", page+1, failed))
			break
		}
		if next == nil {
			p.ReviewsUnread = true
			p.leave(mergewindow.UnreadReviews, fmt.Sprintf("GitHub answered no pull request for page %d of its reviews", page+1))
			break
		}
		p.Reviews.Nodes = append(p.Reviews.Nodes, next.Reviews.Nodes...)
		p.Reviews.PageInfo = next.Reviews.PageInfo
	}
	return failed
}

const windowReviewPageQuery = `query($owner:String!,$name:String!,$number:Int!,$cursor:String!){repository(owner:$owner,name:$name){pullRequest(number:$number){latestOpinionatedReviews(` + windowReviewArgs + `,after:$cursor){` + windowReviewNodes + `}}}rateLimit{cost}}`

type windowReviewPageRead struct {
	Repository *struct {
		Pull *windowGitHubPull `json:"pullRequest"`
	} `json:"repository"`
}

func (r *WindowReconcile) nextWindowReviewPage(ctx context.Context, repo windowRepo, number int, cursor string, cost *windowPassCost) (*windowGitHubPull, error) {
	var data windowReviewPageRead
	if _, err := r.query(ctx, repo, windowReviewPageQuery,
		windowReviewPageVariables{Owner: repo.owner, Name: repo.name, Number: number, Cursor: cursor}, &data, cost); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("read reviews of #%d: %w", number, err)
		}
		return nil, err
	}
	if data.Repository == nil {
		return nil, nil
	}
	return data.Repository.Pull, nil
}

func (r *WindowReconcile) writePull(ctx context.Context, repo windowRepo, p windowGitHubPull, open bool, started time.Time, checkRun *mergewindow.ApprovalCheckRun, checkAnswered bool) (wrote bool, err error) {
	tx, err := duty.BeginFenced(ctx, r.pool, pgx.TxOptions{})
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
	var older, queueBaseChanged, headApart, factsHeadChanged bool
	if err := tx.QueryRow(ctx, `
		select updated_at < $3,
			(queued or queue_request is not null) and stack_base <> '' and stack_base <> $4,
			not exists (select from pull_request_heads h
				where lower(h.repo) = lower($1) and h.number = $2 and h.state = 'open' and h.head_sha = $5),
			head_sha <> $5
		from pull_request_window_facts where repo = $1 and number = $2 for update`,
		repo.full, p.Number, started, p.BaseRef, p.Head).Scan(&older, &queueBaseChanged, &headApart, &factsHeadChanged); err != nil {
		return false, err
	}
	if !older && inserted.RowsAffected() == 0 {
		if err := notifyFencedReviewRead(ctx, tx, repo, p.Number); err != nil {
			return false, err
		}
		if r.approvalCheck.Name != "" {
			if err := askFencedApprovalCheckRead(ctx, tx, repo, p.Number); err != nil {
				return false, err
			}
		}
		return false, tx.Commit(ctx)
	}
	reviewsRead := !open || !p.ReviewsUnread
	if reviewsRead {
		if _, err := tx.Exec(ctx, `
			delete from pull_request_reviews where repo = $1 and number = $2 and state <> 'DISMISSED'`, repo.full, p.Number); err != nil {
			return false, err
		}
	}
	if open && reviewsRead {
		for _, review := range p.Reviews.Nodes {
			if !review.opinion() {
				continue
			}
			if err := writeWindowReview(ctx, tx, PullRequestReview{Repo: repo.full, Number: p.Number, Reviewer: review.Author.Login,
				ReviewID: review.DatabaseID, State: review.State, CommitSHA: review.Commit.OID, SubmittedAt: review.SubmittedAt}, true); err != nil {
				return false, err
			}
		}
	}
	var number *int
	var trunk *string
	if p.Stack != nil {
		number, trunk = &p.Stack.Number, &p.Stack.BaseRef
	}
	keepStack := !open || p.StackUnread
	refreshQueue := queueBaseChanged && open && p.BaseRef != ""
	add, clear := windowNames(), windowNames()
	if !open || !headApart {
		clear = append(clear, mergewindow.UnreadState)
	}
	if reviewsRead {
		clear = append(clear, mergewindow.UnreadReviews)
	} else {
		add = append(add, mergewindow.UnreadReviews)
	}
	if open && p.StackUnread {
		add = append(add, mergewindow.UnreadStack)
	} else if open {
		clear = append(clear, mergewindow.UnreadStack)
	}
	checkRead := open && r.approvalCheck.Name != ""
	answered := checkRead && checkAnswered
	if answered {
		clear = append(clear, mergewindow.UnreadApprovalCheck)
	} else if checkRead {
		add = append(add, mergewindow.UnreadApprovalCheck)
	}
	causes := map[string]string{}
	for _, fact := range add {
		if cause := p.Causes[fact]; cause != "" {
			causes[fact] = windowStoredCause(cause)
		}
	}
	var checkID, checkApp *int64
	var checkConclusion *string
	var checkCompleted *time.Time
	if answered && checkRun != nil {
		checkID, checkApp = &checkRun.ID, &checkRun.AppID
		if checkRun.Conclusion != "" {
			checkConclusion, checkCompleted = &checkRun.Conclusion, &checkRun.CompletedAt
		}
	}
	decision := windowReviewDecision(p.ReviewDecision)
	if decision == "" {
		decision = "NONE"
	}
	resetCounts := ""
	if factsHeadChanged {
		resetCounts = "changed_files = null, additions = null, deletions = null,"
	}
	if _, err := tx.Exec(ctx, `
		with stamp as materialized (select clock_timestamp() as written_at)
		update pull_request_window_facts
		set head_sha = $3, draft = $4, updated_at = stamp.written_at,
			event_at = greatest(event_at, $5), `+resetCounts+`
			stack_head = case when $6 then stack_head else $3 end,
			stack_base = case when $6 then stack_base else $7 end,
			stack_number = case when $6 then stack_number else $8 end,
			stack_base_ref = case when $6 then stack_base_ref else $9 end,
			queue_request = case when $13 then nextval('merge_window_queue_requests') else queue_request end,
			cross_repository = coalesce($10, cross_repository),
			closed_head = case when $14 then null else $3 end,
			approval_check_head = case when $15 then $3 else approval_check_head end,
			approval_check_name = case when $15 then $16 else approval_check_name end,
			approval_check_run_id = case when $15 then $17::bigint else approval_check_run_id end,
			approval_check_app_id = case when $15 then $18::bigint else approval_check_app_id end,
			approval_check_conclusion = case when $15 then $19::text else approval_check_conclusion end,
			approval_check_completed_at = case when $15 then $20::timestamptz else approval_check_completed_at end,
			approval_check_answered = case when $15 then greatest(approval_check_answered, (
				select max((run->>'id')::bigint) from pull_request_serving_window_checks c
				cross join jsonb_array_elements(case jsonb_typeof(c.settlement->'check_runs') when 'array' then c.settlement->'check_runs' else '[]' end) run
				where c.repo = $1 and c.number = $2 and c.head_sha = $3 and c.updated_at < $22 and run->>'name' = $16))
				else approval_check_answered end,
			approval_check_asked_at = case when $21 and approval_check_asked_at < $22 then null else approval_check_asked_at end,
			review_decision = case when $14 then $24 else review_decision end,
			review_decision_head = case when $14 then $3 else review_decision_head end,
			labels = coalesce($25::text[], labels),
			`+unreadSet("$11", "$12", "$23")+`
		from stamp where repo = $1 and number = $2`,
		repo.full, p.Number, p.Head, p.Draft, p.UpdatedAt, keepStack, p.BaseRef, number, trunk, p.Cross, add, clear, refreshQueue, open,
		answered, r.approvalCheck.Name, checkID, checkApp, checkConclusion, checkCompleted, checkRead, started, causes, decision, p.Labels.names()); err != nil {
		return false, err
	}
	if err := writeWindowMergeableRead(ctx, tx, repo.full, p.Number, p.Head, p.BaseRef, p.Mergeable, started); err != nil {
		return false, err
	}
	if refreshQueue {
		if _, err := tx.Exec(ctx, `select pg_notify($1, $2)`, MergeWindowRefreshChannel, repo.full); err != nil {
			return false, err
		}
	}
	return true, tx.Commit(ctx)
}

func (r *WindowReconcile) headRow(ctx context.Context, repo windowRepo, p windowGitHubPull, open, wrote bool, cost *windowPassCost) error {
	var differs, linkOwed bool
	needsClaim := open && r.attributor.readsMergeBotClaims(repo.full)
	err := r.pool.QueryRow(ctx, `
		select `+windowHeadDisagrees+`,
			exists (select from pull_request_link_reads l where l.repo = lower($1) and l.number = $2)
		from pull_request_heads h
		where lower(h.repo) = lower($1) and h.number = $2 and h.state = 'open'
		limit 1`, repo.full, p.Number, p.Head, p.HeadRef, p.BaseRef, needsClaim, p.LastEditedAt).Scan(&differs, &linkOwed)
	stored := err == nil
	switch {
	case errors.Is(err, pgx.ErrNoRows):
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
	if stored && needsClaim && p.Body != nil {
		if claimed, err := r.storeListedClaim(ctx, repo, p); err != nil || claimed {
			return err
		}
	}
	take, spent, err := r.takeHeadRead(ctx, repo, p.Number, cost.heads)
	switch {
	case err != nil:
		return err
	case spent && cost.heads.ends:
		return errWindowHeadReadsSpent
	case !take && !spent:
		return nil
	}
	started, err := r.windowClock(ctx)
	if err != nil {
		return err
	}
	var read headRefresh
	if err = errWindowHeadReadsSpent; take {
		read, err = r.attributor.freshPullRequestHead(ctx, r.clock, r.pool, r.github, r.broker, nil, repo.gitHubName(), p.Number, r.clock.Now(), headReadMode{ownPullRequest: true})
	}
	failure := errors.Join(err, read.refusal)
	if failure != nil {
		marked := false
		if open {
			cause := fmt.Sprintf("the read of its head row failed: %v", failure)
			writeCtx, cancel := r.clock.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			if needsClaim {
				if _, claimErr := duty.ExecFenced(writeCtx, r.pool, windowClaimRetryOwed, repo.full, p.Number, p.Head, p.HeadRef,
					p.BaseRef, needsClaim, p.LastEditedAt, windowLinkRetryAfter, mergewindow.MergeWindowChannel); claimErr != nil {
					return errors.Join(failure, claimErr)
				}
			}
			apart, markErr := duty.CollectFenced(writeCtx, r.pool, pgx.RowTo[bool], `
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
				mergewindow.UnreadState, windowStoredCause(cause))
			if markErr != nil {
				return errors.Join(err, markErr)
			}
			if marked = slices.Contains(apart, true); marked {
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

// storeListedClaim answers whether it stored the claim that p's text names. It stores none where an
// event is newer than p, or where the text was edited after the last event that Dispatch stored:
// that edit's event was lost, or is still to come. The read of the row is a statement of its own
// after the lock, so that it sees the claim of an event that held the lock.
func (r *WindowReconcile) storeListedClaim(ctx context.Context, repo windowRepo, p windowGitHubPull) (bool, error) {
	tx, err := duty.BeginFenced(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return false, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if err := LockPullRequestHead(ctx, tx, repo.full, p.Number); err != nil {
		return false, err
	}
	var full string
	var eventAt time.Time
	err = tx.QueryRow(ctx, `
		select h.repo, h.event_at from pull_request_heads h
		where lower(h.repo) = lower($1) and h.number = $2 and h.state = 'open'
			and h.head_sha = $3 and h.head_ref = $4 and h.base_ref = $5
			and h.event_at <= $6 and h.event_at >= coalesce($7, h.event_at)
			and merge_bot_claimed_issue(h) is null
		limit 1`, repo.full, p.Number, p.Head, p.HeadRef, p.BaseRef, p.UpdatedAt, p.LastEditedAt).Scan(&full, &eventAt)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("read whether #%d lacks only its merge bot claim: %w", p.Number, err)
	}
	var key string
	var inRepo bool
	if p.HeadRepository != nil {
		name := p.HeadRepository.NameWithOwner
		key = dispatchClaimKey(*p.Body)
		inRepo = headInOwnRepository(repo.full, name) || headInOwnRepository(repo.gitHubName(), name)
	}
	if _, err := tx.Exec(ctx, storeWindowClaim, full, p.Number, key, inRepo, p.Head, eventAt, mergewindow.MergeWindowChannel); err != nil {
		return false, fmt.Errorf("store the merge bot claim of #%d: %w", p.Number, err)
	}
	return true, tx.Commit(ctx)
}

const windowHeadDisagrees = `h.head_sha <> $3 or h.head_ref <> $4 or h.base_ref <> $5
			or ($6 and merge_bot_claimed_issue(h, $7::timestamptz) is null)`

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

func (r *WindowReconcile) answerState(ctx context.Context, repo windowRepo, number int) error {
	_, err := duty.ExecFenced(ctx, r.pool, `
		update pull_request_window_facts set `+unreadSet("'{}'", "$3", "null")+`
		where repo = $1 and number = $2 and ($4 = any(unread) or unread_causes ? $4)`,
		repo.full, number, windowNames(mergewindow.UnreadState), mergewindow.UnreadState)
	return err
}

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

func lockParkableLinkReadsOf(ctx context.Context, tx pgx.Tx, repo string, numbers []int64) error {
	return store.ExecLockWait(ctx, tx, refs.PullRequestHeadsLock, repo, numbers)
}

func (r *WindowReconcile) parkLinkReads(ctx context.Context, repo windowRepo) error {
	tx, err := duty.BeginFenced(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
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
		if err := lockParkableLinkReadsOf(ctx, tx, repo.full, numbers); err != nil {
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

func (r *WindowReconcile) answerLinkRead(ctx context.Context, read windowLinkRead, answered bool) error {
	writeCtx, cancel := r.clock.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	var err error
	if answered {
		_, err = duty.ExecFenced(writeCtx, r.pool, `
			with ended as (
				delete from pull_request_link_reads where repo = $1 and number = $2 and generation = $3 returning repo
			)
			select pg_notify($4, '') from ended`,
			read.repo, read.number, read.generation, mergewindow.MergeWindowChannel)
	} else {
		_, err = duty.ExecFenced(writeCtx, r.pool, `
			update pull_request_link_reads set due_at = clock_timestamp() + $4::interval
			where repo = $1 and number = $2 and generation = $3 and due_at < 'infinity'`,
			read.repo, read.number, read.generation, windowLinkRetryAfter)
	}
	return err
}

func (r *WindowReconcile) readChecks(ctx context.Context, repo windowRepo, number int, head string, cost *windowPassCost) error {
	if cost.checked == nil {
		cost.checked = map[PullRequestKey]bool{}
	}
	cost.checked[PullRequestKey{Repo: repo.full, Number: number}] = true
	event := true
	if r.legacyCI != nil {
		var err error
		event, err = cievents.Serving(ctx, r.pool)
		if err != nil {
			return err
		}
	}
	held, err := r.windowChecksVersion(ctx, repo, number, head, event)
	if err != nil {
		return err
	}
	if !event {
		var state cistore.State
		var known bool
		askGitHubPage(ctx, r.clock, func(asked context.Context) ([]byte, int, http.Header, error) {
			state, known, err = r.legacyCI.Head(asked, repo.owner, repo.name, strconv.Itoa(number), head)
			return nil, 0, nil, err
		})
		if err == nil && known {
			_, err = recordLegacyWindowObservation(ctx, r.pool, repo.full, number, head, cistore.SummaryOf(state), func(tx pgx.Tx) error {
				return clearChecksReasons(ctx, tx, repo, number, true)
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
	record, view, err := readWindowRecord(ctx, r.pool, r.ci, repo.full, head, r.verdictAppID)
	if err == nil && record.Known {
		_, err = recordWindowObservation(ctx, r.pool, repo.full, number, head, view, func(tx pgx.Tx) error {
			return clearChecksReasons(ctx, tx, repo, number, false)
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

type windowChecksRow struct {
	found   bool
	version *int64
	legacy  bool
}

func (r *WindowReconcile) windowChecksVersion(ctx context.Context, repo windowRepo, number int, head string, event ...bool) (windowChecksRow, error) {
	row := windowChecksRow{legacy: len(event) != 0 && !event[0]}
	err := r.pool.QueryRow(ctx, `
		select version from `+row.table()+` where repo = $1 and number = $2 and head_sha = $3`,
		repo.full, number, head).Scan(&row.version)
	if errors.Is(err, pgx.ErrNoRows) {
		return row, nil
	}
	row.found = err == nil
	return row, err
}

func (row windowChecksRow) table() string {
	if row.legacy {
		return "pull_request_window_checks"
	}
	return "pull_request_event_window_checks"
}

const windowChecksVersionLock = `select version is not distinct from $4::bigint from pull_request_event_window_checks
	where repo = $1 and number = $2 and head_sha = $3 for update`

const windowFactsLock = `select from pull_request_window_facts where repo = $1 and number = $2 for update`

func lockWindowFacts(ctx context.Context, tx pgx.Tx, repo string, number int) error {
	return store.ExecLockWait(ctx, tx, windowFactsLock, repo, number)
}

const windowChecksCauses = `(coalesce(unread_causes, '{}'::jsonb)
	- array(select k from jsonb_object_keys(coalesce(unread_causes, '{}'::jsonb)) k where starts_with(k, $4)))
	|| case when $5::text is null then '{}'::jsonb else jsonb_build_object($3::text, $5::text) end`

const windowChecksCausesSet = `
		update pull_request_window_facts set unread_causes = ` + windowChecksCauses + `
		where repo = $1 and number = $2 and coalesce(unread_causes, '{}'::jsonb) is distinct from ` + windowChecksCauses

func (r *WindowReconcile) keepChecksFailure(ctx context.Context, repo windowRepo, number int, head string, held windowChecksRow, failure string) error {
	tx, err := duty.BeginFenced(ctx, r.pool, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if held.found {
		var unchanged bool
		statement := windowChecksVersionLock
		if held.legacy {
			statement = strings.Replace(statement, "pull_request_event_window_checks", held.table(), 1)
		}
		err := tx.QueryRow(ctx, statement, repo.full, number, head, held.version).Scan(&unchanged)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if !unchanged {
			return nil
		}
		if held.legacy {
			_, err = tx.Exec(ctx, `
				update pull_request_window_checks set unread = true
				where repo = $1 and number = $2 and head_sha = $3 and not unread`, repo.full, number, head)
		} else {
			_, err = tx.Exec(ctx, `
				update pull_request_event_window_checks set unread = true
				where repo = $1 and number = $2 and head_sha = $3 and not unread`, repo.full, number, head)
		}
		if err != nil {
			return err
		}
	} else {
		if err := lockWindowFacts(ctx, tx, repo.full, number); err != nil {
			return err
		}
		var inserted bool
		if err := tx.QueryRow(ctx, `
			select exists (select from `+held.table()+` where repo = $1 and number = $2 and head_sha = $3)`,
			repo.full, number, head).Scan(&inserted); err != nil {
			return err
		}
		if inserted {
			return nil
		}
	}
	if _, err := tx.Exec(ctx, windowChecksCausesSet,
		repo.full, number, windowChecksSourceCauseKey(head, held.legacy), windowChecksSourceCauseKey("", held.legacy), failure); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func clearChecksReasons(ctx context.Context, tx pgx.Tx, repo windowRepo, number int, legacy bool) error {
	_, err := tx.Exec(ctx, windowChecksCausesSet, repo.full, number, "", windowChecksSourceCauseKey("", legacy), nil)
	return err
}

func notifyFencedReviewRead(ctx context.Context, tx pgx.Tx, repo windowRepo, number int) error {
	_, err := tx.Exec(ctx, `
		select pg_notify($3, $1)
		where exists (select from pull_request_reviews r where r.repo = $1 and r.number = $2 and `+unconfirmedReview+`)
			and not exists (select from pull_request_window_facts where repo = $1 and number = $2 and $4 = any(unread))`,
		repo.full, number, MergeWindowRefreshChannel, mergewindow.UnreadReviews)
	return err
}

func askFencedApprovalCheckRead(ctx context.Context, tx pgx.Tx, repo windowRepo, number int) error {
	_, err := tx.Exec(ctx, `
		with asked as (
			update pull_request_window_facts set approval_check_asked_at = clock_timestamp()
			where repo = $1 and number = $2 and approval_check_asked_at is not null
			returning repo)
		select pg_notify($3, repo) from asked`,
		repo.full, number, MergeWindowRefreshChannel)
	return err
}

func (r *WindowReconcile) markUnread(ctx context.Context, repo windowRepo, number int, started time.Time, cause string, entries ...string) (bool, error) {
	tx, err := duty.BeginFenced(ctx, r.pool, pgx.TxOptions{})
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
	case slices.Contains(entries, mergewindow.UnreadReviews):
		err = notifyFencedReviewRead(ctx, tx, repo, number)
	}
	if err != nil {
		return false, err
	}
	return older, tx.Commit(ctx)
}

func nextWindowCursor(cursor *string, page windowPage) (*string, error) {
	if page.EndCursor == "" || (cursor != nil && *cursor == page.EndCursor) {
		return nil, errors.New("a page cursor did not advance")
	}
	return new(page.EndCursor), nil
}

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
			case pull.Number > 0 && refused == "headRepository":
				pull.Body = nil
				continue
			case refused == "files" || refused == "baseRefOid" || refused == "changedFiles" || refused == "additions" || refused == "deletions":
				if pull.Number <= 0 {
					return windowGraphQLRefusal(e)
				}
				pull.Files = nil
				continue
			case pull.Number <= 0 || refused != "stack" && refused != "approvalCheck":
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
			case pull != nil && refused == "files":
				continue
			case pull != nil && (refused == "stack" || refused == "approvalCheck"):
			case len(e.Path) == 2 && pull == nil:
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
		case *windowReadinessPagesRead:
			if !data.refuse(e) {
				return windowGraphQLRefusal(e)
			}
			continue
		default:
			return windowGraphQLRefusal(e)
		}
		if refused == "stack" {
			pull.StackUnread = true
			pull.leave(mergewindow.UnreadStack, e.answer())
		} else {
			pull.ApprovalCheckUnread = true
			pull.leave(mergewindow.UnreadApprovalCheck, e.answer())
		}
	}
	return nil
}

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
