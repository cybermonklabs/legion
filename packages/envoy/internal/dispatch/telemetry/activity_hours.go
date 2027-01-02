package telemetry

import (
	"context"
	"fmt"
	"time"
)

// ActivityIssueHour is a row of events.activity_issue_hours_public: one hour of one span session
// tied to an issue of a public project. WorkerRole is the role of the session's issue worker, Role
// the agent name of a subagent and empty for a root session, HourMs the hour's start in
// milliseconds of the Unix epoch, StateNames and StateMs the milliseconds of each state in the
// hour, and PublishedAt when the store wrote the session's current hour rows.
type ActivityIssueHour struct {
	IssueKey    string
	SessionID   string
	WorkerRole  string
	Role        string
	HourMs      int64
	StateNames  []string
	StateMs     []uint64
	PublishedAt time.Time
}

// ActivityIssueHours reads events.activity_issue_hours_public for issues, each an issue key of the
// scope's project: the hour rows of each span session tied to one of them whose hour starts from
// the hour that holds since to before until. No issue is no read.
func (r *Reader) ActivityIssueHours(ctx context.Context, scope Scope, issues []string, since, until time.Time) ([]ActivityIssueHour, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	if _, err := scopeIssuesClause(scope, issues); err != nil {
		return nil, err
	}
	keys := ""
	for i, issue := range issues {
		if i > 0 {
			keys += ", "
		}
		keys += quote(issue)
	}
	type row struct {
		IssueKey    string     `json:"issue_key"`
		SessionID   string     `json:"session_id"`
		WorkerRole  string     `json:"worker_role"`
		Role        string     `json:"role"`
		HourMs      int64      `json:"hour_ms"`
		StateNames  []string   `json:"state_names"`
		StateMs     []uint64   `json:"state_ms"`
		PublishedAt storedTime `json:"published_at"`
	}
	view := "events.activity_issue_hours_public"
	rows, err := query[row](ctx, r, view,
		"SELECT issue_key, session_id, worker_role, role, hour_ms, state_names, state_ms, published_at\nFROM "+view+
			"(issues = ["+keys+"], since = "+quote(storeTime(since))+", until = "+quote(storeTime(until))+")\n"+
			"ORDER BY issue_key, session_id, hour_ms")
	if err != nil {
		return nil, err
	}
	hours := make([]ActivityIssueHour, len(rows))
	for i, row := range rows {
		if len(row.StateNames) != len(row.StateMs) || row.PublishedAt.at == nil {
			return nil, fmt.Errorf("read %s: a row of session %s holds %d state names, %d state times and published_at %v",
				view, row.SessionID, len(row.StateNames), len(row.StateMs), row.PublishedAt.at)
		}
		hours[i] = ActivityIssueHour{IssueKey: row.IssueKey, SessionID: row.SessionID, WorkerRole: row.WorkerRole,
			Role: row.Role, HourMs: row.HourMs, StateNames: row.StateNames, StateMs: row.StateMs, PublishedAt: *row.PublishedAt.at}
	}
	return hours, nil
}
