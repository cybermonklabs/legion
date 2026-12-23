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

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// PhaseWorkKeys is every issue that carries Legion phase work, over the whole log of every
// project: the issues a handoff was recorded for, and the issues an event of a session titled
// `Legion <role> · <that issue's key>` was written on. The metrics' whole read of a project reads
// it, once per read beside the rest of its population (metrics.ReadProject). It takes no
// project, so it answers every project's issues and the metrics look up their own project's among
// them; and it takes no window, since an issue's tree is a fact of its project rather than of the
// window a metric measures (tree.go). It reads every (issue, session) pair of the whole log, so a
// reader that asks about some issues alone asks PhaseWorkOf.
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

// The bound of the whole-log read of the (issue, session) pairs (readSessionIssues with no issues),
// a read-only transaction of its own under the 5 s every transaction of the server keeps:
// sessionPairsBound is its statement_timeout, which PostgreSQL ends it at (SQLSTATE 57014), and
// sessionPairsDeadline the client's deadline, past it, so PostgreSQL's answer comes first. A read
// the bound ends fails the Legion facts pass that asked for it, which leaves its cursors where they
// were and passes again legionfacts.PassRetry later (legionfacts.runPass).
const (
	sessionPairsBound    = 3500 * time.Millisecond
	sessionPairsDeadline = 5 * time.Second
)

// sessionPairsBegin begins the whole-log read's transaction (pgx.TxOptions.BeginQuery) with its
// bound, in the one message pgx sends for a statement with no argument, so the bound is in force
// before PostgreSQL parses the read: on a connection that has not prepared it, pgx sends that
// parse, which waits for the lock of issue_sessions, in a round trip before the one that runs it.
var sessionPairsBegin = "begin isolation level read committed read only; " + store.StatementTimeoutSetting(sessionPairsBound)

// everySessionPair is the whole-log shape's statement (readSessionIssues).
const everySessionPair = `select issue_key, session_id from issue_sessions`

// readSessionIssues is every (issue, session) pair an event names, once each, except the Legion
// daemon's session, whose title can never make it a Legion role. It returns those sessions as a
// sorted list for the title read: of issues alone where it names any, and of the whole log where
// it is nil. One row per pair is all the rule needs: whether a session the title rule makes a
// Legion role wrote on the issue at all.
//
// Both shapes read issue_sessions (migration 20261204124950), which holds each pair an event names
// once: the triggers of events keep it (20261204124951), and the boot fills it for the events
// stored before them (store.FillIssueSessions) before any caller of this read starts. Neither
// reads a row of events. The narrow shape (issues non-nil, PhaseWorkOf) reads it through its
// primary key issue_sessions_pkey: its bound in rows read is the sum over issues of their (issue,
// session) pairs — the answer's rows alone, independent of how many events any issue holds. The
// whole-log shape (issues nil, PhaseWorkKeys) reads the whole table, each pair once, in one
// sequential scan under its bound (sessionPairsBegin), so its pages follow the log's pairs and not
// its events. On the recipe's fixture with the shared buffers emptied, where each of the 791,065
// session events is a pair of its own, it read the table's 6,597 pages in 448 to 624 reads, which
// PostgreSQL combines along a sequential scan, in 325 to 444 ms; main's statement over events read
// 64,572 pages in 13,812 reads there, 2.8 s cold, and 6.0 s on average and up to 8.5 s under the
// recipe's load. Ten times those pairs read in 2.5 to 3.1 s cold, and production held about 90,000
// pairs (migration 20261204124950).
func readSessionIssues(ctx context.Context, pool *store.Pool, issues []string) ([]sessionIssue, []string, error) {
	var pairs []sessionIssue
	var err error
	if issues == nil {
		read, cancel := context.WithTimeout(ctx, sessionPairsDeadline)
		defer cancel()
		started := time.Now()
		err = pool.RunReadOnly(read, pgx.TxOptions{BeginQuery: sessionPairsBegin}, func(tx pgx.Tx) error {
			var err error
			pairs, err = scanSessionIssues(tx.Query(read, everySessionPair))
			return err
		})
		if err != nil {
			err = fmt.Errorf("read every session pair of issue_sessions: ended after %s %s: %w",
				time.Since(started).Round(time.Millisecond), sessionPairsEnd(read, err), err)
		}
	} else {
		pairs, err = scanSessionIssues(pool.Query(ctx, `select issue_key, session_id from issue_sessions where issue_key = any($1::text[])`, issues))
	}
	if err != nil {
		return nil, nil, fmt.Errorf("read the sessions that wrote on the issues: %w", err)
	}
	written := pairs[:0]
	sessions := map[string]struct{}{}
	for _, one := range pairs {
		// The daemon's own session has no title and cannot be a Legion role (DaemonSession).
		if DaemonSession(one.session) {
			continue
		}
		written = append(written, one)
		sessions[one.session] = struct{}{}
	}
	return written, slices.Sorted(maps.Keys(sessions)), nil
}

// scanSessionIssues is every (issue, session) pair of rows, which it closes.
func scanSessionIssues(rows pgx.Rows, err error) ([]sessionIssue, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var pairs []sessionIssue
	for rows.Next() {
		var one sessionIssue
		if err := rows.Scan(&one.issue, &one.session); err != nil {
			return nil, fmt.Errorf("scan a session that wrote on an issue: %w", err)
		}
		pairs = append(pairs, one)
	}
	return pairs, rows.Err()
}

// sessionPairsEnd names what ended a whole-log read of the pairs that failed: the client's
// deadline or its caller, its own statement bound (57014), a transaction bound (25P04), or none of
// them. The Legion facts pass logs a failed read's error as its one line (legionfacts.runPass),
// and a pass that retries a read past its bound every PassRetry shows there only by this.
func sessionPairsEnd(read context.Context, err error) string {
	var pgErr *pgconn.PgError
	switch {
	case errors.Is(read.Err(), context.DeadlineExceeded):
		return "at the client's deadline"
	case read.Err() != nil:
		return "by its caller"
	case errors.As(err, &pgErr) && pgErr.Code == "57014":
		return "at its statement bound (SQLSTATE 57014)"
	case errors.As(err, &pgErr) && pgErr.Code == "25P04":
		return "at a transaction bound (SQLSTATE 25P04)"
	default:
		return "at no bound"
	}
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
// This package owns issue_sessions and holds every statement that reads it (this one and both
// shapes of readSessionIssues); legion/metrics' readRoleEvents reads its rows here and keeps the
// daemon-session skip, title resolution and earliest-time-per-role rule in Go.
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
