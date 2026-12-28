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

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

type coverageReader func(ctx context.Context, tx pgx.Tx, identity string) (model.SearchCoverage, error)

func readFilteredCoverage(ctx context.Context, tx pgx.Tx, identity string) (model.SearchCoverage, error) {
	return coverageReadWith(ctx, tx, identity, filteredCoverageStatement)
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

func callerRowsOf(t *testing.T, tx pgx.Tx, viewer store.Viewer, identity string, read coverageReader) (rendered []string, byKind map[string]coverageRow) {
	t.Helper()
	inSavepoint(t, tx, func(savepoint pgx.Tx) {
		becomeCaller(t, savepoint, viewer)
		report, err := read(t.Context(), savepoint, identity)
		if err != nil {
			t.Fatalf("read the report as %+v: %v", viewer, err)
		}
		rendered, byKind = reportRowsOf(report)
	})
	return rendered, byKind
}

func openRequestStore(t *testing.T, database *store.Store) *store.Store {
	t.Helper()
	requests, err := store.OpenRequestStore(t.Context(), database)
	if err != nil {
		t.Fatal(err)
	}
	return requests
}

func coverageAs(t *testing.T, requests *store.Store, viewer store.Viewer) model.SearchCoverage {
	t.Helper()
	report, err := Coverage(store.WithViewer(t.Context(), viewer), requests, configuredIdentity)
	if err != nil {
		t.Fatalf("Coverage as %+v: %v", viewer, err)
	}
	return report
}

func TestTheReportIsMainsForEachCredentialWhileEveryProjectIsPublic(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedEveryCoverageState(t, database)
	seedRowsCorpus(t, database, "ROWS", 1, 10)
	q := database.Pool
	const reader = "reader@example.com"
	mustExec(t, q, `insert into people (email, member_kind) values ($1, 'full')`, reader)
	const direct = "29000000-0000-4000-8000-000000000001"
	mustExec(t, q, `insert into messages (id, author, target, body)
		values ($1, '{"kind":"user","id":"alice"}', 'person:alice', 'A message of no project')`, direct)
	enqueueWindow(t, q, "message_block", "message/"+direct, "b1", "A message of no project", "b1")
	const file = "29000000-0000-4000-8000-000000000002"
	mustExec(t, q, `insert into artifacts (id, session_id, slug, name, kind, created_by)
		values ($1, 'placed', 'notes', 'Notes', 'doc', '{"kind":"user","id":"alice"}')`, file)
	mustExec(t, q, `insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 1, '# A file of no project', '[{"kind":"user","id":"alice"}]')`, file)
	mustExec(t, q, `insert into agent_sessions (id, project_key, person) values ('placed', 'ROWS', 'alice')`)
	mustExec(t, q, `insert into route_roster (answered, sessions, sent_at, expires_at)
		values (true, '[{"session_id":"placed"},{"session_id":"never-called-dispatch"}]', now(), now() + interval '5 seconds')`)
	fillCounts(t, database)

	project, session, service := "ROWS", "reader-session", "system:serviceaccount:example:worker"
	listed := []string{project}
	owner := reader
	for _, credential := range []struct {
		name  string
		actor model.Actor
	}{
		{"a browser", model.BrowserActor(reader)},
		{"a personal token that lists a project", model.Actor{Kind: "session", Owner: &owner, Credential: &model.Credential{TokenID: "t", Projects: listed}}},
		{"a person-scoped token", model.Actor{Kind: "user", ID: reader, Act: &model.ActorAct{TokenID: "t"}, Credential: &model.Credential{Projects: listed}}},
		{"a session's broker token", model.Actor{Kind: "session", ID: session, Owner: &owner, Project: &project, Credential: &model.Credential{Session: session, Projects: listed}}},
		{"the shared agent token", model.Actor{Credential: &model.Credential{}}},
		{"a service-account token", model.Actor{Service: &service, Credential: &model.Credential{ServiceAccount: true, Projects: listed}}},
		{"a results token", model.Actor{Project: &project, Credential: &model.Credential{ResultsOnly: true, Projects: listed}}},
	} {
		t.Run(credential.name, func(t *testing.T) {
			tx := beginSnapshot(t, database)
			resolved, err := access.Resolve(t.Context(), tx, credential.actor)
			if err != nil || !resolved.Open || len(resolved.Sees) != 2 {
				t.Fatalf("the credential resolves to %+v (%v), want an unrestricted reader of both projects", resolved, err)
			}
			viewer := store.Viewer{Sees: resolved.Sees, Person: resolved.Person, Session: resolved.Session, HeldTo: resolved.HeldTo, Open: resolved.Open}
			for _, identity := range []string{configuredIdentity, ""} {
				want, kinds := mainRouteRowsOf(t, tx, identity)
				if kinds["session"].items != 2 {
					t.Fatalf("main's statement counts %d sessions, want the 2 listed, one of them with no agent_sessions row", kinds["session"].items)
				}
				for name, read := range map[string]coverageReader{"the caller's report": coverageReadAsCaller, "the filtered count": readFilteredCoverage} {
					if got, _ := callerRowsOf(t, tx, viewer, identity, read); !slices.Equal(got, want) {
						t.Errorf("identity %q: %s differs from main's statement in one snapshot:\n%s:\n  %s\nmain's:\n  %s",
							identity, name, name, strings.Join(got, "\n  "), strings.Join(want, "\n  "))
					}
				}
			}
		})
	}
}

func TestAPrivateProjectHoldsTheReportToTheCallersRows(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	q := database.Pool
	seedIssue(t, database, "SHOWN", "SHOWN-1", "An issue every caller reads")
	embedRowAs(t, q, "issue", "SHOWN-1", configuredIdentity)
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
	const direct = "29000000-0000-4000-8000-000000000001"
	mustExec(t, q, `insert into messages (id, author, target, body)
		values ($1, '{"kind":"user","id":"alice"}', 'person:alice', 'A message of no project')`, direct)
	enqueueWindow(t, q, "message_block", "message/"+direct, "b1", "A message of no project", "b1")
	updateRow(t, q, "message_block", "message/"+direct+"#b1", `dead = true, confirmed_failures = 10, dead_model = $3`, configuredIdentity)
	mustExec(t, q, `insert into agent_sessions (id, project_key, person, target_project_keys) values
		('in-shown', 'SHOWN', 'alice', '{HIDDEN}'), ('in-hidden', 'HIDDEN', 'alice', '{}'), ('unplaced', null, 'bob', '{}')`)
	sessions := []string{"in-shown", "in-hidden", "unplaced", "never-called-dispatch"}
	mustExec(t, q, `insert into route_roster (answered, sessions, sent_at, expires_at)
		select true, jsonb_agg(jsonb_build_object('session_id', id)), now(), now() + interval '5 seconds' from unnest($1::text[]) id`, sessions)
	mustExec(t, q, `update projects set visibility = 'private' where key = 'HIDDEN'`)

	requests := openRequestStore(t, database)
	partial := store.Viewer{Sees: []string{"SHOWN"}, Person: "bob", Open: true}
	if _, err := Coverage(store.WithViewer(t.Context(), partial), requests, configuredIdentity); !errors.Is(err, ErrCoverageNotFilled) {
		t.Errorf("before the first fill Coverage answers %v, want %v", err, ErrCoverageNotFilled)
	}
	fillCounts(t, database)
	mustExec(t, q, `insert into search_coverage_deltas (kind, model, matched, dead, items) values ('issue', '', false, false, 1000)`)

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
	tx := beginSnapshot(t, database)
	_, everyRow := mainRouteRowsOf(t, tx, configuredIdentity)
	limited := maps.Clone(everyRow)
	// Bob is the only person recorded for the unplaced session, which is no proof while its history is incomplete.
	limited["session"] = coverageRow{kind: "session", items: 2}
	messages := everyRow["message_block"]
	messages.items, messages.failed = messages.items-1, messages.failed-1
	limited["message_block"] = messages
	for _, tt := range []struct {
		name     string
		viewer   store.Viewer
		sessions int64
		want     map[string]coverageRow
	}{
		{"a full member who sees every project", store.Viewer{Sees: []string{"HIDDEN", "SHOWN"}, Person: "bob", Open: true}, 4, everyRow},
		{"a limited member who sees every project", store.Viewer{Sees: []string{"HIDDEN", "SHOWN"}, Person: "bob"}, 2, limited},
		{"a full member who sees one project", partial, 3, rows(3, shownIssue, directMessage)},
		{"a limited member who sees one project", store.Viewer{Sees: []string{"SHOWN"}, Person: "bob"}, 1, rows(1, shownIssue)},
		{"a caller who sees nothing", store.Viewer{}, 0, rows(0)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, byKind := callerRowsOf(t, tx, tt.viewer, configuredIdentity, coverageReadAsCaller)
			if !reflect.DeepEqual(byKind, tt.want) {
				t.Errorf("the report counts:\n  %s\nwant %v", strings.Join(got, "\n  "), tt.want)
			}
			viewer := model.Viewer{Sees: tt.viewer.Sees, Person: tt.viewer.Person, Open: tt.viewer.Open, AnyPrivate: true}
			var listed int64
			if err := tx.QueryRow(t.Context(), `select count(*) from (`+access.RosterSessionsSQL+`) listed`, sessions, access.VisibilityArgument(viewer)).Scan(&listed); err != nil || listed != tt.sessions {
				t.Errorf("the session list's own rule shows %d sessions (%v), want %d", listed, err, tt.sessions)
			}
		})
	}
	if got := coverageAs(t, requests, partial); got.Total.Items != 2 || got.Total.Current != 1 || got.Total.Failed != 1 || got.Total.OldestLackingSeconds != nil {
		t.Errorf("the direct call's total = %+v, want the shown issue and the message of no project alone", got.Total)
	}
}

func TestTheKeptCountsFactsReadNoRowInTheUsualCase(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedEveryKind(t, database.Pool, "USUAL")
	mustExec(t, database.Pool, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		select node.kind, 'usual-' || n, node.kind, node.visibility, 'live', now(), '{"kind":"user","id":"alice"}', 0
		from (values ('comment', 'project'), ('ask', 'project'), ('constraint', 'author')) node (kind, visibility), generate_series(1, 30) n`)
	fillCounts(t, database)

	tx := beginSnapshot(t, database)
	becomeCaller(t, tx, store.Viewer{Sees: []string{"USUAL"}, Person: "bob", Open: true})
	reads := func(relation string) (scans, rows int64) {
		t.Helper()
		if err := tx.QueryRow(t.Context(), `select pg_stat_get_xact_numscans(found.oid),
			pg_stat_get_xact_tuples_returned(found.oid) + pg_stat_get_xact_tuples_fetched(found.oid)
			from (select to_regclass($1)::oid as oid) found where found.oid is not null`, "public."+relation).Scan(&scans, &rows); err != nil {
			t.Fatalf("read what the transaction read of %s: %v", relation, err)
		}
		return scans, rows
	}
	indexes := []string{"projects_private"}
	tables := []string{"graph_nodes", "comments", "asks"}
	type read struct{ scans, rows int64 }
	before := map[string]read{}
	for _, relation := range slices.Concat(indexes, tables) {
		scans, rows := reads(relation)
		before[relation] = read{scans, rows}
	}
	if _, err := coverageReadWith(t.Context(), tx, configuredIdentity, keptCoverageStatement); err != nil {
		t.Fatalf("read the kept counts: %v", err)
	}
	for _, relation := range slices.Concat(indexes, tables) {
		scans, rows := reads(relation)
		scans, rows = scans-before[relation].scans, rows-before[relation].rows
		if rows != 0 || slices.Contains(indexes, relation) != (scans > 0) {
			t.Errorf("the kept counts' read scanned %s %d times and read %d of its rows, want each partial index scanned, no table scanned and no row read", relation, scans, rows)
		}
	}
}

func TestTheFilteredCountReadsWindowsThroughBothWindowIndexes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedEveryCoverageState(t, database)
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

func TestCoverageHelpersReturnNoHiddenIdentityToTheRequestRole(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const (
		comment = "39000000-0000-4000-8000-000000000001"
		ask     = "39000000-0000-4000-8000-000000000002"
		author  = "private-author-marker@example.com"
	)
	seedIssue(t, database, "SHOWN", "SHOWN-1", "Shown issue")
	seedIssue(t, database, "HIDDEN", "HIDDEN-1", "Hidden issue")
	mustExec(t, database.Pool, `update projects set visibility = 'private' where key = 'HIDDEN'`)
	mustExec(t, database.Pool, `insert into comments (id, issue_key, author, body)
		values ($1, 'HIDDEN-1', jsonb_build_object('kind', 'user', 'id', $2::text), 'Hidden comment')`, comment, author)
	mustExec(t, database.Pool, `insert into asks (id, issue_key, author, question)
		values ($1, 'HIDDEN-1', jsonb_build_object('kind', 'user', 'id', $2::text), 'Hidden ask?')`, ask, author)
	fillCounts(t, database)

	for _, function := range []string{"dispatch_search_coverage(text)", "dispatch_search_coverage_facts()"} {
		var definer, stable, pinned, request, limited, public bool
		if err := database.Pool.QueryRow(t.Context(), `select p.prosecdef, p.provolatile = 's',
			coalesce(p.proconfig @> array['search_path=pg_catalog, public, pg_temp'], false),
			has_function_privilege('dispatch_app', p.oid, 'EXECUTE'),
			has_function_privilege('dispatch_row_limited', p.oid, 'EXECUTE'),
			exists (select from aclexplode(coalesce(p.proacl, acldefault('f', p.proowner))) granted
				where granted.grantee = 0 and granted.privilege_type = 'EXECUTE')
			from pg_proc p where p.oid = ('public.' || $1)::regprocedure`, function).
			Scan(&definer, &stable, &pinned, &request, &limited, &public); err != nil {
			t.Fatalf("%s: %v", function, err)
		}
		if !definer || !stable || !pinned || !request || limited || public {
			t.Errorf("%s: definer=%t stable=%t pinned=%t request=%t limited=%t public=%t, want true true true true false false",
				function, definer, stable, pinned, request, limited, public)
		}
	}
	tx := beginSnapshot(t, database)
	becomeCaller(t, tx, store.Viewer{Sees: []string{"SHOWN"}, Person: "bob", Open: true})
	var role string
	var hidden int64
	if err := tx.QueryRow(t.Context(), `select current_user,
		(select count(*) from comments where id = $1) + (select count(*) from asks where id = $2)`, comment, ask).
		Scan(&role, &hidden); err != nil || role != store.RequestRole || hidden != 0 {
		t.Fatalf("reader=%q hidden rows=%d (%v), want dispatch_app and no hidden row", role, hidden, err)
	}
	rows, err := tx.Query(t.Context(), `select row_to_json(f)::text from public.dispatch_search_coverage_facts() f
		union all select row_to_json(c)::text from public.dispatch_search_coverage($1) c`,
		configuredIdentity)
	if err != nil {
		t.Fatal(err)
	}
	output, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(output) != 1 {
		t.Fatalf("request-role helper output %v (%v), want the facts alone, with no kept counts", output, err)
	}
	for _, identity := range []string{comment, ask, author} {
		if strings.Contains(strings.Join(output, "\n"), identity) {
			t.Errorf("request-role helper output enumerates a hidden identity %q: %v", identity, output)
		}
	}
}
