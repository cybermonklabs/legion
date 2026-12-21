package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// A search at a past time whose exact statement runs past its bound answers the capped read's hits,
// read in a transaction of its own begun after the exact one ended, with a total marked as a lower
// bound, never 503 SEARCH_TIMEOUT (runKeywordSearch, runCappedAtACut). The test holds
// search_text_versions, which both statements read, under an exact bound of 1 s, by keywords alone,
// by words alone (documents and comments, whose statement inlines q), and by issues, comments and
// documents each alone, whose page statement reads the windows' matches of the kinds it ranks and
// no other: the exact statement waits in its transaction until its bound ends it; the capped read
// then waits in a transaction whose start is at least that bound after the exact one's; released,
// the search answers 200 with each hit of the kinds it ranks, the issue, its comment and its spec,
// counted as hits of the capped read and marked.
func TestAPastTimeSearchWhoseExactStatementRunsOutAnswersTheCappedReadMarked(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "CAPAT", "Orrery calibration", "The orrery's gears and the orrery's case.")
	comment := w.comment(t, "The orrery needs oiling before the demonstration.")
	cut := w.cut(t)
	w.fill(t, cut)
	w.served.searchExactRead = time.Second
	hits := map[string]string{"issue": w.issue, "comment": comment, "document": w.spec}
	for _, row := range []struct {
		name  string
		query url.Values
		want  []string
	}{
		{"keywords alone", url.Values{"q": {"orrery"}, "project": {"CAPAT"}, "keywords_only": {"true"}}, []string{"issue", "comment"}},
		{"words alone", url.Values{"q": {"orrery"}, "project": {"CAPAT"}, "kind": {"comment", "document"}}, []string{"comment"}},
		{"issues alone", url.Values{"q": {"orrery"}, "project": {"CAPAT"}, "keywords_only": {"true"}, "kind": {"issue"}}, []string{"issue"}},
		{"comments alone", url.Values{"q": {"orrery"}, "project": {"CAPAT"}, "kind": {"comment"}}, []string{"comment"}},
		{"documents alone", url.Values{"q": {"orrery"}, "project": {"CAPAT"}, "kind": {"document"}}, []string{"document"}},
	} {
		release := holdLock(t, w.database, "lock table search_text_versions in access exclusive mode")
		var began time.Time
		if err := w.database.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&began); err != nil {
			t.Fatalf("read the database's clock: %v", err)
		}
		answered := make(chan *httptest.ResponseRecorder, 1)
		request := searchAs(withAsOf(t, "/api/v1/search/results?"+row.query.Encode(), cut), "alice", "")
		go func() { answered <- serveSearch(w.handler, request) }()
		exact := awaitWaitingSearchAfter(t, w.database, answered, began, "the exact statement")
		capped := awaitWaitingSearchAfter(t, w.database, answered, exact.Add(w.served.searchExactRead), "the capped read")
		release()
		response := awaitResponse(t, answered)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: the search whose exact statement ran out answered %d %s, want 200 with the capped read's hits", row.name, response.Code, response.Body.String())
		}
		answer := decodeBody[displaymodel.SearchResponse](t, response)
		missing := slices.DeleteFunc(slices.Clone(row.want), func(kind string) bool { return answerHas(answer, kind, hits[kind]) })
		if !answer.TotalCapped || answer.Total < len(answer.Results) || len(missing) > 0 || answerHas(answer, "issue", w.issue) != slices.Contains(row.want, "issue") {
			t.Errorf("%s: the search whose exact statement ran out answered %+v, want the hits of %q among %v and the issue %s only if wanted, counted as a lower bound, marked; missing %q",
				row.name, answer, row.want, hits, w.issue, missing)
		}
		t.Logf("%s: the exact statement's transaction began at %s, the capped read's at %s, %s later", row.name, exact, capped, capped.Sub(exact))
	}
}

// answerHas is whether answer holds the hit of kind and id.
func answerHas(answer displaymodel.SearchResponse, kind, id string) bool {
	for _, result := range answer.Results {
		if result.Kind == kind && result.ID == id {
			return true
		}
	}
	return false
}

// awaitWaitingSearchAfter waits until a backend of database waits on a lock in a transaction begun
// after after, and answers that transaction's start. It fails t where the search, whose answer
// comes on answered, answers first. Only the search reads search_text_versions, which the test
// holds, so the backend that waits is the search's.
func awaitWaitingSearchAfter(t *testing.T, database *store.Store, answered <-chan *httptest.ResponseRecorder, after time.Time, what string) time.Time {
	t.Helper()
	return testwait.Until(t, what+" to wait on search_text_versions in a transaction begun after "+after.String(), func() (time.Time, bool) {
		select {
		case response := <-answered:
			t.Fatalf("the search answered %d %s before %s waited on search_text_versions", response.Code, response.Body.String(), what)
		default:
		}
		var started time.Time
		err := database.Pool.QueryRow(context.Background(), `
			select xact_start from pg_stat_activity
			 where datname = current_database() and `+lockwaittest.Waiting+` and xact_start > $1
			 order by xact_start limit 1`, after).Scan(&started)
		if errors.Is(err, pgx.ErrNoRows) {
			return started, false
		}
		if err != nil {
			t.Fatalf("read the backends waiting in a search: %v", err)
		}
		return started, true
	})
}

// A window of the capped read reads its matches through the GIN index of the stored vector ANDed
// with the window's range of store.SearchTextVersionsProjectNewestIndex, in an exact bitmap, so a
// vector is read from TOAST for a match alone (searchAsOfWindowMatchSQL, searchAsOfWindowSettings).
// The fixture is two projects of 4,000 comment versions each, analyzed, each vector of 200 words
// of its own, wide enough to be stored in TOAST, one version in 50 holding the query's word; the
// window is CAPPA's searchAsOfWindowFirst newest versions. The select that runs reads the words
// and the window as two bitmap index scans under a BitmapAnd, its heap blocks all exact, no row
// removed by a recheck of the words, and the statement reads from TOAST at most four blocks for
// each version it answers.
func TestTheCappedReadsWindowReadsItsMatchesThroughTheGINIndexAndItsWindow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	cut := databaseCut(t, database)
	for _, project := range []string{"CAPPA", "CAPPB"} {
		if _, err := database.Pool.Exec(ctx, `insert into search_text_versions (kind, id, project_key, event_id, event_seq, started_at, body, body_from, search)
			select 'comment', gen_random_uuid()::text, $1, n, 1, $2::timestamptz - make_interval(secs => n), t.body, 'row', to_tsvector('english', t.body)
			  from generate_series(1, 4000) n
			  cross join lateral (select case when n % 50 = 0 then 'orrery ' else '' end ||
			                             (select string_agg(md5(n::text || ':' || g::text || $1), ' ') from generate_series(1, 200) g) as body) t`,
			project, cut.Time()); err != nil {
			t.Fatalf("write %s's comment versions: %v", project, err)
		}
	}
	if _, err := database.Pool.Exec(ctx, `analyze search_text_versions`); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	toast := func() int64 {
		for _, statement := range []string{`select pg_stat_force_next_flush()`, `select 1`, `select pg_stat_clear_snapshot()`} {
			if _, err := conn.Exec(ctx, statement); err != nil {
				t.Fatal(err)
			}
		}
		var blocks int64
		if err := conn.QueryRow(ctx, `select coalesce(toast_blks_read, 0) + coalesce(toast_blks_hit, 0) from pg_statio_all_tables
			where relid = 'search_text_versions'::regclass`).Scan(&blocks); err != nil {
			t.Fatal(err)
		}
		return blocks
	}
	versions := store.TextVersions{Cut: cut.Time()}
	var oldest time.Time
	var count int64
	if err := conn.QueryRow(ctx, searchAsOfWindowLowSQL(versions, "comment", true), searchAsOfWindowFirst, "CAPPA").Scan(&oldest, &count); err != nil {
		t.Fatal(err)
	}
	statement, err := asof.Bind(searchAsOfWindowMatchSQL(versions, "comment", true), cut)
	if err != nil {
		t.Fatal(err)
	}
	before := toast()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, setting := range searchAsOfWindowSettings {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatal(err)
		}
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (analyze, buffers, format json) "+statement,
		"orrery", access.VisibilityArgument(everyProjectViewer), oldest, "CAPPA").Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	read := toast() - before
	plan := explaintest.OnePlan(t, raw)
	nodes := explaintest.Nodes(t, plan)
	anded, answered := false, 0.0
	for at, node := range nodes {
		if node.Type == "Limit" && node.Loops > 0 && node.Parent >= 0 && nodes[node.Parent].Type == "Append" {
			answered += node.Rows * node.Loops
		}
		if node.Type != "BitmapAnd" || node.Loops == 0 {
			continue
		}
		indexes := map[string]bool{}
		for _, child := range explaintest.Children(nodes)[at] {
			indexes[nodes[child].Index] = nodes[child].Type == "Bitmap Index Scan"
		}
		anded = anded || indexes["search_text_versions_search"] && indexes[store.SearchTextVersionsProjectNewestIndex]
	}
	if !anded {
		t.Errorf("the window's read does not AND the GIN index with %s:\n%s", store.SearchTextVersionsProjectNewestIndex, explaintest.Outline(t, plan))
	}
	var lossy, rechecked float64
	var walk func(node map[string]any)
	walk = func(node map[string]any) {
		if blocks, ok := node["Lossy Heap Blocks"].(float64); ok {
			lossy += blocks
		}
		if rows, ok := node["Rows Removed by Index Recheck"].(float64); ok {
			rechecked += rows
		}
		if kids, ok := node["Plans"].([]any); ok {
			for _, kid := range kids {
				walk(kid.(map[string]any))
			}
		}
	}
	var root map[string]any
	if err := json.Unmarshal(plan, &root); err != nil {
		t.Fatal(err)
	}
	walk(root)
	if lossy != 0 || rechecked != 0 {
		t.Errorf("the window's bitmap went lossy on %.0f heap blocks and its recheck removed %.0f rows, want an exact bitmap:\n%s", lossy, rechecked, explaintest.Outline(t, plan))
	}
	if answered == 0 || float64(read) > 4*answered {
		t.Errorf("the window's read answered %.0f versions and read %d blocks from TOAST, want at most four for each version it answered", answered, read)
	}
	t.Logf("the window's read answered %.0f versions, read %d blocks from TOAST, lossy blocks %.0f", answered, read, lossy)
}

// A window step of the capped read leaves the transaction's enable_indexscan, enable_seqscan and
// work_mem as it found them, so the page statement after it plans under the transaction's own
// settings, whether the step answered or its window statement ran out of its bound after it set
// searchAsOfWindowSettings (readAsOfWindow). The transaction sets the three first, work_mem to a
// value that is not the server's; in the second row another transaction holds comments, which the
// window statement reads for a comment's delete and the read of the window's start does not.
func TestTheCappedReadsWindowStepLeavesTheTransactionsSettingsAsItFoundThem(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		locked bool
	}{{"answered", false}, {"ran out of its bound", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			cut := databaseCut(t, database)
			if _, err := database.Pool.Exec(ctx, `insert into search_text_versions (kind, id, project_key, event_id, event_seq, started_at, body, body_from, search)
				select 'comment', gen_random_uuid()::text, 'CAPPA', n, 1, $1::timestamptz - make_interval(secs => n), 'orrery ' || n, 'row', to_tsvector('english', 'orrery ' || n)
				  from generate_series(1, 10) n`, cut.Time()); err != nil {
				t.Fatalf("write the comment versions: %v", err)
			}
			versions := store.TextVersions{Cut: cut.Time()}
			parameters := searchParameters{text: "orrery", project: "CAPPA", viewer: everyProjectViewer, versions: &versions}
			tx, err := database.Pool.BeginTx(asof.WithCut(ctx, cut), pgx.TxOptions{AccessMode: pgx.ReadOnly})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			before := map[string]string{"enable_indexscan": "on", "enable_seqscan": "on", "work_mem": "7MB"}
			for name, value := range before {
				if _, err := tx.Exec(ctx, `select set_config($1, $2, true)`, name, value); err != nil {
					t.Fatalf("set %s: %v", name, err)
				}
			}
			if row.locked {
				defer holdLock(t, database, `lock table comments in access exclusive mode`)()
			}
			ids, _, _, err := readAsOfWindow(ctx, tx, parameters, "comment", searchAsOfWindowFirst, time.Second)
			if row.locked != (err != nil) || !row.locked && len(ids) != 10 {
				t.Fatalf("the window step answered %d matches, error %v; want 10 and no error, or an error where comments are held", len(ids), err)
			}
			for name, want := range before {
				var got string
				if err := tx.QueryRow(ctx, `select current_setting($1)`, name).Scan(&got); err != nil {
					t.Fatalf("read %s: %v", name, err)
				}
				if got != want {
					t.Errorf("after the window step %s is %q, want the %q the transaction held before it", name, got, want)
				}
			}
		})
	}
}

// A window of the capped read reads the query as the page statement does: a lowercase or is a word
// and only OR in capitals joins two words as alternatives (searchWebsearchText). The page statement
// keeps each match a window found without testing the words again, so a window that read "orrery
// or quillon" as orrery | quillon would answer a comment that holds orrery alone. Of two comment
// versions, one holding both words and one holding orrery alone, the window keeps the first for
// "orrery or quillon" and both for "orrery OR quillon" (readAsOfWindow).
func TestTheCappedReadsWindowReadsALowercaseOrAsAWord(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	cut := databaseCut(t, database)
	var both, alone string
	if err := database.Pool.QueryRow(ctx, `with written as (
		insert into search_text_versions (kind, id, project_key, event_id, event_seq, started_at, body, body_from, search)
		select 'comment', gen_random_uuid()::text, 'CAPOR', n, 1, $1::timestamptz - make_interval(secs => n), b.body, 'row', to_tsvector('english', b.body)
		  from (values (1, 'the orrery and the quillon'), (2, 'the orrery alone')) as b(n, body)
		returning id, body)
		select (select id from written where body like '%quillon%'), (select id from written where body like '%alone%')`, cut.Time()).Scan(&both, &alone); err != nil {
		t.Fatalf("write the comment versions: %v", err)
	}
	versions := store.TextVersions{Cut: cut.Time()}
	for _, row := range []struct {
		query string
		want  []string
	}{{"orrery or quillon", []string{both}}, {"orrery OR quillon", []string{both, alone}}} {
		tx, err := database.Pool.BeginTx(asof.WithCut(ctx, cut), pgx.TxOptions{AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		parameters := searchParameters{text: row.query, project: "CAPOR", viewer: everyProjectViewer, versions: &versions}
		ids, _, _, err := readAsOfWindow(ctx, tx, parameters, "comment", searchAsOfWindowFirst, time.Minute)
		_ = tx.Rollback(ctx)
		if err != nil {
			t.Fatalf("%q: the window step: %v", row.query, err)
		}
		slices.Sort(ids)
		want := slices.Sorted(slices.Values(row.want))
		if !slices.Equal(ids, want) {
			t.Errorf("%q: the window found %v, want %v (both words %s, orrery alone %s)", row.query, ids, want, both, alone)
		}
	}
}

// While one of the capped read's indexes is missing, or left INVALID by a build that failed, the
// capped read reads each arm's first matches in the order of the GIN indexes instead
// (asOfCappedIndexesReady, searchAsOfCapped), and a search at a past time whose exact statement its
// bound ends, at once on a server whose exact bound is 1 ms, still answers the capped read's hits
// marked as a lower bound. With every index valid, the read walks them newest first. The invalid
// index is a concurrent build whose expression fails on the table's rows, which leaves its index
// INVALID as a build cut short does.
func TestTheCappedReadFallsBackToTheIndexOrderWhileItsIndexIsMissingOrInvalid(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		make       []string
		failing    string
		wantNewest bool
	}{
		{"built", nil, "", true},
		{"missing", []string{"drop index " + store.SearchTextVersionsNewestIndex, "drop index " + store.SearchTextVersionsProjectNewestIndex,
			"drop index " + store.SearchDocumentsNewestIndex}, "", false},
		{"invalid", []string{"drop index " + store.SearchTextVersionsNewestIndex},
			"create index concurrently " + store.SearchTextVersionsNewestIndex + " on search_text_versions ((kind::int))", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			w := newSearchAtCutWorld(t, "CAPFB", "Orrery calibration", "The orrery's gears and the orrery's case.")
			comment := w.comment(t, "The orrery needs oiling before the demonstration.")
			cut := w.cut(t)
			w.fill(t, cut)
			for _, statement := range row.make {
				if _, err := w.database.Pool.Exec(ctx, statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			if row.failing != "" {
				if _, err := w.database.Pool.Exec(ctx, row.failing); err == nil {
					t.Fatalf("%s succeeded, want it to fail on the table's rows", row.failing)
				}
				var valid bool
				if err := w.database.Pool.QueryRow(ctx, `select i.indisvalid from pg_index i join pg_class c on c.oid = i.indexrelid
					where c.relname = $1`, store.SearchTextVersionsNewestIndex).Scan(&valid); err != nil || valid {
					t.Fatalf("the failed build left %s valid %t, %v; want an INVALID index", store.SearchTextVersionsNewestIndex, valid, err)
				}
			}
			newest, err := w.served.asOfCappedIndexesReady(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if newest != row.wantNewest {
				t.Errorf("with the capped read's indexes %s, the capped read reads newest first: %t, want %t", row.name, newest, row.wantNewest)
			}
			w.served.searchExactRead = time.Millisecond
			answer := w.searchAt(t, url.Values{"q": {"orrery"}, "project": {"CAPFB"}, "keywords_only": {"true"}}, cut)
			if !answer.TotalCapped || answer.Total < len(answer.Results) || answer.hit("comment", comment) == nil || answer.hit("issue", w.issue) == nil {
				t.Errorf("with the capped read's indexes %s, the search whose exact statement ran out answered %+v, want the issue %s and the comment %s, marked as a lower bound",
					row.name, answer.SearchResponse, w.issue, comment)
			}
		})
	}
}
