package delivery

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ParentPullRequestReadEvery is how long the reconcile leaves a parent's pull request (a row with a
// read_via) after its last read before it reads it again: an open one always, and a merged one that
// is due another read (dueParentPullRequestsQuery).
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
// returned wrapped. Any other row's failure is logged at WARN, noted on the attempt
// (githubreads.NoteFailuref) and counted, and it stamps the row read at now, so that the row falls
// due again a period on, rather than at every pass ahead of every row read longest ago. The row
// keeps the rule it was judged by, or takes that of a row that owes a read where it had no read
// time. A row that another write changed during the read keeps what that write left, such as the
// read that an event asks for: an event clears read_via, and an incomplete read-through the read
// time.
//
// A row that refuses GitHub's answer stays due, or is settled, as one of the reconcile's own pass
// (StalePullRequestHeads).
//
// It writes one INFO line where it moved or read anything.
func (r *Reconcile) ReadParentPullRequests(ctx context.Context, now time.Time) error {
	ctx = githubrate.WithCaller(ctx, ParentPullRequestsCaller)
	moved, moveErr := r.moveParentPullRequests(ctx)
	if _, limited := githubapp.AsRateLimit(moveErr); limited {
		r.logPass(moved, 0, nil)
		return fmt.Errorf("rate-limited moving the parent pull requests stored under a fork: %w", moveErr)
	}
	marks, err := unreadMarksMade(ctx, r.pool)
	if err != nil {
		r.logPass(moved, 0, nil)
		return errors.Join(moveErr, err)
	}
	period := r.parentReadPeriod()
	due, err := listDueParentPullRequests(ctx, r.pool, now, period, ParentPullRequestBatch)
	if err != nil {
		r.logPass(moved, 0, nil)
		return errors.Join(moveErr, err)
	}
	var counts parentReadCounts
	fanErr := boundedFanOut(ctx, reconcilePartialConcurrency, due, func(ctx context.Context, row PullRequestHead) error {
		var read headRefresh
		var err error
		if row.taskBaseDue {
			read, err = r.readTaskPullBase(ctx, row, now, period, true)
		} else {
			read, err = r.attributor.freshPullRequestHead(ctx, r.clock, r.pool, r.github, r.events, nil, row.Repo, row.Number, now, headReadMode{})
			if err == nil && read.refused {
				err = settleRefusedAnswer(ctx, r.pool, read.head.PullRequestHead, now)
			}
		}
		if err != nil {
			if limited, ok := githubapp.AsRateLimit(err); ok {
				return limited
			}
			counts.failed.Add(1)
			if !row.taskBaseDue {
				if stampErr := execDiscoveryWrite(ctx, r.pool, stampPullRequestHeadChecked+`
					and read_via is not null and checked_at is not distinct from $6`, row.Repo, row.Number, now, nil, marks, row.CheckedAt); stampErr != nil {
					err = errors.Join(err, fmt.Errorf("stamp the failed read: %w", stampErr))
				}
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
		if read.refused {
			counts.refused.Add(1)
		}
		if !read.applied {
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

type parentReadCounts struct {
	read, changed, closed, unreadable, refused, failed atomic.Int64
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
		"unreadable", counts.unreadable.Load(), "refused", counts.refused.Load(), "failed", counts.failed.Load())
}

var dueParentPullRequestsQuery = `
	with recursive ` + issuesAwaitingRepositoryID + `, due as (
		select repo, number, head_sha, state, checked_at, false as task_base_due, checked_at as due_at
		from pull_request_heads where read_via is not null
		   and ((state = 'open' and (checked_at is null or checked_at <= $1))
		     or (state = 'merged' and (checked_at is null
		         or (checked_at <= $1 and attribution_rule < $3 and not ` + headAwaitsRepositoryID + `))))
		union all
		select repo, number, head_sha, state, checked_at, true, coalesce(task_base_refresh_after, checked_at)
		from pull_request_heads where read_via is not null and attribution_rule >= $3
		  and (task_base_refresh_after is null or task_base_refresh_after <= $4)
		  and (read_inputs_digest is distinct from '' or checked_at <= $1)
		  and ` + taskPullBaseOwed + `
	)
	select repo, number, head_sha, state, checked_at, task_base_due from due
	order by task_base_due, due_at nulls first, repo, number
	limit $2`

func listDueParentPullRequests(ctx context.Context, pool *store.Pool, now time.Time, period time.Duration, limit int) ([]PullRequestHead, error) {
	rows, err := pool.Query(ctx, dueParentPullRequestsQuery, now.Add(-period), limit, AttributionRuleVersion, now)
	if err != nil {
		return nil, fmt.Errorf("list the parent pull requests due a read: %w", err)
	}
	heads, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (PullRequestHead, error) {
		var head PullRequestHead
		return head, row.Scan(&head.Repo, &head.Number, &head.HeadSHA, &head.State, &head.CheckedAt, &head.taskBaseDue)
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
	rows, err := r.pool.Query(ctx, owedMovesQuery)
	if err != nil {
		return 0, fmt.Errorf("list the rows owed a check of their move: %w", err)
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
		return 0, fmt.Errorf("list the rows owed a check of their move: %w", err)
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
					return moved, err
				}
				failedNow[parentKey] = true
				r.logger().Warn("dispatch delivery: check whether the App is installed on a parent's repository", "repo", row.urlRepo, "error", err)
				githubreads.NoteFailuref(ctx, "check whether the App is installed on %s: %w", row.urlRepo, err)
				continue
			}
			installedNow[parentKey] = installed
		}
		if installed {
			r.settleMove(ctx, row)
			continue
		}
		parent, err := r.guardParentRow(ctx, row, forkParents)
		if err != nil {
			return moved, err
		}
		if !parent {
			continue
		}
		done, err := r.moveParentRow(ctx, row)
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
	return moved, nil
}

func (r *Reconcile) settleMove(ctx context.Context, row parentRowCandidate) {
	if _, err := r.pool.Exec(ctx, settleMoveQuery, row.repo, row.number, row.revision); err != nil {
		r.logger().Warn("dispatch delivery: settle the check of a row's move", "repo", row.repo, "number", row.number, "error", err)
		githubreads.NoteFailuref(ctx, "settle the check of the move of %s#%d: %w", row.repo, row.number, err)
	}
}

func (r *Reconcile) guardParentRow(ctx context.Context, row parentRowCandidate, forkParents map[string]string) (bool, error) {
	owner, name, err := refs.SplitGitHubRepo(row.repo)
	if err != nil {
		r.refuseParentRow(ctx, row, "", err)
		return false, nil
	}
	urlOwner, urlName, err := refs.SplitGitHubRepo(row.urlRepo)
	if err != nil {
		r.refuseParentRow(ctx, row, "", err)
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
			r.refuseParentRow(ctx, row, "", err)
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
		r.refuseParentRow(ctx, row, headRepo, nil)
		return false, nil
	}
	return true, nil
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

func (r *Reconcile) moveParentRow(ctx context.Context, row parentRowCandidate) (bool, error) {
	var moved parentRowMove
	if err := r.pool.InBackground(ctx, store.BackgroundStep{
		Name: "parent-pull-request-move", Subject: store.PullRequestHeadLockArg(row.urlRepo, row.number),
		Options: pgx.TxOptions{IsoLevel: pgx.ReadCommitted},
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) (err error) {
			if err := duty.CheckFence(ctx, tx); err != nil {
				return err
			}
			moved, err = r.openParentRowMove(ctx, tx, row)
			return err
		},
		Work: func(ctx context.Context, tx pgx.Tx) error { return moveParentRowInTx(ctx, tx, row, moved) },
	}); err != nil {
		return false, fmt.Errorf("move %s#%d to %s: %w", row.repo, row.number, row.urlRepo, err)
	}
	if !moved.done {
		return false, nil
	}
	r.events.Publish(moved.events...)
	attributes := []any{"from", row.repo, "to", row.urlRepo, "number", row.number}
	if moved.survivor != "" {
		attributes = append(attributes, "merged_into", moved.survivor)
	}
	r.logger().Info("dispatch delivery: a parent's pull request moved to its own repository", attributes...)
	return true, nil
}

type parentRowMove struct {
	done     bool
	survivor string
	events   []model.Event
}

<<<<<<< 4ed2100ed8ec8c0fc1821a65c70630d6beea8f14
func (r *Reconcile) moveParentRowInTx(ctx context.Context, tx pgx.Tx, row parentRowCandidate) (parentRowMove, error) {
=======
func (r *Reconcile) openParentRowMove(ctx context.Context, tx pgx.Tx, row parentRowCandidate) (parentRowMove, error) {
>>>>>>> 7d74987e09d8
	if err := lockWrittenPullHeads(ctx, tx, []report.ResultPullRequest{
		{Repository: row.repo, Number: row.number},
		{Repository: row.urlRepo, Number: row.number},
	}); err != nil {
		return parentRowMove{}, err
	}
	var urlRepo *string
	err := tx.QueryRow(ctx, `select pull_request_heads_moves_to(repo, number, url, read_via) from pull_request_heads where repo = $1 and number = $2`,
		row.repo, row.number).Scan(&urlRepo)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return parentRowMove{}, err
	}
	if urlRepo == nil || !strings.EqualFold(*urlRepo, row.urlRepo) {
		return parentRowMove{}, nil
	}
	survivor, err := storedHeadSpelling(ctx, tx, row.urlRepo, row.number)
	if err != nil || survivor == "" {
		return parentRowMove{done: err == nil}, err
	}
	if err := lockHeadLinkReadOf(ctx, tx, survivor, row.number); err != nil {
		return parentRowMove{}, err
	}
<<<<<<< 4ed2100ed8ec8c0fc1821a65c70630d6beea8f14
	if survivor == "" {
		if err := lockMovedItemSources(ctx, tx, row.repo, row.urlRepo, row.number); err != nil {
			return parentRowMove{}, err
		}
=======
	moves, err := dropMoveEvents(ctx, tx, r.events, row.repo, survivor, row.number)
	return parentRowMove{done: err == nil, survivor: survivor, events: moves}, err
}

func moveParentRowInTx(ctx context.Context, tx pgx.Tx, row parentRowCandidate, moved parentRowMove) error {
	if !moved.done {
		return nil
	}
	if _, err := tx.Exec(ctx, settleMoveQuery, row.repo, row.number, row.revision); err != nil {
		return err
	}
	if err := lockMovedItemSources(ctx, tx, row.repo, cmp.Or(moved.survivor, row.urlRepo), row.number); err != nil {
		return err
	}
	if moved.survivor == "" {
>>>>>>> 7d74987e09d8
		if _, err := tx.Exec(ctx, `
			update pull_request_heads set repo = $3, read_via = $1, task_base_refresh_after = null
			where repo = $1 and number = $2`,
			row.repo, row.number, row.urlRepo); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, moveCommitReadMark, row.repo, row.number, row.urlRepo); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, wakeReadinessRepairOfOpenedHead, row.urlRepo, row.number)
		return err
	}
	if err := rekeyAndDropHead(ctx, tx, row.repo, moved.survivor, row.number); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		update pull_request_heads set read_via = $3, task_base_refresh_after = null
		where repo = $1 and number = $2 and read_via is null
	`, moved.survivor, row.number, row.repo); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `select check_states_owe_pull_request($1, $2)`, moved.survivor, row.number)
	return err
}

// moveCommitReadMark keys the mark of a row whose IDs only a result's commit read gave
// (pull_request_commit_read_heads) under the repository the row moved to, so the moved row still
// gives no identity until an event of its pull request.
const moveCommitReadMark = `
	with moved as (
		delete from pull_request_commit_read_heads where repo = lower($1) and number = $2 returning number
	)
	insert into pull_request_commit_read_heads (repo, number)
	select lower($3), number from moved
	on conflict do nothing`

func lockMovedItemSources(ctx context.Context, tx pgx.Tx, from, to string, number int) error {
	if _, err := tx.Exec(ctx, `
		select public.lock_unfound_item_sources(array[$1::text, $2::text], array[$3::bigint, $3::bigint], moved.unfound_issue_keys, moved.cited_addresses)
		from public.pull_request_item_claims(regexp_replace(lower($1::text), '\.git$', ''), $3::integer) moved`, from, to, number); err != nil {
		return fmt.Errorf("lock the issues and links that it names: %w", err)
<<<<<<< 4ed2100ed8ec8c0fc1821a65c70630d6beea8f14
	}
	return nil
}

func rekeyAndDropHead(ctx context.Context, tx pgx.Tx, broker *events.Broker, dropped, survivingRepo string, number int) ([]model.Event, error) {
	if err := lockHeadLinkReadOf(ctx, tx, survivingRepo, number); err != nil {
		return nil, err
	}
	moved, err := dropMoveEvents(ctx, tx, broker, dropped, survivingRepo, number)
	if err != nil {
		return nil, err
	}
	if err := lockMovedItemSources(ctx, tx, dropped, survivingRepo, number); err != nil {
		return nil, err
=======
>>>>>>> 7d74987e09d8
	}
	if err := lockHeadNumber(ctx, tx, to, number); err != nil {
		return fmt.Errorf("lock its number: %w", err)
	}
	return nil
}

func rekeyAndDropHead(ctx context.Context, tx pgx.Tx, dropped, survivingRepo string, number int) error {
	if _, err := tx.Exec(ctx, `select check_states_rekey_former_heads($1, $2, $3)`, dropped, survivingRepo, number); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		with dropped as (
			delete from pull_request_heads where repo = $1 and number = $3 returning unread_marks
		)
		update pull_request_heads kept set checked_at = null, unread_marks = dropped.unread_marks
		from dropped where kept.repo = $2 and kept.number = $3 and dropped.unread_marks > kept.unread_marks`,
		dropped, survivingRepo, number); err != nil {
		return err
	}
	// The kept row's IDs are its own, so only its own mark says whether they came from a commit
	// read: the dropped row's mark goes with the row.
	_, err := tx.Exec(ctx, endCommitReadMark, dropped, number)
	return err
}

func dropMoveEvents(ctx context.Context, tx pgx.Tx, broker *events.Broker, dropped, survivingRepo string, number int) ([]model.Event, error) {
	rows, err := tx.Query(ctx, `
		select issue_key from pull_request_heads
		where number = $1 and repo in ($2, $3)
		order by repo collate "C"`, number, dropped, survivingRepo)
	if err != nil {
		return nil, err
	}
	credited, err := pgx.CollectRows(rows, pgx.RowTo[*string])
	if err != nil {
		return nil, err
	}
	if err := store.LockOwners(ctx, tx, issueOwners(credited...)...); err != nil {
		return nil, err
	}
	type headRow struct {
		issue       *string
		source, url string
	}
	found := map[string]headRow{}
	var again []*string
	if err := store.ReadLockedRows(ctx, tx, func(row pgx.CollectableRow) error {
		var repo string
		var head headRow
		err := row.Scan(&repo, &head.issue, &head.source, &head.url)
		found[repo] = head
		again = append(again, head.issue)
		return err
	}, `
		select repo, issue_key, attribution_source, url from pull_request_heads
		where number = $1 and repo in ($2, $3)
		order by repo collate "C"
		for no key update`, number, dropped, survivingRepo); err != nil {
		return nil, err
	}
	if !slices.EqualFunc(credited, again, sameText) {
		return nil, headIssueChanged(survivingRepo, number)
	}
	left, leftFound := found[dropped]
	kept, keptFound := found[survivingRepo]
	if broker == nil || !leftFound || !keptFound || sameText(left.issue, kept.issue) {
		return nil, nil
	}
	moved := attributionMoveEvents(survivingRepo, number, kept.url, left.issue, kept.issue, kept.source,
		"the head row stored as "+dropped+" was dropped for the one stored as "+survivingRepo)
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		for i, event := range moved {
			if err := broker.QueueAppend(batch, event, func(written model.Event) { moved[i] = written }); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return moved, nil
}
