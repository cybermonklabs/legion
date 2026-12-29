package cancel

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var eventColumnNames = []string{
	"id", "delivery_key", "source_guid", "repo", "workflow", "action",
	"head_ref", "head_sha", "base_ref", "base_sha", "reason",
	"issued_at", "received_at", "next_due_at",
	"first_snapshot_at", "first_branch_sha", "first_base_sha",
	"second_snapshot_at", "second_branch_sha", "second_base_sha",
	"owner_token", "claim_expires_at", "request_deadline", "waiting_worker", "decided_at", "outcome",
}

var claimedColumns = "e." + strings.Join(eventColumnNames, ", e.")

func scanEvent(row pgx.Row, extra ...any) (Event, error) {
	var (
		e                                 Event
		reason, owner, waiting, outcome   *string
		claimExpires, deadline, decidedAt *time.Time
		first, second                     nullableSnapshot
	)
	dest := []any{
		&e.ID, &e.DeliveryKey, &e.GUID, &e.Repo, &e.Workflow, &e.Action,
		&e.HeadRef, &e.HeadSHA, &e.BaseRef, &e.BaseSHA, &reason,
		&e.IssuedAt, &e.ReceivedAt, &e.NextDueAt,
		&first.at, &first.branch, &first.base,
		&second.at, &second.branch, &second.base,
		&owner, &claimExpires, &deadline, &waiting, &decidedAt, &outcome,
	}
	if err := row.Scan(append(dest, extra...)...); err != nil {
		return Event{}, err
	}
	e.Reason, e.Owner, e.WaitingWorker, e.Outcome = deref(reason), deref(owner), deref(waiting), Outcome(deref(outcome))
	e.ClaimExpiresAt, e.RequestDeadline, e.DecidedAt = deref(claimExpires), deref(deadline), deref(decidedAt)
	e.First, e.Second = first.snapshot(), second.snapshot()
	return e, nil
}

type nullableSnapshot struct {
	at           *time.Time
	branch, base *string
}

func (s nullableSnapshot) snapshot() *RefSnapshot {
	if s.at == nil {
		return nil
	}
	return &RefSnapshot{At: *s.at, Branch: deref(s.branch), Base: deref(s.base)}
}

func snapshotColumns(s *RefSnapshot) (at *time.Time, branch, base *string) {
	if s == nil {
		return nil, nil, nil
	}
	return &s.At, &s.Branch, &s.Base
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

const (
	insertEvent = `
		insert into merge_group_cancel_events (delivery_key, source_guid, repo, workflow, action,
			head_ref, head_sha, base_ref, base_sha, reason, issued_at, received_at, next_due_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, nullif($10, ''), $11, $12, $12)
		on conflict (delivery_key, workflow) do nothing`
	// reopenEvent opens a failed or handed-off event again only for a later issuance of its
	// delivery (issued_at, the listener's envelope time). A repeat that carries the issuance the
	// event holds, or an earlier one, is a replay of a message already recorded: a take-over that
	// replays the stream from a floor below it, or JetStream's redelivery of the same stored
	// message. It changes nothing, so a replay spends no GitHub request on a decided event.
	reopenEvent = `
		update merge_group_cancel_events
		set issued_at = $3, received_at = $4, next_due_at = $4,
			first_snapshot_at = null, first_branch_sha = null, first_base_sha = null,
			second_snapshot_at = null, second_branch_sha = null, second_base_sha = null,
			decided_at = null, outcome = null
		where delivery_key = $1 and workflow = $2 and outcome in ('` + string(OutcomeFailed) + `', '` + string(OutcomeHandedOff) + `')
			and issued_at < $3`
)

// RecordEvent records the merge group event of delivery d for the cancel: a new delivery key and
// workflow is inserted and notified on Channel. A delivery already recorded is left as it stands
// (EventUnchanged), except a failed or handed-off event that d issues later than the event's own
// issued_at, which is opened again, due at receivedAt with no reads (EventReopened, notified).
func RecordEvent(ctx context.Context, db DB, d Delivery, receivedAt time.Time) (Recorded, error) {
	var recorded Recorded
	err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, insertEvent, d.Key, d.GUID, d.Repo, d.Workflow, d.Action,
			d.HeadRef, d.HeadSHA, d.BaseRef, d.BaseSHA, d.Reason, d.IssuedAt, receivedAt)
		if err != nil {
			return err
		}
		recorded = EventInserted
		if tag.RowsAffected() == 0 {
			if tag, err = tx.Exec(ctx, reopenEvent, d.Key, d.Workflow, d.IssuedAt, receivedAt); err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				recorded = EventUnchanged
				return nil
			}
			recorded = EventReopened
		}
		_, err = tx.Exec(ctx, `select pg_notify($1, $2)`, Channel, d.Repo)
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("record the merge group event of delivery %s for %s (%s): %w", d.GUID, d.Repo, d.Workflow, err)
	}
	return recorded, nil
}

func NextDue(ctx context.Context, db DB, worker string) (at time.Time, ok bool, err error) {
	var next *time.Time
	if err := db.QueryRow(ctx, `select min(case when owner_token is null or waiting_worker = $1 then next_due_at
			else greatest(next_due_at, claim_expires_at, request_deadline) end)
		from merge_group_cancel_events where decided_at is null`, worker).Scan(&next); err != nil {
		return time.Time{}, false, fmt.Errorf("read the next due merge group event: %w", err)
	}
	return deref(next), next != nil, nil
}

var claimEvent = `
	update merge_group_cancel_events e
	set owner_token = case when due.waiting_worker = $5 then due.owner_token else $2 end,
		claim_expires_at = $3, request_deadline = $4, waiting_worker = null
	from (
		select id, owner_token, waiting_worker from merge_group_cancel_events
		where decided_at is null and next_due_at <= $1
			and (owner_token is null or waiting_worker = $5 or (claim_expires_at <= $1 and request_deadline <= $1))
		order by next_due_at, id
		limit 1
		for update skip locked
	) due
	where e.id = due.id
	returning ` + claimedColumns + `, case when due.waiting_worker = $5 then null else due.owner_token end`

func Claim(ctx context.Context, db DB, worker string, now, claimUntil, requestDeadline time.Time) (claimed Claimed, ok bool, err error) {
	if !claimUntil.After(now) || !requestDeadline.After(now) {
		return Claimed{}, false, fmt.Errorf("claim a merge group event at %s: the claim's expiry %s and request deadline %s must both be after it",
			now.Format(time.RFC3339Nano), claimUntil.Format(time.RFC3339Nano), requestDeadline.Format(time.RFC3339Nano))
	}
	var previous *string
	claimed.Event, err = scanEvent(db.QueryRow(ctx, claimEvent, now, uuid.NewString(), claimUntil, requestDeadline, worker), &previous)
	if errors.Is(err, pgx.ErrNoRows) {
		return Claimed{}, false, nil
	}
	if err != nil {
		return Claimed{}, false, fmt.Errorf("claim a merge group event: %w", err)
	}
	claimed.PreviousOwner = deref(previous)
	return claimed, true, nil
}

func Renew(ctx context.Context, db DB, id int64, token string, now, claimUntil, requestDeadline time.Time) error {
	tag, err := db.Exec(ctx, `update merge_group_cancel_events
		set claim_expires_at = greatest(claim_expires_at, $4), request_deadline = greatest(request_deadline, $5)
		where id = $1 and owner_token = $2 and claim_expires_at > $3`, id, token, now, claimUntil, requestDeadline)
	return ownedWrite("renew the claim on merge group event", id, tag.RowsAffected(), err)
}

const persistEvent = `
	update merge_group_cancel_events
	set next_due_at = $3,
		first_snapshot_at = coalesce(first_snapshot_at, $4), first_branch_sha = coalesce(first_branch_sha, $5),
		first_base_sha = coalesce(first_base_sha, $6),
		second_snapshot_at = coalesce(second_snapshot_at, $7), second_branch_sha = coalesce(second_branch_sha, $8),
		second_base_sha = coalesce(second_base_sha, $9),
		claim_expires_at = greatest(claim_expires_at, $10), request_deadline = greatest(request_deadline, $10),
		waiting_worker = $11
	where id = $1 and owner_token = $2`

func Persist(ctx context.Context, db DB, id int64, token string, p Progress) error {
	return persistProgress(ctx, db, "persist the reads of merge group event", id, token, p, nil, nil)
}

func Wait(ctx context.Context, db DB, id int64, token, worker string, p Progress, holdUntil time.Time) error {
	return persistProgress(ctx, db, "leave waiting merge group event", id, token, p, &holdUntil, &worker)
}

func persistProgress(ctx context.Context, db DB, what string, id int64, token string, p Progress, holdUntil *time.Time, worker *string) error {
	firstAt, firstBranch, firstBase := snapshotColumns(p.First)
	secondAt, secondBranch, secondBase := snapshotColumns(p.Second)
	tag, err := db.Exec(ctx, persistEvent,
		id, token, p.NextDueAt, firstAt, firstBranch, firstBase, secondAt, secondBranch, secondBase, holdUntil, worker)
	return ownedWrite(what, id, tag.RowsAffected(), err)
}

func Decide(ctx context.Context, db DB, id int64, token string, decidedAt time.Time, outcome Outcome) error {
	if !outcome.valid() {
		return fmt.Errorf("decide merge group event %d: %q is no outcome", id, outcome)
	}
	tag, err := db.Exec(ctx, `update merge_group_cancel_events
		set decided_at = $3, outcome = $4, owner_token = null, claim_expires_at = null, request_deadline = null,
			waiting_worker = null
		where id = $1 and owner_token = $2`, id, token, decidedAt, outcome)
	return ownedWrite("decide merge group event", id, tag.RowsAffected(), err)
}

const release = `
	with released as (
		update merge_group_cancel_events
		set owner_token = null, claim_expires_at = null, request_deadline = null, waiting_worker = null
		where id = $1 and owner_token = $2
		returning repo
	)
	select pg_notify($3, repo) from released`

func Release(ctx context.Context, db DB, id int64, token string) error {
	tag, err := db.Exec(ctx, release, id, token, Channel)
	return ownedWrite("release merge group event", id, tag.RowsAffected(), err)
}

const releaseWaiting = `
	with released as (
		update merge_group_cancel_events
		set owner_token = null, claim_expires_at = null, request_deadline = null, waiting_worker = null
		where waiting_worker = $1
		returning repo
	)
	select pg_notify($2, repo) from released`

func ReleaseWaiting(ctx context.Context, db DB, worker string) (int64, error) {
	tag, err := db.Exec(ctx, releaseWaiting, worker, Channel)
	if err != nil {
		return 0, fmt.Errorf("release the merge group events worker %s left waiting: %w", worker, err)
	}
	return tag.RowsAffected(), nil
}

func ownedWrite(what string, id int64, rows int64, err error) error {
	switch {
	case err != nil:
		return fmt.Errorf("%s %d: %w", what, id, err)
	case rows == 0:
		return fmt.Errorf("%s %d: %w", what, id, ErrNotOwner)
	}
	return nil
}

const purge = `
	with purged as (
		delete from merge_group_cancel_events e
		where e.received_at < $2
			and (e.owner_token is null or (e.claim_expires_at <= $1 and e.request_deadline <= $1))
			and not exists (select 1 from merge_group_cancel_calls c
				where c.delivery_guid = e.source_guid and c.state = 'attempting')
		returning e.id
	), calls as (
		delete from merge_group_cancel_calls c
		where c.state <> 'attempting' and greatest(c.attempted_at, c.answered_at) < $2
			and not exists (select 1 from merge_group_cancel_events e
				where e.source_guid = c.delivery_guid and e.id not in (select id from purged))
		returning 1
	), runs as (
		delete from merge_group_cancel_runs where received_at < $2
		returning 1
	)
	select (select count(*) from purged), (select count(*) from calls), (select count(*) from runs)`

func Purge(ctx context.Context, db DB, now time.Time) (events, calls, runs int64, err error) {
	if err := db.QueryRow(ctx, purge, now, now.Add(-Retention)).Scan(&events, &calls, &runs); err != nil {
		return 0, 0, 0, fmt.Errorf("purge the merge group cancel's records: %w", err)
	}
	return events, calls, runs, nil
}
