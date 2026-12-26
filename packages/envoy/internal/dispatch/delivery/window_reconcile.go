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
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverystore"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// WindowReconcileInterval is the period of the merge window's bounded repair pass. A pass takes
// at most windowPassMost, which leaves windowPassMargin before the next tick.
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
	waitingReadiness    func()
	fileChoosing        func()
	rulesMu             sync.Mutex
	rulesCache          map[string]windowRulesRead
	approvalCheck       mergewindow.ApprovalCheck
	selection           string
	mergeableReadSince  time.Time
	mergeableLiveWindow time.Duration
	mergeableMore       bool
	events              WindowEventFeed
	verdictAppID        string
}

// NewWindowReconcile builds the reconcile of repos, reading each head's checks from ci, Dispatch's
// CI record (cievents.StoreReader in the server). A nil logger is the default logger. Its
// attributor, until WithHeads gives it the process's own, is one of its own whose merge window is
// repos (Attributor.WithMergeWindow).
func NewWindowReconcile(pool *store.Pool, github *githubapp.Client, ci cievents.Reader, repos []string, logger *slog.Logger) *WindowReconcile {
	return &WindowReconcile{pool: pool, github: github, ci: ci, repos: slices.Clone(repos), logger: cmp.Or(logger, slog.Default()),
		attributor: NewAttributor().WithMergeWindow(repos), clock: clock.Real(),
		selection: windowPullSelection, mergeableLiveWindow: processes.LiveWindow}
}

// WithHeads has the reconcile write the head rows it writes (headRow) by the process's own
// attribution, with its merge window, and append their attribution events through broker.
func (r *WindowReconcile) WithHeads(attributor *Attributor, broker *events.Broker) *WindowReconcile {
	r.attributor, r.broker = attributor, broker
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
	openPages                                      int
	headsWritten, headsRepaired, linkedHeadsRead   int
	filesRead, filesCapped, filesFailed, filesLeft int
	filesChoosing, filesLongest                    time.Duration
	github, wait                                   time.Duration
	requests                                       githubapp.RequestCounter
	unread                                         map[deliverydata.PullRequestKey]map[string]string

	queryShare                             time.Duration
	readinessRules                         map[windowReadinessRuleKey]windowReadinessRuleResult
	readinessReviewFences                  map[string]map[int]windowReadinessReviewFences
	readinessSubjects, readinessCandidates int
	readinessRuleReads                     int
	readinessRuleTime                      time.Duration
}

func (c *windowPassCost) leftUnread(repo string, number int, cause string, facts ...string) {
	pull := deliverydata.PullRequestKey{Repo: repo, Number: number}
	if c.unread == nil {
		c.unread = map[deliverydata.PullRequestKey]map[string]string{}
	}
	if c.unread[pull] == nil {
		c.unread[pull] = map[string]string{}
	}
	for _, fact := range facts {
		c.unread[pull][fact] = cause
	}
}

func (r *WindowReconcile) logUnread(cost *windowPassCost) {
	pulls := slices.SortedFunc(maps.Keys(cost.unread), func(a, b deliverydata.PullRequestKey) int {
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
	windowFileReadsLeast    = 35 * time.Second
	windowFileChooseTimeout = 10 * time.Second
	windowPassMost          = windowPassTimeout + windowFileChooseTimeout + windowFileReadsLeast
	windowPassMargin        = WindowReconcileInterval - windowPassMost
	windowWakeGap           = 2 * time.Second
	windowHeadReads         = 20
	windowLinkRetryAfter    = time.Minute
)

// Run runs the reconcile until ctx ends. The ordinary repair passes and refreshes share one
// woken loop (duty.RunWoken) and one lease; attempts on that loop start at least windowWakeGap
// apart. The schedule and retries use the reconcile's clock.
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
//     the CI intake's ask of a read of the approval check (CIWindow.RecordHead) notify, and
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
//   - With readiness enabled and the event feed wired, splitReadinessWake gives each wake to
//     the ordinary loop and a separate bounded reader under repairLeases. It repairs observed
//     subjects without waiting for the ordinary census and never advances the coverage clock.
//   - With readiness enabled, runGitHubReadinessSweep uses sweepLeases on its own schedule.
//     Only a complete sweep advances repository coverage.
func (r *WindowReconcile) Run(ctx context.Context, leases, repairLeases, sweepLeases duty.Leases, wake <-chan struct{}) {
	if r == nil || len(r.repos) == 0 {
		return
	}
	if len(r.readiness) != 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		if r.events != nil && wake != nil {
			wake = r.splitReadinessWake(ctx, repairLeases, wake)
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
// caller (mergewindow.GitHubCaller). Run calls it under the lease; a caller that runs no Run, a
// test harness, may call it directly.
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
		queueDue, approvals, err := deliverystore.ReadWindowRefreshDue(ctx, r.pool, full, mergewindow.UnreadReviews)
		if err != nil {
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
			"files_read", cost.filesRead, "files_capped", cost.filesCapped, "files_failed", cost.filesFailed, "files_left", cost.filesLeft, "requests", requests)
	}
	return errors.Join(errs...)
}

func (r *WindowReconcile) refreshReads(ctx context.Context, repo windowRepo, asks windowApprovalCheckAsks, approvals []int, queueDue bool, catchUp *[]windowFileBatch, cost *windowPassCost) []error {
	var errs []error
	failed := func(what string, err error) bool {
		errs = append(errs, fmt.Errorf("merge window %s %s: %w", what, repo.full, err))
		_, limited := githubapp.AsRateLimit(err)
		return limited || ctx.Err() != nil
	}
	var deferred []PullRequestHead
	if direct := asks.with(approvals); len(direct) > 0 {
		err := r.readDirect(ctx, repo, direct, cost)
		if answerErr := r.answerApprovalCheckAsks(ctx, repo.full, asks, cost); answerErr != nil {
			errs = append(errs, fmt.Errorf("merge window approval check reads %s: %w", repo.full, answerErr))
		}
		if err != nil && failed("approvals", err) {
			return errs
		}
		if err := r.readApprovedFiles(ctx, repo, direct, &deferred, cost); err != nil && failed("approved pull requests' files", err) {
			cost.filesLeft += len(deferred)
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

type windowApprovalCheckAsks struct {
	numbers []int
	at      []time.Time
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
	held, err := deliverystore.ReadWindowApprovalAsks(ctx, r.pool, repo)
	if err != nil {
		return asks, err
	}
	for _, ask := range held {
		asks.numbers, asks.at = append(asks.numbers, ask.Number), append(asks.at, ask.At)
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
		if failure := cost.unread[deliverydata.PullRequestKey{Repo: repo, Number: number}][mergewindow.UnreadReviews]; failure != "" {
			causes[number] = "the read of it failed: " + failure
		}
		stored[i] = windowStoredCause(causes[number])
	}
	writeCtx, cancel := r.clock.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	marked, err := deliverystore.AnswerWindowApprovalAsks(writeCtx, r.pool,
		repo, asks.numbers, asks.at, windowNames(mergewindow.UnreadApprovalCheck), windowNames(), mergewindow.UnreadApprovalCheck, stored)
	if err != nil {
		return err
	}
	for _, number := range marked {
		cost.leftUnread(repo, number, causes[number], mergewindow.UnreadApprovalCheck)
	}
	return err
}

func (r *WindowReconcile) markApprovalsUnread(ctx context.Context, cost *windowPassCost, cause string, repos ...string) error {
	writeCtx, cancel := r.clock.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	marked, err := deliverystore.MarkWindowApprovalsUnread(writeCtx, r.pool,
		repos, windowNames(mergewindow.UnreadReviews), windowNames(), mergewindow.UnreadReviews,
		windowCauses(cause, mergewindow.UnreadReviews), windowStoredCause(cause))
	if err != nil {
		return err
	}
	for _, pull := range marked {
		cost.leftUnread(pull.Repo, pull.Number, cause, mergewindow.UnreadReviews)
	}
	return nil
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
// remain sequential and their queries use the bulk GraphQL slot. A failure does not stop
// another unless the deadline ends. A repository
// the deadline left unstarted is a failure of the pass, logged as not started, while file reads
// their end left undone are none. Each repository logs its result and failed stage; the pass's line
// counts the repositories read completely (complete); every call is counted under the window
// caller.
func (r *WindowReconcile) Pass(ctx context.Context) error {
	return r.sweep(ctx, true)
}

func (r *WindowReconcile) repositoriesByAttempt(ctx context.Context) ([]string, error) {
	return deliverystore.WindowRepositoriesByAttempt(ctx, r.pool, r.repos)
}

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
	ctx = cost.requests.Observe(ctx, repo.full)
	prior, codeOwnersOwed, baseMoved, unknownBase, unknownReads, err := deliverystore.ReadWindowRepositoryPrior(ctx, r.pool, full)
	if err != nil {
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
		if _, err := markWindowLostBaseMove(ctx, r.pool, full, queue.branch, prior); err != nil {
			return whole, err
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
	owedRead := true
	if whole {
		if stage, err = r.completePullRequests(ctx, repo, rules, cost); err != nil {
			return whole, err
		}
	} else {
		stage = "repairs"
		if owedRead, err = r.repairPullRequests(ctx, repo, r.approvalCheck.CheckMode(rules.required), cost); err != nil {
			return whole, err
		}
	}
	complete := whole
	stage = "code owners"
	readFile := complete || codeOwnersOwed
	codeOwnersRead, err := r.readCodeOwners(ctx, repo, queue.base, rules, readFile, cost)
	if err != nil {
		return whole, err
	}
	stage = "prune files"
	if err := r.pruneWindowFiles(ctx, repo); err != nil {
		return whole, err
	}
	if !complete {
		owedRead = owedRead && (codeOwnersRead || !codeOwnersOwed)
	}
	stage = "prune checks"
	if err := deliverystore.PruneWindowChecks(ctx, r.pool, true,
		full, queue.started, windowReplayHorizon); err != nil {
		return whole, err
	}
	if err := deliverystore.PruneClosedWindowRepairs(ctx, r.pool, full); err != nil {
		return whole, err
	}
	unknown := false
	if complete && (baseMoved || retrying) {
		stage = "unanswered mergeability"
		if unknown, err = deliverystore.WindowMergeableUnknown(ctx, r.pool, full, queue.started); err != nil {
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
	if err := deliverystore.PruneWindowChecks(ctx, r.pool, false,
		full, queue.started, windowReplayHorizon); err != nil {
		return whole, err
	}
	apps := rules.checkApps
	if apps == nil {
		apps = map[string][]int64{}
	}
	reviews := rules.reviews
	stage = "record repository"
	err = deliverystore.WriteWindowRepository(ctx, r.pool,
		full, queue.branch, queue.base, rules.required, readAt, prior, apps, rules.mergeQueue,
		reviews.Approvals, reviews.CodeOwners, reviews.LastPushApproval, reviews.ThreadResolution, reviews.RequiredReviewers, codeOwnersRead,
		complete, queue.started, unknown, queue.private)
	return whole, err
}

func (r *WindowReconcile) completePullRequests(ctx context.Context, repo windowRepo, rules windowRulesRead, cost *windowPassCost) (string, error) {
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
	retainedErr := r.readRetained(ctx, repo, seen, r.approvalCheck.CheckMode(rules.required), cost)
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

type windowGraphQLError struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Path    []any  `json:"path"`
}

func (r *WindowReconcile) query(ctx context.Context, repo windowRepo, query string, vars map[string]any, dest any, cost *windowPassCost) (time.Time, error) {
	token, err := r.github.RepositoryToken(ctx, repo.owner, repo.name)
	if err != nil {
		if ctx.Err() != nil {
			err = fmt.Errorf("installation token before POST /graphql: %w", err)
		}
		return time.Time{}, err
	}
	var started time.Time
	body, status, header, err := askGitHubGraphQLPage(ctx, r.clock, func(asked context.Context) ([]byte, int, http.Header, githubapp.GraphQLTimes, error) {
		at, err := r.windowClock(asked)
		if err != nil {
			started = time.Time{}
			return nil, 0, nil, githubapp.GraphQLTimes{}, err
		}
		started = at
		body, status, header, times, err := r.github.GraphQLTimed(asked, token, query, vars, cost.lane)
		if times.Sent {
			cost.queries++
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

func windowGraphQLRefusal(e windowGraphQLError) error {
	return fmt.Errorf("window GraphQL %s: %s", e.Type, e.Message)
}

func (e windowGraphQLError) answer() string {
	return fmt.Sprintf("GitHub answered %s: %s", e.Type, e.Message)
}

func (r *WindowReconcile) windowClock(ctx context.Context) (time.Time, error) {
	return deliverystore.WindowClock(ctx, r.pool)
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
	ReadinessBase  *struct {
		Target windowReadinessOID `json:"target"`
	} `json:"baseRef"`
	ReadinessHead       json.RawMessage            `json:"readinessHead"`
	ReadinessMerge      *windowReadinessMerge      `json:"potentialMergeCommit"`
	Reviews             windowReviews              `json:"latestOpinionatedReviews"`
	Stack               *windowStack               `json:"stack"`
	StackUnread         bool                       `json:"-"`
	ReviewsUnread       bool                       `json:"-"`
	ApprovalCheck       *windowApprovalCheckAnswer `json:"approvalCheck"`
	ApprovalCheckUnread bool                       `json:"-"`
	Causes              map[string]string          `json:"-"`
	Refused             string                     `json:"-"`
	Labels              *windowLabels              `json:"labels"`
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
		PullRequests  *struct {
			PageInfo windowPage         `json:"pageInfo"`
			Nodes    []windowGitHubPull `json:"nodes"`
		} `json:"pullRequests"`
	} `json:"repository"`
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

func (r *WindowReconcile) readOpen(ctx context.Context, repo windowRepo, cost *windowPassCost) (seen map[int]bool, err error) {
	query := `query($owner:String!,$name:String!,$cursor:String){repository(owner:$owner,name:$name){nameWithOwner pullRequests(states:OPEN,first:100,after:$cursor){pageInfo{hasNextPage endCursor} nodes{` + r.selection + `}}}rateLimit{cost}}`
	seen = map[int]bool{}
	every := slices.Contains(r.every, repo.full)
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
			if !every && !pull.approved() && !pull.Reviews.PageInfo.HasNextPage {
				continue
			}
			wrote, err := r.readPull(ctx, answered, pull, started, cost)
			if !wrote && err == nil {
				var marked bool
				marked, err = deliverystore.WindowReviewsUnread(ctx, r.pool, answered.full, pull.Number, mergewindow.UnreadReviews)
				if err != nil {
					err = fmt.Errorf("read whether #%d's reviews are marked unread: %w", pull.Number, err)
				} else if marked {
					continue
				}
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

func (r *WindowReconcile) readRetained(ctx context.Context, repo windowRepo, seen map[int]bool, checkMode bool, cost *windowPassCost) error {
	retained, err := deliverystore.ReadRetainedWindowHeads(ctx, r.pool, repo.full, mergewindow.UnreadReviews,
		mergewindow.UnreadApprovalCheck, r.approvalCheck.Name, checkMode, slices.Contains(r.every, repo.full))
	if err != nil {
		return err
	}
	return r.readDirect(ctx, repo, slices.DeleteFunc(retained, func(n int) bool { return seen[n] }), cost)
}

func (r *WindowReconcile) readDirect(ctx context.Context, repo windowRepo, numbers []int, cost *windowPassCost) error {
	const perQuery = 20
	var failed []error
	for start := 0; start < len(numbers); start += perQuery {
		batch := numbers[start:min(start+perQuery, len(numbers))]
		vars := map[string]any{"owner": repo.owner, "name": repo.name}
		var declared, fields strings.Builder
		for i, number := range batch {
			fmt.Fprintf(&declared, ",$n%d:Int!", i)
			fmt.Fprintf(&fields, " p%d:pullRequest(number:$n%d){%s}", i, i, r.selection)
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
				return errors.Join(append(failed, err, r.markReviewsUnread(ctx, repo, cost, err.Error(), numbers[start:]...))...)
			}
			failed = append(failed, err, r.markReviewsUnread(ctx, repo, cost, err.Error(), batch...))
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
				continue
			}
			if pull.Number != number {
				err := fmt.Errorf("the direct read of #%d answered #%d", number, pull.Number)
				return errors.Join(append(failed, err, r.markReviewsUnread(ctx, repo, cost, err.Error(), numbers[start+i:]...))...)
			}
			if _, err := r.readPull(ctx, answered, *pull, started, cost); err != nil {
				failed = append(failed, err)
				if _, limited := githubapp.AsRateLimit(err); limited || ctx.Err() != nil {
					return errors.Join(append(failed, r.markReviewsUnread(ctx, repo, cost, windowReadStopped(number, err), rest...))...)
				}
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
	err := deliverystore.MarkWindowReviewsUnread(writeCtx, r.pool,
		repo.full, numbers, windowNames(mergewindow.UnreadReviews), windowNames(), windowCauses(cause, mergewindow.UnreadReviews),
		mergewindow.UnreadReviews, windowStoredCause(cause))
	return err
}

func (r *WindowReconcile) readPull(ctx context.Context, repo windowRepo, p windowGitHubPull, started time.Time, cost *windowPassCost) (bool, error) {
	failed := r.finishWindowReviews(ctx, repo, &p, "", cost)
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

func (r *WindowReconcile) finishWindowReviews(ctx context.Context, repo windowRepo, p *windowGitHubPull, head string, cost *windowPassCost) error {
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
		next, failed = r.nextWindowReviewPage(ctx, repo, p.Number, *cursor, head, cost)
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

func (r *WindowReconcile) nextWindowReviewPage(ctx context.Context, repo windowRepo, number int, cursor, head string, cost *windowPassCost) (*windowGitHubPull, error) {
	identity, nodes := "", windowReviewNodes
	if head != "" {
		identity, nodes = "headRefOid ", windowReadinessReviewNodes
	}
	var data struct {
		Repository *struct {
			Pull *windowGitHubPull `json:"pullRequest"`
		} `json:"repository"`
	}
	if _, err := r.query(ctx, repo, `query($owner:String!,$name:String!,$number:Int!,$cursor:String!){repository(owner:$owner,name:$name){pullRequest(number:$number){`+identity+`latestOpinionatedReviews(`+windowReviewArgs+`,after:$cursor){`+nodes+`}}}rateLimit{cost}}`,
		map[string]any{"owner": repo.owner, "name": repo.name, "number": number, "cursor": cursor}, &data, cost); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("read reviews of #%d: %w", number, err)
		}
		return nil, err
	}
	if data.Repository == nil {
		return nil, nil
	}
	if p := data.Repository.Pull; head != "" && p != nil {
		if p.Head != head {
			return nil, fmt.Errorf("GitHub answered reviews at head %q, not %q", p.Head, head)
		}
		if p.Reviews.Nodes == nil {
			return nil, errors.New("GitHub answered no review nodes")
		}
	}
	return data.Repository.Pull, nil
}

func (r *WindowReconcile) writePull(ctx context.Context, repo windowRepo, p windowGitHubPull, open bool, started time.Time, checkRun *mergewindow.ApprovalCheckRun, checkAnswered bool) (wrote bool, err error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	inserted, err := deliverystore.InsertWindowPull(ctx, tx, repo.full, p.Number, p.Head)
	if err != nil {
		return false, err
	}
	older, queueBaseChanged, headApart, err := deliverystore.LockWindowPull(ctx, tx, repo.full, p.Number, started, p.BaseRef, p.Head)
	if err != nil {
		return false, err
	}
	if !older && !inserted {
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
		if err := deliverystore.DeleteWindowReviews(ctx, tx, repo.full, p.Number); err != nil {
			return false, err
		}
	}
	if open && reviewsRead {
		for _, review := range p.Reviews.Nodes {
			if !review.opinion() {
				continue
			}
			if err := writeWindowReview(ctx, tx, deliverydata.PullRequestReview{Repo: repo.full, Number: p.Number, Reviewer: review.Author.Login,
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
	if err := deliverystore.WriteWindowPull(ctx, tx,
		repo.full, p.Number, p.Head, p.Draft, p.UpdatedAt, keepStack, p.BaseRef, number, trunk, p.Cross, add, clear, refreshQueue, open,
		answered, r.approvalCheck.Name, checkID, checkApp, checkConclusion, checkCompleted, checkRead, started, causes, decision, p.Labels.names()); err != nil {
		return false, err
	}
	if err := writeWindowMergeableRead(ctx, tx, repo.full, p.Number, p.Head, p.BaseRef, p.Mergeable, started); err != nil {
		return false, err
	}
	if refreshQueue {
		if err := deliverystore.NotifyWindow(ctx, tx, MergeWindowRefreshChannel, repo.full); err != nil {
			return false, err
		}
	}
	return true, tx.Commit(ctx)
}

func (r *WindowReconcile) headRow(ctx context.Context, repo windowRepo, p windowGitHubPull, open, wrote bool, cost *windowPassCost) error {
	needsClaim := open && r.attributor.readsMergeBotClaims(repo.full)
	stored, differs, linkOwed, err := deliverystore.WindowHeadDifference(ctx, r.pool, repo.full, p.Number, p.Head, p.HeadRef, p.BaseRef, needsClaim, p.LastEditedAt)
	switch {
	case err != nil:
		return err
	case !stored:
		if !open {
			return nil
		}
	case !wrote || linkOwed:
		return nil
	case open && (!differs || p.Head == "" || p.HeadRef == "" || p.BaseRef == ""):
		return nil
	}
	started, err := r.windowClock(ctx)
	if err != nil {
		return err
	}
	read, err := r.attributor.freshPullRequestHead(ctx, r.clock, r.pool, r.github, r.broker, nil, repo.gitHubName(), p.Number, r.clock.Now(), headReadMode{ownPullRequest: true})
	failure := errors.Join(err, read.refusal)
	if failure != nil {
		marked := false
		if open {
			cause := fmt.Sprintf("the read of its head row failed: %v", failure)
			writeCtx, cancel := r.clock.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			if needsClaim {
				if claimErr := deliverystore.OweWindowClaimRetry(writeCtx, r.pool, repo.full, p.Number, p.Head, p.HeadRef,
					p.BaseRef, needsClaim, p.LastEditedAt, windowLinkRetryAfter, mergewindow.MergeWindowChannel); claimErr != nil {
					return errors.Join(failure, claimErr)
				}
			}
			var markErr error
			marked, markErr = deliverystore.MarkApartWindowUnread(writeCtx, r.pool,
				repo.full, p.Number, p.Head, started, windowNames(mergewindow.UnreadState), windowCauses(cause, mergewindow.UnreadState),
				mergewindow.UnreadState, windowStoredCause(cause))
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
		err = deliverystore.NotifyWindowHeadAnswer(ctx, r.pool,
			repo.full, p.Number, p.Head, p.HeadRef, p.BaseRef, mergewindow.MergeWindowChannel, MergeWindowRefreshChannel)
	}
	return err
}

func (r *WindowReconcile) answerState(ctx context.Context, repo windowRepo, number int) error {
	return deliverystore.AnswerWindowState(ctx, r.pool, repo.full, number, windowNames(mergewindow.UnreadState), mergewindow.UnreadState)
}

func lockParkableLinkReadsOf(ctx context.Context, tx pgx.Tx, repo string, numbers []int64) error {
	return deliverystore.LockParkableWindowHeads(ctx, tx, repo, numbers)
}

func (r *WindowReconcile) parkLinkReads(ctx context.Context, repo windowRepo) error {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	numbers, err := deliverystore.ParkableWindowLinkReads(ctx, tx, repo.full)
	if err != nil {
		return err
	}
	if len(numbers) > 0 {
		if err := lockParkableLinkReadsOf(ctx, tx, repo.full, numbers); err != nil {
			return err
		}
		if err := deliverystore.ParkWindowLinkReads(ctx, tx, repo.full, numbers); err != nil {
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
	owed, err := deliverystore.ReadWindowLinkedHeads(ctx, r.pool, repo.full, started, all, windowHeadReads)
	if err != nil {
		return err
	}
	for _, read := range owed {
		if read.HeadRepo == "" {
			if err := r.answerLinkRead(ctx, read, true); err != nil {
				return err
			}
			continue
		}
		attributed, err := r.attributor.refreshPullRequestHead(ctx, r.clock, r.pool, r.github, r.broker, read.HeadRepo, read.Number, r.clock.Now(), true)
		if _, limited := githubapp.AsRateLimit(err); limited {
			return err
		}
		if ctx.Err() != nil {
			return errors.Join(err, ctx.Err())
		}
		switch {
		case err != nil:
			r.logger.Warn("dispatch: merge window reconcile: read a pull request an issue link changed",
				"repo", read.HeadRepo, "number", read.Number, "error", err)
		case !attributed:
			r.logger.Warn("dispatch: merge window reconcile: GitHub answered a pull request an issue link changed with nothing to attribute",
				"repo", read.HeadRepo, "number", read.Number)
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
	return deliverystore.NotifyMoreWindowLinked(ctx, r.pool, repo.full, started, MergeWindowRefreshChannel)
}

func (r *WindowReconcile) answerLinkRead(ctx context.Context, read deliverydata.WindowLinkRead, answered bool) error {
	writeCtx, cancel := r.clock.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	if answered {
		return deliverystore.AnswerWindowLinkRead(writeCtx, r.pool, true, read.Repo, read.Number, read.Generation, mergewindow.MergeWindowChannel)
	}
	return deliverystore.AnswerWindowLinkRead(writeCtx, r.pool, false, read.Repo, read.Number, read.Generation, windowLinkRetryAfter)
}

func (r *WindowReconcile) readChecks(ctx context.Context, repo windowRepo, number int, head string, cost *windowPassCost) error {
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

func (r *WindowReconcile) windowChecksVersion(ctx context.Context, repo windowRepo, number int, head string, event ...bool) (deliverydata.WindowChecksRow, error) {
	return deliverystore.ReadWindowChecksVersion(ctx, r.pool, repo.full, number, head, len(event) != 0 && !event[0])
}

func lockWindowFacts(ctx context.Context, tx pgx.Tx, repo string, number int) error {
	return deliverystore.LockWindowFacts(ctx, tx, repo, number)
}

func (r *WindowReconcile) keepChecksFailure(ctx context.Context, repo windowRepo, number int, head string, held deliverydata.WindowChecksRow, failure string) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if held.Found {
		found, unchanged, err := deliverystore.LockWindowChecksVersion(ctx, tx, held, repo.full, number, head, held.Version)
		if err != nil {
			return err
		}
		if !found || !unchanged {
			return nil
		}
		if err := deliverystore.MarkWindowChecksUnread(ctx, tx, held.Legacy, repo.full, number, head); err != nil {
			return err
		}
	} else {
		if err := lockWindowFacts(ctx, tx, repo.full, number); err != nil {
			return err
		}
		inserted, err := deliverystore.WindowChecksExists(ctx, tx, held.Legacy, repo.full, number, head)
		if err != nil {
			return err
		}
		if inserted {
			return nil
		}
	}
	if err := deliverystore.WriteWindowChecksCauses(ctx, tx,
		repo.full, number, windowChecksSourceCauseKey(head, held.Legacy), windowChecksSourceCauseKey("", held.Legacy), failure); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func clearChecksReasons(ctx context.Context, tx pgx.Tx, repo windowRepo, number int, legacy bool) error {
	return deliverystore.WriteWindowChecksCauses(ctx, tx, repo.full, number, "", windowChecksSourceCauseKey("", legacy), nil)
}

func notifyFencedReviewRead(ctx context.Context, tx pgx.Tx, repo windowRepo, number int) error {
	return deliverystore.NotifyFencedWindowReview(ctx, tx, repo.full, number, MergeWindowRefreshChannel, mergewindow.UnreadReviews)
}

func askFencedApprovalCheckRead(ctx context.Context, tx pgx.Tx, repo windowRepo, number int) error {
	return deliverystore.AskFencedWindowApproval(ctx, tx, repo.full, number, MergeWindowRefreshChannel)
}

func (r *WindowReconcile) markUnread(ctx context.Context, repo windowRepo, number int, started time.Time, cause string, entries ...string) (bool, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	found, older, err := deliverystore.LockWindowUnread(ctx, tx, repo.full, number, started)
	if err != nil || !found {
		return false, err
	}
	switch {
	case older:
		err = deliverystore.MarkWindowUnread(ctx, tx, repo.full, number, windowNames(entries...), windowNames(), windowCauses(cause, entries...))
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
