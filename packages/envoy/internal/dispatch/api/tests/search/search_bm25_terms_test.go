//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const termsQuery = "releases embedding us-central1"

type termsWorld struct {
	*searchAtCutWorld
	long                  []string
	stale, missing, short string
}

func newTermsWorld(t *testing.T, project string) termsWorld {
	t.Helper()
	w := termsWorld{searchAtCutWorld: newSearchAtCutWorld(t, project, "Release survey", "Readings of the old pump house.")}
	for i, words := range []string{
		"releases releases embedding",
		"embedding embedding embedding us-central1",
		"us-central1 us-central1 releases",
		"releases embedding us-central1 us-central1 us-central1",
	} {
		w.long = append(w.long, w.Comment(t, words+" "+bm25Padding(600+i*90)))
	}
	w.stale = w.Comment(t, "releases releases releases "+bm25Padding(700))
	w.missing = w.Comment(t, "embedding releases "+bm25Padding(650))
	w.short = w.Comment(t, "releases embedding embedding "+bm25Padding(20))
	ctx := context.Background()
	apitest.DrainSearchItems(t, ctx, w.database)
	for _, statement := range []struct{ what, sql, id string }{
		{"stale counts", `update search_items_bm25_terms set stamp = 'stale' where kind = 'comment' and id = $1`, w.stale},
		{"missing counts", `delete from search_items_bm25_terms where kind = 'comment' and id = $1`, w.missing},
	} {
		if tag, err := w.database.Pool.Exec(ctx, statement.sql, statement.id); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("%s of %s: %v rows, %v", statement.what, statement.id, tag.RowsAffected(), err)
		}
	}
	return w
}

type termsScore struct{ counts, text *float64 }

func termsScores(t testing.TB, ctx context.Context, database *store.Store, probe string) map[string]termsScore {
	t.Helper()
	return termsScoresOf(t, ctx, database, probe, termsQuery)
}

func termsScoresOf(t testing.TB, ctx context.Context, database *store.Store, probe, query string) map[string]termsScore {
	t.Helper()
	return termsScoresWith(t, ctx, database, probe, searchkit.SearchBM25TermsScoreForTest("c.kind", "c.id"), query)
}

func termsScoresWith(t testing.TB, ctx context.Context, database *store.Store, probe, terms, query string) map[string]termsScore {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `with `+probe+`
		select c.id, `+terms+`, `+searchkit.SearchBM25TextScoreForTest(searchkit.SearchBM25IndexForTest)+`
		  from (select s.kind, s.id, s.ctid as item from search_items s where s.kind = 'comment') c`, query)
	if err != nil {
		t.Fatalf("score the comments: %v", err)
	}
	defer rows.Close()
	scores := map[string]termsScore{}
	for rows.Next() {
		var id string
		var score termsScore
		if err := rows.Scan(&id, &score.counts, &score.text); err != nil {
			t.Fatal(err)
		}
		scores[id] = score
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return scores
}

func requireTermsScoresAsText(tb testing.TB, name string, scores map[string]termsScore, ids []string) {
	tb.Helper()
	for _, id := range ids {
		score, ok := scores[id]
		switch {
		case !ok || score.counts == nil || score.text == nil:
			tb.Errorf("%s: comment %s has no score from its counts or its text (%+v)", name, id, score)
		case *score.text == 0 || math.Abs(*score.counts-*score.text) > 1e-4*math.Abs(*score.text):
			tb.Errorf("%s: comment %s scores %v from its counts and %v from its text, want them within 1e-4", name, id, *score.counts, *score.text)
		}
	}
}

// A candidate over 4,096 bytes with stored word counts of the current stamp is scored from them,
// with each word's idf and the index's average length from pg_textsearch's own scores of probe
// texts (searchBM25Probe), and the score is pg_textsearch's text score within its float4 rounding.
// That holds for a text past 262,144 bytes too, which pg_textsearch counts over chunks: the world
// gains one whose query words cross byte 262,144, so a cut there would split "releases" where
// pg_textsearch's cut, after the last whitespace, keeps it whole. A candidate with no counts,
// counts of another stamp, or a text of 4,096 bytes or less, scores null from counts, so the read
// scores it from its text (searchBM25TermsScore).
//
// Controls: a probe that scores each lexeme of the query as a text of its own, as
// dispatch://INFRA-8556/artifact/infra8556-tsv-production-txt's did, solves no idf for 'releas'
// ('relea' as a text), so no comment is scored from counts and the check fails; and a probe whose
// second text holds 42 positions where the solve reads 40 finds a wrong average length, so every
// comment has a score from counts, each off its text score, and the check fails on the 1e-4 it
// holds them to. (A 41-position text would not do: the fieldnorm keeps 41 as 40.)
func TestACandidateWithStoredTermsIsScoredFromThemAsFromItsText(t *testing.T) {
	t.Parallel()
	w := newTermsWorld(t, "TERMSCORE")
	ctx := context.Background()
	chunked := "releases embedding us-central1  " + strings.Repeat("a ", 131054) + "releases embedding us-central1 " + bm25Padding(30)
	if _, err := w.database.Pool.Exec(ctx, `insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
		values ('comment', 'chunked', now(), 'comment', 'chunked', $1, ''::tsvector)`, chunked); err != nil {
		t.Fatalf("write a comment of %d bytes: %v", len(chunked), err)
	}
	long := append(slices.Clone(w.long), "chunked")
	probe := searchkit.SearchBM25ProbeForTest()
	scores := termsScores(t, ctx, w.database, probe)
	requireTermsScoresAsText(t, "the probe of the query's tokens", scores, long)
	for _, id := range []string{w.stale, w.missing, w.short} {
		if score := scores[id]; score.counts != nil || score.text == nil {
			t.Errorf("comment %s scores %v from counts and %v from its text, want no counts score and a text score", id, score.counts, score.text)
		}
	}
	lexemes := strings.Replace(strings.ReplaceAll(probe, "probe_debug.token", "probe_debug.lexemes[1]"),
		"probe_debug.lexemes[1] as lexeme, probe_debug.lexemes[1],", "probe_debug.lexemes[1] as lexeme, probe_debug.lexemes[1] as token,", 1)
	if !strings.Contains(lexemes, "probe_debug.lexemes[1] as token,") {
		t.Fatal("the probe names its token in no place the control knows, so the control plants nothing")
	}
	reread := termsScores(t, ctx, w.database, lexemes)
	explaintest.RequireControlFails(t, "the probe that scores each lexeme as a text", "the control",
		"a probe of the query's tokens from one of its lexemes", nil, func(tb testing.TB) {
			requireTermsScoresAsText(tb, "the control", reread, long)
		})
	threeWords := strings.Replace(probe, "repeat(' zzqxzz', 39)", "repeat(' zzqxzz', 41)", 1)
	if threeWords == probe {
		t.Fatal("the probe has no second text the control knows, so the control plants nothing")
	}
	wrongLength := termsScores(t, ctx, w.database, threeWords)
	for _, id := range long {
		if wrongLength[id].counts == nil {
			t.Fatalf("control: comment %s has no score from counts under the wrong average length, so the control tests the guard, not the 1e-4", id)
		}
	}
	explaintest.RequireControlFails(t, "the probe that reads its 42-position text as 40", "the control",
		"the average length of the index from a wrong one", nil, func(tb testing.TB) {
			requireTermsScoresAsText(tb, "the control", wrongLength, long)
		})
}

// PostgreSQL reads `7e1a` alone as the number 7e1, and as one word inside an id. The probe weighs such
// a piece joined to a word of its own, so a search for the id still scores each candidate from its
// stored word counts, and the weight of `01a23823-7e1a` leaves out that of both its parts.
//
// Controls: the probe without the joined pieces scores no comment from counts, and one that leaves a
// joined piece's weight in the compound that holds it scores them off their texts.
func TestAPieceThatParsesOtherwiseAloneIsScoredFromStoredTerms(t *testing.T) {
	t.Parallel()
	w := newTermsWorld(t, "TERMPIECE")
	queries := []string{
		"01a23823-7e1a-7699-b15e-2ec94944810c",
		"01a2044a-9e7c-7fb7-9e6a-4e347f440155",
		"01a256af-8652-77fc-82c1-442582e7e066",
	}
	var ids []string
	for i, words := range []string{
		strings.Join(queries, " "),
		queries[0] + " 7699 x 9e6a " + queries[1],
		queries[2] + " " + queries[0] + " " + queries[0],
		queries[1] + " x 82c1 " + queries[2],
	} {
		ids = append(ids, w.Comment(t, words+" "+bm25Padding(600+i*90)))
	}
	ctx := t.Context()
	apitest.DrainSearchItems(t, ctx, w.database)
	requireFromCounts := func(tb testing.TB, name, probe string) {
		tb.Helper()
		for _, query := range queries {
			scores := termsScoresOf(tb, ctx, w.database, probe, query)
			held := slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return scores[id].text != nil && *scores[id].text == 0 })
			if len(held) < 2 {
				tb.Fatalf("%s: %d comments hold a piece of %s, want 2 or more", name, len(held), query)
			}
			requireTermsScoresAsText(tb, name+", "+query, scores, held)
		}
	}
	probe := searchkit.SearchBM25ProbeForTest()
	requireFromCounts(t, "the probe", probe)
	for _, control := range []struct{ name, from, to, told string }{
		{"the probe without the joined pieces", "(probe_token.lexeme = any(probe_token.parts)) is not true", "false",
			"a probe that weighs such a piece from one that cannot"},
		{"the probe whose compounds keep a joined piece's weight",
			"where probe_token.parts = array[probe_token.lexeme]\n                        union all select probe_join.lexeme, probe_join.idf from probe_joined probe_join",
			"where probe_token.parts = array[probe_token.lexeme]",
			"a compound's own weight from one that holds its piece's too"},
	} {
		planted := strings.Replace(probe, control.from, control.to, 1)
		if planted == probe {
			t.Fatalf("%s: the probe holds nothing the control knows, so the control plants nothing", control.name)
		}
		explaintest.RequireControlFails(t, control.name, "the control", control.told, nil,
			func(tb testing.TB) { requireFromCounts(tb, "the control", planted) })
	}
}

// A query whose words no indexed text holds, as `lq73_reindex_playbook.md` for a document named with
// dashes, whose text starts with its name as written, scores 0 in every text, and pg_textsearch
// then scores no probe text that an average length could be solved from. Each candidate with stored
// word counts is still scored from them, 0 as from its text, so a title list of such candidates
// parses none of their texts. A word that the probe solves no idf for still sends each candidate to
// its text: `example.com/find?q=releases&x=1` leaves `/find?q=releases&x=1` unsolved, and a comment
// that holds it scores from its text.
//
// Controls: the probe without its rule for a word that no indexed text holds scores no candidate
// from counts; and a counts score that lets a word with no idf pass scores the comment that holds
// the unsolved word from counts, without that word. The checks see each.
func TestAQueryOfWordsNoTextHoldsScoresEachCandidateFromItsCounts(t *testing.T) {
	t.Parallel()
	w := newTermsWorld(t, "TERMNONE")
	ctx := context.Background()
	unsolved := w.Comment(t, "other.org/find?q=releases&x=1 "+bm25Padding(600))
	apitest.DrainSearchItems(t, ctx, w.database)
	const query, unsolvedQuery = "kestrel-lease-ledger.md", "example.com/find?q=releases&x=1"
	requireZeroFromCounts := func(tb testing.TB, name string, scores map[string]termsScore) {
		tb.Helper()
		for _, id := range w.long {
			score := scores[id]
			if score.counts == nil || score.text == nil || *score.counts != 0 || *score.text != 0 {
				tb.Errorf("%s: comment %s scores %v from counts and %v from its text, want 0 from each", name, id, score.counts, score.text)
			}
		}
	}
	requireFromText := func(tb testing.TB, name string, scores map[string]termsScore) {
		tb.Helper()
		if score := scores[unsolved]; score.counts != nil || score.text == nil || *score.text == 0 {
			tb.Errorf("%s: comment %s scores %v from counts and %v from its text, want no counts score and a text score", name, unsolved, score.counts, score.text)
		}
	}
	probe := searchkit.SearchBM25ProbeForTest()
	requireZeroFromCounts(t, "the probe", termsScoresOf(t, ctx, w.database, probe, query))
	requireFromText(t, "the probe", termsScoresOf(t, ctx, w.database, probe, unsolvedQuery))
	unruled := strings.Replace(strings.Replace(probe, "case when probe_token.s = 0 then 0 else coalesce(", "coalesce(", 1), ")) end as idf", ")) as idf", 1)
	if strings.Contains(unruled, "probe_token.s = 0") || !strings.Contains(unruled, ")) as idf") {
		t.Fatal("the probe holds no rule for a word no text holds that the control knows, so the control plants nothing")
	}
	unruledScores := termsScoresOf(t, ctx, w.database, unruled, query)
	explaintest.RequireControlFails(t, "the probe without its rule for a word no text holds", "the control",
		"a probe that scores such a query from counts from one that cannot", nil,
		func(tb testing.TB) { requireZeroFromCounts(tb, "the control", unruledScores) })
	terms := searchkit.SearchBM25TermsScoreForTest("c.kind", "c.id")
	lax := strings.Replace(terms, "probe_solved_all.idf is not null and (probe_solved_all.idf = 0 or probe_solved_all.avgdl is not null)",
		"probe_solved_all.idf = 0 or probe_solved_all.idf is not null and probe_solved_all.avgdl is not null", 1)
	if lax == terms {
		t.Fatal("the counts score holds no test of the solved words that the control knows, so the control plants nothing")
	}
	laxScores := termsScoresWith(t, ctx, w.database, probe, lax, unsolvedQuery)
	explaintest.RequireControlFails(t, "the counts score that lets a word with no idf pass", "the control",
		"a counts score that stops at an unsolved word from one that leaves the word out", nil,
		func(tb testing.TB) { requireFromText(tb, "the control", laxScores) })
}

// TestAFileNameThatNoTextHoldsReadsNoTextOnTheOneKeywordList searches for a file name with
// DISPATCH_SEARCH_KEYWORD_LIST=one. Four documents have its words in their names, and no text holds the
// name itself. Each document stands in the list of the names, and its score, 0, comes from its stored
// word counts, so the read parses none of the long texts. The read takes a text at more than one place,
// and PostgreSQL numbers the names of such places in its plan, so the count goes over each of them.
//
// Control: a score that asks for a mean length of the texts also where no text holds a word reads all four.
func TestAFileNameThatNoTextHoldsReadsNoTextOnTheOneKeywordList(t *testing.T) {
	t.Parallel()
	const documents = 4
	handler, database, _ := testserver.NewTestServer(t, serverOnLists(oneList))
	home := apitest.CreateInteractionIssue(t, handler, "TERMNAME", "Desk work", "The plan for the desk.").Key
	for n := range documents {
		testserver.CreateIssueDocument(t, handler, home, fmt.Sprintf("kestrel-lease-ledger-%d.md", n), "# Lease\n\n"+bm25Padding(600+n))
	}
	ctx := t.Context()
	apitest.DrainSearchItems(t, ctx, database)
	parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: "kestrel-lease-ledger.md", Limit: searchkit.SearchDefaultLimit,
		Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer, Lists: oneList})
	read, path := testserver.Bm25ReadOf(t, database, parameters)
	answer := bm25ReadAnswerOf(t, ctx, database, read, path, parameters)
	if lists := searchkit.SearchBM25ReadListsForTest(&answer); len(lists) != documents || slices.ContainsFunc(lists, func(list string) bool { return list != searchkit.SearchListTitleForTest }) {
		t.Fatalf("the read lists %q, want the %d documents by their names alone", lists, documents)
	}
	texts := func(read string) (loops float64) {
		for _, node := range explaintest.Nodes(t, testserver.ExplainBM25Read(t, ctx, database, "explain (analyze, format json) ", read, path, parameters)) {
			if node.Relation == "search_items" && strings.HasPrefix(node.Alias, "candidate_text") {
				loops += node.Loops
			}
		}
		return loops
	}
	if got := texts(read); got != 0 {
		t.Errorf("the read parses %v texts, want none", got)
	}
	asks := strings.ReplaceAll(read, "(probe_known.idf = 0 or probe_known.avgdl is not null)", "probe_known.avgdl is not null")
	if got := texts(asks); got != documents {
		t.Errorf("control: the score that asks for a mean length parses %v texts, want %d", got, documents)
	}
}

// No candidate is scored from stored counts while the bm25 index scores texts under another
// configuration than search_items_bm25_config names: here the function names `simple` and the fill
// has counted every long text under it, current stamps and all, while the index was built under
// `english`. Each long comment then scores null from counts and is scored from its text.
//
// Control: the probe without its test of the index's configuration scores each long comment from
// counts of the other configuration, which the check sees.
func TestNoCandidateIsScoredFromTermsWhileTheIndexHoldsAnotherConfiguration(t *testing.T) {
	t.Parallel()
	w := newTermsWorld(t, "TERMCONF")
	ctx := context.Background()
	if _, err := w.database.Pool.Exec(ctx, `create or replace function public.search_items_bm25_config() returns regconfig
		language sql immutable parallel safe as $$ select 'pg_catalog.simple'::regconfig $$`); err != nil {
		t.Fatalf("name another configuration: %v", err)
	}
	if reopened, err := w.database.ReopenStaleBM25CountsFill(ctx); err != nil || !reopened {
		t.Fatalf("reopen the fill for the other configuration: reopened=%v, %v", reopened, err)
	}
	if written, err := w.database.FillBM25CountsWhen(ctx, nil); err != nil || written == 0 {
		t.Fatalf("count the long texts under the other configuration: %d written, %v", written, err)
	}
	requireTextOnly := func(tb testing.TB, name string, scores map[string]termsScore) {
		tb.Helper()
		for _, id := range w.long {
			if score := scores[id]; score.counts != nil || score.text == nil {
				tb.Errorf("%s: comment %s scores %v from counts and %v from its text, want no counts score and a text score", name, id, score.counts, score.text)
			}
		}
	}
	probe := searchkit.SearchBM25ProbeForTest()
	requireTextOnly(t, "the probe", termsScores(t, ctx, w.database, probe))
	check := "case when (select probe_index.config from probe_indexed probe_index) = probe_config.config then search_items_bm25_fingerprint(probe_config.config) end"
	unchecked := strings.Replace(probe, check, "search_items_bm25_fingerprint(probe_config.config)", 1)
	if unchecked == probe {
		t.Fatal("the probe holds no test of the index's configuration the control knows, so the control plants nothing")
	}
	uncheckedScores := termsScores(t, ctx, w.database, unchecked)
	explaintest.RequireControlFails(t, "the probe without its test of the index's configuration", "the control",
		"a probe that refuses another configuration's counts from one that takes them", nil,
		func(tb testing.TB) { requireTextOnly(tb, "the control", uncheckedScores) })
}

// The read scores a candidate with stored word counts from them and reads no text of it: of the
// world's seven comments, it reads the text of the three with none of the current stamp (stale,
// missing and short) and no other, on either path; and it answers the order it answers once every
// comment is scored from its text, the counts deleted. Controls: with the counts deleted, the read
// reads all seven texts; with the read's text fallback taken out, the three answer no score and the
// order moves.
func TestTheReadScoresFromStoredTermsAndReadsOnlyTheTextsWithout(t *testing.T) {
	t.Parallel()
	theReadScoresFromStoredTermsAndReadsOnlyTheTextsWithout(t, kindLists)
}

// TestTheReadScoresFromStoredTermsAndReadsOnlyTheTextsWithoutOnTheOneKeywordList holds the same with
// DISPATCH_SEARCH_KEYWORD_LIST=one.
func TestTheReadScoresFromStoredTermsAndReadsOnlyTheTextsWithoutOnTheOneKeywordList(t *testing.T) {
	t.Parallel()
	theReadScoresFromStoredTermsAndReadsOnlyTheTextsWithout(t, oneList)
}

func theReadScoresFromStoredTermsAndReadsOnlyTheTextsWithout(t *testing.T, lists searchkit.SearchKeywordLists) {
	t.Helper()
	w := newTermsWorld(t, "TERMREAD")
	ctx := context.Background()
	comments, _ := search.ParseSearchKindsForTest([]string{"comment"})
	parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: "releases embedding", Kinds: comments, Limit: searchkit.SearchDefaultLimit,
		Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer, Lists: lists})
	narrow := testserver.Bm25ReadOn(parameters, searchkit.SearchBM25NarrowForTest)
	loops := bm25TextReadLoops(t, testserver.ExplainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", narrow, searchkit.SearchBM25NarrowForTest, parameters))
	withTerms := map[searchkit.SearchBM25PathForTest][]string{}
	for _, path := range []searchkit.SearchBM25PathForTest{searchkit.SearchBM25NarrowForTest, searchkit.SearchBM25WideForTest} {
		withTerms[path] = bm25BodyList(bm25ReadAnswerOf(t, ctx, w.database, testserver.Bm25ReadOn(parameters, path), path, parameters))
	}
	if len(withTerms[searchkit.SearchBM25NarrowForTest]) != 7 || loops != 3 {
		t.Fatalf("the narrow read answers %v and reads %v texts, want the seven comments and three texts", withTerms[searchkit.SearchBM25NarrowForTest], loops)
	}
	noFallback := strings.Replace(narrow, ", "+searchkit.SearchBM25TextScoreForTest(searchkit.SearchBM25IndexForTest)+")", ")", 1)
	if lists == oneList {
		noFallback = strings.ReplaceAll(narrow, searchkit.SearchKeywordListCountedForTest, "select null::text[], null::int[], null::int")
	}
	if noFallback == narrow {
		t.Fatal("the narrow read names no text fallback after its counts score, so the control plants nothing")
	}
	broken := bm25BodyList(bm25ReadAnswerOf(t, ctx, w.database, noFallback, searchkit.SearchBM25NarrowForTest, parameters))

	if _, err := w.database.Pool.Exec(ctx, `delete from search_items_bm25_terms`); err != nil {
		t.Fatal(err)
	}
	textLoops := bm25TextReadLoops(t, testserver.ExplainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", narrow, searchkit.SearchBM25NarrowForTest, parameters))
	if textLoops != 7 {
		t.Fatalf("control: with the counts deleted the narrow read reads %v texts, want all seven", textLoops)
	}
	for _, path := range []searchkit.SearchBM25PathForTest{searchkit.SearchBM25NarrowForTest, searchkit.SearchBM25WideForTest} {
		fromText := bm25BodyList(bm25ReadAnswerOf(t, ctx, w.database, testserver.Bm25ReadOn(parameters, path), path, parameters))
		if !slices.Equal(withTerms[path], fromText) {
			t.Errorf("path %d answers %v with the counts and %v from every text, want the same", path, withTerms[path], fromText)
		}
	}
	if slices.Equal(broken, withTerms[searchkit.SearchBM25NarrowForTest]) {
		t.Errorf("control: the read without its text fallback answers %v, the same order, so the order check cannot see a missing score", broken)
	}
}
