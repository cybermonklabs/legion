package legion

// phase_work.go holds the one read of the phase-work half of tree.go's rule: which issues carry
// Legion phase work. Its readers ask it two ways. The metrics' whole read of a project reads it
// over the whole log, with the rest of that population (PhaseWorkKeys, metrics.ReadProject), and
// their narrow read of some issues, which each pass of the Legion facts consumer makes, reads it
// only for the issues its computation can place (PhaseWorkOf, metrics.ReadIssues). The Legion
// board reads it only for the issues its tree walk can climb onto that the daemon reports nothing
// of, and only on a board read that meets one (PhaseWorkOf, api/legion_board.go's readPhaseWork).
// All come through one read (readPhaseWork), under one title rule, and a read of named issues is
// that read over the issues it names rather than a second rule, so an issue carries the same phase
// work whichever asks, and every reader places it in the same tree.
//
// The file also holds FirstSessionEvents, so it holds both statements that read issue_sessions:
// the narrow shape of readSessionIssues and FirstSessionEvents. Each is sent in a pgx.Batch of its
// own, right after customPlanSetting, so it is planned for its keys on every call.

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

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

// readPhaseWork is the one read both answer from: every issue it read that carries Legion phase
// work, of the issues issues names, or of every issue where it is nil.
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

// readHandoffIssues takes every issue a handoff was recorded for into keys: of issues alone where
// it names any, by handoffs' unique (issue_key, phase, version), and of the whole table where it
// is nil.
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

// sessionIssue is one session that wrote an event on one issue, a candidate for phase work until
// the session's title is resolved.
type sessionIssue struct{ issue, session string }

// sessionWrote is the condition an event a session wrote on an issue meets, which the whole-log
// shape of readSessionIssues (PhaseWorkKeys) reads directly from events and which migration
// 20261204124951's triggers keep issue_sessions to.
const sessionWrote = `issue_key is not null and actor->>'kind' = 'session' and actor->>'id' is not null`

// customPlanSetting is queued right before each statement that reads issue_sessions, in the same
// pgx.Batch, so the statement is planned for the keys it is sent with on every call rather than
// run from a generic plan its connection cached for its text: the rows a list of keys selects
// range from one issue's pairs to a large share of the table. pgx sends a batch as one implicit
// transaction, which ends a `set local`, so the setting reaches no other statement of the
// connection. Under an as-of cut the pool sends the batch's statements in a read-only transaction
// of its own (store.Pool.SendBatch), so the setting still reaches the statement after it.
const customPlanSetting = `set local plan_cache_mode = force_custom_plan`

// sessionIssuesQuery, the narrow shape of readSessionIssues, and firstSessionEventsQuery, the
// statement of FirstSessionEvents, read the rows of issue_sessions of the issues $1 names. Each
// computes bounds.lo, the least of the keys, and gives it to the planner as a lower bound of
// issue_key beside the keys; readSessionIssues and FirstSessionEvents say what it changes.
const (
	sessionIssuesQuery = `with bounds as (select min(k) as lo from unnest($1::text[]) as t(k))
		select issue_key, session_id from issue_sessions, bounds
		where issue_key >= bounds.lo and issue_key = any($1::text[])`
	firstSessionEventsQuery = `with bounds as (select min(k) as lo from unnest($1::text[]) as t(k))
		select issue_key, session_id, first_at from issue_sessions, bounds
		where issue_key >= bounds.lo and issue_key = any($1::text[])`
)

// readSessionIssues is every (issue, session) pair an event names, once each, except the Legion
// daemon's session, whose title can never make it a Legion role. It returns those sessions as a
// sorted list for the title read: of issues alone where it names any, and of the whole log where
// it is nil. One row per pair is all the rule needs: whether a session the title rule makes a
// Legion role wrote on the issue at all.
//
// The narrow shape (issues non-nil, PhaseWorkOf) sends sessionIssuesQuery in a batch right after
// customPlanSetting, so the statement is planned for its keys on every call; the setting ends
// with the batch's implicit transaction and reaches no other statement of the connection, and
// under an as-of cut the pool sends the batch in a transaction of its own, so it still reaches the
// statement. Its bound in rows read is, of issue_sessions, the sum over issues of their (issue,
// session) pairs, the answer's rows alone, read through its primary key issue_sessions_pkey under
// a plan made for the keys and under a generic plan alike; and of events, no row. So it does not
// grow with how many events any issue holds, or with the pairs of an issue outside issues.
//
// The narrow statement's lower bound of the keys, bounds.lo, is there for the planner's estimate
// alone: its value is unknown when the plan is made, so the planner takes the default selectivity
// of an inequality for it, which lowers the rows it estimates for a wide list of keys and keeps
// that list on issue_sessions_pkey rather than a scan of the whole table. It selects no row the
// keys do not select: min orders the same text values in the collation issue_key compares in, the
// column's, so every key is at least lo, and an empty array gives a null lo and an empty answer,
// as any of an empty array does.
//
// The whole-log shape (issues nil, PhaseWorkKeys) reads events: the distinct pairs of the events
// that meet sessionWrote.
func readSessionIssues(ctx context.Context, pool *store.Pool, issues []string) ([]sessionIssue, []string, error) {
	if issues == nil {
		rows, err := pool.Query(ctx, `select distinct issue_key, actor->>'id' from events where `+sessionWrote)
		if err != nil {
			return nil, nil, fmt.Errorf("read the sessions that wrote on the issues: %w", err)
		}
		return scanSessionIssues(rows)
	}
	batch := &pgx.Batch{}
	batch.Queue(customPlanSetting)
	batch.Queue(sessionIssuesQuery, issues)
	results := pool.SendBatch(ctx, batch)
	if _, err := results.Exec(); err != nil {
		_ = results.Close()
		return nil, nil, fmt.Errorf("read the sessions that wrote on the issues: %w", err)
	}
	rows, err := results.Query()
	if err != nil {
		_ = results.Close()
		return nil, nil, fmt.Errorf("read the sessions that wrote on the issues: %w", err)
	}
	written, sessions, err := scanSessionIssues(rows)
	if closed := results.Close(); err == nil && closed != nil {
		err = fmt.Errorf("read the sessions that wrote on the issues: %w", closed)
	}
	if err != nil {
		return nil, nil, err
	}
	return written, sessions, nil
}

// scanSessionIssues reads rows, (issue, session) pairs, into readSessionIssues' answer, and closes
// them.
func scanSessionIssues(rows pgx.Rows) ([]sessionIssue, []string, error) {
	defer rows.Close()
	var written []sessionIssue
	sessions := map[string]struct{}{}
	for rows.Next() {
		var one sessionIssue
		if err := rows.Scan(&one.issue, &one.session); err != nil {
			return nil, nil, fmt.Errorf("scan a session that wrote on an issue: %w", err)
		}
		// The daemon's own session has no title and cannot be a Legion role (DaemonSession).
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
// issue_sessions. It sends firstSessionEventsQuery in a batch right after customPlanSetting, so the
// statement is planned for its keys on every call; the setting ends with the batch's implicit
// transaction and reaches no other statement of the connection, and under an as-of cut the pool
// sends the batch in a transaction of its own, so it still reaches the statement. Its bound in
// rows read is, of issue_sessions, the sum over issues of their (issue, session) pairs, the
// answer's rows alone, read through its primary key issue_sessions_pkey under a plan made for the
// keys and under a generic plan alike; and of events, no row. So it does not grow with how many
// events any issue holds, or with the pairs of an issue outside issues.
//
// The statement's lower bound of the keys, bounds.lo, is there for the planner's estimate alone:
// its value is unknown when the plan is made, so the planner takes the default selectivity of an
// inequality for it, which lowers the rows it estimates for a wide list of keys and keeps that
// list on issue_sessions_pkey rather than a scan of the whole table. It selects no row the keys do
// not select: min orders the same text values in the collation issue_key compares in, the
// column's, so every key is at least lo, and an empty array gives a null lo and an empty answer,
// as any of an empty array does.
//
// This package owns issue_sessions and holds both statements that read it (this one and
// readSessionIssues' narrow shape); legion/metrics' readRoleEvents reads its rows here and keeps
// the daemon-session skip, title resolution and earliest-time-per-role rule in Go.
func FirstSessionEvents(ctx context.Context, pool *store.Pool, issues []string) ([]SessionEvent, error) {
	batch := &pgx.Batch{}
	batch.Queue(customPlanSetting)
	batch.Queue(firstSessionEventsQuery, issues)
	results := pool.SendBatch(ctx, batch)
	if _, err := results.Exec(); err != nil {
		_ = results.Close()
		return nil, fmt.Errorf("read the Legion session events: %w", err)
	}
	rows, err := results.Query()
	if err != nil {
		_ = results.Close()
		return nil, fmt.Errorf("read the Legion session events: %w", err)
	}
	events, err := scanSessionEvents(rows)
	if closed := results.Close(); err == nil && closed != nil {
		err = fmt.Errorf("read the Legion session events: %w", closed)
	}
	if err != nil {
		return nil, err
	}
	return events, nil
}

// scanSessionEvents reads rows, FirstSessionEvents' statement's, into its answer, and closes them.
func scanSessionEvents(rows pgx.Rows) ([]SessionEvent, error) {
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
