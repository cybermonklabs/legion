package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A parent's pull request is one GitHub names among a fork's commit's pull requests: its head lives
// in the fork and it is a pull request of the fork's parent. Where the App is installed on no
// repository that covers the parent, no event of the pull request reaches Dispatch, so the
// read-through that learns it keys its row under the parent, with read_via naming the fork
// (ReadCommitPulls), and nothing but this step reads the row again. Issues whose pull request is
// opened upstream take their `before_merge` basis from such a row (api's headBasis).
//
// The timer. The step reads each open row with a read_via whose last read is ParentPullRequestReadEvery
// old or older, the oldest read first, at most ParentPullRequestBatch a pass, through the reconcile's
// own refresh (freshPullRequestHead), which mints the token of read_via's installation and holds the
// row's attribution to it (readPullRequestHead); a merged or closed row is never read again. A row so
// reads open at most about an hour and one ReconcileInterval after GitHub merged or moved it, while no
// rate limit stops the step and at most ParentPullRequestBatch rows fall due in one pass. Each due row
// costs one GET /repos/{parent}/pulls/{n}, and its commit pages only where no source above commit
// trailers names an issue, on the fork's installation; its mint costs an installation lookup only
// where the client holds no token of that installation. The step's calls are counted under their own
// caller kind (parentPullRequestsCaller), on the context of the reconcile's attempt, so a read it
// gives up is still noted on delivery_reconcile (githubreads).
//
// The move. Before it reads, the step moves to the parent's own key each row the release before keyed
// under the fork: a row with no read_via whose url is a pull request URL (refs.PullRequestURLPattern)
// of another repository with the row's own number. It asks once a pass whether the App is installed on
// each such repository, and remembers for the process's life each one it is installed on (a renamed
// repository under its new name, or an installed parent), which keeps its rows where they are. For a
// repository the App is not installed on, it reads the url's pull request with the old key's
// installation token and moves the row only where its head lives in the old key's repository
// (parentRepositoryOf): any other answer, a transfer or a rename to a repository the App is not
// installed on, a 404, a refused token, leaves the row, names it at WARN, and is remembered for the
// process's life, so such a row costs one read a process. A row moves in a transaction of its own,
// under the head lock of its old key and then of its new one (refs.PullRequestHeadLock): its key and
// read_via change in one update, which its texts and former heads follow (on update cascade), or, where
// the parent's key holds a row already, the fork's row drops onto it (rekeyAndDropHead) and the
// surviving row takes the read_via. It runs on every pass, not once at a deploy, so a row the release
// before writes under the fork while a release rolls moves at the next pass (cmd/dispatch/README.md,
// "Migration guardrails").

// ParentPullRequestReadEvery is how long the reconcile leaves an open parent's pull request (a row
// with a read_via) after its last read before it reads it again.
const ParentPullRequestReadEvery = time.Hour

// ParentPullRequestBatch is the most parent pull requests one pass reads.
const ParentPullRequestBatch = 50

// parentPullRequestsCaller is the caller kind of the step's calls to GitHub (githubrate.WithCaller).
const parentPullRequestsCaller = "parent_pull_requests"

// ReadParentPullRequestsEvery replaces ParentPullRequestReadEvery for an end-to-end test
// (DISPATCH_TEST_PARENT_PULL_REQUEST_READ_EVERY); a non-positive value keeps the hour.
func (r *Reconcile) ReadParentPullRequestsEvery(every time.Duration) *Reconcile {
	r.parentReadEvery = every
	return r
}

// parentReadPeriod is the period of the step's reads: ParentPullRequestReadEvery, unless
// ReadParentPullRequestsEvery replaced it.
func (r *Reconcile) parentReadPeriod() time.Duration {
	if r.parentReadEvery > 0 {
		return r.parentReadEvery
	}
	return ParentPullRequestReadEvery
}

// logger is where the step writes its lines: slog.Default(), where every other step of the pass
// writes, unless a test set log.
func (r *Reconcile) logger() *slog.Logger {
	if r.log != nil {
		return r.log
	}
	return slog.Default()
}

// ReadParentPullRequests is runOnce's step, exported for the caller census
// (cmd/dispatch/github_callers_test.go). It moves the parent rows stored under a fork
// (moveParentPullRequests), then reads each due one (listDueParentPullRequests) through
// freshPullRequestHead on the pass's clock, at most reconcilePartialConcurrency at once
// (boundedFanOut), on a context tagged parentPullRequestsCaller. A rate limit stops the batch and is
// returned wrapped; any other row's failure is logged at WARN, noted on the attempt
// (githubreads.NoteFailuref) and counted. It writes one INFO line where it moved or read anything.
func (r *Reconcile) ReadParentPullRequests(ctx context.Context, now time.Time) error {
	ctx = githubrate.WithCaller(ctx, parentPullRequestsCaller)
	moved, moveErr := r.moveParentPullRequests(ctx)
	if _, limited := githubapp.AsRateLimit(moveErr); limited {
		r.logPass(moved, 0, nil)
		return fmt.Errorf("rate-limited moving the parent pull requests stored under a fork: %w", moveErr)
	}
	due, err := listDueParentPullRequests(ctx, r.pool, now.Add(-r.parentReadPeriod()), ParentPullRequestBatch)
	if err != nil {
		r.logPass(moved, 0, nil)
		return errors.Join(moveErr, err)
	}
	var counts parentReadCounts
	fanErr := boundedFanOut(ctx, reconcilePartialConcurrency, due, func(ctx context.Context, row PullRequestHead) error {
		fresh, answered, err := r.attributor.freshPullRequestHead(ctx, r.clock, r.pool, r.github, r.events, nil, row.Repo, row.Number, now, false)
		if err != nil {
			if limited, ok := githubapp.AsRateLimit(err); ok {
				return limited
			}
			counts.failed.Add(1)
			r.logger().Warn("dispatch delivery: read a parent's pull request", "repo", row.Repo, "number", row.Number, "error", err)
			githubreads.NoteFailuref(ctx, "read the parent's pull request %s#%d: %w", row.Repo, row.Number, err)
			return nil
		}
		counts.read.Add(1)
		if !answered {
			counts.unreadable.Add(1)
			return nil
		}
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

// parentReadCounts is what the step's reads of one pass came to: read, each read that ended with an
// answer, of which changed moved the row's head or state, closed left it merged or closed, and
// unreadable only stamped it (a 404, or read_via's installation gone); failed, each read that failed.
type parentReadCounts struct {
	read, changed, closed, unreadable, failed atomic.Int64
}

// logPass writes the step's INFO line where it moved or had rows due.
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

// dueParentPullRequestsQuery is listDueParentPullRequests' statement, which
// pull_request_heads_open_stale (checked_at, where state = 'open') serves.
const dueParentPullRequestsQuery = `
	select repo, number, head_sha, state from pull_request_heads
	where read_via is not null and state = 'open' and (checked_at is null or checked_at <= $1)
	order by checked_at nulls first, repo, number
	limit $2`

// listDueParentPullRequests is at most limit open rows with a read_via whose checked_at is null or
// not after readBefore, the null and the oldest first, then by repository and number: each row's
// key, head_sha and state.
func listDueParentPullRequests(ctx context.Context, pool *store.Pool, readBefore time.Time, limit int) ([]PullRequestHead, error) {
	rows, err := pool.Query(ctx, dueParentPullRequestsQuery, readBefore, limit)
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

// parentRowCandidatesQuery is the rows moveParentPullRequests considers, $1 being
// refs.PullRequestURLPattern: each row with no read_via whose url is a pull request URL with the
// row's own number and a repository other than the row's, compared without case, and that
// repository as the url spells it. A name of `.` or `..` is no repository (PullRequestURLPattern).
const parentRowCandidatesQuery = `
	select h.repo, h.number, m.part[1] || '/' || m.part[2]
	from pull_request_heads h
	cross join lateral (select regexp_match(h.url, $1) as part) m
	where h.read_via is null and m.part is not null and m.part[3]::int = h.number
	  and m.part[2] not in ('.', '..')
	  and lower(m.part[1] || '/' || m.part[2]) <> lower(h.repo)
	order by h.repo, h.number`

// parentRowCandidate is one row parentRowCandidatesQuery answers: its key and the repository its
// url names.
type parentRowCandidate struct {
	repo    string
	number  int
	urlRepo string
}

// moveParentPullRequests moves each row the package comment's move names that its guard passes, and
// answers how many moved. A row the guard leaves joins notParents, and is skipped before any lookup
// after; a repository the App is installed on joins installedParents. A rate limit stops it and is
// returned; an installation lookup or a guard read that failed otherwise is logged at WARN and noted
// on the attempt, and leaves the row for the next pass.
func (r *Reconcile) moveParentPullRequests(ctx context.Context) (int, error) {
	rows, err := r.pool.Query(ctx, parentRowCandidatesQuery, refs.PullRequestURLPattern)
	if err != nil {
		return 0, fmt.Errorf("list the rows that name a parent's pull request: %w", err)
	}
	candidates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (parentRowCandidate, error) {
		var candidate parentRowCandidate
		return candidate, row.Scan(&candidate.repo, &candidate.number, &candidate.urlRepo)
	})
	if err != nil {
		return 0, fmt.Errorf("list the rows that name a parent's pull request: %w", err)
	}
	if r.installedParents == nil {
		r.installedParents, r.notParents = map[string]bool{}, map[string]bool{}
	}
	// installedNow is this pass's answer for each repository it looked up, so each is asked once a
	// pass; a lookup that failed holds no answer and skips the repository's rows this pass.
	installedNow, failedNow := map[string]bool{}, map[string]bool{}
	moved := 0
	for _, row := range candidates {
		rowKey := strings.ToLower(row.repo) + "#" + strconv.Itoa(row.number)
		parentKey := strings.ToLower(row.urlRepo)
		if r.notParents[rowKey] || r.installedParents[parentKey] || failedNow[parentKey] {
			continue
		}
		installed, looked := installedNow[parentKey]
		if !looked {
			owner, name, err := refs.SplitGitHubRepo(row.urlRepo)
			if err != nil {
				r.refuseParentRow(row, rowKey, "", err)
				continue
			}
			installed, err = r.github.Installed(ctx, owner, name)
			if err != nil {
				if _, limited := githubapp.AsRateLimit(err); limited {
					return moved, err
				}
				failedNow[parentKey] = true
				r.logger().Warn("dispatch delivery: check whether the App is installed on a parent's repository", "repo", row.urlRepo, "error", err)
				githubreads.NoteFailuref(ctx, "check whether the App is installed on %s: %w", row.urlRepo, err)
				continue
			}
			installedNow[parentKey] = installed
			if installed {
				r.installedParents[parentKey] = true
			}
		}
		if installed {
			continue
		}
		parent, err := r.guardParentRow(ctx, row, rowKey)
		if err != nil {
			return moved, err
		}
		if !parent {
			continue
		}
		done, err := r.moveParentRow(ctx, row)
		if err != nil {
			return moved, err
		}
		if done {
			moved++
		}
	}
	return moved, nil
}

// guardParentRow reads row's url pull request with the installation token of row's own key, as a
// refresh of the row reads it, and answers whether its head lives in that repository, which makes it
// the pull request of a fork's parent the release before keyed under the fork. Any other answer, a
// 404 or a refused token among them, refuses the row (refuseParentRow). A rate limit is returned; a
// read that failed otherwise is logged at WARN and noted on the attempt, and answers false without
// refusing the row, so the next pass reads it again.
func (r *Reconcile) guardParentRow(ctx context.Context, row parentRowCandidate, rowKey string) (bool, error) {
	owner, name, err := refs.SplitGitHubRepo(row.repo)
	if err != nil {
		r.refuseParentRow(row, rowKey, "", err)
		return false, nil
	}
	urlOwner, urlName, err := refs.SplitGitHubRepo(row.urlRepo)
	if err != nil {
		r.refuseParentRow(row, rowKey, "", err)
		return false, nil
	}
	token, err := r.github.RepositoryToken(ctx, owner, name)
	if err == nil {
		var payload pullRequestPayload
		if payload, err = fetchPullRequestPayload(ctx, r.clock, r.github, token, urlOwner, urlName, row.number); err == nil {
			if !strings.EqualFold(parentRepositoryOf(payload, row.repo), row.urlRepo) {
				headRepo := ""
				if payload.Head.Repo != nil {
					headRepo = payload.Head.Repo.FullName
				}
				r.refuseParentRow(row, rowKey, headRepo, nil)
				return false, nil
			}
			return true, nil
		}
	}
	if _, limited := githubapp.AsRateLimit(err); limited {
		return false, err
	}
	if errors.Is(err, ErrPullRequestNotFound) || RepositoryUnreadable(err) {
		r.refuseParentRow(row, rowKey, "", err)
		return false, nil
	}
	r.logger().Warn("dispatch delivery: read a parent's pull request", "repo", row.urlRepo, "number", row.number, "error", err)
	githubreads.NoteFailuref(ctx, "read the parent's pull request %s#%d of the row %s#%d: %w", row.urlRepo, row.number, row.repo, row.number, err)
	return false, nil
}

// refuseParentRow leaves row where it is for the process's life (notParents) and names it at WARN,
// with the head repository GitHub answered, or the error that refused the read.
func (r *Reconcile) refuseParentRow(row parentRowCandidate, rowKey, headRepo string, cause error) {
	r.notParents[rowKey] = true
	attributes := []any{"repo", row.repo, "number", row.number, "url_repo", row.urlRepo}
	if cause != nil {
		attributes = append(attributes, "error", cause)
	} else {
		attributes = append(attributes, "head_repo", headRepo)
	}
	r.logger().Warn("dispatch delivery: a row names another repository that is no parent of it", attributes...)
}

// moveParentRow moves row to the parent's key in a transaction of its own, under the head lock of its
// old key and then of its new one: where no row of the pull request is stored under the parent, in any
// letter case, one update changes its key and sets read_via to the old key, and its texts and former
// heads follow (on update cascade), and the check states owe trigger marks its issue; where one is,
// the fork's row drops onto it (rekeyAndDropHead, which keeps its former heads and lifetime and
// appends the attribution move where the two rows credit different issues), the surviving row takes
// read_via where it names none, and the issues holding it are marked. The move's events are published
// once it commits. A row moved or changed since the candidates were read is left as it stands.
func (r *Reconcile) moveParentRow(ctx context.Context, row parentRowCandidate) (bool, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return false, fmt.Errorf("open the move of %s#%d to %s: %w", row.repo, row.number, row.urlRepo, err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	failed := func(err error) error {
		return fmt.Errorf("move %s#%d to %s: %w", row.repo, row.number, row.urlRepo, err)
	}
	for _, key := range []string{row.repo, row.urlRepo} {
		if _, err := tx.Exec(ctx, refs.PullRequestHeadLock, key, row.number); err != nil {
			return false, failed(err)
		}
	}
	// The row the guard read passed may have been replaced since, by a write of the fork's own pull
	// request of that number: it moves only while it still has no read_via and its url names the
	// parent's pull request.
	var stillUnmoved bool
	if err := tx.QueryRow(ctx, `
		select exists (
			select 1 from pull_request_heads h cross join lateral (select regexp_match(h.url, $3) as part) m
			where h.repo = $1 and h.number = $2 and h.read_via is null and m.part is not null and m.part[3]::int = h.number
			  and lower(m.part[1] || '/' || m.part[2]) = lower($4)
		)`, row.repo, row.number, refs.PullRequestURLPattern, row.urlRepo).Scan(&stillUnmoved); err != nil {
		return false, failed(err)
	}
	if !stillUnmoved {
		return false, nil
	}
	var survivor string
	err = tx.QueryRow(ctx, `select repo from pull_request_heads where lower(repo) = lower($1) and number = $2 order by repo limit 1`,
		row.urlRepo, row.number).Scan(&survivor)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, failed(err)
	}
	var moves []model.Event
	if survivor == "" {
		if _, err := tx.Exec(ctx, `update pull_request_heads set repo = $3, read_via = $1 where repo = $1 and number = $2`,
			row.repo, row.number, row.urlRepo); err != nil {
			return false, failed(err)
		}
	} else {
		if moves, err = rekeyAndDropHead(ctx, tx, r.events, row.repo, survivor, row.number, nil); err != nil {
			return false, failed(err)
		}
		if _, err := tx.Exec(ctx, `
			update pull_request_heads set read_via = $3 where repo = $1 and number = $2 and read_via is null
		`, survivor, row.number, row.repo); err != nil {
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
