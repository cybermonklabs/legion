package legion

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// phaseWorkDay is the fixture's first moment.
var phaseWorkDay = time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC)

// seedTitledIssueEvent seeds a root issue and one comment event a session wrote on it, stamping the
// given session title, which the phase-work read resolves.
func seedTitledIssueEvent(t *testing.T, database *store.Store, issue string, number int, session, title string) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `insert into issues (key, project_key, number, title, status, rank, created_by, created_at)
		values ($1, 'INFRA', $2, $1, 'in_progress', $1, '{"kind":"user","id":"alice"}'::jsonb, $3)`,
		issue, number, phaseWorkDay); err != nil {
		t.Fatalf("seed issue %s: %v", issue, err)
	}
	actor := `{"kind":"session","id":"` + session + `","origin":{"session_title":"` + title + `"}}`
	if _, err := database.Pool.Exec(ctx, `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		values ($1, 1, 'comment.created', $2::jsonb, '{}'::jsonb, false, $3)`, issue, actor, phaseWorkDay); err != nil {
		t.Fatalf("seed %s's event on %s: %v", session, issue, err)
	}
}

// TestPhaseWorkKeysIgnoresTheLegionDaemonsOwnEvents: PhaseWorkKeys counts an issue as Legion phase
// work when a session titled `Legion <role> · <that issue>` wrote on it. The Legion daemon's own
// session (`legion-daemon:<PROJECT>`) stamps no title, so resolving it would read every event it
// wrote for nothing; readSessionIssues leaves it out before the title read (DaemonSession). This
// seeds the daemon an event carrying a role title for its issue, which the old code would have
// counted, and holds that PhaseWorkKeys does not. Its control is an ordinary session carrying the
// same shape of title on another issue, which PhaseWorkKeys does count.
func TestPhaseWorkKeysIgnoresTheLegionDaemonsOwnEvents(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(context.Background(),
		`insert into projects (key, name, default_assignee) values ('INFRA', 'INFRA', 'alice')`); err != nil {
		t.Fatalf("seed project INFRA: %v", err)
	}
	seedTitledIssueEvent(t, database, "INFRA-9", 9, "legion-daemon:INFRA", "Legion architect · INFRA-9")
	seedTitledIssueEvent(t, database, "INFRA-8", 8, "s-worker", "Legion architect · INFRA-8")

	keys, err := PhaseWorkKeys(context.Background(), database.Pool)
	if err != nil {
		t.Fatalf("read the phase work: %v", err)
	}
	if _, ok := keys["INFRA-8"]; !ok {
		t.Errorf("PhaseWorkKeys left out INFRA-8, whose ordinary session carries an architect title: the control that the title path counts an issue at all (%v)", keys)
	}
	if _, ok := keys["INFRA-9"]; ok {
		t.Errorf("PhaseWorkKeys counted INFRA-9, whose only titled session is the daemon the skip must drop (%v)", keys)
	}
}

// sessionWrote is the condition an event a session wrote on an issue meets: the one main's
// whole-log statement over events reads (mainSessionPairs), which migration 20261204124951's
// triggers keep issue_sessions to.
const sessionWrote = `issue_key is not null and actor->>'kind' = 'session' and actor->>'id' is not null`

// mainSessionPairs is main's whole-log read of the (issue, session) pairs: the distinct pairs of
// the events that meet sessionWrote, which reads every session event of the log.
const mainSessionPairs = `select distinct issue_key, actor->>'id' from events where ` + sessionWrote

func compareSessionIssues(a, b sessionIssue) int {
	return cmp.Or(strings.Compare(a.issue, b.issue), strings.Compare(a.session, b.session))
}

// readMainSessionPairs is what main's whole-log read answered: mainSessionPairs's pairs less the
// daemon's session, sorted.
func readMainSessionPairs(t testing.TB, ctx context.Context, pool *store.Pool) []sessionIssue {
	t.Helper()
	pairs, err := scanSessionIssues(pool.Query(ctx, mainSessionPairs))
	if err != nil {
		t.Fatalf("read the pairs as main's statement over events does: %v", err)
	}
	pairs = slices.DeleteFunc(pairs, func(one sessionIssue) bool { return DaemonSession(one.session) })
	slices.SortFunc(pairs, compareSessionIssues)
	return pairs
}

// requireMainsSessionPairs fails t through Errorf where the whole-log read of the pairs
// (readSessionIssues with no issues) answers other pairs, or other sessions, than main's statement
// over the same events.
func requireMainsSessionPairs(t testing.TB, ctx context.Context, pool *store.Pool) {
	t.Helper()
	want := readMainSessionPairs(t, ctx, pool)
	got, sessions, err := readSessionIssues(ctx, pool, nil)
	if err != nil {
		t.Fatalf("read the pairs of the whole log: %v", err)
	}
	slices.SortFunc(got, compareSessionIssues)
	if !slices.Equal(got, want) {
		t.Errorf("the whole-log read answers the pairs %v; main's statement over events answers %v", got, want)
	}
	var wantSessions []string
	for _, one := range want {
		wantSessions = append(wantSessions, one.session)
	}
	slices.Sort(wantSessions)
	if wantSessions = slices.Compact(wantSessions); !slices.Equal(sessions, wantSessions) {
		t.Errorf("the whole-log read answers the sessions %q; main's statement's pairs name %q", sessions, wantSessions)
	}
}

// TestTheWholeLogReadOfThePairsAnswersMainsStatementOverEvents: the whole-log read of the (issue,
// session) pairs answers what main's statement over events answered (mainSessionPairs, less the
// daemon's session): pairs of events written before the triggers and filled since
// (store.FillIssueSessions), pairs the insert trigger wrote, one event's pair moved to another
// issue and one event's pair deleted, beside an event of no issue, one of a person, one of the
// daemon's session and one of a session with no id. Its control is the same comparison while the
// fill is owed: issue_sessions then lacks the pairs of the events before the triggers, which the
// boot fills before any caller of the read starts, and the check must fail it.
func TestTheWholeLogReadOfThePairsAnswersMainsStatementOverEvents(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	exec := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	exec("seed project INFRA", `insert into projects (key, name, default_assignee) values ('INFRA', 'INFRA', 'alice')`)
	exec("seed INFRA's issues", `insert into issues (key, project_key, number, title, created_by, rank)
		select 'INFRA-' || n, 'INFRA', n, 'INFRA-' || n, '{"kind":"user","id":"alice"}', lpad(n::text, 4, '0')
		  from generate_series(1, 4) n`)
	at := phaseWorkDay
	event := func(issue string, seq int, actor string) {
		t.Helper()
		at = at.Add(time.Minute)
		exec("write event "+issue+"/"+actor, `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			values ($1, $2, 'comment.created', $3::jsonb, '{}', false, $4)`, issue, seq, actor, at)
	}
	session := func(id string) string { return `{"kind":"session","id":"` + id + `"}` }

	exec("disable the insert trigger for the events before it", `alter table events disable trigger events_issue_sessions_inserted`)
	event("INFRA-1", 1, session("s-early"))
	event("INFRA-1", 2, session("s-early"))
	event("INFRA-1", 3, session("s-both"))
	event("INFRA-2", 1, session("s-early"))
	event("INFRA-3", 1, session("legion-daemon:INFRA"))
	event("INFRA-3", 2, `{"kind":"user","id":"alice"}`)
	exec("write a session's event of the project", `insert into events (project_key, seq, type, actor, payload, notify, created_at)
		values ('INFRA', 1, 'comment.created', $1::jsonb, '{}', false, $2)`, session("s-project"), at)
	exec("enable the insert trigger", `alter table events enable trigger events_issue_sessions_inserted`)
	exec("owe the fill of the events before the trigger", `insert into issue_sessions_fill (singleton) select true where exists (select from public.events)`)

	event("INFRA-1", 4, session("s-both"))
	event("INFRA-4", 1, session("s-late"))
	event("INFRA-4", 2, session("s-moved"))
	event("INFRA-4", 3, session("s-gone"))
	event("INFRA-3", 3, `{"kind":"session"}`)
	exec("move s-moved's event to INFRA-2", `update events set issue_key = 'INFRA-2' where issue_key = 'INFRA-4' and seq = 2`)
	exec("delete s-gone's event", `delete from events where issue_key = 'INFRA-4' and seq = 3`)

	explaintest.RequireControlFails(t, "the whole-log read while the fill of the events before the triggers is owed", "the control",
		"a read that lacks the pairs the boot fills from one that holds every pair", nil,
		func(tb testing.TB) { requireMainsSessionPairs(tb, ctx, database.Pool) })
	if _, err := database.FillIssueSessions(ctx); err != nil {
		t.Fatalf("fill issue_sessions for the events before the trigger: %v", err)
	}
	want := []sessionIssue{{"INFRA-1", "s-both"}, {"INFRA-1", "s-early"}, {"INFRA-2", "s-early"}, {"INFRA-2", "s-moved"}, {"INFRA-4", "s-late"}}
	if got := readMainSessionPairs(t, ctx, database.Pool); !slices.Equal(got, want) {
		t.Fatalf("main's statement over the events answers %v, want %v: the comparison must reach a pair of each kind", got, want)
	}
	requireMainsSessionPairs(t, ctx, database.Pool)
}

// TestTheWholeLogReadOfThePairsEndsAtItsBound: the whole-log read of the pairs ends at its own
// bound (sessionPairsBound): while another transaction holds issue_sessions ACCESS EXCLUSIVE, the
// read waits for the table, and PostgreSQL ends it at its statement_timeout with SQLSTATE 57014
// before the client's deadline (sessionPairsDeadline), through PhaseWorkKeys, the call of the
// metrics' whole read of a project. The read runs on a connection that has read the pairs before,
// so its statement is prepared there and waits as it binds, and on one that never read them, so it
// waits as PostgreSQL parses it, in the round trip pgx sends before the one that runs it. The
// caller's context gives up at 6 s, past both, so a read with no bound in force at its wait
// answers its client's end instead.
func TestTheWholeLogReadOfThePairsEndsAtItsBound(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	prepared := storetest.SingleConnection(t, database)
	unprepared := storetest.SingleConnection(t, database)
	if _, err := PhaseWorkKeys(ctx, prepared.Pool); err != nil {
		t.Fatalf("read the phase work before the table is held: %v", err)
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `lock table issue_sessions in access exclusive mode`); err != nil {
		t.Fatalf("hold issue_sessions: %v", err)
	}
	for _, connection := range []struct {
		name   string
		reader *store.Store
	}{
		{"on a connection that prepared it", prepared},
		{"on a connection that never read it", unprepared},
	} {
		caller, cancel := context.WithTimeout(ctx, 6*time.Second)
		started := time.Now()
		_, err := PhaseWorkKeys(caller, connection.reader.Pool)
		elapsed := time.Since(started)
		cancel()
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "57014" || elapsed < sessionPairsBound || elapsed >= sessionPairsDeadline {
			t.Fatalf("the read %s beside the held table answered after %s with %v; want PostgreSQL to end it at its %s bound with 57014, before the client's %s deadline",
				connection.name, elapsed, err, sessionPairsBound, sessionPairsDeadline)
		}
		t.Logf("the read %s ended after %s with %v", connection.name, elapsed, err)
	}
}

// TestTheWholeLogReadOfThePairsReadsEachPairOnceAndNoEvent: the whole-log read of the pairs reads
// issue_sessions alone, each pair once, and no page of events, so what it reads follows the log's
// pairs and not its events: over 40 issues, each written on ten times by each of five sessions
// (2,000 session events, 200 pairs) and ten times by a person, its plan under the planner's own
// settings reads the 200 rows of issue_sessions and touches no more pages than issue_sessions and
// its primary key hold. Its control is main's statement over events (mainSessionPairs), which reads
// every session event, and the check must fail it.
func TestTheWholeLogReadOfThePairsReadsEachPairOnceAndNoEvent(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	exec := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	exec("seed project INFRA", `insert into projects (key, name, default_assignee) values ('INFRA', 'INFRA', 'alice')`)
	exec("seed INFRA's issues", `insert into issues (key, project_key, number, title, created_by, rank)
		select 'INFRA-' || n, 'INFRA', n, 'INFRA-' || n, '{"kind":"user","id":"alice"}', lpad(n::text, 4, '0')
		  from generate_series(1, 40) n`)
	exec("write the session events", `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select 'INFRA-' || i, (s - 1) * 10 + e, 'comment.created', jsonb_build_object('kind', 'session', 'id', 's-' || s), '{}', false,
		       $1::timestamptz + make_interval(mins => (s - 1) * 10 + e)
		  from generate_series(1, 40) i, generate_series(1, 5) s, generate_series(1, 10) e`, phaseWorkDay)
	exec("write the person events", `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select 'INFRA-' || i, 50 + e, 'comment.created', '{"kind":"user","id":"alice"}', '{}', false,
		       $1::timestamptz + make_interval(mins => 50 + e)
		  from generate_series(1, 40) i, generate_series(1, 10) e`, phaseWorkDay)
	exec("analyze", `analyze events, issue_sessions`)
	var pairs, pages float64
	if err := database.Pool.QueryRow(ctx, `
		select count(*), (pg_relation_size('issue_sessions') + pg_relation_size('issue_sessions_pkey')) / current_setting('block_size')::int
		  from issue_sessions`).Scan(&pairs, &pages); err != nil {
		t.Fatalf("count the pairs and the pages that hold them: %v", err)
	}
	if pairs != 200 {
		t.Fatalf("issue_sessions holds %.0f pairs, want the 200 the events name", pairs)
	}
	check := func(tb testing.TB, plan json.RawMessage) {
		tb.Helper()
		var read float64
		for _, scan := range explaintest.ScanReads(tb, plan) {
			if scan.Relation != "issue_sessions" {
				tb.Errorf("%s, want a read of issue_sessions alone:\n%s", scan, explaintest.Outline(tb, plan))
				continue
			}
			read += scan.RowsRead
		}
		if read != pairs {
			tb.Errorf("the read reads %.0f rows of issue_sessions, want each of its %.0f pairs once:\n%s", read, pairs, explaintest.Outline(tb, plan))
		}
		root := explaintest.Nodes(tb, plan)[0]
		if touched := root.SharedHitBlocks + root.SharedReadBlocks; touched > pages {
			tb.Errorf("the read touches %.0f pages, want at most the %.0f of issue_sessions and its primary key:\n%s", touched, pages, explaintest.Outline(tb, plan))
		}
	}
	plan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, everySessionPair, nil)
	check(t, plan)
	explaintest.LogPlan(t, "the whole-log read of the pairs", plan)
	control := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, mainSessionPairs, nil)
	explaintest.RequireControlFails(t, "main's statement over events", "the control", "a read of each pair once from a read of every session event",
		control, func(tb testing.TB) { check(tb, control) })
}
