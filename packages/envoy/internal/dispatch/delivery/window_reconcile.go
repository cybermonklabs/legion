package delivery

// The merge window runs a bounded repair pass at startup and every WindowReconcileInterval.
// GitHub's events supply the window's facts. Each pass reads the merge queue, checks the branch
// rules and normally selects a bounded set of pull requests that need repair, including unread
// reviews and approval checks (windowRepairsDue). It reads the repository whole if it has never
// done so, a gap was recorded since the last complete read began, or the base moved. After a base
// move, a complete read can owe a bounded number of retries if GitHub still reports unknown mergeability.
// The slow reconcile makes a complete read due after an hour of repair periods or an hour on the
// database clock. This covers losses that leave no recorded gap (windowColdStartOwed).
//
// A complete read lists open pull requests and directly reads retained ones the list did not
// record. It records the listed pull requests with an approval at any commit. For repositories
// in WithEveryPullRequest, it records every open pull request the list answers and directly
// reads each open head row the list did not answer. A pull request read asks for reviews by
// accounts that can write to the repository (writersOnly). For approved pull requests and those
// with an approval check run read at their head, it takes the checks from the listener's CI
// record. When configured, it also reads GitHub's runs of the approval check at that head.
// A pull request read can repair a missing or disagreeing head row (headRow). Both kinds of pass
// also read heads owed by issue link changes (readLinkedHeads).
//
// A failed repository read leaves its previous read_at, which may be from a bounded repair.
// When the queue read fails, the last observed membership stays unread. An unusable pull request
// read marks its facts unread and leaves the rest. A queue entry with no pull request
// leaves the queue place of other queued rows unread. A review with no author, commit or time is
// no opinion and is left out. Each unread mark keeps the answer that left its fact unread, GitHub's
// own or the read's failure (unread_causes, unreadSet), which the window's status names beside the
// fact, and each pass and refresh logs one WARN line for each pull request a read left a fact of
// unread (logUnread).
//
// Between passes, an event that asks for a read wakes a refresh (Refresh, from Run), under the same
// lease and deadline as a pass. Its queries use the targeted slot instead of the bulk slot:
// for each repository in turn, it reads
// directly each pull request with an unconfirmed approval, or a settlement's ask of a read of the
// approval check, then that repository's merge queue where a
// queue move is due (window_queue.go), then each pull request an issue link owes the window a read
// of. A refresh that stops leaves each approval it did not read unknown, and each link's read it
// did not end owed.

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

// WindowReconcileInterval is the period of the merge window's bounded repair pass. A pass takes
// at most windowPassMost, which leaves windowPassMargin before the next tick.
const WindowReconcileInterval = 5 * time.Minute

// windowRulePages is the most pages of a branch's rules a pass reads: GitHub answers 100 rules a
// page, and a branch with more than a thousand is no answer the window can use.
const windowRulePages = 10

// windowReviewPages bounds each read of current opinions, including its first page. GitHub
// answers 20 a page. A read that would go further leaves reviews unread rather than silently
// discard an opinion or consume the whole pass.
const windowReviewPages = 10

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
	every []string
	// readiness is the subset that also gets independent GitHub readiness observations.
	readiness []string
	logger    *slog.Logger
	// attributor and broker write the head row of a pull request no event reached (headRow), and
	// read a pull request an issue link changed (readLinkedHeads): the process's own, which
	// WithHeads hands over, else an attributor of its own and no broker.
	attributor *Attributor
	broker     *events.Broker
	// clock is the time the reconcile reads and waits on: the deadline of a Pass's repository
	// reads and of a Refresh (windowPassTimeout), the choosing and the end of a Pass's file reads
	// (windowFileChooseTimeout, windowFileReadsLeast), the bound of a second on
	// the write after a failed read (markReviewsUnread, markApprovalsUnread, answerApprovalCheckAsks,
	// readQueue, readPull) and on a link read's end (answerLinkRead), a pass's time in its log line,
	// Run's due times, its retries and its woken loop's timer and gaps (duty.WokenLoop.Clock), and a
	// head row's refresh and a linked pull request's read, each one's moment and the waits between
	// its page reads' tries (headRow, readLinkedHeads). clock.Real, which NewWindowReconcile gives
	// it; a test sets a clocktest.Fake, on which a wait or a deadline passes only where the test
	// moves the fake. The write fences read the database's clock instead (windowClock), which every
	// event write stamps. The client measures each GraphQL request and slot wait on its own
	// clock (githubapp.Client.GraphQLTimed).
	clock clock.Clock
	// waiting is told each time Run's woken loop is about to wait (duty.WokenLoop.Waiting): the
	// moment its one timer is armed for. Nil in production; a test reads through it where the
	// loop's timer stands.
	waiting func(at time.Time, ok bool)
	// waitingReadiness is a test hook called when the targeted readiness reader goes idle.
	waitingReadiness func()
	// fileChoosing runs before a pass chooses the pull requests whose changed files it will read
	// (readPassFiles). Nil in production; a test moves its clock there to exercise the choosing
	// deadline (windowFileChooseTimeout).
	fileChoosing func()
	rulesMu      sync.Mutex
	rulesCache   map[string]windowRulesRead // One entry per configured repository.
	// approvalCheck is the deployment's approval check (WithApprovalCheck), Name "" for none, and
	// selection what the list and the direct read ask of each pull request: windowPullSelection,
	// and GitHub's runs of that check where one is configured (windowApprovalCheckSelection).
	approvalCheck       mergewindow.ApprovalCheck
	selection           string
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
		attributor: NewAttributor().WithMergeWindow(repos), clock: clock.Real(),
		selection: windowPullSelection, mergeableLiveWindow: processes.LiveWindow}
}

// WithHeads has the reconcile write the head rows it writes (headRow) by the process's own
// attribution, with its merge window, and append their attribution events through broker.
func (r *WindowReconcile) WithHeads(attributor *Attributor, broker *events.Broker) *WindowReconcile {
	r.attributor, r.broker = attributor, broker
	return r
}

// WithApprovalCheck has the reconcile read check, the deployment's approval check
// (DISPATCH_MERGE_WINDOW_APPROVAL_CHECK and DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID), from GitHub's
// check runs in the fields of each pull request's reviews (windowApprovalCheckSelection), and
// write it with them (writePull). In a repository whose rules require it, it also reads the pull
// requests the head's checks name a run of it for (readRetained) and those a settlement asks a read
// of (Refresh). Name "" reads nothing more, and asks GitHub what a reconcile without it asks.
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
	lane                                      githubapp.GraphQLLane
	queries, checksUnread, queueEntriesUnread int
	missingPullAliases                        int
	points                                    int64
	// openPages counts answered pages of GitHub's list of open pull requests.
	openPages int
	// headsWritten is the head rows read for a pull request that had none, headsRepaired the open
	// rows read again because the window's read of the pull request disagreed with them or found
	// it closed or merged, and linkedHeadsRead the rows read for an issue link (readLinkedHeads).
	// They count attribution lookups that returned without error, not all HTTP requests or retries.
	headsWritten, headsRepaired, linkedHeadsRead int
	// filesRead is the pull requests whose changed files a file read recorded whole
	// (readHeadsFiles), filesCapped those it recorded unread because GitHub counts more files than
	// the 3,000 it lists or a page passes the bound, so their code owners stay unread, filesFailed
	// those whose read failed on its own, its bound among the reasons, and filesLeft those chosen and
	// not read once a rate limit or the end of the reads stopped them, the one they cut and those of
	// a repository they never reached among them. None of them is the `unread` of a pull request's
	// facts.
	filesRead, filesCapped, filesFailed, filesLeft int
	// filesChoosing is the time a pass spent choosing changed-file reads, on the reconcile's
	// clock. filesLongest is the longest read that recorded its list.
	filesChoosing, filesLongest time.Duration
	github, wait                time.Duration
	requests                    githubapp.RequestCounter
	// unread is, by pull request, each fact a read left unread and the whole answer that left it
	// so, for one WARN line of each pull request (WindowReconcile.logUnread).
	unread map[PullRequestKey]map[string]string

	// queryShare is this reader's GraphQL time allowance per minute, zero without pacing.
	queryShare time.Duration
	// readinessRules is the policy and effective rules read once per repository and target branch.
	readinessRules map[windowReadinessRuleKey]windowReadinessRuleResult
	// readinessReviewFences holds the review witnesses read once per repository.
	readinessReviewFences map[string]map[int]windowReadinessReviewFences
	// readinessSubjects and readinessCandidates count the open pull requests seen during a sweep
	// and the subset chosen for full readiness reads.
	readinessSubjects, readinessCandidates int
	// readinessRuleReads and readinessRuleTime count and time the rules reads and verification.
	readinessRuleReads int
	readinessRuleTime  time.Duration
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
	// windowReconcileLease is the lease shared by passes and refreshes between them.
	windowReconcileLease = "merge-window-reconcile"
	// windowPassTimeout bounds the repository reads and repair of a pass, and bounds a refresh.
	// A pass has separate time for choosing and reading changed files (windowPassMost).
	windowPassTimeout = 4 * time.Minute
	// Leave the rest of the pass or refresh for repository and event reads.
	windowMergeableTimeout = time.Minute
	// windowFileReadsLeast is the minimum time for a pass's changed-file reads (readPassFiles).
	// Their deadline is the later of the pass's deadline and this long after choosing ends. The
	// first file read can use its full windowFileReadTimeout. The pass holds the lease throughout.
	windowFileReadsLeast = 35 * time.Second
	// windowFileChooseTimeout bounds a pass's selection of changed-file reads (passFileHeads),
	// including after a quiet repair. The pass reads the files it chose before the deadline and
	// logs which repositories must wait for the next pass.
	windowFileChooseTimeout = 10 * time.Second
	// windowPassMost bounds one pass: repository reads and repair, choosing changed-file reads,
	// and their minimum time.
	windowPassMost = windowPassTimeout + windowFileChooseTimeout + windowFileReadsLeast
	// windowPassMargin is the part of WindowReconcileInterval a pass at its longest leaves before the
	// next is due: 15 s, what #11175 left, where #11223's choosing left 5 s and a pass before #11175,
	// at most windowPassTimeout, left 60 s. A pass that starts up to that late still ends before the
	// next begins.
	windowPassMargin = WindowReconcileInterval - windowPassMost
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

// Refresh first repairs stale mergeability across its repositories: at most windowMergeableReads
// candidates, the stalest of their last read and last repair attempt first (readStaleMergeability).
// It then reads what events and issue links left due between complete passes, in this order:
//
//   - directly (readDirect), with the writers-only read of every pass, each open pull request that
//     holds an approval a review event recorded and no writers-only read has answered
//     (recordWindowReview), so a writer's approval counts once GitHub says the reviewer can write
//     to the repository, and an approval of an account that cannot write never does; and in the
//     same reads, where an approval check is configured, each open pull request a checks
//     settlement asked a read of that check for
//     (approval_check_asked_at, recordWindowChecks), so a run of it counts at the refresh its
//     settlement wakes rather than at the next repair pass. The read ends each ask it took,
//     whether it wrote, GitHub answered no pull request or it failed, and an ask it did not answer
//     ends with the check marked unread (answerApprovalCheckAsks), which the repair pass reads
//     (windowRepairsDue) rather than each wake. Only an ask an event's fence stamped again (writePull)
//     or a later settlement asked again stays due;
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
		var queueDue bool
		var approvals []int
		if err := r.pool.QueryRow(ctx, `
			select exists (select from pull_request_window_facts where repo = $1 and queue_request is not null)
				and not exists (select from pull_request_window_facts where repo = $1 and queue_retry_at > clock_timestamp()),
				array(select distinct r.number from pull_request_reviews r
					where r.repo = $1 and `+unconfirmedReview+`
						and not exists (select from pull_request_window_facts f
							where f.repo = r.repo and f.number = r.number and $2 = any(f.unread))
						and not exists (select from pull_request_heads h
							where lower(h.repo) = lower(r.repo) and h.number = r.number and h.state <> 'open')
					order by r.number)`, full, mergewindow.UnreadReviews).Scan(&queueDue, &approvals); err != nil {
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
	errs = append(errs, r.readFileBatches(ctx, catchUp, nil, &cost)...)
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

// refreshReads is one repository's reads of a refresh, in Refresh's order, and the errors they
// met: the direct read of approvals and of the pull requests whose approval check a settlement
// asked a read of (asks), after which it ends each ask it took whether or not that read failed
// (answerApprovalCheckAsks), then the queue, then the linked pull requests. A rate limit, or the
// end of ctx, at a read ends the repository's reads where they stand; any other failure leaves the
// other reads to run.
func (r *WindowReconcile) refreshReads(ctx context.Context, repo windowRepo, asks windowApprovalCheckAsks, approvals []int, queueDue bool, catchUp *[]windowFileBatch, cost *windowPassCost) []error {
	var errs []error
	// failed keeps err, naming what failed to read, and answers whether it ends the reads.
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

// windowApprovalCheckAsks is the reads of the approval check that settlements asked of a
// repository and a refresh takes (recordWindowChecks): each open pull request's number, and when
// its ask was recorded (approval_check_asked_at), in number order.
type windowApprovalCheckAsks struct {
	numbers []int
	at      []time.Time
}

// with is approvals, a refresh's direct reads in number order, with the asked pull requests among
// them, each once.
func (asks windowApprovalCheckAsks) with(approvals []int) []int {
	if len(asks.numbers) == 0 {
		return approvals
	}
	numbers := slices.Concat(approvals, asks.numbers)
	slices.Sort(numbers)
	return slices.Compact(numbers)
}

// approvalCheckAsks is the reads of the approval check settlements asked of repo's open pull
// requests and no read has answered: none where no approval check is configured.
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

// answerApprovalCheckAsks ends the asks a refresh took and read, each only while its row still
// holds the ask the refresh took, and marks the approval check of each such row unread
// (mergewindow.UnreadApprovalCheck): the refresh's write of each open pull request it read has
// ended that pull request's ask already (writePull), so an ask still as the refresh took it is
// one no read of an open pull request answered: its read failed or was cut short, or GitHub
// answered no pull request or a closed one. The mark keeps the check unread until a read answers
// it (windowApprovalCheck). A bounded repair can select it (windowRepairsDue) rather than retrying
// it on every wake.
// Its cause is that pull request's own: the answer or failure the read left its reviews unread
// for, which the direct read records of each pull request it does not write (cost), else that
// GitHub answered no open pull request for it; never another pull request's failure. A
// settlement that asked again during the read, or an event that fenced the read off and stamped
// the ask again (writePull), keeps its ask due and gets no mark. It writes on a context of its
// own, as markReviewsUnread does, so a read cut short by its deadline still ends the asks it took
// and asks nothing more, and it leaves updated_at as it is: the mark is no read of the pull
// request.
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
	rows, err := r.pool.Query(writeCtx, `
		update pull_request_window_facts f set approval_check_asked_at = null, `+unreadSetOf("f.", "$4", "$5", "jsonb_build_object($6::text, asked.cause)")+`
		from unnest($2::integer[], $3::timestamptz[], $7::text[]) as asked(number, at, cause)
		where f.repo = $1 and f.number = asked.number and f.approval_check_asked_at = asked.at
		returning f.number`,
		repo, asks.numbers, asks.at, windowNames(mergewindow.UnreadApprovalCheck), windowNames(), mergewindow.UnreadApprovalCheck, stored)
	if err != nil {
		return err
	}
	marked, err := pgx.CollectRows(rows, pgx.RowTo[int])
	for _, number := range marked {
		cost.leftUnread(repo, number, causes[number], mergewindow.UnreadApprovalCheck)
	}
	return err
}

// A stopped refresh must log every affected pull request even when no stored cause changes.
// Keep updated_at unchanged: this mark is not a read or event for fencing.
func (r *WindowReconcile) markApprovalsUnread(ctx context.Context, cost *windowPassCost, cause string, repos ...string) error {
	writeCtx, cancel := r.clock.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	rows, err := r.pool.Query(writeCtx, `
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
	if err != nil {
		return err
	}
	var repo string
	var number int
	_, err = pgx.ForEachRow(rows, []any{&repo, &number}, func() error {
		cost.leftUnread(repo, number, cause, mergewindow.UnreadReviews)
		return nil
	})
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
// remain sequential and their queries use the bulk GraphQL slot. A failure does not stop
// another unless the deadline ends. A repository
// the deadline left unstarted is a failure of the pass, logged as not started, while file reads
// their end left undone are none. Each repository logs its result and failed stage; the pass's line
// counts the repositories read completely (complete); every call is counted under the window
// caller.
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

// readRepository runs the steps shared by the complete and repair reads: branch rules, the
// merge queue, delivery's linked head reads and the CODEOWNERS file when owed. A complete read
// reads the open pull requests and the retained ones the list did not record. A repair reads
// only the pull requests that owe a read, up to windowRepairReads, unless the queue read finds
// a base move the window did not apply. Then the repair reads the repository whole.
//
// A complete read stamps read_at with the queue read's start. A bounded repair stamps it with
// the pass's start when the repair reads report completion, any owed CODEOWNERS read is satisfied
// and the consumer counts as caught up. This records the read result, not that every event applied
// or every repair row was cleared. The pass reads changed files separately (readPassFiles).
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
	codeOwnersOwed, baseMoved := true, false
	if err := r.pool.QueryRow(ctx, `
		select base_sha, code_owners_owed, coalesce(base_moved_at >= complete_read_at, complete_read_at is null),
			mergeable_unknown_base, mergeable_unknown_reads
		from merge_window_repositories where repo = $1`, full).Scan(&prior, &codeOwnersOwed, &baseMoved, &unknownBase, &unknownReads); err != nil && !errors.Is(err, pgx.ErrNoRows) {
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
	// A base that moved with no push event the window applied (a lost push, or one parked because its
	// write failed past the delivery cap) leaves each mergeable answer the old base's: the read is a
	// complete read, as a push event's base move owes (windowColdStartOwed). The push's force-push
	// record is lost with it, so the repair writes one, uncertain, as main's rule writes for a push
	// that does not say whether it was forced, unless a push event applied the move while the queue
	// was read (markWindowLostBaseMove). A parked push to any branch left its branch owed
	// (markWindowOwedBaseMoves).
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
		// A repair owed the CODEOWNERS file a read: one that left it unread leaves read_at.
		owedRead = owedRead && (codeOwnersRead || !codeOwnersOwed)
	}
	// The checks of a head that is no open pull request's head are kept only as long as a late
	// push could still make it one.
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
	// Use the base GitHub answered if the stored base still matches prior or the default branch changed.
	apps := rules.checkApps
	if apps == nil {
		apps = map[string][]int64{}
	}
	reviews := rules.reviews
	stage = "record repository"
	_, err = r.pool.Exec(ctx, `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at, required_check_apps, merge_queue,
			required_approving_review_count, require_code_owner_review, require_last_push_approval, required_review_thread_resolution,
			required_reviewers, reviews_read, private, complete_read_at, code_owners_owed)
		values ($1, $2, $3, $4, coalesce($5, $16::timestamptz), $7::jsonb, $8, $9, $10, $11, $12, $13, true, $18, case when $15 then $16::timestamptz end, not $14)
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
			repair_passes = case when $15 then 0 else merge_window_repositories.repair_passes + 1 end,
			mergeable_unknown_reads = case when not $15 then merge_window_repositories.mergeable_unknown_reads
				when not $17 then 0
				when merge_window_repositories.mergeable_unknown_base is not distinct from $3 then merge_window_repositories.mergeable_unknown_reads + 1
				else 1 end,
			mergeable_unknown_base = case when not $15 then merge_window_repositories.mergeable_unknown_base when $17 then $3 end,
			code_owners_owed = case when $14 and merge_window_repositories.base_sha = $6 then false else merge_window_repositories.code_owners_owed end`,
		full, queue.branch, queue.base, rules.required, readAt, prior, apps, rules.mergeQueue,
		reviews.Approvals, reviews.CodeOwners, reviews.LastPushApproval, reviews.ThreadResolution, reviews.RequiredReviewers, codeOwnersRead,
		complete, queue.started, unknown, queue.private)
	return whole, err
}

// completePullRequests reads the open list and then the retained pull requests the list did
// not record. A rate limit, an expired context, or a list that supplied no numbers stops the
// read at the list. Otherwise, a partial list error still allows the retained reads, but the
// whole read fails and does not move read_at.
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

// windowGraphQLError is one entry of a GraphQL answer's errors.
type windowGraphQLError struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Path    []any  `json:"path"`
}

// query reads and decodes the GraphQL answer. It counts each attempt's HTTP time and slot wait
// separately, including for an attempt with no usable answer. The database clock fences the
// writes from the returned attempt, not an earlier failed one. An error GitHub returns beside
// the data refuses the whole read unless it names one pull request's part (acceptWindowErrors).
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
		// GitHub's received charge is evidence even when the data is refused.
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
	// byRuleset retains each ruleset's exact contribution for policy-revision verification.
	byRuleset map[int64][]githubapp.BranchRuleEvidence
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

// windowReviewArgs are the arguments of every read of a pull request's opinionated reviews, its
// first page and each page after it. writersOnly answers the reviews of accounts that can write to
// the repository alone, the approvals GitHub counts: its default, false, answers every account's,
// and a public repository takes an approving review from any account. Every review the reconcile
// writes is such a review (writePull), so it carries write access.
const windowReviewArgs = `first:20,writersOnly:true`

// windowReviewPageInfo is the pagination metadata both review selections need.
const windowReviewPageInfo = `pageInfo{hasNextPage endCursor}`

// windowReviewNodes is what every ordinary read asks of a pull request's latest opinionated
// reviews: the review's ID, state, submission time, author login and reviewed commit.
const windowReviewNodes = windowReviewPageInfo + ` nodes{databaseId state submittedAt author{login} commit{oid}}`

// windowPullSelection is what the list and the direct read ask of each pull request where no
// approval check is configured (WindowReconcile.selection). GraphQL provides the stack
// membership, so no per-pull-request REST read is needed, the mergeable answer, whether the
// pull request's merge conflicts with its base, and GitHub's review decision, whether its base's
// required reviews hold at its head (writePull).
const windowPullSelection = `number state updatedAt headRefOid headRefName baseRefName isCrossRepository isDraft mergeable reviewDecision stack{number baseRefName} latestOpinionatedReviews(` + windowReviewArgs + `){` + windowReviewNodes + `}`

// windowApprovalCheckPage is the most check suites of the App, and the most runs of the check's
// name in each suite, a read of the approval check takes: an answer with more pages of either is
// none the window can read whole (windowApprovalCheckOf), and leaves the check unread. An App has
// one suite at a commit unless it creates more, and the runs' filter (CheckRunType LATEST, by the
// check's name) answers one run in a suite, so a second suite or run is rare. What GitHub prices
// the selection at is measured in docs/site/src/content/docs/dispatch/server/merge-window.md.
const windowApprovalCheckPage = 2

// windowApprovalCheckSelection is what the list and the direct read also ask of each pull
// request where check is configured (WithApprovalCheck): the last commit of its head branch
// (PullRequest.commits), and there the check suites of check's App (Commit.checkSuites,
// CheckSuiteFilter.appId), each with its own App and commit, and each suite's latest run of check's
// name (CheckSuite.checkRuns, CheckRunFilter.checkName, CheckRunType LATEST), with its id, name,
// status, conclusion and completion time. The suites are filtered by their App alone:
// CheckSuiteFilter.checkName selects a suite by the suite's own name, not by a run's, so a suite
// that holds a run of the check's name would be filtered out. The filters are a request GitHub may
// not keep, and windowApprovalCheckOf takes nothing on their word: it reads each run's App, commit
// and name from the answer. The name goes into the query as a GraphQL string: its JSON encoding,
// whose escapes are all GraphQL's.
func windowApprovalCheckSelection(check mergewindow.ApprovalCheck) string {
	name, _ := json.Marshal(check.Name)
	return fmt.Sprintf(`approvalCheck:commits(last:1){nodes{commit{oid checkSuites(first:%d,filterBy:{appId:%d}){pageInfo{hasNextPage} nodes{app{databaseId} commit{oid} checkRuns(first:%d,filterBy:{checkName:%s,checkType:LATEST}){pageInfo{hasNextPage} nodes{databaseId name status conclusion completedAt}}}}}}}`,
		windowApprovalCheckPage, check.AppID, windowApprovalCheckPage, name)
}

// windowApprovalCheckAnswer is a pull request's answer to windowApprovalCheckSelection, each
// level nil where GitHub answered null.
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

// windowApprovalCheckSuite is one check suite of a windowApprovalCheckAnswer: the App and the
// commit GitHub answers it is of, and its runs.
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

// windowApprovalCheckOf is GitHub's newest run of check at p's head as p's answer gives it, nil
// where none counts, and, where that answer is no read of it, why: "" for a read. A filter is a
// request, not proof: a run counts only where the answer itself names check's App as its suite's
// App, p's head (headRefOid) as its suite's commit and check's name as its own name, and of those
// that count the newest is the one with the greatest id. Its head and App are the answer's own,
// and its conclusion is GitHub's word in lower case, as REST and the webhooks spell it, "" with
// its completion time zero while it has not completed. An answer GitHub refused a part of
// (ApprovalCheckUnread), one that holds no approval check, one whose last commit is not p's head,
// one with a null where a counting suite or run should be or a counting run with no id, and one
// with more suites or runs than a page holds is no read: never an answer that no run counts.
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

// opinion is whether the review is one the window keeps: approving, asking for changes or
// dismissed, with its author, commit, id and time, each of which GitHub's schema lets be null. A
// review with no author is no opinion: GitHub names none for an account deleted since it
// reviewed, which can write to nothing.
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

// windowGitHubPull is one pull request as the ordinary and readiness selections read it.
// StackUnread is set when GitHub refused the stack fields (acceptWindowErrors) or answered a
// stack without its number or trunk (readPull); a null stack means no stack. ReviewsUnread is
// set when a read could not finish the review list. Reviews then holds only the pages it read.
// Mergeable is CONFLICTING, MERGEABLE, UNKNOWN, or "" if GitHub gave no answer. ReviewDecision
// is nil if absent; an explicit JSON null is GitHub's NONE (windowReviewDecision).
// ReadinessBase holds the current target branch commit, ReadinessHead the head check rollup,
// and ReadinessMerge the test merge, its parents and its check rollup.
// ApprovalCheck is nil when not asked or null; ApprovalCheckUnread means GitHub refused
// part of it (acceptWindowErrors). Causes records why each unread fact was left unread.
// Refused means the remaining fields did not answer the pull request and are not used.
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
}

// approved is whether p holds an opinionated approval at any commit.
func (p windowGitHubPull) approved() bool {
	return slices.ContainsFunc(p.Reviews.Nodes, func(v windowReview) bool { return v.opinion() && v.State == "APPROVED" })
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
// the most GitHub answers on one page of its list. It records each with an approval at any commit
// or reviews beyond the first page, so readPull can finish their reviews within windowReviewPages,
// and in a repository WithEveryPullRequest names every pull request the list answers. It answers
// the numbers it read, whether or not their reads failed, so readRetained reads none of them again
// in the pass, but one: a read an event fenced off, of a pull request whose reviews are marked
// unread. Neither the refresh nor the fenced read's own ask reads such a pull request
// (notifyFencedReviewRead), so readRetained reads it directly in the same pass. That narrows, and
// does not close, the span in which events that keep reaching its row keep its reviews unread: the
// direct read is fenced off the same way by an event during its own few seconds. Any other fenced
// pull request is left to the fence's ask, since a direct read the pass then cut would mark its
// reviews unread, and the refresh selects none so marked. No query asks for statusCheckRollup.
//
// A pull request whose read fails does not stop the list: readPull has recorded what it could of
// it, its reviews unread where a page of them failed, and readOpen reads and records every pull
// request listed after it, so one that fails on every pass hides none of them from the window.
// A node GitHub refused a part of (Refused, acceptWindowErrors) is no read of its pull request,
// and does not stop the list either: where GitHub names its number, its state and reviews are
// marked unread with GitHub's answer (markUnread), and it is among the numbers answered, so the
// pass reads it no further. Once the list is read, readOpen answers each such failure, joined,
// beside the numbers, and the pass fails. A rate limit or the end of the read's context stops the
// list at the pull request whose read met it, since every read after it would meet it too, and a
// page of the list that fails stops it there, answering no numbers; either answers the failures
// before it first, then its own.
func (r *WindowReconcile) readOpen(ctx context.Context, repo windowRepo, cost *windowPassCost) (seen map[int]bool, err error) {
	query := `query($owner:String!,$name:String!,$cursor:String){repository(owner:$owner,name:$name){nameWithOwner pullRequests(states:OPEN,first:100,after:$cursor){pageInfo{hasNextPage endCursor} nodes{` + r.selection + `}}}rateLimit{cost}}`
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
				// An event fenced the write off. The fence's own ask leaves a pull request whose
				// reviews are marked unread to the next complete pass, so read it again directly now;
				// leave any other to that ask, since a direct read the pass then cut would mark its
				// reviews unread. Only reads, which this lease runs one at a time, mark or clear the
				// reviews, so the mark read here is the one the fence branch saw.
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

// readRetained reads directly (readDirect) each pull request the list did not read and that is
// not closed, of those Dispatch holds with an APPROVED review, one a writers-only read answered or
// one an event recorded that no such read has answered yet, as queued, or with its reviews unread.
// The list records only open pull requests that hold an approval, or whose further reviews
// readPull reads: a retained one whose approval is gone, queued without one, whose reviews are
// unread, or no longer open is read directly. Only a read that answers clears a pull request's
// reviews from unread, no event does, so one whose approval went after a failed read is read here
// too, else the mark would outlive the approval.
//
// In a repository WithEveryPullRequest names, where the list records every open pull request it
// answers, it also reads each pull request whose head row is open and that the list did not
// answer: one closed or merged with no event, which the read records so (closed_head, writePull)
// and whose head row it repairs (headRow). A head row that repair leaves open is read again at
// each pass, since the window there judges an open pull request whether or not it is approved.
//
// In a repository in check mode (mergewindow.ApprovalCheck.CheckMode), where the list records a
// pull request by its approving reviews alone, never by a run of the approval check, it also
// reads each pull request whose head's checks (pull_request_window_checks, from the listener's CI
// record) name a run of the approval check's name that the window's last read of the
// check at that head does not hold, or holds with another conclusion than the checks give it; each
// whose approval check is unread (mergewindow.UnreadApprovalCheck); and each whose last read found
// a run at another head than the head row's, or of another name. The CI record keys runs by name
// and names no App, so GitHub's answer decides (windowApprovalCheckOf). The loader takes each of
// these as unread until a read answers it (windowApprovalCheck), but for a run an earlier read
// answered, as one read answers a run of that name by another App: this reads such a run again at
// each pass while the checks name it, since no read holds it. In review mode, or with no approval
// check, it reads nothing more.
func (r *WindowReconcile) readRetained(ctx context.Context, repo windowRepo, seen map[int]bool, checkMode bool, cost *windowPassCost) error {
	statement, args := windowRetainedHead, []any{repo.full, mergewindow.UnreadReviews}
	if checkMode {
		statement += "\n\t\tunion " + windowCheckModeSelect("$3", "$4")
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
	return r.readDirect(ctx, repo, slices.DeleteFunc(retained, func(n int) bool { return seen[n] }), cost)
}

// windowRetainedHead and windowRetainedTail are readRetained's statement of the open pull requests
// of $1 it reads ($2 is mergewindow.UnreadReviews), cut where check mode (windowRetainedCheckArms)
// and a repository WithEveryPullRequest names (windowRetainedOpenArm) add their arms: UNION and
// EXCEPT group left to right, so each arm adds its rows before the tail takes out every pull
// request that is not open and orders the rest.
const (
	windowRetainedHead = `
		select number from pull_request_reviews where repo = $1 and state = 'APPROVED'
		union select number from pull_request_window_facts where repo = $1 and (queued or $2 = any(unread))`
	windowRetainedTail = `
		except select number from pull_request_heads where lower(repo) = lower($1) and state <> 'open'
		order by number`
)

// windowRetainedOpenArm is what readRetained reads more in a repository WithEveryPullRequest
// names, between windowRetainedHead and windowRetainedTail: each pull request of $1 whose head row
// is open.
const windowRetainedOpenArm = `
		union select number from pull_request_heads where lower(repo) = lower($1) and state = 'open'`

// windowCheckModeSelect is the selection of the pull requests of $1 that check mode reads more,
// with unread the parameter that holds mergewindow.UnreadApprovalCheck and name the one that holds
// the approval check's name, each a placeholder of its caller's statement ("$3"): each whose
// approval check is unread, and each open one whose last read found a run at another head or of
// another name, or whose head's checks name a run of the check that the last read at that head
// does not hold, or holds with another conclusion. readRetained and windowRepairsDue each add it
// to a statement of their own.
func windowCheckModeSelect(unread, name string) string {
	return fmt.Sprintf(`select number from pull_request_window_facts where repo = $1 and %[1]s = any(unread)
		union select f.number from pull_request_window_facts f
			join pull_request_heads h on lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open'
			where f.repo = $1 and (
				f.approval_check_run_id is not null and (f.approval_check_head is distinct from h.head_sha or f.approval_check_name is distinct from %[2]s)
				or exists (select from pull_request_window_checks c
					cross join jsonb_array_elements(case jsonb_typeof(c.settlement->'check_runs') when 'array' then c.settlement->'check_runs' else '[]' end) run
					where c.repo = f.repo and c.number = f.number and c.head_sha = h.head_sha and run->>'name' = %[2]s
						and not coalesce(f.approval_check_head = h.head_sha and f.approval_check_name = %[2]s
							and f.approval_check_run_id = (run->>'id')::bigint
							and f.approval_check_conclusion is not distinct from run->>'conclusion', false)))`, unread, name)
}

// readDirect reads numbers directly, 20 to a query as aliased pullRequest fields of the
// reconcile's selection (WindowReconcile.selection) beside the repository's nameWithOwner, and
// records each pull request GitHub answers (readPull) under that name, which the listener keys its
// CI records by. A pull request GitHub answers null for has its state and reviews marked unread,
// with GitHub's answer for it, unless an event reached its row since the read began (markUnread),
// and so has one GitHub refused a part of other than its stack or its approval check
// (acceptWindowErrors), whose refusal is a failure of the read. A pull request whose read fails
// has its reviews unread, with that failure (readPull), and the read goes on to the next one, as
// readOpen goes on down the list, so one that fails on every pass keeps no other unread; the
// failures come back joined. A query GitHub refuses whole, or answers with no repository or
// another one, marks unread the reviews of its own batch, with that error, and the read goes on to
// the next batch. A rate limit, the end of ctx, a failed mark or an answer of another pull request
// stops the read there and marks unread the reviews of every number this read did not write, the
// rest of its batch and every later batch included, with that error (markReviewsUnread): what it
// would have read is unknown, never an answer that no writer approved. A pull request written
// before the error keeps what its writers-only read returned.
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

// windowReadStopped is the cause of the facts a read leaves unread because its read of #number
// failed with err.
func windowReadStopped(number int, err error) string {
	return fmt.Sprintf("the read stopped at #%d: %v", number, err)
}

// markReviewsUnread marks the reviews of numbers unread after a read of them failed, for cause,
// the read's failure, as readQueue's failure write marks the queue: on a context of its own, so
// a read cut short by its deadline still marks its pull requests, and over whatever an event
// wrote since the read began, since no other read of the reviews runs while this one holds the
// lease and no event clears them from unread. A pull request whose reviews are unread already
// takes cause where its mark holds another. The opinions Dispatch holds stay as they are; the next
// writers-only read that answers clears the mark.
func (r *WindowReconcile) markReviewsUnread(ctx context.Context, repo windowRepo, cost *windowPassCost, cause string, numbers ...int) error {
	if len(numbers) == 0 {
		return nil
	}
	for _, number := range numbers {
		cost.leftUnread(repo.full, number, cause, mergewindow.UnreadReviews)
	}
	writeCtx, cancel := r.clock.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	_, err := r.pool.Exec(writeCtx, `
		update pull_request_window_facts set `+unreadSet("$3", "$4", "$5")+`
		where repo = $1 and number = any($2::integer[])
			and (not (unread && $3::text[]) or unread_causes->>$6 is distinct from $7)`,
		repo.full, numbers, windowNames(mergewindow.UnreadReviews), windowNames(), windowCauses(cause, mergewindow.UnreadReviews),
		mergewindow.UnreadReviews, windowStoredCause(cause))
	return err
}

// readPull records one pull request GitHub answered, read at started, after reading the rest of
// its reviews, at most windowReviewPages pages in all. A pull request with more pages, whose
// further page answers no pull request or fails, or whose page cursor does not advance, is
// recorded with its reviews unread, with GitHub's answer or the failure as their cause: its head
// row and facts are written from this read, and its review rows are left as they were
// (ReviewsUnread), so a pull request no
// event has reached is still a subject of the window, judged unknown unless GitHub answers it
// CONFLICTING at its head and base: outside the merge queue, mergewindow.Ready refuses it on that
// conflict before it reads the reviews, so it holds no other pull request. That write of its facts
// has a context of its own, bound to a second as markReviewsUnread's is, so a page that the read's
// cancellation or deadline cut short still records the pull request. Nothing is written over an
// event that reached the row since started, except that a query of its reviews that fails also
// marks the reviews unread over it (markReviewsUnread). That failure is the first error
// readPull returns, after these writes, and no checks are read after it; each other case of
// reviews unread returns none, so the read goes on to the next pull request. A write of the facts
// that fails marks the reviews of an open pull request unread, with that failure, since nothing of
// the read stands. Each fact of an open pull request the write left unread, its stack and its
// approval check included, goes into the pass's WARN line with its cause
// (windowPassCost.leftUnread); a write an event fenced off leaves none so. The head row is
// written or repaired after a failure (headRow) only while the read's context is live, the failure
// is no rate limit and the write of the facts did not fail: headRow writes a missing row only from
// a GitHub read of the pull request, so once the read's context ended or a rate limit ended the
// repository's read, the head row waits for the next pass. It answers whether it wrote the pull
// request from this read, also when a later step fails. A pull request that is no longer open
// loses its reviews, so it leaves the retained set unless its head row is open in a repository
// WithEveryPullRequest names (readRetained), and an open head row it still has is repaired
// (headRow). An open one gets a head row where none is open, and has one that holds another head,
// head branch or base than this read answered repaired (headRow), and, approved at any commit, or
// with a run of the approval check read at its head (windowApprovalCheckOf), has its head's checks
// read when this read wrote its row: a row an event reached since started keeps what the event
// wrote, and its checks wait for the next read.
func (r *WindowReconcile) readPull(ctx context.Context, repo windowRepo, p windowGitHubPull, started time.Time, cost *windowPassCost) (bool, error) {
	failed := r.finishWindowReviews(ctx, repo, &p, "", cost)
	open := p.State == "" || strings.EqualFold(p.State, "OPEN")
	// A stack without its number or trunk is no answer about the stack.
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
		// Nothing of the read stands, so what it would have read of the reviews is unknown.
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

// finishWindowReviews reads at most windowReviewPages pages in all. If head is set, every
// continuation must answer at that head. On an incomplete read it sets ReviewsUnread and
// records the cause on p; readiness callers use that flag rather than the returned error.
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

// nextWindowReviewPage reads the page after cursor of pull request number's opinionated reviews,
// writers only (windowReviewArgs). It answers the pull request as GitHub answered it, holding
// that page alone, or nil where GitHub answered no pull request. A readiness read names
// its observed head: each page must answer that head and carry the review authors' node IDs.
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

// writePull writes one pull request's reviews and facts in one transaction, unless an event
// reached its facts row after started. It answers whether it wrote. Every review it writes is one
// GitHub answered to a writers-only read (windowReviewArgs), so it carries write access, and the
// opinions it replaces, an event's approval no read had answered among them, go with the rest.
//
// A read an event fenced off writes nothing, so an approval no writers-only read has answered
// would count for nothing until the next repair pass. While the pull request holds such an
// approval (notifyFencedReviewRead), and its reviews are read, the read asks for another refresh
// (MergeWindowRefreshChannel), which reads it again a windowWakeGap later at the reconcile's pace;
// an event that touches the row again fences that read too, so the reads go on only while events
// do. So does a fenced read of a pull request a settlement asked a read of the approval check for
// (askFencedApprovalCheckRead), whose ask the refresh that took it would otherwise end.
//
// A read that did not reach the end of an open pull request's reviews (ReviewsUnread) leaves its
// review rows as they were and marks its reviews unread, and writes its head and facts as any
// other read does. Each fact the write marks unread keeps the answer that left it so (p.Causes,
// unread_causes), and each fact it clears loses its answer. It takes the state of an open pull
// request from unread only where an open head row holds the head this read answered: else the
// head row's repair, after this write, decides the state (headRow), and a failed repair's reason
// stays beside the state in this write, so no reader between the two sees the state without it.
//
// A read that answers the pull request closed or merged also records the head it answered that
// at (closed_head), in the same fenced write, which keeps the pull request out of every chain
// while it is the facts' head (windowLayers); a read that answers it open clears it. That is the
// window's own record, for the case where the read of the pull request that would close its head
// row does not settle it (headRow): it writes nothing in pull_request_heads, and says nothing of
// a merge.
//
// The read's mergeable answer goes in the same fenced write. CONFLICTING records its head and
// base branch. MERGEABLE records its own pair and clears that conflict. UNKNOWN or no answer
// clears the affirmative MERGEABLE pair, but retains a known conflict while GitHub computes the
// next answer. ReadWindow applies either pair only at the same head and base branch.
//
// Where an approval check is configured, the read of it at the head this read answered goes in
// the same fenced write too: checkRun and checkAnswered are p's answer of it
// (windowApprovalCheckOf, which readPull reads once). Of an open pull request, where the answer is
// a read of it, the write records GitHub's newest run of it by its App there, or none, and takes
// the check from unread; where it is not, it adds mergewindow.UnreadApprovalCheck and writes
// nothing of the check, so the last read stands as the read of the head it was made at. A read of
// it also raises approval_check_answered, the greatest run id a read has answered, which no other
// write writes, to the greatest id of a run of the check's name in the head's checks as they stood
// before this read began (a pull_request_window_checks row written before started): GitHub
// answered after each of those runs, so its answer holds the trusted App's newest run, and a run
// of another App among them is answered too (windowApprovalCheckOvertaken). That time is the whole
// row's, so a read answers those runs only where the head's checks did not change during the read:
// a settlement written during it leaves each of them to a later read. The read writes no
// approval_check_asked, which the asks alone write (askWindowApprovalCheckRead), so it stops no
// ask: the settlement of the completion of a run this read found still running asks a read as it
// would without this read. Either way the write of an open pull request ends a settlement's ask
// recorded before this read began (approval_check_asked_at, recordWindowChecks): the read
// answered what the ask asked for, and one that is no read leaves the check to the next
// complete pass (readRetained). With none configured, this read asks GitHub nothing of it and
// writes nothing of it.
func (r *WindowReconcile) writePull(ctx context.Context, repo windowRepo, p windowGitHubPull, open bool, started time.Time, checkRun *mergewindow.ApprovalCheckRun, checkAnswered bool) (wrote bool, err error) {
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
	// An unread stack is not the absence of a stack. Only the queue read changes membership.
	keepStack := !open || p.StackUnread
	// The base can be read even when GitHub refuses the stack field.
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
			approval_check_head = case when $15 then $3 else approval_check_head end,
			approval_check_name = case when $15 then $16 else approval_check_name end,
			approval_check_run_id = case when $15 then $17::bigint else approval_check_run_id end,
			approval_check_app_id = case when $15 then $18::bigint else approval_check_app_id end,
			approval_check_conclusion = case when $15 then $19::text else approval_check_conclusion end,
			approval_check_completed_at = case when $15 then $20::timestamptz else approval_check_completed_at end,
			approval_check_answered = case when $15 then greatest(approval_check_answered, (
				select max((run->>'id')::bigint) from pull_request_window_checks c
				cross join jsonb_array_elements(case jsonb_typeof(c.settlement->'check_runs') when 'array' then c.settlement->'check_runs' else '[]' end) run
				where c.repo = $1 and c.number = $2 and c.head_sha = $3 and c.updated_at < $22 and run->>'name' = $16))
				else approval_check_answered end,
			approval_check_asked_at = case when $21 and approval_check_asked_at < $22 then null else approval_check_asked_at end,
			review_decision = case when $14 then $24 else review_decision end,
			review_decision_head = case when $14 then $3 else review_decision_head end,
			`+unreadSet("$11", "$12", "$23")+`
		from stamp where repo = $1 and number = $2`,
		repo.full, p.Number, p.Head, p.Draft, p.UpdatedAt, keepStack, p.BaseRef, number, trunk, p.Cross, add, clear, refreshQueue, open,
		answered, r.approvalCheck.Name, checkID, checkApp, checkConclusion, checkCompleted, checkRead, started, causes, decision); err != nil {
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
// the rest to the next complete pass. The runner holds the next refresh a windowWakeGap after this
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
	var state cistore.State
	var present bool
	pr := strconv.Itoa(number)
	askGitHubPage(ctx, r.clock, func(asked context.Context) ([]byte, int, http.Header, error) {
		state, present, err = r.ci.Head(asked, repo.owner, repo.name, pr, head)
		return nil, 0, nil, err
	})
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

// notifyFencedReviewRead asks for another refresh (MergeWindowRefreshChannel) of a pull request
// whose writers-only read an event fenced off, while it holds an approval no such read has
// answered, as Refresh selects a pull request to read, and its reviews are not already unread.
// It runs in the transaction that holds the pull request's facts row locked (for update),
// after the statement that found the event's version there, so it reads that version and no event
// can change it before the commit.
func notifyFencedReviewRead(ctx context.Context, tx pgx.Tx, repo windowRepo, number int) error {
	_, err := tx.Exec(ctx, `
		select pg_notify($3, $1)
		where exists (select from pull_request_reviews r where r.repo = $1 and r.number = $2 and `+unconfirmedReview+`)
			and not exists (select from pull_request_window_facts where repo = $1 and number = $2 and $4 = any(unread))`,
		repo.full, number, MergeWindowRefreshChannel, mergewindow.UnreadReviews)
	return err
}

// askFencedApprovalCheckRead stamps again the ask of a pull request whose read an event fenced off
// while a settlement's ask of a read of its approval check is due (approval_check_asked_at,
// recordWindowChecks), and asks for another refresh (MergeWindowRefreshChannel): the refresh that
// took the ask ends only the ask as it took it (answerApprovalCheckAsks), so the read the
// settlement asked for follows at the next refresh, which an event that touches the row again
// fences too, so the reads go on only while events do. It runs in writePull's transaction, which
// holds the facts row locked (for update), and moves no updated_at, so it fences no read.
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

// markUnread adds entries to a pull request's unread facts, each with cause, unless an event
// reached its row after started. It locks the row first and decides against the locked version in
// a later statement, as writePull does: a single statement decides from its snapshot, and an event
// that commits while that statement waits on the row lock is in neither the version its update
// rechecks nor the snapshot its fence reads. A mark that event fenced off asks for another refresh
// while the entries name the reviews (notifyFencedReviewRead): an event that touches the row again
// fences that read too, so the reads go on only while events do. A pull request with no facts row
// is left as it is, and asks for nothing. It answers whether it marked the entries.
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
	case slices.Contains(entries, mergewindow.UnreadReviews):
		err = notifyFencedReviewRead(ctx, tx, repo, number)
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
// request's stack unread, and a refused part of its approval check that check
// (windowApprovalCheckOf), each with GitHub's answer as its cause. A refusal of any other part of
// a pull request of the list, at any depth, a node GitHub answered null for it included, keeps
// GitHub's answer as the node's Refused, and readOpen takes the node as no read of it. A direct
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
