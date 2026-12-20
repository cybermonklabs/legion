package delivery

import (
	"context"
	"errors"
	"fmt"
	"strings"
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

// A parent's pull request is one GitHub names among a fork's commit's pull requests: its head lives
// in the fork and it is a pull request of the repository GitHub names as the fork's parent. Where
// the App is installed on no repository that covers the parent, no event of the pull request
// reaches Dispatch, so the read-through that learns it keys its row under the parent, with read_via
// naming the fork (ReadCommitPulls), and nothing but this step reads the row again. Issues whose
// pull request is opened upstream take their `before_merge` basis from such a row (api's
// headBasis). The row is credited by its branch and its commits, which live in the fork, never by
// its title or body, which the parent's maintainers edit (heldFacts). Once the App is installed on
// the parent, the parent's own events reach the row, and the first of them clears its read_via
// (headLaidRules), which ends this step's reads of it.
//
// The timer. The step reads each open row with a read_via whose last read is ParentPullRequestReadEvery
// old or older, and each merged one no read has stamped (a read-through stores a merged row unread
// where its attribution was incomplete, and the head pass offers no row with a read_via), the oldest
// read first, at most ParentPullRequestBatch a pass, through the reconcile's own refresh
// (freshPullRequestHead), which mints the token of read_via's installation and holds the row's
// attribution to it (readPullRequestHead); a merged row a read has stamped, and a closed row, is never
// read again. A read
// that fails, or whose commit list GitHub failed to return now, still stamps the row, so it is read
// again a period on and holds back no other row. A row so reads open at most about an hour and one
// ReconcileInterval after GitHub merged or moved it, while no rate limit stops the step and at most
// ParentPullRequestBatch rows fall due in one pass. Each due row costs one GET
// /repos/{parent}/pulls/{n}, and its commit pages only where no source above commit trailers names
// an issue, on the fork's installation; its mint costs an installation lookup only where the client
// holds no token of that installation. The step's calls are counted under their own caller kind
// (parentPullRequestsCaller), on the context of the reconcile's attempt, so a read it gives up is
// still noted on delivery_reconcile (githubreads).
//
// The move. Before it reads, and only while every live server process serves this build
// (processes.EveryLiveServes), the step moves to the parent's own key each row the release before keyed
// under the fork: a row with no read_via whose url is a pull request URL (refs.PullRequestURLPattern)
// of another repository with the row's own number. A pod of the release before reads such a row's
// head as a commit of the parent, so while one lives its read-through would write the row back under
// the fork, which the next pass would move again, and its settle would publish the row's issue at the
// parent's head rather than the fork's. It asks once a pass whether the App is installed on
// each such repository, and remembers for the process's life each one it is installed on (a renamed
// repository under its new name, or an installed parent), which keeps its rows where they are. For a
// repository the App is not installed on, it reads the url's pull request with the old key's
// installation token and moves the row only where that repository is the one GitHub names as the old
// key's parent, read once a pass for each old key, and the pull request's head lives in the old key's
// repository (parentRepositoryOf): any other answer, a pull request of another fork of the parent, a
// transfer or a rename to a repository the App is not installed on, a 404, a refused token, leaves the
// row, names it at WARN, and is remembered for the process's life, so such a row costs one read a
// process. A row moves in a transaction of its own, under the head lock of its old key and then of its
// new one (refs.PullRequestHeadLock): its key and read_via change in one update, which its texts and
// former heads follow (on update cascade), or, where the parent's key holds a row already, the fork's
// row drops onto it (rekeyAndDropHead) and the surviving row takes the read_via, and both issues are
// marked. A move that fails is logged at WARN and noted on the pass's attempt, as a failed read of a
// parent's pull request is, and holds back no row after it and does not fail the pass. It runs on
// every pass, not once at a deploy, so a row the release before writes under the fork while a release
// rolls moves at the next pass (internal/dispatch/store/README.md, "Migration guardrails").

// ParentPullRequestReadEvery is how long the reconcile leaves an open parent's pull request (a row
// with a read_via) after its last read before it reads it again.
const ParentPullRequestReadEvery = time.Hour

// ParentPullRequestBatch is the most parent pull requests one pass reads.
const ParentPullRequestBatch = 50

const parentPullRequestsCaller = "parent_pull_requests"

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
// (boundedFanOut), on a context tagged parentPullRequestsCaller. A rate limit stops the batch and is
// returned wrapped; any other row's failure stamps the row read at now (MarkPullRequestHeadChecked),
// so it falls due again a period on, as every parent row does, rather than at every pass ahead of
// every row read longest ago, and is logged at WARN, noted on the attempt (githubreads.NoteFailuref)
// and counted. It writes one INFO line where it moved or read anything.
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
		read, err := r.attributor.freshPullRequestHead(ctx, r.clock, r.pool, r.github, r.events, nil, row.Repo, row.Number, now, false)
		if err != nil {
			if limited, ok := githubapp.AsRateLimit(err); ok {
				return limited
			}
			counts.failed.Add(1)
			if stampErr := MarkPullRequestHeadChecked(ctx, r.pool, row.Repo, row.Number, now); stampErr != nil {
				err = errors.Join(err, stampErr)
			}
			r.logger().Warn("dispatch delivery: read a parent's pull request", "repo", row.Repo, "number", row.Number, "error", err)
			githubreads.NoteFailuref(ctx, "read the parent's pull request %s#%d: %w", row.Repo, row.Number, err)
			return nil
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

// parentReadCounts is what the step's reads of one pass came to: read, each read that ended with an
// answer, of which changed moved the row's head or state, closed left it merged or closed, and
// unreadable only stamped it (a 404, or read_via's installation gone); failed, each read that failed.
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

// dueParentPullRequestsQuery is listDueParentPullRequests' statement: the open rows with a
// read_via read longest ago, which pull_request_heads_open_stale (checked_at, where state = 'open')
// serves, and the merged rows with a read_via no read has stamped, which
// pull_request_heads_merged_unread (where state = 'merged' and checked_at is null) serves. The step
// stamps every read of a row, an unanswered one included, so a merged row is read once.
const dueParentPullRequestsQuery = `
	select repo, number, head_sha, state from pull_request_heads
	where read_via is not null
	  and ((state = 'open' and (checked_at is null or checked_at <= $1))
	    or (state = 'merged' and checked_at is null))
	order by checked_at nulls first, repo, number
	limit $2`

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

// parentRowCandidatesSQL is each row moveParentPullRequests considers, $1 being
// refs.PullRequestURLPattern: each row with no read_via whose url is a pull request URL with the
// row's own number and a repository other than the row's, compared without case, with that
// repository as the url spells it (url_repo). A name of `.` or `..` is no repository
// (PullRequestURLPattern). The move's recheck under the head locks reads the same text.
const parentRowCandidatesSQL = `
	select h.repo, h.number, m.part[1] || '/' || m.part[2] as url_repo
	from pull_request_heads h
	cross join lateral (select regexp_match(h.url, $1) as part) m
	where h.read_via is null and m.part is not null and m.part[3]::int = h.number
	  and m.part[2] not in ('.', '..')
	  and lower(m.part[1] || '/' || m.part[2]) <> lower(h.repo)`

const parentRowCandidatesQuery = parentRowCandidatesSQL + `
	order by h.repo, h.number`

type parentRowCandidate struct {
	repo    string
	number  int
	urlRepo string
}

// installedForEvents reports whether the App is installed on owner/repo so that the repository's
// own events reach Dispatch (githubapp.Client.Installed), with an installation GitHub lists and
// mints no token for (githubapp.ErrInstallationSuspended) answered as not installed: no event of
// it reaches Dispatch, so its pull request belongs under it, read through the fork. The
// read-through (readThroughRowKey) and the move (moveParentPullRequests) both ask it. Every other
// failure of the lookup is returned as Installed returns it, a rate limit among them.
func installedForEvents(ctx context.Context, client *githubapp.Client, owner, repo string) (bool, error) {
	installed, err := client.Installed(ctx, owner, repo)
	if errors.Is(err, githubapp.ErrInstallationSuspended) {
		return false, nil
	}
	return installed, err
}

// moveParentPullRequests moves each candidate row the package comment's move names, once every
// live process serves this build (processes.EveryLiveServes, Reconcile.buildCommit), and answers
// how many moved. A process of the release before reads a moved row's head as a commit of the
// parent, so while one lives its settle would publish the issue the move marks at the parent's
// head rather than the fork's, and its read-through would write the row under the fork again,
// which the next pass would move once more; so while a process of another build lives the move
// moves none and reads nothing of GitHub.
func (r *Reconcile) moveParentPullRequests(ctx context.Context) (int, error) {
	uniform, err := processes.EveryLiveServes(ctx, r.pool, r.buildCommit)
	if err != nil {
		return 0, err
	}
	if !uniform {
		r.logger().Info("dispatch delivery: the parent pull requests move waits for the fleet to serve one build",
			"build", r.buildCommit)
		return 0, nil
	}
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
		r.installedParents, r.notParents = map[string]bool{}, map[pullRequestKey]bool{}
	}
	// installedNow is this pass's answer for each repository it looked up, so each is asked once a
	// pass; a lookup that failed holds no answer and skips the repository's rows this pass.
	// forkParents is the parent GitHub names for each repository a guard read read it of
	// (forkParentOf), so a pass reads each fork's once.
	installedNow, failedNow, forkParents := map[string]bool{}, map[string]bool{}, map[string]string{}
	moved := 0
	for _, row := range candidates {
		rowKey := pullRequestKey{repo: strings.ToLower(row.repo), number: row.number}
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
			installed, err = installedForEvents(ctx, r.github, owner, name)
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
		parent, err := r.guardParentRow(ctx, row, rowKey, forkParents)
		if err != nil {
			return moved, err
		}
		if !parent {
			continue
		}
		done, err := r.moveParentRow(ctx, row)
		if err != nil {
			// The move of one row is that row's work, as a read of one parent's pull request is:
			// a statement or a trigger that refuses it is logged and noted on the pass's attempt,
			// and the pass goes on, so one row whose move keeps failing neither holds back the
			// candidates after it nor fails the delivery reconcile (ReadParentPullRequests).
			r.logger().Warn("dispatch delivery: move a parent's pull request to its own repository",
				"repo", row.repo, "number", row.number, "url_repo", row.urlRepo, "error", err)
			githubreads.NoteFailuref(ctx, "move %s#%d to %s: %w", row.repo, row.number, row.urlRepo, err)
			continue
		}
		if done {
			moved++
		}
	}
	return moved, nil
}

// guardParentRow reads row's url pull request with the installation token of row's own key, as a
// refresh of the row reads it, and answers whether it is the pull request of row's repository's
// parent, as GitHub names that parent (forkParentOf, through forkParents), whose head lives in row's
// repository (parentRepositoryOf): the pull request of a fork's parent the release before keyed
// under the fork. Any other answer, a pull request of another fork of the parent, a 404 or a refused
// token among them, refuses the row (refuseParentRow). A rate limit is returned; a read that failed
// otherwise is logged at WARN and noted on the attempt, and answers false without refusing the row,
// so the next pass reads it again.
func (r *Reconcile) guardParentRow(ctx context.Context, row parentRowCandidate, rowKey pullRequestKey, forkParents map[string]string) (bool, error) {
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
	var payload pullRequestPayload
	if err == nil {
		payload, err = fetchPullRequestPayload(ctx, r.clock, r.github, token, urlOwner, urlName, row.number)
	}
	forkParent := ""
	if err == nil && strings.EqualFold(crossRepositoryBase(payload, row.repo), row.urlRepo) {
		forkParent, err = forkParentOf(ctx, r.clock, r.github, token, owner, name, forkParents)
	}
	if err != nil {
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
	if !strings.EqualFold(parentRepositoryOf(payload, row.repo, forkParent), row.urlRepo) {
		headRepo := ""
		if payload.Head.Repo != nil {
			headRepo = payload.Head.Repo.FullName
		}
		r.refuseParentRow(row, rowKey, headRepo, nil)
		return false, nil
	}
	return true, nil
}

func (r *Reconcile) refuseParentRow(row parentRowCandidate, rowKey pullRequestKey, headRepo string, cause error) {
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
	// request of that number: it moves only while it is still a candidate that names the same parent.
	var stillUnmoved bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from (`+parentRowCandidatesSQL+`) c
		where c.repo = $2 and c.number = $3 and lower(c.url_repo) = lower($4))`,
		refs.PullRequestURLPattern, row.repo, row.number, row.urlRepo).Scan(&stillUnmoved); err != nil {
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
