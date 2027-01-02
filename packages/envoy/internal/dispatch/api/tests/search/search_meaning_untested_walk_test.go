//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func (w *vectorArmWorld) itemStatement(t *testing.T, parameters searchkit.SearchParameters, fields searchkit.MeaningItemFieldsForTest) (explaintest.Statement, []string) {
	t.Helper()
	q := searchkit.ServerNewMeaningQueueForTest(w.served.Server, parameters, []*searchkit.MeaningVectorArmKindForTest{fields.Arm}, nil,
		time.Now().Add(searchkit.SearchStatementBoundForAPI), w.embedder.Identity())
	searchkit.MeaningQueueSetVectorForTest(q, t.Context(), apitest.QueryVector())
	item := searchkit.NewMeaningItemForTest(fields)
	statement := searchkit.MeaningQueueStatementForTest(q, item)
	settings := searchkit.SearchScanSettingsForTest(*searchkit.SearchMeaningScanForTest, searchkit.SearchStatementBoundForAPI)
	if fields.Kind == searchkit.MeaningWalkItemForTest {
		settings = append(settings, "set local hnsw.ef_search = "+searchkit.MeaningQueueWalkSearchForTest(q, fields.Arm), "set local enable_sort = off")
	}
	return explaintest.Statement{SQL: searchkit.MeaningItemStatementSqlForTest(&statement), Args: searchkit.MeaningQueueItemArgumentsForTest(q, statement, item)}, settings
}

// TestAWalkWithoutTestsReadsTheCopiesAlone reads the plans of the walk of each arm of a search with
// no filter: it reads the project's copies and the catalog, and no table of the rows' owners or
// texts. The control is the walk of a search with a filter, which looks each row's text up.
func TestAWalkWithoutTestsReadsTheCopiesAlone(t *testing.T) {
	t.Parallel()
	const project = "VALO"
	w := newVectorArmWorld(t, project)
	graphs(t, w.database)
	parameters := searchkit.SearchParameters{Text: searchAtCutQuery, Project: project, Limit: searchkit.SearchDefaultLimit, Viewer: apitest.EveryProjectViewer}
	for _, arm := range *searchkit.MeaningVectorArmKindsForTest() {
		graph := searchkit.MeaningVectorArmKindGraphForTest(arm).Key
		others := func(untested bool) (tables []string) {
			t.Helper()
			walk, settings := w.itemStatement(t, parameters, searchkit.MeaningItemFieldsForTest{Kind: searchkit.MeaningWalkItemForTest, Arm: arm, Project: project, Untested: untested})
			for _, node := range explaintest.Nodes(t, explaintest.AnalyzedPlanUnder(t, t.Context(), w.database.Pool, walk.SQL, settings, walk.Args...)) {
				if node.Relation != "" && !strings.HasPrefix(node.Relation, "meaning_vectors") && !strings.HasPrefix(node.Relation, "pg_") {
					tables = append(tables, node.Relation)
				}
			}
			return tables
		}
		if tables := others(true); len(tables) != 0 {
			t.Errorf("the %s walk without tests reads %v beside the copies", graph, tables)
		}
		if tables := others(false); !slices.Contains(tables, "embeddings") {
			t.Errorf("control: the %s walk with its tests reads %v beside the copies, want embeddings among them", graph, tables)
		}
	}
}

// TestTheTestsOfAWalksRowsRunBehindTheCut holds the answers of the arms to those of walks that test
// each row themselves, over 801 windows of one comment and 801 of one document. Of the rows that a walk of 100 hands up first, eight or
// twenty wait for the vector of a changed text. A walk takes a tenth more rows than it needs, so the
// eight give their places to the next ones, and for the twenty the walk runs again with its tests.
func TestTheTestsOfAWalksRowsRunBehindTheCut(t *testing.T) {
	t.Parallel()
	const project, windows = "VCUT", 801
	w := newVectorArmWorld(t, project)
	apitest.SeedExec(t, w.database, "give the comment and the document their windows", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at, covers, project_key)
		select e.kind, e.id || '~' || g, e.text_snapshot, e.content_hash, e.embedded_hash,
		       (select array_agg(case when u.n % 7 = g % 7 then sin(g * u.n)::real else u.x end order by u.n) from unnest(e.embedding::real[]) with ordinality u(x, n))::vector,
		       e.model, now(), e.covers, e.project_key
		  from embeddings e cross join generate_series(2, $3::int) g
		 where (e.kind = 'comment_block' and split_part(e.id, '#', 1) = 'comment/' || $1 or e.kind = 'document_block' and split_part(e.id, '#', 1) = $2) and e.embedding is not null`,
		w.comment, w.document, windows)
	graphs(t, w.database)
	w.prewarm(t, project)
	arms := []*searchkit.MeaningVectorArmKindForTest{}
	for _, arm := range *searchkit.MeaningVectorArmKindsForTest() {
		if graph := searchkit.MeaningVectorArmKindGraphForTest(arm).Key; graph == "document" || graph == "comment" {
			arms = append(arms, arm)
		}
	}
	parameters := searchkit.SearchParameters{Text: searchAtCutQuery, Project: project, Limit: searchkit.SearchDefaultLimit, Viewer: apitest.EveryProjectViewer}
	answers := func(parameters searchkit.SearchParameters, tested bool) ([]any, map[string]int) {
		t.Helper()
		items := map[string]int{}
		w.served.Hooks.MeaningWalksTested = tested
		w.served.Hooks.BeforeMeaningItem = func(_ context.Context, seen core.MeaningItemSeen) []string {
			items[searchkit.MeaningItemMarkerForTest[seen.Kind]+" "+seen.Graph]++
			return nil
		}
		defer func() { w.served.Hooks.MeaningWalksTested, w.served.Hooks.BeforeMeaningItem = false, nil }()
		tx, err := w.database.Pool.Snapshot(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
		if _, err := tx.Exec(t.Context(), strings.Join(searchkit.SearchScanSettingsForTest(*searchkit.SearchMeaningScanForTest, searchkit.SearchStatementBoundForAPI), "; ")); err != nil {
			t.Fatalf("set the search's settings: %v", err)
		}
		q := searchkit.ServerNewMeaningQueueForTest(w.served.Server, parameters, arms, []string{project}, time.Now().Add(searchkit.SearchStatementBoundForAPI), w.embedder.Identity())
		if err := searchkit.MeaningQueueJoinForTest(q, t.Context(), tx, apitest.QueryVector()); err != nil {
			t.Fatalf("run the meaning items: %v", err)
		}
		return append(searchkit.MeaningQueueAnswersForTest(q, arms), fmt.Sprint("left out: ", searchkit.MeaningQueueDegradedForTest(q))), items
	}
	wait := func(rows int) {
		t.Helper()
		for _, arm := range arms {
			walk, settings := w.itemStatement(t, parameters, searchkit.MeaningItemFieldsForTest{Kind: searchkit.MeaningWalkItemForTest, Arm: arm, Project: project, Untested: true})
			_, walked := runMeaningItem(t, w.database, walk, settings)
			ids := []string{}
			for _, row := range walked[:rows] {
				ids = append(ids, row.ID)
			}
			apitest.SeedExec(t, w.database, "a changed text waiting for its vector", `insert into embedding_queue (kind, id, text_snapshot, content_hash, covers, project_key)
				select kind, id, 'A changed text', md5('another text'), covers, project_key from embeddings where kind = $1 and id = any($2)`,
				searchkit.MeaningVectorArmKindKindForTest(arm), ids)
		}
	}
	filtered := parameters
	filtered.Status = "todo"
	for _, row := range []struct {
		name                    string
		parameters              searchkit.SearchParameters
		depth, waiting          int
		walks, tests, distances int
	}{
		{name: "more rows than one part tests", parameters: parameters, walks: 1, tests: 2, distances: 2},
		{name: "a filter", parameters: filtered},
		{name: "a walk of 100", parameters: parameters, depth: 100, walks: 1, tests: 1, distances: 1},
		{name: "eight rows that wait", parameters: parameters, depth: 100, waiting: 8, walks: 1, tests: 2, distances: 1},
		{name: "twenty rows that wait", parameters: parameters, depth: 100, waiting: 20, walks: 2, tests: 1, distances: 1},
	} {
		w.served.Hooks.MeaningGraphTuning = func(kind store.MeaningGraphKind) store.MeaningGraphKind {
			if row.depth > 0 {
				kind.OneProjectDepth = row.depth
			}
			return kind
		}
		apitest.SeedExec(t, w.database, "no text waits", `delete from embedding_queue`)
		wait(row.waiting)
		want, todays := answers(row.parameters, true)
		got, items := answers(row.parameters, false)
		if !slices.Equal(got, want) {
			t.Errorf("%s: the arms answer\n%v\nwant, as by walks that test their rows,\n%v", row.name, got, want)
		}
		for _, arm := range arms {
			graph := searchkit.MeaningVectorArmKindGraphForTest(arm).Key
			if row.walks > 0 && items["walk "+graph] != row.walks || items["tests "+graph] != row.tests || items["distances "+graph] != row.distances {
				t.Errorf("%s: the %s arm ran %v, want %d walks, %d parts that test rows and %d that read their distances", row.name, graph, items, row.walks, row.tests, row.distances)
			}
			if todays["tests "+graph] != 0 {
				t.Errorf("control: %s: walks that test their rows left some to a part: %v", row.name, todays)
			}
		}
	}
}
