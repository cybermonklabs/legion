package api

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The bm25 read takes each candidate's text score from one ordered scan of the index over every
// kind (searchBM25Index), read from the index's postings, and computes none from a candidate's
// text where the scan reached it (searchBM25ReadSQL): computing a score from the text reads and
// parses all of it, and that was 485 ms of a 500 ms read on the load test's seed. In the read's
// analyzed plan the scan of searchBM25Index runs once and reads the candidates and the specs that
// hold the word too, and the read of a candidate's text by its ctid, for a candidate the scan did
// not reach, never runs. For this fixture the body list still holds the candidates in the order of
// the score computed from each text within 1e-6: the issues are written best match first, so an
// order the scores did not set (the newest first) is the reverse of it.
//
// Control: with the read's coalesce taking the score computed from the text first and the scan's
// second, the read of each candidate's text ran once a candidate (loops 24) and this test failed.
func TestTheBM25ReadScoresItsCandidatesFromOneScanOfTheIndex(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := context.Background()
	const issues = 12
	for at := range issues {
		repeats := issues - at
		spec := strings.Repeat("The orrery turns once a day. ", repeats) + strings.Repeat("Filler words of the survey. ", at+1)
		createInteractionIssue(t, handler, fmt.Sprintf("ORRERY%c", 'A'+at), fmt.Sprintf("Survey %d", at), spec)
	}
	parameters := searchParameters{text: "orrery", limit: searchDefaultLimit,
		who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}

	plan := explainBM25Read(t, ctx, database, "explain (analyze, format json) ", bm25ReadOf(parameters), parameters)
	var scans, texts []explaintest.Node
	var reads []string
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Relation == "search_items" {
			reads = append(reads, fmt.Sprintf("%s alias %q loops %v rows %v", node, node.Alias, node.Loops, node.Rows))
		}
		switch {
		case node.Index == searchBM25Index:
			scans = append(scans, node)
		case node.Relation == "search_items" && node.Alias == "candidate_text":
			texts = append(texts, node)
		}
	}
	// The scan reads the issues and their specs, which hold the word too, in score order, and stops
	// once it has read every candidate.
	if len(scans) != 1 || scans[0].Type != "Index Scan" || scans[0].OrderBy == "" || scans[0].Loops != 1 ||
		scans[0].Rows < issues || scans[0].Rows > 2*issues {
		t.Fatalf("the read's scans of %s are %+v, want one ordered Index Scan that runs once and reads the %d candidates and at most "+
			"their %d specs; the read's reads of search_items are:\n%s", searchBM25Index, scans, issues, issues, strings.Join(reads, "\n"))
	}
	if len(texts) != 1 || texts[0].Loops != 0 {
		t.Fatalf("the read's reads of a candidate's text by its ctid are %v, want one that never runs; the read's reads of search_items are:\n%s",
			texts, strings.Join(reads, "\n"))
	}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	read, err := readBM25ForTest(ctx, tx, parameters, SearchStatementBound)
	if err != nil {
		t.Fatalf("run the bm25 read: %v", err)
	}
	var ids []string
	for at, list := range read.lists {
		if list == searchListKeyword && read.kinds[at] == "issue" {
			ids = append(ids, read.ids[at])
		}
	}
	if len(ids) != issues {
		t.Fatalf("the body list holds %v, want the %d issues", ids, issues)
	}
	score := func(id string) float64 {
		var computed float64
		if err := tx.QueryRow(ctx, `select bm25_text_bm25query_score(text, to_bm25query($1, `+store.QuoteLiteral(searchBM25Index)+`))
			from search_items where kind = 'issue' and id = $2`, read.engine.ranked, id).Scan(&computed); err != nil {
			t.Fatalf("score %s from its text: %v", id, err)
		}
		return computed
	}
	for at := 1; at < len(ids); at++ {
		// Scores are negative, the best match the lowest.
		if before, after := score(ids[at-1]), score(ids[at]); before > after+1e-6 {
			t.Errorf("the body list holds %s (%v) before %s (%v), want the better score first: %v", ids[at-1], before, ids[at], after, ids)
		}
	}
}

// Omitting one reset must leave that setting changed; the other three must return to
// their connection defaults. The control omits enable_sort's reset in its own transaction.
func TestBM25PlanSettingsRestoreConnectionDefaults(t *testing.T) {
	t.Parallel()
	_, database := newTestHandlerWithStore(t)
	database = storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["enable_seqscan"] = "on"
		config.ConnConfig.RuntimeParams["enable_bitmapscan"] = "on"
		config.ConnConfig.RuntimeParams["enable_sort"] = "on"
		config.ConnConfig.RuntimeParams["default_text_search_config"] = "pg_catalog.simple"
	})
	ctx := context.Background()
	read := func(tx pgx.Tx) [4]string {
		t.Helper()
		var values [4]string
		err := tx.QueryRow(ctx, `select current_setting('enable_seqscan'),
			current_setting('enable_bitmapscan'), current_setting('enable_sort'),
			current_setting('default_text_search_config')`).Scan(&values[0], &values[1], &values[2], &values[3])
		if err != nil {
			t.Fatal(err)
		}
		return values
	}
	check := func(reset string) [4]string {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if got := read(tx); got != [4]string{"on", "on", "on", "pg_catalog.simple"} {
			t.Fatalf("connection defaults = %v", got)
		}
		if _, err := tx.Exec(ctx, searchBM25ReadPlanSettings); err != nil {
			t.Fatal(err)
		}
		if got := read(tx); got != [4]string{"off", "off", "off", "pg_catalog.english"} {
			t.Fatalf("BM25 settings = %v", got)
		}
		if _, err := tx.Exec(ctx, reset); err != nil {
			t.Fatal(err)
		}
		return read(tx)
	}
	control := strings.Replace(searchBM25ReadPlanReset, "set local enable_sort to default; ", "", 1)
	if control == searchBM25ReadPlanReset {
		t.Fatal("control did not remove the sort reset")
	}
	if got := check(control); got != [4]string{"on", "on", "off", "pg_catalog.simple"} {
		t.Fatalf("control after omitting sort reset = %v", got)
	}
	if got := check(searchBM25ReadPlanReset); got != [4]string{"on", "on", "on", "pg_catalog.simple"} {
		t.Fatalf("BM25 reset = %v", got)
	}
}

// Equal texts can receive different index scores before and after a spill: the memtable uses
// the exact document length while spilled segments and the fallback use fieldnorm's rounded
// length. Spilling the second row is the control: it removes the score difference.
func TestBM25FreshAndSpilledDocumentLengths(t *testing.T) {
	t.Parallel()
	_, database := newTestHandlerWithStore(t)
	ctx := context.Background()
	for _, statement := range []string{
		`create table score_probe (id int primary key, body text)`,
		`insert into score_probe select i, repeat('filler ', 300) from generate_series(1, 20) i`,
		`create index score_probe_bm25 on score_probe using bm25 (body) with (text_config='english')`,
		`insert into score_probe values (101, 'orrery ' || repeat('filler ', 94))`,
		`select bm25_spill_index('score_probe_bm25')`,
		`insert into score_probe values (102, 'orrery ' || repeat('filler ', 94))`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	type scores struct{ index, fallback float64 }
	read := func() map[int]scores {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if _, err := tx.Exec(ctx, searchBM25ReadPlanSettings); err != nil {
			t.Fatal(err)
		}
		rows, err := tx.Query(ctx, `select id, bm25_get_current_score(),
			bm25_text_bm25query_score(body, to_bm25query('orrery', 'score_probe_bm25'))
			from score_probe order by body <@> to_bm25query('orrery', 'score_probe_bm25') limit 2`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		got := make(map[int]scores)
		for rows.Next() {
			var id int
			var score scores
			if err := rows.Scan(&id, &score.index, &score.fallback); err != nil {
				t.Fatal(err)
			}
			got[id] = score
		}
		if rows.Err() != nil || len(got) != 2 {
			t.Fatalf("scores = %v, error %v; want both rows", got, rows.Err())
		}
		return got
	}
	before := read()
	a, b := before[101], before[102]
	diff := math.Abs((a.index - b.index) / a.index)
	t.Logf("spilled index=%g, fresh index=%g, difference=%.3f%%; fallback=%g / %g",
		a.index, b.index, 100*diff, a.fallback, b.fallback)
	if _, err := database.Pool.Exec(ctx, `select bm25_spill_index('score_probe_bm25')`); err != nil {
		t.Fatal(err)
	}
	after := read()
	if diff := math.Abs(after[101].index - after[102].index); diff > 1e-6 {
		t.Fatalf("control after spilling both rows: scores %v still differ by %g", after, diff)
	}
	if diff < 0.005 || diff > 0.05 || a.fallback != b.fallback {
		t.Fatalf("expected percent-level index difference but equal fallback scores: %v", before)
	}
}

// The all-kinds score scan must run for the unfiltered control but not for searches narrowed by
// kind, author or status. Each filtered fixture has a hit, and must score it from its text.
func TestBM25FilteredSearchSkipsAllKindScoreScan(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "SCANS", "Orrery survey", "")
	createSearchAsk(t, handler, issue.Key, "Where is the orrery?")
	ask, ok := parseSearchKinds([]string{"ask"})
	if !ok {
		t.Fatal("ask kind not recognized")
	}
	base := searchParameters{text: "orrery", limit: searchDefaultLimit,
		who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
	for _, tc := range []struct {
		name               string
		kinds              searchKinds
		author, status     string
		wantScan, wantText bool
	}{
		{name: "unfiltered control", wantScan: true},
		{name: "kind", kinds: ask, wantText: true},
		{name: "author", author: "alice", wantText: true},
		{name: "status", status: "triage", wantText: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parameters := base
			parameters.kinds, parameters.author, parameters.status = tc.kinds, tc.author, tc.status
			plan := explainBM25Read(t, context.Background(), database, "explain (analyze, format json) ",
				bm25ReadOf(parameters), parameters)
			scan, text := false, false
			for _, node := range explaintest.Nodes(t, plan) {
				if node.Index == searchBM25Index && node.Loops > 0 && node.Rows > 0 {
					scan = true
				}
				if node.Relation == "search_items" && node.Alias == "candidate_text" && node.Loops > 0 {
					text = true
				}
			}
			if scan != tc.wantScan || text != tc.wantText {
				t.Fatalf("all-kinds index ran=%t and candidate text read ran=%t; want %t and %t",
					scan, text, tc.wantScan, tc.wantText)
			}
		})
	}
}
