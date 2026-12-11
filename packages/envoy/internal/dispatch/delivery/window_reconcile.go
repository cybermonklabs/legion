package delivery

// The merge window's reconcile: every WindowReconcileInterval it reads from GitHub the facts the
// intake records from events (window_facts.go), so a lost event is repaired at the next pass. A
// pass reads each repository's merge queue, its branch rules and GitHub's list of open pull
// requests, records each that holds an approval at any commit, and reads directly each retained
// pull request the list did not record. The list is GitHub's own record of open pull requests and
// their reviews: its search index can trail an approval, omitting a pull request whose
// reviewDecision reads APPROVED. Every read of a pull request's current opinions asks GitHub for
// the reviews of accounts that can write to the repository alone (writersOnly), the one source of
// an approval that counts. Historical approvals instead carry each review's
// authorCanPushToRepository evidence. For approved pull requests, and those with a run of the
// approval check read at their head, it reads the checks from the listener's CI record, not
// GitHub's check rollup. An open pull request with no head row gets one through
// Attributor.RefreshPullRequestHead, and so do an open pull request whose head row holds another
// head, head branch or base than the read answered, a pull request the read answered closed or
// merged over an open head row (headRow), and an open pull request an issue link changed
// (readLinkedHeads). Where an approval check is configured (WithApprovalCheck), each read of a pull
// request also reads GitHub's runs of it at the head, and in a repository whose rules require it a
// pass also reads directly each pull request whose head's checks name a run of it that the stored
// read does not hold (readRetained).
//
// A failed pass leaves read_at at the time of the last complete read. When the queue read fails,
// the last observed membership stays unread. A read that cannot be used for one pull request
// marks that pull request's facts unread and leaves the rest. A queue entry with no pull request
// leaves the queue place of other queued rows unread. A review with no author, commit or time is
// no opinion and is left out.
//
// Between passes, an event that asks for a read wakes a refresh (Refresh, from Run), under the same
// lease, the same deadline and the same GraphQL pace: for each repository in turn, it reads
// directly each pull request with an unconfirmed approval or overtaken approval history, or a
// settlement's ask of a read of the approval check, then that repository's merge queue where a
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
	"net/http"
	"net/url"
	"slices"
	"sort"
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
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// WindowReconcileInterval is the merge window reconcile's period: how long a lost event goes
// unrepaired at most. One pass is bound to windowPassTimeout, inside it.
const WindowReconcileInterval = 5 * time.Minute

// WindowGraphQLTimePerMinute is the GraphQL processing time the window reconcile allows itself
// in a minute, of the 60 seconds GitHub allows the whole App: each query is followed by a wait
// of twice its duration (githubapp.GraphQLWait). The CI reconcile's queries of CI rollups, which
// a process's first pass sends, allow themselves 10 (cireconcile.RollupGraphQLTimePerMinute),
// which leaves 30 for delivery's search and other reads.
const WindowGraphQLTimePerMinute = 20 * time.Second

// windowRulePages is the most pages of a branch's rules a pass reads: GitHub answers 100 rules a
// page, and a branch with more than a thousand is no answer the window can use.
const windowRulePages = 10

// windowReviewPages bounds each read of current opinions, full history or dismissal origins,
// including its first page. GitHub answers 20 a page. A read that would go further leaves the
// reviews unread rather than silently discard older approval evidence or consume the whole pass.
const windowReviewPages = 10

// windowReplayHorizon is how long Dispatch's webhook redelivery can bring a GitHub event back:
// GitHub lists and redelivers a delivery for 72 hours (redeliver's retention). A destroyed merge
// group, and the checks of a head that is no open pull request's head, are kept that long, so a
// late delivery finds them and does not record them afresh.
const windowReplayHorizon = 72 * time.Hour

// CIRecords is what the reconcile reads failed checks from: the listener's CI record bucket
// (cistore.Reader) in the server, a fake in a test. Head answers false where the bucket holds no
// record of the head, and an error for a read that failed.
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
	logger *slog.Logger
	// attributor and broker write the head row of a pull request no event reached (headRow), and
	// read a pull request an issue link changed (readLinkedHeads): the process's own, which
	// WithHeads hands over, else an attributor of no renames and no broker.
	attributor *Attributor
	broker     *events.Broker
	// clock is the time the reconcile reads and waits on: each query's time and the pace's wait
	// after it (query, githubapp.GraphQLWait), the deadline of a Pass and of a Refresh
	// (windowPassTimeout), the bound of a second on the write after a failed read
	// (markReviewsUnread, markApprovalsUnread, answerApprovalCheckAsks, readQueue, readPull) and on
	// a link read's end (answerLinkRead), a pass's time in its log line, Run's due times, its
	// retries and its woken loop's timer and gaps (duty.WokenLoop.Clock), and a head row's refresh
	// and a linked pull request's read, each one's moment and the waits between its page reads'
	// tries (headRow, readLinkedHeads). clock.Real, which NewWindowReconcile gives it; a test sets
	// a clocktest.Fake, on which a wait or a deadline passes only where the test moves the fake.
	// The write fences read the database's clock instead (windowClock), which every event write
	// stamps.
	clock clock.Clock
	// share is the GraphQL time a minute the reconcile paces itself to (githubapp.GraphQLWait),
	// WindowGraphQLTimePerMinute; a test of the pace replaces it with another share to show what
	// that share would cost.
	share time.Duration
	// waiting is told each time Run's woken loop is about to wait (duty.WokenLoop.Waiting): the
	// moment its one timer is armed for. Nil in production; a test reads through it where the
	// loop's timer stands.
	waiting    func(at time.Time, ok bool)
	rulesMu    sync.Mutex
	rulesCache map[string]windowRulesRead // One entry per configured repository.
	// approvalCheck is the deployment's approval check (WithApprovalCheck), Name "" for none, and
	// selection what the list and the direct read ask of each pull request: windowPullSelection,
	// and GitHub's runs of that check where one is configured (windowApprovalCheckSelection).
	approvalCheck mergewindow.ApprovalCheck
	selection     string
}

// NewWindowReconcile builds the reconcile of repos. A nil logger is the default logger. Its
// attributor, until WithHeads gives it the process's own, is one of no renames whose merge window
// is repos (Attributor.WithMergeWindow).
func NewWindowReconcile(pool *store.Pool, github *githubapp.Client, ci CIRecords, repos []string, logger *slog.Logger) *WindowReconcile {
	return &WindowReconcile{pool: pool, github: github, ci: ci, repos: slices.Clone(repos), logger: cmp.Or(logger, slog.Default()),
		attributor: NewAttributor(refs.Renames{}).WithMergeWindow(repos), clock: clock.Real(), share: WindowGraphQLTimePerMinute,
		selection: windowPullSelection}
}

// WithHeads has the reconcile write the head rows it writes (headRow) by the process's own
// attribution, with its rename pairs and its merge window, and append their attribution events
// through broker.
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

// windowPassCost is what a pass spent, and what it could not read, for its log line.
type windowPassCost struct {
	queries, checksUnread, queueEntriesUnread int
	points                                    int64
	// openPages counts answered pages of GitHub's list of open pull requests.
	openPages int
	// headsWritten is the head rows read for a pull request that had none, headsRepaired the open
	// rows read again because the window's read of the pull request disagreed with them or found
	// it closed or merged, and linkedHeadsRead the rows read for an issue link (readLinkedHeads).
	// They count attribution lookups that returned without error, not all HTTP requests or retries.
	headsWritten, headsRepaired, linkedHeadsRead int
	github, wait                                 time.Duration
	requests                                     githubapp.RequestCounter
}

const (
	// windowReconcileLease is the lease every complete pass and every refresh between them runs
	// under.
	windowReconcileLease = "merge-window-reconcile"
	// windowPassTimeout bounds one complete Pass and one Refresh, on the reconcile's clock: the 4
	// minutes either must stay within.
	windowPassTimeout = 4 * time.Minute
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
//   - A complete Pass at start and every WindowReconcileInterval after, under duty.Exclusive with
//     that period, so one process serves each period. A tick whose pass this process could not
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
//     until a complete pass reads it; another read waits for the next wake or pass.
func (r *WindowReconcile) Run(ctx context.Context, leases duty.Leases, wake <-chan struct{}) {
	if r == nil || len(r.repos) == 0 {
		return
	}
	var passFailed bool
	pass := func(ctx context.Context) {
		err := r.Pass(ctx)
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
					return due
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
				return due
			}
			return retry()
		},
	})
}

// Refresh reads, for each repository of the reconcile, what an event left due between complete
// passes, and nothing else, in this order:
//
//   - directly (readDirect), with the writers-only read of every pass, each open pull request that
//     holds an approval a review event recorded and no writers-only read has answered
//     (recordWindowReview), or holds an approval and an approval history an event overtook
//     (approval_history_at is not updated_at), so a writer's approval counts once GitHub says the
//     reviewer can write to the repository, an approval of an account that cannot write never
//     does, and an overtaken history is read again; and in the same reads, where an approval check
//     is configured, each open pull request a checks settlement asked a read of that check for
//     (approval_check_asked_at, recordWindowChecks), so a run of it counts at the refresh its
//     settlement wakes rather than at the next complete pass. The read ends each ask it took,
//     whether it wrote, GitHub answered no pull request or it failed, and an ask it did not answer
//     ends with the check marked unread (answerApprovalCheckAsks), which the complete pass reads
//     (readRetained) rather than each wake. Only an ask an event's fence stamped again (writePull)
//     or a later settlement asked again stays due;
//   - the merge queue, where a queue move waits for a read (pull_request_window_facts.queue_request)
//     and no failed read holds the repository's refreshes off (queue_retry_at): readQueue's read,
//     which answers every move recorded before it began;
//   - each pull request an issue link owes the window a read of and whose read is due
//     (readLinkedHeads), which an issue write that linked or unlinked it owed in its transaction
//     (Attributor.QueueLinkedReads), at most windowHeadReads of a repository, asking for
//     another refresh while reads it was owed are still due.
//
// A pull request whose reviews are unread waits for the complete pass, which reads it, by the
// list or directly (readRetained), whether or not it still holds an approval or a queue place: a
// read that failed or was refused, or one past windowReviewPages, is not read again on every wake.
// A link's read that GitHub refused waits windowLinkRetryAfter before a refresh asks for it again,
// and the complete pass reads it whatever its wait.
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
	ctx, cancel := r.clock.WithTimeout(githubrate.WithCaller(ctx, mergewindow.GitHubCaller), windowPassTimeout)
	defer cancel()
	var errs []error
	var cost windowPassCost
	var stopped []string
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
				array(select number from (
					select distinct r.number from pull_request_reviews r
					where r.repo = $1 and `+unconfirmedReview+`
						and not exists (select from pull_request_window_facts f
							where f.repo = r.repo and f.number = r.number and $2 = any(f.unread))
						and not exists (select from pull_request_heads h
							where lower(h.repo) = lower(r.repo) and h.number = r.number and h.state <> 'open')
					union
					select f.number from pull_request_window_facts f
					where f.repo = $1 and f.approval_history_at is distinct from f.updated_at
						and not ($2 = any(f.unread))
						and exists (select from pull_request_reviews r where r.repo = f.repo and r.number = f.number and r.state = 'APPROVED')
						and not exists (select from pull_request_heads h where lower(h.repo) = lower(f.repo) and h.number = f.number and h.state <> 'open')
				) due order by number)`, full, mergewindow.UnreadReviews).Scan(&queueDue, &approvals); err != nil {
			errs = append(errs, fmt.Errorf("merge window refresh %s: %w", full, err))
			if ctx.Err() != nil {
				stopped = r.repos[i:]
				break
			}
			if err := r.markApprovalsUnread(ctx, full); err != nil {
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
		errs = append(errs, r.refreshReads(cost.requests.Observe(ctx, repo.full), repo, asks, approvals, queueDue, &cost)...)
		if ctx.Err() != nil {
			stopped = r.repos[i+1:]
			break
		}
	}
	if len(stopped) > 0 {
		if err := r.markApprovalsUnread(ctx, stopped...); err != nil {
			errs = append(errs, fmt.Errorf("merge window approvals left unread: %w", err))
		}
	}
	if requests := cost.requests.Counts(); len(requests) > 0 || cost.queries > 0 || cost.linkedHeadsRead > 0 {
		r.logger.Info("dispatch: merge window refresh", "failed", len(errs), "queries", cost.queries, "points", cost.points,
			"github_time", cost.github, "wait", cost.wait, "checks_unread", cost.checksUnread,
			"queue_entries_unread", cost.queueEntriesUnread, "heads_written", cost.headsWritten,
			"heads_repaired", cost.headsRepaired, "heads_read", cost.linkedHeadsRead, "requests", requests)
	}
	return errors.Join(errs...)
}

// refreshReads is one repository's reads of a refresh, in Refresh's order, and the errors they
// met: the direct read of approvals and of the pull requests whose approval check a settlement
// asked a read of (asks), after which it ends each ask it took whether or not that read failed
// (answerApprovalCheckAsks), then the queue, then the linked pull requests. A rate limit, or the
// end of ctx, at a read ends the repository's reads where they stand; any other failure leaves the
// other reads to run.
func (r *WindowReconcile) refreshReads(ctx context.Context, repo windowRepo, asks windowApprovalCheckAsks, approvals []int, queueDue bool, cost *windowPassCost) []error {
	var errs []error
	// failed keeps err, naming what failed to read, and answers whether it ends the reads.
	failed := func(what string, err error) bool {
		errs = append(errs, fmt.Errorf("merge window %s %s: %w", what, repo.full, err))
		_, limited := githubapp.AsRateLimit(err)
		return limited || ctx.Err() != nil
	}
	if direct := asks.with(approvals); len(direct) > 0 {
		err := r.readDirect(ctx, repo, direct, cost)
		if answerErr := r.answerApprovalCheckAsks(ctx, repo.full, asks); answerErr != nil {
			errs = append(errs, fmt.Errorf("merge window approval check reads %s: %w", repo.full, answerErr))
		}
		if err != nil && failed("approvals", err) {
			return errs
		}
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
// one no read of an open pull request answered: the read failed or was cut short, or GitHub
// answered no pull request or a closed one. The mark keeps the check unread until a read answers
// it (windowApprovalCheck), and the complete pass reads it (readRetained) rather than each wake. A
// settlement that asked again during the read, or an event that fenced the read off and stamped
// the ask again (writePull), keeps its ask due and gets no mark. It writes on a context of its
// own, as markReviewsUnread does, so a read cut short by its deadline still ends the asks it took
// and asks nothing more, and it leaves updated_at as it is: the mark is no read of the pull
// request.
func (r *WindowReconcile) answerApprovalCheckAsks(ctx context.Context, repo string, asks windowApprovalCheckAsks) error {
	if len(asks.numbers) == 0 {
		return nil
	}
	writeCtx, cancel := r.clock.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	_, err := r.pool.Exec(writeCtx, `
		update pull_request_window_facts f set approval_check_asked_at = null, unread = `+unreadEditOf("f.unread", "$4", "$5")+`
		from unnest($2::integer[], $3::timestamptz[]) as asked(number, at)
		where f.repo = $1 and f.number = asked.number and f.approval_check_asked_at = asked.at`,
		repo, asks.numbers, asks.at, windowNames(mergewindow.UnreadApprovalCheck), windowNames())
	return err
}

// markApprovalsUnread marks unread the reviews of each open pull request of repos that holds an
// approval no writers-only read has answered (unconfirmedApproval), after a refresh stopped before
// reading them. It writes on a context of its own, as markReviewsUnread does, and leaves
// updated_at as it is: the mark is no read of the pull request, and only an answered read clears
// it.
func (r *WindowReconcile) markApprovalsUnread(ctx context.Context, repos ...string) error {
	writeCtx, cancel := r.clock.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	_, err := r.pool.Exec(writeCtx, `
		update pull_request_window_facts f set unread = `+unreadEdit("$2", "$3")+`
		where f.repo = any($1::text[]) and not ($4 = any(f.unread))
			and `+unconfirmedApproval+`
			and not exists (select from pull_request_heads h
				where lower(h.repo) = lower(f.repo) and h.number = f.number and h.state <> 'open')`,
		repos, windowNames(mergewindow.UnreadReviews), windowNames(), mergewindow.UnreadReviews)
	return err
}

// Pass reads every repository once, within windowPassTimeout on the reconcile's clock. A failed
// read of one repository, a rate limit's included, ends that repository's read alone, and the pass
// goes on to the next: GitHub budgets each installation of the App apart, its GraphQL points as
// well as its REST calls (githubapp.GraphQLInstallationScope), so a limit met on one repository's
// installation says nothing of another installation's, and the reads of a repository whose
// installation the limit does cover are held by githubapp's shared ledger before any is sent.
// Only the pass's deadline or a cancellation ends the pass. Its error names each repository whose
// read failed. Every call it makes to GitHub is counted under the window's caller
// (mergewindow.GitHubCaller).
func (r *WindowReconcile) Pass(ctx context.Context) error {
	if r == nil || len(r.repos) == 0 {
		return nil
	}
	ctx, cancel := r.clock.WithTimeout(githubrate.WithCaller(ctx, mergewindow.GitHubCaller), windowPassTimeout)
	defer cancel()
	start := r.clock.Now()
	var cost windowPassCost
	var errs []error
	for _, full := range r.repos {
		if err := r.repository(ctx, full, &cost); err != nil {
			errs = append(errs, fmt.Errorf("merge window %s: %w", full, err))
		}
		if ctx.Err() != nil {
			break
		}
	}
	r.logger.Info("dispatch: merge window reconcile pass", "repositories", len(r.repos), "failed", len(errs),
		"queries", cost.queries, "points", cost.points, "open_pages", cost.openPages, "github_time", cost.github, "wait", cost.wait,
		"checks_unread", cost.checksUnread, "queue_entries_unread", cost.queueEntriesUnread,
		"heads_written", cost.headsWritten, "heads_repaired", cost.headsRepaired, "heads_read", cost.linkedHeadsRead,
		"wall", r.clock.Now().Sub(start), "requests", cost.requests.Counts())
	return errors.Join(errs...)
}

// repository reads one repository completely, and records the read in
// merge_window_repositories only once every step of it has succeeded.
func (r *WindowReconcile) repository(ctx context.Context, full string, cost *windowPassCost) error {
	repo, err := settingRepo(full)
	if err != nil {
		return err
	}
	// Count the Attributor's reads and token requests under the setting's spelling.
	ctx = cost.requests.Observe(ctx, repo.full)
	var prior string
	if err := r.pool.QueryRow(ctx, `select base_sha from merge_window_repositories where repo = $1`, full).Scan(&prior); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	queue, err := r.readQueue(ctx, repo, cost)
	if err != nil {
		return err
	}
	if repo, err = repo.spelledAs(queue.nameWithOwner); err != nil {
		return err
	}
	required, err := r.readRules(ctx, repo, queue.branch)
	if err != nil {
		return err
	}
	// Read previously owed attributions before a new head repair can discover an incomplete one.
	if err := r.readLinkedHeads(ctx, repo, cost, true); err != nil {
		return err
	}
	seen, err := r.readOpen(ctx, repo, cost)
	if err != nil {
		return err
	}
	if err := r.readRetained(ctx, repo, seen, r.approvalCheck.CheckMode(required), cost); err != nil {
		return err
	}
	// The checks of a head that is no open pull request's head are kept only as long as a late
	// push could still make it one.
	if _, err := r.pool.Exec(ctx, `
		delete from pull_request_window_checks c
		where c.repo = $1 and c.updated_at < $2::timestamptz - $3::interval
			and not exists (select 1 from pull_request_heads h
				where lower(h.repo) = lower(c.repo) and h.number = c.number and h.head_sha = c.head_sha and h.state = 'open')`,
		full, queue.started, windowReplayHorizon); err != nil {
		return err
	}
	// read_at is when the complete read began, the oldest moment a fact it wrote is as of. The
	// base moves only if no push event moved it since the pass began.
	_, err = r.pool.Exec(ctx, `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, $2, $3, $4, $5)
		on conflict (repo) do update set default_branch = excluded.default_branch,
			base_sha = case when merge_window_repositories.base_sha = $6 then excluded.base_sha else merge_window_repositories.base_sha end,
			required_checks = excluded.required_checks, read_at = excluded.read_at`,
		full, queue.branch, queue.base, required, queue.started, prior)
	return err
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
		return time.Time{}, err
	}
	started, err := r.windowClock(ctx)
	if err != nil {
		return time.Time{}, err
	}
	begin := r.clock.Now()
	body, status, header, err := r.github.GraphQL(ctx, token, query, vars)
	elapsed := r.clock.Now().Sub(begin)
	wait := githubapp.GraphQLWait(elapsed, r.share)
	cost.queries++
	cost.github += elapsed
	cost.wait += wait
	// GitHub's received charge is evidence even when the data is refused or
	// the following pacing sleep is canceled. Never substitute query counts.
	if points, priced := githubrate.GraphQLCost(body); priced {
		cost.points += points
	}
	if waitErr := r.clock.Sleep(ctx, wait); waitErr != nil {
		return started, waitErr
	}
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

// windowClock is the database's clock now: the clock every event write stamps updated_at on,
// so a fence compares two readings of one clock.
func (r *WindowReconcile) windowClock(ctx context.Context) (time.Time, error) {
	var now time.Time
	err := r.pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now)
	return now, err
}

type windowRulesRead struct {
	branch, scope, etag string
	required            []string
}

// readRules reads the default branch's rules, at most windowRulePages pages, and answers the
// names they require: each required_status_checks context and each code_scanning rule's tools,
// as skills/legion-worker/references/merge-gate.md reads them. A rate limit comes back as the
// client's *githubapp.RateLimitError, which ends the repository's read (Pass).
func (r *WindowReconcile) readRules(ctx context.Context, repo windowRepo, branch string) ([]string, error) {
	token, err := r.github.RepositoryToken(ctx, repo.owner, repo.name)
	if err != nil {
		return nil, err
	}
	scope := r.github.TokenScope(token)
	r.rulesMu.Lock()
	cached := r.rulesCache[repo.full]
	r.rulesMu.Unlock()
	if scope == "" || scope != cached.scope || branch != cached.branch {
		cached = windowRulesRead{}
	}
	const pageSize = 100
	var validator string
	var names map[string]bool
	for page := 1; ; page++ {
		if page > windowRulePages {
			return nil, fmt.Errorf("branch rules of %s: more than %d pages", branch, windowRulePages)
		}
		path := fmt.Sprintf("/repos/%s/rules/branches/%s?per_page=%d&page=%d", repo.full, url.PathEscape(branch), pageSize, page)
		var etag string
		if page == 1 {
			etag = cached.etag
		}
		body, status, header, err := r.github.ReadConditionalWithin(ctx, token, path, etag, 1<<20)
		if err != nil {
			return nil, err
		}
		if status == http.StatusNotModified {
			if etag == "" {
				return nil, fmt.Errorf("branch rules of %s: 304 without a validator", branch)
			}
			if header.Get("Link") == "" {
				return cached.required, nil
			}
			// The page may no longer stand alone. Discard the validator and read once
			// without it, so this pass can discover and read the rest.
			r.rulesMu.Lock()
			delete(r.rulesCache, repo.full)
			r.rulesMu.Unlock()
			body, status, header, err = r.github.Read(ctx, token, path)
			if err != nil {
				return nil, err
			}
		}
		if err := githubapp.CheckResponse(status, header, body); err != nil {
			return nil, fmt.Errorf("branch rules of %s: %w", branch, err)
		}
		var rules []struct {
			Type       string `json:"type"`
			Parameters struct {
				Checks []struct {
					Context string `json:"context"`
				} `json:"required_status_checks"`
				Tools []struct {
					Tool string `json:"tool"`
				} `json:"code_scanning_tools"`
			} `json:"parameters"`
		}
		if err := json.Unmarshal(body, &rules); err != nil {
			return nil, fmt.Errorf("branch rules of %s: %w", branch, err)
		}
		if rules == nil {
			return nil, fmt.Errorf("branch rules of %s: expected a rules array", branch)
		}
		// A full page can acquire a successor without its own content changing. Revalidate
		// only a complete short first page, never rely on a 304 to prove pagination.
		if page == 1 && len(rules) < pageSize && header.Get("Link") == "" {
			validator = header.Get("ETag")
		}
		if names == nil {
			names = make(map[string]bool)
		}
		for _, rule := range rules {
			switch rule.Type {
			case "required_status_checks":
				for _, check := range rule.Parameters.Checks {
					names[check.Context] = true
				}
			case "code_scanning":
				for _, tool := range rule.Parameters.Tools {
					names[tool.Tool] = true
				}
			}
		}
		if !strings.Contains(header.Get("Link"), `rel="next"`) {
			break
		}
	}
	delete(names, "")
	required := make([]string, 0, len(names))
	for name := range names {
		required = append(required, name)
	}
	sort.Strings(required)
	r.rulesMu.Lock()
	if scope != "" && validator != "" {
		if r.rulesCache == nil {
			r.rulesCache = make(map[string]windowRulesRead, len(r.repos))
		}
		r.rulesCache[repo.full] = windowRulesRead{branch: branch, scope: scope, etag: validator, required: required}
	} else {
		delete(r.rulesCache, repo.full)
	}
	r.rulesMu.Unlock()
	return required, nil
}

// windowReviewArgs are the arguments of every read of a pull request's opinionated reviews, its
// first page and each page after it. writersOnly answers the reviews of accounts that can write to
// the repository alone, the approvals GitHub counts: its default, false, answers every account's,
// and a public repository takes an approving review from any account. Every review the reconcile
// writes is such a review (writePull), so it carries write access.
const windowReviewArgs = `first:20,writersOnly:true`

// windowReviewNodes is what every read of a pull request's opinionated reviews asks of each one.
const windowReviewNodes = `pageInfo{hasNextPage endCursor} nodes{databaseId state submittedAt author{login} commit{oid}}`

// Only approvals and dismissed reviews can supply historical independent reads or their boundary.
const windowHistoryArgs = `first:20,states:[APPROVED,DISMISSED]`

// Historical approval evidence is distinct from the latest opinion that grants readiness. GitHub
// gives each historical review its own current push-authority evidence, rather than inferring it
// from an association such as CONTRIBUTOR.
const windowHistoryNodes = `pageInfo{hasNextPage endCursor} nodes{databaseId state submittedAt authorCanPushToRepository author{login} commit{oid}}`

// windowPullSelection is what the list and the direct read ask of each pull request where no
// approval check is configured (WindowReconcile.selection). GraphQL provides the stack
// membership, so no per-pull-request REST read is needed, and the mergeable answer, whether the
// pull request's merge conflicts with its base (writePull).
const windowPullSelection = `number state updatedAt headRefOid headRefName baseRefName isCrossRepository isDraft mergeable stack{number baseRefName} latestOpinionatedReviews(` + windowReviewArgs + `){` + windowReviewNodes + `} reviews(` + windowHistoryArgs + `){` + windowHistoryNodes + `}`

// windowApprovalCheckPage is the most check suites of the App, and the most runs of the check's
// name in each suite, a read of the approval check takes: an answer with more pages of either is
// none the window can read whole (windowApprovalCheckOf), and leaves the check unread. An App has
// one suite at a commit unless it creates more, and the runs' filter (CheckRunType LATEST, by the
// check's name) answers one run in a suite, so a second suite or run is rare. What GitHub prices
// the selection at is measured in cmd/dispatch/README.md.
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
// where none counts, and whether that answer is a read of it. A filter is a request, not proof: a
// run counts only where the answer itself names check's App as its suite's App, p's head
// (headRefOid) as its suite's commit and check's name as its own name, and of those that count the
// newest is the one with the greatest id. Its head and App are the answer's own, and its
// conclusion is GitHub's word in lower case, as REST and the webhooks spell it, "" with its
// completion time zero while it has not completed. An answer GitHub refused a part of
// (ApprovalCheckUnread), one that holds no approval check, one whose last commit is not p's head,
// one with a null where a counting suite or run should be or a counting run with no id, and one
// with more suites or runs than a page holds is no read: never an answer that no run counts.
func windowApprovalCheckOf(p windowGitHubPull, check mergewindow.ApprovalCheck) (*mergewindow.ApprovalCheckRun, bool) {
	answer := p.ApprovalCheck
	if p.ApprovalCheckUnread || answer == nil || p.Head == "" || len(answer.Nodes) == 0 {
		return nil, false
	}
	last := answer.Nodes[len(answer.Nodes)-1]
	if last == nil || last.Commit == nil || last.Commit.OID != p.Head || last.Commit.Suites == nil || last.Commit.Suites.PageInfo.HasNextPage {
		return nil, false
	}
	var newest *mergewindow.ApprovalCheckRun
	for _, suite := range last.Commit.Suites.Nodes {
		switch {
		case suite == nil:
			return nil, false
		case suite.App == nil || suite.App.DatabaseID != check.AppID || suite.Commit == nil || suite.Commit.OID != p.Head:
			continue
		case suite.Runs == nil || suite.Runs.PageInfo.HasNextPage:
			return nil, false
		}
		for _, run := range suite.Runs.Nodes {
			switch {
			case run == nil:
				return nil, false
			case run.Name != check.Name:
				continue
			case run.DatabaseID <= 0:
				return nil, false
			case newest != nil && run.DatabaseID <= newest.ID:
				continue
			}
			newest = &mergewindow.ApprovalCheckRun{Head: suite.Commit.OID, AppID: suite.App.DatabaseID, ID: run.DatabaseID}
			if run.Status == "COMPLETED" && run.Conclusion != "" && run.CompletedAt != nil {
				newest.Conclusion, newest.CompletedAt = strings.ToLower(run.Conclusion), *run.CompletedAt
			}
		}
	}
	return newest, true
}

type windowPage struct {
	HasNextPage bool   `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}

type windowReview struct {
	DatabaseID  int64     `json:"databaseId"`
	State       string    `json:"state"`
	SubmittedAt time.Time `json:"submittedAt"`
	CanPush     *bool     `json:"authorCanPushToRepository,omitempty"`
	WasApproved bool      `json:"wasApproved,omitempty"`
	Author      *struct {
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

// windowGitHubPull is one pull request as windowPullSelection reads it. StackUnread is set when
// GitHub refused its stack fields (acceptWindowErrors), where a null stack means no stack, or
// answered a stack without its number or trunk (readPull). ReviewsUnread is set when readPull did
// not read its reviews, or its approval history (History), to their end: Reviews and History then
// hold only the pages it read. Mergeable is GitHub's MergeableState: CONFLICTING, MERGEABLE or
// UNKNOWN, "" where the answer holds none. ApprovalCheck is its answer to
// windowApprovalCheckSelection, nil where the read asked none or GitHub answered null, and
// ApprovalCheckUnread is set when GitHub refused a part of it (acceptWindowErrors).
type windowGitHubPull struct {
	Number              int                        `json:"number"`
	State               string                     `json:"state"`
	UpdatedAt           *time.Time                 `json:"updatedAt"`
	Head                string                     `json:"headRefOid"`
	HeadRef             string                     `json:"headRefName"`
	BaseRef             string                     `json:"baseRefName"`
	Cross               *bool                      `json:"isCrossRepository"`
	Draft               bool                       `json:"isDraft"`
	Mergeable           string                     `json:"mergeable"`
	Reviews             windowReviews              `json:"latestOpinionatedReviews"`
	History             *windowReviews             `json:"reviews"`
	Stack               *windowStack               `json:"stack"`
	StackUnread         bool                       `json:"-"`
	ReviewsUnread       bool                       `json:"-"`
	ApprovalCheck       *windowApprovalCheckAnswer `json:"approvalCheck"`
	ApprovalCheckUnread bool                       `json:"-"`
}

// approved is whether p holds an opinionated approval at any commit.
func (p windowGitHubPull) approved() bool {
	return slices.ContainsFunc(p.Reviews.Nodes, func(v windowReview) bool { return v.opinion() && v.State == "APPROVED" })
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
// aliased pull request, nil where GitHub answered null.
type windowDirectRead struct {
	Repository *windowDirectRepository `json:"repository"`
}

type windowDirectRepository struct {
	NameWithOwner string
	Pulls         map[string]*windowGitHubPull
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
// or reviews beyond the first page, so readPull can finish their reviews within windowReviewPages.
// It answers the numbers it recorded. No query asks for statusCheckRollup.
//
// A pull request whose read fails does not stop the list: readPull has recorded what it could of
// it, its reviews unread where a page of them failed, and readOpen reads and records every pull
// request listed after it, so one that fails on every pass hides none of them from the window.
// Once the list is read, readOpen answers each such failure, joined, and the pass fails. A rate
// limit or the end of the read's context stops the list at the pull request whose read met it,
// since every read after it would meet it too, and a page of the list that fails stops it there;
// either answers the failures before it first, then its own.
func (r *WindowReconcile) readOpen(ctx context.Context, repo windowRepo, cost *windowPassCost) (seen map[int]bool, err error) {
	query := `query($owner:String!,$name:String!,$cursor:String){repository(owner:$owner,name:$name){nameWithOwner pullRequests(states:OPEN,first:100,after:$cursor){pageInfo{hasNextPage endCursor} nodes{` + r.selection + `}}}rateLimit{cost}}`
	seen = map[int]bool{}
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
			if pull.Number <= 0 {
				return nil, errors.New("the open pull request list returned a node that is no pull request")
			}
			if !pull.approved() && !pull.Reviews.PageInfo.HasNextPage {
				continue
			}
			_, err := r.readPull(ctx, answered, pull, started, cost)
			if err == nil {
				seen[pull.Number] = true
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

// readRetained reads directly (readDirect) each pull request the list did not record and that is
// not closed, of those Dispatch holds with an APPROVED review, one a writers-only read answered or
// one an event recorded that no such read has answered yet, as queued, or with its reviews unread.
// The list records only open pull requests that hold an approval, or whose further reviews
// readPull reads: a retained one whose approval is gone, queued without one, whose reviews are
// unread, or no longer open is read directly. Only a read that answers clears a pull request's
// reviews from unread, no event does, so one whose approval went after a failed read is read here
// too, else the mark would outlive the approval.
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
	statement, args := windowRetained, []any{repo.full, mergewindow.UnreadReviews}
	if checkMode {
		statement = windowRetainedHead + windowRetainedCheckArms + windowRetainedTail
		args = append(args, mergewindow.UnreadApprovalCheck, r.approvalCheck.Name)
	}
	rows, err := r.pool.Query(ctx, statement, args...)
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
// of $1 it reads ($2 is mergewindow.UnreadReviews), windowRetained, cut where check mode adds its
// arms (windowRetainedCheckArms): UNION and EXCEPT group left to right, so each arm adds its rows
// before the tail takes out every pull request that is not open and orders the rest.
const (
	windowRetainedHead = `
		select number from pull_request_reviews where repo = $1 and state = 'APPROVED'
		union select number from pull_request_window_facts where repo = $1 and (queued or $2 = any(unread))`
	windowRetainedTail = `
		except select number from pull_request_heads where lower(repo) = lower($1) and state <> 'open'
		order by number`
	windowRetained = windowRetainedHead + windowRetainedTail
)

// windowRetainedCheckArms is what readRetained reads more in check mode, between
// windowRetainedHead and windowRetainedTail, $3 being mergewindow.UnreadApprovalCheck and $4 the
// approval check's name.
const windowRetainedCheckArms = `
		union select number from pull_request_window_facts where repo = $1 and $3 = any(unread)
		union select f.number from pull_request_window_facts f
			join pull_request_heads h on lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open'
			where f.repo = $1 and (
				f.approval_check_run_id is not null and (f.approval_check_head is distinct from h.head_sha or f.approval_check_name is distinct from $4)
				or exists (select from pull_request_window_checks c
					cross join jsonb_array_elements(case jsonb_typeof(c.settlement->'check_runs') when 'array' then c.settlement->'check_runs' else '[]' end) run
					where c.repo = f.repo and c.number = f.number and c.head_sha = h.head_sha and run->>'name' = $4
						and not coalesce(f.approval_check_head = h.head_sha and f.approval_check_name = $4
							and f.approval_check_run_id = (run->>'id')::bigint
							and f.approval_check_conclusion is not distinct from run->>'conclusion', false)))`

// readDirect reads numbers directly, 20 to a query as aliased pullRequest fields of the
// reconcile's selection (WindowReconcile.selection) beside the repository's nameWithOwner, and
// records each pull request GitHub answers (readPull) under that name, which the listener keys its
// CI records by. A pull request GitHub answers null for has its state and reviews marked unread,
// unless an event reached its row since the read began (markUnread). Any error, a refused or
// rate-limited query, a deadline or a failed write among them, marks unread the reviews of every
// number this read did not write, the rest of its batch and every later batch included
// (markReviewsUnread): what it would have read is unknown, never an answer that no writer
// approved. A pull request written before the error keeps what its writers-only read returned.
func (r *WindowReconcile) readDirect(ctx context.Context, repo windowRepo, numbers []int, cost *windowPassCost) error {
	const perQuery = 20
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
		case data.Repository == nil:
			err = errors.New("the direct read answered no repository")
		default:
			answered, err = repo.spelledAs(data.Repository.NameWithOwner)
		}
		if err != nil {
			return errors.Join(err, r.markReviewsUnread(ctx, repo, numbers[start:]...))
		}
		for i, number := range batch {
			left := numbers[start+i:]
			pull := data.Repository.Pulls["p"+strconv.Itoa(i)]
			if pull == nil {
				if err := r.markUnread(ctx, repo, number, started, mergewindow.UnreadState, mergewindow.UnreadReviews); err != nil {
					return errors.Join(err, r.markReviewsUnread(ctx, repo, left...))
				}
				continue
			}
			if pull.Number != number {
				return errors.Join(fmt.Errorf("the direct read of #%d answered #%d", number, pull.Number), r.markReviewsUnread(ctx, repo, left...))
			}
			wrote, err := r.readPull(ctx, answered, *pull, started, cost)
			if err != nil {
				if wrote {
					left = left[1:]
				}
				return errors.Join(err, r.markReviewsUnread(ctx, repo, left...))
			}
		}
	}
	return nil
}

// markReviewsUnread marks the reviews of numbers unread after a read of them failed, as
// readQueue's failure write marks the queue: on a context of its own, so a read cut short by its
// deadline still marks its pull requests, and over whatever an event wrote since the read began,
// since no other read of the reviews runs while this one holds the lease and no event clears them
// from unread. The opinions Dispatch holds stay as they are; the next writers-only read that
// answers clears the mark.
func (r *WindowReconcile) markReviewsUnread(ctx context.Context, repo windowRepo, numbers ...int) error {
	if len(numbers) == 0 {
		return nil
	}
	writeCtx, cancel := r.clock.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	_, err := r.pool.Exec(writeCtx, `
		update pull_request_window_facts set unread = `+unreadEdit("$3", "$4")+`
		where repo = $1 and number = any($2::integer[]) and not (unread && $3::text[])`,
		repo.full, numbers, windowNames(mergewindow.UnreadReviews), windowNames())
	return err
}

// readPull records one pull request GitHub answered, read at started, after reading the rest of
// its reviews, at most windowReviewPages pages in all, and, once those are read to their end, its
// approval history (readApprovalHistory). A pull request with more pages of either, whose further
// page answers no pull request or fails, whose page cursor of its reviews does not advance, or
// whose history GitHub answers in a form every read of it meets again (errWindowHistoryRefused),
// is recorded with its reviews unread: its head row and facts are written from this read, and its
// review rows and approval history are left as they were (ReviewsUnread), so a pull request no
// event has reached is still a subject of the window, judged unknown unless GitHub answers it
// CONFLICTING at its head and base: outside the merge queue, mergewindow.Ready refuses it on that
// conflict before it reads the reviews, so it holds no other pull request. That write of its facts
// has a context of its own, bound to a second as markReviewsUnread's is, so a page that the read's
// cancellation or deadline cut short still records the pull request. Nothing is written over an
// event that reached the row since started, except that a query of its reviews or history that
// fails also marks the reviews unread over it (markReviewsUnread). That failure is the first error
// readPull returns, after these writes, and no checks are read after it; each other case of
// reviews unread returns none, so the read goes on to the next pull request. The head row is
// written or repaired after a failure (headRow) only while the read's context is live, the failure
// is no rate limit and the write of the facts did not fail: headRow writes a missing row only from
// a GitHub read of the pull request, so once the read's context ended or a rate limit ended the
// repository's read, the head row waits for the next pass. It answers whether it wrote the pull
// request from this read, also when a later step fails. A pull request that is no longer open
// loses its reviews, so it leaves the retained set, and an open head row it still has is repaired
// (headRow). An open one gets a head row where none is open, and has one that holds another head,
// head branch or base than this read answered repaired (headRow), and, approved at any commit, or
// with a run of the approval check read at its head (windowApprovalCheckOf), has its head's checks
// read when this read wrote its row: a row an event reached since started keeps what the event
// wrote, and its checks wait for the next read.
func (r *WindowReconcile) readPull(ctx context.Context, repo windowRepo, p windowGitHubPull, started time.Time, cost *windowPassCost) (bool, error) {
	var cursor *string
	var failed error
	for page := 1; p.Reviews.PageInfo.HasNextPage; page++ {
		if page >= windowReviewPages {
			p.ReviewsUnread = true
			break
		}
		var err error
		if cursor, err = nextWindowCursor(cursor, p.Reviews.PageInfo); err != nil {
			r.logger.Warn("dispatch: merge window reconcile: a pull request's reviews are left unread",
				"repo", repo.full, "number", p.Number, "error", err)
			p.ReviewsUnread = true
			break
		}
		var next *windowGitHubPull
		next, failed = r.nextWindowReviewPage(ctx, repo, p.Number, "latestOpinionatedReviews", windowReviewArgs, windowReviewNodes, *cursor, cost)
		if failed != nil || next == nil {
			p.ReviewsUnread = true
			break
		}
		p.Reviews.Nodes = append(p.Reviews.Nodes, next.Reviews.Nodes...)
		p.Reviews.PageInfo = next.Reviews.PageInfo
	}
	open := p.State == "" || strings.EqualFold(p.State, "OPEN")
	if open && !p.ReviewsUnread {
		switch err := r.readApprovalHistory(ctx, repo, &p, cost); {
		case errors.Is(err, errWindowHistoryRefused):
			r.logger.Warn("dispatch: merge window reconcile: a pull request's approval history is left unread",
				"repo", repo.full, "number", p.Number, "error", err)
			p.ReviewsUnread = true
		case err != nil:
			failed, p.ReviewsUnread = err, true
		}
	}
	// A stack without its number or trunk is no answer about the stack.
	if p.Stack != nil && (p.Stack.Number <= 0 || p.Stack.BaseRef == "") {
		p.Stack, p.StackUnread = nil, true
	}
	var checkRun *mergewindow.ApprovalCheckRun
	var checkAnswered bool
	if r.approvalCheck.Name != "" {
		checkRun, checkAnswered = windowApprovalCheckOf(p, r.approvalCheck)
	}
	writeCtx := ctx
	if p.ReviewsUnread {
		var cancel context.CancelFunc
		writeCtx, cancel = r.clock.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
	}
	wrote, err := r.writePull(writeCtx, repo, p, open, started, checkRun, checkAnswered)
	if failed != nil {
		errs := []error{failed, err, r.markReviewsUnread(ctx, repo, p.Number)}
		if _, limited := githubapp.AsRateLimit(failed); !limited && err == nil && ctx.Err() == nil {
			errs = append(errs, r.headRow(ctx, repo, p, open, wrote, cost))
		}
		return wrote, errors.Join(errs...)
	}
	if err != nil {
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

// errWindowHistoryRefused marks a refusal of one pull request's approval history that every read
// of it meets again: more than windowReviewPages pages of history or of dismissals, a page cursor
// that does not advance, an answer with no history or no dismissals where it asked for them, a
// dismissed review whose origin no dismissal event names, a review whose writer authority is
// omitted, and an approval with no commit, ID or time. readPull leaves that pull request's reviews
// unread for it and reads on, as it does past windowReviewPages of opinions or at a cursor of them
// that does not advance; a query that fails is no such refusal.
var errWindowHistoryRefused = errors.New("unreadable approval history")

// refuseWindowHistory is errWindowHistoryRefused, with the reason format and args give.
func refuseWindowHistory(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errWindowHistoryRefused, fmt.Sprintf(format, args...))
}

// readApprovalHistory follows every page before replacing the persisted history.
// windowReviewPages refuses an incomplete history (errWindowHistoryRefused) rather than silently
// forgetting older reads.
func (r *WindowReconcile) readApprovalHistory(ctx context.Context, repo windowRepo, p *windowGitHubPull, cost *windowPassCost) error {
	if p.History == nil {
		return refuseWindowHistory("the approval history of #%d was not read", p.Number)
	}
	var cursor *string
	for page := 1; p.History.PageInfo.HasNextPage; page++ {
		if page >= windowReviewPages {
			return refuseWindowHistory("the approval history of #%d exceeds %d pages", p.Number, windowReviewPages)
		}
		var err error
		if cursor, err = nextWindowCursor(cursor, p.History.PageInfo); err != nil {
			return refuseWindowHistory("the approval history of #%d: %v", p.Number, err)
		}
		next, err := r.nextWindowReviewPage(ctx, repo, p.Number, "reviews", windowHistoryArgs, windowHistoryNodes, *cursor, cost)
		if err != nil {
			return err
		}
		if next == nil || next.History == nil {
			return refuseWindowHistory("the approval history of #%d was not read", p.Number)
		}
		p.History.Nodes = append(p.History.Nodes, next.History.Nodes...)
		p.History.PageInfo = next.History.PageInfo
	}
	if err := r.readReviewDismissals(ctx, repo, p, cost); err != nil {
		return err
	}
	for _, review := range p.History.Nodes {
		if review.Author != nil && review.CanPush == nil {
			return refuseWindowHistory("the approval history of #%d omitted a review's writer authority", p.Number)
		}
		if (review.State == "APPROVED" || review.WasApproved) &&
			(review.Commit == nil || review.Commit.OID == "" || review.DatabaseID <= 0 || review.SubmittedAt.IsZero()) {
			return refuseWindowHistory("the approval history of #%d omitted an approval's commit, ID or submission time", p.Number)
		}
	}
	return nil
}

// nextWindowReviewPage reads the page after cursor of pull request number's review connection
// field, asked with args for nodes: its opinions (latestOpinionatedReviews, windowReviewArgs and
// windowReviewNodes; readPull) or its approval history (reviews, windowHistoryArgs and
// windowHistoryNodes; readApprovalHistory). It answers the pull request as GitHub answered it,
// holding that page alone, or nil where GitHub answered no pull request.
func (r *WindowReconcile) nextWindowReviewPage(ctx context.Context, repo windowRepo, number int, field, args, nodes, cursor string, cost *windowPassCost) (*windowGitHubPull, error) {
	var data struct {
		Repository *struct {
			Pull *windowGitHubPull `json:"pullRequest"`
		} `json:"repository"`
	}
	if _, err := r.query(ctx, repo, `query($owner:String!,$name:String!,$number:Int!,$cursor:String!){repository(owner:$owner,name:$name){pullRequest(number:$number){`+field+`(`+args+`,after:$cursor){`+nodes+`}}}rateLimit{cost}}`,
		map[string]any{"owner": repo.owner, "name": repo.name, "number": number, "cursor": cursor}, &data, cost); err != nil {
		return nil, err
	}
	if data.Repository == nil {
		return nil, nil
	}
	return data.Repository.Pull, nil
}

// A dismissed review's current state does not say whether it was an approval. A review's origin
// never changes, so the history the pull request's last complete read stored answers it for each
// dismissed review that history holds, whether or not the history is still current: one stored
// APPROVED was an approval, and one stored DISMISSED keeps the origin the read that stored it
// found. Only a review no stored history holds, as on a cold read, asks GitHub: its dismissal
// event supplies that origin, so the read preserves the actual first-approved boundary.
func (r *WindowReconcile) readReviewDismissals(ctx context.Context, repo windowRepo, p *windowGitHubPull, cost *windowPassCost) error {
	pending := map[int64]*windowReview{}
	for i := range p.History.Nodes {
		review := &p.History.Nodes[i]
		if review.State == "DISMISSED" {
			pending[review.DatabaseID] = review
		}
	}
	if len(pending) == 0 {
		return nil
	}
	var stored []byte
	if err := r.pool.QueryRow(ctx, `
		select approval_history->'reviews' from pull_request_window_facts where repo = $1 and number = $2`,
		repo.full, p.Number).Scan(&stored); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if stored != nil {
		var known []windowReview
		if err := json.Unmarshal(stored, &known); err != nil {
			return fmt.Errorf("the stored approval history of #%d: %w", p.Number, err)
		}
		for _, origin := range known {
			review := pending[origin.DatabaseID]
			if review == nil {
				continue
			}
			switch origin.State {
			case "APPROVED":
				review.WasApproved = true
			case "DISMISSED":
				review.WasApproved = origin.WasApproved
			default:
				continue
			}
			delete(pending, origin.DatabaseID)
		}
		if len(pending) == 0 {
			return nil
		}
	}
	var cursor *string
	for page := 0; ; page++ {
		if page >= windowReviewPages {
			return refuseWindowHistory("the review dismissals of #%d exceed %d pages", p.Number, windowReviewPages)
		}
		var data struct {
			Repository *struct {
				Pull *struct {
					Items *struct {
						PageInfo windowPage `json:"pageInfo"`
						Nodes    []struct {
							Previous string `json:"previousReviewState"`
							Review   *struct {
								DatabaseID int64 `json:"databaseId"`
							} `json:"review"`
						} `json:"nodes"`
					} `json:"timelineItems"`
				} `json:"pullRequest"`
			} `json:"repository"`
		}
		if _, err := r.query(ctx, repo, `query($owner:String!,$name:String!,$number:Int!,$cursor:String){repository(owner:$owner,name:$name){pullRequest(number:$number){timelineItems(first:20,after:$cursor,itemTypes:[REVIEW_DISMISSED_EVENT]){pageInfo{hasNextPage endCursor} nodes{... on ReviewDismissedEvent{previousReviewState review{databaseId}}}}}}rateLimit{cost}}`,
			map[string]any{"owner": repo.owner, "name": repo.name, "number": p.Number, "cursor": cursor}, &data, cost); err != nil {
			return err
		}
		if data.Repository == nil || data.Repository.Pull == nil || data.Repository.Pull.Items == nil {
			return refuseWindowHistory("the review dismissals of #%d were not read", p.Number)
		}
		items := data.Repository.Pull.Items
		for _, event := range items.Nodes {
			if event.Review == nil {
				continue
			}
			if review := pending[event.Review.DatabaseID]; review != nil && event.Previous != "" {
				review.WasApproved = event.Previous == "APPROVED"
				delete(pending, event.Review.DatabaseID)
			}
		}
		if len(pending) == 0 {
			return nil
		}
		if !items.PageInfo.HasNextPage {
			return refuseWindowHistory("the approval history of #%d has %d dismissed reviews with unread origins", p.Number, len(pending))
		}
		var err error
		if cursor, err = nextWindowCursor(cursor, items.PageInfo); err != nil {
			return refuseWindowHistory("the review dismissals of #%d: %v", p.Number, err)
		}
	}
}

// writePull writes one pull request's reviews and facts in one transaction, unless an event
// reached its facts row after started. It answers whether it wrote. Every review it writes is one
// GitHub answered to a writers-only read (windowReviewArgs), so it carries write access, and the
// opinions it replaces, an event's approval no read had answered among them, go with the rest.
//
// A read an event fenced off writes nothing, so an approval no writers-only read has answered
// would count for nothing, and an approval history the event overtook would stay unread, until the
// next complete pass. While the pull request holds such an approval, or an approval and such a
// history (notifyFencedReviewRead), and its reviews are read, the read asks for another refresh
// (MergeWindowRefreshChannel), which reads it again a windowWakeGap later at the reconcile's pace;
// an event that touches the row again fences that read too, so the reads go on only while events
// do. So does a fenced read of a pull request a settlement asked a read of the approval check for
// (askFencedApprovalCheckRead), whose ask the refresh that took it would otherwise end.
//
// A read that did not reach the end of an open pull request's reviews or approval history
// (ReviewsUnread) leaves its review rows and its approval history as they were and marks its
// reviews unread, and writes its head and facts as any other read does: the history, left with an
// approval_history_at the write's updated_at moves past, is then not current, so the window takes
// none until a read of it completes.
//
// A read that answers the pull request closed or merged also records the head it answered that
// at (closed_head), in the same fenced write, which keeps the pull request out of every chain
// while it is the facts' head (windowLayers); a read that answers it open clears it. That is the
// window's own record, for the case where the read of the pull request that would close its head
// row does not settle it (headRow): it writes nothing in pull_request_heads, and says nothing of
// a merge.
//
// The read's mergeable answer goes in the same fenced write: CONFLICTING records the head and the
// base branch it was answered at (conflicting_head, conflicting_base_ref), MERGEABLE clears them,
// and UNKNOWN, or no answer, leaves them as they are, so GitHub's last answer for a head and base
// stands while GitHub computes the next one. The window reads the pair only at the head row's
// head and base (readWindowPullRequests), so an answer at one head or base never holds another.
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
	var older, queueBaseChanged bool
	var previousFirst []byte
	if err := tx.QueryRow(ctx, `
		select updated_at < $3,
			(queued or queue_request is not null) and stack_base <> '' and stack_base <> $4,
			approval_history->'first'
		from pull_request_window_facts where repo = $1 and number = $2 for update`,
		repo.full, p.Number, started, p.BaseRef).Scan(&older, &queueBaseChanged, &previousFirst); err != nil {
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
	// history is the approval history this read read whole, written over the stored one; nil
	// leaves that as it is (approval_history, approval_history_at).
	var history []byte
	if open && reviewsRead && p.History != nil {
		record := windowApprovalHistory{Reviews: p.History.Nodes}
		if record.Reviews == nil {
			record.Reviews = []windowReview{}
		}
		if previousFirst != nil {
			if err := json.Unmarshal(previousFirst, &record.First); err != nil {
				return false, err
			}
		}
		for i := range record.Reviews {
			review := &record.Reviews[i]
			if review.State != "APPROVED" && !review.WasApproved {
				continue
			}
			if record.First == nil || cmp.Or(review.SubmittedAt.Compare(record.First.SubmittedAt), cmp.Compare(review.DatabaseID, record.First.DatabaseID)) < 0 {
				record.First = review
			}
		}
		history, err = json.Marshal(record)
		if err != nil {
			return false, err
		}
	}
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
	add, clear := windowNames(), windowNames(mergewindow.UnreadState)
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
	var checkID, checkApp *int64
	var checkConclusion *string
	var checkCompleted *time.Time
	if answered && checkRun != nil {
		checkID, checkApp = &checkRun.ID, &checkRun.AppID
		if checkRun.Conclusion != "" {
			checkConclusion, checkCompleted = &checkRun.Conclusion, &checkRun.CompletedAt
		}
	}
	if _, err := tx.Exec(ctx, `
		with stamp as materialized (select clock_timestamp() as written_at)
		update pull_request_window_facts
		set head_sha = $3, draft = $4, updated_at = stamp.written_at,
			approval_history = case when $16::jsonb is not null then $16::jsonb else approval_history end,
			approval_history_at = case when $16::jsonb is not null then stamp.written_at else approval_history_at end,
			event_at = greatest(event_at, $5),
			stack_head = case when $6 then stack_head else $3 end,
			stack_base = case when $6 then stack_base else $7 end,
			stack_number = case when $6 then stack_number else $8 end,
			stack_base_ref = case when $6 then stack_base_ref else $9 end,
			queue_request = case when $13 then nextval('merge_window_queue_requests') else queue_request end,
			cross_repository = coalesce($10, cross_repository),
			closed_head = case when $14 then null else $3 end,
			conflicting_head = case $15::text when 'CONFLICTING' then $3 when 'MERGEABLE' then null else conflicting_head end,
			conflicting_base_ref = case $15::text when 'CONFLICTING' then $7 when 'MERGEABLE' then null else conflicting_base_ref end,
			approval_check_head = case when $17 then $3 else approval_check_head end,
			approval_check_name = case when $17 then $18 else approval_check_name end,
			approval_check_run_id = case when $17 then $19::bigint else approval_check_run_id end,
			approval_check_app_id = case when $17 then $20::bigint else approval_check_app_id end,
			approval_check_conclusion = case when $17 then $21::text else approval_check_conclusion end,
			approval_check_completed_at = case when $17 then $22::timestamptz else approval_check_completed_at end,
			approval_check_answered = case when $17 then greatest(approval_check_answered, (
				select max((run->>'id')::bigint) from pull_request_window_checks c
				cross join jsonb_array_elements(case jsonb_typeof(c.settlement->'check_runs') when 'array' then c.settlement->'check_runs' else '[]' end) run
				where c.repo = $1 and c.number = $2 and c.head_sha = $3 and c.updated_at < $24 and run->>'name' = $18))
				else approval_check_answered end,
			approval_check_asked_at = case when $23 and approval_check_asked_at < $24 then null else approval_check_asked_at end,
			unread = `+unreadEdit("$11", "$12")+`
		from stamp where repo = $1 and number = $2`,
		repo.full, p.Number, p.Head, p.Draft, p.UpdatedAt, keepStack, p.BaseRef, number, trunk, p.Cross, add, clear, refreshQueue, open, p.Mergeable, history,
		answered, r.approvalCheck.Name, checkID, checkApp, checkConclusion, checkCompleted, checkRead, started); err != nil {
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
// state unread (approvalReadiness) and every pull request it would hold Not judged; the third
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
// A rate limit ends the repository's read (Pass); any other failure is logged. The next pass
// tries an open pull request again, since the list or the direct read returns it again. A pull
// request this read answered closed or merged is not read again: its reviews went with this
// read. So a read that leaves its open row as it is (refused, a 404, a server error) or writes it
// open stays as it is until an event, and the window holds this read's own answer instead
// (closed_head, writePull), which keeps the pull request out of every chain. A read that answers a
// head other than this read's leaves the row and the facts apart, which the window reads as a
// state it has not read whole, never as a verdict.
func (r *WindowReconcile) headRow(ctx context.Context, repo windowRepo, p windowGitHubPull, open, wrote bool, cost *windowPassCost) error {
	var differs, linkOwed bool
	err := r.pool.QueryRow(ctx, `
		select h.head_sha <> $3 or h.head_ref <> $4 or h.base_ref <> $5,
			exists (select from pull_request_link_reads l where l.repo = lower($1) and l.number = $2)
		from pull_request_heads h
		where lower(h.repo) = lower($1) and h.number = $2 and h.state = 'open'
		limit 1`, repo.full, p.Number, p.Head, p.HeadRef, p.BaseRef).Scan(&differs, &linkOwed)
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
	_, err = r.attributor.refreshPullRequestHead(ctx, r.clock, r.pool, r.github, r.broker, repo.gitHubName(), p.Number, r.clock.Now(), false)
	if _, limited := githubapp.AsRateLimit(err); limited {
		return err
	}
	if err != nil {
		message := "dispatch: merge window reconcile: write the head row of a pull request no event reached"
		if stored {
			message = "dispatch: merge window reconcile: repair the head row of a pull request an event left behind"
		}
		r.logger.Warn(message, "repo", repo.full, "number", p.Number, "error", err)
		return nil
	}
	if stored {
		cost.headsRepaired++
	} else {
		cost.headsWritten++
	}
	if open {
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

const lockParkableLinkReads = `
	select pg_advisory_xact_lock(key)
	from (select distinct ` + headLinkReadLockKey + ` as key
		from unnest($2::bigint[]) as pr(number) order by key offset 0) keys`

// parkableLinkReadsInKeyOrder is parkableLinkReads in the order lockParkableLinkReads takes their
// head link read locks.
const parkableLinkReadsInKeyOrder = parkableLinkReads + ` order by ` + headLinkReadLockKey

// The park takes the same transaction advisory lock as the head writer, in lock-key order
// for all candidates before locking any owed row. A fresh snapshot then sees any head writes
// that committed first. If the park commits first, the head writer can see the parked entry.
// The park does not lock head rows or owners. Where it locks owed rows, it uses the same number
// order as an issue PATCH.
//
// Those link read locks are the transaction's first locks, so they are held before it begins
// (store.Pool.BeginHolding), in the same order, and the transaction waits for none of them inside
// it: the candidates are read first on the pool, and the transaction reads them again under the
// locks. A candidate owed since the first read, whose lock the hold does not hold, sends the park
// back to read and hold them again (parkHolding), with nothing parked, for as long as ctx lets it.
func (r *WindowReconcile) parkLinkReads(ctx context.Context, repo windowRepo) error {
	for {
		rows, err := r.pool.Query(ctx, parkableLinkReadsInKeyOrder, repo.full)
		if err != nil {
			return err
		}
		numbers, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil || len(numbers) == 0 {
			return err
		}
		if parked, err := r.parkHolding(ctx, repo, numbers); err != nil || parked {
			return err
		}
	}
}

// parkHolding is one transaction of parkLinkReads, holding from its start the head link read lock
// of each of held, the candidates in lock-key order. It answers false, having parked nothing, where
// the transaction's own read finds a candidate held leaves out.
func (r *WindowReconcile) parkHolding(ctx context.Context, repo windowRepo, held []int64) (bool, error) {
	keys := make([]store.AdvisoryKey, len(held))
	holds := make(map[int64]struct{}, len(held))
	for index, number := range held {
		keys[index] = headLinkReadKey(repo.full, number)
		holds[number] = struct{}{}
	}
	tx, err := r.pool.BeginHolding(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, store.HoldKeys(keys...))
	if err != nil {
		return false, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	rows, err := tx.Query(ctx, parkableLinkReads, repo.full)
	if err != nil {
		return false, err
	}
	numbers, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return false, err
	}
	for _, number := range numbers {
		if _, ok := holds[number]; !ok {
			return false, nil
		}
	}
	if len(numbers) > 0 {
		if _, err := tx.Exec(ctx, lockParkableLinkReads, repo.full, numbers); err != nil {
			return false, err
		}
		if _, err := tx.Exec(ctx, `
			with locked as materialized (`+parkableLinkReads+`
				and l.number = any($2::bigint[])
				order by l.number for no key update of l)
			update pull_request_link_reads l set due_at = 'infinity'
			from locked where l.repo = lower($1) and l.number = locked.number`,
			repo.full, numbers); err != nil {
			return false, err
		}
	}
	return true, tx.Commit(ctx)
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
// running check names (windowCheckResults). A record's view is reduced into that head's checks
// fact (recordWindowObservation); an absent record, one past its 7 days included, or a failed
// read writes no checks fact and marks checks unread, since absence is no proof that nothing
// failed.
func (r *WindowReconcile) readChecks(ctx context.Context, repo windowRepo, number int, head string, cost *windowPassCost) error {
	started, err := r.windowClock(ctx)
	if err != nil {
		return err
	}
	state, present, err := r.ci.Head(ctx, repo.owner, repo.name, strconv.Itoa(number), head)
	if err != nil || !present {
		cost.checksUnread++
		_, err := r.pool.Exec(ctx, `
			update pull_request_window_checks set unread = true
			where repo = $1 and number = $2 and head_sha = $3 and updated_at < $4 and not unread`,
			repo.full, number, head, started)
		return err
	}
	_, err = recordWindowObservation(ctx, r.pool, repo.full, number, head, cistore.SummaryOf(state), nil)
	return err
}

// notifyFencedReviewRead asks for another refresh (MergeWindowRefreshChannel) of a pull request
// whose writers-only read an event fenced off, while it holds an approval no such read has
// answered, or holds an approval and an approval history an event overtook (approval_history_at
// is not updated_at), as Refresh selects a pull request to read, and its reviews are not already
// unread. It runs in the transaction that holds the pull request's facts row locked (for update),
// after the statement that found the event's version there, so it reads that version and no event
// can change it before the commit.
func notifyFencedReviewRead(ctx context.Context, tx pgx.Tx, repo windowRepo, number int) error {
	_, err := tx.Exec(ctx, `
		select pg_notify($3, $1)
		where (exists (select from pull_request_reviews r where r.repo = $1 and r.number = $2 and `+unconfirmedReview+`)
				or exists (select from pull_request_window_facts f
					where f.repo = $1 and f.number = $2 and f.approval_history_at is distinct from f.updated_at
						and exists (select from pull_request_reviews r where r.repo = f.repo and r.number = f.number and r.state = 'APPROVED')))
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

// markUnread adds entries to a pull request's unread facts, unless an event reached its row
// after started. It locks the row first and decides against the locked version in a later
// statement, as writePull does: a single statement decides from its snapshot, and an event that
// commits while that statement waits on the row lock is in neither the version its update rechecks
// nor the snapshot its fence reads. A mark that event fenced off asks for another refresh while
// the entries name the reviews (notifyFencedReviewRead): an event that touches the row again
// fences that read too, so the reads go on only while events do. A pull request with no facts row
// is left as it is, and asks for nothing.
func (r *WindowReconcile) markUnread(ctx context.Context, repo windowRepo, number int, started time.Time, entries ...string) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	var older bool
	switch err := tx.QueryRow(ctx, `
		select updated_at < $3 from pull_request_window_facts where repo = $1 and number = $2 for update`,
		repo.full, number, started).Scan(&older); {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return err
	}
	switch {
	case older:
		_, err = tx.Exec(ctx, `
			update pull_request_window_facts set unread = `+unreadEdit("$3", "$4")+`, updated_at = now()
			where repo = $1 and number = $2`, repo.full, number, windowNames(entries...), windowNames())
	case slices.Contains(entries, mergewindow.UnreadReviews):
		err = notifyFencedReviewRead(ctx, tx, repo, number)
	}
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// nextWindowCursor is the cursor of the page after page, refusing one that does not advance.
func nextWindowCursor(cursor *string, page windowPage) (*string, error) {
	if page.EndCursor == "" || (cursor != nil && *cursor == page.EndCursor) {
		return nil, errors.New("a page cursor did not advance")
	}
	return new(page.EndCursor), nil
}

// acceptWindowErrors keeps a read whose errors name one pull request's part of it.
// A refused stack field marks that pull request's stack unread, and a refused part of its approval
// check that check (windowApprovalCheckOf). A direct read's null pull request stays nil, and
// readDirect marks it unread. Any other error refuses the read.
func acceptWindowErrors(dest any, errs []windowGraphQLError) error {
	for _, e := range errs {
		var pull *windowGitHubPull
		// part is the part of one pull request that the path names at i, "" for any other field.
		part := func(i int) string {
			if len(e.Path) > i {
				if field, _ := e.Path[i].(string); field == "stack" || field == "approvalCheck" {
					return field
				}
			}
			return ""
		}
		var refused string
		switch data := dest.(type) {
		case *windowOpenRead:
			if len(e.Path) >= 5 && e.Path[0] == "repository" && e.Path[1] == "pullRequests" && e.Path[2] == "nodes" &&
				data.Repository != nil && data.Repository.PullRequests != nil {
				if i, ok := e.Path[3].(float64); ok && i >= 0 && int(i) < len(data.Repository.PullRequests.Nodes) {
					pull, refused = &data.Repository.PullRequests.Nodes[int(i)], part(4)
				}
			}
		case *windowDirectRead:
			alias, ok := "", len(e.Path) >= 2 && e.Path[0] == "repository" && data.Repository != nil
			if ok {
				alias, ok = e.Path[1].(string)
			}
			if ok && len(e.Path) == 2 && data.Repository.Pulls[alias] == nil {
				continue
			}
			if ok {
				pull, refused = data.Repository.Pulls[alias], part(2)
			}
		}
		switch {
		case pull == nil || refused == "":
			return windowGraphQLRefusal(e)
		case refused == "stack":
			pull.StackUnread = true
		default:
			pull.ApprovalCheckUnread = true
		}
	}
	return nil
}
