//go:build testhooks

package search_test

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func fillSearchVectors(t testing.TB, database *store.Store) {
	t.Helper()
	if err := api.FillSearchVectorsPassForTest(t.Context(), database.Pool, time.Hour, math.MaxInt64); err != nil {
		t.Fatalf("fill the search vectors: %v", err)
	}
	var ready bool
	if err := database.Pool.QueryRow(t.Context(), `select search_vectors_ready()`).Scan(&ready); err != nil || !ready {
		t.Fatalf("the search vectors are ready %t after their fill (%v)", ready, err)
	}
}

func TestASearchAtACutReadsPastTheCopiedTextsItComparesFirst(t *testing.T) {
	t.Parallel()
	const project, title, spec = "ASPF", "Rig the schooner", "The rigging plan."
	w := newSearchAtCutWorldWith(t, testserver.TestServerOptions{CutStatementBound: apitest.PastTheRun}, project, title, spec)
	hidden, past := w.Message(t, "The anchor chain is rusted."), w.Message(t, "The sails are mended.")
	w.embedPost(t, "message", hidden, apitest.AngledVector(0.9, 2))
	w.embedPost(t, "message", past, apitest.AngledVector(0.6, 3))
	w.embedder.Vectors[apitest.IssueEmbeddingText(title, spec)] = apitest.AngledVector(0.6, 4)
	apitest.ProcessAllPending(t, w.database, w.embedder)
	w.Settle(t)
	apitest.ReserveForItsAuthor(t, w.database, "message", hidden)
	crowdOneItemsWindows(t, w.database, w.embedder, "message", "message/"+hidden, project, core.SearchNearestFirstPostsForTest, apitest.AngledVector(0.9, 2))
	if _, err := w.database.Pool.Exec(t.Context(), `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, project_key)
		select 'issue', $1 || '-' || n, 'text', 'hash', 'hash', $2, $3::vector, now(), $1 from generate_series(100001, 100000 + $4) n`,
		project, w.embedder.Identity(), embed.Literal(apitest.AngledVector(0.9, 5)), core.SearchNearestFirstIssuesForTest); err != nil {
		t.Fatal(err)
	}
	cut := w.Cut(t)
	w.Fill(t, cut)
	fillSearchVectors(t, w.database)
	for _, scope := range []string{"", project} {
		query := meaning(searchAtCutQuery)
		if scope != "" {
			query.Set("project", scope)
		}
		for _, reader := range []string{"alice", "bob"} {
			at := w.searchAtAs(t, query, cut, reader)
			if at.Degraded != "" || at.hit("issue", w.issue) == nil {
				t.Errorf("the search of the project %q at the cut as %s is degraded %q and answers %+v, want the issue that %d texts of no issue stand before",
					scope, reader, at.Degraded, at.Results, core.SearchNearestFirstIssuesForTest)
			}
			if found := at.hit("message", past) != nil; found != (reader == "bob") {
				t.Errorf("the search of the project %q at the cut as %s finds the message past %d windows of one that alice alone may see: %t",
					scope, reader, core.SearchNearestFirstPostsForTest, found)
			}
		}
	}
}

func TestTheMaintenancePassFillsTheSearchVectorsInSteps(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	exec := func(sql string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	copies := func() (count int, ready bool) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select (select count(*) from search_vectors), search_vectors_ready()`).Scan(&count, &ready); err != nil {
			t.Fatal(err)
		}
		return count, ready
	}
	exec(`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at)
		select 'issue', 'STEP-' || n, 'text', 'hash', 'hash', 'model', array_fill(0.1::real, array[1536])::vector, now() from generate_series(1000, 1449) n`)
	exec(`update search_vectors_fill set kind = 'issue', triggers = null`)
	if _, err := store.StartSearchVectorsFill(ctx, database.Pool); err != nil {
		t.Fatal(err)
	}
	exec(`update search_vectors_fill set kind = 'issue'`)
	for _, want := range []int{200, 400, 450} {
		if err := api.FillSearchVectorsPassForTest(ctx, database.Pool, time.Hour, 1); err != nil {
			t.Fatal(err)
		}
		if count, ready := copies(); count != want || ready {
			t.Fatalf("after a pass that may write one batch the copy holds %d texts and is ready %t, want %d of the 450 and not ready", count, ready, want)
		}
	}
	api.MaintenancePassForTest(ctx, database.Pool)
	if count, ready := copies(); count != 450 || !ready {
		t.Fatalf("after a maintenance pass the copy holds %d texts and is ready %t, want 450 and ready", count, ready)
	}

	exec(`alter table embeddings disable trigger search_vectors_delete; delete from embeddings where id = 'STEP-1000'`)
	if _, ready := copies(); ready {
		t.Error("the copy is ready with a trigger switched off")
	}
	api.MaintenancePassForTest(ctx, database.Pool)
	if count, ready := copies(); count != 449 || !ready {
		t.Errorf("after the maintenance pass that follows a delete past the triggers the copy holds %d texts and is ready %t, want 449 and ready", count, ready)
	}
}

func TestASearchRequestAtACutReadsTheSearchVectors(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "SVREQ", "Tide tables", "The harbour keeps a tide table.")
	message := w.Message(t, "The ferry leaves at noon.")
	w.Settle(t)
	w.embedPost(t, "message", message, apitest.AngledVector(0.9, 2))
	apitest.ProcessAllPending(t, w.database, w.embedder)
	cut := w.Cut(t)
	w.Fill(t, cut)
	fillSearchVectors(t, w.database)
	found := func() bool {
		t.Helper()
		answer := w.searchAt(t, meaning(searchAtCutQuery), cut)
		if answer.Degraded != "" {
			t.Fatalf("the search answers degraded %q, want a search by meaning", answer.Degraded)
		}
		return answer.hit("message", message) != nil
	}
	if !found() {
		t.Fatal("a search over the filled copy misses the message")
	}
	if tag, err := w.database.Pool.Exec(t.Context(), `delete from search_vectors where kind = 'message_block'`); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("take the message out of the copy: %d rows, %v; want 1", tag.RowsAffected(), err)
	}
	if found() {
		t.Error("a search still finds the message that only the copy misses, so the request compared embeddings")
	}
	if _, err := w.database.Pool.Exec(t.Context(), `update search_vectors_fill set ready = false`); err != nil {
		t.Fatal(err)
	}
	if !found() {
		t.Error("a search with the copy not ready misses the message")
	}
}

const searchVectorsTie = "past_it.distance = kept_last.distance"

func TestASearchAtACutAnswersFromTheSearchVectorsAsFromEmbeddings(t *testing.T) {
	t.Parallel()
	built := newCutReadsCorpus(t, cutReadsCounts, false)
	ctx, identity := t.Context(), (&apitest.FakeEmbedder{}).Identity()
	dropAsOfSyntheticVectorIndexes(t, built.database)
	setEmbeddingsTriggers(t, ctx, built.database, "disable", cutReadsMirrorTriggers...)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := built.database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	statement := func(project string, edit func(string) string) explaintest.Statement {
		t.Helper()
		sql := core.SearchAsOfMeaningQueryForTest(store.TextVersions{Cut: built.cut.Time()}, true, 0)
		if project != "" {
			sql = core.SearchAsOfMeaningScopedQueryForTest(store.TextVersions{Cut: built.cut.Time()}, true, 0)
		}
		bound, err := asof.Bind(edit(sql), built.cut)
		if err != nil {
			t.Fatal(err)
		}
		return explaintest.Statement{SQL: bound, Args: searchMeaningArgumentsAtACut(t, built.database, built.cut, *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Text: searchAtCutQuery,
			Project: project, Limit: core.SearchDefaultLimitForTest, Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer}), true, identity)}
	}
	asWritten := func(sql string) string { return sql }
	answer := func(of explaintest.Statement, before ...string) (rows string) {
		t.Helper()
		tx, err := built.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		for _, sql := range append(before, *core.SearchMeaningScanForTest...) {
			if _, err := tx.Exec(ctx, sql); err != nil {
				t.Fatalf("%s: %v", sql, err)
			}
		}
		if err := tx.QueryRow(ctx, `select coalesce(json_agg(a), '[]')::text from (`+of.SQL+`) a`, of.Args...).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	compared := func(of explaintest.Statement) (lists int) {
		t.Helper()
		for _, node := range explaintest.Nodes(t, searchPlanAtTheCut(t, built.database, of, *core.SearchMeaningScanForTest, "analyze")) {
			if node.Relation == "embeddings" && node.Loops > 0 {
				lists++
			}
		}
		return lists
	}
	const fromEmbeddings = `update search_vectors_fill set ready = false`
	check := func(t *testing.T, project string, lists int, control bool) {
		t.Helper()
		of := statement(project, asWritten)
		want := answer(of, fromEmbeddings)
		if strings.Count(want, `"id"`) < core.SearchDefaultLimitForTest {
			t.Fatalf("the search answers too few rows to compare: %.400s", want)
		}
		if got := answer(of); got != want {
			t.Errorf("the search vectors answer\n%.1500s\nand embeddings\n%.1500s", got, want)
		}
		if got := compared(of); got != lists {
			t.Errorf("the search compared embeddings for %d lists, want %d", got, lists)
		}
		if !control {
			return
		}
		alone := statement(project, func(sql string) string {
			if count := strings.Count(sql, searchVectorsTie); count != 3 {
				t.Fatalf("the statement tests %d lists for equals at their end, want 3", count)
			}
			return strings.ReplaceAll(sql, searchVectorsTie, "false")
		})
		if same := answer(alone) == want; same != (lists == 0) {
			t.Errorf("without its test for equals at the end of a list the search answers the same: %t, want %t", same, lists == 0)
		}
	}
	projects := []string{"", built.project}

	for _, project := range projects {
		t.Run(fmt.Sprintf("no equals, project %q", project), func(t *testing.T) { check(t, project, 0, true) })
	}

	shuffle := func(kind string) {
		t.Helper()
		exec(`create table moved as select * from search_vectors where kind = '` + kind + `'`)
		exec(`delete from search_vectors where kind = $1`, kind)
		exec(`insert into search_vectors select * from moved order by md5(id)`)
		exec(`drop table moved`)
	}
	tie := embed.Literal(apitest.AngledVector(0.99, 2))
	kinds := slices.Sorted(slices.Values([]string{"issue", "ask_part", "message_block"}))
	for _, kind := range kinds {
		exec(`create table kept_vectors as select kind, id, embedding from embeddings where kind = $1`, kind)
		exec(`update embeddings set embedding = $2::vector where kind = $1`, kind, tie)
		shuffle(kind)
		for _, project := range projects {
			t.Run(fmt.Sprintf("more equals than places, %s, project %q", kind, project), func(t *testing.T) { check(t, project, 1, true) })
		}
		exec(`update embeddings e set embedding = k.embedding from kept_vectors k where e.kind = k.kind and e.id = k.id`)
		exec(`drop table kept_vectors`)
	}

	exec(`create table nearest as select id, dense_rank() over (order by split_part(id, '#', 1)) as message, count(*) over (partition by split_part(id, '#', 1)) as windows
		from embeddings where kind = 'message_block'`)
	exec(`create table tied as select id, message, sum(1) over (order by message, id) as place from nearest where windows = 2`)
	exec(`update embeddings set embedding = $1::vector where kind = 'message_block' and id in (select id from tied where place <= $2)`, tie, core.SearchWindowCandidatesForTest+20)
	shuffle("message_block")
	t.Run("a full list with an equal past it", func(t *testing.T) { check(t, "", 1, false) })
	const past = `where 'message/' || id::text in (select split_part(id, '#', 1) from tied where place > $1 and place <= $1 + 20)`
	exec(`create table kept_bodies as select id, body from messages`)
	exec(`update messages set body = body || ' changed' `+past, core.SearchWindowCandidatesForTest)
	t.Run("a full list whose equals past it hold another text since", func(t *testing.T) { check(t, "", 0, true) })
	exec(`update messages m set body = k.body from kept_bodies k where k.id = m.id and k.body <> m.body`)
	t.Run("a full list with an equal past it again", func(t *testing.T) { check(t, "", 1, false) })
	exec(`update messages set deleted_at = now(), deleted_by = author `+past, core.SearchWindowCandidatesForTest)
	t.Run("a full list whose equals past it are deleted", func(t *testing.T) { check(t, "", 0, true) })

	exec(`update search_vectors_fill set ready = false`)
	exec(`delete from search_vectors where md5(id) < '8'`)
	t.Run("a copy that is half filled", func(t *testing.T) {
		check(t, "", 3, false)
		trusting := statement("", func(sql string) string { return strings.ReplaceAll(sql, "public.search_vectors_ready()", "true") })
		if answer(trusting) == answer(statement("", asWritten)) {
			t.Error("the control, a search that takes the half-filled copy for whole, answers the same")
		}
	})
}
