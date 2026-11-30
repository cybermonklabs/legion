package delivery

// The merge window's reconcile: every WindowReconcileInterval it reads from GitHub the facts the
// intake records from events (window_facts.go), so a lost event is repaired at the next pass. A
// pass reads each repository's merge queue, its branch rules, a search of its approved open pull
// requests and a direct read of each retained pull request the search left out. Every read of a
// pull request's reviews asks GitHub for the reviews of accounts that can write to the repository
// alone (writersOnly), the one source of an approval that counts. For approved pull requests it
// reads failed checks from the listener's CI record, not GitHub's check rollup. An open pull
// request without a head row gets one through Attributor.RefreshPullRequestHead.
//
// A failed pass leaves read_at at the time of the last complete read. When the queue read fails,
// the last observed membership stays unread. A read that cannot be used for one pull request
// marks that pull request's facts unread and leaves the rest. A queue entry with no pull request
// leaves the queue place of other queued rows unread. A review with no author, commit or time is
// no opinion and is left out.
//
// Between passes, an event that asks for a read wakes a refresh (Refresh, from Run), under the same
// lease, the same deadline and the same GraphQL pace: for each repository in turn, it reads
// directly each pull request with an approval no writers-only read has answered, then that
// repository's merge queue where a queue move is due (window_queue.go). A refresh that stops
// leaves each approval it did not read unknown.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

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
// of twice its duration (githubapp.GraphQLWait). The CI reconcile takes 30 seconds
// (cireconcile.GraphQLTimePerMinute), which leaves 10 for delivery's search and other reads.
const WindowGraphQLTimePerMinute = 20 * time.Second

// windowRulePages is the most pages of a branch's rules a pass reads: GitHub answers 100 rules a
// page, and a branch with more than a thousand is no answer the window can use.
const windowRulePages = 10

// windowReviewPages is the most pages of one pull request's opinionated reviews a read follows,
// the first page included: GitHub answers 20 a page and keeps one per reviewer, so 200 reviewers
// is past any pull request the window judges, and a read that would go further marks the pull
// request's reviews unread rather than spend the pass on it.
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
	// attributor and broker write the head row of a pull request no event reached (headRow): the
	// process's own, which WithHeads hands over, else an attributor of no renames and no broker.
	attributor *Attributor
	broker     *events.Broker
	// clock is the time the reconcile reads and waits on: each query's time and the pace's wait
	// after it (query, githubapp.GraphQLWait), the deadline of a Pass and of a Refresh
	// (windowPassTimeout), a pass's time in its log line, Run's due times, its retries and its
	// woken loop's timer and gaps (duty.WokenLoop.Clock), and a head row's refresh, its moment and
	// the waits between its page reads' tries (headRow). clock.Real, which NewWindowReconcile
	// gives it; a test sets a clocktest.Fake, on which a wait or a deadline passes only where the
	// test moves the fake. The write fences read the database's clock instead (windowClock), which
	// every event write stamps, and the write after a failed read (markReviewsUnread,
	// markApprovalsUnread, readQueue) keeps its bound of a second on the real clock.
	clock clock.Clock
	// share is the GraphQL time a minute the reconcile paces itself to (githubapp.GraphQLWait),
	// WindowGraphQLTimePerMinute; a test of the pace replaces it with another share to show what
	// that share would cost.
	share time.Duration
	// waiting is told each time Run's woken loop is about to wait (duty.WokenLoop.Waiting): the
	// moment its one timer is armed for. Nil in production; a test reads through it where the
	// loop's timer stands.
	waiting func(at time.Time, ok bool)
}

// NewWindowReconcile builds the reconcile of repos. A nil logger is the default logger.
func NewWindowReconcile(pool *store.Pool, github *githubapp.Client, ci CIRecords, repos []string, logger *slog.Logger) *WindowReconcile {
	return &WindowReconcile{pool: pool, github: github, ci: ci, repos: slices.Clone(repos), logger: cmp.Or(logger, slog.Default()),
		attributor: NewAttributor(refs.Renames{}), clock: clock.Real(), share: WindowGraphQLTimePerMinute}
}

// WithHeads has the reconcile write the head rows it writes (headRow) by the process's own
// attribution, with its rename pairs, and append their attribution events through broker.
func (r *WindowReconcile) WithHeads(attributor *Attributor, broker *events.Broker) *WindowReconcile {
	r.attributor, r.broker = attributor, broker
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
	queries, points, checksUnread, queueEntriesUnread, headsWritten int
	github, wait                                                    time.Duration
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
//     submitted approval and a writers-only read an event fenced off notify, and which the hub
//     also signals after each LISTEN), one Refresh under the same lease with no period. A wake
//     during a pass or a refresh is kept, so a move a running read began too early for is read
//     after it. A complete pass that succeeds serves every wake before it began, since it reads
//     all a refresh reads; one that fails is followed by a refresh a gap later, and a period
//     another process served by a refresh at once. An attempt that runs neither, its lease held
//     elsewhere, is tried again a gap later, each try writing duty.Exclusive's skip line, as every
//     leased woken loop's does. A refresh selects what is due from the facts rows, so a wake whose
//     refresh did not run is not lost. A refresh that fails is not tried again on its own. An
//     approval it did not read has its reviews unread until a complete pass reads it; another
//     read waits for the next wake or pass.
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
//     (recordWindowReview), so a writer's approval counts once GitHub says the reviewer can write
//     to the repository, and an approval of an account that cannot write never does;
//   - the merge queue, where a queue move waits for a read (pull_request_window_facts.queue_request)
//     and no failed read holds the repository's refreshes off (queue_retry_at): readQueue's read,
//     which answers every move recorded before it began.
//
// A pull request whose reviews are unread waits for the complete pass, which reads it, by the
// search or directly (readRetained), whether or not it still holds an approval or a queue place: a
// read that failed or was refused, or one past windowReviewPages, is not read again on every wake.
// One deadline (windowPassTimeout, on the reconcile's clock), one pace and one log line cover the
// whole refresh. A due query that fails, the selection of a repository's queue move and approvals,
// marks that repository's unconfirmed approvals unread and the refresh goes on to the next
// repository; one the refresh's end cuts short marks that repository's and every later
// repository's. A rate limit or the deadline at a read ends it: the direct read marks each
// approval of its repository it did not write, and every unconfirmed approval of the repositories
// after it has its reviews marked unread. Any other failure of one read leaves the other reads to
// run. Run calls it under the lease; a caller that runs no Run, a test harness, may call it
// directly.
func (r *WindowReconcile) Refresh(ctx context.Context) error {
	if r == nil || len(r.repos) == 0 {
		return nil
	}
	ctx, cancel := r.clock.WithTimeout(ctx, windowPassTimeout)
	defer cancel()
	var errs []error
	var cost windowPassCost
	ends := func(err error) bool {
		_, limited := githubapp.AsRateLimit(err)
		return limited || ctx.Err() != nil
	}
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
				array(select distinct r.number from pull_request_reviews r
					where r.repo = $1 and r.state = 'APPROVED' and not r.write_access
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
			if err := r.markApprovalsUnread(ctx, full); err != nil {
				errs = append(errs, fmt.Errorf("merge window approvals %s: %w", full, err))
			}
			continue
		}
		if len(approvals) > 0 {
			if err := r.readDirect(ctx, repo, approvals, &cost); err != nil {
				errs = append(errs, fmt.Errorf("merge window approvals %s: %w", full, err))
				if ends(err) {
					stopped = r.repos[i+1:]
					break
				}
			}
		}
		if queueDue {
			if _, err := r.readQueue(ctx, repo, &cost); err != nil {
				errs = append(errs, fmt.Errorf("merge window queue %s: %w", full, err))
				if ends(err) {
					stopped = r.repos[i+1:]
					break
				}
			}
		}
	}
	if len(stopped) > 0 {
		if err := r.markApprovalsUnread(ctx, stopped...); err != nil {
			errs = append(errs, fmt.Errorf("merge window approvals left unread: %w", err))
		}
	}
	if cost.queries > 0 {
		r.logger.Info("dispatch: merge window refresh", "failed", len(errs), "queries", cost.queries, "points", cost.points,
			"github_time", cost.github, "wait", cost.wait, "checks_unread", cost.checksUnread,
			"queue_entries_unread", cost.queueEntriesUnread, "heads_written", cost.headsWritten)
	}
	return errors.Join(errs...)
}

// markApprovalsUnread marks unread the reviews of each open pull request of repos that holds an
// approval no writers-only read has answered, after a refresh stopped before reading them. It
// writes on a context of its own, as markReviewsUnread does, and leaves updated_at as it is: the
// mark is no read of the pull request, and only an answered read clears it.
func (r *WindowReconcile) markApprovalsUnread(ctx context.Context, repos ...string) error {
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	_, err := r.pool.Exec(writeCtx, `
		update pull_request_window_facts f set unread = `+unreadEdit("$2", "$3")+`
		where f.repo = any($1::text[]) and not ($4 = any(f.unread))
			and exists (select from pull_request_reviews r
				where r.repo = f.repo and r.number = f.number and r.state = 'APPROVED' and not r.write_access)
			and not exists (select from pull_request_heads h
				where lower(h.repo) = lower(f.repo) and h.number = f.number and h.state <> 'open')`,
		repos, windowNames(mergewindow.UnreadReviews), windowNames(), mergewindow.UnreadReviews)
	return err
}

// Pass reads every repository once, within windowPassTimeout on the reconcile's clock. A
// repository whose read fails does not stop the others, except on a rate limit, which ends the
// pass (githubapp's ledger records it).
func (r *WindowReconcile) Pass(ctx context.Context) error {
	if r == nil || len(r.repos) == 0 {
		return nil
	}
	ctx, cancel := r.clock.WithTimeout(ctx, windowPassTimeout)
	defer cancel()
	start := r.clock.Now()
	var cost windowPassCost
	var errs []error
	for _, full := range r.repos {
		err := r.repository(ctx, full, &cost)
		if err == nil {
			continue
		}
		errs = append(errs, fmt.Errorf("merge window %s: %w", full, err))
		if _, limited := githubapp.AsRateLimit(err); limited || ctx.Err() != nil {
			break
		}
	}
	r.logger.Info("dispatch: merge window reconcile pass", "repositories", len(r.repos), "failed", len(errs),
		"queries", cost.queries, "points", cost.points, "github_time", cost.github, "wait", cost.wait,
		"checks_unread", cost.checksUnread, "queue_entries_unread", cost.queueEntriesUnread,
		"heads_written", cost.headsWritten, "wall", r.clock.Now().Sub(start))
	return errors.Join(errs...)
}

// repository reads one repository completely, and records the read in
// merge_window_repositories only once every step of it has succeeded.
func (r *WindowReconcile) repository(ctx context.Context, full string, cost *windowPassCost) error {
	repo, err := settingRepo(full)
	if err != nil {
		return err
	}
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
	seen, err := r.readApproved(ctx, repo, cost)
	if err != nil {
		return err
	}
	if err := r.readRetained(ctx, repo, seen, cost); err != nil {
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
	var rate struct {
		RateLimit struct {
			Cost int `json:"cost"`
		} `json:"rateLimit"`
	}
	if json.Unmarshal(result.Data, &rate) == nil {
		cost.points += rate.RateLimit.Cost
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

// readRules reads the default branch's rules, at most windowRulePages pages, and answers the
// names they require: each required_status_checks context and each code_scanning rule's tools,
// as skills/legion-worker/references/merge-gate.md reads them. A rate limit comes back as the
// client's *githubapp.RateLimitError, which ends the pass.
func (r *WindowReconcile) readRules(ctx context.Context, repo windowRepo, branch string) ([]string, error) {
	token, err := r.github.RepositoryToken(ctx, repo.owner, repo.name)
	if err != nil {
		return nil, err
	}
	names := map[string]bool{}
	for page := 1; ; page++ {
		if page > windowRulePages {
			return nil, fmt.Errorf("branch rules of %s: more than %d pages", branch, windowRulePages)
		}
		body, status, header, err := r.github.Read(ctx, token, fmt.Sprintf("/repos/%s/rules/branches/%s?per_page=100&page=%d", repo.full, url.PathEscape(branch), page))
		if err != nil {
			return nil, err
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

// windowPullSelection is what the search and the direct read ask of each pull request.
// GraphQL provides the stack membership, so no per-pull-request REST read is needed.
const windowPullSelection = `number state updatedAt headRefOid headRefName baseRefName isCrossRepository isDraft stack{number baseRefName} latestOpinionatedReviews(` + windowReviewArgs + `){` + windowReviewNodes + `}`

type windowPage struct {
	HasNextPage bool   `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}

type windowReview struct {
	DatabaseID  int64     `json:"databaseId"`
	State       string    `json:"state"`
	SubmittedAt time.Time `json:"submittedAt"`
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
// answered a stack without its number or trunk (readPull).
type windowGitHubPull struct {
	Number      int           `json:"number"`
	State       string        `json:"state"`
	UpdatedAt   *time.Time    `json:"updatedAt"`
	Head        string        `json:"headRefOid"`
	HeadRef     string        `json:"headRefName"`
	BaseRef     string        `json:"baseRefName"`
	Cross       *bool         `json:"isCrossRepository"`
	Draft       bool          `json:"isDraft"`
	Reviews     windowReviews `json:"latestOpinionatedReviews"`
	Stack       *windowStack  `json:"stack"`
	StackUnread bool          `json:"-"`
}

type windowSearchRead struct {
	Search *struct {
		PageInfo windowPage         `json:"pageInfo"`
		Nodes    []windowGitHubPull `json:"nodes"`
	} `json:"search"`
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

// readApproved reads every page of the search of the repository's approved open pull requests,
// records each, and answers the numbers it returned. No query asks for statusCheckRollup.
func (r *WindowReconcile) readApproved(ctx context.Context, repo windowRepo, cost *windowPassCost) (map[int]bool, error) {
	seen := map[int]bool{}
	var cursor *string
	for {
		var data windowSearchRead
		started, err := r.query(ctx, repo, `query($query:String!,$cursor:String){search(type:ISSUE,query:$query,first:20,after:$cursor){pageInfo{hasNextPage endCursor} nodes{... on PullRequest{`+windowPullSelection+`}}}rateLimit{cost}}`,
			map[string]any{"query": "repo:" + repo.full + " is:pr is:open review:approved", "cursor": cursor}, &data, cost)
		if err != nil {
			return nil, err
		}
		if data.Search == nil {
			return nil, errors.New("the approval search returned no data")
		}
		for _, pull := range data.Search.Nodes {
			if pull.Number <= 0 {
				return nil, errors.New("the approval search returned a node that is no pull request")
			}
			seen[pull.Number] = true
			if _, err := r.readPull(ctx, repo, pull, started, cost); err != nil {
				return nil, err
			}
		}
		if !data.Search.PageInfo.HasNextPage {
			return seen, nil
		}
		if cursor, err = nextWindowCursor(cursor, data.Search.PageInfo); err != nil {
			return nil, err
		}
	}
}

// readRetained reads directly (readDirect) each pull request the search did not return and that is
// not closed, of those Dispatch holds with an APPROVED review, one a writers-only read answered or
// one an event recorded that no such read has answered yet, as queued, or with its reviews unread.
// The search index can trail an approval, so only a direct read changes such a row. And only a read
// that answers clears a pull request's reviews from unread, no event does, so one whose approval
// went after a failed read is read here too, else the mark would outlive the approval.
func (r *WindowReconcile) readRetained(ctx context.Context, repo windowRepo, seen map[int]bool, cost *windowPassCost) error {
	rows, err := r.pool.Query(ctx, `
		select number from pull_request_reviews where repo = $1 and state = 'APPROVED'
		union select number from pull_request_window_facts where repo = $1 and (queued or $2 = any(unread))
		except select number from pull_request_heads where lower(repo) = lower($1) and state <> 'open'
		order by number`, repo.full, mergewindow.UnreadReviews)
	if err != nil {
		return err
	}
	retained, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return err
	}
	return r.readDirect(ctx, repo, slices.DeleteFunc(retained, func(n int) bool { return seen[n] }), cost)
}

// readDirect reads numbers directly, 20 to a query as aliased pullRequest fields of
// windowPullSelection beside the repository's nameWithOwner, and records each pull request GitHub
// answers (readPull) under that name, which the listener keys its CI records by. A pull request
// GitHub answers null for has its state and reviews marked unread, unless an event reached its row
// since the read began (markUnread). Any error, a refused or rate-limited query, a deadline or a
// failed write among them, marks unread the reviews of every number this read did not write, the
// rest of its batch and every later batch included (markReviewsUnread): what it would have read
// is unknown, never an answer that no writer approved. A pull request written before the error
// keeps what its writers-only read returned.
func (r *WindowReconcile) readDirect(ctx context.Context, repo windowRepo, numbers []int, cost *windowPassCost) error {
	const perQuery = 20
	for start := 0; start < len(numbers); start += perQuery {
		batch := numbers[start:min(start+perQuery, len(numbers))]
		vars := map[string]any{"owner": repo.owner, "name": repo.name}
		var declared, fields strings.Builder
		for i, number := range batch {
			fmt.Fprintf(&declared, ",$n%d:Int!", i)
			fmt.Fprintf(&fields, " p%d:pullRequest(number:$n%d){%s}", i, i, windowPullSelection)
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
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	_, err := r.pool.Exec(writeCtx, `
		update pull_request_window_facts set unread = `+unreadEdit("$3", "$4")+`
		where repo = $1 and number = any($2::integer[]) and not (unread && $3::text[])`,
		repo.full, numbers, windowNames(mergewindow.UnreadReviews), windowNames())
	return err
}

// readPull records one pull request GitHub answered, read at started, after reading the rest of
// its reviews, at most windowReviewPages pages in all: a pull request with more has its reviews
// marked unread and nothing of this read written, and so does one whose further page fails
// (markReviewsUnread). Nothing is written over an event that reached the row since started. It
// answers whether it wrote the pull request's reviews from this read, also when a later step
// fails. A pull request that is no longer open loses its reviews, so it leaves the retained set. An
// open one gets a head row where none is open (headRow), and, approved at any commit, has its
// head's checks read when this read wrote its row: a row an event reached since started keeps what
// the event wrote, and its checks wait for the next read.
func (r *WindowReconcile) readPull(ctx context.Context, repo windowRepo, p windowGitHubPull, started time.Time, cost *windowPassCost) (bool, error) {
	var cursor *string
	for page := 1; p.Reviews.PageInfo.HasNextPage; page++ {
		if page >= windowReviewPages {
			return false, r.markUnread(ctx, repo, p.Number, started, mergewindow.UnreadReviews)
		}
		var data struct {
			Repository *struct {
				Pull *struct {
					Reviews windowReviews `json:"latestOpinionatedReviews"`
				} `json:"pullRequest"`
			} `json:"repository"`
		}
		var err error
		if cursor, err = nextWindowCursor(cursor, p.Reviews.PageInfo); err != nil {
			return false, fmt.Errorf("the reviews of #%d: %w", p.Number, err)
		}
		if _, err := r.query(ctx, repo, `query($owner:String!,$name:String!,$number:Int!,$cursor:String!){repository(owner:$owner,name:$name){pullRequest(number:$number){latestOpinionatedReviews(`+windowReviewArgs+`,after:$cursor){`+windowReviewNodes+`}}}rateLimit{cost}}`,
			map[string]any{"owner": repo.owner, "name": repo.name, "number": p.Number, "cursor": *cursor}, &data, cost); err != nil {
			return false, errors.Join(err, r.markReviewsUnread(ctx, repo, p.Number))
		}
		if data.Repository == nil || data.Repository.Pull == nil {
			return false, r.markUnread(ctx, repo, p.Number, started, mergewindow.UnreadReviews)
		}
		p.Reviews.Nodes = append(p.Reviews.Nodes, data.Repository.Pull.Reviews.Nodes...)
		p.Reviews.PageInfo = data.Repository.Pull.Reviews.PageInfo
	}
	// A stack without its number or trunk is no answer about the stack.
	if p.Stack != nil && (p.Stack.Number <= 0 || p.Stack.BaseRef == "") {
		p.Stack, p.StackUnread = nil, true
	}
	open := p.State == "" || strings.EqualFold(p.State, "OPEN")
	wrote, err := r.writePull(ctx, repo, p, open, started)
	if err != nil || !open {
		return wrote, err
	}
	if err := r.headRow(ctx, repo, p.Number, cost); err != nil {
		return wrote, err
	}
	approved := slices.ContainsFunc(p.Reviews.Nodes, func(v windowReview) bool { return v.opinion() && v.State == "APPROVED" })
	if wrote && approved {
		return true, r.readChecks(ctx, repo, p.Number, p.Head, cost)
	}
	return wrote, nil
}

// writePull writes one pull request's reviews and facts in one transaction, unless an event
// reached its facts row after started. It answers whether it wrote. Every review it writes is one
// GitHub answered to a writers-only read (windowReviewArgs), so it carries write access, and the
// opinions it replaces, an event's approval no read had answered among them, go with the rest.
//
// A read an event fenced off writes nothing, so an approval no writers-only read has answered
// would count for nothing until the next complete pass. While the pull request holds one and its
// reviews are read, the read asks for another refresh (MergeWindowRefreshChannel), which reads it
// again a windowWakeGap later at the reconcile's pace; an event that touches the row again fences
// that read too, so the reads go on only while events do.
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
	var older bool
	if err := tx.QueryRow(ctx, `
		select updated_at < $3 from pull_request_window_facts where repo = $1 and number = $2 for update`,
		repo.full, p.Number, started).Scan(&older); err != nil {
		return false, err
	}
	if !older && inserted.RowsAffected() == 0 {
		if err := notifyFencedReviewRead(ctx, tx, repo, p.Number); err != nil {
			return false, err
		}
		return false, tx.Commit(ctx)
	}
	if _, err := tx.Exec(ctx, `
		delete from pull_request_reviews where repo = $1 and number = $2 and state <> 'DISMISSED'`, repo.full, p.Number); err != nil {
		return false, err
	}
	if open {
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
	add, clear := windowNames(), windowNames(mergewindow.UnreadState, mergewindow.UnreadReviews)
	if open && p.StackUnread {
		add = windowNames(mergewindow.UnreadStack)
	} else if open {
		clear = append(clear, mergewindow.UnreadStack)
	}
	if _, err := tx.Exec(ctx, `
		update pull_request_window_facts
		set head_sha = $3, draft = $4, updated_at = clock_timestamp(),
			event_at = greatest(event_at, $5),
			stack_head = case when $6 then stack_head else $3 end,
			stack_base = case when $6 then stack_base else $7 end,
			stack_number = case when $6 then stack_number else $8 end,
			stack_base_ref = case when $6 then stack_base_ref else $9 end,
			cross_repository = coalesce($10, cross_repository),
			unread = `+unreadEdit("$11", "$12")+`
		where repo = $1 and number = $2`,
		repo.full, p.Number, p.Head, p.Draft, p.UpdatedAt, keepStack, p.BaseRef, number, trunk, p.Cross, add, clear); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// headRow writes the head row of an open pull request the read returned and no open head row
// holds, through the App, as the delivery reconcile writes one (Attributor.RefreshPullRequestHead),
// stamped with the reconcile's clock's moment and its page reads waiting between their tries on
// that clock (refreshPullRequestHead): ReadWindow starts from the head rows, so a pull request
// whose events never wrote one (a rate limit during its attribution, a delivery the listener lost)
// would otherwise be no subject and no holder. A rate limit ends the pass; any other failure is
// logged, and the next pass tries again.
func (r *WindowReconcile) headRow(ctx context.Context, repo windowRepo, number int, cost *windowPassCost) error {
	var open bool
	if err := r.pool.QueryRow(ctx, `
		select exists (select 1 from pull_request_heads where lower(repo) = lower($1) and number = $2 and state = 'open')`,
		repo.full, number).Scan(&open); err != nil || open {
		return err
	}
	err := r.attributor.refreshPullRequestHead(ctx, r.clock, r.pool, r.github, r.broker, repo.gitHubName(), number, r.clock.Now())
	if _, limited := githubapp.AsRateLimit(err); limited {
		return err
	}
	if err != nil {
		r.logger.Warn("dispatch: merge window reconcile: write the head row of a pull request no event reached",
			"repo", repo.full, "number", number, "error", err)
		return nil
	}
	cost.headsWritten++
	return nil
}

// readChecks reads a head's failed checks from the listener's CI record. A record writes them
// at that head; an absent one, one past its 7 days included, or a failed read writes no checks
// fact and marks checks unread, since absence is no proof that nothing failed.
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
	_, err = recordWindowObservation(ctx, r.pool, repo.full, number, head, cistore.SummaryOf(state))
	return err
}

// notifyFencedReviewRead asks for another refresh (MergeWindowRefreshChannel) of a pull request
// whose writers-only read an event fenced off, while it holds an approval no such read has
// answered and its reviews are not already unread. It runs in the transaction that holds the
// pull request's facts row locked (for update), after the statement that found the event's
// version there, so it reads that version and no event can change it before the commit.
func notifyFencedReviewRead(ctx context.Context, tx pgx.Tx, repo windowRepo, number int) error {
	_, err := tx.Exec(ctx, `
		select pg_notify($3, $1)
		where exists (select from pull_request_reviews where repo = $1 and number = $2 and state = 'APPROVED' and not write_access)
			and not exists (select from pull_request_window_facts where repo = $1 and number = $2 and $4 = any(unread))`,
		repo.full, number, MergeWindowRefreshChannel, mergewindow.UnreadReviews)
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
// A refused stack field marks that pull request's stack unread. A direct read's null pull request
// stays nil, and readDirect marks it unread. Any other error refuses the read.
func acceptWindowErrors(dest any, errs []windowGraphQLError) error {
	for _, e := range errs {
		var pull *windowGitHubPull
		stackField := func(i int) bool {
			return len(e.Path) > i && e.Path[i] == "stack"
		}
		switch data := dest.(type) {
		case *windowSearchRead:
			if len(e.Path) >= 4 && e.Path[0] == "search" && e.Path[1] == "nodes" && stackField(3) && data.Search != nil {
				if i, ok := e.Path[2].(float64); ok && i >= 0 && int(i) < len(data.Search.Nodes) {
					pull = &data.Search.Nodes[int(i)]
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
			if ok && stackField(2) {
				pull = data.Repository.Pulls[alias]
			}
		}
		if pull == nil {
			return windowGraphQLRefusal(e)
		}
		pull.StackUnread = true
	}
	return nil
}
