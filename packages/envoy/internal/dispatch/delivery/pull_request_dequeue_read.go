package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	dequeueReadInterval = 30 * time.Second
	dequeueReadAttempts = 5
)

const (
	dequeueWake    = "wake"
	dequeueSkip    = "skip"
	dequeueObserve = "observe"
)

type dequeueReadPending struct {
	until time.Time
}

func (e *dequeueReadPending) Error() string {
	return "a fresh pull request read is due for the dequeue"
}

type dequeueRead struct {
	attempt  int
	next     time.Time
	decision string
	answer   []byte
}

func (w pullRequestWriter) verifyDequeue(ctx context.Context, head PullRequestHead) error {
	guid := deliveryIDOf(ctx)
	written, err := effectClaimed(ctx, w.pool, effectPullRequestHead)
	if err != nil {
		return markHeadNotStored(err)
	}
	if written {
		return nil
	}
	issue, err := authorizedDequeuedIssue(ctx, w.pool, head)
	if err != nil {
		return markHeadNotStored(err)
	}
	if issue == "" {
		return w.dismissDequeue(ctx)
	}

	now := w.deadlines.Now()
	reserved, err := w.reserveDequeueRead(ctx, guid, now)
	if err != nil {
		return markHeadNotStored(err)
	}
	var checkpoint dequeueRead
	if reserved != 0 {
		checkpoint, err = w.readDequeuedPull(ctx, head, dequeueRead{attempt: reserved})
		if err != nil {
			return err
		}
	} else {
		err := w.pool.QueryRow(ctx, `select attempts, next_read_at, coalesce(decision, ''), pull
			from delivery_pull_dequeue_reads where delivery_id = $1`, guid).
			Scan(&checkpoint.attempt, &checkpoint.next, &checkpoint.decision, &checkpoint.answer)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return markHeadNotStored(err)
		}
	}
	if checkpoint.decision == "" {
		if now.Before(checkpoint.next) || checkpoint.attempt < dequeueReadAttempts {
			return &dequeueReadPending{until: checkpoint.next}
		}
		// The last reader can stop after reserving the final read and before saving its answer.
		checkpoint.decision = dequeueWake
	}
	return w.applyDequeuedPull(ctx, head, checkpoint)
}

func (w pullRequestWriter) reserveDequeueRead(ctx context.Context, guid string, now time.Time) (int, error) {
	tx, err := duty.BeginFenced(store.WithoutBeforeCommit(ctx), w.pool, pgx.TxOptions{})
	if err != nil {
		return 0, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	var attempt int
	err = tx.QueryRow(ctx, `
		insert into delivery_pull_dequeue_reads (delivery_id, attempts, next_read_at)
		select $1, 1, $3 where not exists (
			select from applied_deliveries where delivery_id = $1 and effect = $5)
		on conflict (delivery_id) do update set
			attempts = delivery_pull_dequeue_reads.attempts + 1, next_read_at = excluded.next_read_at
		where delivery_pull_dequeue_reads.decision is null and delivery_pull_dequeue_reads.attempts < $4
		  and delivery_pull_dequeue_reads.next_read_at <= $2
		returning attempts`, guid, now, now.Add(dequeueReadInterval), dequeueReadAttempts, effectPullRequestHead).Scan(&attempt)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return attempt, tx.Commit(ctx)
}

func (w pullRequestWriter) readDequeuedPull(ctx context.Context, head PullRequestHead, checkpoint dequeueRead) (dequeueRead, error) {
	readCtx, cancel := w.deadlines.WithTimeout(ctx, dequeueReadInterval)
	pull, err := w.fetchDequeuedPull(readCtx, head)
	cancel()
	if ctx.Err() != nil {
		return checkpoint, markHeadNotStored(ctx.Err())
	}
	checkpoint.next = w.deadlines.Now().Add(dequeueReadInterval)
	switch {
	case err != nil:
		if checkpoint.attempt == dequeueReadAttempts {
			checkpoint.decision = dequeueWake
		}
		w.log.Warn("dispatch delivery: GitHub did not establish a dequeued pull's state",
			"delivery_guid", deliveryIDOf(ctx), "repo", head.Repo, "number", head.Number,
			"attempt", checkpoint.attempt, "error", githubapp.ShownErr(err))
	case pull.Number != head.Number || pull.Base.Repo.ID != head.PullRepositoryID || pull.ID != head.PullRequestID ||
		!strings.EqualFold(pull.Base.Repo.FullName, head.Repo):
		checkpoint.decision = dequeueSkip
	case pull.State == "open" && !pull.Merged && pull.MergedAt == nil && pull.Head.SHA == head.HeadSHA:
		checkpoint.decision = dequeueWake
	default:
		checkpoint.decision = dequeueObserve
		checkpoint.answer, err = json.Marshal(pull)
		if err != nil {
			return checkpoint, markHeadNotStored(err)
		}
	}
	stored, err := changeDequeueRead(ctx, w.pool, `update delivery_pull_dequeue_reads
		set next_read_at = $3, decision = nullif($4, ''), pull = $5
		where delivery_id = $1 and attempts = $2 and decision is null`,
		deliveryIDOf(ctx), checkpoint.attempt, checkpoint.next, checkpoint.decision, checkpoint.answer)
	if err != nil {
		return checkpoint, markHeadNotStored(err)
	}
	if !stored {
		return checkpoint, &dequeueReadPending{until: checkpoint.next}
	}
	return checkpoint, nil
}

func changeDequeueRead(ctx context.Context, pool *store.Pool, statement string, args ...any) (bool, error) {
	// Checkpoint writes commit independently of the head receipt and its event batch.
	tx, err := duty.BeginFenced(store.WithoutBeforeCommit(ctx), pool, pgx.TxOptions{})
	if err != nil {
		return false, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	result, err := tx.Exec(ctx, statement, args...)
	if err != nil {
		return false, err
	}
	return result.RowsAffected() != 0, tx.Commit(ctx)
}

func (w pullRequestWriter) fetchDequeuedPull(ctx context.Context, head PullRequestHead) (pullRequestPayload, error) {
	var pull pullRequestPayload
	owner, repo, err := refs.SplitGitHubRepo(head.Repo)
	if err != nil {
		return pull, err
	}
	token, err := w.github.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return pull, err
	}
	path := fmt.Sprintf("/repos/%s/%s/pulls/%d", url.PathEscape(owner), url.PathEscape(repo), head.Number)
	body, status, headers, err := w.github.Read(githubapp.Unconditional(ctx), token, path)
	if err != nil {
		return pull, err
	}
	if err := githubapp.CheckRepositoryResponse(status, headers, body, head.Repo, path); err != nil {
		return pull, err
	}
	if err := json.Unmarshal(body, &pull); err != nil {
		return pull, fmt.Errorf("decode current pull: %w", err)
	}
	if pull.Number <= 0 || pull.Base.Repo.ID <= 0 || pull.ID <= 0 || pull.Base.Repo.FullName == "" ||
		!commitid.Valid(pull.Head.SHA) || commitid.Zero(pull.Head.SHA) ||
		(pull.State != "open" && pull.State != "closed" && !pull.Merged && pull.MergedAt == nil) {
		return pull, errors.New("GitHub did not identify the current pull and its state")
	}
	return pull, nil
}

func (w pullRequestWriter) applyDequeuedPull(ctx context.Context, queued PullRequestHead, checkpoint dequeueRead) error {
	switch checkpoint.decision {
	case dequeueWake:
		queued.dequeueOnly = true
		return UpsertPullRequestHead(ctx, w.pool, w.events, queued)
	case dequeueSkip:
		return w.dismissDequeue(ctx)
	case dequeueObserve:
		var pull pullRequestPayload
		if err := json.Unmarshal(checkpoint.answer, &pull); err != nil {
			return markHeadNotStored(err)
		}
		return w.storeDequeuedPull(ctx, queued.Repo, pull)
	default:
		return markHeadNotStored(fmt.Errorf("unknown dequeue read decision %q", checkpoint.decision))
	}
}

func (w pullRequestWriter) storeDequeuedPull(ctx context.Context, repository string, pull pullRequestPayload) error {
	facts := heldFacts(repository, repository, pull)
	keys, err := storedCommitKeys(ctx, w.pool, repository, pull.Number, pull.Head.SHA, pull.Base.Ref)
	if err != nil {
		return markHeadNotStored(err)
	}
	facts.commits = keys
	headRepo := heldHeadRepository(pull, repository, repository)
	attributed, err := w.attributor.headAttribution(ctx, w.log, w.pool, facts, headRepo)
	if err != nil {
		return markHeadNotStored(err)
	}
	var checkedAt *time.Time
	if !attributed.commitMessagesCanDecide() || keys != nil {
		checkedAt = new(w.deadlines.Now())
	} else {
		attributed.complete = false
	}
	head := headRow(repository, "", pull, attributed, checkedAt)
	if attributed.complete {
		head.attributionCheck = &headAttributionCheck{attributor: w.attributor, facts: facts, headRepo: headRepo}
	}
	return UpsertPullRequestHead(ctx, w.pool, w.events, head)
}

func (w pullRequestWriter) dismissDequeue(ctx context.Context) error {
	err := appliedInTx(ctx, w.pool, effectPullRequestHead, func(dbWriter) error { return nil })
	if err != nil {
		return markHeadNotStored(err)
	}
	return nil
}
