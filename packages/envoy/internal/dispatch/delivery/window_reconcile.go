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
// Between passes, an event that asks for a read wakes that read alone (window_queue_runner.go),
// under the same lease and the same GraphQL pace: a queue move the read of that repository's merge
// queue, and an approval no writers-only read has answered a direct read of its pull request.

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
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cistore"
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
	// now times each query for its pacing and the pass for its log line, and wait sleeps the
	// pacing; a test replaces both. The write fences read the database's clock instead
	// (windowClock), which every event write stamps.
	now  func() time.Time
	wait func(context.Context, time.Duration) error
	// mu guards spelled: each repository of the setting as GitHub spells its owner and name, as
	// the last read of its queue answered (readQueue), the spelling the listener keys its CI
	// records by (windowRepoOf).
	mu      sync.Mutex
	spelled map[string]string
}

// NewWindowReconcile builds the reconcile of repos. A nil logger is the default logger.
func NewWindowReconcile(pool *store.Pool, github *githubapp.Client, ci CIRecords, repos []string, logger *slog.Logger) *WindowReconcile {
	return &WindowReconcile{pool: pool, github: github, ci: ci, repos: slices.Clone(repos), logger: cmp.Or(logger, slog.Default()),
		attributor: NewAttributor(refs.Renames{}), now: time.Now, wait: windowWait, spelled: map[string]string{}}
}

// WithHeads has the reconcile write the head rows it writes (headRow) by the process's own
// attribution, with its rename pairs, and append their attribution events through broker.
func (r *WindowReconcile) WithHeads(attributor *Attributor, broker *events.Broker) *WindowReconcile {
	r.attributor, r.broker = attributor, broker
	return r
}

func windowWait(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// windowRepo is a repository of the setting: full as the setting names it, which keys the
// window's rows, and owner and name as GitHub spells them once a read of its queue has said
// (readQueue), which the listener keys its CI records by.
type windowRepo struct{ full, owner, name string }

// gitHubName is the repository as GitHub spells it.
func (repo windowRepo) gitHubName() string { return repo.owner + "/" + repo.name }

// windowRepoOf is full, a repository of the setting, with its owner and name as the last read of
// its queue spelled them (readQueue), and as the setting spells them before any read has.
func (r *WindowReconcile) windowRepoOf(full string) (windowRepo, error) {
	r.mu.Lock()
	spelled, ok := r.spelled[full]
	r.mu.Unlock()
	if !ok {
		spelled = full
	}
	owner, name, err := refs.SplitGitHubRepo(spelled)
	if err != nil {
		return windowRepo{}, err
	}
	return windowRepo{full: full, owner: owner, name: name}, nil
}

// windowPassCost is what a pass spent, and what it could not read, for its log line.
type windowPassCost struct {
	queries, points, checksUnread, queueEntriesUnread, headsWritten int
	github, wait                                                    time.Duration
}

// Pass reads every repository once, within windowPassTimeout. A repository whose read
// fails does not stop the others, except on a rate limit, which ends the pass (githubapp's
// ledger records it).
func (r *WindowReconcile) Pass(ctx context.Context) error {
	if r == nil || len(r.repos) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, windowPassTimeout)
	defer cancel()
	start := r.now()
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
		"heads_written", cost.headsWritten, "wall", r.now().Sub(start))
	return errors.Join(errs...)
}

// repository reads one repository completely, and records the read in
// merge_window_repositories only once every step of it has succeeded.
func (r *WindowReconcile) repository(ctx context.Context, full string, cost *windowPassCost) error {
	repo, err := r.windowRepoOf(full)
	if err != nil {
		return err
	}
	var prior string
	if err := r.pool.QueryRow(ctx, `select base_sha from merge_window_repositories where repo = $1`, full).Scan(&prior); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	queue, err := r.scanQueue(ctx, repo, cost)
	if err != nil {
		return err
	}
	if repo, err = r.windowRepoOf(full); err != nil {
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
// the minute (githubapp.GraphQLWait) after it, a refused query too. It answers when the read began
// on the database's clock, which fences the writes made from it. A refusal GitHub answers at a
// status other than 200 is the client's error for it, a rate limit's included. An error GitHub
// returns beside the data refuses the whole read unless it names one pull request's part of it
// (acceptWindowErrors).
func (r *WindowReconcile) query(ctx context.Context, repo windowRepo, query string, vars map[string]any, dest any, cost *windowPassCost) (time.Time, error) {
	token, err := r.github.RepositoryToken(ctx, repo.owner, repo.name)
	if err != nil {
		return time.Time{}, err
	}
	started, err := r.windowClock(ctx)
	if err != nil {
		return time.Time{}, err
	}
	begin := r.now()
	body, status, header, err := r.github.GraphQL(ctx, token, query, vars)
	elapsed := r.now().Sub(begin)
	wait := githubapp.GraphQLWait(elapsed, WindowGraphQLTimePerMinute)
	cost.queries++
	cost.github += elapsed
	cost.wait += wait
	if waitErr := r.wait(ctx, wait); waitErr != nil {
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

// windowQueue is a read of a repository's default branch and merge queue.
type windowQueue struct {
	branch, base string
	started      time.Time
}

// readQueue reads the default branch, its head and every page of its merge queue, and records
// them. It is the one writer of the queue place: each entry's pull request is queued, and every
// other row that was is not. Every queue move an event recorded before the read began
// (queue_request no higher than the sequence's value then) is answered by it, so its row's queue
// place is read again; a move recorded after that keeps the row's queue place unread until the
// next read, which its notification wakes (WindowReconcile.Run). The reads are made one at a
// time under the reconcile's lease, so a read writes over an older one only.
//
// Each entry's head is a merge group. A group no entry heads an hour after it was recorded is
// marked destroyed as GitHub's destroyed event marks one, and a destroyed group stays destroyed;
// either is deleted windowReplayHorizon after it was marked. An entry GitHub answers with no pull
// request names no pull request to take out of the queue: every other row Dispatch holds as
// queued then has its queue place unread, and every queue move not answered stays so, until a
// read that names every entry's pull request. An entry with no head commit leaves every group
// open.
func (r *WindowReconcile) readQueue(ctx context.Context, repo windowRepo, cost *windowPassCost) (windowQueue, error) {
	var read windowQueue
	queued := map[int]string{}
	groups := []string{} // never nil: a nil slice is SQL null, which would prune no group
	everyPull, everyHead := true, true
	// The newest queue move recorded before the read: a sequence's value is no transaction's, so
	// it counts a move whose transaction has not committed yet, and that move's event reached
	// Dispatch before the query below reaches GitHub.
	var answered int64
	if err := r.pool.QueryRow(ctx, `select case when is_called then last_value else 0 end from merge_window_queue_requests`).Scan(&answered); err != nil {
		return read, err
	}
	var cursor *string
	for {
		var data struct {
			Repository *struct {
				NameWithOwner string `json:"nameWithOwner"`
				Default       *struct {
					Name   string `json:"name"`
					Target *struct {
						OID string `json:"oid"`
					} `json:"target"`
				} `json:"defaultBranchRef"`
				Queue *struct {
					Entries struct {
						PageInfo windowPage `json:"pageInfo"`
						Nodes    []struct {
							Head *struct {
								OID string `json:"oid"`
							} `json:"headCommit"`
							Pull *struct {
								Number int    `json:"number"`
								Head   string `json:"headRefOid"`
							} `json:"pullRequest"`
						} `json:"nodes"`
					} `json:"entries"`
				} `json:"mergeQueue"`
			} `json:"repository"`
		}
		started, err := r.query(ctx, repo, `query($owner:String!,$name:String!,$cursor:String){repository(owner:$owner,name:$name){nameWithOwner defaultBranchRef{name target{oid}} mergeQueue{entries(first:100,after:$cursor){pageInfo{hasNextPage endCursor} nodes{headCommit{oid} pullRequest{number headRefOid}}}}}rateLimit{cost}}`,
			map[string]any{"owner": repo.owner, "name": repo.name, "cursor": cursor}, &data, cost)
		if err != nil {
			return read, err
		}
		if read.started.IsZero() {
			read.started = started
		}
		if data.Repository == nil || data.Repository.Default == nil || data.Repository.Default.Target == nil {
			return read, errors.New("the default branch could not be read")
		}
		read.branch, read.base = data.Repository.Default.Name, data.Repository.Default.Target.OID
		if _, _, splitErr := refs.SplitGitHubRepo(data.Repository.NameWithOwner); splitErr == nil {
			r.mu.Lock()
			r.spelled[repo.full] = data.Repository.NameWithOwner
			r.mu.Unlock()
		}
		// A null queue is a repository with no merge queue: a read, not a refusal.
		if data.Repository.Queue == nil {
			break
		}
		entries := data.Repository.Queue.Entries
		for _, entry := range entries.Nodes {
			if entry.Pull != nil && entry.Pull.Head != "" {
				queued[entry.Pull.Number] = entry.Pull.Head
			} else {
				everyPull = false
				cost.queueEntriesUnread++
			}
			if entry.Head != nil {
				groups = append(groups, entry.Head.OID)
			} else {
				everyHead = false
			}
		}
		if !entries.PageInfo.HasNextPage {
			break
		}
		if cursor, err = nextWindowCursor(cursor, entries.PageInfo); err != nil {
			return read, err
		}
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return read, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	numbers := make([]int, 0, len(queued))
	for number, head := range queued {
		numbers = append(numbers, number)
		if _, err := tx.Exec(ctx, `
			insert into pull_request_window_facts (repo, number, head_sha, queued, queue_head) values ($1, $2, $3, true, $3)
			on conflict (repo, number) do update
			set queued = true, queue_head = excluded.queue_head, queue_request = null, queue_retry_at = null,
				unread = `+unreadEditOf("pull_request_window_facts.unread", "$4", "$5")+`
			where pull_request_window_facts.queue_request is null or pull_request_window_facts.queue_request <= $6`,
			repo.full, number, head, windowNames(), windowNames(mergewindow.UnreadQueue), answered); err != nil {
			return read, err
		}
	}
	// The rows no entry names: out of the queue when every entry named its pull request, each move
	// recorded before the read answered; when one entry did not, each row held as queued has its
	// queue place unread, and every move stays unanswered.
	others, args := `update pull_request_window_facts set queued = false, queue_head = '',
			queue_request = null, queue_retry_at = null, unread = `+unreadEdit("'{}'", "$3")+`
		where repo = $1 and not (number = any($2::integer[]))
			and (queue_request is null or queue_request <= $4)
			and (queued or unread && $3::text[] or queue_request is not null)`,
		[]any{repo.full, numbers, windowNames(mergewindow.UnreadQueue), answered}
	if !everyPull {
		others, args = `update pull_request_window_facts set unread = `+unreadEdit("$3", "'{}'")+`
			where repo = $1 and not (number = any($2::integer[])) and queued`,
			[]any{repo.full, numbers, windowNames(mergewindow.UnreadQueue)}
	}
	if _, err := tx.Exec(ctx, others, args...); err != nil {
		return read, err
	}
	if everyPull {
		// GitHub answered the queue read. Release the failed-read delay even for a newer
		// hint that this read cannot answer. Its queue_request remains pending.
		if _, err := tx.Exec(ctx, `
			update pull_request_window_facts set queue_retry_at = null
			where repo = $1 and queue_retry_at is not null`, repo.full); err != nil {
			return read, err
		}
	}
	for _, head := range groups {
		if _, err := tx.Exec(ctx, `
			insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha) values ($1, $2, '', $3)
			on conflict (repo, head_sha) do nothing`, repo.full, head, read.base); err != nil {
			return read, err
		}
	}
	if everyHead {
		if _, err := tx.Exec(ctx, `
			update merge_window_merge_groups set destroyed_at = $3
			where repo = $1 and destroyed_at is null and not (head_sha = any($2::text[])) and received_at < $3::timestamptz - interval '1 hour'`,
			repo.full, groups, read.started); err != nil {
			return read, err
		}
	}
	if _, err := tx.Exec(ctx, `
		delete from merge_window_merge_groups where repo = $1 and destroyed_at < $2::timestamptz - $3::interval`,
		repo.full, read.started, windowReplayHorizon); err != nil {
		return read, err
	}
	return read, tx.Commit(ctx)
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

type windowDirectRead struct {
	Repository map[string]*windowGitHubPull `json:"repository"`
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
			if err := r.readPull(ctx, repo, pull, started, cost); err != nil {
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

// readRetained reads directly (readDirect) each pull request Dispatch holds with an APPROVED
// review, one a writers-only read answered or one an event recorded that no such read has answered
// yet, or as queued, that the search did not return and that is not closed: the search index can
// trail an approval, so only a direct read changes such a row.
func (r *WindowReconcile) readRetained(ctx context.Context, repo windowRepo, seen map[int]bool, cost *windowPassCost) error {
	rows, err := r.pool.Query(ctx, `
		select number from pull_request_reviews where repo = $1 and state = 'APPROVED'
		union select number from pull_request_window_facts where repo = $1 and queued
		except select number from pull_request_heads where lower(repo) = lower($1) and state <> 'open'
		order by number`, repo.full)
	if err != nil {
		return err
	}
	retained, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return err
	}
	return r.readDirect(ctx, repo, slices.DeleteFunc(retained, func(n int) bool { return seen[n] }), cost)
}

// RefreshApprovals reads directly (readDirect), with the writers-only read of every pass, each open
// pull request of the reconcile's repositories that holds an approval a review event recorded and
// no such read has answered yet (recordWindowReview), so a reviewer's approval counts once GitHub
// says the reviewer can write to the repository rather than at the next complete pass, and an
// approval of an account that cannot write never does. A pull request whose reviews are unread
// waits for the complete pass, which reads its reviews whatever they hold, so one whose reviews
// run past windowReviewPages is not read again on every wake. Run calls it under the lease; a
// caller that runs no Run, a test harness, may call it directly.
func (r *WindowReconcile) RefreshApprovals(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, windowPassTimeout)
	defer cancel()
	var errs []error
	var cost windowPassCost
	for _, full := range r.repos {
		rows, err := r.pool.Query(ctx, `
			select distinct r.number from pull_request_reviews r
			where r.repo = $1 and r.state = 'APPROVED' and not r.write_access
				and not exists (select from pull_request_window_facts f
					where f.repo = r.repo and f.number = r.number and $2 = any(f.unread))
				and not exists (select from pull_request_heads h
					where lower(h.repo) = lower(r.repo) and h.number = r.number and h.state <> 'open')
			order by r.number`, full, mergewindow.UnreadReviews)
		if err != nil {
			return errors.Join(append(errs, err)...)
		}
		due, err := pgx.CollectRows(rows, pgx.RowTo[int])
		if err != nil {
			return errors.Join(append(errs, err)...)
		}
		if len(due) == 0 {
			continue
		}
		repo, err := r.windowRepoOf(full)
		if err == nil {
			err = r.readDirect(ctx, repo, due, &cost)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("merge window approvals %s: %w", full, err))
			if _, limited := githubapp.AsRateLimit(err); limited || ctx.Err() != nil {
				break
			}
		}
	}
	if cost.queries > 0 {
		r.logger.Info("dispatch: merge window approval refresh", "failed", len(errs), "queries", cost.queries, "points", cost.points,
			"github_time", cost.github, "wait", cost.wait, "checks_unread", cost.checksUnread, "heads_written", cost.headsWritten)
	}
	return errors.Join(errs...)
}

// readDirect reads numbers directly, 20 to a query as aliased pullRequest fields of
// windowPullSelection, and records each pull request GitHub answers (readPull). A pull request
// GitHub answers null for has its state and reviews marked unread.
func (r *WindowReconcile) readDirect(ctx context.Context, repo windowRepo, numbers []int, cost *windowPassCost) error {
	for batch := range slices.Chunk(numbers, 20) {
		vars := map[string]any{"owner": repo.owner, "name": repo.name}
		var declared, fields strings.Builder
		for i, number := range batch {
			fmt.Fprintf(&declared, ",$n%d:Int!", i)
			fmt.Fprintf(&fields, "p%d:pullRequest(number:$n%d){%s}", i, i, windowPullSelection)
			vars["n"+strconv.Itoa(i)] = number
		}
		var data windowDirectRead
		started, err := r.query(ctx, repo, `query($owner:String!,$name:String!`+declared.String()+`){repository(owner:$owner,name:$name){`+fields.String()+`}rateLimit{cost}}`, vars, &data, cost)
		if err != nil {
			return err
		}
		for i, number := range batch {
			pull := data.Repository["p"+strconv.Itoa(i)]
			if pull == nil {
				if err := r.markUnread(ctx, repo, number, started, mergewindow.UnreadState, mergewindow.UnreadReviews); err != nil {
					return err
				}
				continue
			}
			if pull.Number != number {
				return fmt.Errorf("the direct read of #%d answered #%d", number, pull.Number)
			}
			if err := r.readPull(ctx, repo, *pull, started, cost); err != nil {
				return err
			}
		}
	}
	return nil
}

// readPull records one pull request GitHub answered, read at started, after reading the rest of
// its reviews, at most windowReviewPages pages in all: a pull request with more has its reviews
// marked unread and nothing of this read written. Nothing is written over an event that reached
// the row since started. A pull request that is no longer open loses its reviews, so it leaves the
// retained set. An open one gets a head row where none is open (headRow), and, approved at any
// commit, has its head's checks read when this read wrote its row: a row an event reached since
// started keeps what the event wrote, and its checks wait for the next read.
func (r *WindowReconcile) readPull(ctx context.Context, repo windowRepo, p windowGitHubPull, started time.Time, cost *windowPassCost) error {
	var cursor *string
	for page := 1; p.Reviews.PageInfo.HasNextPage; page++ {
		if page >= windowReviewPages {
			return r.markUnread(ctx, repo, p.Number, started, mergewindow.UnreadReviews)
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
			return fmt.Errorf("the reviews of #%d: %w", p.Number, err)
		}
		if _, err := r.query(ctx, repo, `query($owner:String!,$name:String!,$number:Int!,$cursor:String!){repository(owner:$owner,name:$name){pullRequest(number:$number){latestOpinionatedReviews(`+windowReviewArgs+`,after:$cursor){`+windowReviewNodes+`}}}rateLimit{cost}}`,
			map[string]any{"owner": repo.owner, "name": repo.name, "number": p.Number, "cursor": *cursor}, &data, cost); err != nil {
			return err
		}
		if data.Repository == nil || data.Repository.Pull == nil {
			return r.markUnread(ctx, repo, p.Number, started, mergewindow.UnreadReviews)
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
		return err
	}
	if err := r.headRow(ctx, repo, p.Number, cost); err != nil {
		return err
	}
	approved := slices.ContainsFunc(p.Reviews.Nodes, func(v windowReview) bool { return v.opinion() && v.State == "APPROVED" })
	if wrote && approved {
		return r.readChecks(ctx, repo, p.Number, p.Head, cost)
	}
	return nil
}

// writePull writes one pull request's reviews and facts in one transaction, unless an event
// reached its facts row after started. It answers whether it wrote. Every review it writes is one
// GitHub answered to a writers-only read (windowReviewArgs), so it carries write access, and the
// opinions it replaces, an event's approval no read had answered among them, go with the rest.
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
				ReviewID: review.DatabaseID, State: review.State, CommitSHA: review.Commit.OID, SubmittedAt: review.SubmittedAt,
				WriteAccess: true}); err != nil {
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
// holds, through the App, as the delivery reconcile writes one (Attributor.RefreshPullRequestHead):
// ReadWindow starts from the head rows, so a pull request whose events never wrote one (a rate
// limit during its attribution, a delivery the listener lost) would otherwise be no subject and
// no holder. A rate limit ends the pass; any other failure is logged, and the next pass tries
// again.
func (r *WindowReconcile) headRow(ctx context.Context, repo windowRepo, number int, cost *windowPassCost) error {
	var open bool
	if err := r.pool.QueryRow(ctx, `
		select exists (select 1 from pull_request_heads where lower(repo) = lower($1) and number = $2 and state = 'open')`,
		repo.full, number).Scan(&open); err != nil || open {
		return err
	}
	err := r.attributor.RefreshPullRequestHead(ctx, r.pool, r.github, r.broker, repo.gitHubName(), number, time.Now())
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

// markUnread adds entries to a pull request's unread facts, unless an event reached its row
// after started.
func (r *WindowReconcile) markUnread(ctx context.Context, repo windowRepo, number int, started time.Time, entries ...string) error {
	_, err := r.pool.Exec(ctx, `
		update pull_request_window_facts set unread = `+unreadEdit("$3", "$5")+`, updated_at = now()
		where repo = $1 and number = $2 and updated_at < $4`, repo.full, number, windowNames(entries...), started, windowNames())
	return err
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
// stays nil (readRetained). Any other error refuses the read.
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
			alias, ok := "", len(e.Path) >= 2 && e.Path[0] == "repository"
			if ok {
				alias, ok = e.Path[1].(string)
			}
			if ok && len(e.Path) == 2 && data.Repository[alias] == nil {
				continue
			}
			if ok && stackField(2) {
				pull = data.Repository[alias]
			}
		}
		if pull == nil {
			return windowGraphQLRefusal(e)
		}
		pull.StackUnread = true
	}
	return nil
}
