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

// eventColumnNames are the columns scanEvent reads, in its order.
var eventColumnNames = []string{
	"id", "delivery_key", "source_guid", "repo", "workflow", "action",
	"head_ref", "head_sha", "base_ref", "base_sha", "reason",
	"issued_at", "received_at", "next_due_at",
	"first_snapshot_at", "first_branch_sha", "first_base_sha",
	"second_snapshot_at", "second_branch_sha", "second_base_sha",
	"owner_token", "claim_expires_at", "request_deadline", "decided_at", "outcome",
}

// eventColumns is eventColumnNames as a select list, and claimedColumns the same of the row Claim's
// update names e.
var (
	eventColumns   = strings.Join(eventColumnNames, ", ")
	claimedColumns = "e." + strings.Join(eventColumnNames, ", e.")
)

// scanEvent reads one row of eventColumns, then extra.
func scanEvent(row pgx.Row, extra ...any) (Event, error) {
	var (
		e                                 Event
		reason, owner, outcome            *string
		claimExpires, deadline, decidedAt *time.Time
		first, second                     nullableSnapshot
	)
	dest := []any{
		&e.ID, &e.DeliveryKey, &e.GUID, &e.Repo, &e.Workflow, &e.Action,
		&e.HeadRef, &e.HeadSHA, &e.BaseRef, &e.BaseSHA, &reason,
		&e.IssuedAt, &e.ReceivedAt, &e.NextDueAt,
		&first.at, &first.branch, &first.base,
		&second.at, &second.branch, &second.base,
		&owner, &claimExpires, &deadline, &decidedAt, &outcome,
	}
	if err := row.Scan(append(dest, extra...)...); err != nil {
		return Event{}, err
	}
	e.Reason, e.Owner, e.Outcome = deref(reason), deref(owner), Outcome(deref(outcome))
	e.ClaimExpiresAt, e.RequestDeadline, e.DecidedAt = deref(claimExpires), deref(deadline), deref(decidedAt)
	e.First, e.Second = first.snapshot(), second.snapshot()
	return e, nil
}

// nullableSnapshot is a RefSnapshot's three columns as scanned, each null until it is persisted.
type nullableSnapshot struct {
	at           *time.Time
	branch, base *string
}

// snapshot is the read the columns hold, nil where they hold none (the table holds the three
// null together).
func (s nullableSnapshot) snapshot() *RefSnapshot {
	if s.at == nil {
		return nil
	}
	return &RefSnapshot{At: *s.at, Branch: deref(s.branch), Base: deref(s.base)}
}

// snapshotColumns are a read's three column values, each nil for no read.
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
	// reopenEvent opens again an event a pass decided failed or handed off, due at the repeated
	// delivery's receipt, with no reads and no decision. The table holds a decided event with no
	// owner, so the event it opens is held by no pass.
	reopenEvent = `
		update merge_group_cancel_events
		set issued_at = $3, received_at = $4, next_due_at = $4,
			first_snapshot_at = null, first_branch_sha = null, first_base_sha = null,
			second_snapshot_at = null, second_branch_sha = null, second_base_sha = null,
			decided_at = null, outcome = null
		where delivery_key = $1 and workflow = $2 and outcome in ('` + string(OutcomeFailed) + `', '` + string(OutcomeHandedOff) + `')`
)

// RecordEvent records d, received at receivedAt, in one transaction with a notification on
// Channel naming its repository, and answers what it did. A delivery is one event for each
// workflow, keyed by its dedupe key (Delivery.Key) and its workflow, so a repeated delivery of the
// same webhook adds no second event. It opens again an event decided OutcomeFailed or
// OutcomeHandedOff (EventReopened), due at receivedAt with no reads and no decision, and leaves an
// open event, and one decided OutcomeCancelled or OutcomeKept, as it stands (EventUnchanged), with
// no notification. The event it inserts is due at receivedAt.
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

// DueEvents answers every open event due at now (next_due_at at or before it), held by a pass or
// not, in the order they fell due.
func DueEvents(ctx context.Context, db DB, now time.Time) ([]Event, error) {
	rows, err := db.Query(ctx, `select `+eventColumns+` from merge_group_cancel_events
		where decided_at is null and next_due_at <= $1 order by next_due_at, id`, now)
	if err != nil {
		return nil, fmt.Errorf("read the due merge group events: %w", err)
	}
	events, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Event, error) { return scanEvent(row) })
	if err != nil {
		return nil, fmt.Errorf("read the due merge group events: %w", err)
	}
	return events, nil
}

// NextDue answers the earliest time an open event can be claimed: its next_due_at, or, for an
// event a pass holds, the latest of that, its claim's expiry and its request deadline. ok is false
// while no event is open. A time at or before the caller's now is an event a claim takes now.
func NextDue(ctx context.Context, db DB) (at time.Time, ok bool, err error) {
	var next *time.Time
	if err := db.QueryRow(ctx, `select min(greatest(next_due_at, claim_expires_at, request_deadline))
		from merge_group_cancel_events where decided_at is null`).Scan(&next); err != nil {
		return time.Time{}, false, fmt.Errorf("read the next due merge group event: %w", err)
	}
	return deref(next), next != nil, nil
}

// claimEvent takes the open event that fell due first at $1 among those no pass holds or whose
// holder's claim and request deadline have both passed, skipping a row another transaction has
// locked, and holds it under token $2 until $3, its requests ending by $4.
var claimEvent = `
	update merge_group_cancel_events e
	set owner_token = $2, claim_expires_at = $3, request_deadline = $4
	from (
		select id, owner_token from merge_group_cancel_events
		where decided_at is null and next_due_at <= $1
			and (owner_token is null or (claim_expires_at <= $1 and request_deadline <= $1))
		order by next_due_at, id
		limit 1
		for update skip locked
	) due
	where e.id = due.id
	returning ` + claimedColumns + `, due.owner_token`

// Claim takes, at now, one due open event for a pass and holds it under a fresh owner token until
// claimUntil, the pass's GitHub requests ending by requestDeadline: the event that fell due first
// among those no pass holds, or whose holder's claim and request deadline have both passed. A row
// another claim is taking at that moment is skipped, so two claims never take one event. ok is
// false where no event can be claimed. Both times must be after now.
func Claim(ctx context.Context, db DB, now, claimUntil, requestDeadline time.Time) (claimed Claimed, ok bool, err error) {
	if !claimUntil.After(now) || !requestDeadline.After(now) {
		return Claimed{}, false, fmt.Errorf("claim a merge group event at %s: the claim's expiry %s and request deadline %s must both be after it",
			now.Format(time.RFC3339Nano), claimUntil.Format(time.RFC3339Nano), requestDeadline.Format(time.RFC3339Nano))
	}
	var previous *string
	claimed.Event, err = scanEvent(db.QueryRow(ctx, claimEvent, now, uuid.NewString(), claimUntil, requestDeadline), &previous)
	if errors.Is(err, pgx.ErrNoRows) {
		return Claimed{}, false, nil
	}
	if err != nil {
		return Claimed{}, false, fmt.Errorf("claim a merge group event: %w", err)
	}
	claimed.PreviousOwner = deref(previous)
	return claimed, true, nil
}

// Renew extends, at now, the claim token holds on event id to claimUntil and its request deadline
// to requestDeadline, neither ever earlier than it was. It answers ErrNotOwner where token no
// longer holds the event, and where its claim had expired by now: a renewal that comes late ends
// the pass, whether or not another pass has taken the event yet.
func Renew(ctx context.Context, db DB, id int64, token string, now, claimUntil, requestDeadline time.Time) error {
	tag, err := db.Exec(ctx, `update merge_group_cancel_events
		set claim_expires_at = greatest(claim_expires_at, $4), request_deadline = greatest(request_deadline, $5)
		where id = $1 and owner_token = $2 and claim_expires_at > $3`, id, token, now, claimUntil, requestDeadline)
	return ownedWrite("renew the claim on merge group event", id, tag.RowsAffected(), err)
}

// Persist records what token's pass read of event id: when it is next due, and each read of its
// branch and base the event does not hold yet. It answers ErrNotOwner where token no longer holds
// the event.
func Persist(ctx context.Context, db DB, id int64, token string, p Progress) error {
	firstAt, firstBranch, firstBase := snapshotColumns(p.First)
	secondAt, secondBranch, secondBase := snapshotColumns(p.Second)
	tag, err := db.Exec(ctx, `update merge_group_cancel_events
		set next_due_at = $3,
			first_snapshot_at = coalesce(first_snapshot_at, $4), first_branch_sha = coalesce(first_branch_sha, $5),
			first_base_sha = coalesce(first_base_sha, $6),
			second_snapshot_at = coalesce(second_snapshot_at, $7), second_branch_sha = coalesce(second_branch_sha, $8),
			second_base_sha = coalesce(second_base_sha, $9)
		where id = $1 and owner_token = $2`,
		id, token, p.NextDueAt, firstAt, firstBranch, firstBase, secondAt, secondBranch, secondBase)
	return ownedWrite("persist the reads of merge group event", id, tag.RowsAffected(), err)
}

// Decide records token's decision of event id, outcome at decidedAt, and ends token's hold: the
// event is no longer open, and no pass claims it until a repeated delivery opens it again
// (RecordEvent). It answers ErrNotOwner where token no longer holds the event.
func Decide(ctx context.Context, db DB, id int64, token string, decidedAt time.Time, outcome Outcome) error {
	if !outcome.valid() {
		return fmt.Errorf("decide merge group event %d: %q is no outcome", id, outcome)
	}
	tag, err := db.Exec(ctx, `update merge_group_cancel_events
		set decided_at = $3, outcome = $4, owner_token = null, claim_expires_at = null, request_deadline = null
		where id = $1 and owner_token = $2`, id, token, decidedAt, outcome)
	return ownedWrite("decide merge group event", id, tag.RowsAffected(), err)
}

// release ends $2's hold on event $1 and notifies channel $3 with the event's repository, in one
// statement, so the notification goes out at the release's commit, and only where a row was
// released.
const release = `
	with released as (
		update merge_group_cancel_events
		set owner_token = null, claim_expires_at = null, request_deadline = null
		where id = $1 and owner_token = $2
		returning repo
	)
	select pg_notify($3, repo) from released`

// Release ends token's hold on event id and leaves it open, for a claim at its next due time, and
// notifies Channel with the event's repository in the same statement, so a worker of another
// process wakes and claims an event due at once without waiting for anything else. Release only
// once every request of the pass has ended: the next claim waits for neither the claim's expiry
// nor its request deadline. It answers ErrNotOwner where token no longer holds the event, and
// then notifies nothing.
func Release(ctx context.Context, db DB, id int64, token string) error {
	tag, err := db.Exec(ctx, release, id, token, Channel)
	return ownedWrite("release merge group event", id, tag.RowsAffected(), err)
}

// ownedWrite is the answer of a write by an owner token: err, or ErrNotOwner where the write
// changed no row.
func ownedWrite(what string, id int64, rows int64, err error) error {
	switch {
	case err != nil:
		return fmt.Errorf("%s %d: %w", what, id, err)
	case rows == 0:
		return fmt.Errorf("%s %d: %w", what, id, ErrNotOwner)
	}
	return nil
}

// purge deletes, at $1 with $2 the retention's cutoff, every event last received before the
// cutoff that has no active attempt, and every call row whose last attempt and answer are before
// the cutoff, that is not attempting, and that no event left standing names. An event has an
// active attempt while a pass holds it whose claim or request deadline has not passed, or while a
// call row it names is attempting. The calls' delete reads the events as the statement found
// them, so it leaves out the events the first delete takes.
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
	)
	select (select count(*) from purged), (select count(*) from calls)`

// Purge deletes, at now, every event Dispatch last received more than Retention before now that
// has no active attempt (no pass holding it whose claim or request deadline has not passed, and
// no call row of its delivery attempting), and every call row older than Retention by its last
// attempt and answer that is not attempting and that no event left standing names, and answers
// how many of each it deleted. A replay after that reads the runs as they stand rather than
// trusting an old event.
func Purge(ctx context.Context, db DB, now time.Time) (events, calls int64, err error) {
	if err := db.QueryRow(ctx, purge, now, now.Add(-Retention)).Scan(&events, &calls); err != nil {
		return 0, 0, fmt.Errorf("purge the merge group cancel's records: %w", err)
	}
	return events, calls, nil
}
