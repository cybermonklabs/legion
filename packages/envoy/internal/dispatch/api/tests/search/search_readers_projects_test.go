//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A restricted reader who names no project finds the rows of their projects by the project column of
// the row. The keyword list is the one of a read that tests every row by its owner, and the total is
// the one of the read with a list for each kind, which does so too: for readers of no project, one, several and nearly all: also comments and
// asks on a conversation's own file, which have no project, and a document whose project changed and
// whose row still waits for the worker.
//
// Negative controls: without the rows of no project, or without the waiting ones, a hit is missing,
// and a count that takes a waiting row of a listed project twice is too high.
func TestARestrictedReaderWhoNamesNoProjectFindsEveryRowTheyMayRead(t *testing.T) {
	t.Parallel()
	projects := []string{"ONE", "TWO", "THREE", "FOUR", "HID"}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: &apitest.FakeEmbedder{}})
	draw := rand.New(rand.NewPCG(5, 615))
	var rows []keywordRow
	for _, project := range projects {
		apitest.CreateInteractionIssue(t, handler, project, "Host thread", "")
		for _, kind := range keywordListKinds {
			for range 12 {
				rows = append(rows, keywordRow{kind: kind, project: project, text: keywordText(draw.IntN(4), draw.IntN(4), 3+draw.IntN(40), draw),
					at: keywordRowsEpoch.Add(time.Duration(len(rows)) * time.Minute)})
			}
		}
	}
	apitest.SeedExec(t, database, "a conversation's file with comments and asks", `
		with file as (
			insert into artifacts (session_id, slug, name, kind, created_by)
			values ($1, 'photo-png', 'photo.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text)) returning id),
		said as (
			insert into comments (artifact_id, author, body)
			select id, '{"kind":"user","id":"alice"}', 'aurora on the photo ' || n from file, generate_series(1, 4) n)
		insert into asks (artifact_id, author, question)
		select id, '{"kind":"user","id":"alice"}', 'Is the aurora on the photo? ' || n from file, generate_series(1, 3) n`, apitest.ConversationSession)
	seedKeywordRows(t, database, rows)
	served := testserver.DirectServer(deps)

	readers := map[string]model.Viewer{"none": {}, "one": {Sees: []string{"ONE"}}, "three": {Sees: []string{"ONE", "TWO", "FOUR"}}, "nearly all": {Sees: projects[:4]}}
	compare := func(state string) map[string][]string {
		found := map[string][]string{}
		for name, viewer := range readers {
			for _, session := range []string{"", apitest.ConversationSession} {
				viewer.Session, viewer.Restricted = session, true
				for _, text := range []string{"aurora", keywordListQuery, `"aurora" tidewater`, "tidewater -aurora"} {
					for _, kinds := range [][]string{nil, {"comment", "ask"}, {"document"}} {
						for _, wideRows := range []int{0, 1} {
							for _, meaning := range []bool{false, true} {
								search := totalSearch{name: fmt.Sprintf("%s: %s, %v, a reader of %s, session %q, wide from %d, meaning %t", state, text, kinds, name, session, wideRows, meaning),
									served: served, kinds: kinds, meaning: meaning, fields: core.SearchParametersFieldsForTest{Viewer: viewer, Text: text, WideRows: wideRows}}
								listed := search.answer(t, func(*core.SearchParametersFieldsForTest) {})
								old := search.answer(t, func(f *core.SearchParametersFieldsForTest) { f.KindLists = true })
								if listed.Total != old.Total || listed.TotalCapped != old.TotalCapped {
									t.Errorf("%s: the total is %d (capped: %t), with a list for each kind %d (capped: %t)", search.name, listed.Total, listed.TotalCapped, old.Total, old.TotalCapped)
								}
								if meaning {
									continue
								}
								requireListByOwner(t, database, keywordListSearch{name: search.name, fields: search.fields, kinds: kinds})
								if text == "aurora" {
									found[name+session] = append(found[name+session], resultNames(listed)...)
								}
							}
						}
					}
				}
			}
		}
		return found
	}
	seen := compare("at rest")
	if len(seen["none"+apitest.ConversationSession]) == 0 || len(seen["none"]) != 0 || len(seen["one"]) == 0 {
		t.Errorf("a reader of no project finds %d rows as the conversation and %d without, and a reader of one project %d: the fixture tests nothing",
			len(seen["none"+apitest.ConversationSession]), len(seen["none"]), len(seen["one"]))
	}

	var moved string
	if err := database.Pool.QueryRow(t.Context(), `
		update artifacts set project_key = 'ONE' where id::text = (
			select id from search_items where kind = 'document' and project_key = 'HID' and search @@ 'aurora'::tsquery order by id limit 1) returning id::text`).Scan(&moved); err != nil {
		t.Fatalf("move a document into the reader's project: %v", err)
	}
	apitest.SeedExec(t, database, "a document leaves the reader's project", `
		update artifacts set project_key = 'HID' where id::text = (
			select id from search_items where kind = 'document' and project_key = 'ONE' and search @@ 'aurora'::tsquery order by id limit 1)`)
	apitest.SeedExec(t, database, "rows of the reader's projects that wait too", `
		insert into search_items_queue (kind, item_id) select kind, id from search_items where project_key in ('ONE', 'TWO') and search @@ 'aurora'::tsquery order by id limit 20`)
	var waiting bool
	if err := database.Pool.QueryRow(t.Context(), `select s.project_key = 'HID' and exists (select from search_items_queue q where q.kind = s.kind and q.item_id = s.id)
		from search_items s where s.kind = 'document' and s.id = $1`, moved).Scan(&waiting); err != nil || !waiting {
		t.Fatalf("the moved document's row does not wait under its old project: %v", err)
	}
	if after := compare("while rows wait"); !slices.Contains(after["one"], "document "+moved) {
		t.Errorf("a reader of the project that the document %s came to does not find it", moved)
	}
}

func requireListByOwner(t *testing.T, database *store.Store, search keywordListSearch) {
	t.Helper()
	inTransaction(t, database, func(ctx context.Context, tx pgx.Tx) {
		parameters := search.parameters(t)
		read := readKeywordList(t, ctx, tx, parameters)
		path := core.SearchBM25NarrowForTest
		if core.SearchBM25ReadPathForTest(&read) == pathOneWide {
			path = core.SearchBM25WideForTest
		}
		search.fields.KindLists = true
		unscoped := search.parameters(t)
		byOwner, names := core.SearchKeywordListReadSQLForTest(core.SearchOneProjectForTest, core.SearchSinceForTest,
			core.SearchKindsCandidateKindsForTest(*core.SearchParametersKindsForTest(&parameters)), 0, path, core.SearchKeywordListProductionDepthsForTest)
		if _, err := tx.Exec(ctx, core.SearchBM25ReadPlanSettingsForTest); err != nil {
			t.Fatal(err)
		}
		rows, err := tx.Query(ctx, byOwner, core.SearchBM25ReadArgumentsForTest(unscoped, core.SearchBM25ReadEngineForTest(&read), names)...)
		if err != nil {
			t.Fatal(err)
		}
		want, err := core.ScanBM25ReadForTest(rows, core.SearchBM25ReadEngineForTest(&read))
		if err != nil {
			t.Fatal(err)
		}
		requireSameList(t, search.name, bm25BodyList(read), bm25BodyList(want))
	})
}
