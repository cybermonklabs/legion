package cancel

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// callColumns are the columns scanCall reads, in its order.
const callColumns = `repo, run_id, delivery_guid, state, attempt_owner, attempted_at, http_status, answered_at`

// scanCall reads prefix, then one row of callColumns, each of which may be null: a row a left join
// found none for reads as the zero Call.
func scanCall(row pgx.Row, prefix ...any) (Call, error) {
	var (
		repo, guid, state, owner *string
		run                      *int64
		attemptedAt, answeredAt  *time.Time
		status                   *int
	)
	if err := row.Scan(append(prefix, &repo, &run, &guid, &state, &owner, &attemptedAt, &status, &answeredAt)...); err != nil {
		return Call{}, err
	}
	return Call{
		Repo: deref(repo), RunID: deref(run), GUID: deref(guid), State: CallState(deref(state)),
		Owner: deref(owner), AttemptedAt: deref(attemptedAt), Status: deref(status), AnsweredAt: deref(answeredAt),
	}, nil
}

// recordAttempt writes, at $4, run $3 of event $1's repository as attempting under owner token $2
// and the event's delivery GUID, while $2 holds the event with a claim and a request deadline that
// have not passed at $4, unless the run's row is attempting already or is a 202 or 409 GitHub
// answered. It answers the event's repository and GUID (null where $2 does not hold it), whether it
// wrote, and the run's row as the statement found it (null where there was none): every CTE reads
// the table as it stood before the insert.
const recordAttempt = `
	with held as (
		select repo, source_guid from merge_group_cancel_events
		where id = $1 and owner_token = $2 and claim_expires_at > $4 and request_deadline > $4
	), found as (
		select c.repo, c.run_id, c.delivery_guid, c.state, c.attempt_owner, c.attempted_at, c.http_status, c.answered_at
		from merge_group_cancel_calls c join held on c.repo = held.repo
		where c.run_id = $3
	), written as (
		insert into merge_group_cancel_calls as c (repo, run_id, delivery_guid, state, attempt_owner, attempted_at)
		select repo, $3, source_guid, 'attempting', $2, $4 from held
		on conflict (repo, run_id) do update
		set delivery_guid = excluded.delivery_guid, state = 'attempting', attempt_owner = excluded.attempt_owner,
			attempted_at = excluded.attempted_at, http_status = null, answered_at = null
		where c.state <> 'attempting' and not (c.state = 'answered' and c.http_status in (202, 409))
		returning 1
	)
	select held.repo, held.source_guid, exists (select 1 from written),
		found.repo, found.run_id, found.delivery_guid, found.state, found.attempt_owner, found.attempted_at,
		found.http_status, found.answered_at
	from (select 1) one left join held on true left join found on true`

// RecordAttempt records, at now, that token's pass is about to ask GitHub to force-cancel run runID
// of event id's repository: the run's row attempting, under token and the event's delivery GUID.
// Make the request only where it answers recorded. It refuses, answering recorded false and the
// run's row as it stands, a run GitHub accepted the force-cancel of already (Call.Accepted: 202 or
// 409), whoever asked, and a run whose row is attempting, a request not answered yet. A row
// answered with another status, or unknown, is attempted again. It answers ErrNotOwner where token
// no longer holds the event, or where its claim or its request deadline has passed by now.
func RecordAttempt(ctx context.Context, db DB, id int64, token string, runID int64, now time.Time) (call Call, recorded bool, err error) {
	var repo, guid *string
	found, err := scanCall(db.QueryRow(ctx, recordAttempt, id, token, runID, now), &repo, &guid, &recorded)
	switch {
	case err != nil:
		return Call{}, false, fmt.Errorf("record the force-cancel of run %d for merge group event %d: %w", runID, id, err)
	case repo == nil:
		return Call{}, false, fmt.Errorf("record the force-cancel of run %d for merge group event %d: %w", runID, id, ErrNotOwner)
	case recorded:
		return Call{Repo: *repo, RunID: runID, GUID: *guid, State: CallAttempting, Owner: token, AttemptedAt: now}, true, nil
	}
	return found, false, nil
}

// RecordAnswer records, at now, the answer GitHub gave token's request to force-cancel run runID of
// repo: answered with status, or, for a status of 0, no answer read (a request that failed before
// GitHub answered, or that its deadline ended), unknown. It records over the row token attempted,
// or that a pass taking the event over has marked unknown since, and answers whether it did: false
// where another pass has attempted the run since, whose row it leaves as it stands.
func RecordAnswer(ctx context.Context, db DB, repo string, runID int64, token string, status int, now time.Time) (bool, error) {
	if status < 0 {
		return false, fmt.Errorf("record the answer to the force-cancel of %s run %d: %d is no status", repo, runID, status)
	}
	tag, err := db.Exec(ctx, `update merge_group_cancel_calls
		set state = case when $4 > 0 then 'answered' else 'unknown' end, http_status = nullif($4, 0), answered_at = $5
		where repo = $1 and run_id = $2 and attempt_owner = $3 and state in ('attempting', 'unknown')`,
		repo, runID, token, status, now)
	if err != nil {
		return false, fmt.Errorf("record the answer to the force-cancel of %s run %d: %w", repo, runID, err)
	}
	return tag.RowsAffected() > 0, nil
}

// markUnknown marks unknown each row of event $1's delivery GUID that is attempting under an owner
// token no event holds any longer, while $2 holds event $1, and answers the rows it marked by run;
// where $2 does not hold the event it answers one row whose first column is false. A takeover
// replaced the token of the pass that was attempting, so its rows are those; a pass that still
// holds an event, $2 among them, keeps its own.
const markUnknown = `
	with held as (
		select source_guid from merge_group_cancel_events where id = $1 and owner_token = $2
	), marked as (
		update merge_group_cancel_calls c set state = 'unknown'
		from held
		where c.delivery_guid = held.source_guid and c.state = 'attempting'
			and not exists (select 1 from merge_group_cancel_events e where e.owner_token = c.attempt_owner)
		returning c.repo, c.run_id, c.delivery_guid, c.state, c.attempt_owner, c.attempted_at, c.http_status, c.answered_at
	)
	select true, marked.* from marked
	union all
	select false, null, null, null, null, null, null, null, null where not exists (select 1 from held)
	order by run_id`

// MarkUnknown marks unknown, for the pass token that has just taken event id over, each call row of
// the event's delivery that an earlier pass left attempting: whether GitHub took that request is
// not known, so the pass reads the run before it asks again. It answers the rows it marked, by
// run, and ErrNotOwner where token does not hold the event.
func MarkUnknown(ctx context.Context, db DB, id int64, token string) ([]Call, error) {
	rows, err := db.Query(ctx, markUnknown, id, token)
	if err != nil {
		return nil, fmt.Errorf("mark the unanswered force-cancels of merge group event %d unknown: %w", id, err)
	}
	held := true
	calls, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Call, error) {
		var marked bool
		call, err := scanCall(row, &marked)
		held = held && marked
		return call, err
	})
	switch {
	case err != nil:
		return nil, fmt.Errorf("mark the unanswered force-cancels of merge group event %d unknown: %w", id, err)
	case !held:
		return nil, fmt.Errorf("mark the unanswered force-cancels of merge group event %d unknown: %w", id, ErrNotOwner)
	}
	return calls, nil
}

// ReadCalls answers the call rows of repo's runs among runIDs, by run.
func ReadCalls(ctx context.Context, db DB, repo string, runIDs []int64) ([]Call, error) {
	rows, err := db.Query(ctx, `select `+callColumns+` from merge_group_cancel_calls
		where repo = $1 and run_id = any($2) order by run_id`, repo, runIDs)
	if err != nil {
		return nil, fmt.Errorf("read the force-cancels of %s: %w", repo, err)
	}
	calls, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Call, error) { return scanCall(row) })
	if err != nil {
		return nil, fmt.Errorf("read the force-cancels of %s: %w", repo, err)
	}
	return calls, nil
}
