package embedqueue

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/explaintest"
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

func beginSnapshot(t *testing.T, database *store.Store) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin the snapshot every side reads: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func becomeCaller(t *testing.T, tx pgx.Tx, viewer store.Viewer) {
	t.Helper()
	if err := store.SetViewer(t.Context(), tx, viewer); err != nil {
		t.Fatalf("set the viewer: %v", err)
	}
	mustExec(t, tx, `set local role `+store.RequestRole)
	if err := planCoverage(t.Context(), tx); err != nil {
		t.Fatal(err)
	}
}

func callerRowsOf(t *testing.T, tx pgx.Tx, viewer store.Viewer, identity string, read callerCoverageRead) (rendered []string) {
	t.Helper()
	inSavepoint(t, tx, func(savepoint pgx.Tx) {
		becomeCaller(t, savepoint, viewer)
		report, err := read.query(t.Context(), savepoint, identity)
		if err != nil {
			t.Fatalf("the caller's count as %+v: %v", viewer, err)
		}
		rendered, _ = reportRowsOf(report)
	})
	return rendered
}

func upkeepRowsOf(t *testing.T, tx pgx.Tx, identity string) (rendered []string) {
	t.Helper()
	inSavepoint(t, tx, func(savepoint pgx.Tx) {
		mustExec(t, savepoint, coverageSettings)
		if err := planUpkeepCoverage(t.Context(), savepoint); err != nil {
			t.Fatal(err)
		}
		report, err := queryCoverage(t.Context(), savepoint, upkeepCoverageReadStatement, identity, upkeep.OwnSources)
		if err != nil {
			t.Fatalf("the search upkeep's own read for %q: %v", identity, err)
		}
		rendered, _ = reportRowsOf(report)
	})
	return rendered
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

	tx := beginSnapshot(t, database)
	for _, identity := range []string{configuredIdentity, ""} {
		want, kinds := mainRouteRowsOf(t, tx, identity)
		if kinds["session"].items != 2 {
			t.Fatalf("main's statement counts %d sessions, want the 2 listed", kinds["session"].items)
		}
		if got := callerRowsOf(t, tx, viewer, identity, keptCallerCoverage); !slices.Equal(got, want) {
			t.Errorf("identity %q: the caller's kept count as a reader of every row differs from main's statement in one snapshot:\n  %s\nmain's:\n  %s",
				identity, strings.Join(got, "\n  "), strings.Join(want, "\n  "))
		}
	}
	_ = tx.Rollback(t.Context())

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

	tx := beginSnapshot(t, database)
	for _, identity := range []string{configuredIdentity, foreignIdentity, ""} {
		want := upkeepRowsOf(t, tx, identity)
		if got := callerRowsOf(t, tx, viewer, identity, upkeepCallerCoverage); !slices.Equal(got, want) {
			t.Errorf("identity %q: the caller's upkeep count as a reader of every row differs from the upkeep's own read in one snapshot:\n  %s\nthe upkeep's:\n  %s",
				identity, strings.Join(got, "\n  "), strings.Join(want, "\n  "))
		}
	}
	_ = tx.Rollback(t.Context())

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
	withTableTriggersOff(t, database, "embeddings", func(q querier) {
		mustExec(t, q, `update embeddings set target_project_keys = '{HIDDEN}' where kind = 'message_block' and id = $1`, shownWindowNamingHidden)
	})
	var project string
	var targets []string
	if err := q.QueryRow(t.Context(), `select coalesce(subject_project, ''), target_project_keys from embeddings
		where kind = 'message_block' and id = $1`, shownWindowNamingHidden).Scan(&project, &targets); err != nil || project != "SHOWN" || !slices.Equal(targets, []string{"HIDDEN"}) {
		t.Fatalf("the window %s is of project %q and names %v (%v), want SHOWN's window that names HIDDEN", shownWindowNamingHidden, project, targets, err)
	}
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

func requireCountsWithoutHidden(t *testing.T, stage string, requests *store.Store, viewer store.Viewer, without *store.Store) {
	t.Helper()
	if got, want := renderedReport(callerCoverage(t, requests, viewer, configuredIdentity)), ownerReport(t, without, configuredIdentity); !slices.Equal(got, want) {
		t.Errorf("%s: the report as %s for %+v differs from the owner's report of a database without HIDDEN's rows:\n  %s\nwant:\n  %s",
			stage, store.RequestRole, viewer, strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

func policyRowsOf(t *testing.T, requests *store.Store, viewer store.Viewer, kind, id string) int64 {
	t.Helper()
	var rows int64
	if err := requests.Pool.QueryRow(callerContext(t, viewer), `select count(*) from embeddings where kind = $1 and id = $2`, kind, id).Scan(&rows); err != nil {
		t.Fatalf("read %s %s through the row policy as %+v: %v", kind, id, viewer, err)
	}
	return rows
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
	without, settleWithout := world.open(t)
	seedHiddenRows(t, world, database)
	seedShownRows(t, world, database, "in-hidden")
	mustExec(t, database.Pool, `update projects set visibility = 'private' where key = 'HIDDEN'`)
	seedShownRows(t, world, without)

	requests := storetest.Request(t, database)
	partial := store.Viewer{Sees: []string{"SHOWN"}, Person: "bob", Open: true}
	every := store.Viewer{Sees: []string{"HIDDEN", "SHOWN"}, Person: "bob", Open: true}
	requireRequestRole(t, requests, partial)
	if hidden, shown := policyRowsOf(t, requests, partial, "message_block", shownWindowNamingHidden),
		policyRowsOf(t, requests, every, "message_block", shownWindowNamingHidden); hidden != 0 || shown != 1 {
		t.Fatalf("the row policy of embeddings shows SHOWN's window that names HIDDEN %d times to %+v and %d times to %+v, want 0 and 1",
			hidden, partial, shown, every)
	}
	if world.pending {
		requireCountsWithoutHidden(t, "the marks not applied yet", requests, partial, without)
	}
	settle()
	settleWithout()
	requireCountsWithoutHidden(t, "every report source open to requests", requests, partial, without)
	closeToRequests(t, database, world.sources...)
	closeReportFunctions(t, database)
	requireCountsWithoutHidden(t, "every report source closed to requests", requests, partial, without)

	shownIssue := coverageRow{kind: "issue", indexed: true, items: 1, current: 1}
	shownMessages := coverageRow{kind: "message_block", indexed: true, items: 2, current: 1, failed: 1}
	projectMessages := coverageRow{kind: "message_block", indexed: true, items: 1, current: 1}
	rows := func(sessions int64, covered ...coverageRow) map[string]coverageRow {
		byKind := map[string]coverageRow{"session": {kind: "session", items: sessions}}
		for _, kind := range []string{"component", "document_version", "result", "handoff"} {
			byKind[kind] = coverageRow{kind: kind}
		}
		for _, row := range covered {
			byKind[row.kind] = row
		}
		return byKind
	}
	everyRow := func() map[string]coverageRow {
		report, err := Coverage(t.Context(), database, configuredIdentity)
		if err != nil {
			t.Fatalf("Coverage as the tables' owner: %v", err)
		}
		_, byKind := reportRowsOf(report)
		return byKind
	}
	limitedRows := func() map[string]coverageRow {
		limited := maps.Clone(everyRow())
		limited["session"] = coverageRow{kind: "session", items: 2}
		messages := limited["message_block"]
		messages.items, messages.failed = messages.items-1, messages.failed-1
		limited["message_block"] = messages
		return limited
	}
	for _, tt := range []struct {
		name   string
		viewer store.Viewer
		want   func() map[string]coverageRow
	}{
		{"a full member who sees every project", every, everyRow},
		{"a limited member who sees every project", store.Viewer{Sees: []string{"HIDDEN", "SHOWN"}, Person: "bob"}, limitedRows},
		{"a full member who sees one project", partial, func() map[string]coverageRow { return rows(3, shownIssue, shownMessages) }},
		{"a limited member who sees one project", store.Viewer{Sees: []string{"SHOWN"}, Person: "bob"}, func() map[string]coverageRow { return rows(1, shownIssue, projectMessages) }},
		{"a caller who sees nothing", store.Viewer{}, func() map[string]coverageRow { return rows(0) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			render := func(byKind map[string]coverageRow) []string {
				rendered := make([]string, 0, len(byKind))
				for _, row := range byKind {
					rendered = append(rendered, row.String())
				}
				slices.Sort(rendered)
				return rendered
			}
			requireStillReport(t, "the report as "+store.RequestRole,
				func() []string { return render(tt.want()) },
				func() []string {
					_, byKind := reportRowsOf(callerCoverage(t, requests, tt.viewer, configuredIdentity))
					return render(byKind)
				})
		})
	}
	if got := callerCoverage(t, requests, partial, configuredIdentity); got.Total.Items != 3 || got.Total.Current != 2 || got.Total.Failed != 1 || got.Total.OldestLackingSeconds != nil {
		t.Errorf("the total = %+v, want SHOWN's issue, SHOWN's window that names HIDDEN and the message of no project alone", got.Total)
	}
	if !reflect.DeepEqual(everyRow()["component"], coverageRow{kind: "component", items: 1}) {
		t.Errorf("the owner counts %v, want HIDDEN's component, so that the callers above had a row to leave out", everyRow()["component"])
	}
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

var callerCountFunctions = []struct {
	name string
	args []any
}{
	{"dispatch_search_coverage_viewer_kept", []any{configuredIdentity}},
	{"dispatch_search_coverage_viewer_upkeep", []any{configuredIdentity, upkeep.OwnSources}},
}

func TestTheCallersCountsReadWindowsThroughBothWindowIndexes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedEveryCoverageState(t, database)
	mustExec(t, database.Pool, `insert into projects (key, name, default_assignee, visibility) values ('HIDDEN', 'Hidden', 'alice', 'private')`)
	mustMaintain(t, database.Pool, `analyze embeddings`)
	for _, function := range callerCountFunctions {
		var body string
		if err := database.Pool.QueryRow(t.Context(), `select prosrc from pg_catalog.pg_proc
			where pronamespace = 'public'::regnamespace and proname = $1 and prosecdef`, function.name).Scan(&body); err != nil {
			t.Fatalf("read the statement of %s, which runs as its owner: %v", function.name, err)
		}
		for _, profile := range coverageCostProfiles {
			t.Run(function.name+", "+profile.name, func(t *testing.T) {
				tx := beginSnapshot(t, database)
				if err := store.SetViewer(t.Context(), tx, store.Viewer{Sees: []string{"ORCL"}, Person: "bob", Open: true}); err != nil {
					t.Fatalf("set the viewer: %v", err)
				}
				if err := planCoverage(t.Context(), tx); err != nil {
					t.Fatal(err)
				}
				if profile.settings != "" {
					mustExec(t, tx, profile.settings)
				}
				var raw []byte
				if err := tx.QueryRow(t.Context(), `explain (format json) `+body, function.args...).Scan(&raw); err != nil {
					t.Fatalf("explain the statement of %s: %v", function.name, err)
				}
				plan := explaintest.OnePlan(t, raw)
				var windows int
				for _, scan := range explaintest.BitmapHeapScans(t, plan, "embeddings") {
					if scan.OrOf(windowEmbeddedIndex, windowUnembeddedIndex) {
						windows++
					}
				}
				if windows != 1 {
					t.Errorf("the plan holds %d Bitmap Heap Scans of embeddings over a BitmapOr of %s and %s, want one:\n%s",
						windows, windowEmbeddedIndex, windowUnembeddedIndex, plan)
				}
				for _, node := range explaintest.Nodes(t, plan) {
					if node.Relation == "embeddings" && (node.Type == "Seq Scan" || strings.Contains(node.Filter, "text_snapshot")) {
						t.Errorf("the plan tests every window's text: %s (Filter: %s)", fmt.Sprint(node), node.Filter)
					}
				}
			})
		}
	}
}
