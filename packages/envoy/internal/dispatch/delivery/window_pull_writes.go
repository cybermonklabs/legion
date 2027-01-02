package delivery

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (r *WindowReconcile) writePull(ctx context.Context, repo windowRepo, p windowGitHubPull, open bool, started time.Time) (wrote bool, err error) {
	tx, err := duty.BeginFenced(ctx, r.pool, pgx.TxOptions{})
	if err != nil {
		return false, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if err := lockWindowHead(ctx, tx, repo.full, p.Number); err != nil {
		return false, err
	}
	inserted, err := tx.Exec(ctx, windowFactsInsert, repo.full, p.Number, p.Head)
	if err != nil {
		return false, err
	}
	var older, queueBaseChanged, headApart, factsHeadChanged bool
	if err := tx.QueryRow(ctx, `
		select updated_at < $3,
			(queued or queue_request is not null) and stack_base <> '' and stack_base <> $4,
			not exists (select from pull_request_heads h
				where lower(h.repo) = lower($1) and h.number = $2 and h.state = 'open' and h.head_sha = $5),
			head_sha <> $5
		from pull_request_window_facts where repo = $1 and number = $2 for update`,
		repo.full, p.Number, started, p.BaseRef, p.Head).Scan(&older, &queueBaseChanged, &headApart, &factsHeadChanged); err != nil {
		return false, err
	}
	if !older && inserted.RowsAffected() == 0 {
		return false, tx.Commit(ctx)
	}
	var number *int
	var trunk *string
	if p.Stack != nil {
		number, trunk = &p.Stack.Number, &p.Stack.BaseRef
	}
	keepStack := !open || p.StackUnread
	refreshQueue := queueBaseChanged && open && p.BaseRef != ""
	add, clear := windowNames(), windowNames()
	if !open || !headApart {
		clear = append(clear, mergewindow.UnreadState)
	}
	if open && p.StackUnread {
		add = append(add, mergewindow.UnreadStack)
	} else if open {
		clear = append(clear, mergewindow.UnreadStack)
	}
	causes := map[string]string{}
	for _, fact := range add {
		if cause := p.Causes[fact]; cause != "" {
			causes[fact] = windowStoredCause(cause)
		}
	}
	decision := windowReviewDecision(p.ReviewDecision)
	if decision == "" {
		decision = "NONE"
	}
	var closedSeen *string
	if !open {
		closedSeen = &p.Head
	}
	if _, err := tx.Exec(ctx, `
		update pull_request_heads set closed_seen_head_sha = $3
		where lower(repo) = lower($1) and number = $2 and closed_seen_head_sha is distinct from $3`,
		repo.full, p.Number, closedSeen); err != nil {
		return false, err
	}
	resetCounts := ""
	if factsHeadChanged {
		resetCounts = "changed_files = null, additions = null, deletions = null,"
	}
	if _, err := tx.Exec(ctx, `
		with stamp as materialized (select clock_timestamp() as written_at)
		update pull_request_window_facts
		set head_sha = $3, draft = $4, updated_at = stamp.written_at,
			event_at = greatest(event_at, $5), `+resetCounts+`
			stack_head = case when $6 then stack_head else $3 end,
			stack_base = case when $6 then stack_base else $7 end,
			stack_number = case when $6 then stack_number else $8 end,
			stack_base_ref = case when $6 then stack_base_ref else $9 end,
			queue_request = case when $12 then nextval('merge_window_queue_requests') else queue_request end,
			review_decision = case when $13 then $15 else review_decision end,
			review_decision_head = case when $13 then $3 else review_decision_head end,
			labels = coalesce($16::text[], labels),
			`+unreadSet("$10", "$11", "$14")+`
		from stamp where repo = $1 and number = $2`,
		repo.full, p.Number, p.Head, p.Draft, p.UpdatedAt, keepStack, p.BaseRef, number, trunk, add, clear, refreshQueue, open,
		causes, decision, p.Labels.names()); err != nil {
		return false, err
	}
	if err := writeWindowMergeableRead(ctx, tx, repo.full, p.Number, p.Head, p.BaseRef, p.Mergeable, started); err != nil {
		return false, err
	}
	if refreshQueue {
		if _, err := tx.Exec(ctx, `select pg_notify($1, '')`, MergeWindowRefreshChannel); err != nil {
			return false, err
		}
	}
	return true, tx.Commit(ctx)
}

const windowFactsInsert = `insert into pull_request_window_facts (repo, number, head_sha) values ($1, $2, $3) on conflict do nothing`

const windowHeadLock = `select from pull_request_heads where lower(repo) = lower($1) and number = $2 for no key update`

func lockWindowHead(ctx context.Context, tx pgx.Tx, repo string, number int) error {
	if tag, err := store.ExecLockWaitTag(ctx, tx, windowHeadLock, repo, number); err != nil || tag.RowsAffected() > 0 {
		return err
	}
	if err := LockPullRequestHead(ctx, tx, repo, number); err != nil {
		return err
	}
	return store.ExecLockWait(ctx, tx, windowHeadLock, repo, number)
}

const windowFactsLock = `select from pull_request_window_facts where repo = $1 and number = $2 for update`

func lockWindowFacts(ctx context.Context, tx pgx.Tx, repo string, number int) error {
	return store.ExecLockWait(ctx, tx, windowFactsLock, repo, number)
}

func (r *WindowReconcile) markUnread(ctx context.Context, repo windowRepo, number int, started time.Time, cause string, entries ...string) (bool, error) {
	tx, err := duty.BeginFenced(ctx, r.pool, pgx.TxOptions{})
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
	}
	if err != nil {
		return false, err
	}
	return older, tx.Commit(ctx)
}
