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

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

func TestEachBM25ReadPathOrdersItsCandidatesByItsOwnScore(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	ctx := context.Background()
	nearIssue := apitest.CreateInteractionIssue(t, handler, "ORRNEAR", "Survey near", strings.Repeat("orrery ", 30)+bm25Padding(1025))
	farIssue := apitest.CreateInteractionIssue(t, handler, "ORRFAR", "Survey far", strings.Repeat("orrery ", 31)+bm25Padding(1120))
	near, far := nearIssue.Key, farIssue.Key
	parameters := *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Text: "orrery", Limit: core.SearchDefaultLimitForTest,
		Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer})
	apitest.DrainSearchItems(t, ctx, database)
	nearItem, farItem := "issue "+near, "issue "+far
	fixture := []string{nearItem, farItem, "document " + nearIssue.PrimaryArtifactID, "document " + farIssue.PrimaryArtifactID}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	engine, err := core.ReadSearchEngineForTest(ctx, tx, (*core.SearchParametersTextForTest(&parameters)))
	if err != nil {
		t.Fatal(err)
	}
	query := store.QuoteLiteral(core.SearchEngineRankedForTest(&engine))
	type scored struct {
		item    string
		written time.Time
		score   float64
	}
	collect := func(statement string) []scored {
		t.Helper()
		rows, err := tx.Query(ctx, statement)
		if err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
		defer rows.Close()
		var all []scored
		for rows.Next() {
			var row scored
			if err := rows.Scan(&row.item, &row.written, &row.score); err != nil {
				t.Fatal(err)
			}
			if slices.Contains(fixture, row.item) {
				all = append(all, row)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return all
	}
	text := collect(`select s.kind || ' ' || s.id, s.written_at, bm25_text_bm25query_score(s.text, to_bm25query(` + query + `, ` + store.QuoteLiteral(core.SearchBM25IndexForTest) + `))
		from search_items s`)
	if _, err := tx.Exec(ctx, core.SearchBM25ReadPlanSettingsForTest); err != nil {
		t.Fatal(err)
	}
	index := collect(`select s.kind || ' ' || s.id, s.written_at, bm25_get_current_score() from search_items s
		order by (s.text || '') <@> to_bm25query(` + query + `, ` + store.QuoteLiteral(core.SearchBM25IndexForTest) + `) limit 100`)
	if _, err := tx.Exec(ctx, core.SearchBM25ReadPlanResetForTest); err != nil {
		t.Fatal(err)
	}
	scoreOf := func(all []scored, item string) (float64, bool) {
		at := slices.IndexFunc(all, func(row scored) bool { return row.item == item })
		if at < 0 {
			return 0, false
		}
		return all[at].score, true
	}
	nearText, nearTexted := scoreOf(text, nearItem)
	farText, farTexted := scoreOf(text, farItem)
	nearIndex, nearIndexed := scoreOf(index, nearItem)
	farIndex, farIndexed := scoreOf(index, farItem)
	if !nearTexted || !farTexted || !nearIndexed || !farIndexed || !(farText < nearText && nearIndex < farIndex) {
		t.Fatalf("the fixture's text scores are %v and its index scores %v, want the text to rank %s first and the index %s",
			text, index, far, near)
	}
	order := func(all []scored) []string {
		slices.SortStableFunc(all, func(a, b scored) int {
			if c := cmp.Compare(a.score, b.score); c != 0 {
				return c
			}
			if c := b.written.Compare(a.written); c != 0 {
				return c
			}
			return strings.Compare(a.item, b.item)
		})
		items := make([]string, len(all))
		for at, row := range all {
			items[at] = row.item
		}
		return items
	}
	texts := order(text)
	for path, want := range map[core.SearchBM25PathForTest][]string{core.SearchBM25WideForTest: texts, core.SearchBM25NarrowForTest: texts} {
		body := bm25BodyList(bm25ReadAnswerOf(t, ctx, database, testserver.Bm25ReadOn(parameters, path), path, parameters))
		if len(want) != 4 || !slices.Equal(body, want) {
			t.Errorf("on path %d the body list is %v, want the fixture's two issues and two documents in the order of that path's scores %v",
				path, body, want)
		}
	}
}

func TestTheWideReadScoresEachKindsFirstCandidatesFromTheirText(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "RESCORE", "Rescore survey", "Readings of the old pump house.")
	ctx := context.Background()
	short30 := w.Comment(t, strings.Repeat("lodestar ", 30)+bm25Padding(1022))
	long31 := w.Comment(t, strings.Repeat("lodestar ", 31)+bm25Padding(1136))
	long32 := w.Comment(t, strings.Repeat("lodestar ", 32)+bm25Padding(1135))
	names := map[string]string{short30: "short30", long32: "long32", long31: "long31"}
	apitest.DrainSearchItems(t, ctx, w.database)

	tx, err := w.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	query := `to_bm25query('lodestar', ` + store.QuoteLiteral(core.SearchBM25IndexForTest) + `)`
	ordered := func(statement string) (order []string, scores []float64) {
		t.Helper()
		rows, err := tx.Query(ctx, statement)
		if err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			var score float64
			if err := rows.Scan(&id, &score); err != nil {
				t.Fatal(err)
			}
			order, scores = append(order, names[id]), append(scores, score)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return order, scores
	}
	text, textScores := ordered(`select s.id, bm25_text_bm25query_score(s.text, ` + query + `) as score
		from search_items s where s.kind = 'comment' order by score, s.written_at desc, s.id`)
	if _, err := tx.Exec(ctx, core.SearchBM25ReadPlanSettingsForTest); err != nil {
		t.Fatal(err)
	}
	index, indexScores := ordered(`select s.id, bm25_get_current_score() from search_items s
		where (s.kind = 'comment') is true order by (s.text || '') <@> ` + query + ` limit 100`)
	if !slices.Equal(index, []string{"short30", "long32", "long31"}) || !slices.Equal(text, []string{"long32", "long31", "short30"}) {
		t.Fatalf("the scan orders the comments %v by %v and their texts %v by %v, want the scan short30, long32, long31 and the texts long32, long31, short30",
			index, indexScores, text, textScores)
	}

	comments, _ := search.ParseSearchKindsForTest([]string{"comment"})
	parameters := *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Text: "lodestar", Kinds: comments, Limit: core.SearchDefaultLimitForTest,
		Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer})
	shallow, _ := core.SearchBM25ReadSQLForTest(core.SearchOneProjectForTest, core.SearchSinceForTest, core.SearchKindsCandidateKindsForTest(comments), 0, core.SearchBM25WideForTest, withRescore(core.SearchBM25ProductionDepthsForTest, 2))
	for _, read := range []struct {
		name, text string
		want       []string
	}{
		{"of depth 2", shallow, []string{"long32", "short30", "long31"}},
		{"at searchBM25RescoreDepth", testserver.Bm25ReadOn(parameters, core.SearchBM25WideForTest), []string{"long32", "long31", "short30"}},
	} {
		var body []string
		for _, item := range bm25BodyList(bm25ReadAnswerOf(t, ctx, w.database, read.text, core.SearchBM25WideForTest, parameters)) {
			body = append(body, names[strings.TrimPrefix(item, "comment ")])
		}
		if !slices.Equal(body, read.want) {
			t.Errorf("the wide read %s answers the comments %v, want %v", read.name, body, read.want)
		}
	}
}

func bm25Padding(words int) string {
	var pad strings.Builder
	for i := range words {
		fmt.Fprintf(&pad, "pad%c%c%c ", 'a'+i%26, 'a'+i/26%26, 'a'+i/676%26)
	}
	return pad.String()
}

func bm25BodyList(read core.SearchBM25ReadForTest) []string {
	var body []string
	for at, list := range core.SearchBM25ReadListsForTest(&read) {
		if list == core.SearchListKeywordForTest {
			body = append(body, core.SearchBM25ReadKindsForTest(&read)[at]+" "+core.SearchBM25ReadIdsForTest(&read)[at])
		}
	}
	return body
}

func TestBM25PlanSettingsRestoreConnectionDefaults(t *testing.T) {
	t.Parallel()
	_, database := testserver.NewTestHandlerWithStore(t)
	defaults, applied := make([]string, len(core.SearchBM25PlanSettingsForTest)), make([]string, len(core.SearchBM25PlanSettingsForTest))
	for i, setting := range core.SearchBM25PlanSettingsForTest {
		applied[i] = strings.Trim(core.SearchBM25PlanSettingsValueForTest(&setting), "'")
		switch core.SearchBM25PlanSettingsValueForTest(&setting) {
		case "off":
			defaults[i] = "on"
		case "'pg_catalog.english'":
			defaults[i] = "pg_catalog.simple"
		case "force_custom_plan":
			defaults[i] = "force_generic_plan"
		default:
			t.Fatalf("choose a distinct startup value for %s=%s", core.SearchBM25PlanSettingsNameForTest(&setting), core.SearchBM25PlanSettingsValueForTest(&setting))
		}
	}
	if len(defaults) == 0 {
		t.Fatal("the settings list is empty")
	}
	database = storetest.Reopened(t, database, func(config *pgxpool.Config) {
		for i, setting := range core.SearchBM25PlanSettingsForTest {
			config.ConnConfig.RuntimeParams[core.SearchBM25PlanSettingsNameForTest(&setting)] = defaults[i]
		}
	})
	ctx := context.Background()
	read := func(tx pgx.Tx) []string {
		t.Helper()
		values := make([]string, len(core.SearchBM25PlanSettingsForTest))
		for i, setting := range core.SearchBM25PlanSettingsForTest {
			if err := tx.QueryRow(ctx, `select current_setting($1)`, core.SearchBM25PlanSettingsNameForTest(&setting)).Scan(&values[i]); err != nil {
				t.Fatalf("read %s: %v", core.SearchBM25PlanSettingsNameForTest(&setting), err)
			}
		}
		return values
	}
	check := func(reset string) []string {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if got := read(tx); !slices.Equal(got, defaults) {
			t.Fatalf("connection defaults = %v, want %v", got, defaults)
		}
		if _, err := tx.Exec(ctx, core.SearchBM25ReadPlanSettingsForTest); err != nil {
			t.Fatal(err)
		}
		if got := read(tx); !slices.Equal(got, applied) {
			t.Fatalf("BM25 settings = %v, want %v", got, applied)
		}
		if _, err := tx.Exec(ctx, reset); err != nil {
			t.Fatal(err)
		}
		return read(tx)
	}
	last := len(core.SearchBM25PlanSettingsForTest) - 1
	var control []string
	for _, setting := range core.SearchBM25PlanSettingsForTest[:last] {
		control = append(control, "set local "+core.SearchBM25PlanSettingsNameForTest(&setting)+" to default")
	}
	wantControl := slices.Clone(defaults)
	wantControl[last] = applied[last]
	if got := check(strings.Join(control, "; ")); !slices.Equal(got, wantControl) {
		t.Fatalf("control after omitting %s reset = %v, want %v", core.SearchBM25PlanSettingsNameForTest(&core.SearchBM25PlanSettingsForTest[last]), got, wantControl)
	}
	if got := check(core.SearchBM25ReadPlanResetForTest); !slices.Equal(got, defaults) {
		t.Fatalf("BM25 reset = %v, want %v", got, defaults)
	}
}

func bm25TextReadLoops(t testing.TB, plan json.RawMessage) float64 {
	t.Helper()
	found := false
	var loops float64
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Relation == "search_items" && node.Alias == "candidate_text" {
			found = true
			loops += node.Loops
		}
	}
	if !found {
		t.Fatal("the plan has no candidate_text node")
	}
	return loops
}

func explainAndReadBM25(t testing.TB, ctx context.Context, database *store.Store, parameters core.SearchParametersForTest) (float64, core.SearchBM25ReadForTest) {
	t.Helper()
	text, path := testserver.Bm25ReadOf(t, database, parameters)
	plan := testserver.ExplainBM25Read(t, ctx, database, "explain (analyze, format json) ", text, path, parameters)
	loops := bm25TextReadLoops(t, plan)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	read, err := testserver.ReadBM25ForTest(ctx, tx, parameters, core.SearchStatementBoundForTest)
	if err != nil {
		t.Fatal(err)
	}
	return loops, read
}

func bm25ReadLists(read core.SearchBM25ReadForTest, id string) (body, title bool) {
	for i, found := range core.SearchBM25ReadIdsForTest(&read) {
		if found == id {
			body = body || core.SearchBM25ReadListsForTest(&read)[i] == core.SearchListKeywordForTest
			title = title || core.SearchBM25ReadListsForTest(&read)[i] == core.SearchListTitleForTest
		}
	}
	return body, title
}

func TestBM25WideReadScoresFromTheAllKindsScanWhileGINIndexIsMissing(t *testing.T) {
	t.Parallel()
	w := newSearchIndexWorld(t, "RIDXS")
	dropSearchIndex(t, w.database, core.SearchBM25CountIndexForTest)
	ctx := context.Background()
	missing, err := w.database.MissingSearchIndexes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	parameters := *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Text: "orrery", Limit: core.SearchDefaultLimitForTest,
		Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer, MissingIndexes: missing})
	plan := testserver.ExplainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", testserver.Bm25ReadOn(parameters, core.SearchBM25WideForTest), core.SearchBM25WideForTest, parameters)
	loops := bm25TextReadLoops(t, plan)
	read := bm25ReadAnswerOf(t, ctx, w.database, testserver.Bm25ReadOn(parameters, core.SearchBM25WideForTest), core.SearchBM25WideForTest, parameters)
	if len(core.SearchBM25ReadIdsForTest(&read)) == 0 || loops != 0 {
		t.Fatalf("missing GIN: the wide read answered %d candidates and looked %v of their texts up by ctid, want candidates and no text looked up",
			len(core.SearchBM25ReadIdsForTest(&read)), loops)
	}
}

// If this test fails because it is brittle, delete it.
func TestBM25NarrowReadScoresEveryTextWhileGINIndexIsMissing(t *testing.T) {
	t.Parallel()
	w := newSearchIndexWorld(t, "RIDXN")
	dropSearchIndex(t, w.database, core.SearchBM25CountIndexForTest)
	ctx := context.Background()
	missing, err := w.database.MissingSearchIndexes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	parameters := *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Text: "orrery", Limit: core.SearchDefaultLimitForTest,
		Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer, MissingIndexes: missing})
	plan := testserver.ExplainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", testserver.Bm25ReadOn(parameters, core.SearchBM25NarrowForTest), core.SearchBM25NarrowForTest, parameters)
	loops := bm25TextReadLoops(t, plan)
	read := bm25ReadAnswerOf(t, ctx, w.database, testserver.Bm25ReadOn(parameters, core.SearchBM25NarrowForTest), core.SearchBM25NarrowForTest, parameters)
	candidates := make(map[string]bool)
	for at, kind := range core.SearchBM25ReadKindsForTest(&read) {
		candidates[kind+" "+core.SearchBM25ReadIdsForTest(&read)[at]] = true
	}
	if len(candidates) == 0 || loops != float64(len(candidates)) {
		t.Fatalf("missing GIN: the narrow read scored %v of its %d candidates %v from their texts, want every one",
			loops, len(candidates), candidates)
	}
}

func TestBM25ReadScoresBuiltKindWhileAllKindIndexIsMissing(t *testing.T) {
	t.Parallel()
	w := newSearchIndexWorld(t, "RIDXK")
	strong := w.searchAtCutWorld.Comment(t, strings.Repeat("orrery ", 30))
	weak := w.searchAtCutWorld.Comment(t, "orrery "+strings.Repeat("unrelated filler ", 100))
	dropSearchIndex(t, w.database, core.SearchBM25IndexForTest)
	ctx := context.Background()
	apitest.DrainSearchItems(t, ctx, w.database)
	missing, err := w.database.MissingSearchIndexes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	kinds, ok := search.ParseSearchKindsForTest([]string{"comment"})
	if !ok {
		t.Fatal("comment kind is not accepted")
	}
	parameters := *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Text: "orrery", Kinds: kinds, Limit: core.SearchDefaultLimitForTest,
		Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer, MissingIndexes: missing})
	loops, read := explainAndReadBM25(t, ctx, w.database, parameters)
	if loops != 0 {
		t.Fatalf("per-kind body scan reread candidate text %v times", loops)
	}
	strongAt, weakAt := slices.Index(core.SearchBM25ReadIdsForTest(&read), strong), slices.Index(core.SearchBM25ReadIdsForTest(&read), weak)
	if strongAt < 0 || weakAt < 0 || strongAt >= weakAt {
		t.Fatalf("comment order %v: want stronger %s before newer weaker %s", core.SearchBM25ReadIdsForTest(&read), strong, weak)
	}
}

// If this test fails because it is brittle, delete it.
func TestBM25ReadKeepsBodyScoreWhenTitleAlsoMatches(t *testing.T) {
	t.Parallel()
	w := newSearchIndexWorld(t, "RIDXD")
	dropSearchIndex(t, w.database, core.SearchBM25IndexForTest)
	ctx := context.Background()
	apitest.DrainSearchItems(t, ctx, w.database)
	missing, err := w.database.MissingSearchIndexes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	kinds, ok := search.ParseSearchKindsForTest([]string{"issue"})
	if !ok {
		t.Fatal("issue kind is not accepted")
	}
	parameters := *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Text: "orrery", Kinds: kinds, Limit: core.SearchDefaultLimitForTest,
		Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer, MissingIndexes: missing})
	loops, read := explainAndReadBM25(t, ctx, w.database, parameters)
	if loops != 0 {
		t.Fatalf("a candidate both scans found was scored from its text %v times", loops)
	}
	body, title := bm25ReadLists(read, w.issue)
	if !body || !title {
		t.Fatalf("issue %s appears in body=%t, title=%t; want both", w.issue, body, title)
	}
}

// If this test fails because it is brittle, delete it.
func TestBM25TitleOnlyCandidateUsesKindTextFallback(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	target := apitest.CreateInteractionIssue(t, handler, "RIDXT", "Orrery", "")
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'RIDXT-' || n, 'RIDXT', n, 'Other ' || n,
		       '{"kind":"user","id":"alice"}', 'U' || n
		  from generate_series(2, $1::int + 1) n`, contracts.SearchKindDepth); err != nil {
		t.Fatalf("write competing issues: %v", err)
	}
	apitest.DrainSearchItems(t, ctx, database)
	if _, err := database.Pool.Exec(ctx, `update search_items
		set text = repeat('orrery ', 30), search = to_tsvector('english', repeat('orrery ', 30))
		where kind = 'issue' and id <> $1`, target.Key); err != nil {
		t.Fatalf("strengthen competing issue text: %v", err)
	}
	dropSearchIndex(t, database, core.SearchBM25IndexForTest)
	missing, err := database.MissingSearchIndexes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	kinds, ok := search.ParseSearchKindsForTest([]string{"issue"})
	if !ok {
		t.Fatal("issue kind is not accepted")
	}
	parameters := *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Text: "orrery", Kinds: kinds, Limit: core.SearchDefaultLimitForTest,
		Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer, MissingIndexes: missing})
	textReads, read := explainAndReadBM25(t, ctx, database, parameters)
	if textReads != 1 {
		t.Fatalf("title-only candidate caused %v text-score lookups; want one", textReads)
	}
	body, title := bm25ReadLists(read, target.Key)
	if body || !title {
		t.Fatalf("issue %s appears in body=%t, title=%t; want title only", target.Key, body, title)
	}
}

func TestEmptyBM25ReadRestoresPlanSettings(t *testing.T) {
	t.Parallel()
	w := newSearchIndexWorld(t, "RIDXP")
	for _, index := range store.SearchIndexes() {
		dropSearchIndex(t, w.database, index.Name)
	}
	ctx := context.Background()
	missing, err := w.database.MissingSearchIndexes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	parameters := *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Text: "orrery", Viewer: apitest.EveryProjectViewer, MissingIndexes: missing})
	if statement := core.SearchStatementsBm25ReadForTest(core.SearchParametersStatementsForTest(parameters)); statement != ([core.SearchBM25PathsForTest]string{}) {
		t.Fatalf("no indexes built, but the BM25 read is %q", statement)
	}
	settingsOf := func(q core.SearchQuerierForTest) []string {
		values := make([]string, len(core.SearchBM25PlanSettingsForTest))
		for i, setting := range core.SearchBM25PlanSettingsForTest {
			if err := q.QueryRow(ctx, "select current_setting($1)", core.SearchBM25PlanSettingsNameForTest(&setting)).Scan(&values[i]); err != nil {
				t.Fatal(err)
			}
		}
		return values
	}
	defaults := settingsOf(w.database.Pool)
	tx, err := api.ServerBeginKeywordReadForTest(w.served, ctx, *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Limit: core.SearchDefaultLimitForTest, Viewer: apitest.EveryProjectViewer}), core.SearchStatementBoundForTest)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	applied := settingsOf(tx)
	if slices.Equal(applied, defaults) {
		t.Fatalf("the transaction did not apply the BM25 settings: %v", applied)
	}
	read, err := core.ReadBM25ForTest(ctx, tx, parameters, core.SearchStatementBoundForTest)
	if err != nil || len(core.SearchBM25ReadIdsForTest(&read)) != 0 {
		t.Fatalf("the empty BM25 read answered %+v, %v", read, err)
	}
	for i, got := range settingsOf(tx) {
		setting := core.SearchBM25PlanSettingsForTest[i]
		if got != defaults[i] {
			t.Errorf("%s after the empty read = %q, want default %q", core.SearchBM25PlanSettingsNameForTest(&setting), got, defaults[i])
		}
	}
}
