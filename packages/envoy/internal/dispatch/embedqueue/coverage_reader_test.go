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
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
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

func TestAnAuthorOnlyCommentOrAskCountsForItsAuthorAlone(t *testing.T) {
	t.Parallel()
	const (
		comment     = "19000000-0000-4000-8000-000000000001"
		ask         = "19000000-0000-4000-8000-000000000002"
		commentTwin = "19000000-0000-4000-8000-000000000003"
		askTwin     = "19000000-0000-4000-8000-000000000004"
	)
	reserve := func(t *testing.T, q querier) {
		mustExec(t, q, `update graph_nodes set visibility = 'author' where kind = 'comment' and id = $1 or kind = 'ask' and id = $2`, comment, ask)
	}
	for _, source := range []struct {
		name    string
		reserve func(t *testing.T, database *store.Store)
	}{
		{"its node says so", func(t *testing.T, database *store.Store) { reserve(t, database.Pool) }},
		{"its node says so and no fill has reached its rows", func(t *testing.T, database *store.Store) {
			withTableTriggersOff(t, database, "graph_nodes", func(q querier) { reserve(t, q) })
			var stamped int
			if err := database.Pool.QueryRow(t.Context(), `select (select count(*) from comments where reader_person is not null)
				+ (select count(*) from asks where reader_person is not null)
				+ (select count(*) from embeddings where reader_person is not null)`).Scan(&stamped); err != nil || stamped != 0 {
				t.Fatalf("%d rows carry a reader (%v), want none", stamped, err)
			}
		}},
		{"only its row says so", func(t *testing.T, database *store.Store) {
			mustExec(t, database.Pool, `update comments set reader_person = 'alice' where id = $1`, comment)
			mustExec(t, database.Pool, `update asks set reader_person = 'alice' where id = $1`, ask)
		}},
	} {
		for _, visibility := range []string{"public", "private"} {
			t.Run(source.name+", in a "+visibility+" project", func(t *testing.T) {
				t.Parallel()
				database := storetest.Open(t)
				q := database.Pool
				seedIssue(t, database, "RESERVED", "RESERVED-1", "An issue every caller reads")
				embedRowAs(t, q, "issue", "RESERVED-1", configuredIdentity)
				mustExec(t, q, `update projects set visibility = $1 where key = 'RESERVED'`, visibility)
				fillCounts(t, database)
				requests := openRequestStore(t, database)
				others := map[string]store.Viewer{
					"a full member":          {Sees: []string{"RESERVED"}, Person: "bob", Open: true},
					"the shared agent token": {Sees: []string{"RESERVED"}, Open: true},
					"a limited member":       {Sees: []string{"RESERVED"}, Person: "carol"},
				}
				write := func(commentID, askID string, states ...string) {
					mustExec(t, q, `insert into comments (id, issue_key, author, body)
						values ($1, 'RESERVED-1', '{"kind":"user","id":"alice"}', 'Words of alice')`, commentID)
					mustExec(t, q, `insert into asks (id, issue_key, author, question)
						values ($1, 'RESERVED-1', '{"kind":"user","id":"alice"}', 'A question of alice?')`, askID)
					mustExec(t, q, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
						select kind, id, kind, 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0
						from (values ('comment', $1::text), ('ask', $2::text)) item (kind, id)`, commentID, askID)
					for kind, item := range map[string]string{"comment_block": "comment/" + commentID, "ask_part": "ask/" + askID} {
						for _, state := range states {
							enqueueWindow(t, q, kind, item, state, "Words of alice, "+state, "b1")
						}
					}
				}
				window := func(commentID, askID, state, set string, args ...any) {
					updateRow(t, q, "comment_block", "comment/"+commentID+"#"+state, set, args...)
					updateRow(t, q, "ask_part", "ask/"+askID+"#"+state, set, args...)
				}
				seeded := databaseNow(t, database)
				younger, older := seeded.Add(-2*24*time.Hour), seeded.Add(-9*24*time.Hour)
				write(commentTwin, askTwin, "pending")
				window(commentTwin, askTwin, "pending", `pending_since = $3`, younger)
				write(comment, ask, "pending", "failed", "current")
				window(comment, ask, "pending", `pending_since = $3`, older)
				window(comment, ask, "failed", `dead = true, confirmed_failures = 10, dead_model = $3`, configuredIdentity)
				window(comment, ask, "current", `embedding = $3::vector, model = $4, embedded_hash = content_hash, embedded_at = now()`,
					embed.Literal(oneVector()), configuredIdentity)

				require := func(stage string, viewer store.Viewer, want model.SearchCoverageCounts, oldest time.Time) {
					t.Helper()
					started := databaseNow(t, database)
					report := coverageAs(t, requests, viewer)
					finished := databaseNow(t, database)
					total := model.SearchCoverageCounts{Items: 2*want.Items + 1, Current: 2*want.Current + 1, Failed: 2 * want.Failed, Lacking: 2 * want.Lacking}
					for _, row := range []struct {
						kind      string
						got, want model.SearchCoverageCounts
					}{
						{"comment_block", report.Kinds.CommentBlock, want}, {"ask_part", report.Kinds.AskPart, want}, {"total", report.Total, total},
					} {
						requireAgedFrom(t, stage+", "+row.kind, row.got.OldestLackingSeconds, oldest, started, finished)
						if row.got.OldestLackingSeconds = nil; row.got != row.want {
							t.Errorf("%s, %s = %+v, want %+v", stage, row.kind, row.got, row.want)
						}
					}
				}
				everyItem := model.SearchCoverageCounts{Items: 4, Current: 1, Failed: 1, Lacking: 2}
				twinAlone := model.SearchCoverageCounts{Items: 1, Lacking: 1}
				author := store.Viewer{Sees: []string{"RESERVED"}, Person: "alice", Open: true}
				for name, viewer := range others {
					require(name+" before the items are reserved", viewer, everyItem, older)
				}
				source.reserve(t, database)
				for name, viewer := range others {
					require(name+" once they are reserved for alice", viewer, twinAlone, younger)
				}
				require("alice once they are reserved for her", author, everyItem, older)
			})
		}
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
	indexes := []string{"projects_private", "graph_nodes_author_items", "comments_reader_person", "asks_reader_person"}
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

// EXPLAIN shows the boolean helper's call, not its inner plan. Count table rows and index entries
// together so choosing a different index cannot conceal an unkeyed read.
func sourceRowsRead(t *testing.T, tx pgx.Tx) (rows int64) {
	t.Helper()
	if err := tx.QueryRow(t.Context(), `
		with sources as (select unnest(array['comments', 'asks', 'graph_nodes'])::regclass as source)
		select coalesce(sum(pg_stat_get_xact_tuples_returned(relation) + pg_stat_get_xact_tuples_fetched(relation)), 0)::bigint
		from (select source::oid as relation from sources
		      union all select i.indexrelid from pg_index i join sources on sources.source = i.indrelid) relations`).Scan(&rows); err != nil {
		t.Fatalf("count the source rows the transaction read: %v", err)
	}
	return rows
}

func TestTheSourceCheckOfAWindowReadsItsOwnItemAlone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "MANY", "MANY-1", "An issue with many reserved items")
	const reserved = 500
	const items = `(select n, md5(kind || n)::uuid as id, n % 2 = 0 as reserved from generate_series(1, 2 * $1::int) n)`
	withTriggersOff(t, database, func(q querier) {
		mustExec(t, q, `insert into comments (id, issue_key, author, body, reader_person)
			select id, 'MANY-1', '{"kind":"user","id":"alice"}', 'A comment', case when reserved then 'alice' end
			from (values ('comment')) kinds (kind), lateral `+items+` item`, reserved)
		mustExec(t, q, `insert into asks (id, issue_key, author, question, reader_person)
			select id, 'MANY-1', '{"kind":"user","id":"alice"}', 'A question?', case when reserved then 'alice' end
			from (values ('ask')) kinds (kind), lateral `+items+` item`, reserved)
		mustExec(t, q, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			select kind, id::text, kind, 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0
			from (values ('comment'), ('ask')) kinds (kind), lateral `+items+` item`, reserved)
	})
	for _, statistics := range []string{"none", "analyzed"} {
		if statistics == "analyzed" {
			for _, table := range []string{"comments", "asks", "graph_nodes"} {
				mustMaintain(t, database.Pool, "analyze "+table)
			}
		}
		tx := beginSnapshot(t, database)
		becomeCaller(t, tx, store.Viewer{Sees: []string{"MANY"}, Person: "bob", Open: true})
		for _, window := range []struct {
			kind, item string
			number     int
			visible    bool
		}{
			{"comment_block", "comment", 1, true}, {"comment_block", "comment", 2, false},
			{"ask_part", "ask", 1, true}, {"ask_part", "ask", 2, false},
		} {
			before := sourceRowsRead(t, tx)
			var visible bool
			if err := tx.QueryRow(t.Context(), `select public.dispatch_search_coverage_author_visible($1, $2::text || '/' || md5($2::text || $3::text)::uuid || '#b1')`,
				window.kind, window.item, fmt.Sprint(window.number)).Scan(&visible); err != nil {
				t.Fatalf("check %s %d: %v", window.item, window.number, err)
			}
			if visible != window.visible {
				t.Errorf("statistics %s: %s %d visible=%t, want %t", statistics, window.item, window.number, visible, window.visible)
			}
			if read := sourceRowsRead(t, tx) - before; read > 8 || !window.visible && read == 0 {
				t.Errorf("statistics %s: the check of %s %d read %d source rows and index entries beside %d reserved items of each kind, want its own item's alone",
					statistics, window.item, window.number, read, reserved)
			}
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
	withTableTriggersOff(t, database, "graph_nodes", func(q querier) {
		mustExec(t, q, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			select kind, id, kind, 'author', 'live', now(), jsonb_build_object('kind', 'user', 'id', $3::text), 0
			from (values ('comment', $1::text), ('ask', $2::text)) item (kind, id)`, comment, ask, author)
	})
	fillCounts(t, database)

	for _, function := range []string{
		"dispatch_search_coverage(text)", "dispatch_search_coverage_facts()", "dispatch_search_coverage_author_visible(text,text)",
	} {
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
		union all select row_to_json(c)::text from public.dispatch_search_coverage($1) c
		union all select to_jsonb(public.dispatch_search_coverage_author_visible('comment_block', $2))::text
		union all select to_jsonb(public.dispatch_search_coverage_author_visible('ask_part', $3))::text`,
		configuredIdentity, "comment/"+comment+"#b1", "ask/"+ask+"#b1")
	if err != nil {
		t.Fatal(err)
	}
	output, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(output) != 3 {
		t.Fatalf("request-role helper output %v (%v), want the facts and two boolean decisions, with no kept counts", output, err)
	}
	for _, identity := range []string{comment, ask, author} {
		if strings.Contains(strings.Join(output, "\n"), identity) {
			t.Errorf("request-role helper output enumerates a hidden identity %q: %v", identity, output)
		}
	}
	for _, viewer := range []store.Viewer{{Sees: []string{"SHOWN"}, Person: "bob", Open: true}, {Sees: []string{"HIDDEN"}, Person: author, Open: true}} {
		inSavepoint(t, tx, func(savepoint pgx.Tx) {
			if err := store.SetViewer(t.Context(), savepoint, viewer); err != nil {
				t.Fatal(err)
			}
			var commentVisible, askVisible, invalidVisible bool
			if err := savepoint.QueryRow(t.Context(), `select
				public.dispatch_search_coverage_author_visible('comment_block', $1),
				public.dispatch_search_coverage_author_visible('ask_part', $2),
				public.dispatch_search_coverage_author_visible('not-a-window-kind', $1)`,
				"comment/"+comment+"#b1", "ask/"+ask+"#b1").
				Scan(&commentVisible, &askVisible, &invalidVisible); err != nil {
				t.Fatal(err)
			}
			want := viewer.Person == author
			if commentVisible != want || askVisible != want || invalidVisible {
				t.Errorf("viewer %q: comment=%t ask=%t invalid=%t, want %t %t false", viewer.Person, commentVisible, askVisible, invalidVisible, want, want)
			}
		})
	}
}
