package api

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math"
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

// Each path of the bm25 read orders its body list by its own score (searchBM25Path): the score each
// kind's ordered scan answers from its postings (bm25_get_current_score), of the index over every
// kind on the wide read and of the kind's own index on the narrow read, except for each kind's
// first searchBM25RescoreDepth candidates in that scan's order, which both paths score from their
// text on the index over every kind (bm25_text_bm25query_score, searchBM25BodyScan). The two
// scores can order two candidates apart: pg_textsearch 1.5.1's index scores an
// unspilled row on its exact document length, and the text score on a rounded one
// (TestBM25FreshAndSpilledDocumentLengths), which is 1,048 for every length from 1,048 to 1,175
// tokens. The near issue says the word 30 times in about 1,060 tokens, and the far one 31 times in
// about 1,160. The text score reads one length for both and ranks the far issue's 31 first; the
// index reads the far issue's 100 more tokens and ranks the near issue first. The test holds the
// fixture to that, since a fixture both scores order alike cannot tell a read by the index's score
// from a read by the text's, and then holds each path's body list, read through bm25ReadOn, to the
// fixture's two issues and their two spec documents, every match it holds, in the order of its own
// scores, with the read's own keys after the score (written_at desc, kind, id). Each kind's two
// candidates are inside both reads' depth, so both lists hold them in the texts' order, which is
// not the index's, and the documents among the issues by their text scores on every kind's
// statistics; TestTheWideReadScoresEachKindsFirstCandidatesFromTheirText and
// TestTheNarrowReadScoresEachKindsFirstCandidatesFromTheirText hold a candidate past the depth to
// its scan's score.
//
// Controls: with the wide read taking every candidate's score from its scan, as it did before the
// rescore, its body list holds the near issue before the far one and this test fails; with the
// narrow read taking its scans' scores with no rescore, its list holds the near issue first and
// this test fails; with the narrow read's rescore on each kind's own index rather than the index
// over every kind, its list holds the issues and documents in another order and this test fails;
// with the read's outer query keeping issues alone, both lists lack the documents and this test
// fails.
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
	// The fixture's every match: each issue and its spec document, which holds the same words. The
	// expected lists are built from them and not from the reads, so a candidate a read drops or
	// repeats fails the test too.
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

// The wide read scores each kind's first candidates in its scan's order, as many as its depth
// (searchBM25RescoreDepth), from their text, every other candidate keeps the scan's score, and the
// body list orders them all by the score each holds (searchBM25BodyScan). The fixture and the reads
// are requireEachKindsFirstCandidatesTextScored's, whose scan here is the ordered scan of the index
// over every kind filtered to comments.
//
// Controls: with the wide read taking every candidate's score from its scan, as it did before the
// rescore, both reads answer the scan's order and this test fails; with the read rescoring every
// candidate whatever its depth, the read of depth 2 answers the texts' order and this test fails;
// with the rescore numbering its rows by written_at, the read of depth 2 rescores short30 and long31
// and this test fails.
func TestTheWideReadScoresEachKindsFirstCandidatesFromTheirText(t *testing.T) {
	t.Parallel()
	requireEachKindsFirstCandidatesTextScored(t, "RESCORE", searchBM25Wide)
}

// The narrow read scores each kind's first candidates in the order of the scan of its kind's own
// index (searchBM25KindIndex), as many as its depth (searchBM25RescoreDepth), from their text on
// the index over every kind, every other candidate keeps the kind index's score, and the body list
// orders them all by the score each holds (searchBM25BodyScan). The fixture and the reads are
// requireEachKindsFirstCandidatesTextScored's, whose scan here is the ordered scan of
// search_items_bm25_comment. The kind index's score is on the comments' own statistics, three
// rows that all hold the word, where the text score is on every kind's, so a comment past the depth
// scores below every comment inside it: the reads hold that place, as the wide read's do.
//
// Controls: with the narrow read scoring every candidate from its text, as it did before, the read
// of depth 2 answers the texts' order and this test fails; with every candidate keeping the kind
// index's score, both reads answer the scan's order and this test fails; with the rescore numbering
// its rows by written_at, the read of depth 2 rescores short30 and long31 and this test fails.
func TestTheNarrowReadScoresEachKindsFirstCandidatesFromTheirText(t *testing.T) {
	t.Parallel()
	requireEachKindsFirstCandidatesTextScored(t, "NRESCORE", searchBM25Narrow)
}

// requireEachKindsFirstCandidatesTextScored holds the read on path to scoring each kind's first
// candidates in its body scan's order, as many as its depth, from their text on the index over
// every kind, every other candidate to its scan's score, and its body list to ordering them all by
// the score each holds (searchBM25BodyScan). It writes three comments on an issue of project. The
// three are in one length of pg_textsearch 1.5.1's rounding, 1,048 for every length from 1,048 to
// 1,175 tokens (TestBM25FreshAndSpilledDocumentLengths), so their text scores read one length for
// all three and rank them by how often each says the word: long32 (32 times) before long31 (31)
// before short30 (30). The index scores an unspilled row on its exact length, and short30 is about
// 115 tokens shorter than the other two, so the scan answers short30, long32, long31. It holds the
// fixture to both orders first, since a fixture whose two orders agree cannot tell one depth from
// another, and to long31's scan score being below short30's text score, since otherwise long31
// would take the same place whichever score it held. The comments are written short30, long31,
// long32, an order neither score gives, so a read that took the first written for the first in the
// scan's order cannot pass. Read with a depth of 2, long32, inside the depth, takes its text score
// and the first place, and long31, past the depth, keeps its scan's score and the last place, below
// short30, though its text score is above short30's; read at searchBM25RescoreDepth, all three
// take their text scores, in the texts' order.
func requireEachKindsFirstCandidatesTextScored(t *testing.T, project string, path searchBM25Path) {
	t.Helper()
	w := newSearchAtCutWorld(t, project, "Rescore survey", "Readings of the old pump house.")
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
	// The body scan of comments on path, as searchBM25BodyScan writes it.
	scan := `where (s.kind = 'comment') is true order by (s.text || '') <@> ` + query
	if path == searchBM25Narrow {
		scan = `where s.kind = 'comment' order by s.text <@> to_bm25query('lodestar', ` + store.QuoteLiteral(searchBM25KindIndex("comment")) + `)`
	}
	ordered := func(statement string) (order []string, scores map[string]float64) {
		t.Helper()
		rows, err := tx.Query(ctx, statement)
		if err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
		defer rows.Close()
		scores = make(map[string]float64)
		for rows.Next() {
			var id string
			var score float64
			if err := rows.Scan(&id, &score); err != nil {
				t.Fatal(err)
			}
			order, scores[names[id]] = append(order, names[id]), score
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
	index, indexScores := ordered(`select s.id, bm25_get_current_score() from search_items s ` + scan + ` limit 100`)
	if !slices.Equal(index, []string{"short30", "long32", "long31"}) || !slices.Equal(text, []string{"long32", "long31", "short30"}) ||
		!(indexScores["long31"] > textScores["short30"]) {
		t.Fatalf("on path %s the scan orders the comments %v by %v and their texts %v by %v, want the scan short30, long32, long31, "+
			"the texts long32, long31, short30, and long31's scan score below short30's text score",
			path, index, indexScores, text, textScores)
	}

	comments, _ := parseSearchKinds([]string{"comment"})
	parameters := searchParameters{text: "lodestar", kinds: comments, limit: searchDefaultLimit,
		who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
	shallow, _ := searchBM25ReadSQL(searchOneProject, searchSince, comments.candidateKinds(), 0, path, 2)
	for _, read := range []struct {
		name, text string
		want       []string
	}{
		{"of depth 2", shallow, []string{"long32", "short30", "long31"}},
		{"at searchBM25RescoreDepth", bm25ReadOn(parameters, path), []string{"long32", "long31", "short30"}},
	} {
		var body []string
		for _, item := range bm25BodyList(bm25ReadAnswerOf(t, ctx, w.database, read.text, path, parameters)) {
			body = append(body, names[strings.TrimPrefix(item, "comment ")])
		}
		if !slices.Equal(body, read.want) {
			t.Errorf("the %s read %s answers the comments %v, want %v", path, read.name, body, read.want)
		}
	}
}

// bm25Padding is words distinct lexemes, which lengthen a text without a word any query of a test
// asks for. They are distinct because a tsvector keeps at most 256 positions of one lexeme, and a
// text's length counts those positions.
func bm25Padding(words int) string {
	var pad strings.Builder
	for i := range words {
		fmt.Fprintf(&pad, "pad%c%c%c ", 'a'+i%26, 'a'+i/26%26, 'a'+i/676%26)
	}
	return pad.String()
}

// bm25BodyList is the read's body list, each candidate as its kind and id, in the read's order.
func bm25BodyList(read searchBM25Read) []string {
	var body []string
	for at, list := range read.lists {
		if list == searchListKeyword {
			body = append(body, read.kinds[at]+" "+read.ids[at])
		}
	}
	return body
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

// bm25TextReadLoops reports the total loops of the plan's candidate-text nodes. A missing node
// is an error, not proof that the text lookup did not run.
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

// explainAndReadBM25 runs the bm25 read of parameters twice: under explain analyze, for how many
// times it scored a candidate from its text (bm25TextReadLoops), and then as a search runs it
// (readBM25ForTest), in a transaction rolled back after it, for its answer.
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

// Missing the GIN count index does not change how the wide read scores (searchBM25Wide): each
// kind's body scan reads the index over every kind, its first searchBM25RescoreDepth candidates
// take the score of the text that scan's own row holds and every other candidate the scan's score
// (searchBM25BodyScan), so the read looks no body candidate's text up again by its ctid
// (candidate_text, which only a title-only candidate needs). Each of the fixture's candidates holds
// the word in its text, so a read that looked texts up would read one text for each. Controls: with
// the body scans on their kinds' own indexes, the plan names no scan of searchBM25Index and this test
// fails; with the read scoring each candidate from its text looked up by its ctid, as
// legion-envoy-v40.3.0 did, it reads every candidate's text and this test fails.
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
	if !strings.Contains(string(plan), `"Index Name": "`+searchBM25Index+`"`) {
		t.Fatalf("missing GIN: the wide read's plan scans no %s, want each kind's body scan on it:\n%s", searchBM25Index, plan)
	}
}

// Missing the GIN count index does not change how the narrow read scores either
// (searchBM25Narrow): each kind's body scan reads its kind's own index, its first
// searchBM25RescoreDepth candidates take the score of the text that scan's own row holds, on the
// index over every kind, and every other candidate the scan's score (searchBM25BodyScan), so the
// read looks no body candidate's text up again by its ctid (candidate_text, which only a
// title-only candidate needs). Each of the fixture's candidates holds the word in its text, so a
// read that looked texts up would read one text for each. Controls: with the body scans on the
// index over every kind, the plan names a scan of searchBM25Index and no scan of a kind's own index
// and this test fails; with the read scoring each candidate from its text looked up by its ctid, as
// the narrow read did before, it reads every candidate's text and this test fails.
func TestBM25NarrowReadScoresFromTheKindScansWhileGINIndexIsMissing(t *testing.T) {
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
	if len(read.ids) == 0 || loops != 0 {
		t.Fatalf("missing GIN: the narrow read answered %d candidates and looked %v of their texts up by ctid, want candidates and no text looked up",
			len(read.ids), loops)
	}
	if strings.Contains(string(plan), `"Index Name": "`+searchBM25Index+`"`) {
		t.Fatalf("missing GIN: the narrow read's plan scans %s, want each kind's body scan on its kind's own index:\n%s", searchBM25Index, plan)
	}
	for _, kind := range searchIndexedKinds {
		if !strings.Contains(string(plan), `"Index Name": "`+searchBM25KindIndex(kind)+`"`) {
			t.Fatalf("missing GIN: the narrow read's plan scans no %s, want %s's body scan on it:\n%s", searchBM25KindIndex(kind), kind, plan)
		}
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
	loops, read := explainAndReadBM25(t, ctx, w.database, parameters)
	if loops != 0 {
		t.Fatalf("per-kind body scan reread candidate text %v times", loops)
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
	loops, read := explainAndReadBM25(t, ctx, w.database, parameters)
	if loops != 0 {
		t.Fatalf("a candidate both scans found was scored from its text %v times", loops)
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
	textReads, read := explainAndReadBM25(t, ctx, database, parameters)
	if textReads != 1 {
		t.Fatalf("title-only candidate caused %v text-score lookups; want one", textReads)
	}
	body, title := bm25ReadLists(read, target.Key)
	if body || !title {
		t.Fatalf("issue %s appears in body=%t, title=%t; want title only", target.Key, body, title)
	}
}

// A present search opens its transaction with the BM25 plan settings even when no search index is
// built and the read has no statement. The empty read must still restore those settings before the
// page statement, just as a nonempty read does. As a control, skipping the reset for an empty read
// makes the test fail on the settings that remain off.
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
	tx, err := w.served.beginSearchRead(ctx, searchKeywordScan, searchStatementBound, true)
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
