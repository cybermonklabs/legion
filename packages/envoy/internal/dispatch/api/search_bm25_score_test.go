package api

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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func TestEachBM25ReadPathOrdersItsCandidatesByItsOwnScore(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := context.Background()
	nearIssue := createInteractionIssue(t, handler, "ORRNEAR", "Survey near", strings.Repeat("orrery ", 30)+bm25Padding(1025))
	farIssue := createInteractionIssue(t, handler, "ORRFAR", "Survey far", strings.Repeat("orrery ", 31)+bm25Padding(1120))
	near, far := nearIssue.Key, farIssue.Key
	parameters := searchParameters{text: "orrery", limit: searchDefaultLimit,
		who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
	drainSearchItems(t, ctx, database)
	nearItem, farItem := "issue "+near, "issue "+far
	fixture := []string{nearItem, farItem, "document " + nearIssue.PrimaryArtifactID, "document " + farIssue.PrimaryArtifactID}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	engine, err := readSearchEngine(ctx, tx, parameters.text)
	if err != nil {
		t.Fatal(err)
	}
	query := store.QuoteLiteral(engine.ranked)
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
	text := collect(`select s.kind || ' ' || s.id, s.written_at, bm25_text_bm25query_score(s.text, to_bm25query(` + query + `, ` + store.QuoteLiteral(searchBM25Index) + `))
		from search_items s`)
	if _, err := tx.Exec(ctx, searchBM25ReadPlanSettings); err != nil {
		t.Fatal(err)
	}
	index := collect(`select s.kind || ' ' || s.id, s.written_at, bm25_get_current_score() from search_items s
		order by (s.text || '') <@> to_bm25query(` + query + `, ` + store.QuoteLiteral(searchBM25Index) + `) limit 100`)
	if _, err := tx.Exec(ctx, searchBM25ReadPlanReset); err != nil {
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
	for path, want := range map[searchBM25Path][]string{searchBM25Wide: texts, searchBM25Narrow: texts} {
		body := bm25BodyList(bm25ReadAnswerOf(t, ctx, database, bm25ReadOn(parameters, path), path, parameters))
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
	short30 := w.comment(t, strings.Repeat("lodestar ", 30)+bm25Padding(1022))
	long31 := w.comment(t, strings.Repeat("lodestar ", 31)+bm25Padding(1136))
	long32 := w.comment(t, strings.Repeat("lodestar ", 32)+bm25Padding(1135))
	names := map[string]string{short30: "short30", long32: "long32", long31: "long31"}
	drainSearchItems(t, ctx, w.database)

	tx, err := w.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	query := `to_bm25query('lodestar', ` + store.QuoteLiteral(searchBM25Index) + `)`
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
	if _, err := tx.Exec(ctx, searchBM25ReadPlanSettings); err != nil {
		t.Fatal(err)
	}
	index, indexScores := ordered(`select s.id, bm25_get_current_score() from search_items s
		where (s.kind = 'comment') is true order by (s.text || '') <@> ` + query + ` limit 100`)
	if !slices.Equal(index, []string{"short30", "long32", "long31"}) || !slices.Equal(text, []string{"long32", "long31", "short30"}) {
		t.Fatalf("the scan orders the comments %v by %v and their texts %v by %v, want the scan short30, long32, long31 and the texts long32, long31, short30",
			index, indexScores, text, textScores)
	}

	comments, _ := parseSearchKinds([]string{"comment"})
	parameters := searchParameters{text: "lodestar", kinds: comments, limit: searchDefaultLimit,
		who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
	shallow, _ := searchBM25ReadSQL(searchOneProject, searchSince, comments.candidateKinds(), 0, searchBM25Wide, searchBM25ProductionDepths.withRescore(2))
	for _, read := range []struct {
		name, text string
		want       []string
	}{
		{"of depth 2", shallow, []string{"long32", "short30", "long31"}},
		{"at searchBM25RescoreDepth", bm25ReadOn(parameters, searchBM25Wide), []string{"long32", "long31", "short30"}},
	} {
		var body []string
		for _, item := range bm25BodyList(bm25ReadAnswerOf(t, ctx, w.database, read.text, searchBM25Wide, parameters)) {
			body = append(body, names[strings.TrimPrefix(item, "comment ")])
		}
		if !slices.Equal(body, read.want) {
			t.Errorf("the wide read %s answers the comments %v, want %v", read.name, body, read.want)
		}
	}
}

func TestTheWideReadScansEveryKindTogether(t *testing.T) {
	t.Parallel()
	w := newConditionWorld(t, "WIDEPASS", 3)
	parameters := conditionSearch("lantern keeper")
	drainSearchItems(t, t.Context(), w.database)
	tx, err := w.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	engine, err := readSearchEngine(t.Context(), tx, parameters.text)
	if err != nil {
		t.Fatal(err)
	}
	_, read, _, err := parameters.candidateRead(t.Context(), tx, engine)
	if err != nil {
		t.Fatal(err)
	}
	plan := explainBM25Read(t, t.Context(), w.database, "explain (analyze, format json) ", read, searchBM25Wide, parameters)
	scans := 0
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Index == searchBM25Index && strings.Contains(node.OrderBy, "<@>") && node.Loops > 0 {
			scans++
		}
	}
	if scans != 1 {
		t.Errorf("the all-kind wide read ran %d ranked body scans, want one shared pass", scans)
	}
}

func TestTheSharedReadIsExactAtItsLimitAndBelowIt(t *testing.T) {
	t.Parallel()
	w := newConditionWorld(t, "PASSEND", 3)
	p := conditionSearch("lantern keeper")
	drainSearchItems(t, t.Context(), w.database)
	var matches int
	if err := w.database.Pool.QueryRow(t.Context(), `select count(*) from search_items where search @@ 'lantern | keeper'::tsquery`).Scan(&matches); err != nil {
		t.Fatal(err)
	}
	if matches < 2 {
		t.Fatalf("the fixture holds %d matches, want more than one", matches)
	}
	want := bm25ReadAnswerOf(t, t.Context(), w.database, bm25ReadOn(p, searchBM25Wide), searchBM25Wide, p)
	for _, extra := range []int{0, 1} {
		depths := searchBM25ProductionDepths
		depths.pass = searchBM25Pass{scan: matches + extra, take: matches + extra}
		read, _ := searchBM25ReadSQL(searchOneProject, searchSince, 0, 0, searchBM25Wide, depths)
		got := bm25ReadAnswerOf(t, t.Context(), w.database, read, searchBM25Wide, p)
		requireBM25ReadEqual(t, fmt.Sprintf("pass %d, index %d", depths.pass.take, matches), got, want)
		if got.fallback != (extra == 0) {
			t.Errorf("pass %d, index %d: fallback=%t, want %t", depths.pass.take, matches, got.fallback, extra == 0)
		}
		if slices.Contains(got.kinds, "ask") {
			t.Error("the read answered an ask, but the fixture has none")
		}
	}
}

func TestTheSharedReadMatchesTodaysScoresTiesAndPages(t *testing.T) {
	t.Parallel()
	w := newHiddenTwinWorld(t, "score comparison")
	bm25PlantPassRows(t, w)
	for _, tied := range []bool{false, true} {
		if tied {
			seedExec(t, w.database, "exact ties at the candidate cut", `update search_items set
				text = 'password password padding', search = to_tsvector('english', 'password'), name = ''
				where project_key = 'HOME' and search @@ 'password'::tsquery`)
		}
		for _, login := range []string{hiddenRowsReader, hiddenRowsRestrictedReader} {
			for _, scope := range []string{"every", "one", "several"} {
				p := searchParameters{text: "password", who: model.BrowserActor(login), viewer: w.viewer(t, login), limit: 7, offset: 3}
				switch scope {
				case "one":
					p.project = "HOME"
				case "several":
					p.projects = []string{"HOME", "SIDE"}
				}
				window := p.projectScope()
				before, _ := p.bm25Read(searchBM25Wide)
				wantScores := bm25ScoredRows(t, w.database, before, p)
				wantRead := bm25ReadAnswerOf(t, t.Context(), w.database, before, searchBM25Wide, p)
				wantPage := bm25PageOfRead(t, w.database, p, wantRead)
				for _, limit := range []int{1, 620, 1000} {
					depths := searchBM25ProductionDepths
					depths.pass = searchBM25Pass{scan: limit, take: limit}
					read, _ := searchBM25ReadSQL(window, searchSince, 0, 0, searchBM25Wide, depths)
					name := fmt.Sprintf("ties=%t reader=%s scope=%s pass=%d", tied, login, scope, limit)
					got := bm25ReadAnswerOf(t, t.Context(), w.database, read, searchBM25Wide, p)
					requireBM25ReadEqual(t, name, got, wantRead)
					if !tied && (limit == 1 || limit == 1000) && got.fallback != (limit == 1) {
						t.Errorf("%s: fallback=%t, want %t", name, got.fallback, limit == 1)
					}
					if scores := bm25ScoredRows(t, w.database, read, p); !slices.Equal(scores, wantScores) {
						t.Errorf("%s: rows or scores differ from today's statement", name)
					}
					page := bm25PageOfRead(t, w.database, p, got)
					if !slices.Equal(page.rows, wantPage.rows) || page.total != wantPage.total ||
						page.reachable != wantPage.reachable || len(page.items) != len(wantPage.items) {
						t.Errorf("%s: page, scores, snippets, total, reachable, cap or page length differ from today's statement", name)
					}
				}
			}
		}
	}
}

func TestTheSharedReadFallsBackAtTheRoundingBoundary(t *testing.T) {
	t.Parallel()
	w := newBM25PassTwinWorld(t, "rounding boundary")
	seedExec(t, w.database, "extend the tied group across the reach", `insert into comments (id, issue_key, author, body)
		select md5('pass-comment-' || n)::uuid, $1, '{"kind":"user","id":"alice"}', 'Pass comment' from generate_series(106,600) n`, w.base.host)
	drainSearchItems(t, t.Context(), w.database)
	seedExec(t, w.database, "measure the kinds for the bounded tie group", `analyze search_items`)
	for _, row := range []struct {
		name     string
		query    string
		words    string
		count    int
		limit    int
		tied     bool
		fallback bool
	}{
		{"one-word tie", "password", "password", 105, 1000, true, false},
		{"two-word tie", "password beacon", "password beacon", 105, 1000, true, false},
		{"three-word tie", "password beacon lantern", "password beacon lantern", 105, 1000, true, true},
		{"one of three words tied", "password beacon lantern", "password", 105, 1000, true, false},
		{"two of three words tied", "password beacon lantern", "password beacon", 105, 1000, true, false},
		{"separated cut", "password beacon lantern", "password beacon lantern", 105, 1000, false, false},
		{"full with exactly one hundred", "password", "password", 100, 100, true, true},
		{"not full with exactly one hundred", "password", "password", 100, 101, true, false},
		{"tie of two hundred rows", "password", "password", 200, 1000, true, false},
		{"tie of more than two hundred rows", "password", "password", 201, 1000, true, false},
		{"tie exceeds todays batch reach", "password", "password", 600, 5000, true, true},
		{"tie reaches the last taken row", "password", "password", 105, 103, true, true},
		{"descending tied addresses", "password", "password", 105, 1000, true, true},
		{"missing kind share with a full pass", "password", "password", 105, 300, true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			seedExec(t, w.database, "clear the preceding matches", `update search_items set text = 'unrelated', search = ''::tsvector, name = ''`)
			seedExec(t, w.database, "tie or separate the comment cut", `update search_items set
				text = $1 || case when $3 or candidates.n <= 100 then '' else repeat(' padding', 1000) end,
				search = to_tsvector('english', $1)
				from (select id as candidate_id, row_number() over (order by id) as n from search_items where kind = 'comment'
					and id in (select id::text from comments where body = 'Pass comment')) candidates
				where kind = 'comment' and id = candidates.candidate_id and candidates.n <= $2`, row.words, row.count, row.tied)
			if row.count == 600 {
				seedExec(t, w.database, "make the word cover the index", `update search_items set text = 'password'`)
			}
			if strings.HasPrefix(row.name, "missing kind share") {
				seedExec(t, w.database, "fill the pass after the tied group", `update search_items set
					text = 'password' || repeat(' padding', 1000) where search = ''::tsvector`)
			}
			if _, err := w.database.Pool.Exec(t.Context(), `vacuum full search_items`); err != nil {
				t.Fatal(err)
			}
			seedExec(t, w.database, "measure the tied rows", `analyze search_items`)
			if strings.HasPrefix(row.name, "missing kind share") {
				seedExec(t, w.database, "remove the kind share", `delete from pg_statistic
					where starelid = 'search_items'::regclass and staattnum =
						(select attnum from pg_attribute where attrelid = 'search_items'::regclass and attname = 'kind')`)
				var share *float64
				if err := w.database.Pool.QueryRow(t.Context(), searchBM25ColumnShare("kind", "m.value = 'comment'")).Scan(&share); err != nil {
					t.Fatal(err)
				}
				if share != nil {
					t.Fatalf("the missing kind share is %v, want NULL", *share)
				}
			}
			p := conditionSearch(row.query)
			tx, err := w.database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			engine, err := readSearchEngine(t.Context(), tx, row.query)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(t.Context(), searchBM25ReadPlanSettings); err != nil {
				t.Fatal(err)
			}
			depths := searchBM25ProductionDepths
			depths.pass = searchBM25Pass{scan: row.limit, take: row.limit}
			shared, names := searchBM25ReadSQL(searchOneProject, searchSince, 0, 0, searchBM25Wide, depths)
			if row.name == "descending tied addresses" {
				shared = strings.NewReplacer(
					"array_agg(p.item)", "array_agg(p.item order by p.score, p.item desc)",
					"array_agg(p.score)", "array_agg(p.score order by p.score, p.item desc)").Replace(shared)
			}
			today, _ := p.bm25Read(searchBM25Wide)
			collect := func(statement string) searchBM25Read {
				t.Helper()
				rows, err := tx.Query(t.Context(), statement, searchBM25ReadArguments(p, engine, names)...)
				if err != nil {
					t.Fatal(err)
				}
				read, err := scanBM25Read(rows, engine)
				if err != nil {
					t.Fatal(err)
				}
				return read
			}
			want, got := collect(today), collect(shared)
			wantRows, gotRows := bm25ReadRows(want), bm25ReadRows(got)
			slices.Sort(wantRows)
			slices.Sort(gotRows)
			if !slices.Equal(gotRows, wantRows) || len(gotRows) != 100 {
				t.Errorf("shared read returned another set at the cut: got %d rows, want today's 100", len(gotRows))
			}
			if got.fallback != row.fallback {
				t.Errorf("fallback=%t, want %t for %s", got.fallback, row.fallback, row.name)
			}
			if row.name == "tie reaches the last taken row" {
				if arms := bm25FallbackArms(t, w.database, shared, p); arms != 5 {
					t.Errorf("%v kinds fell back, want the four with too few rows and the comments, whose tied group the pass may have cut", arms)
				}
			}
		})
	}
}

func TestTheSharedReadKeepsTodaysTiedSetAfterASecondScoringPass(t *testing.T) {
	t.Parallel()
	w := newBM25PassTwinWorld(t, "tied addresses")
	seedExec(t, w.database, "keep the tied comments ahead of other kinds", `update search_items set
		text = 'password' || case when kind = 'comment' and id in (select id::text from comments where body = 'Pass comment')
			then '' else repeat(' padding', 1000) end,
		search = case when kind = 'comment' and id in (select id::text from comments where body = 'Pass comment')
			then to_tsvector('english', 'password') else ''::tsvector end, name = ''`)
	if _, err := w.database.Pool.Exec(t.Context(), `vacuum search_items`); err != nil {
		t.Fatal(err)
	}
	seedExec(t, w.database, "keep the dead entries until the rescan", `alter table search_items set (autovacuum_enabled = false)`)
	tx, err := w.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), searchBM25ReadPlanSettings); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `update search_items s set text = s.text || ' '
		from (select id from search_items where kind = 'comment' and search @@ 'password'::tsquery order by ctid limit 60) old
		where s.kind = 'comment' and s.id = old.id`); err != nil {
		t.Fatal(err)
	}
	p := conditionSearch("password")
	engine, err := readSearchEngine(t.Context(), tx, p.text)
	if err != nil {
		t.Fatal(err)
	}
	depths := searchBM25ProductionDepths
	depths.pass = searchBM25Pass{scan: 200, take: 150}
	shared, names := searchBM25ReadSQL(searchOneProject, searchSince, 0, 0, searchBM25Wide, depths)
	today, _ := p.bm25Read(searchBM25Wide)
	collect := func(statement string) searchBM25Read {
		t.Helper()
		rows, err := tx.Query(t.Context(), statement, searchBM25ReadArguments(p, engine, names)...)
		if err != nil {
			t.Fatal(err)
		}
		read, err := scanBM25Read(rows, engine)
		if err != nil {
			t.Fatal(err)
		}
		return read
	}
	want := collect(today)
	var reset, scans int
	if err := tx.QueryRow(t.Context(), `select bm25_debug_scoring_passes(true)`).Scan(&reset); err != nil {
		t.Fatal(err)
	}
	got := collect(shared)
	if err := tx.QueryRow(t.Context(), `select bm25_debug_scoring_passes()`).Scan(&scans); err != nil {
		t.Fatal(err)
	}
	if scans < 2 {
		t.Errorf("the dead entries caused %d scoring passes, want at least two", scans)
	}
	gotRows, wantRows := bm25ReadRows(got), bm25ReadRows(want)
	slices.Sort(gotRows)
	slices.Sort(wantRows)
	if !slices.Equal(gotRows, wantRows) || len(gotRows) != 100 {
		t.Errorf("after the rescan, shared read returned another tied set: got %d rows, want today's 100", len(gotRows))
	}
}

func TestTheSharedReadKeepsTodaysTiedSetAfterAHOTUpdate(t *testing.T) {
	t.Parallel()
	w := newBM25PassTwinWorld(t, "HOT at the cut")
	seedExec(t, w.database, "leave page room for the HOT update", `alter table search_items set (fillfactor = 60, autovacuum_enabled = false)`)
	seedExec(t, w.database, "make the comments tie", `update search_items set
		text = case when kind = 'comment' and id in (select id::text from comments where body = 'Pass comment')
			then 'password notes' else 'unrelated' end,
		search = case when kind = 'comment' and id in (select id::text from comments where body = 'Pass comment')
			then to_tsvector('english', 'password notes') else ''::tsvector end, name = ''`)
	seedExec(t, w.database, "put the tied comments side by side", `create index search_items_tied on search_items ((text = 'password notes'), id)`)
	seedExec(t, w.database, "put the tied comments side by side", `cluster search_items using search_items_tied`)
	seedExec(t, w.database, "put the tied comments side by side", `drop index search_items_tied`)
	seedExec(t, w.database, "measure the HOT fixture", `analyze search_items`)
	p := conditionSearch("password")
	tx, err := w.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), searchBM25ReadPlanSettings); err != nil {
		t.Fatal(err)
	}
	var before, next, after string
	if err := tx.QueryRow(t.Context(), `select a[100]::text, a[101]::text from (select array_agg(ctid order by ctid) as a
		from search_items where kind = 'comment' and search @@ 'password'::tsquery) tied`).Scan(&before, &next); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(t.Context(), `update search_items set node_id = node_id || 'x'
		where ctid = $1::tid returning ctid::text`, before).Scan(&after); err != nil {
		t.Fatal(err)
	}
	page := func(address string) string {
		first, _, _ := strings.Cut(address, ",")
		return first
	}
	if before == after || page(before) != page(after) || page(before) != page(next) {
		t.Fatalf("the hundredth tied row moved from %s to %s and the next is at %s, want all three in one page", before, after, next)
	}
	engine, err := readSearchEngine(t.Context(), tx, p.text)
	if err != nil {
		t.Fatal(err)
	}
	depths := searchBM25ProductionDepths
	depths.pass = searchBM25Pass{scan: 1000, take: 1000}
	shared, names := searchBM25ReadSQL(searchOneProject, searchSince, 0, 0, searchBM25Wide, depths)
	today, _ := p.bm25Read(searchBM25Wide)
	var answers []searchBM25Read
	for _, statement := range []string{today, shared} {
		rows, err := tx.Query(t.Context(), statement, searchBM25ReadArguments(p, engine, names)...)
		if err != nil {
			t.Fatal(err)
		}
		answer, err := scanBM25Read(rows, engine)
		if err != nil {
			t.Fatal(err)
		}
		answers = append(answers, answer)
	}
	got, want := bm25ReadRows(answers[1]), bm25ReadRows(answers[0])
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) || len(got) != 100 {
		t.Errorf("the HOT-updated tie returned another set: got %d rows, want today's 100", len(got))
	}
}

func TestTheSharedPassStopsBeforeADeadRowStartsAnotherScoringPass(t *testing.T) {
	t.Parallel()
	w := newBM25PassTwinWorld(t, "dead row")
	seedExec(t, w.database, "disable vacuum while the dead entry is measured", `alter table search_items set (autovacuum_enabled = false)`)
	seedExec(t, w.database, "make every pass row match", `update search_items set text = 'password beacon', search = to_tsvector('english', 'password beacon')`)
	if _, err := w.database.Pool.Exec(t.Context(), `vacuum search_items`); err != nil {
		t.Fatal(err)
	}
	tx, err := w.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), searchBM25ReadPlanSettings); err != nil {
		t.Fatal(err)
	}
	p := conditionSearch("password beacon")
	engine, err := readSearchEngine(t.Context(), tx, p.text)
	if err != nil {
		t.Fatal(err)
	}
	args := searchBM25ReadArguments(p, engine, false)
	args = args[:2]
	pass := (searchBM25PassLimits{scanned: 500, taken: 500 * searchBM25PassTaken / searchBM25PassScanned}).limit(1)
	statement := "select count(*) from (" + searchBM25SharedPass(pass) + ") taken"
	var rawPlan []byte
	if err := tx.QueryRow(t.Context(), "explain (analyze, format json) "+statement, args...).Scan(&rawPlan); err != nil {
		t.Fatal(err)
	}
	plan := explaintest.OnePlan(t, rawPlan)
	limits := 0
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Type == "Limit" {
			limits++
		}
	}
	if limits != 2 {
		t.Errorf("shared pass has %d Limit nodes, want two", limits)
	}
	count := func() (int, int) {
		t.Helper()
		var reset, rows, scans int
		if err := tx.QueryRow(t.Context(), `select bm25_debug_scoring_passes(true)`).Scan(&reset); err != nil {
			t.Fatal(err)
		}
		if err := tx.QueryRow(t.Context(), statement, args...).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		if err := tx.QueryRow(t.Context(), `select bm25_debug_scoring_passes()`).Scan(&scans); err != nil {
			t.Fatal(err)
		}
		return rows, scans
	}
	if rows, scans := count(); rows != pass.take || scans != 1 {
		t.Fatalf("before the dead row: rows=%d scans=%d, want %d and 1", rows, scans, pass.take)
	}
	if _, err := tx.Exec(t.Context(), `update search_items s set text = s.text || ' '
		from (select kind, id from search_items order by (text || '') <@> to_bm25query('password beacon', 'search_items_bm25') limit 1) best
		where s.kind = best.kind and s.id = best.id`); err != nil {
		t.Fatal(err)
	}
	if rows, scans := count(); rows != pass.take || scans != 1 {
		t.Errorf("with a dead row among the best %d: rows=%d scans=%d, want %d and 1", pass.scan, rows, scans, pass.take)
	}
	if _, err := tx.Exec(t.Context(), `update search_items s set text = s.text || ' '
		from (select kind, id from search_items order by (text || '') <@> to_bm25query('password beacon', 'search_items_bm25') limit $1) best
		where s.kind = best.kind and s.id = best.id`, pass.scan-pass.take+1); err != nil {
		t.Fatal(err)
	}
	depths := searchBM25ProductionDepths
	depths.pass = pass
	shared, names := searchBM25ReadSQL(searchOneProject, searchSince, 0, 0, searchBM25Wide, depths)
	today, _ := p.bm25Read(searchBM25Wide)
	var answers []searchBM25Read
	for _, query := range []string{today, shared} {
		rows, err := tx.Query(t.Context(), query, searchBM25ReadArguments(p, engine, names)...)
		if err != nil {
			t.Fatal(err)
		}
		read, err := scanBM25Read(rows, engine)
		if err != nil {
			t.Fatal(err)
		}
		answers = append(answers, read)
	}
	requireBM25ReadEqual(t, "more dead entries than the margin", answers[1], answers[0])
}

func bm25ScoredRows(t *testing.T, database *store.Store, statement string, p searchParameters) []string {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	engine, err := readSearchEngine(t.Context(), tx, p.text)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), searchBM25ReadPlanSettings); err != nil {
		t.Fatal(err)
	}
	statement = strings.Replace(statement, "select list, kind, id, written_at\n", "select list, kind, id, written_at, first, second\n", 1)
	_, names := p.bm25Read(searchBM25Wide)
	rows, err := tx.Query(t.Context(), statement, searchBM25ReadArguments(p, engine, names)...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var scored []string
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			t.Fatal(err)
		}
		if values[0] != searchBM25FallbackList {
			scored = append(scored, fmt.Sprint(values...))
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return scored
}

func bm25PageOfRead(t *testing.T, database *store.Store, p searchParameters, read searchBM25Read) statementAnswer {
	t.Helper()
	var matched int64
	if err := database.Pool.QueryRow(t.Context(), p.bm25Count(), searchBM25CountArguments(p, read.engine)...).Scan(&matched); err != nil {
		t.Fatal(err)
	}
	read.matched = &matched
	arguments := searchBM25StatementArguments(searchQueryArguments(t.Context(), p), read, false)
	return readStatementAnswer(t, t.Context(), database, p.keywordStatement(), arguments, nil)
}

func bm25Padding(words int) string {
	var pad strings.Builder
	for i := range words {
		fmt.Fprintf(&pad, "pad%c%c%c ", 'a'+i%26, 'a'+i/26%26, 'a'+i/676%26)
	}
	return pad.String()
}

func bm25BodyList(read searchBM25Read) []string {
	var body []string
	for at, list := range read.lists {
		if list == searchListKeyword {
			body = append(body, read.kinds[at]+" "+read.ids[at])
		}
	}
	return body
}

func TestBM25PlanSettingsRestoreConnectionDefaults(t *testing.T) {
	t.Parallel()
	_, database := newTestHandlerWithStore(t)
	defaults, applied := make([]string, len(searchBM25PlanSettings)), make([]string, len(searchBM25PlanSettings))
	for i, setting := range searchBM25PlanSettings {
		applied[i] = strings.Trim(setting.value, "'")
		switch setting.value {
		case "off":
			defaults[i] = "on"
		case "'pg_catalog.english'":
			defaults[i] = "pg_catalog.simple"
		default:
			t.Fatalf("choose a distinct startup value for %s=%s", setting.name, setting.value)
		}
	}
	if len(defaults) == 0 {
		t.Fatal("the settings list is empty")
	}
	database = storetest.Reopened(t, database, func(config *pgxpool.Config) {
		for i, setting := range searchBM25PlanSettings {
			config.ConnConfig.RuntimeParams[setting.name] = defaults[i]
		}
	})
	ctx := context.Background()
	read := func(tx pgx.Tx) []string {
		t.Helper()
		values := make([]string, len(searchBM25PlanSettings))
		for i, setting := range searchBM25PlanSettings {
			if err := tx.QueryRow(ctx, `select current_setting($1)`, setting.name).Scan(&values[i]); err != nil {
				t.Fatalf("read %s: %v", setting.name, err)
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
		if _, err := tx.Exec(ctx, searchBM25ReadPlanSettings); err != nil {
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
	last := len(searchBM25PlanSettings) - 1
	var control []string
	for _, setting := range searchBM25PlanSettings[:last] {
		control = append(control, "set local "+setting.name+" to default")
	}
	wantControl := slices.Clone(defaults)
	wantControl[last] = applied[last]
	if got := check(strings.Join(control, "; ")); !slices.Equal(got, wantControl) {
		t.Fatalf("control after omitting %s reset = %v, want %v", searchBM25PlanSettings[last].name, got, wantControl)
	}
	if got := check(searchBM25ReadPlanReset); !slices.Equal(got, defaults) {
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

func explainAndReadBM25(t testing.TB, ctx context.Context, database *store.Store, parameters searchParameters) (float64, searchBM25Read) {
	t.Helper()
	text, path := bm25ReadOf(t, database, parameters)
	plan := explainBM25Read(t, ctx, database, "explain (analyze, format json) ", text, path, parameters)
	loops := bm25TextReadLoops(t, plan)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	read, err := readBM25ForTest(ctx, tx, parameters, searchStatementBound)
	if err != nil {
		t.Fatal(err)
	}
	return loops, read
}

func bm25ReadLists(read searchBM25Read, id string) (body, title bool) {
	for i, found := range read.ids {
		if found == id {
			body = body || read.lists[i] == searchListKeyword
			title = title || read.lists[i] == searchListTitle
		}
	}
	return body, title
}

func TestBM25WideReadScoresFromTheAllKindsScanWhileGINIndexIsMissing(t *testing.T) {
	t.Parallel()
	w := newSearchIndexWorld(t, "RIDXS")
	dropSearchIndex(t, w.database, searchBM25CountIndex)
	ctx := context.Background()
	missing, err := w.database.MissingSearchIndexes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	parameters := searchParameters{text: "orrery", limit: searchDefaultLimit,
		who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer, missingIndexes: missing}
	plan := explainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", bm25ReadOn(parameters, searchBM25Wide), searchBM25Wide, parameters)
	loops := bm25TextReadLoops(t, plan)
	read := bm25ReadAnswerOf(t, ctx, w.database, bm25ReadOn(parameters, searchBM25Wide), searchBM25Wide, parameters)
	if len(read.ids) == 0 || loops != 0 {
		t.Fatalf("missing GIN: the wide read answered %d candidates and looked %v of their texts up by ctid, want candidates and no text looked up",
			len(read.ids), loops)
	}
}

// If this test fails because it is brittle, delete it.
func TestBM25NarrowReadScoresEveryTextWhileGINIndexIsMissing(t *testing.T) {
	t.Parallel()
	w := newSearchIndexWorld(t, "RIDXN")
	dropSearchIndex(t, w.database, searchBM25CountIndex)
	ctx := context.Background()
	missing, err := w.database.MissingSearchIndexes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	parameters := searchParameters{text: "orrery", limit: searchDefaultLimit,
		who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer, missingIndexes: missing}
	plan := explainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", bm25ReadOn(parameters, searchBM25Narrow), searchBM25Narrow, parameters)
	loops := bm25TextReadLoops(t, plan)
	read := bm25ReadAnswerOf(t, ctx, w.database, bm25ReadOn(parameters, searchBM25Narrow), searchBM25Narrow, parameters)
	candidates := make(map[string]bool)
	for at, kind := range read.kinds {
		candidates[kind+" "+read.ids[at]] = true
	}
	if len(candidates) == 0 || loops != float64(len(candidates)) {
		t.Fatalf("missing GIN: the narrow read scored %v of its %d candidates %v from their texts, want every one",
			loops, len(candidates), candidates)
	}
}

func TestBM25ReadScoresBuiltKindWhileAllKindIndexIsMissing(t *testing.T) {
	t.Parallel()
	w := newSearchIndexWorld(t, "RIDXK")
	strong := w.searchAtCutWorld.comment(t, strings.Repeat("orrery ", 30))
	weak := w.searchAtCutWorld.comment(t, "orrery "+strings.Repeat("unrelated filler ", 100))
	dropSearchIndex(t, w.database, searchBM25Index)
	ctx := context.Background()
	drainSearchItems(t, ctx, w.database)
	missing, err := w.database.MissingSearchIndexes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	kinds, ok := parseSearchKinds([]string{"comment"})
	if !ok {
		t.Fatal("comment kind is not accepted")
	}
	parameters := searchParameters{text: "orrery", kinds: kinds, limit: searchDefaultLimit,
		who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer, missingIndexes: missing}
	loops, read := explainAndReadBM25(t, ctx, w.database, parameters)
	if loops != 0 {
		t.Fatalf("per-kind body scan reread candidate text %v times", loops)
	}
	strongAt, weakAt := slices.Index(read.ids, strong), slices.Index(read.ids, weak)
	if strongAt < 0 || weakAt < 0 || strongAt >= weakAt {
		t.Fatalf("comment order %v: want stronger %s before newer weaker %s", read.ids, strong, weak)
	}
}

// If this test fails because it is brittle, delete it.
func TestBM25ReadKeepsBodyScoreWhenTitleAlsoMatches(t *testing.T) {
	t.Parallel()
	w := newSearchIndexWorld(t, "RIDXD")
	dropSearchIndex(t, w.database, searchBM25Index)
	ctx := context.Background()
	drainSearchItems(t, ctx, w.database)
	missing, err := w.database.MissingSearchIndexes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	kinds, ok := parseSearchKinds([]string{"issue"})
	if !ok {
		t.Fatal("issue kind is not accepted")
	}
	parameters := searchParameters{text: "orrery", kinds: kinds, limit: searchDefaultLimit,
		who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer, missingIndexes: missing}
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
	handler, database := newTestHandlerWithStore(t)
	target := createInteractionIssue(t, handler, "RIDXT", "Orrery", "")
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'RIDXT-' || n, 'RIDXT', n, 'Other ' || n,
		       '{"kind":"user","id":"alice"}', 'U' || n
		  from generate_series(2, $1::int + 1) n`, contracts.SearchKindDepth); err != nil {
		t.Fatalf("write competing issues: %v", err)
	}
	drainSearchItems(t, ctx, database)
	if _, err := database.Pool.Exec(ctx, `update search_items
		set text = repeat('orrery ', 30), search = to_tsvector('english', repeat('orrery ', 30))
		where kind = 'issue' and id <> $1`, target.Key); err != nil {
		t.Fatalf("strengthen competing issue text: %v", err)
	}
	dropSearchIndex(t, database, searchBM25Index)
	missing, err := database.MissingSearchIndexes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	kinds, ok := parseSearchKinds([]string{"issue"})
	if !ok {
		t.Fatal("issue kind is not accepted")
	}
	parameters := searchParameters{text: "orrery", kinds: kinds, limit: searchDefaultLimit,
		who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer, missingIndexes: missing}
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
	parameters := searchParameters{text: "orrery", viewer: everyProjectViewer, missingIndexes: missing}
	if statement := parameters.statements().bm25Read; statement != ([searchBM25Paths]string{}) {
		t.Fatalf("no indexes built, but the BM25 read is %q", statement)
	}
	settingsOf := func(q searchQuerier) []string {
		values := make([]string, len(searchBM25PlanSettings))
		for i, setting := range searchBM25PlanSettings {
			if err := q.QueryRow(ctx, "select current_setting($1)", setting.name).Scan(&values[i]); err != nil {
				t.Fatal(err)
			}
		}
		return values
	}
	defaults := settingsOf(w.database.Pool)
	tx, err := w.served.beginKeywordRead(ctx, searchParameters{limit: searchDefaultLimit, viewer: everyProjectViewer}, searchStatementBound)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	applied := settingsOf(tx)
	if slices.Equal(applied, defaults) {
		t.Fatalf("the transaction did not apply the BM25 settings: %v", applied)
	}
	read, err := readBM25(ctx, tx, parameters, searchStatementBound)
	if err != nil || len(read.ids) != 0 {
		t.Fatalf("the empty BM25 read answered %+v, %v", read, err)
	}
	for i, got := range settingsOf(tx) {
		setting := searchBM25PlanSettings[i]
		if got != defaults[i] {
			t.Errorf("%s after the empty read = %q, want default %q", setting.name, got, defaults[i])
		}
	}
}
