package api

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The bm25 read orders its body list by each candidate's score computed from its text on the index
// over every kind (bm25_text_bm25query_score on searchBM25Index), and never by the score that index
// answers from its postings (bm25_get_current_score). The two can order two candidates apart:
// pg_textsearch 1.5.1's index scores an unspilled row on its exact document length, and the text
// score on a rounded one (TestBM25FreshAndSpilledDocumentLengths), which is 1,048 for every length
// from 1,048 to 1,175 tokens. The near issue says the word 30 times in about 1,060 tokens, and the
// far one 31 times in about 1,160. The text score reads one length for both and ranks the far
// issue's 31 first; the index reads the far issue's 100 more tokens and ranks the near issue first.
// The test holds the fixture to that, since a fixture both scores order alike cannot tell the two
// reads apart, and then holds the body list to the fixture's two issues and their two spec
// documents, every match it holds, in the order of their text scores, with the read's own keys
// after the score (written_at desc, kind, id). The padding is distinct words because a
// tsvector keeps at most 256 positions of one lexeme, and the length counts those positions.
//
// Control: with the read taking each candidate's score from an ordered scan of searchBM25Index
// (bm25_get_current_score) where that scan reaches it, the body list holds the near issue before
// the far one and this test fails; with the read's outer query keeping issues alone, the list
// lacks the documents and this test fails.
func TestTheBM25ReadOrdersItsCandidatesByTheirTextScores(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := context.Background()
	pad := func(words int) string {
		var pad strings.Builder
		for i := range words {
			fmt.Fprintf(&pad, "pad%c%c%c ", 'a'+i%26, 'a'+i/26%26, 'a'+i/676%26)
		}
		return pad.String()
	}
	nearIssue := createInteractionIssue(t, handler, "ORRNEAR", "Survey near", strings.Repeat("orrery ", 30)+pad(1025))
	farIssue := createInteractionIssue(t, handler, "ORRFAR", "Survey far", strings.Repeat("orrery ", 31)+pad(1120))
	near, far := nearIssue.Key, farIssue.Key
	parameters := searchParameters{text: "orrery", limit: searchDefaultLimit,
		who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
	drainSearchItems(t, ctx, database)
	ctx = store.WithViewer(ctx, parameters.viewer)

	tx, err := storetest.Request(t, database).Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	read, err := readBM25ForTest(ctx, tx, parameters, SearchStatementBound)
	if err != nil {
		t.Fatalf("run the bm25 read: %v", err)
	}
	var body []string
	for at, list := range read.lists {
		if list == searchListKeyword {
			body = append(body, read.kinds[at]+" "+read.ids[at])
		}
	}
	setLocalRole(t, tx, "none")
	query := store.QuoteLiteral(read.engine.ranked)
	scores := func(statement string) map[string]float64 {
		t.Helper()
		rows, err := tx.Query(ctx, statement)
		if err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
		defer rows.Close()
		scores := make(map[string]float64)
		for rows.Next() {
			var kind, id string
			var score float64
			if err := rows.Scan(&kind, &id, &score); err != nil {
				t.Fatal(err)
			}
			scores[kind+" "+id] = score
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return scores
	}
	text := scores(`select s.kind, s.id, bm25_text_bm25query_score(s.text, to_bm25query(` + query + `, ` + store.QuoteLiteral(searchBM25Index) + `))
		from search_items s where s.kind = 'issue' and s.id in (` + store.QuoteLiteral(near) + `, ` + store.QuoteLiteral(far) + `)`)
	if _, err := tx.Exec(ctx, searchBM25ReadPlanSettings); err != nil {
		t.Fatal(err)
	}
	index := scores(`select s.kind, s.id, bm25_get_current_score() from search_items s
		order by (s.text || '') <@> to_bm25query(` + query + `, ` + store.QuoteLiteral(searchBM25Index) + `) limit 100`)
	if _, err := tx.Exec(ctx, searchBM25ReadPlanReset); err != nil {
		t.Fatal(err)
	}
	nearItem, farItem := "issue "+near, "issue "+far
	_, nearIndexed := index[nearItem]
	_, farIndexed := index[farItem]
	if !nearIndexed || !farIndexed || len(text) != 2 || !(text[farItem] < text[nearItem] && index[nearItem] < index[farItem]) {
		t.Fatalf("the fixture's text scores are %v and its index scores %v, want the text to rank %s first and the index %s",
			text, index, far, near)
	}

	// The fixture's every match: each issue and its spec document, which holds the same words. The
	// expected list is built from them and not from the read, so a candidate the read drops or
	// repeats fails the test too.
	rows, err := tx.Query(ctx, `select s.kind || ' ' || s.id from search_items s
		  join unnest($1::text[], $2::text[]) as c(kind, id) on s.kind = c.kind and s.id = c.id
		 order by bm25_text_bm25query_score(s.text, to_bm25query($3, `+store.QuoteLiteral(searchBM25Index)+`)), s.written_at desc, s.kind, s.id`,
		[]string{"issue", "issue", "document", "document"},
		[]string{near, far, nearIssue.PrimaryArtifactID, farIssue.PrimaryArtifactID}, read.engine.ranked)
	if err != nil {
		t.Fatal(err)
	}
	want, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(want) != 4 || !slices.Equal(body, want) {
		t.Fatalf("the body list is %v, want the fixture's two issues and two documents in the order of their text scores %v", body, want)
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

// A restricted reader scores every visible candidate from its text, with hidden matches unable
// to choose another score source. The typed owner helper checks the scores as the request role
// receives them.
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
    p_kinds text[], p_depth integer, p_total_cap integer, p_missing text[])
returns table(kind text, id text, score float8, text_score float8)
language plpgsql security definer set search_path = pg_catalog, public as $$
declare statement text;
begin
    statement := public.dispatch_bm25_sql(p_words, p_projects, p_must, p_status, p_author,
        p_since, p_until, p_seen, p_name_query, p_kinds, p_depth, p_total_cap, p_missing, false);
    statement := 'select hit.kind, hit.id, hit.score, public.bm25_text_bm25query_score(s.text, ' ||
        'public.to_bm25query(' || quote_literal(p_words) || ', ''public.search_items_bm25'')) ' ||
        'from (' || overlay(statement placing 'select list, kind, id, first as score'
            from 1 for length('select list, kind, id, written_at')) ||
        ') hit join public.search_items s on s.kind = hit.kind and s.id = hit.id where hit.list = ''keyword''';
    return query execute statement;
end;
$$;`

// bm25TextReadLoops reports the candidate-text plan nodes and their total loops. A missing node
// is an error, not proof that the text lookup did not run.
func bm25TextReadLoops(t testing.TB, plan json.RawMessage) ([]explaintest.Node, float64) {
	t.Helper()
	var nodes []explaintest.Node
	var loops float64
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Relation == "search_items" && node.Alias == "candidate_text" {
			nodes = append(nodes, node)
			loops += node.Loops
		}
	}
	if len(nodes) == 0 {
		t.Fatal("the plan has no candidate_text node")
	}
	return nodes, loops
}

// bm25ReadLists reports whether the read includes id in its body and title lists.
func bm25ReadLists(read searchBM25Read, id string) (body, title bool) {
	for i, found := range read.ids {
		if found == id {
			body = body || read.lists[i] == searchListKeyword
			title = title || read.lists[i] == searchListTitle
		}
	}
	return body, title
}

// Missing the GIN count index must not make the read score its candidates as it does while the
// index over every kind is missing, from the body scans' own kind scores: it scores every
// candidate from its text on that index. Each of the fixture's candidates holds the word in its
// text, so a read that took the kind scores would read no text. Control: with searchBM25ReadSQL's
// allKindMissing true while the count index is missing, the read scored no text and this test
// failed.
func TestBM25ReadScoresEveryTextWhileGINIndexIsMissing(t *testing.T) {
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
	plan := explainBM25Read(t, ctx, w.database, true, bm25ReadOf(parameters), parameters)
	_, loops := bm25TextReadLoops(t, plan)
	ctx = store.WithViewer(ctx, parameters.viewer)
	tx, err := storetest.Request(t, w.database).Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	read, err := readBM25ForTest(ctx, tx, parameters, searchStatementBound)
	if err != nil {
		t.Fatal(err)
	}
	candidates := make(map[string]bool)
	for at, kind := range read.kinds {
		candidates[kind+" "+read.ids[at]] = true
	}
	if len(candidates) == 0 || loops != float64(len(candidates)) {
		t.Fatalf("missing GIN: the read scored %v of its %d candidates %v from their texts, want every one",
			loops, len(candidates), candidates)
	}
}

// Without the all-kind index, candidates are ordered by their own kind's BM25 score and the
// ordered body scan supplies that score without rereading candidate text. The weaker comment is
// newer, so ordering by time alone puts it first. The plan must contain the text-score fallback,
// but it must not run for these body candidates. Selecting null::float8 as the scan score is a
// control: the fallback reads text and the test fails.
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
	plan := explainBM25Read(t, ctx, w.database, true, bm25ReadOf(parameters), parameters)
	if _, loops := bm25TextReadLoops(t, plan); loops != 0 {
		t.Fatalf("per-kind body scan reread candidate text %v times", loops)
	}
	viewed := store.WithViewer(ctx, parameters.viewer)
	tx, err := storetest.Request(t, w.database).Pool.Begin(viewed)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	read, err := readBM25ForTest(viewed, tx, parameters, searchStatementBound)
	if err != nil {
		t.Fatal(err)
	}
	strongAt, weakAt := slices.Index(read.ids, strong), slices.Index(read.ids, weak)
	if strongAt < 0 || weakAt < 0 || strongAt >= weakAt {
		t.Fatalf("comment order %v: want stronger %s before newer weaker %s", read.ids, strong, weak)
	}
}

// A hit found by both the body and title scans keeps its body score during grouping. The fallback
// stays in the plan but does not read text for that hit. Grouping by kind, id and score is a
// control: the title row becomes a separate group, its text is read and the test fails.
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
	plan := explainBM25Read(t, ctx, w.database, true, bm25ReadOf(parameters), parameters)
	if _, loops := bm25TextReadLoops(t, plan); loops != 0 {
		t.Fatalf("a candidate both scans found was scored from its text %v times", loops)
	}
	viewed := store.WithViewer(ctx, parameters.viewer)
	tx, err := storetest.Request(t, w.database).Pool.Begin(viewed)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	read, err := readBM25ForTest(viewed, tx, parameters, searchStatementBound)
	if err != nil {
		t.Fatal(err)
	}
	body, title := bm25ReadLists(read, w.issue)
	if !body || !title {
		t.Fatalf("issue %s appears in body=%t, title=%t; want both", w.issue, body, title)
	}
}

// A title-only candidate has no body-scan score, so it still needs its own kind's text-score
// fallback when the all-kind index is missing. Other issues fill the body scan's candidate depth.
// Removing the fallback is a control: its text is not read and the test fails.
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
	plan := explainBM25Read(t, ctx, database, true, bm25ReadOf(parameters), parameters)
	_, textReads := bm25TextReadLoops(t, plan)
	if textReads != 1 {
		t.Fatalf("title-only candidate caused %v text-score lookups; want one", textReads)
	}
	viewed := store.WithViewer(ctx, parameters.viewer)
	tx, err := storetest.Request(t, database).Pool.Begin(viewed)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	read, err := readBM25ForTest(viewed, tx, parameters, searchStatementBound)
	if err != nil {
		t.Fatal(err)
	}
	body, title := bm25ReadLists(read, target.Key)
	if body || !title {
		t.Fatalf("issue %s appears in body=%t, title=%t; want title only", target.Key, body, title)
	}
}

// A present search opens its transaction with the BM25 plan settings even where no search index
// is built, and the statements the owner renderer writes then read nothing: neither the read nor
// the count names search_items. The read must still restore those settings before the page
// statement, just as a read that answers candidates does. As a control, skipping the reset where
// the read answers no candidate makes the test fail on the settings that remain off.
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
	for _, countOnly := range []bool{false, true} {
		if statement := bm25RenderedSQL(t, ctx, w.database, parameters, countOnly); strings.Contains(statement, "search_items") {
			t.Fatalf("no index is built, but the renderer's statement (count %t) reads search_items: %s", countOnly, statement)
		}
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
	viewed := store.WithViewer(ctx, parameters.viewer)
	tx, err := w.served.beginSearchRead(viewed, searchKeywordScan, searchStatementBound, true)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	applied := settingsOf(tx)
	if slices.Equal(applied, defaults) {
		t.Fatalf("the transaction did not apply the BM25 settings: %v", applied)
	}
	read, err := readBM25(viewed, tx, parameters, searchStatementBound)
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
