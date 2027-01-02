package telemetry

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// ActivityIssueHour is a row of events.activity_issue_hours_public: one hour of one span session
// tied to an issue of a public project, by a span tie or by a claim that the read passed.
// WorkerRole is the role of the session's issue worker and empty for a claim, Role the agent name
// of a subagent and empty for a root session or a claim, HourMs the hour's start in milliseconds
// of the Unix epoch, StateNames and StateMs the milliseconds of each state in the hour,
// PublishedAt when the store wrote the session's current hour rows, and CoverFromMs and CoverToMs
// the part of the hour that the tie covers: the whole hour for a span tie, the claim's part of the
// hour for a claim.
type ActivityIssueHour struct {
	IssueKey    string
	SessionID   string
	WorkerRole  string
	Role        string
	HourMs      int64
	StateNames  []string
	StateMs     []uint64
	PublishedAt time.Time
	CoverFromMs int64
	CoverToMs   int64
}

// ActivityClaim is a claim that a read of events.activity_issue_hours_public passes: SessionID
// held the claim of IssueKey from From to before To.
type ActivityClaim struct {
	IssueKey  string
	SessionID string
	From      time.Time
	To        time.Time
}

// MaxActivityClaimBytes is the most bytes of statement text that the claims of one read of
// events.activity_issue_hours_public take: the claims are literals of the statement, and the
// store parses at most 262144 bytes of a statement (max_query_size). A read above it is refused
// before it reaches the store, with an error that wraps ErrTooManyClaims, and never passes a part
// of its claims.
const MaxActivityClaimBytes = 131072

// ErrTooManyClaims is what ActivityProjectHours's error wraps when its claims pass
// MaxActivityClaimBytes.
var ErrTooManyClaims = errors.New("telemetry: too many claims for one read of the issue hours")

// ActivityProjectHours reads events.activity_issue_hours_public for the scope's project: the hour
// rows of each span session tied to an issue of that project whose hour starts from the hour that
// holds since to before until, once for each issue it is tied to, and the hour rows that claims
// tie, once for each claim. Each claim must name an issue of the scope's project.
func (r *Reader) ActivityProjectHours(ctx context.Context, scope Scope, since, until time.Time,
	claims []ActivityClaim) ([]ActivityIssueHour, error) {
	if err := checkScope(scope); err != nil {
		return nil, err
	}
	claimed, err := claimsLiteral(scope, claims)
	if err != nil {
		return nil, err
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
		CoverFromMs int64      `json:"cover_from_ms"`
		CoverToMs   int64      `json:"cover_to_ms"`
	}
	view := "events.activity_issue_hours_public"
	rows, err := query[row](ctx, r, view,
		"SELECT issue_key, session_id, worker_role, role, hour_ms, state_names, state_ms, published_at, cover_from_ms, cover_to_ms\nFROM "+
			view+"(project = "+quote(scope.Project)+", since = "+quote(storeTime(since))+", until = "+quote(storeTime(until))+
			", claims = "+claimed+")\nORDER BY issue_key, session_id, hour_ms, cover_from_ms")
	if err != nil {
		return nil, err
	}
	hours := make([]ActivityIssueHour, len(rows))
	for i, row := range rows {
		if len(row.StateNames) != len(row.StateMs) || row.PublishedAt.at == nil {
			return nil, fmt.Errorf("read %s: a row of session %s holds %d state names, %d state times and published_at %v",
				view, row.SessionID, len(row.StateNames), len(row.StateMs), row.PublishedAt.at)
		}
		if row.CoverFromMs < row.HourMs || row.CoverToMs <= row.CoverFromMs || row.CoverToMs > row.HourMs+time.Hour.Milliseconds() {
			return nil, fmt.Errorf("read %s: a row of session %s covers %d to %d of the hour that starts at %d",
				view, row.SessionID, row.CoverFromMs, row.CoverToMs, row.HourMs)
		}
		hours[i] = ActivityIssueHour{IssueKey: row.IssueKey, SessionID: row.SessionID, WorkerRole: row.WorkerRole,
			Role: row.Role, HourMs: row.HourMs, StateNames: row.StateNames, StateMs: row.StateMs, PublishedAt: *row.PublishedAt.at,
			CoverFromMs: row.CoverFromMs, CoverToMs: row.CoverToMs}
	}
	return hours, nil
}

func claimsLiteral(scope Scope, claims []ActivityClaim) (string, error) {
	literals := make([]string, len(claims))
	size := 0
	for i, claim := range claims {
		project, _, _ := strings.Cut(claim.IssueKey, "-")
		if !text.IsIssueKey(claim.IssueKey) || project != scope.Project {
			return "", fmt.Errorf("read the event store: claim of %q is not of an issue of project %s", claim.IssueKey, scope.Project)
		}
		literals[i] = "(" + quote(claim.IssueKey) + ", " + quote(claim.SessionID) + ", " + quote(storeTime(claim.From)) + ", " +
			quote(storeTime(claim.To)) + ")"
		size += len(literals[i]) + 2
		if size > MaxActivityClaimBytes {
			return "", fmt.Errorf("%w: the claims take more than %d bytes", ErrTooManyClaims, MaxActivityClaimBytes)
		}
	}
	return "[" + strings.Join(literals, ", ") + "]", nil
}
