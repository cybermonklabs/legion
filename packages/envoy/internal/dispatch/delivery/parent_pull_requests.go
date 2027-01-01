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

const oweParentStatesQuery = `select check_states_owe_pull_request(repo, number) from pull_request_heads
	where read_via is not null and state = 'open'`

func (r *Reconcile) oweParentStates(ctx context.Context) error {
	if _, err := r.pool.Exec(ctx, oweParentStatesQuery); err != nil {
		return fmt.Errorf("owe the check states of the parent pull requests read through a fork: %w", err)
	}
	return nil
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
	rows, err := pool.Query(ctx, dueParentPullRequestsQuery, now.Add(-period), limit, AttributionGitHubReadRule, now)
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

// owedMovesQuery lists each owed move. A move owed again (owed_again, oweMovesAgain) is not live:
// its check uses stored evidence alone and asks GitHub nothing.
const owedMovesQuery = `
	select o.repo, o.number, o.revision, not o.owed_again, target.repo,
		coalesce(s.repo, h.repo, ''), coalesce(s.xmin::text, h.xmin::text, '')
	from pull_request_moves_owed o
	left join pull_request_heads h on h.repo = o.repo and h.number = o.number
	cross join lateral (select pull_request_heads_moves_to(h.repo, h.number, h.url, h.read_via) as repo) target
	left join pull_request_heads s on lower(s.repo) = lower(target.repo) and s.number = o.number
	order by o.repo, o.number`

// settleMoveQuery ends the debts of a move up to the revision its check saw. Each delete of an owed
// move this build makes goes through it, which leaves the receipt of oweMovesAgain
// (pull_request_moves_owed_gone).
const settleMoveQuery = `select pull_request_move_settle($1, $2, $3)`

// movesOwedAgainPass is the pass of release_pass_receipts whose row records that the moves pass owed
// the move of each eligible row again (oweMovesAgain), and by which build. A delete of an owed move
// that this build's settle did not make takes it away (pull_request_moves_owed_gone).
const movesOwedAgainPass = "parent-pull-request-moves-owed-again"

// oweMovesAgainQuery writes the pass's receipt and owes again, with owed_again set, the move of each
// row pull_request_heads_moves_to names that no debt holds, in one statement. A process of the same
// build that runs it at once waits for the first's receipt and owes nothing.
const oweMovesAgainQuery = `
	with receipt as (
		insert into release_pass_receipts (pass, build) values ($1, $2)
		on conflict do nothing
		returning 1
	)
	insert into pull_request_moves_owed (repo, number, owed_again)
	select h.repo, h.number, true from receipt, pull_request_heads h
	where pull_request_heads_moves_to(h.repo, h.number, h.url, h.read_via) is not null
	on conflict (repo, number) do nothing`

type parentRowCandidate struct {
	repo, urlRepo, observedRepo, observedVersion string
	number                                       int
	revision                                     int64
	// live is false for a move owed again (owed_again), which the pass checks from stored
	// evidence alone, with no GitHub request.
	live bool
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
	if err := r.oweMovesAgain(ctx); err != nil {
		return 0, true, err
	}
	rows, err := r.pool.Query(ctx, owedMovesQuery)
	if err != nil {
		return 0, true, fmt.Errorf("list the rows owed a check of their move: %w", err)
	}
	owed, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (parentRowCandidate, error) {
		var candidate parentRowCandidate
		var urlRepo *string
		err := row.Scan(&candidate.repo, &candidate.number, &candidate.revision, &candidate.live, &urlRepo,
			&candidate.observedRepo, &candidate.observedVersion)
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
		fromStored := !row.live
		if row.live {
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
			fromStored = installed
		}
		var payload pullRequestPayload
		if !fromStored {
			parent, observed, err := r.guardParentRow(ctx, row, forkParents)
			if err != nil {
				return moved, true, err
			}
			if !parent {
				continue
			}
			payload = observed
		}
		done, err := r.moveParentRow(ctx, row, fromStored, payload)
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

// oweMovesAgain owes again, once, the move of each eligible row (oweMovesAgainIn). The build before
// deletes owed moves that this build still makes, and once every live process serves this build no
// process of it is left to delete them again. After a rollback it deletes them again, which takes
// the receipt away (pull_request_moves_owed_gone), and the next uniform pass owes them again.
func (r *Reconcile) oweMovesAgain(ctx context.Context) error {
	var done bool
	if err := r.pool.QueryRow(ctx, `select exists (select from release_pass_receipts where pass = $1)`, movesOwedAgainPass).Scan(&done); err != nil {
		return fmt.Errorf("read whether the moves of the parent pull requests were owed again: %w", err)
	}
	if done {
		return nil
	}
	tx, err := duty.BeginFenced(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("open the owing again of the moves of the parent pull requests: %w", err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	owed, err := oweMovesAgainIn(ctx, tx, r.buildCommit)
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the moves of the parent pull requests owed again: %w", err)
	}
	r.logger().Info("dispatch delivery: the parent pull requests move owes its rows again", "rows", owed, "build", r.buildCommit)
	return nil
}

// oweMovesAgainIn runs oweMovesAgainQuery in tx, after it locks pull_request_moves_owed in share row
// exclusive mode: the lock waits for each open transaction that wrote the table, and each write
// after it waits for tx to end. So a delete of an owed move by the build before either commits
// before the query reads the debts, which owes that move again, or runs after tx commits, when its
// trigger (pull_request_moves_owed_gone) sees the receipt and takes it away, and the next uniform
// pass owes the move again. Without the lock, a delete that commits while the query runs removes
// a debt the query kept, and its trigger misses the receipt that tx has not committed yet.
func oweMovesAgainIn(ctx context.Context, tx pgx.Tx, build string) (int64, error) {
	if err := store.ExecLockWait(ctx, tx, `lock table pull_request_moves_owed in share row exclusive mode`); err != nil {
		return 0, fmt.Errorf("lock the owed moves of the parent pull requests: %w", err)
	}
	owed, err := tx.Exec(ctx, oweMovesAgainQuery, movesOwedAgainPass, build)
	if err != nil {
		return 0, fmt.Errorf("owe the moves of the parent pull requests again: %w", err)
	}
	return owed.RowsAffected(), nil
}

func (r *Reconcile) settleMove(ctx context.Context, row parentRowCandidate) {
	if _, err := r.pool.Exec(ctx, settleMoveQuery, row.repo, row.number, row.revision); err != nil {
		r.logger().Warn("dispatch delivery: settle the check of a row's move", "repo", row.repo, "number", row.number, "error", err)
		githubreads.NoteFailuref(ctx, "settle the check of the move of %s#%d: %w", row.repo, row.number, err)
	}
}

func (r *Reconcile) guardParentRow(ctx context.Context, row parentRowCandidate, forkParents map[string]string) (bool, pullRequestPayload, error) {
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
	var payload pullRequestPayload
	if err == nil {
		payload, err = fetchPullRequestPayload(ctx, r.clock, r.github, forkToken, urlOwner, urlName, row.number)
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

func moveIdentity(oldKey, urlRepo string, payload pullRequestPayload, stored storedHead) identityOut {
	in := payloadIdentity(oldKey, stored, payload)
	in.pullRepo = urlRepo
	return observedHeadIdentity(in)
}

func storedMoveIdentity(fork string, source, parent storedHead) (identityOut, bool) {
	if source.pullID <= 0 || source.pullID != parent.pullID || source.id <= 0 ||
		source.refusedID != 0 || parent.refusedID != 0 || parent.id > 0 && parent.id != source.id {
		return identityOut{}, false
	}
	if source.name != "" {
		fork = source.name
	}
	if parent.name != "" {
		if parent.id <= 0 && !strings.EqualFold(parent.name, fork) {
			return identityOut{}, false
		}
		fork = parent.name
	}
	return identityOut{answer: identitySame, fork: true, writeName: fork, writeID: source.id}, true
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

func (r *Reconcile) moveParentRow(ctx context.Context, row parentRowCandidate, fromStored bool, payload pullRequestPayload) (bool, error) {
	var moved parentRowMove
	if err := r.pool.InBackground(ctx, store.BackgroundStep{
		Name: "parent-pull-request-move", Subject: store.PullRequestHeadLockArg(row.urlRepo, row.number),
		Options: pgx.TxOptions{IsoLevel: pgx.ReadCommitted},
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) (err error) {
			if err := duty.CheckFence(ctx, tx); err != nil {
				return err
			}
			moved, err = r.moveParentRowInTx(ctx, tx, row, fromStored, payload)
			return err
		},
		Work: func(ctx context.Context, tx pgx.Tx) error {
			return RequestScopedCIWholeReads(ctx, tx, moved.wholeReads)
		},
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
	// wholeReads are the whole CI reads the move asks for the survivor. The step's work asks them
	// (RequestScopedCIWholeReads): the request waits for the survivor's row lock, and an opening only
	// tries its locks.
	wholeReads []ScopedCIWholeRead
}

func (r *Reconcile) moveParentRowInTx(ctx context.Context, tx pgx.Tx, row parentRowCandidate, fromStored bool, payload pullRequestPayload) (parentRowMove, error) {
	repos := []string{row.repo, row.urlRepo}
	if err := LockRepositoryHeadWrites(ctx, tx, repos); err != nil {
		return parentRowMove{}, err
	}
	// An opening only tries its locks, so the two rows' locks go in main's order, through
	// lockHeadLinkReadOf.
	for _, key := range repos {
		if err := lockHeadLinkReadOf(ctx, tx, key, row.number); err != nil {
			return parentRowMove{}, err
		}
	}
	var urlRepo *string
	var sourceVersion, sourceSHA, sourceRef, sourceBase string
	var sourceWholeRead, sourceReadable bool
	err := tx.QueryRow(ctx, `select pull_request_heads_moves_to(repo, number, url, read_via), xmin::text, head_sha, head_ref, base_ref,
			ci_read_whole_sha is not distinct from head_sha, state = 'open' and ci_gave_up_sha is distinct from head_sha
		from pull_request_heads where repo = $1 and number = $2`,
		row.repo, row.number).Scan(&urlRepo, &sourceVersion, &sourceSHA, &sourceRef, &sourceBase, &sourceWholeRead, &sourceReadable)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return parentRowMove{}, err
	}
	if urlRepo == nil || !strings.EqualFold(*urlRepo, row.urlRepo) {
		return parentRowMove{}, nil
	}
	var survivor, survivorState, survivorVersion, survivorSHA, survivorRef, survivorBase string
	err = tx.QueryRow(ctx, `select repo, state, xmin::text, head_sha, head_ref, base_ref
		from pull_request_heads where lower(repo) = lower($1) and number = $2`,
		row.urlRepo, row.number).Scan(&survivor, &survivorState, &survivorVersion, &survivorSHA, &survivorRef, &survivorBase)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return parentRowMove{}, err
	}
	destination, storedRepo, version := row.urlRepo, row.repo, sourceVersion
	if survivor != "" {
		destination, storedRepo, version = survivor, survivor, survivorVersion
	}
	keptIssue, locked, _, err := headIssueBefore(ctx, tx, storedRepo, row.number)
	if err != nil {
		return parentRowMove{}, err
	}
	var droppedIssue *string
	var droppedHead storedHead
	if survivor != "" {
		droppedIssue, droppedHead, _, err = headIssueBefore(ctx, tx, row.repo, row.number)
		if err != nil {
			return parentRowMove{}, err
		}
	}
	// The guard read is the pull request the url names now. Where the survivor holds no id of its
	// own, the dropped fork row's id still tells a replacement from the original.
	keepStored := !fromStored && (differentPullRequestIDs(payload.ID, locked.pullID) ||
		differentPullRequestIDs(payload.ID, droppedHead.pullID) ||
		row.observedVersion != "" && (row.observedRepo != storedRepo || row.observedVersion != version))
	out := identityOut{refusedID: locked.refusedID}
	if fromStored {
		var verified bool
		out, verified = storedMoveIdentity(row.repo, droppedHead, locked)
		if !verified {
			if !row.live {
				return parentRowMove{}, nil
			}
			// InBackground commits the settle: the move is checked, and no move follows.
			if _, err := tx.Exec(ctx, settleMoveQuery, row.repo, row.number, row.revision); err != nil {
				return parentRowMove{}, err
			}
			return parentRowMove{}, nil
		}
	} else if !keepStored {
		out = moveIdentity(row.repo, row.urlRepo, payload, locked)
	}
	if _, err := tx.Exec(ctx, settleMoveQuery, row.repo, row.number, row.revision); err != nil {
		return parentRowMove{}, err
	}
	readVia := row.repo
	if fromStored {
		readVia = ""
	}
	var moves []model.Event
	var wholeReads []ScopedCIWholeRead
	if !keepStored && (out.refusedID > 0 || out.refusedID != locked.refusedID) {
		moves, err = writeHeadRepositoryRefusal(ctx, tx, r.events, storedRepo,
			PullRequestKey{Repo: destination, Number: row.number}, payload.HTMLURL, out.refusedID, keptIssue, droppedIssue)
		if err != nil {
			return parentRowMove{}, err
		}
	}
	if survivor == "" {
		if _, err := tx.Exec(ctx, `
			update pull_request_heads set repo = $3, read_via = nullif($4, ''),
				head_repo = coalesce(nullif($5, ''), head_repo),
				head_repo_id = case when $5 <> '' then nullif($6::bigint, 0) else head_repo_id end,
				task_base_refresh_after = case when $4 <> '' then null else task_base_refresh_after end
			where repo = $1 and number = $2`,
			row.repo, row.number, row.urlRepo, readVia, out.writeName, out.writeID); err != nil {
			return parentRowMove{}, err
		}
		if _, err := tx.Exec(ctx, moveCommitReadMark, row.repo, row.number, row.urlRepo); err != nil {
			return parentRowMove{}, err
		}
	} else {
		sameHead := sourceSHA == survivorSHA && sourceRef == survivorRef && sourceBase == survivorBase
		restoreCredit := !keepStored && out.refusedID == 0 && keptIssue == nil && droppedIssue != nil &&
			(!fromStored || sameHead)
		broker := r.events
		var preservedIssue *string
		if out.refusedID > 0 {
			broker = nil
		} else if restoreCredit && (survivorState == "open" || survivorState == "merged") && out.answer == identitySame && out.writeID > 0 &&
			!differentPullRequestIDs(payload.ID, droppedHead.pullID) && !differentPullRequestIDs(payload.ID, locked.pullID) {
			canRestore, _, err := RepositoryIDHeld(ctx, tx, *droppedIssue, out.writeID)
			if err != nil {
				return parentRowMove{}, err
			}
			if canRestore {
				preservedIssue = droppedIssue
				broker = nil
			}
		}
		dropped, err := rekeyAndDropHead(ctx, tx, broker, row.repo, survivor, row.number, fromStored)
		if err != nil {
			return parentRowMove{}, err
		}
		moves = append(moves, dropped...)
		if _, err := tx.Exec(ctx, `
			update pull_request_heads set read_via = case when read_via is null then nullif($3, '') else read_via end,
				head_repo = coalesce(nullif($4, ''), head_repo),
				head_repo_id = case when $4 <> '' then nullif($5::bigint, 0) else head_repo_id end,
				issue_key = coalesce($6::text, issue_key),
				attribution_source = case when $6::text is not null then $7::text else attribution_source end,
				task_base_refresh_after = case when read_via is null and $3 <> '' then null else task_base_refresh_after end
			where repo = $1 and number = $2
		`, survivor, row.number, readVia, out.writeName, out.writeID, preservedIssue, droppedHead.source); err != nil {
			return parentRowMove{}, err
		}
		// Main moved no row of an installed parent (fromStored: installed now, or owed again, a row whose
		// move main settled without moving it): it kept the fork's row beside the parent's, with the fork's own
		// whole read, so the survivor keeps the fork in its CI repair and asks the whole read the
		// fork's row had standing. Main's CI reconcile read that kept row only while it was open and not
		// given up at its head (sourceReadable), and a give-up stands for the head, so a closed or given-up
		// fork row moves no repair and no read. Main's move of a row of a parent that is not installed dropped the
		// fork's row, with any whole read standing on it, and read the survivor through the fork
		// (read_via): once read_via cleared, main's row read only its own repository, so this survivor
		// keeps no CI repair of the fork and asks no read of it.
		if fromStored && sourceReadable && sameHead && !keepStored && out.answer == identitySame && strings.EqualFold(out.writeName, row.repo) &&
			locked.pullID > 0 && locked.pullID == droppedHead.pullID {
			if _, err := tx.Exec(ctx, storedCIForkRepair, survivor, row.number, row.repo, survivorSHA, locked.pullID, false); err != nil {
				return parentRowMove{}, err
			}
			if sourceWholeRead {
				wholeReads = append(wholeReads, ScopedCIWholeRead{
					CIWholeRead: CIWholeRead{Repo: survivor, Number: row.number, SHA: survivorSHA},
					RecordRepo:  row.repo,
				})
			}
		}
		if _, err := tx.Exec(ctx, `select check_states_owe_pull_request($1, $2)`, survivor, row.number); err != nil {
			return parentRowMove{}, err
		}
	}
	if !keepStored && out.refusedID > 0 {
		if _, err := tx.Exec(ctx, followHeadIssue, destination, row.number, nil); err != nil {
			return parentRowMove{}, err
		}
	}
	return parentRowMove{done: true, survivor: survivor, events: moves, wholeReads: wholeReads}, nil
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

func rekeyAndDropHead(ctx context.Context, tx pgx.Tx, broker *events.Broker, dropped, survivingRepo string, number int, requireUnread bool) ([]model.Event, error) {
	var moved []model.Event
	if broker != nil {
		var err error
		if moved, err = dropMoveEvents(ctx, tx, broker, dropped, survivingRepo, number); err != nil {
			return nil, err
		}
	}
	if _, err := tx.Exec(ctx, `select check_states_rekey_former_heads($1, $2, $3)`, dropped, survivingRepo, number); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `
		with dropped as (
			delete from pull_request_heads where repo = $1 and number = $3 returning unread_marks, checked_at
		)
		update pull_request_heads kept set checked_at = null, unread_marks = dropped.unread_marks
		from dropped where kept.repo = $2 and kept.number = $3 and dropped.unread_marks > kept.unread_marks
			and (not $4::boolean or dropped.checked_at is null)`,
		dropped, survivingRepo, number, requireUnread); err != nil {
		return nil, err
	}
	// The kept row's IDs are its own, so only its own mark says whether they came from a commit
	// read: the dropped row's mark goes with the row.
	if _, err := tx.Exec(ctx, endCommitReadMark, dropped, number); err != nil {
		return nil, err
	}
	return moved, nil
}

func dropMoveEvents(ctx context.Context, tx pgx.Tx, broker *events.Broker, dropped, survivingRepo string, number int) ([]model.Event, error) {
	type headRow struct {
		issue       *string
		source, url string
	}
	found := map[string]headRow{}
	if err := store.ReadLockedRows(ctx, tx, func(row pgx.CollectableRow) error {
		var repo string
		var head headRow
		err := row.Scan(&repo, &head.issue, &head.source, &head.url)
		found[repo] = head
		return err
	}, `
		select repo, issue_key, attribution_source, url from pull_request_heads
		where number = $1 and repo in ($2, $3)
		order by repo collate "C"
		for no key update`, number, dropped, survivingRepo); err != nil {
		return nil, err
	}
	left, leftFound := found[dropped]
	kept, keptFound := found[survivingRepo]
	if !leftFound || !keptFound || sameText(left.issue, kept.issue) {
		return nil, nil
	}
	moved := attributionMoveEvents(survivingRepo, number, kept.url, left.issue, kept.issue, kept.source,
		"the head row stored as "+dropped+" was dropped for the one stored as "+survivingRepo)
	if err := broker.LockOwners(ctx, tx, moved...); err != nil {
		return nil, err
	}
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
