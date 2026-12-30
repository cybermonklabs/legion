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

// DefaultPrompt is the issue's prompt until a person sets another.
const DefaultPrompt = "What merged or reached production since the last check-in? Give links. How did the critical path move? What stands in the way of the next step, and what do you do about it? What do you need, and from whom?"

// DefaultIntervalHours is the interval of an issue that has no settings.
const DefaultIntervalHours = 2

// Intervals are the hours a check-in may come every; nothing else is accepted.
var Intervals = []int{1, 2, 4, 12, 24}

// NotRemindedAfter is how long after a due time a check-in waits for a reminder before it shows
// "Not reminded".
const NotRemindedAfter = 10 * time.Minute

// MaxPromptLength is the longest prompt the settings table takes.
const MaxPromptLength = 4000

// ValidInterval reports whether hours is one of Intervals.
func ValidInterval(hours int) bool { return slices.Contains(Intervals, hours) }

// NextDue is the next due time after anchor: the check-in's start, the end of its last pause, its
// issue's last reopen or its last reminder.
func NextDue(anchor time.Time, hours int) time.Time {
	return anchor.Add(time.Duration(hours) * time.Hour)
}

// The kinds of Mark.
const (
	MarkSilent      = "silent"
	MarkNotReminded = "not_reminded"
	MarkPaused      = "paused"
)

// Mark is what a check-in shows beside its thread: Kind is empty, silent, not_reminded or paused,
// and Since is the time the mark counts from.
type Mark struct {
	Kind  string     `json:"kind" enum:",silent,not_reminded,paused"`
	Since *time.Time `json:"since"`
}

// MarkOf is the mark of a check-in at now. "Not reminded" wins over "Silent", since it says that
// the plugin does not run, which the owner must act on.
func MarkOf(state string, issueOpen bool, nextDue time.Time, silentSince *time.Time, now time.Time) Mark {
	switch {
	case state == model.CheckInStatePaused:
		return Mark{Kind: MarkPaused}
	case state != model.CheckInStateActive || !issueOpen:
		return Mark{}
	case now.Sub(nextDue) > NotRemindedAfter:
		return Mark{Kind: MarkNotReminded, Since: &nextDue}
	case silentSince != nil:
		return Mark{Kind: MarkSilent, Since: silentSince}
	}
	return Mark{}
}

// SilentSinceSQL is the recorded_at of the first reminder of the check-in ci to its current
// session that no comment of that session in the thread followed. A comment is ordered against a
// reminder by inserted_at, the database's clock, which is the clock of comments.created_at.
const SilentSinceSQL = `(select min(r.recorded_at)
	from public.check_in_reminders r
	where r.check_in_id = ci.id and r.session_id = ci.session_id
	  and not exists (
		select from public.comments c
		where (c.id = ci.thread_id or c.reply_to = ci.thread_id)
		  and c.author->>'kind' = 'session' and c.author->>'id' = ci.session_id
		  and c.created_at > r.inserted_at
	  ))`

// Row is one check-in with its issue's prompt and interval, the defaults where the issue has no
// settings.
type Row struct {
	ID, IssueKey, ThreadID, OwnerLogin, SessionID, State string
	AnchorAt                                             time.Time
	IntervalHours                                        int
	Prompt                                               string
	IssueOpen                                            bool
}

// RowColumns are the columns ScanRow reads, over check_ins ci, issues i and issue_check_in_settings s.
const RowColumns = `ci.id::text, ci.issue_key, ci.thread_id::text, ci.owner_login, ci.session_id, ci.state, ci.anchor_at,
	s.interval_hours, s.prompt, i.closed_at is null`

// RowFrom joins a check-in to its issue and its issue's settings.
const RowFrom = `from public.check_ins ci
	join public.issues i on i.key = ci.issue_key
	left join public.issue_check_in_settings s on s.issue_key = ci.issue_key`

// ScanRow reads one row of RowColumns, with the defaults where the issue has no settings.
func ScanRow(row pgx.Row, extra ...any) (Row, error) {
	var r Row
	var hours *int
	var prompt *string
	if err := row.Scan(append([]any{&r.ID, &r.IssueKey, &r.ThreadID, &r.OwnerLogin, &r.SessionID, &r.State, &r.AnchorAt,
		&hours, &prompt, &r.IssueOpen}, extra...)...); err != nil {
		return Row{}, err
	}
	r.IntervalHours, r.Prompt = DefaultIntervalHours, DefaultPrompt
	if hours != nil && prompt != nil {
		r.IntervalHours, r.Prompt = *hours, *prompt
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
