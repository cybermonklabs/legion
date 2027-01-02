//go:build testhooks

package search_test

import (
	"cmp"
	"context"
	"encoding/json"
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

func itemKindArms(t *testing.T) []*searchkit.MeaningVectorArmKindForTest {
	t.Helper()
	arms := slices.DeleteFunc(slices.Clone(*searchkit.MeaningVectorArmKindsForTest()), func(arm *searchkit.MeaningVectorArmKindForTest) bool {
		return !slices.Contains([]string{"issue", "ask", "message"}, searchkit.MeaningVectorArmKindGraphForTest(arm).Key)
	})
	if len(arms) != 3 {
		t.Fatalf("the search has %d of the issue, ask and message arms, want 3", len(arms))
	}
	return arms
}

// TestTheVectorReadsOfASearchReadTheCopiesAlone reads the plans of the walk and of the exact read of
// issues, asks and messages in a search with no filter: each reads the project's copies and the
// catalog, and no table of the rows' owners or texts. The control is the form with its tests inside.
func TestTheVectorReadsOfASearchReadTheCopiesAlone(t *testing.T) {
	t.Parallel()
	const project = "VALO"
	w := newVectorArmWorld(t, project)
	graphs(t, w.database)
	parameters := searchkit.SearchParameters{Text: searchAtCutQuery, Project: project, Limit: searchkit.SearchDefaultLimit, Viewer: apitest.EveryProjectViewer}
	for _, arm := range itemKindArms(t) {
		for _, kind := range []core.MeaningItemKind{searchkit.MeaningWalkItemForTest, searchkit.MeaningExactItemForTest} {
			name := searchkit.MeaningVectorArmKindGraphForTest(arm).Key + " " + searchkit.MeaningItemMarkerForTest[kind]
			others := func(untested bool) (tables []string) {
				t.Helper()
				read, settings := w.itemStatement(t, parameters, searchkit.MeaningItemFieldsForTest{Kind: kind, Arm: arm, Project: project, Untested: untested})
				for _, node := range explaintest.Nodes(t, explaintest.AnalyzedPlanUnder(t, t.Context(), w.database.Pool, read.SQL, settings, read.Args...)) {
					if node.Relation != "" && !strings.HasPrefix(node.Relation, "meaning_vectors") && !strings.HasPrefix(node.Relation, "pg_") {
						tables = append(tables, node.Relation)
					}
				}
				return tables
			}
			if tables := others(true); len(tables) != 0 {
				t.Errorf("the %s without tests reads %v beside the copies", name, tables)
			}
			if tables := others(false); !slices.Contains(tables, "embeddings") {
				t.Errorf("control: the %s with its tests reads %v beside the copies, want embeddings among them", name, tables)
			}
		}
	}
}

// TestTheNearestRowsAreTestedBehindTheCut holds the messages that a search over four projects finds
// to those that it finds where each walk and each exact read tests its rows itself. Two projects are
// walked, 100 rows each, of which the nearest 140 count, and two are read exactly, one of them with
// more rows than an exact read hands up. A text that waits for the vector of a change fails its test.
//
// In both walked projects 300 rows are equally near in the walk, which reads the first 1,024 numbers
// of a vector, so the cut at 140 falls among equals: there a row behind the cut decides which row of
// its walk comes next. Each message among them has two such rows, and a row behind the cut must not
// stand for its message in the place of the one before it. The nearest text of all has a vector too long for item_vector, so the exact
// read must take it from embedding.
func TestTheNearestRowsAreTestedBehindTheCut(t *testing.T) {
	t.Parallel()
	const exactBound, walkDepth, walkCut = 1200, 100, 140
	w := newVectorArmWorld(t, "VCUA")
	apitest.SeedExec(t, w.database, "three more projects", `insert into projects (key, name, default_assignee) select key, key, 'alice' from unnest(array['VCUB', 'VCUC', 'VCUD']) key`)
	apitest.SeedExec(t, w.database, "an issue in each", `insert into issues (key, project_key, number, title, status, created_by, rank)
		select key || '-1', key, 1, 'Chart the reef', 'todo', '{"kind":"user","id":"alice"}', 'U' from unnest(array['VCUB', 'VCUC', 'VCUD']) key`)
	apitest.SeedExec(t, w.database, "messages", `insert into messages (issue_key, author, body) select key, '{"kind":"user","id":"alice"}', 'note ' || n
		from unnest(array[$1, 'VCUB-1', 'VCUC-1', 'VCUD-1'], array[1250, 1200, 150, 1250]) s(key, size) cross join lateral generate_series(1, size) n`, w.issue)
	apitest.SeedExec(t, w.database, "the messages' vectors", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at, covers, project_key)
		select 'message_block', case when s.equal and s.n % 2 = 0 then 'message/' || lag(m.id) over (partition by m.project_key order by s.n) || '#b2' else 'message/' || m.id || '#b1' end, m.body, md5(m.body), md5(m.body),
		       (select array_agg(s.size * (($1::vector::real[])[u.n] + s.far * case when s.equal and u.n <= 1024 then sin(u.n * 7) else sin(u.n * s.n + length(m.project_key) + ascii(right(m.project_key, 1))) end) order by u.n)
		          from generate_series(1, 1536) u(n))::vector,
		       $2, now(), '{}', m.project_key
		  from (select m.*, i.project_key, substr(m.body, 6)::int as place from messages m join issues i on i.key = m.issue_key where m.body like 'note %') m
		 cross join lateral (select m.place as n, m.project_key in ('VCUA', 'VCUD') and m.place between 51 and 350 as equal,
		       case when m.project_key = 'VCUC' and m.place = 1 then 2000 else 1 end as size,
		       case when m.project_key = 'VCUC' and m.place = 1 then 0.001 when m.place <= 50 then 0.01 when m.place <= 350 then 0.02 else 0.03 + 0.01 * (m.place % 89) / 89 end as far) s`,
		apitest.QueryVector(), w.embedder.Identity())
	graphs(t, w.database)
	apitest.SeedExec(t, w.database, "statistics", `analyze meaning_vectors`)
	w.served.Hooks.MeaningGraphTuning = func(kind store.MeaningGraphKind) store.MeaningGraphKind {
		kind.ExactBound, kind.L, kind.D = exactBound, walkDepth, walkCut
		return kind
	}
	searchkit.NewMeaningVectorResidency().Prewarm(t.Context(), w.database, time.Minute)
	arm := itemKindArms(t)[2]
	arms := []*searchkit.MeaningVectorArmKindForTest{arm}
	parameters := searchkit.SearchParameters{Text: searchAtCutQuery, Limit: searchkit.SearchDefaultLimit, Viewer: apitest.EveryProjectViewer}

	type found struct {
		ID       string  `json:"id"`
		WindowID string  `json:"window_id"`
		Nearness float64 `json:"r"`
	}
	answer := func(parameters searchkit.SearchParameters, testsFirst bool) ([]found, map[string]int) {
		t.Helper()
		items := map[string]int{}
		w.served.Hooks.MeaningTestsFirst = testsFirst
		w.served.Hooks.BeforeMeaningItem = func(_ context.Context, seen core.MeaningItemSeen) []string {
			items[searchkit.MeaningItemMarkerForTest[core.MeaningItemSeenKindForTest(&seen)]]++
			return nil
		}
		defer func() { w.served.Hooks.MeaningTestsFirst, w.served.Hooks.BeforeMeaningItem = false, nil }()
		tx, err := w.database.Pool.Snapshot(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
		if _, err := tx.Exec(t.Context(), strings.Join(searchkit.SearchScanSettingsForTest(*searchkit.SearchMeaningScanForTest, searchkit.SearchStatementBoundForAPI), "; ")); err != nil {
			t.Fatalf("set the search's settings: %v", err)
		}
		q := searchkit.ServerNewMeaningQueueForTest(w.served.Server, parameters, arms, nil, time.Now().Add(searchkit.SearchStatementBoundForAPI), w.embedder.Identity())
		if err := searchkit.MeaningQueueJoinForTest(q, t.Context(), tx, apitest.QueryVector()); err != nil {
			t.Fatalf("run the meaning items: %v", err)
		}
		if causes := searchkit.MeaningQueueDegradedForTest(q); len(causes) != 0 {
			t.Fatalf("the meaning items leave something out: %v", causes)
		}
		var rows []found
		if err := json.Unmarshal([]byte(searchkit.MeaningQueueAnswersForTest(q, arms)[0].(string)), &rows); err != nil {
			t.Fatal(err)
		}
		slices.SortFunc(rows, func(a, b found) int { return cmp.Or(cmp.Compare(b.Nearness, a.Nearness), cmp.Compare(a.ID, b.ID)) })
		return rows, items
	}
	nearest := func(project string, rows int) (ids []string) {
		t.Helper()
		if err := w.database.Pool.QueryRow(t.Context(), `select array_agg(id) from (select id from meaning_vectors where kind = 'message_block' and project_key = $1
			order by embedding <=> $2::vector::halfvec(1536) limit $3) v`, project, apitest.QueryVector(), rows).Scan(&ids); err != nil {
			t.Fatal(err)
		}
		return ids
	}
	equalBehindTheCut := func() (ids []string) {
		t.Helper()
		walk, settings := w.itemStatement(t, parameters, searchkit.MeaningItemFieldsForTest{Kind: searchkit.MeaningWalkItemForTest, Arm: arm, Project: "VCUA", Untested: true})
		_, walked := runMeaningItem(t, w.database, walk, settings)
		slices.SortFunc(walked, func(a, b searchkit.MeaningRowForTest) int {
			return cmp.Or(cmp.Compare(a.Distance, b.Distance), cmp.Compare(a.ID, b.ID))
		})
		if len(walked) != walkDepth || walked[50].Distance != walked[walkDepth-1].Distance {
			t.Fatalf("the walk hands up %d rows, the last at %v and the 51st at %v, want %d and equals", len(walked), walked[len(walked)-1].Distance, walked[50].Distance, walkDepth)
		}
		for _, row := range walked[walkCut-50 : walkDepth] {
			ids = append(ids, row.ID)
		}
		return ids
	}
	filtered := parameters
	filtered.Status = "todo"
	for _, row := range []struct {
		name                string
		parameters          searchkit.SearchParameters
		waiting             []string
		walks, exacts, read int
	}{
		{name: "every text has its vector", parameters: parameters, walks: 2, exacts: 2, read: 1},
		{name: "near texts wait in a walk and in an exact read", parameters: parameters, waiting: append(nearest("VCUA", 3), nearest("VCUB", 8)...), walks: 3, exacts: 2, read: 1},
		{name: "more texts wait than an exact read has to spare", parameters: parameters, waiting: nearest("VCUB", 250), walks: 2, exacts: 3, read: 1},
		{name: "texts wait behind the cut among equals", parameters: parameters, waiting: equalBehindTheCut(), walks: 3, exacts: 2, read: 1},
		{name: "a filter", parameters: filtered, walks: -1, exacts: -1},
	} {
		apitest.SeedExec(t, w.database, "no text waits", `delete from embedding_queue`)
		apitest.SeedExec(t, w.database, "a changed text waits for its vector", `insert into embedding_queue (kind, id, text_snapshot, content_hash, covers, project_key)
			select kind, id, 'A changed text', md5('another text'), covers, project_key from embeddings where kind = 'message_block' and id = any($1)`, row.waiting)
		want, todays := answer(row.parameters, true)
		got, items := answer(row.parameters, false)
		if !slices.Equal(got, want) {
			differ := 0
			for differ < min(len(got), len(want)) && got[differ] == want[differ] {
				differ++
			}
			t.Errorf("%s: the search finds %d messages, want the %d that reads with their tests inside find; they differ from place %d: %v, want %v",
				row.name, len(got), len(want), differ, got[differ:min(len(got), differ+3)], want[differ:min(len(want), differ+3)])
		}
		if len(want) < walkCut || want[0].WindowID != nearest("VCUC", 1)[0] {
			t.Errorf("%s: the reads with their tests inside find %d messages, the nearest %+v, want the one whose vector is too long for item_vector", row.name, len(want), want[:min(len(want), 1)])
		}
		if row.walks >= 0 && (items["walk"] != row.walks || items["exact"] != row.exacts || items["rows"] < row.read || items["candidates"] != 0) {
			t.Errorf("%s: the search ran %v, want %d walks, %d exact reads, reads of the nearest rows and no candidate statement", row.name, items, row.walks, row.exacts)
		}
		if row.walks < 0 && items["rows"] != 0 || todays["rows"] != 0 {
			t.Errorf("%s: reads with their tests inside left rows to a read of their own: %v with the filter or %v", row.name, items, todays)
		}
		if t.Failed() {
			t.Logf("%s: %s", row.name, fmt.Sprint(items, todays))
		}
	}
}
