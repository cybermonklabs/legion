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

func filteredRowsOf(t *testing.T, tx pgx.Tx, viewer store.Viewer, identity string) (rendered []string) {
	t.Helper()
	inSavepoint(t, tx, func(savepoint pgx.Tx) {
		becomeCaller(t, savepoint, viewer)
		report, err := queryCoverage(t.Context(), savepoint, filteredCoverageStatement, identity)
		if err != nil {
			t.Fatalf("the filtered count as %+v: %v", viewer, err)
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
		if got := filteredRowsOf(t, tx, viewer, identity); !slices.Equal(got, want) {
			t.Errorf("identity %q: the filtered count as a reader of every row differs from main's statement in one snapshot:\n  %s\nmain's:\n  %s",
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

func seedShownRows(t *testing.T, database *store.Store, sessions ...string) {
	t.Helper()
	q := database.Pool
	seedIssue(t, database, "SHOWN", "SHOWN-1", "An issue every caller reads")
	embedRowAs(t, q, "issue", "SHOWN-1", configuredIdentity)
	const direct = "29000000-0000-4000-8000-000000000001"
	mustExec(t, q, `insert into messages (id, author, target, body)
		values ($1, '{"kind":"user","id":"alice"}', 'person:alice', 'A message of no project')`, direct)
	enqueueWindow(t, q, "message_block", "message/"+direct, "b1", "A message of no project", "b1")
	updateRow(t, q, "message_block", "message/"+direct+"#b1", `dead = true, confirmed_failures = 10, dead_model = $3`, configuredIdentity)
	mustExec(t, q, `insert into agent_sessions (id, project_key, person, target_project_keys) values
		('in-shown', 'SHOWN', 'alice', '{}'), ('unplaced', null, 'bob', '{}')`)
	mustExec(t, q, `insert into route_roster (answered, sessions, sent_at, expires_at)
		select true, jsonb_agg(jsonb_build_object('session_id', id)), now(), now() + interval '5 seconds' from unnest($1::text[]) id`,
		append([]string{"in-shown", "unplaced", "never-called-dispatch"}, sessions...))
}

func seedHiddenRows(t *testing.T, database *store.Store) {
	t.Helper()
	q := database.Pool
	seedEveryKind(t, q, "HIDDEN")
	mustExec(t, q, `update embeddings set dead = true, confirmed_failures = 10, dead_model = $1 where kind = 'comment_block'`, configuredIdentity)
	mustExec(t, q, `update embeddings set pending_since = now() - interval '9 days' where kind in ('ask_part', 'message_block')`)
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

func TestAPrivateProjectHoldsTheReportToTheCallersRows(t *testing.T) {
	t.Parallel()
	database, without := storetest.Open(t), storetest.Open(t)
	seedHiddenRows(t, database)
	seedShownRows(t, database, "in-hidden")
	mustExec(t, database.Pool, `update projects set visibility = 'private' where key = 'HIDDEN'`)
	recountCounts(t, database)
	seedShownRows(t, without)
	recountCounts(t, without)

	requests := storetest.Request(t, database)
	partial := store.Viewer{Sees: []string{"SHOWN"}, Person: "bob", Open: true}
	requireRequestRole(t, requests, partial)
	requireCountsWithoutHidden(t, "every report source open to requests", requests, partial, without)
	closeToRequests(t, database, slices.Concat(markTables, keptReportTables, upkeepReportTables)...)
	closeReportFunctions(t, database)
	requireCountsWithoutHidden(t, "every report source closed to requests", requests, partial, without)

	shownIssue := coverageRow{kind: "issue", indexed: true, items: 1, current: 1}
	directMessage := coverageRow{kind: "message_block", indexed: true, items: 1, failed: 1}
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
		tx, err := database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatalf("begin the snapshot main's statement reads: %v", err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		_, byKind := mainRouteRowsOf(t, tx, configuredIdentity)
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
		{"a full member who sees every project", store.Viewer{Sees: []string{"HIDDEN", "SHOWN"}, Person: "bob", Open: true}, everyRow},
		{"a limited member who sees every project", store.Viewer{Sees: []string{"HIDDEN", "SHOWN"}, Person: "bob"}, limitedRows},
		{"a full member who sees one project", partial, func() map[string]coverageRow { return rows(3, shownIssue, directMessage) }},
		{"a limited member who sees one project", store.Viewer{Sees: []string{"SHOWN"}, Person: "bob"}, func() map[string]coverageRow { return rows(1, shownIssue) }},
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
	if got := callerCoverage(t, requests, partial, configuredIdentity); got.Total.Items != 2 || got.Total.Current != 1 || got.Total.Failed != 1 || got.Total.OldestLackingSeconds != nil {
		t.Errorf("the total = %+v, want the shown issue and the message of no project alone", got.Total)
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

func TestAPartialReaderIsRefusedOnceTheKeptRowsAreGone(t *testing.T) {
	t.Parallel()
	database := openHeadCoverage(t)
	seedIssue(t, database, "SHOWN", "SHOWN-1", "An issue every caller reads")
	seedIssue(t, database, "HIDDEN", "HIDDEN-1", "An issue of a private project")
	mustExec(t, database.Pool, `update projects set visibility = 'private' where key = 'HIDDEN'`)
	requests := storetest.Request(t, database)
	for _, viewer := range []store.Viewer{
		{Sees: []string{"SHOWN"}, Person: "bob", Open: true},
		{Sees: []string{"HIDDEN", "SHOWN"}, Person: "bob", Open: true},
	} {
		if _, err := Coverage(callerContext(t, viewer), requests, configuredIdentity); !errors.Is(err, ErrCoverageNotCountedForCaller) {
			t.Errorf("Coverage as %s for %+v without the kept rows answers %v, want %v", store.RequestRole, viewer, err, ErrCoverageNotCountedForCaller)
		}
	}
	ownerReport(t, database, configuredIdentity)
}

func TestTheFilteredCountReadsWindowsThroughBothWindowIndexes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedEveryCoverageState(t, database)
	mustExec(t, database.Pool, `insert into projects (key, name, default_assignee, visibility) values ('HIDDEN', 'Hidden', 'alice', 'private')`)
	mustMaintain(t, database.Pool, `analyze embeddings`)
	for _, profile := range coverageCostProfiles {
		t.Run(profile.name, func(t *testing.T) {
			tx := beginSnapshot(t, database)
			becomeCaller(t, tx, store.Viewer{Sees: []string{"ORCL"}, Person: "bob", Open: true})
			if profile.settings != "" {
				mustExec(t, tx, profile.settings)
			}
			var raw []byte
			if err := tx.QueryRow(t.Context(), `explain (format json) `+filteredCoverageStatement, configuredIdentity).Scan(&raw); err != nil {
				t.Fatalf("explain the filtered count: %v", err)
			}
			plan := explaintest.OnePlan(t, raw)
			scans := explaintest.BitmapHeapScans(t, plan, "embeddings")
			if len(scans) != 1 || !scans[0].OrOf(windowEmbeddedIndex, windowUnembeddedIndex) {
				t.Errorf("the plan reads embeddings by %v, want one Bitmap Heap Scan over a BitmapOr of %s and %s:\n%s",
					scans, windowEmbeddedIndex, windowUnembeddedIndex, plan)
			}
			for _, node := range explaintest.Nodes(t, plan) {
				if node.Relation == "embeddings" && (node.Type == "Seq Scan" || strings.Contains(node.Filter, "text_snapshot")) {
					t.Errorf("the plan tests every window's text: %s (Filter: %s)", fmt.Sprint(node), node.Filter)
				}
			}
		})
	}
}
