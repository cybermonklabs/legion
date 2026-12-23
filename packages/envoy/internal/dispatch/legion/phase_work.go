package legion

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// PhaseWorkKeys is every issue that carries Legion phase work, over the whole log of every
// project: the issues a handoff was recorded for, and the issues an event of a session titled
// `Legion <role> · <that issue's key>` was written on. The metrics' whole read of a project reads
// it, once per read beside the rest of its population (metrics.ReadProject). It takes no
// project, so it answers every project's issues and the metrics look up their own project's among
// them; and it takes no window, since an issue's tree is a fact of its project rather than of the
// window a metric measures (tree.go). It reads the session half of the whole log, so a reader
// that asks about some issues alone asks PhaseWorkOf.
//
// The title rule is this package's own (WorkerTitle and RoleSessionWorks, session_title.go), and
// the titles are resolved the one way Dispatch resolves them, each session's newest
// (delivery.ResolveSessionTitles), so a session renamed after it wrote, or an event that carried
// no title of its own, counts under the title the session has now.
func PhaseWorkKeys(ctx context.Context, pool *store.Pool) (map[string]struct{}, error) {
	return readPhaseWork(ctx, pool, nil)
}

// PhaseWorkOf is which of issues carry Legion phase work: PhaseWorkKeys's answer for those issues
// alone, read from their own rows. An issue's phase work is the handoffs recorded for it and the
// events written on it, each under its session's newest title, so the answer for one issue reads
// no row of any other, and the two reads agree on every issue both answer. An empty list reads
// nothing.
func PhaseWorkOf(ctx context.Context, pool *store.Pool, issues []string) (map[string]struct{}, error) {
	if len(issues) == 0 {
		return map[string]struct{}{}, nil
	}
	return readPhaseWork(ctx, pool, issues)
}

func readPhaseWork(ctx context.Context, pool *store.Pool, issues []string) (map[string]struct{}, error) {
	keys := map[string]struct{}{}
	if err := readHandoffIssues(ctx, pool, issues, keys); err != nil {
		return nil, err
	}
	written, sessions, err := readSessionIssues(ctx, pool, issues)
	if err != nil {
		return nil, err
	}
	titles, err := delivery.ResolveSessionTitles(ctx, pool, sessions)
	if err != nil {
		return nil, fmt.Errorf("resolve the session titles of the Legion phase work: %w", err)
	}
	for _, one := range written {
		if RoleSessionWorks(titles[one.session], one.issue) {
			keys[one.issue] = struct{}{}
		}
	}
	return keys, nil
}

func readHandoffIssues(ctx context.Context, pool *store.Pool, issues []string, keys map[string]struct{}) error {
	query, args := `select distinct issue_key from handoffs`, []any(nil)
	if issues != nil {
		query, args = `select distinct issue_key from handoffs where issue_key = any($1)`, []any{issues}
	}
	rows, err := pool.Query(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("read the issues a handoff was recorded for: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return fmt.Errorf("scan an issue a handoff was recorded for: %w", err)
		}
		keys[key] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the issues a handoff was recorded for: %w", err)
	}
	return nil
}

type sessionIssue struct{ issue, session string }

const sessionWrote = `issue_key is not null and actor->>'kind' = 'session' and actor->>'id' is not null`

func readSessionIssues(ctx context.Context, pool *store.Pool, issues []string) ([]sessionIssue, []string, error) {
	query, args := `select distinct issue_key, actor->>'id' from events where `+sessionWrote, []any(nil)
	if issues != nil {
		query, args = `select issue_key, session_id from issue_sessions where issue_key = any($1::text[])`, []any{issues}
	}
	rows, err := pool.Query(ctx, query, args...)
	if err != nil {
		return nil, nil, fmt.Errorf("read the sessions that wrote on the issues: %w", err)
	}
	defer rows.Close()
	var written []sessionIssue
	sessions := map[string]struct{}{}
	for rows.Next() {
		var one sessionIssue
		if err := rows.Scan(&one.issue, &one.session); err != nil {
			return nil, nil, fmt.Errorf("scan a session that wrote on an issue: %w", err)
		}
		if DaemonSession(one.session) {
			continue
		}
		written = append(written, one)
		sessions[one.session] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read the sessions that wrote on the issues: %w", err)
	}
	return written, slices.Sorted(maps.Keys(sessions)), nil
}

// SessionEvent is the earliest event a session wrote on an issue: the issue key, the session id,
// and the earliest created_at among that session's events on the issue, read from issue_sessions
// (FirstSessionEvents).
type SessionEvent struct {
	Issue   string
	Session string
	FirstAt time.Time
}

// FirstSessionEvents reads the earliest event each session wrote on each of issues from
// issue_sessions through its primary key issue_sessions_pkey and reads no row of events. Its bound
// in rows read is the sum over issues of their (issue, session) pairs — the answer's rows alone,
// independent of how many events any issue holds.
//
// This package owns issue_sessions and holds both statements that read it (this one and
// readSessionIssues' narrow shape); legion/metrics' readRoleEvents reads its rows here and keeps
// the daemon-session skip, title resolution and earliest-time-per-role rule in Go.
func FirstSessionEvents(ctx context.Context, pool *store.Pool, issues []string) ([]SessionEvent, error) {
	rows, err := pool.Query(ctx, `select issue_key, session_id, first_at from issue_sessions where issue_key = any($1::text[])`, issues)
	if err != nil {
		return nil, fmt.Errorf("read the Legion session events: %w", err)
	}
	defer rows.Close()
	var events []SessionEvent
	for rows.Next() {
		var one SessionEvent
		if err := rows.Scan(&one.Issue, &one.Session, &one.FirstAt); err != nil {
			return nil, fmt.Errorf("scan a session event: %w", err)
		}
		events = append(events, one)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the Legion session events: %w", err)
	}
	return events, nil
}
