package metrics

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/legion/legiontest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The normalized SQL texts of this change's four rewritten statements. Both oracle and plan tests
// match traced statements against these exact texts.
const (
	headReadSessionIssuesSQL = `select issue_key, session_id from issue_sessions where issue_key = any($1::text[])`
	headReadRoleEventsSQL    = `select issue_key, session_id, first_at from issue_sessions where issue_key = any($1::text[])`
	headReadAskTurnsSQL      = `select issue_key, created_at, type, coalesce(payload->>'id', ''), coalesce(actor->>'id', ''), coalesce(actor->>'kind', '') from events where issue_key = any($1::text[]) and type in ('ask.opened', 'ask.handed_back', 'ask.answered', 'ask.resolved') order by created_at, id`
	headReadStatusMarksSQL   = `select issue_key, created_at, payload->>'status' from events where issue_key = any($1::text[]) and type like 'issue.%' and payload->>'status' is not null order by created_at, id`
)

// mainStatementsDir holds main's eight frozen statements at commit 6fe28d84 of cybermonklabs/legion,
// one file each.
var mainStatementsDir = filepath.Join("testdata", "main-6fe28d84")

// firstIssueSessionsMigration is the first of this change's five migrations,
// 20261204124950_issue_sessions.up.sql through 20261204124954_events_issue_status_marks.up.sql.
const firstIssueSessionsMigration = 20261204124950

// lastIssueSessionsMigration includes the table, triggers, fill row and both read indexes, but no
// unrelated later migration.
const lastIssueSessionsMigration = 20261204124954

// dropNewPartialIndexes drops the two partial indexes added by this change inside a rolled-back
// transaction so main's frozen statements run as they run on main's schema.
var dropNewPartialIndexes = []string{
	`drop index if exists events_issue_ask_turns`,
	`drop index if exists events_issue_status_marks`,
}

// normalizedSQL collapses every run of whitespace in statement to a single space.
func normalizedSQL(statement string) string {
	return strings.Join(strings.Fields(statement), " ")
}

// readMainStatement reads one frozen SQL text of main from mainStatementsDir.
func readMainStatement(t *testing.T, name string) string {
	t.Helper()
	text, err := os.ReadFile(filepath.Join(mainStatementsDir, name))
	if err != nil {
		t.Fatalf("read main's statement %s: %v", name, err)
	}
	return string(text)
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

func (r *metricsStatementTracer) find(t *testing.T, caller, wantNormalized string) tracedStatement {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, stmt := range r.statements {
		if normalizedSQL(stmt.sql) == wantNormalized {
			return stmt
		}
	}
	t.Fatalf("%s did not send statement %q (recorded %d statements)", caller, wantNormalized, len(r.statements))
	return tracedStatement{}
}

// versionBeforeIssueSessions is the version of the migration that sorts immediately before
// firstIssueSessionsMigration.
func versionBeforeIssueSessions(t *testing.T) int {
	t.Helper()
	before, err := migrationBeforeIssueSessions()
	if err != nil {
		t.Fatal(err)
	}
	return before
}

// migrationBeforeIssueSessions is the lookup used both by TestMain's From and tests that apply
// these migrations themselves.
func migrationBeforeIssueSessions() (int, error) {
	entries, err := os.ReadDir(filepath.Join("..", "..", "store", "migrations"))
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

// beforeIssueSessionsFrom is the pre-trigger schema that TestMain makes once. Its clones still
// run this change's real migrations after writing pre-trigger events.
func beforeIssueSessionsFrom() storetest.From {
	return storetest.From{
		Key: "this tree's runner before issue_sessions (openBeforeIssueSessions)",
		Migrate: func(databaseURL string) error {
			before, err := migrationBeforeIssueSessions()
			if err != nil {
				return err
			}
			ctx := context.Background()
			database, err := store.Open(ctx, databaseURL)
			if err != nil {
				return fmt.Errorf("open the database: %w", err)
			}
			storetest.WithBuildDeadline(database)
			defer database.Pool.Close()
			return database.MigrateThrough(ctx, before)
		},
	}
}

// openBeforeIssueSessions opens a clone of the schema before this change's first migration, so a
// test can write pre-trigger events before issue_sessions exists and apply the real migrations.
func openBeforeIssueSessions(t *testing.T) *store.Store {
	t.Helper()
	from := beforeIssueSessionsFrom()
	return storetest.OpenFrom(t, from.Key, from.Migrate)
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

func scanSessionIssues(t *testing.T, ctx context.Context, q rowsQueryer, sql string, args ...any) []sessionIssueRow {
	t.Helper()
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		t.Fatalf("query session issues (%s): %v", normalizedSQL(sql), err)
	}
	defer rows.Close()
	var out []sessionIssueRow
	for rows.Next() {
		var r sessionIssueRow
		if err := rows.Scan(&r.issue, &r.session); err != nil {
			t.Fatalf("scan session issue: %v", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate session issues: %v", err)
	}
	return out
}

func scanRoleEvents(t *testing.T, ctx context.Context, q rowsQueryer, sql string, args ...any) []roleEventRow {
	t.Helper()
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		t.Fatalf("query role events (%s): %v", normalizedSQL(sql), err)
	}
	defer rows.Close()
	var out []roleEventRow
	for rows.Next() {
		var r roleEventRow
		if err := rows.Scan(&r.issue, &r.session, &r.firstAt); err != nil {
			t.Fatalf("scan role event: %v", err)
		}
		r.firstAt = r.firstAt.UTC()
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate role events: %v", err)
	}
	return out
}

func firstSessionRows(t *testing.T, ctx context.Context, pool *store.Pool, keys []string) []roleEventRow {
	t.Helper()
	events, err := legion.FirstSessionEvents(ctx, pool, keys)
	if err != nil {
		t.Fatalf("FirstSessionEvents: %v", err)
	}
	rows := make([]roleEventRow, len(events))
	for index, event := range events {
		rows[index] = roleEventRow{issue: event.Issue, session: event.Session, firstAt: event.FirstAt.UTC()}
	}
	return rows
}

func scanAskTurns(t *testing.T, ctx context.Context, q rowsQueryer, sql string, args ...any) []askTurnRow {
	t.Helper()
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		t.Fatalf("query ask turns (%s): %v", normalizedSQL(sql), err)
	}
	defer rows.Close()
	var out []askTurnRow
	for rows.Next() {
		var r askTurnRow
		if err := rows.Scan(&r.issue, &r.createdAt, &r.typ, &r.askID, &r.actorID, &r.actorKind); err != nil {
			t.Fatalf("scan ask turn: %v", err)
		}
		r.createdAt = r.createdAt.UTC()
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate ask turns: %v", err)
	}
	return out
}

func scanStatusMarks(t *testing.T, ctx context.Context, q rowsQueryer, sql string, args ...any) []statusMarkRow {
	t.Helper()
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		t.Fatalf("query status marks (%s): %v", normalizedSQL(sql), err)
	}
	defer rows.Close()
	var out []statusMarkRow
	for rows.Next() {
		var r statusMarkRow
		if err := rows.Scan(&r.issue, &r.createdAt, &r.status); err != nil {
			t.Fatalf("scan status mark: %v", err)
		}
		r.createdAt = r.createdAt.UTC()
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate status marks: %v", err)
	}
	return out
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

// runOnMainSchema runs fn inside a transaction that first drops this change's two partial indexes
// and rolls back when fn returns, so main's frozen statements run as they run on main's schema.
func runOnMainSchema(t *testing.T, ctx context.Context, pool *store.Pool, fn func(tx pgx.Tx)) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin main-schema transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	for _, stmt := range dropNewPartialIndexes {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	fn(tx)
}

// TestEachFactsReadAnswersMainsRows (R2, ca-same-reads): each of the four rewritten statements
// answers the exact rows main's frozen statement (testdata/main-6fe28d84/) answers, for every
// caller and key set — a narrow pass (ReadIssues: P = placedKeys(scope) and Q = scope), every key
// of the project (ReadProject), and the board's keys (legion.PhaseWorkOf over the issues the
// daemon reports nothing of, api/legion_board.go:861-879) — after pre-trigger events populated by
// store.FillIssueSessions at IssueSessionsFillRows = 3, post-trigger writes (WriteOneTreeCases),
// updates of created_at, actor and issue_key, and deferred-constraint transactions combining
// inserts and updates.
//
// Controls (each required to fail): for each of the four reads, dropping one row, adding a fresh
// extra row, and repeating an existing row (proving duplicates fail the multiset check); plus a
// moved first_at for readRoleEvents and a moved created_at for readAskTurns and readStatusMarks.
func TestEachFactsReadAnswersMainsRows(t *testing.T) {
	ctx := t.Context()
	database := openBeforeIssueSessions(t)
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)

	// Seed pre-trigger history before issue_sessions and its triggers exist.
	fixture := legiontest.SeedOneTree(t, database.Pool, now)

	// Find issues the daemon reports nothing of (the board's PhaseWorkOf walk climbs onto these),
	// by legion.ReadCurrent's rule for a reported issue. The schema here stops before
	// issue_sessions, so it has no legion_current.changed_at, which legion.ReadCurrent reads.
	reportedRows, err := database.Pool.Query(ctx,
		`select distinct issue_key from legion_current where project = $1 and (value <> 'null' or field = 'phase')`,
		fixture.Project)
	if err != nil {
		t.Fatalf("read daemon-reported issues: %v", err)
	}
	reportedKeys, err := pgx.CollectRows(reportedRows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read daemon-reported issues: %v", err)
	}
	current := struct{ Reported map[string]bool }{Reported: map[string]bool{}}
	for _, key := range reportedKeys {
		current.Reported[key] = true
	}
	var unobserved []string
	for _, key := range fixture.Keys {
		if _, reported := current.Reported[key]; !reported {
			unobserved = append(unobserved, key)
		}
	}
	if len(unobserved) < 4 {
		t.Fatalf("expected at least 4 unobserved issues in SeedOneTree, got %d (%v)", len(unobserved), unobserved)
	}
	u0, u1, u2, u3 := unobserved[0], unobserved[1], unobserved[2], unobserved[3]

	// Helper to append one event to an issue and advance its last_seq.
	appendEvent := func(tx pgx.Tx, issue, kind, actor, payload string, at time.Time) int64 {
		t.Helper()
		var lastSeq int32
		if err := tx.QueryRow(ctx, `select last_seq from issues where key = $1`, issue).Scan(&lastSeq); err != nil {
			t.Fatalf("read last_seq of %s: %v", issue, err)
		}
		nextSeq := lastSeq + 1
		var id int64
		if err := tx.QueryRow(ctx, `
			insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			values ($1, $2, $3, $4::jsonb, $5::jsonb, false, $6)
			returning id`,
			issue, nextSeq, kind, actor, payload, at).Scan(&id); err != nil {
			t.Fatalf("insert event on %s: %v", issue, err)
		}
		if _, err := tx.Exec(ctx, `update issues set last_seq = $1 where key = $2`, nextSeq, issue); err != nil {
			t.Fatalf("advance last_seq of %s: %v", issue, err)
		}
		return id
	}
	appendPoolEvent := func(issue, kind, actor, payload string, at time.Time) int64 {
		t.Helper()
		var id int64
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			id = appendEvent(tx, issue, kind, actor, payload, at)
			return nil
		}); err != nil {
			t.Fatalf("commit appended event on %s: %v", issue, err)
		}
		return id
	}

	// Three extra pre-trigger events:
	// (1) a session whose id is '';
	appendPoolEvent(u0, "comment.created", `{"kind":"session","id":""}`, `{}`, now.Add(-12*time.Hour))
	// (2) the daemon's session;
	daemonActor := fmt.Sprintf(`{"kind":"session","id":%q}`, ciphertoken.LegionDaemonSessionPrefix+fixture.Project)
	appendPoolEvent(u0, "comment.created", daemonActor, `{}`, now.Add(-11*time.Hour))
	// (3) a pair whose events lie in two fill batches (batch size 3 -> 4 seq steps apart, with the
	// later seq carrying an earlier created_at so the second batch lowers first_at).
	splitActor := `{"kind":"session","id":"s-split-batch"}`
	appendPoolEvent(u1, "comment.created", splitActor, `{}`, now.Add(-10*time.Hour))
	for i := range 3 {
		appendPoolEvent(u1, "comment.created", `{"kind":"user","id":"alice"}`, `{}`, now.Add(-10*time.Hour).Add(time.Duration(i+1)*time.Minute))
	}
	appendPoolEvent(u1, "comment.created", splitActor, `{}`, now.Add(-14*time.Hour))

	// Apply this change's migrations and run the boot fill at IssueSessionsFillRows = 3.
	if err := database.MigrateThrough(ctx, lastIssueSessionsMigration); err != nil {
		t.Fatalf("migrate through issue_sessions and its read indexes: %v", err)
	}
	// The reads below read legion_current.changed_at through legion.ReadCurrentOf, a column a later
	// migration (20261222194300_legion_current_changed_at) adds; it holds null on these rows, which
	// the reads take as observed_at, so the schema here gains the column alone.
	if _, err := database.Pool.Exec(ctx, `alter table legion_current add column changed_at timestamptz`); err != nil {
		t.Fatalf("add legion_current.changed_at: %v", err)
	}
	database.IssueSessionsFillRows = 3
	written, err := database.FillIssueSessions(ctx)
	if err != nil {
		t.Fatalf("fill issue_sessions: %v", err)
	}
	if written == 0 {
		t.Fatal("FillIssueSessions wrote 0 rows over pre-trigger history")
	}

	// Post-trigger writes with the triggers active.
	cases := legiontest.WriteOneTreeCases(t, database.Pool, fixture)

	// One session event each changing its created_at, its actor, and its issue_key.
	timeEvent1 := appendPoolEvent(u2, "comment.created", `{"kind":"session","id":"s-mut-time"}`, `{}`, now.Add(-20*time.Hour))
	appendPoolEvent(u2, "comment.created", `{"kind":"session","id":"s-mut-time"}`, `{}`, now.Add(-18*time.Hour))
	if _, err := database.Pool.Exec(ctx, `update events set created_at = $1 where id = $2`, now.Add(-15*time.Hour), timeEvent1); err != nil {
		t.Fatalf("update created_at: %v", err)
	}

	actorEvent := appendPoolEvent(u2, "comment.created", `{"kind":"session","id":"s-mut-actor-old"}`, `{}`, now.Add(-19*time.Hour))
	if _, err := database.Pool.Exec(ctx, `update events set actor = '{"kind":"session","id":"s-mut-actor-new"}'::jsonb where id = $1`, actorEvent); err != nil {
		t.Fatalf("update actor: %v", err)
	}

	moveEvent := appendPoolEvent(u2, "comment.created", `{"kind":"session","id":"s-mut-issue"}`, `{}`, now.Add(-17*time.Hour))
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		var u3Seq int32
		if err := tx.QueryRow(ctx, `select last_seq from issues where key = $1`, u3).Scan(&u3Seq); err != nil {
			return err
		}
		nextSeq := u3Seq + 1
		if _, err := tx.Exec(ctx, `update events set issue_key = $1, seq = $2 where id = $3`, u3, nextSeq, moveEvent); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update issues set last_seq = $1 where key = $2`, nextSeq, u3)
		return err
	}); err != nil {
		t.Fatalf("update issue_key: %v", err)
	}

	// Deferred transaction 1: insert a pair's only event at 09:00 and update it to 10:00 before commit.
	at09 := time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)
	at10 := time.Date(2026, 11, 11, 10, 0, 0, 0, time.UTC)
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		id := appendEvent(tx, u3, "comment.created", `{"kind":"session","id":"s-def-ins-upd"}`, `{}`, at09)
		_, err := tx.Exec(ctx, `update events set created_at = $1 where id = $2`, at10, id)
		return err
	}); err != nil {
		t.Fatalf("deferred insert+update transaction: %v", err)
	}

	// Deferred transaction 2: update a pair's event to 11:00 and then insert a later event of the pair.
	at0930 := time.Date(2026, 11, 11, 9, 30, 0, 0, time.UTC)
	at11 := time.Date(2026, 11, 11, 11, 0, 0, 0, time.UTC)
	at12 := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	seedForDef2 := appendPoolEvent(u3, "comment.created", `{"kind":"session","id":"s-def-upd-ins"}`, `{}`, at0930)
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update events set created_at = $1 where id = $2`, at11, seedForDef2); err != nil {
			return err
		}
		appendEvent(tx, u3, "comment.created", `{"kind":"session","id":"s-def-upd-ins"}`, `{}`, at12)
		return nil
	}); err != nil {
		t.Fatalf("deferred update+insert transaction: %v", err)
	}

	threeIssues := seedIssues(t, ctx, database.Pool, "INFRA", 3)
	mustExec(t, ctx, database.Pool, "write the three issues' implementer events", `
		insert into events (issue_key, seq, type, actor, payload, notify, published_at, created_at)
		select 'INFRA-' || issue, n, 'comment.created',
			case when n % 2 = 0
				then jsonb_build_object('kind', 'session', 'id', 's-INFRA-' || issue || '-' || n,
					'origin', jsonb_build_object('session_title', 'Legion implementer · INFRA-' || issue))
				else '{"kind":"user","id":"alice"}'::jsonb end,
			'{}'::jsonb, false, $1::timestamptz, $1::timestamptz - make_interval(mins => n)
		from generate_series(1, 3) issue, generate_series(1, 50) n
	`, now)

	// Capture real callers' statements and arguments on traced pools.
	narrowTracer := &metricsStatementTracer{}
	narrowPool := storetest.Traced(t, database.Pool, narrowTracer, nil)
	population, err := ReadIssues(ctx, narrowPool, fixture.Project, []string{cases.Child}, fixture.Keys, now, nil)
	if err != nil {
		t.Fatalf("ReadIssues: %v", err)
	}
	for _, key := range fixture.Keys[1:4] {
		issue := population.Issues[key]
		if issue == nil {
			t.Fatalf("ReadIssues holds %v, want %s among them", population.Keys, key)
		}
		if _, worked := issue.FirstRoleEvent["implementer"]; !worked {
			t.Errorf("%s holds no first implementer event: %v", key, issue.FirstRoleEvent)
		}
	}
	narrowSessionIssues := narrowTracer.find(t, "ReadIssues", headReadSessionIssuesSQL)
	narrowRoleEvents := narrowTracer.find(t, "ReadIssues", headReadRoleEventsSQL)
	narrowAskTurns := narrowTracer.find(t, "ReadIssues", headReadAskTurnsSQL)
	narrowStatusMarks := narrowTracer.find(t, "ReadIssues", headReadStatusMarksSQL)

	projectTracer := &metricsStatementTracer{}
	projectPool := storetest.Traced(t, database.Pool, projectTracer, nil)
	if _, err := ReadProject(ctx, projectPool, fixture.Project, now); err != nil {
		t.Fatalf("ReadProject: %v", err)
	}
	projectRoleEvents := projectTracer.find(t, "ReadProject", headReadRoleEventsSQL)
	projectAskTurns := projectTracer.find(t, "ReadProject", headReadAskTurnsSQL)
	projectStatusMarks := projectTracer.find(t, "ReadProject", headReadStatusMarksSQL)

	boardTracer := &metricsStatementTracer{}
	boardPool := storetest.Traced(t, database.Pool, boardTracer, nil)
	if _, err := legion.PhaseWorkOf(ctx, boardPool, unobserved); err != nil {
		t.Fatalf("PhaseWorkOf(board): %v", err)
	}
	boardSessionIssues := boardTracer.find(t, "PhaseWorkOf(board)", headReadSessionIssuesSQL)

	// Load main's four frozen SQL texts.
	mainSessionIssuesSQL := readMainStatement(t, "read_session_issues.sql")
	mainRoleEventsSQL := readMainStatement(t, "read_role_events.sql")
	mainAskTurnsSQL := readMainStatement(t, "read_ask_turns.sql")
	mainStatusMarksSQL := readMainStatement(t, "read_status_marks.sql")

	three := &Population{Issues: map[string]*Issue{}}
	for _, key := range threeIssues {
		three.Issues[key] = newIssue(key)
	}
	if err := three.readRoleEvents(ctx, database.Pool, threeIssues); err != nil {
		t.Fatalf("read the three issues' implementer events: %v", err)
	}
	earliest := map[string]time.Time{}
	counts := map[string]int{}
	frozenThree := scanRoleEvents(t, ctx, database.Pool, mainRoleEventsSQL, threeIssues)
	if diff := diffMultiset(firstSessionRows(t, ctx, database.Pool, threeIssues), frozenThree, compareRoleEventRow); diff != "" {
		t.Errorf("the three issues' implementer sessions differ from the frozen query: %s", diff)
	}
	for _, row := range frozenThree {
		counts[row.issue]++
		if at, seen := earliest[row.issue]; !seen || row.firstAt.Before(at) {
			earliest[row.issue] = row.firstAt
		}
	}
	for _, key := range threeIssues {
		if counts[key] != 25 {
			t.Fatalf("%s has %d implementer sessions, want 25", key, counts[key])
		}
		if at, worked := three.Issues[key].FirstRoleEvent["implementer"]; !worked || !at.Equal(earliest[key]) {
			t.Errorf("%s: first implementer event = %v (%t), want the frozen query's %v", key, at, worked, earliest[key])
		}
	}

	// No writes remain in the fixture. Read all nine oracle answers in one main-schema
	// transaction, so dropping and rolling back its two indexes is paid once, not per comparison.
	type mainAnswers struct {
		sessionIssues []sessionIssueRow
		roleEvents    []roleEventRow
		askTurns      []askTurnRow
		statusMarks   []statusMarkRow
	}
	var narrowAnswers, projectAnswers mainAnswers
	var boardAnswer []sessionIssueRow
	runOnMainSchema(t, ctx, database.Pool, func(tx pgx.Tx) {
		narrowAnswers.sessionIssues = scanSessionIssues(t, ctx, tx, mainSessionIssuesSQL, narrowSessionIssues.args...)
		narrowAnswers.roleEvents = scanRoleEvents(t, ctx, tx, mainRoleEventsSQL, narrowRoleEvents.args...)
		narrowAnswers.askTurns = scanAskTurns(t, ctx, tx, mainAskTurnsSQL, append(slices.Clone(narrowAskTurns.args), askTurnEventTypes)...)
		narrowAnswers.statusMarks = scanStatusMarks(t, ctx, tx, mainStatusMarksSQL, narrowStatusMarks.args...)
		projectAnswers.sessionIssues = scanSessionIssues(t, ctx, tx, mainSessionIssuesSQL, projectRoleEvents.args...)
		projectAnswers.roleEvents = scanRoleEvents(t, ctx, tx, mainRoleEventsSQL, projectRoleEvents.args...)
		projectAnswers.askTurns = scanAskTurns(t, ctx, tx, mainAskTurnsSQL, append(slices.Clone(projectAskTurns.args), askTurnEventTypes)...)
		projectAnswers.statusMarks = scanStatusMarks(t, ctx, tx, mainStatusMarksSQL, projectStatusMarks.args...)
		boardAnswer = scanSessionIssues(t, ctx, tx, mainSessionIssuesSQL, boardSessionIssues.args...)
	})

	// Compare each new statement with main's frozen statement across all three key sets.
	compareSessionIssues := func(label string, stmt tracedStatement, want []sessionIssueRow) {
		t.Helper()
		got := scanSessionIssues(t, ctx, database.Pool, stmt.sql, stmt.args...)
		if len(want) == 0 {
			t.Fatalf("%s: main returned 0 rows, fixture is empty", label)
		}
		if diff := diffMultiset(got, want, compareSessionIssueRow); diff != "" {
			t.Errorf("%s: %s", label, diff)
		}
		t.Logf("%s: matched %d (issue, session) pairs", label, len(got))
	}
	compareRoleEvents := func(label string, stmt tracedStatement, want []roleEventRow) {
		t.Helper()
		if len(stmt.args) != 1 {
			t.Fatalf("%s: role query has %d arguments, want one issue-key array", label, len(stmt.args))
		}
		keys, ok := stmt.args[0].([]string)
		if !ok {
			t.Fatalf("%s: role query argument is %T, want []string", label, stmt.args[0])
		}
		got := firstSessionRows(t, ctx, database.Pool, keys)
		if len(want) == 0 {
			t.Fatalf("%s: main returned 0 rows, fixture is empty", label)
		}
		if diff := diffMultiset(got, want, compareRoleEventRow); diff != "" {
			t.Errorf("%s: %s", label, diff)
		}
		t.Logf("%s: matched %d role-event rows", label, len(got))
	}
	compareAskTurns := func(label string, stmt tracedStatement, want []askTurnRow) {
		t.Helper()
		got := scanAskTurns(t, ctx, database.Pool, stmt.sql, stmt.args...)
		if len(want) == 0 {
			t.Fatalf("%s: main returned 0 rows, fixture is empty", label)
		}
		if diff := diffOrderedList(got, want); diff != "" {
			t.Errorf("%s: %s", label, diff)
		}
		t.Logf("%s: matched %d ask-turn rows in order", label, len(got))
	}
	compareStatusMarks := func(label string, stmt tracedStatement, want []statusMarkRow) {
		t.Helper()
		got := scanStatusMarks(t, ctx, database.Pool, stmt.sql, stmt.args...)
		if len(want) == 0 {
			t.Fatalf("%s: main returned 0 rows, fixture is empty", label)
		}
		if diff := diffOrderedList(got, want); diff != "" {
			t.Errorf("%s: %s", label, diff)
		}
		t.Logf("%s: matched %d status-mark rows in order", label, len(got))
	}

	// 1. Narrow pass (ReadIssues: P = placedKeys(scope) for readSessionIssues, Q = scope for the other three).
	compareSessionIssues("ReadIssues/readSessionIssues (P)", narrowSessionIssues, narrowAnswers.sessionIssues)
	compareRoleEvents("ReadIssues/readRoleEvents (Q)", narrowRoleEvents, narrowAnswers.roleEvents)
	compareAskTurns("ReadIssues/readAskTurns (Q)", narrowAskTurns, narrowAnswers.askTurns)
	compareStatusMarks("ReadIssues/readStatusMarks (Q)", narrowStatusMarks, narrowAnswers.statusMarks)

	// 2. Whole project (ReadProject: every key of the project).
	compareSessionIssues("ReadProject/readSessionIssues (all project keys)", tracedStatement{
		sql:  headReadSessionIssuesSQL,
		args: projectRoleEvents.args,
	}, projectAnswers.sessionIssues)
	compareRoleEvents("ReadProject/readRoleEvents", projectRoleEvents, projectAnswers.roleEvents)
	compareAskTurns("ReadProject/readAskTurns", projectAskTurns, projectAnswers.askTurns)
	compareStatusMarks("ReadProject/readStatusMarks", projectStatusMarks, projectAnswers.statusMarks)

	// 3. Board's keys (legion.PhaseWorkOf over the fixture's issues the daemon reports nothing of).
	compareSessionIssues("PhaseWorkOf/readSessionIssues (board unobserved keys)", boardSessionIssues, boardAnswer)

	// Negative controls: every required perturbation must fail the comparison.
	requireDiff := func(name, diff string) {
		t.Helper()
		if diff == "" {
			t.Errorf("control %q matched main's answer; the comparison failed to detect it", name)
			return
		}
		t.Logf("control %q failed the comparison as required: %s", name, diff)
	}

	// Controls for readSessionIssues: drop one row, add a fresh extra row, repeat an existing row.
	for _, ctrl := range []struct {
		name string
		sql  string
	}{
		{"readSessionIssues/drop one row", `with base(issue_key, session_id) as (` + narrowSessionIssues.sql + `) select issue_key, session_id from base offset 1`},
		{"readSessionIssues/add a fresh extra row", `with base(issue_key, session_id) as (` + narrowSessionIssues.sql + `) select issue_key, session_id from base union all select '__extra_issue__', '__extra_session__'`},
		{"readSessionIssues/repeat an existing row", `with base(issue_key, session_id) as (` + narrowSessionIssues.sql + `) select issue_key, session_id from base union all (select issue_key, session_id from base limit 1)`},
	} {
		got := scanSessionIssues(t, ctx, database.Pool, ctrl.sql, narrowSessionIssues.args...)
		requireDiff(ctrl.name, diffMultiset(got, narrowAnswers.sessionIssues, compareSessionIssueRow))
	}

	for _, read := range []struct {
		name string
		stmt tracedStatement
		want []roleEventRow
	}{
		{"issue read", narrowRoleEvents, narrowAnswers.roleEvents},
		{"project read", projectRoleEvents, projectAnswers.roleEvents},
	} {
		for _, ctrl := range []struct {
			name string
			sql  string
		}{
			{"readRoleEvents/drop one row", `with base(issue_key, session_id, first_at) as (` + read.stmt.sql + `) select issue_key, session_id, first_at from base offset 1`},
			{"readRoleEvents/add a fresh extra row", `with base(issue_key, session_id, first_at) as (` + read.stmt.sql + `) select issue_key, session_id, first_at from base union all select '__extra_issue__', '__extra_session__', '2026-11-11T00:00:00Z'::timestamptz`},
			{"readRoleEvents/repeat an existing row", `with base(issue_key, session_id, first_at) as (` + read.stmt.sql + `) select issue_key, session_id, first_at from base union all (select issue_key, session_id, first_at from base limit 1)`},
			{"readRoleEvents/moved first_at", `with base(issue_key, session_id, first_at) as (` + read.stmt.sql + `) select issue_key, session_id, first_at + interval '1 second' from base`},
		} {
			got := scanRoleEvents(t, ctx, database.Pool, ctrl.sql, read.stmt.args...)
			requireDiff(ctrl.name+" ("+read.name+")", diffMultiset(got, read.want, compareRoleEventRow))
		}
	}

	// Controls for readAskTurns: drop one row, add a fresh extra row, repeat an existing row, moved created_at.
	for _, ctrl := range []struct {
		name string
		sql  string
	}{
		{"readAskTurns/drop one row", `with base(issue_key, created_at, type, ask_id, actor_id, actor_kind) as (` + narrowAskTurns.sql + `) select issue_key, created_at, type, ask_id, actor_id, actor_kind from base offset 1`},
		{"readAskTurns/add a fresh extra row", `with base(issue_key, created_at, type, ask_id, actor_id, actor_kind) as (` + narrowAskTurns.sql + `) select issue_key, created_at, type, ask_id, actor_id, actor_kind from base union all select '__extra_issue__', '2026-11-11T00:00:00Z'::timestamptz, 'ask.opened', '__extra_ask__', '__extra_actor__', 'session'`},
		{"readAskTurns/repeat an existing row", `with base(issue_key, created_at, type, ask_id, actor_id, actor_kind) as (` + narrowAskTurns.sql + `) select issue_key, created_at, type, ask_id, actor_id, actor_kind from base union all (select issue_key, created_at, type, ask_id, actor_id, actor_kind from base limit 1)`},
		{"readAskTurns/moved created_at", `with base(issue_key, created_at, type, ask_id, actor_id, actor_kind) as (` + narrowAskTurns.sql + `) select issue_key, created_at + interval '1 second', type, ask_id, actor_id, actor_kind from base`},
	} {
		got := scanAskTurns(t, ctx, database.Pool, ctrl.sql, narrowAskTurns.args...)
		requireDiff(ctrl.name, diffOrderedList(got, narrowAnswers.askTurns))
	}

	// Controls for readStatusMarks: drop one row, add a fresh extra row, repeat an existing row, moved created_at.
	for _, ctrl := range []struct {
		name string
		sql  string
	}{
		{"readStatusMarks/drop one row", `with base(issue_key, created_at, status) as (` + narrowStatusMarks.sql + `) select issue_key, created_at, status from base offset 1`},
		{"readStatusMarks/add a fresh extra row", `with base(issue_key, created_at, status) as (` + narrowStatusMarks.sql + `) select issue_key, created_at, status from base union all select '__extra_issue__', '2026-11-11T00:00:00Z'::timestamptz, 'in_progress'`},
		{"readStatusMarks/repeat an existing row", `with base(issue_key, created_at, status) as (` + narrowStatusMarks.sql + `) select issue_key, created_at, status from base union all (select issue_key, created_at, status from base limit 1)`},
		{"readStatusMarks/moved created_at", `with base(issue_key, created_at, status) as (` + narrowStatusMarks.sql + `) select issue_key, created_at + interval '1 second', status from base`},
	} {
		got := scanStatusMarks(t, ctx, database.Pool, ctrl.sql, narrowStatusMarks.args...)
		requireDiff(ctrl.name, diffOrderedList(got, narrowAnswers.statusMarks))
	}
}
