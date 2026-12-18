package api

import (
	"context"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// termsQuery asks for words whose lexeme another tokenization changes: "releases" is 'releas',
// which to_tsvector reads again as 'relea'; "embedding" is 'embed', read again as 'emb'; and
// "us-central1" is a compound token of three lexemes. A probe that scored each lexeme as a text
// found a wrong idf for each (dispatch://INFRA-8556/artifact/infra8556-tsv-production-txt).
const termsQuery = "releases embedding us-central1"

// termsWorld is a world of comments over 4,096 bytes that hold termsQuery's words at several
// counts, each with its stored word counts but stale, whose counts carry another stamp, and
// missing, whose counts are gone, as an item the fill has not reached; and short, at 4,096 bytes
// or less, which has none.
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
		w.long = append(w.long, w.comment(t, words+" "+bm25Padding(600+i*90)))
	}
	w.stale = w.comment(t, "releases releases releases "+bm25Padding(700))
	w.missing = w.comment(t, "embedding releases "+bm25Padding(650))
	w.short = w.comment(t, "releases embedding embedding "+bm25Padding(20))
	ctx := context.Background()
	drainSearchItems(t, ctx, w.database)
	for _, statement := range []struct{ what, sql, id string }{
		{"stale counts", `update search_items_bm25_terms set stamp = 'stale' where kind = 'comment' and id = $1`, w.stale},
		{"missing counts", `delete from search_items_bm25_terms where kind = 'comment' and id = $1`, w.missing},
	} {
		if tag, err := w.database.Pool.Exec(ctx, statement.sql, statement.id); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("%s of %s: %v rows, %v", statement.what, statement.id, tag.RowsAffected(), err)
		}
	}
	var short bool
	if err := w.database.Pool.QueryRow(ctx, `select octet_length(text) <= 4096 and not exists (
		select from search_items_bm25_terms where kind = 'comment' and id = $1) from search_items where kind = 'comment' and id = $1`,
		w.short).Scan(&short); err != nil || !short {
		t.Fatalf("the short comment is over 4,096 bytes or has counts (%v, %v)", short, err)
	}
	return w
}

// termsScores is, for each comment of the world, its score from its stored counts
// (searchBM25TermsScore under probe, null where it has none) and from its text
// (searchBM25TextScore), on searchBM25Index for termsQuery.
func termsScores(t testing.TB, ctx context.Context, database *store.Store, probe string) map[string][2]*float64 {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `with `+probe+`
		select c.id, `+searchBM25TermsScore("c.kind", "c.id")+`, `+searchBM25TextScore(searchBM25Index)+`
		  from (select s.kind, s.id, s.ctid as item from search_items s where s.kind = 'comment') c`, termsQuery)
	if err != nil {
		t.Fatalf("score the comments: %v", err)
	}
	defer rows.Close()
	scores := map[string][2]*float64{}
	for rows.Next() {
		var id string
		var terms, text *float64
		if err := rows.Scan(&id, &terms, &text); err != nil {
			t.Fatal(err)
		}
		scores[id] = [2]*float64{terms, text}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return scores
}

// requireTermsScoresAsText holds every comment of ids to a score from its counts within 1e-4 of its
// text score (pg_textsearch's float4 rounding moves the two by about 1e-6), and nonzero.
func requireTermsScoresAsText(tb testing.TB, name string, scores map[string][2]*float64, ids []string) {
	tb.Helper()
	for _, id := range ids {
		score, ok := scores[id]
		switch {
		case !ok || score[0] == nil || score[1] == nil:
			tb.Errorf("%s: comment %s has no score from its counts or its text (%v)", name, id, score)
		case *score[1] == 0 || math.Abs(*score[0]-*score[1]) > 1e-4*math.Abs(*score[1]):
			tb.Errorf("%s: comment %s scores %v from its counts and %v from its text, want them within 1e-4", name, id, *score[0], *score[1])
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
	// 32 bytes of query words, then 131,054 stop words "a " to byte 262,140, so the next
	// "releases" spans bytes 262,141 to 262,148.
	chunked := "releases embedding us-central1  " + strings.Repeat("a ", 131054) + "releases embedding us-central1 " + bm25Padding(30)
	if _, err := w.database.Pool.Exec(ctx, `insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
		values ('comment', 'chunked', now(), 'comment', 'chunked', $1, ''::tsvector)`, chunked); err != nil {
		t.Fatalf("write a comment of %d bytes: %v", len(chunked), err)
	}
	long := append(slices.Clone(w.long), "chunked")
	probe := searchBM25Probe()
	scores := termsScores(t, ctx, w.database, probe)
	requireTermsScoresAsText(t, "the probe of the query's tokens", scores, long)
	for _, id := range []string{w.stale, w.missing, w.short} {
		if score := scores[id]; score[0] != nil || score[1] == nil {
			t.Errorf("comment %s scores %v from counts and %v from its text, want no counts score and a text score", id, score[0], score[1])
		}
	}
	// The control's probe text is each lexeme in place of its token, wherever the probe reads one.
	lexemes := strings.Replace(strings.ReplaceAll(probe, "d.token", "d.lexemes[1]"),
		"d.lexemes[1] as lexeme, d.lexemes[1],", "d.lexemes[1] as lexeme, d.lexemes[1] as token,", 1)
	if !strings.Contains(lexemes, "d.lexemes[1] as token,") {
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
		if wrongLength[id][0] == nil {
			t.Fatalf("control: comment %s has no score from counts under the wrong average length, so the control tests the guard, not the 1e-4", id)
		}
	}
	explaintest.RequireControlFails(t, "the probe that reads its 42-position text as 40", "the control",
		"the average length of the index from a wrong one", nil, func(tb testing.TB) {
			requireTermsScoresAsText(tb, "the control", wrongLength, w.long)
		})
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
	requireTextOnly := func(tb testing.TB, name string, scores map[string][2]*float64) {
		tb.Helper()
		for _, id := range w.long {
			if score := scores[id]; score[0] != nil || score[1] == nil {
				tb.Errorf("%s: comment %s scores %v from counts and %v from its text, want no counts score and a text score", name, id, score[0], score[1])
			}
		}
	}
	probe := searchBM25Probe()
	requireTextOnly(t, "the probe", termsScores(t, ctx, w.database, probe))
	check := "case when (select i.config from indexed i) = config.config then search_items_bm25_fingerprint(config.config) end"
	unchecked := strings.Replace(probe, check, "search_items_bm25_fingerprint(config.config)", 1)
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
	w := newTermsWorld(t, "TERMREAD")
	ctx := context.Background()
	comments, _ := parseSearchKinds([]string{"comment"})
	// A hyphenated word reads as a phrase, a condition (searchBM25ConditionFirst), which comments
	// without it would not meet; the read here asks for every comment.
	parameters := searchParameters{text: "releases embedding", kinds: comments, limit: searchDefaultLimit,
		who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}
	narrow := bm25ReadOn(parameters, searchBM25Narrow)
	loops := bm25TextReadLoops(t, explainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", narrow, searchBM25Narrow, parameters))
	withTerms := map[searchBM25Path][]string{}
	for _, path := range []searchBM25Path{searchBM25Narrow, searchBM25Wide} {
		withTerms[path] = bm25BodyList(bm25ReadAnswerOf(t, ctx, w.database, bm25ReadOn(parameters, path), path, parameters))
	}
	if len(withTerms[searchBM25Narrow]) != 7 || loops != 3 {
		t.Fatalf("the narrow read answers %v and reads %v texts, want the seven comments and three texts", withTerms[searchBM25Narrow], loops)
	}
	noFallback := strings.Replace(narrow, ", "+searchBM25TextScore(searchBM25Index)+")", ")", 1)
	if noFallback == narrow {
		t.Fatal("the narrow read names no text fallback after its counts score, so the control plants nothing")
	}
	broken := bm25BodyList(bm25ReadAnswerOf(t, ctx, w.database, noFallback, searchBM25Narrow, parameters))

	if _, err := w.database.Pool.Exec(ctx, `delete from search_items_bm25_terms`); err != nil {
		t.Fatal(err)
	}
	textLoops := bm25TextReadLoops(t, explainBM25Read(t, ctx, w.database, "explain (analyze, format json) ", narrow, searchBM25Narrow, parameters))
	if textLoops != 7 {
		t.Fatalf("control: with the counts deleted the narrow read reads %v texts, want all seven", textLoops)
	}
	for _, path := range []searchBM25Path{searchBM25Narrow, searchBM25Wide} {
		fromText := bm25BodyList(bm25ReadAnswerOf(t, ctx, w.database, bm25ReadOn(parameters, path), path, parameters))
		if !slices.Equal(withTerms[path], fromText) {
			t.Errorf("path %d answers %v with the counts and %v from every text, want the same", path, withTerms[path], fromText)
		}
	}
	if slices.Equal(broken, withTerms[searchBM25Narrow]) {
		t.Errorf("control: the read without its text fallback answers %v, the same order, so the order check cannot see a missing score", broken)
	}
}
