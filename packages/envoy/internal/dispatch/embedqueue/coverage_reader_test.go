package embedqueue

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
)

const coverageRoute = "GET /api/v1/search/coverage"

var (
	markTables           = []string{"search_upkeep_marks", "search_upkeep_mark_texts"}
	keptReportTables     = []string{"search_coverage_counts", "search_coverage_deltas"}
	upkeepReportTables   = []string{"embedding_queue", "search_upkeep_counts", "search_upkeep_issues", "search_upkeep_state", "search_upkeep_window_ages"}
	reportOwnerFunctions = []string{"search_upkeep_issue_classes(text[])", "search_upkeep_kept_triggers_stand()"}
)

func closeToRequests(t *testing.T, database *store.Store, tables ...string) {
	t.Helper()
	for _, table := range tables {
		mustExec(t, database.Pool, `revoke select, insert, update, delete on `+table+` from `+store.RequestRole)
		mustExec(t, database.Pool, `alter table `+table+` enable row level security`)
		mustExec(t, database.Pool, `create policy coverage_closed_to_requests on `+table+` to `+store.RequestRole+` using (false)`)
	}
}

func closeReportFunctions(t *testing.T, database *store.Store) {
	t.Helper()
	for _, function := range reportOwnerFunctions {
		mustExec(t, database.Pool, `revoke execute on function `+function+` from public, `+store.RequestRole)
	}
}

func callerContext(t *testing.T, viewer store.Viewer) context.Context {
	return store.WithOwnerRules(store.WithViewer(t.Context(), viewer), coverageRoute, []store.OwnerRule{OwnerReadsSearchCoverage})
}

func everyProjectViewer(t *testing.T, database *store.Store) store.Viewer {
	t.Helper()
	var keys []string
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(key order by key), '{}') from projects`).Scan(&keys); err != nil {
		t.Fatalf("list the projects: %v", err)
	}
	return store.Viewer{Sees: keys, Person: "bob", Open: true}
}

func renderedReport(report model.SearchCoverage) []string {
	rendered, _ := reportRowsOf(report)
	total := coverageRow{kind: "total", indexed: true, items: report.Total.Items, current: report.Total.Current,
		failed: report.Total.Failed, oldest: report.Total.OldestLackingSeconds}
	return append(rendered, fmt.Sprintf("%s lacking=%d", total, report.Total.Lacking))
}

func ownerReport(t *testing.T, database *store.Store, identity string) []string {
	t.Helper()
	report, err := Coverage(t.Context(), database, identity)
	if err != nil {
		t.Fatalf("Coverage as the tables' owner for %q: %v", identity, err)
	}
	return renderedReport(report)
}

func callerCoverage(t *testing.T, requests *store.Store, viewer store.Viewer, identity string) model.SearchCoverage {
	t.Helper()
	report, err := Coverage(callerContext(t, viewer), requests, identity)
	if err != nil {
		t.Fatalf("Coverage as %s for %+v and %q: %v", store.RequestRole, viewer, identity, err)
	}
	return report
}

func requireRequestRole(t *testing.T, requests *store.Store, viewer store.Viewer) {
	t.Helper()
	var role string
	if err := requests.Pool.QueryRow(callerContext(t, viewer), `select current_user`).Scan(&role); err != nil || role != store.RequestRole {
		t.Fatalf("a statement of the request store runs as %q (%v), want %s", role, err, store.RequestRole)
	}
}

var coverageReadNames = map[string]string{
	callerReadsEveryRow:         "callerReadsEveryRow",
	coverageReadStatement:       "coverageReadStatement",
	upkeepCoverageReadStatement: "upkeepCoverageReadStatement",
}

func sentCoverageReads(t *testing.T, sent *storetest.SentStatements, read func()) []string {
	t.Helper()
	from := sent.StatementCount()
	read()
	var names []string
	for _, statement := range sent.StatementsSince(from) {
		if name, ok := coverageReadNames[statement.SQL]; ok {
			names = append(names, name)
		}
	}
	return names
}

func requireOwnersRead(t *testing.T, sent *storetest.SentStatements, requests *store.Store, viewer store.Viewer, read string) {
	t.Helper()
	want := []string{"callerReadsEveryRow", read}
	if got := sentCoverageReads(t, sent, func() { callerCoverage(t, requests, viewer, configuredIdentity) }); !slices.Equal(got, want) {
		t.Errorf("Coverage as %s for %+v sent the statements %v, want %v: the guard, then the owner's read alone", store.RequestRole, viewer, got, want)
	}
}

func requireRefused(t *testing.T, stage string, sent *storetest.SentStatements, requests *store.Store, viewer store.Viewer) {
	t.Helper()
	var err error
	got := sentCoverageReads(t, sent, func() { _, err = Coverage(callerContext(t, viewer), requests, configuredIdentity) })
	if !errors.Is(err, ErrCoverageNotForCaller) {
		t.Errorf("%s: Coverage as %s for %+v answers %v, want %v", stage, store.RequestRole, viewer, err, ErrCoverageNotForCaller)
	}
	if want := []string{"callerReadsEveryRow"}; !slices.Equal(got, want) {
		t.Errorf("%s: Coverage as %s for %+v sent the statements %v, want %v: the guard alone, and no count read", stage, store.RequestRole, viewer, got, want)
	}
}

func requireStillReport(t *testing.T, stage string, want, got func() []string) {
	t.Helper()
	for range 5 {
		before := want()
		read := got()
		if after := want(); !slices.Equal(before, after) {
			continue
		}
		if !slices.Equal(read, before) {
			t.Errorf("%s:\nthe caller's report:\n  %s\nwant:\n  %s", stage, strings.Join(read, "\n  "), strings.Join(before, "\n  "))
		}
		return
	}
	t.Fatalf("%s: the wanted report changed between its two reads in each of 5 tries, so no try compared the caller's report with one that held still", stage)
}

func readWithTheRequestsRights(t *testing.T, requests *store.Store, viewer store.Viewer, statement string, extra ...any) error {
	t.Helper()
	ctx := callerContext(t, viewer)
	tx, err := requests.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin a request transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var role string
	if err := tx.QueryRow(ctx, `select current_user`).Scan(&role); err != nil || role != store.RequestRole {
		t.Fatalf("the request transaction runs as %q (%v), want %s", role, err, store.RequestRole)
	}
	if err := planCoverage(ctx, tx); err != nil {
		t.Fatal(err)
	}
	_, err = queryCoverage(ctx, tx, statement, configuredIdentity, extra...)
	return err
}

func requirePermissionDenied(t *testing.T, stage string, err error, tables ...string) {
	t.Helper()
	for _, table := range tables {
		if err != nil && strings.Contains(err.Error(), "permission denied for table "+table) {
			return
		}
	}
	t.Fatalf("%s: the read with the request's own rights answers %v, want permission denied for one of %v", stage, err, tables)
}

func TestTheReportIsTheOwnersForAReaderOfEveryRow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedEveryCoverageState(t, database)
	seedRowsCorpus(t, database, "ROWS", 1, 10)
	const direct = "29000000-0000-4000-8000-000000000001"
	mustExec(t, database.Pool, `insert into messages (id, author, target, body)
		values ($1, '{"kind":"user","id":"alice"}', 'person:alice', 'A message of no project')`, direct)
	enqueueWindow(t, database.Pool, "message_block", "message/"+direct, "b1", "A message of no project", "b1")
	mustExec(t, database.Pool, `insert into agent_sessions (id, project_key, person) values ('placed', 'ROWS', 'alice')`)
	mustExec(t, database.Pool, `insert into route_roster (answered, sessions, sent_at, expires_at)
		values (true, '[{"session_id":"placed"},{"session_id":"never-called-dispatch"}]', now(), now() + interval '5 seconds')`)
	recountCounts(t, database)
	requireMainsAnswer(t, database, "the kept counts")
	viewer := everyProjectViewer(t, database)

	requests := storetest.Request(t, database)
	requireRequestRole(t, requests, viewer)
	closeToRequests(t, database, slices.Concat(markTables, keptReportTables, upkeepReportTables)...)
	closeReportFunctions(t, database)
	requirePermissionDenied(t, "the kept counts' read", readWithTheRequestsRights(t, requests, viewer, coverageReadStatement), keptReportTables...)
	for _, identity := range []string{configuredIdentity, ""} {
		requireStillReport(t, fmt.Sprintf("identity %q, the kept counts closed to requests", identity),
			func() []string { return ownerReport(t, database, identity) },
			func() []string { return renderedReport(callerCoverage(t, requests, viewer, identity)) })
	}
}

func TestTheReportReadsTheClosedMarksAsTheOwner(t *testing.T) {
	t.Parallel()
	database := openHeadCoverage(t)
	q := database.Pool
	headWindowVector(t, q, "WINDOWS/notes#b1", configuredIdentity, "A window embedded at its text", "2026-12-01T00:00:00Z")
	headWindowVector(t, q, "WINDOWS/notes#b2", foreignIdentity, "A window another identity embedded", "2026-12-01T00:00:00Z")
	seedIssue(t, database, "MARKS", "MARKS-1", "An issue the upkeep has not applied")
	document := seedSpec(t, q, "MARKS", "MARKS-1", "## Summary\n\nThe first text.\n")
	mustExec(t, q, `update artifact_versions set markdown = $2 where artifact_id = $1`, document, "## Summary\n\nThe text changed in place.\n")
	for _, table := range markTables {
		var rows int64
		if err := q.QueryRow(t.Context(), `select count(*) from `+table).Scan(&rows); err != nil || rows == 0 {
			t.Fatalf("%s holds %d rows (%v), want the unapplied marks that the report reads", table, rows, err)
		}
	}
	requireHeadAnswer(t, database, "the unapplied marks")
	viewer := everyProjectViewer(t, database)
	requests := storetest.Request(t, database)
	requireRequestRole(t, requests, viewer)

	closeToRequests(t, database, markTables...)
	requirePermissionDenied(t, "the head's read with the marks closed",
		readWithTheRequestsRights(t, requests, viewer, upkeepCoverageReadStatement, upkeep.OwnSources), markTables...)
	for _, identity := range []string{configuredIdentity, foreignIdentity, ""} {
		requireStillReport(t, fmt.Sprintf("identity %q, the marks closed to requests", identity),
			func() []string { return ownerReport(t, database, identity) },
			func() []string { return renderedReport(callerCoverage(t, requests, viewer, identity)) })
	}

	closeToRequests(t, database, upkeepReportTables...)
	closeReportFunctions(t, database)
	requirePermissionDenied(t, "the head's read with every source closed",
		readWithTheRequestsRights(t, requests, viewer, upkeepCoverageReadStatement, upkeep.OwnSources), slices.Concat(markTables, upkeepReportTables)...)
	for _, identity := range []string{configuredIdentity, ""} {
		requireStillReport(t, fmt.Sprintf("identity %q, every source closed to requests", identity),
			func() []string { return ownerReport(t, database, identity) },
			func() []string { return renderedReport(callerCoverage(t, requests, viewer, identity)) })
	}
}

type coverageWorld struct {
	name        string
	open        func(t *testing.T) (database *store.Store, settle func())
	enqueue     windowEnqueue
	waits       string
	embedIssue  func(t *testing.T, database *store.Store, key string)
	embedWindow func(t *testing.T, q querier, kind, id string)
	sources     []string
	pending     bool
	ownerRead   string
}

func (world coverageWorld) setWindows(t *testing.T, q querier, set, where string, rows int64, args ...any) {
	t.Helper()
	tag, err := q.Exec(context.Background(), `update `+world.waits+` set `+set+` where `+where, args...)
	if err != nil || tag.RowsAffected() != rows {
		t.Fatalf("update %s set %s where %s: %v (rows %d, want %d)", world.waits, set, where, err, tag.RowsAffected(), rows)
	}
}

func (world coverageWorld) failWindow(t *testing.T, q querier, kind, id string) {
	t.Helper()
	world.setWindows(t, q, `dead = true, confirmed_failures = 10, dead_model = $3`, `kind = $1 and id = $2`, 1, kind, id, configuredIdentity)
}

func enqueueHeadWindow(t *testing.T, q querier, kind, ownerKey, suffix, text string, covers ...string) {
	t.Helper()
	mustExec(t, q, `select embedding_windows_enqueue($1, $2, jsonb_build_array(jsonb_build_object('suffix', $3::text, 'text', $4::text, 'covers', $5::text[])))`,
		kind, ownerKey, suffix, text, covers)
}

func storeQueuedWindow(t *testing.T, q querier, kind, id string) {
	t.Helper()
	tag, err := q.Exec(context.Background(), `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash,
			covers, project_key, model, embedding, embedded_at, pending_since)
		select kind, id, text_snapshot, content_hash, content_hash, covers, project_key, $3, $4::vector, now(), pending_since
		from embedding_queue where kind = $1 and id = $2`, kind, id, configuredIdentity, embed.Literal(oneVector()))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("store the vector of the queued window %s %s: %v (rows %d)", kind, id, err, tag.RowsAffected())
	}
	if tag, err = q.Exec(context.Background(), `delete from embedding_queue where kind = $1 and id = $2`, kind, id); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("delete the stored window %s %s from the queue: %v (rows %d)", kind, id, err, tag.RowsAffected())
	}
}

var coverageWorlds = []coverageWorld{
	{
		name: "the kept counts",
		open: func(t *testing.T) (*store.Store, func()) {
			database := storetest.Open(t)
			return database, func() { recountCounts(t, database) }
		},
		enqueue: enqueueWindow,
		waits:   "embeddings",
		embedIssue: func(t *testing.T, database *store.Store, key string) {
			embedRowAs(t, database.Pool, "issue", key, configuredIdentity)
		},
		embedWindow: func(t *testing.T, q querier, kind, id string) { embedRowAs(t, q, kind, id, configuredIdentity) },
		sources:     slices.Concat(markTables, keptReportTables, upkeepReportTables),
		ownerRead:   "coverageReadStatement",
	},
	{
		name:    "the search upkeep",
		open:    openDrainedHeadCoverage,
		enqueue: enqueueHeadWindow,
		waits:   "embedding_queue",
		embedIssue: func(t *testing.T, database *store.Store, key string) {
			withCoverageWrite(t, database, func(tx pgx.Tx) { saveHeadIssueVector(t, tx, key, configuredIdentity) })
		},
		embedWindow: storeQueuedWindow,
		sources:     slices.Concat(markTables, upkeepReportTables),
		pending:     true,
		ownerRead:   "upkeepCoverageReadStatement",
	},
}

const shownWindowNamingHidden = "message/29000000-0000-4000-8000-000000000002#b1"

func seedShownRows(t *testing.T, world coverageWorld, database *store.Store, sessions ...string) {
	t.Helper()
	q := database.Pool
	seedIssue(t, database, "SHOWN", "SHOWN-1", "An issue every caller reads")
	world.embedIssue(t, database, "SHOWN-1")
	const direct = "29000000-0000-4000-8000-000000000001"
	mustExec(t, q, `insert into messages (id, author, target, body)
		values ($1, '{"kind":"user","id":"alice"}', 'person:alice', 'A message of no project')`, direct)
	world.enqueue(t, q, "message_block", "message/"+direct, "b1", "A message of no project", "b1")
	world.failWindow(t, q, "message_block", "message/"+direct+"#b1")
	owner, suffix, _ := strings.Cut(shownWindowNamingHidden, "#")
	const naming = "A message of SHOWN that names HIDDEN-1"
	mustExec(t, q, `insert into messages (id, issue_key, author, body) values ($1, 'SHOWN-1', '{"kind":"user","id":"alice"}', $2)`,
		strings.TrimPrefix(owner, "message/"), naming)
	world.enqueue(t, q, "message_block", owner, suffix, naming, suffix)
	world.embedWindow(t, q, "message_block", shownWindowNamingHidden)
	mustExec(t, q, `insert into agent_sessions (id, project_key, person, target_project_keys) values
		('in-shown', 'SHOWN', 'alice', '{}'), ('unplaced', null, 'bob', '{}')`)
	mustExec(t, q, `insert into route_roster (answered, sessions, sent_at, expires_at)
		select true, jsonb_agg(jsonb_build_object('session_id', id)), now(), now() + interval '5 seconds' from unnest($1::text[]) id`,
		append([]string{"in-shown", "unplaced", "never-called-dispatch"}, sessions...))
}

func seedHiddenRows(t *testing.T, world coverageWorld, database *store.Store) {
	t.Helper()
	q := database.Pool
	seedEveryKindWith(t, q, "HIDDEN", world.enqueue)
	world.setWindows(t, q, `dead = true, confirmed_failures = 10, dead_model = $1`, `kind = 'comment_block'`, 1, configuredIdentity)
	world.setWindows(t, q, `pending_since = now() - interval '9 days'`, `kind in ('ask_part', 'message_block')`, 3)
	seedComponentsArchitecture(t, q, "HIDDEN", 900)
	insertComponent(t, q, "HIDDEN", "navigation", 900)
	mustExec(t, q, `insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id,
			check_version, check_sha256, role, commit_sha, verdict, actor)
		select 'HIDDEN-1', 'HIDDEN-1', id, 'k1', 1, 'a-check-sha', 'tester', repeat('a', 40), 'pass', '{"kind":"user","id":"alice"}'
		from artifacts where project_key = 'HIDDEN'`)
	mustExec(t, q, `insert into handoffs (issue_key, phase, version, body, author)
		values ('HIDDEN-1', 'implement', 1, '{}', '{"kind":"user","id":"alice"}')`)
	mustExec(t, q, `insert into agent_sessions (id, project_key, person, target_project_keys) values ('in-hidden', 'HIDDEN', 'alice', '{}')`)
}

func TestAPrivateProjectHoldsTheReportToTheCallersRows(t *testing.T) {
	t.Parallel()
	for _, world := range coverageWorlds {
		t.Run(world.name, func(t *testing.T) {
			t.Parallel()
			requireTheCallersRowsIn(t, world)
		})
	}
}

func requireTheCallersRowsIn(t *testing.T, world coverageWorld) {
	t.Helper()
	database, settle := world.open(t)
	seedHiddenRows(t, world, database)
	seedShownRows(t, world, database, "in-hidden")
	mustExec(t, database.Pool, `update projects set visibility = 'private' where key = 'HIDDEN'`)
	var private bool
	if err := database.Pool.QueryRow(t.Context(), `select public.dispatch_privacy_active()`).Scan(&private); err != nil || !private {
		t.Fatalf("dispatch_privacy_active() answers %v (%v) with HIDDEN private, want true", private, err)
	}

	sent := &storetest.SentStatements{}
	requests := storetest.Request(t, storetest.SentStore(t, database, sent))
	every := store.Viewer{Sees: []string{"HIDDEN", "SHOWN"}, Person: "bob", Open: true}
	requireRequestRole(t, requests, every)
	refused := []struct {
		name   string
		viewer store.Viewer
	}{
		{"a restricted member who sees every project", store.Viewer{Sees: []string{"HIDDEN", "SHOWN"}, Person: "bob"}},
		{"an open member who sees one project", store.Viewer{Sees: []string{"SHOWN"}, Person: "bob", Open: true}},
		{"a restricted member who sees one project", store.Viewer{Sees: []string{"SHOWN"}, Person: "bob"}},
		{"a caller who sees nothing", store.Viewer{}},
	}
	requireTheOwnersReportFor := func(stage string, viewer store.Viewer) {
		t.Helper()
		requireStillReport(t, fmt.Sprintf("%s: the report as %s for %+v", stage, store.RequestRole, viewer),
			func() []string { return ownerReport(t, database, configuredIdentity) },
			func() []string { return renderedReport(callerCoverage(t, requests, viewer, configuredIdentity)) })
		requireOwnersRead(t, sent, requests, viewer, world.ownerRead)
	}
	requireOneAnswerEach := func(stage string) {
		t.Helper()
		requireTheOwnersReportFor(stage, every)
		for _, caller := range refused {
			requireRefused(t, stage+", "+caller.name, sent, requests, caller.viewer)
		}
	}
	if world.pending {
		requireOneAnswerEach("the marks not applied yet")
	}
	settle()
	requireOneAnswerEach("every report source open to requests")
	closeToRequests(t, database, world.sources...)
	closeReportFunctions(t, database)
	requireOneAnswerEach("every report source closed to requests")

	mustExec(t, database.Pool, `insert into projects (key, name, default_assignee, visibility) values ('LATER', 'Later', 'alice', 'private')`)
	requireRefused(t, "LATER made private, which the open member does not see", sent, requests, every)
	requireTheOwnersReportFor("LATER made private", store.Viewer{Sees: []string{"HIDDEN", "LATER", "SHOWN"}, Person: "bob", Open: true})
}

func TestTheReportRefusesARouteThatDoesNotDeclareItsOwnerRule(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedEveryKind(t, database.Pool, "RULES")
	recountCounts(t, database)
	undeclared := store.WithOwnerRules(t.Context(), "GET /a route of this test", nil)
	if _, err := Coverage(undeclared, database, configuredIdentity); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Errorf("Coverage on a route that declares no owner rule answers %v, want %v", err, store.ErrOwnerRuleNotDeclared)
	}
	viewer := everyProjectViewer(t, database)
	requests := storetest.Request(t, database)
	if _, err := Coverage(store.WithOwnerRules(store.WithViewer(t.Context(), viewer), "GET /a route of this test", nil), requests, configuredIdentity); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Errorf("Coverage as %s on a route that declares no owner rule answers %v, want %v", store.RequestRole, err, store.ErrOwnerRuleNotDeclared)
	}
	if _, err := Coverage(callerContext(t, viewer), requests, configuredIdentity); err != nil {
		t.Errorf("Coverage as %s on a route that declares %q answers %v, want the report", store.RequestRole, OwnerReadsSearchCoverage, err)
	}
}
