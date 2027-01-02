// Package checkins holds the rules of a check-in that more than one part of Dispatch reads: the
// schedule choices, the default prompt, the next due time, the marks and the SQL that finds a
// check-in's silence. It has no HTTP.
package checkins

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// DefaultPrompt is the prompt of a check-in that a person turns on without one.
const DefaultPrompt = "What merged or reached production since the last check-in? Give links. How did the critical path move? What stands in the way of the next step, and what do you do about it? What do you need, and from whom?"

// DefaultIntervalHours is the interval of a check-in that a person turns on without one.
const DefaultIntervalHours = 2

// Intervals are the hours a check-in may come every; nothing else is accepted.
var Intervals = []int{1, 2, 4, 12, 24}

// NotRemindedAfter is how long after a due time a check-in waits for a reminder before it shows
// "Not reminded".
const NotRemindedAfter = 10 * time.Minute

// MaxPromptLength is the longest prompt a check-in takes.
const MaxPromptLength = 4000

// ValidInterval reports whether hours is one of Intervals.
func ValidInterval(hours int) bool { return slices.Contains(Intervals, hours) }

// NextDue is the next due time after anchor: the check-in's start or move, the end of its last
// pause, its issue's last reopen or its last reminder.
func NextDue(anchor time.Time, hours int) time.Time {
	return anchor.Add(time.Duration(hours) * time.Hour)
}

// MarkOf is the mark of a check-in at now. "Not reminded" wins over "Silent", since it says that
// the plugin does not run, which the owner must act on.
func MarkOf(state string, issueOpen bool, nextDue time.Time, silentSince *time.Time, now time.Time) model.CheckInMark {
	switch {
	case state == model.CheckInStatePaused:
		return model.CheckInMark{Kind: model.CheckInMarkPaused}
	case state != model.CheckInStateActive || !issueOpen:
		return model.CheckInMark{}
	case now.Sub(nextDue) > NotRemindedAfter:
		return model.CheckInMark{Kind: model.CheckInMarkNotReminded, Since: &nextDue}
	case silentSince != nil:
		return model.CheckInMark{Kind: model.CheckInMarkSilent, Since: silentSince}
	}
	return model.CheckInMark{}
}

// Judge is the mark of the check-in row at now, where silent is the time its silence counts from
// (SilentSinceSQL), and its next due time. Only an active check-in of an open issue has a next due
// time, since no reminder comes otherwise.
func Judge(row Row, silent *time.Time, now time.Time) (model.CheckInMark, *time.Time) {
	next := NextDue(row.AnchorAt, row.IntervalHours)
	mark := MarkOf(row.State, row.IssueOpen, next, silent, now)
	if row.State != model.CheckInStateActive || !row.IssueOpen {
		return mark, nil
	}
	return mark, &next
}

// SilentSinceSQL is the recorded_at of the first reminder of the check-in ci to its current
// session, since that session's assignment started (session_since), that no comment of that session
// in the thread followed. A comment and the assignment are ordered against a reminder by inserted_at,
// the database's clock, which is the clock of comments.created_at and check_ins.session_since.
//
// It reads the session's last post in the thread once, then the reminders at or after it and the
// start of the assignment: no post came after a reminder exactly when the last post did not, and a
// post at the instant of a reminder does not answer it. Thus the read does not hold each reminder
// against each post. Fixed-width UTC text lets the event index serve the time bound.
// Until that index is built, the event primary key can skip the history before the check-in existed.
const SilentSinceSQL = `(select min((r.payload->>'recorded_at')::timestamptz)
	from public.events r
	where r.type = 'check_in.reminded' and r.payload->>'check_in_id' = ci.id::text
	  and r.id > ci.event_id_before_creation
	  and r.payload->>'session_id' = ci.session_id
	  and (r.payload->>'inserted_at') collate "C" >= to_char(greatest(ci.session_since, (
		select max(c.created_at) from public.comments c
		where (c.id = ci.thread_id or c.reply_to = ci.thread_id)
		  and c.author->>'kind' = 'session' and c.author->>'id' = ci.session_id
	  )) at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'))`

// RemindedDueSQL is the due time of the newest reminder of the check-in ci to its current session
// since that session's assignment started (session_since), and null before its first one.
const RemindedDueSQL = `(select (r.payload->>'due_at')::timestamptz
	from public.events r
	where r.type = 'check_in.reminded' and r.payload->>'check_in_id' = ci.id::text
	  and r.id > ci.event_id_before_creation
	  and r.payload->>'session_id' = ci.session_id
	  and (r.payload->>'inserted_at') collate "C" >= to_char(ci.session_since at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')
	order by r.id desc limit 1)`

// ReportDue is the due time that a report of the check-in's session counts for: that of the
// session's newest reminder (RemindedDueSQL), and before its first one the next due time.
func ReportDue(row Row, reminded *time.Time) time.Time {
	if reminded != nil {
		return reminded.UTC()
	}
	return NextDue(row.AnchorAt, row.IntervalHours).UTC()
}

// Row is one check-in and whether its issue is open.
type Row struct {
	ID, IssueKey, ThreadID, OwnerLogin, SessionID, State string
	AnchorAt                                             time.Time
	IntervalHours                                        int
	Prompt                                               string
	IssueOpen                                            bool
}

// RowColumns are the columns ScanRow reads, over check_ins ci and issues i.
const RowColumns = `ci.id::text, ci.issue_key, ci.thread_id::text, ci.owner_login, ci.session_id, ci.state, ci.anchor_at,
	ci.interval_hours, ci.prompt, i.closed_at is null`

// RowFrom joins a check-in to its issue.
const RowFrom = `from public.check_ins ci
	join public.issues i on i.key = ci.issue_key`

// ScanRow reads one row of RowColumns, then extra.
func ScanRow(row pgx.Row, extra ...any) (Row, error) {
	var r Row
	if err := row.Scan(append([]any{&r.ID, &r.IssueKey, &r.ThreadID, &r.OwnerLogin, &r.SessionID, &r.State, &r.AnchorAt,
		&r.IntervalHours, &r.Prompt, &r.IssueOpen}, extra...)...); err != nil {
		return Row{}, err
	}
	return r, nil
}

// LoadForUpdate reads the check-in id and locks its row until tx ends. A missing check-in wraps
// pgx.ErrNoRows.
func LoadForUpdate(ctx context.Context, tx pgx.Tx, id string) (Row, error) {
	r, err := ScanRow(tx.QueryRow(ctx, `select `+RowColumns+` `+RowFrom+` where ci.id = $1 for update of ci`, id))
	if err != nil {
		return Row{}, fmt.Errorf("read check-in %s: %w", id, err)
	}
	return r, nil
}

// Reach renders the condition that what the person of login writes about a thing of project reaches session. Each argument is
// an SQL expression.
type Reach func(login, session, project string) string

// Reassign moves the check-in of issueKey to the session next where it names the session previous
// and is not removed, at a takeover of the issue's claim. It keeps the anchor, so the next due time
// stays, and it starts the assignment of next, so no reminder before the takeover counts toward a
// silence. It answers one claim_takeover change where it moved the check-in. Where what the
// check-in's owner writes on the issue does not reach next, it
// removes the check-in instead and answers one removed change.
func Reassign(ctx context.Context, tx pgx.Tx, reaches Reach, issueKey, previous, next string, now time.Time) ([]model.CheckInChangedPayload, error) {
	changes, err := changedRows(ctx, tx, `with named as (
				select ci.id as check_in, `+reaches("ci.owner_login", "$3", "i.project_key")+` as moves `+RowFrom+`
				where ci.issue_key = $1 and ci.session_id = $2 and ci.state <> 'removed')
			update public.check_ins ci set updated_at = $4,
				session_id = case when named.moves then $3 else ci.session_id end,
				session_since = case when named.moves then clock_timestamp() else ci.session_since end,
				state = case when named.moves then ci.state else 'removed' end
			from named where ci.id = named.check_in`,
		model.CheckInChangeClaimTakeover, previous, issueKey, previous, next, now)
	if err != nil {
		return nil, fmt.Errorf("move the check-ins of %s from %s to %s: %w", issueKey, previous, next, err)
	}
	for index := range changes {
		if changes[index].State == model.CheckInStateRemoved {
			changes[index].Change, changes[index].PreviousSessionID = model.CheckInChangeRemoved, ""
		}
	}
	return changes, nil
}

// RestartOnReopen starts a new interval at now for the active check-in of issueKey, as its issue
// opens again, so the time the issue was closed brings no reminder due at once. It answers one
// reopened change where the issue has an active check-in.
func RestartOnReopen(ctx context.Context, tx pgx.Tx, issueKey string, now time.Time) ([]model.CheckInChangedPayload, error) {
	changes, err := changedRows(ctx, tx, `update public.check_ins set anchor_at = $2, updated_at = $2
			where issue_key = $1 and state = 'active'`,
		model.CheckInChangeReopened, "", issueKey, now)
	if err != nil {
		return nil, fmt.Errorf("restart the check-ins of %s at its reopen: %w", issueKey, err)
	}
	return changes, nil
}

func changedRows(ctx context.Context, tx pgx.Tx, update, change, previous string, args ...any) ([]model.CheckInChangedPayload, error) {
	rows, err := tx.Query(ctx, `with changed as (`+update+` returning id, thread_id, session_id, state)
		select id::text, thread_id::text, session_id, state from changed order by id`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.CheckInChangedPayload, error) {
		payload := model.CheckInChangedPayload{PreviousSessionID: previous, Change: change}
		err := row.Scan(&payload.CheckInID, &payload.ThreadID, &payload.SessionID, &payload.State)
		return payload, err
	})
}

// ThreadURL is the address of a check-in's thread, which the agent's texts link to.
func ThreadURL(issueKey, threadID string) string {
	return "dispatch://" + issueKey + "/comment/" + threadID
}

// MessageInput holds what Message composes a reminder's text for the agent from.
type MessageInput struct {
	IssueKey string
	ThreadID string
	Prompt   string
}

// Message is the whole text that a reminder gives the agent session: the thread's address and the
// command that answers in it, an empty line, then the check-in's prompt as the person wrote it.
func Message(in MessageInput) string {
	return "Check-in for the thread " + ThreadURL(in.IssueKey, in.ThreadID) + ". Answer in that thread: dispatch comment --issue " +
		in.IssueKey + " --reply-to " + in.ThreadID + " --body '<your answer>'\n\n" + in.Prompt
}
