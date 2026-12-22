package metrics

import (
	"cmp"
	"context"
	"embed"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

//go:embed testdata/main-6fe28d84/*.sql
var mainStatements embed.FS

func readMainSQL(name string) (string, error) {
	text, err := mainStatements.ReadFile(path.Join("testdata/main-6fe28d84", name))
	if err != nil {
		return "", fmt.Errorf("read main's statement %s: %w", name, err)
	}
	return string(text), nil
}

func readOracleRows[T any](ctx context.Context, q rowsQueryer, sql string, scan pgx.RowToFunc[T], args ...any) ([]T, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("query (%s): %w", normalizedSQL(sql), err)
	}
	out, err := pgx.CollectRows(rows, scan)
	if err != nil {
		return nil, fmt.Errorf("scan rows (%s): %w", normalizedSQL(sql), err)
	}
	return out, nil
}

func readSessionIssueRows(ctx context.Context, q rowsQueryer, sql string, args ...any) ([]sessionIssueRow, error) {
	return readOracleRows(ctx, q, sql, func(row pgx.CollectableRow) (sessionIssueRow, error) {
		var r sessionIssueRow
		err := row.Scan(&r.issue, &r.session)
		return r, err
	}, args...)
}

func readRoleEventRows(ctx context.Context, q rowsQueryer, sql string, args ...any) ([]roleEventRow, error) {
	return readOracleRows(ctx, q, sql, func(row pgx.CollectableRow) (roleEventRow, error) {
		var r roleEventRow
		err := row.Scan(&r.issue, &r.session, &r.firstAt)
		r.firstAt = r.firstAt.UTC()
		return r, err
	}, args...)
}

func readAskTurnRows(ctx context.Context, q rowsQueryer, sql string, args ...any) ([]askTurnRow, error) {
	return readOracleRows(ctx, q, sql, func(row pgx.CollectableRow) (askTurnRow, error) {
		var r askTurnRow
		err := row.Scan(&r.issue, &r.createdAt, &r.typ, &r.askID, &r.actorID, &r.actorKind)
		r.createdAt = r.createdAt.UTC()
		return r, err
	}, args...)
}

func readStatusMarkRows(ctx context.Context, q rowsQueryer, sql string, args ...any) ([]statusMarkRow, error) {
	return readOracleRows(ctx, q, sql, func(row pgx.CollectableRow) (statusMarkRow, error) {
		var r statusMarkRow
		err := row.Scan(&r.issue, &r.createdAt, &r.status)
		r.createdAt = r.createdAt.UTC()
		return r, err
	}, args...)
}

// The normalized SQL texts of this change's four rewritten statements. Both oracle and plan tests
// match traced statements against these exact texts.
const (
	headReadSessionIssuesSQL = `select issue_key, session_id from issue_sessions where issue_key = any($1::text[])`
	headReadRoleEventsSQL    = `select issue_key, session_id, first_at from issue_sessions where issue_key = any($1::text[])`
	headReadAskTurnsSQL      = `select issue_key, created_at, type, coalesce(payload->>'id', ''), coalesce(actor->>'id', ''), coalesce(actor->>'kind', '') from events where issue_key = any($1::text[]) and type in ('ask.opened', 'ask.handed_back', 'ask.answered', 'ask.resolved') order by created_at, id`
	headReadStatusMarksSQL   = `select issue_key, created_at, payload->>'status' from events where issue_key = any($1::text[]) and type like 'issue.%' and payload->>'status' is not null order by created_at, id`
)

// firstIssueSessionsMigration is the first of this change's five migrations,
// 20261204124950_issue_sessions.up.sql through 20261204124954_events_issue_status_marks.up.sql.
const firstIssueSessionsMigration = 20261204124950

// normalizedSQL collapses every run of whitespace in statement to a single space.
func normalizedSQL(statement string) string {
	return strings.Join(strings.Fields(statement), " ")
}

// tracedStatement is one SQL statement executed on a traced pool, with a clone of its arguments.
type tracedStatement struct {
	sql  string
	args []any
}

// metricsStatementTracer records every SQL statement and its arguments on a storetest.Traced pool.
type metricsStatementTracer struct {
	mu         sync.Mutex
	statements []tracedStatement
}

func (r *metricsStatementTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.mu.Lock()
	r.statements = append(r.statements, tracedStatement{sql: data.SQL, args: slices.Clone(data.Args)})
	r.mu.Unlock()
	return ctx
}

func (r *metricsStatementTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// migrationBeforeIssueSessions is the lookup used both by TestMain's From and tests that apply
// these migrations themselves.
func migrationBeforeIssueSessions() (int, error) {
	entries, err := fs.ReadDir(store.Migrations(), "migrations")
	if err != nil {
		return 0, fmt.Errorf("read the migrations directory: %w", err)
	}
	before := 0
	for _, entry := range entries {
		digits, _, _ := strings.Cut(entry.Name(), "_")
		number, err := strconv.Atoi(digits)
		if err != nil {
			return 0, fmt.Errorf("%s: %w", entry.Name(), err)
		}
		if number < firstIssueSessionsMigration && number > before {
			before = number
		}
	}
	if before == 0 {
		return 0, fmt.Errorf("no migration sorts before %d", firstIssueSessionsMigration)
	}
	return before, nil
}

// rowsQueryer runs a statement with args on a transaction or a pool.
type rowsQueryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

type sessionIssueRow struct {
	issue, session string
}

type roleEventRow struct {
	issue, session string
	firstAt        time.Time
}

type askTurnRow struct {
	issue     string
	createdAt time.Time
	typ       string
	askID     string
	actorID   string
	actorKind string
}

type statusMarkRow struct {
	issue     string
	createdAt time.Time
	status    string
}


// diffMultiset compares got and want as multisets (sorted copies that preserve duplicates).
func diffMultiset[T comparable](got, want []T, compare func(a, b T) int) string {
	a := slices.Clone(got)
	b := slices.Clone(want)
	slices.SortFunc(a, compare)
	slices.SortFunc(b, compare)
	if slices.Equal(a, b) {
		return ""
	}
	return fmt.Sprintf("multiset mismatch: got %d rows, want %d rows (first differing sorted element: %s)",
		len(a), len(b), firstDiff(a, b))
}

// diffOrderedList compares got and want as ordered lists.
func diffOrderedList[T comparable](got, want []T) string {
	if slices.Equal(got, want) {
		return ""
	}
	return fmt.Sprintf("ordered list mismatch: got %d rows, want %d rows (first differing position: %s)",
		len(got), len(want), firstDiff(got, want))
}

func firstDiff[T comparable](a, b []T) string {
	limit := min(len(a), len(b))
	for i := range limit {
		if a[i] != b[i] {
			return fmt.Sprintf("index %d: got %+v, want %+v", i, a[i], b[i])
		}
	}
	if len(a) > limit {
		return fmt.Sprintf("extra row at index %d: %+v", limit, a[limit])
	}
	return fmt.Sprintf("missing row at index %d: %+v", limit, b[limit])
}

func compareSessionIssueRow(a, b sessionIssueRow) int {
	if c := cmp.Compare(a.issue, b.issue); c != 0 {
		return c
	}
	return cmp.Compare(a.session, b.session)
}

func compareRoleEventRow(a, b roleEventRow) int {
	if c := cmp.Compare(a.issue, b.issue); c != 0 {
		return c
	}
	if c := cmp.Compare(a.session, b.session); c != 0 {
		return c
	}
	return a.firstAt.Compare(b.firstAt)
}

func (r *metricsStatementTracer) statement(caller, wantNormalized string) (tracedStatement, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, stmt := range r.statements {
		if normalizedSQL(stmt.sql) == wantNormalized {
			return stmt, nil
		}
	}
	return tracedStatement{}, fmt.Errorf("%s did not send statement %q (recorded %d statements)", caller, wantNormalized, len(r.statements))
}

// insertTrigger populates issue_sessions from a newly inserted event.
const insertTrigger = "events_issue_sessions_inserted"

