package api

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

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

	plan := explainBM25Read(t, ctx, database, true, bm25ReadOf(parameters), parameters)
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

// Check every setting in the production list against a distinct startup value. Omitting one reset
// is the control: it must leave exactly that setting changed.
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

// This pins pg_textsearch 1.5.1: the memtable uses exact document lengths, while spilled segments
// and text rescoring use rounded fieldnorm lengths. The fresh row is a negative control for the
// spilled-score equality; spilling both rows is the control for the index-score difference.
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
	a, aOK := before[101]
	b, bOK := before[102]
	if !aOK || !bOK {
		t.Fatalf("expected rows 101 and 102, got %v", before)
	}
	diff := math.Abs((a.index - b.index) / a.index)
	t.Logf("spilled index=%g, fresh index=%g, difference=%.3f%%; fallback=%g / %g",
		a.index, b.index, 100*diff, a.fallback, b.fallback)
	if _, err := database.Pool.Exec(ctx, `select bm25_spill_index('score_probe_bm25')`); err != nil {
		t.Fatal(err)
	}
	after := read()
	if afterDiff := math.Abs(after[101].index - after[102].index); afterDiff > 1e-6 {
		t.Fatalf("control after spilling both rows: scores %v still differ by %g", after, afterDiff)
	}
	if freshDiff := math.Abs(b.index - b.fallback); freshDiff <= 1e-6 {
		t.Fatalf("negative control: fresh index and fallback unexpectedly match: %v", b)
	}
	if spilledDiff := math.Abs(a.index - a.fallback); spilledDiff > 1e-6 {
		t.Fatalf("spilled index and fallback differ by %g: %v", spilledDiff, a)
	}
	if a.fallback != b.fallback {
		t.Fatalf("text scores of identical rows differ: %v", before)
	}
	if diff < 0.005 || diff > 0.05 {
		t.Fatalf("expected percent-level fresh versus spilled index difference: %v", before)
	}
}

// The all-kinds score scan must run for the unfiltered control but not for narrowed searches.
// Each filtered fixture has a hit, and must score it from its text.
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
	since, until := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	for _, tc := range []struct {
		name               string
		kinds              searchKinds
		author, status     string
		since, until       *time.Time
		wantScan, wantText bool
	}{
		{name: "unfiltered control", wantScan: true},
		{name: "kind", kinds: ask, wantText: true},
		{name: "author", author: "alice", wantText: true},
		{name: "status", status: "triage", wantText: true},
		{name: "since", since: &since, wantText: true},
		{name: "until", until: &until, wantText: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parameters := base
			parameters.kinds, parameters.author, parameters.status = tc.kinds, tc.author, tc.status
			parameters.since, parameters.until = tc.since, tc.until
			plan := explainBM25Read(t, context.Background(), database, true,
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

// A restricted reader uses text scores even without a narrowing filter: hidden matches must
// not choose which score source a visible candidate uses. The plan assertions match the
// filtered-search cases above; the typed owner helper also reads the actual score of each hit.
func TestBM25RestrictedSearchScoresEveryCandidateFromText(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "SCANS", "Orrery survey", "")
	question := createSearchAsk(t, handler, issue.Key, "Where is the orrery?")
	createInteractionIssue(t, handler, "HIDDEN", "Orrery orrery orrery", "The orrery turns.")
	viewer := model.Viewer{Person: "alice", Restricted: true, Sees: []string{"SCANS"}}
	request := storetest.Request(t, database)
	defer request.Pool.Close()
	for _, status := range []string{"", "triage"} {
		name := "unfiltered restricted"
		if status != "" {
			name = "status restricted"
		}
		t.Run(name, func(t *testing.T) {
			parameters := searchParameters{text: "orrery", status: status, limit: searchDefaultLimit,
				who: model.Actor{Kind: "user", ID: "alice"}, viewer: viewer}
			ctx := store.WithViewer(t.Context(), viewer)
			plan := explainBM25Read(t, ctx, database, true, bm25ReadOf(parameters), parameters)
			scan, text := false, false
			for _, node := range explaintest.Nodes(t, plan) {
				if node.Index == searchBM25Index && node.Loops > 0 && node.Rows > 0 {
					scan = true
				}
				if node.Relation == "search_items" && node.Alias == "candidate_text" && node.Loops > 0 {
					text = true
				}
			}
			if scan || !text {
				t.Fatalf("all-kinds index ran=%t and candidate text read ran=%t; want false and true", scan, text)
			}

			tx, err := request.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
			setLocalRole(t, tx, "none")
			if _, err := tx.Exec(ctx, bm25CandidateScoresFunction); err != nil {
				t.Fatalf("install the typed score helper: %v", err)
			}
			setLocalRole(t, tx, store.RequestRole)
			engine, err := readSearchEngine(ctx, tx, parameters.text)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, searchBM25ReadPlanSettings); err != nil {
				t.Fatal(err)
			}
			rows, err := tx.Query(ctx, `select kind, id, score, text_score from pg_temp.bm25_candidate_scores(`+
				bm25InputsOf(parameters)+`)`, searchBM25ReadArguments(parameters, engine)...)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var ids []string
			for rows.Next() {
				var kind, id string
				var score, textScore float64
				if err := rows.Scan(&kind, &id, &score, &textScore); err != nil {
					t.Fatal(err)
				}
				if score != textScore {
					t.Errorf("%s/%s score=%g, want its text score %g", kind, id, score, textScore)
				}
				ids = append(ids, kind+"/"+id)
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			slices.Sort(ids)
			want := []string{"ask/" + question, "issue/" + issue.Key}
			if !slices.Equal(ids, want) {
				t.Fatalf("visible scored candidates=%v, want %v", ids, want)
			}
		})
	}
}

// This helper exposes the rendered body's keyword scores only inside its test transaction.
// It accepts the production typed inputs, not SQL or a score-depth override, and retains the
// request role setting while rendering and executing as the owner.
const bm25CandidateScoresFunction = `
create function pg_temp.bm25_candidate_scores(
    p_words text, p_projects text[], p_must text, p_status text, p_author text,
    p_since timestamptz, p_until timestamptz, p_seen jsonb, p_name_query text,
    p_kinds text[], p_depth integer, p_total_cap integer)
returns table(kind text, id text, score float8, text_score float8)
language plpgsql security definer set search_path = pg_catalog, public as $$
declare statement text;
begin
    statement := public.dispatch_bm25_sql(p_words, p_projects, p_must, p_status, p_author,
        p_since, p_until, p_seen, p_name_query, p_kinds, p_depth, p_total_cap, false);
    statement := 'select hit.kind, hit.id, hit.score, public.bm25_text_bm25query_score(s.text, ' ||
        'public.to_bm25query(' || quote_literal(p_words) || ', ''public.search_items_bm25'')) ' ||
        'from (' || overlay(statement placing 'select list, kind, id, first as score'
            from 1 for length('select list, kind, id, written_at')) ||
        ') hit join public.search_items s on s.kind = hit.kind and s.id = hit.id where hit.list = ''keyword''';
    return query execute statement;
end;
$$;`
