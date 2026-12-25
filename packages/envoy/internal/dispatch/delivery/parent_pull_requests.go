package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ParentPullRequestReadEvery is how long the reconcile leaves an open parent's pull request (a row
// with a read_via) after its last read before it reads it again.
const ParentPullRequestReadEvery = time.Hour

// ParentPullRequestBatch is the most parent pull requests one pass reads.
const ParentPullRequestBatch = 50

// ParentPullRequestsCaller is the caller kind of the parent pull requests' reads
// (githubrate.WithCaller), which Dispatch's github_rate messages list beside every other kind.
const ParentPullRequestsCaller = "parent_pull_requests"

// ReadParentPullRequestsEvery replaces ParentPullRequestReadEvery for an end-to-end test
// (DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY); a non-positive value keeps the hour.
func (r *Reconcile) ReadParentPullRequestsEvery(every time.Duration) *Reconcile {
	r.parentReadEvery = every
	return r
}

func (r *Reconcile) parentReadPeriod() time.Duration {
	if r.parentReadEvery > 0 {
		return r.parentReadEvery
	}
	return ParentPullRequestReadEvery
}

// ReadParentPullRequests is runOnce's step, exported for the caller census
// (cmd/dispatch/github_callers_test.go). It moves the parent rows stored under a fork
// (moveParentPullRequests), then reads each due one (listDueParentPullRequests) through
// freshPullRequestHead on the pass's clock, at most reconcilePartialConcurrency at once
// (boundedFanOut), on a context tagged ParentPullRequestsCaller. A rate limit stops the batch and is
// returned wrapped. Any other row's failure stamps an open row read at now, while the row is still
// that open parent at the head the step listed (stampOpenParentChecked), so it falls due again a
// period on, as every open parent row does, rather than at every pass ahead of every row read
// longest ago; a write that changed the row while the read was out, such as a read-through that
// stored it merged and unread, keeps its row. A merged row whose read failed is left unread, as the
// head refresh leaves a row whose read failed, so a later pass reads it again; this process lists
// it, and each row a read left unread (its history unanswered), after every row whose last read
// neither failed nor left it unread within a period (parentReadFailures), so rows that fail at every
// read do not take the batch from the rest and are still read where it has room. A failure is
// logged at WARN, noted on the attempt (githubreads.NoteFailuref) and counted. It writes one INFO
// line where it moved or read anything.
func (r *Reconcile) ReadParentPullRequests(ctx context.Context, now time.Time) error {
	ctx = githubrate.WithCaller(ctx, ParentPullRequestsCaller)
	moved, uniform, moveErr := r.moveParentPullRequests(ctx)
	if _, limited := githubapp.AsRateLimit(moveErr); limited {
		r.logPass(moved, 0, nil)
		return fmt.Errorf("rate-limited moving the parent pull requests stored under a fork: %w", moveErr)
	}
	if uniform && !r.parentStatesOwed {
		if err := r.oweParentStates(ctx); err != nil {
			moveErr = errors.Join(moveErr, err)
		} else {
			r.parentStatesOwed = true
		}
	}
	readBefore := now.Add(-r.parentReadPeriod())
	due, err := listDueParentPullRequests(ctx, r.pool, readBefore, ParentPullRequestBatch, r.parentFailures.since(readBefore)...)
	if err != nil {
		r.logPass(moved, 0, nil)
		return errors.Join(moveErr, err)
	}
	var counts parentReadCounts
	fanErr := boundedFanOut(ctx, reconcilePartialConcurrency, due, func(ctx context.Context, row PullRequestHead) error {
		read, err := r.attributor.freshPullRequestHead(ctx, r.clock, r.logger(), r.pool, r.github, r.events, nil, row.Repo, row.Number, now, headReadMode{})
		if err != nil {
			if limited, ok := githubapp.AsRateLimit(err); ok {
				return limited
			}
			counts.failed.Add(1)
			if row.State == "open" {
				if stampErr := stampOpenParentChecked(ctx, r.logger(), r.pool, row, now, err); stampErr != nil {
					err = errors.Join(err, stampErr)
				}
			} else {
				r.parentFailures.note(row, now)
			}
			r.logger().Warn("dispatch delivery: read a parent's pull request", "repo", row.Repo, "number", row.Number, "error", err)
			githubreads.NoteFailuref(ctx, "read the parent's pull request %s#%d: %w", row.Repo, row.Number, err)
			return nil
		}
		if read.answered && read.head.CheckedAt == nil {
			r.parentFailures.note(row, now)
		} else {
			r.parentFailures.forget(row)
		}
		counts.read.Add(1)
		if !read.answered {
			counts.unreadable.Add(1)
			return nil
		}
		fresh := read.head
		if fresh.HeadSHA != row.HeadSHA || fresh.State != row.State {
			counts.changed.Add(1)
		}
		if fresh.State != "open" {
			counts.closed.Add(1)
		}
		return nil
	})
	r.logPass(moved, len(due), &counts)
	if fanErr != nil {
		return errors.Join(moveErr, fmt.Errorf("rate-limited reading the parent pull requests: %w", fanErr))
	}
	return moveErr
}

// oweParentStatesQuery owes the check states of every open row a parent's pull request was read
// through a fork for: this build publishes them under the pull request's own repository, the
// parent, where the release before published them under the fork, and a settler of the release
// before may have taken a mark during the roll.
const oweParentStatesQuery = `select check_states_owe_pull_request(repo, number) from pull_request_heads
	where read_via is not null and state = 'open'`

// oweParentStates is the republish mark of the first pass of a process that finds the fleet
// serving one build (moveParentPullRequests' uniform): a mark, so this build's settler publishes.
func (r *Reconcile) oweParentStates(ctx context.Context) error {
	if _, err := r.pool.Exec(ctx, oweParentStatesQuery); err != nil {
		return fmt.Errorf("owe the check states of the parent pull requests read through a fork: %w", err)
	}
	return nil
}

const openParentAtHead = ` and read_via is not null and state = 'open' and head_sha = $7`

func stampOpenParentChecked(ctx context.Context, logger *slog.Logger, pool *store.Pool, row PullRequestHead, now time.Time, cause error) error {
	return markHeadChecked(ctx, logger, pool, stampPullRequestHeadChecked+openParentAtHead, row.Repo, row.Number, now, cause, row.HeadSHA)
}

// parentReadFailures is what one process keeps of the parent rows whose last read failed or left
// them unread: when that read was, which orders each after every row with none kept, the oldest
// read first, until a read of it stamps it or the read kept is a period old.
type parentReadFailures struct {
	mu sync.Mutex
	at map[pullRequestKey]time.Time
}

type parentReadFailure struct {
	repo   string
	number int
	at     time.Time
}

func (f *parentReadFailures) note(row PullRequestHead, at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.at == nil {
		f.at = map[pullRequestKey]time.Time{}
	}
	f.at[pullRequestKey{repo: row.Repo, number: row.Number}] = at
}

func (f *parentReadFailures) forget(row PullRequestHead) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.at, pullRequestKey{repo: row.Repo, number: row.Number})
}

func (f *parentReadFailures) since(after time.Time) []parentReadFailure {
	f.mu.Lock()
	defer f.mu.Unlock()
	failed := make([]parentReadFailure, 0, len(f.at))
	for key, at := range f.at {
		if !at.After(after) {
			delete(f.at, key)
			continue
		}
		failed = append(failed, parentReadFailure{repo: key.repo, number: key.number, at: at})
	}
	return failed
}

type parentReadCounts struct {
	read, changed, closed, unreadable, failed atomic.Int64
}

func (r *Reconcile) logPass(moved, due int, counts *parentReadCounts) {
	if moved+due == 0 {
		return
	}
	if counts == nil {
		counts = &parentReadCounts{}
	}
	r.logger().Info("dispatch delivery: parent pull requests pass", "moved", moved, "due", due,
		"read", counts.read.Load(), "changed", counts.changed.Load(), "closed", counts.closed.Load(),
		"unreadable", counts.unreadable.Load(), "failed", counts.failed.Load())
}

const dueParentPullRequestsQuery = `
	select h.repo, h.number, h.head_sha, h.state from pull_request_heads h
	left join unnest($3::text[], $4::integer[], $5::timestamptz[]) as failed (repo, number, at)
	  on failed.repo = h.repo and failed.number = h.number
	where h.read_via is not null
	  and ((h.state = 'open' and (h.checked_at is null or h.checked_at <= $1))
	    or (h.state = 'merged' and h.checked_at is null))
	order by failed.at nulls first, h.checked_at nulls first, h.repo, h.number
	limit $2`

func listDueParentPullRequests(ctx context.Context, pool *store.Pool, readBefore time.Time, limit int, failed ...parentReadFailure) ([]PullRequestHead, error) {
	repos, numbers, at := make([]string, len(failed)), make([]int32, len(failed)), make([]time.Time, len(failed))
	for index, failure := range failed {
		repos[index], numbers[index], at[index] = failure.repo, int32(failure.number), failure.at
	}
	rows, err := pool.Query(ctx, dueParentPullRequestsQuery, readBefore, limit, repos, numbers, at)
	if err != nil {
		return nil, fmt.Errorf("list the parent pull requests due a read: %w", err)
	}
	heads, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (PullRequestHead, error) {
		var head PullRequestHead
		return head, row.Scan(&head.Repo, &head.Number, &head.HeadSHA, &head.State)
	})
	if err != nil {
		return nil, fmt.Errorf("list the parent pull requests due a read: %w", err)
	}
	return heads, nil
}

const owedMovesQuery = `
	select o.repo, o.number, o.revision, pull_request_heads_moves_to(h.repo, h.number, h.url, h.read_via)
	from pull_request_moves_owed o
	left join pull_request_heads h on h.repo = o.repo and h.number = o.number
	order by o.repo, o.number`

const settleMoveQuery = `delete from pull_request_moves_owed where repo = $1 and number = $2 and revision = $3`

type parentRowCandidate struct {
	repo     string
	number   int
	urlRepo  string
	revision int64
}

func installedForEvents(ctx context.Context, client *githubapp.Client, owner, repo string) (bool, error) {
	installed, err := client.Installed(ctx, owner, repo)
	if errors.Is(err, githubapp.ErrInstallationSuspended) {
		return false, nil
	}
	return installed, err
}

func (r *Reconcile) moveParentPullRequests(ctx context.Context) (int, bool, error) {
	uniform, err := processes.EveryLiveServes(ctx, r.pool, r.buildCommit)
	if err != nil {
		return 0, false, err
	}
	if !uniform {
		r.logger().Info("dispatch delivery: the parent pull requests move waits for the fleet to serve one build",
			"build", r.buildCommit)
		return 0, false, nil
	}
	rows, err := r.pool.Query(ctx, owedMovesQuery)
	if err != nil {
		return 0, true, fmt.Errorf("list the rows owed a check of their move: %w", err)
	}
	owed, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (parentRowCandidate, error) {
		var candidate parentRowCandidate
		var urlRepo *string
		err := row.Scan(&candidate.repo, &candidate.number, &candidate.revision, &urlRepo)
		if urlRepo != nil {
			candidate.urlRepo = *urlRepo
		}
		return candidate, err
	})
	if err != nil {
		return 0, true, fmt.Errorf("list the rows owed a check of their move: %w", err)
	}
	installedNow, failedNow, forkParents := map[string]bool{}, map[string]bool{}, map[string]string{}
	moved := 0
	for _, row := range owed {
		if row.urlRepo == "" {
			r.settleMove(ctx, row)
			continue
		}
		parentKey := strings.ToLower(row.urlRepo)
		if failedNow[parentKey] {
			continue
		}
		installed, looked := installedNow[parentKey]
		if !looked {
			owner, name, err := refs.SplitGitHubRepo(row.urlRepo)
			if err != nil {
				r.refuseParentRow(ctx, row, "", err)
				continue
			}
			installed, err = installedForEvents(ctx, r.github, owner, name)
			if err != nil {
				if _, limited := githubapp.AsRateLimit(err); limited {
					return moved, true, err
				}
				failedNow[parentKey] = true
				r.logger().Warn("dispatch delivery: check whether the App is installed on a parent's repository", "repo", row.urlRepo, "error", err)
				githubreads.NoteFailuref(ctx, "check whether the App is installed on %s: %w", row.urlRepo, err)
				continue
			}
			installedNow[parentKey] = installed
		}
		parent, payload, err := r.guardParentRow(ctx, row, forkParents, installed)
		if err != nil {
			return moved, true, err
		}
		if !parent {
			continue
		}
		done, err := r.moveParentRow(ctx, row, installed, payload)
		if err != nil {
			r.logger().Warn("dispatch delivery: move a parent's pull request to its own repository",
				"repo", row.repo, "number", row.number, "url_repo", row.urlRepo, "error", err)
			githubreads.NoteFailuref(ctx, "move %s#%d to %s: %w", row.repo, row.number, row.urlRepo, err)
			continue
		}
		if done {
			moved++
		}
	}
	return moved, true, nil
}

func (r *Reconcile) settleMove(ctx context.Context, row parentRowCandidate) {
	if _, err := r.pool.Exec(ctx, settleMoveQuery, row.repo, row.number, row.revision); err != nil {
		r.logger().Warn("dispatch delivery: settle the check of a row's move", "repo", row.repo, "number", row.number, "error", err)
		githubreads.NoteFailuref(ctx, "settle the check of the move of %s#%d: %w", row.repo, row.number, err)
	}
}

// guardParentRow reads the url's pull request of a row keyed under a fork, with the url
// repository's installation token where the App is installed there (installed) and else the old
// key's, and answers whether it is a pull request of the fork's parent whose head is the fork
// (parentRepositoryOf: a name test, which the move keeps), with the pull request it read, whose head
// headIdentity takes the moved row's head repository and id from.
func (r *Reconcile) guardParentRow(ctx context.Context, row parentRowCandidate, forkParents map[string]string, installed bool) (bool, pullRequestPayload, error) {
	owner, name, err := refs.SplitGitHubRepo(row.repo)
	if err != nil {
		r.refuseParentRow(ctx, row, "", err)
		return false, pullRequestPayload{}, nil
	}
	urlOwner, urlName, err := refs.SplitGitHubRepo(row.urlRepo)
	if err != nil {
		r.refuseParentRow(ctx, row, "", err)
		return false, pullRequestPayload{}, nil
	}
	forkToken, err := r.github.RepositoryToken(ctx, owner, name)
	pullToken := forkToken
	if err == nil && installed {
		pullToken, err = r.github.RepositoryToken(ctx, urlOwner, urlName)
	}
	var payload pullRequestPayload
	if err == nil {
		payload, err = fetchPullRequestPayload(ctx, r.clock, r.github, pullToken, urlOwner, urlName, row.number)
	}
	forkParent := ""
	if err == nil && strings.EqualFold(crossRepositoryBase(payload, row.repo), row.urlRepo) {
		forkParent, err = forkParentOf(ctx, r.clock, r.github, forkToken, owner, name, forkParents)
	}
	if err != nil {
		if _, limited := githubapp.AsRateLimit(err); limited {
			return false, pullRequestPayload{}, err
		}
		if errors.Is(err, ErrPullRequestNotFound) || RepositoryUnreadable(err) {
			r.refuseParentRow(ctx, row, "", err)
			return false, pullRequestPayload{}, nil
		}
		r.logger().Warn("dispatch delivery: read a parent's pull request", "repo", row.urlRepo, "number", row.number, "error", err)
		githubreads.NoteFailuref(ctx, "read the parent's pull request %s#%d of the row %s#%d: %w", row.urlRepo, row.number, row.repo, row.number, err)
		return false, pullRequestPayload{}, nil
	}
	if !strings.EqualFold(parentRepositoryOf(payload, row.repo, forkParent), row.urlRepo) {
		headRepo := ""
		if payload.Head.Repo != nil {
			headRepo = payload.Head.Repo.FullName
		}
		r.refuseParentRow(ctx, row, headRepo, nil)
		return false, pullRequestPayload{}, nil
	}
	return true, payload, nil
}

// moveIdentity is headIdentity's answer for the move of a row keyed under oldKey whose guard read
// payload (source githubRead): the old key is the row key, the url's repository the pull request's.
// Only its writeName and writeID are used, on the locked row (the tables' "Sites" row
// guardParentRow, moveParentRow).
func moveIdentity(oldKey, urlRepo string, payload pullRequestPayload, stored storedHead) identityOut {
	in := payloadIdentity(oldKey, stored, payload)
	in.pullRepo = urlRepo
	return headIdentity(in)
}

// lockedHeadOf reads, under the row lock tx holds, the identity function's stored inputs of
// repo#number.
func lockedHeadOf(ctx context.Context, tx pgx.Tx, repo string, number int) (storedHead, error) {
	_, locked, _, err := headIssueBefore(ctx, tx, repo, number)
	return locked, err
}

func (r *Reconcile) refuseParentRow(ctx context.Context, row parentRowCandidate, headRepo string, cause error) {
	attributes := []any{"repo", row.repo, "number", row.number, "url_repo", row.urlRepo}
	if cause != nil {
		attributes = append(attributes, "error", cause)
	} else {
		attributes = append(attributes, "head_repo", headRepo)
	}
	r.logger().Warn("dispatch delivery: a row names another repository that is no parent of it", attributes...)
	r.settleMove(ctx, row)
}

// moveParentRow re-keys the row to the url's repository: read_via the old key where the App is not
// installed on the url's repository, none where it is, and head_repo and head_repo_id from
// headIdentity on the locked row. Where a row of the url's repository survives, the drop keeps the
// survivor's issue (rekeyAndDropHead records no move), the survivor takes the second call's name and
// id on its own locked inputs, and a survivor that credits nobody beside a dropped row that
// credited an issue is left unread, so its next refresh judges it and records any move once
// (red-team finding 11).
func (r *Reconcile) moveParentRow(ctx context.Context, row parentRowCandidate, installed bool, payload pullRequestPayload) (bool, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return false, fmt.Errorf("open the move of %s#%d to %s: %w", row.repo, row.number, row.urlRepo, err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	failed := func(err error) error {
		return fmt.Errorf("move %s#%d to %s: %w", row.repo, row.number, row.urlRepo, err)
	}
	for _, key := range []string{row.repo, row.urlRepo} {
		if err := lockHeadLinkReadOf(ctx, tx, key, row.number); err != nil {
			return false, failed(err)
		}
	}
	var urlRepo *string
	err = tx.QueryRow(ctx, `select pull_request_heads_moves_to(repo, number, url, read_via) from pull_request_heads where repo = $1 and number = $2`,
		row.repo, row.number).Scan(&urlRepo)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, failed(err)
	}
	if urlRepo == nil || !strings.EqualFold(*urlRepo, row.urlRepo) {
		return false, nil
	}
	if _, err := tx.Exec(ctx, settleMoveQuery, row.repo, row.number, row.revision); err != nil {
		return false, failed(err)
	}
	var survivor string
	err = tx.QueryRow(ctx, `select repo from pull_request_heads where lower(repo) = lower($1) and number = $2 order by repo limit 1`,
		row.urlRepo, row.number).Scan(&survivor)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, failed(err)
	}
	readVia := row.repo
	if installed {
		readVia = ""
	}
	var moves []model.Event
	if survivor == "" {
		locked, err := lockedHeadOf(ctx, tx, row.repo, row.number)
		if err != nil {
			return false, failed(err)
		}
		out := moveIdentity(row.repo, row.urlRepo, payload, locked)
		if _, err := tx.Exec(ctx, `
			update pull_request_heads set repo = $3, read_via = nullif($4, ''),
				head_repo = coalesce(nullif($5, ''), head_repo),
				head_repo_id = case when $5 <> '' then nullif($6::bigint, 0) else head_repo_id end
			where repo = $1 and number = $2`,
			row.repo, row.number, row.urlRepo, readVia, out.writeName, out.writeID); err != nil {
			return false, failed(err)
		}
	} else {
		var survivorIssue, droppedIssue *string
		if err := tx.QueryRow(ctx, `select (select issue_key from pull_request_heads where repo = $1 and number = $3),
			(select issue_key from pull_request_heads where repo = $2 and number = $3)`,
			survivor, row.repo, row.number).Scan(&survivorIssue, &droppedIssue); err != nil {
			return false, failed(err)
		}
		leftUnread := survivorIssue == nil && droppedIssue != nil
		broker := r.events
		if leftUnread {
			broker = nil
		}
		if moves, err = rekeyAndDropHead(ctx, tx, broker, row.repo, survivor, row.number, survivorIssue); err != nil {
			return false, failed(err)
		}
		locked, err := lockedHeadOf(ctx, tx, survivor, row.number)
		if err != nil {
			return false, failed(err)
		}
		out := moveIdentity(row.repo, row.urlRepo, payload, locked)
		if _, err := tx.Exec(ctx, `
			update pull_request_heads set read_via = case when read_via is null then nullif($3, '') else read_via end,
				head_repo = coalesce(nullif($4, ''), head_repo),
				head_repo_id = case when $4 <> '' then nullif($5::bigint, 0) else head_repo_id end,
				checked_at = case when $6 then null else checked_at end
			where repo = $1 and number = $2
		`, survivor, row.number, readVia, out.writeName, out.writeID, leftUnread); err != nil {
			return false, failed(err)
		}
		if _, err := tx.Exec(ctx, `select check_states_owe_pull_request($1, $2)`, survivor, row.number); err != nil {
			return false, failed(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return false, failed(err)
	}
	for _, event := range moves {
		r.events.Publish(event)
	}
	attributes := []any{"from", row.repo, "to", row.urlRepo, "number", row.number}
	if survivor != "" {
		attributes = append(attributes, "merged_into", survivor)
	}
	r.logger().Info("dispatch delivery: a parent's pull request moved to its own repository", attributes...)
	return true, nil
}
