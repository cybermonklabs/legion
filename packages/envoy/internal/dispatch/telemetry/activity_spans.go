package telemetry

import (
	"context"
	"encoding/json"
	"strings"
	"time"
)

const spanTimeLayout = "2006-01-02 15:04:05.000000"

// ActivitySpan is a row of events.activity_spans_public: one stored span of a session, as the
// store's activity view answers it. EndTime, Cost and TotalTokens are nil where the store holds
// none. Async is the harness's word on whether a tool call ran as a background job, "" where it
// gave none.
type ActivitySpan struct {
	SessionID    string
	AgentName    string
	SpanID       string
	ParentSpanID string
	Kind         string
	NameTail     string
	StartTime    time.Time
	EndTime      *time.Time
	CreatedAt    time.Time
	IsError      bool
	ErrorType    string
	WaitKind     string
	Async        string
	Issue        string
	Role         string
	Cost         *float64
	TotalTokens  *int64
}

// ActivityIssueSession is a row of events.activity_issue_spans_public: one session and agent whose
// spans name an issue inside the window.
type ActivityIssueSession struct {
	Issue     string
	SessionID string
	AgentName string
	Role      string
	FirstAt   time.Time
	LastAt    time.Time
	Spans     uint64
}

// ActivitySpans reads events.activity_spans_public for sessions and the window [from, to): every
// stored span of those sessions that starts inside it, as many rows as the store holds of each. No
// session is no read.
func (r *Reader) ActivitySpans(ctx context.Context, sessions []string, from, to time.Time) ([]ActivitySpan, error) {
	if len(sessions) == 0 {
		return nil, nil
	}
	type row struct {
		SessionID    string     `json:"session_id"`
		AgentName    string     `json:"agent_name"`
		SpanID       string     `json:"span_id"`
		ParentSpanID string     `json:"parent_span_id"`
		Kind         string     `json:"kind"`
		NameTail     string     `json:"name_tail"`
		StartTime    storedTime `json:"start_time"`
		EndTime      storedTime `json:"end_time"`
		CreatedAt    storedTime `json:"created_at"`
		IsError      bool       `json:"is_error"`
		ErrorType    string     `json:"error_type"`
		WaitKind     string     `json:"wait_kind"`
		Async        string     `json:"async"`
		Issue        string     `json:"issue"`
		Role         string     `json:"role"`
		Cost         *float64   `json:"cost"`
		TotalTokens  *int64     `json:"total_tokens"`
	}
	rows, err := query[row](ctx, r, "events.activity_spans_public",
		"SELECT session_id, agent_name, span_id, parent_span_id, kind, name_tail, start_time, end_time, created_at, is_error,\n"+
			"    error_type, wait_kind, async, issue, role, cost, total_tokens\n"+
			"FROM events.activity_spans_public(sessions = "+quoteList(sessions)+", from_time = "+quote(spanTime(from))+
			", to_time = "+quote(spanTime(to))+")")
	if err != nil {
		return nil, err
	}
	spans := make([]ActivitySpan, 0, len(rows))
	for _, row := range rows {
		if row.StartTime.at == nil || row.CreatedAt.at == nil {
			continue
		}
		spans = append(spans, ActivitySpan{SessionID: row.SessionID, AgentName: row.AgentName, SpanID: row.SpanID,
			ParentSpanID: row.ParentSpanID, Kind: row.Kind, NameTail: row.NameTail, StartTime: *row.StartTime.at,
			EndTime: row.EndTime.at, CreatedAt: *row.CreatedAt.at, IsError: row.IsError, ErrorType: row.ErrorType,
			WaitKind: row.WaitKind, Async: row.Async, Issue: row.Issue, Role: row.Role, Cost: row.Cost, TotalTokens: row.TotalTokens})
	}
	return spans, nil
}

// ActivityIssueSpans reads events.activity_issue_spans_public for issues and the window [from, to):
// each session and agent whose spans name one of the issues inside it. No issue is no read.
func (r *Reader) ActivityIssueSpans(ctx context.Context, issues []string, from, to time.Time) ([]ActivityIssueSession, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	type row struct {
		Issue     string          `json:"issue"`
		SessionID string          `json:"session_id"`
		AgentName string          `json:"agent_name"`
		Role      string          `json:"role"`
		FirstAt   storedTime      `json:"first_at"`
		LastAt    storedTime      `json:"last_at"`
		Spans     json.RawMessage `json:"spans"`
	}
	rows, err := query[row](ctx, r, "events.activity_issue_spans_public",
		"SELECT issue, session_id, agent_name, role, first_at, last_at, spans\n"+
			"FROM events.activity_issue_spans_public(issues = "+quoteList(issues)+", from_time = "+quote(spanTime(from))+
			", to_time = "+quote(spanTime(to))+")")
	if err != nil {
		return nil, err
	}
	sessions := make([]ActivityIssueSession, 0, len(rows))
	for _, row := range rows {
		if row.FirstAt.at == nil || row.LastAt.at == nil {
			continue
		}
		var spans uint64
		if err := json.Unmarshal([]byte(strings.Trim(string(row.Spans), `"`)), &spans); err != nil {
			return nil, err
		}
		sessions = append(sessions, ActivityIssueSession{Issue: row.Issue, SessionID: row.SessionID, AgentName: row.AgentName,
			Role: row.Role, FirstAt: *row.FirstAt.at, LastAt: *row.LastAt.at, Spans: spans})
	}
	return sessions, nil
}

func quoteList(values []string) string {
	quoted := make([]string, len(values))
	for i, value := range values {
		quoted[i] = quote(value)
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

func spanTime(at time.Time) string { return at.UTC().Format(spanTimeLayout) }
