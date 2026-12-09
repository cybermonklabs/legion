package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// Where many names score alike, their texts order the title list (searchBM25ReadSQL): of twenty
// issues titled Orrery and a number, each name two words and so each name's score the same, the
// one whose text holds the word most leads the answer, though it is the oldest. A title list that
// took tied names in a scan's order and broke the tie by recency placed it last there, and the
// newer issues, each in both lists, stood above it.
func TestTheBestTextLeadsAmongNamesThatScoreAlike(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	best := createInteractionIssue(t, handler, "RTIED", "Orrery 0", "Orrery orrery orrery: the orrery's gears, the orrery's case.")
	for i := 1; i < 20; i++ {
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "RTIED", "title": fmt.Sprintf("Orrery %d", i), "force": true,
			"spec": fmt.Sprintf("A note on the gears, %d, of the orrery and of the clock tower beside it.", i),
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create issue %d: status=%d body=%s", i, response.Code, response.Body.String())
		}
	}
	for _, mode := range []string{"true", "false"} {
		body := searchResponse(t, handler, url.Values{"q": {"orrery"}, "kind": {"issue"}, "project": {"RTIED"}, "keywords_only": {mode}}.Encode())
		if len(body.Results) == 0 || body.Results[0].ID != best.Key {
			first := ""
			if len(body.Results) > 0 {
				first = body.Results[0].ID
			}
			t.Fatalf("keywords_only=%s: q=orrery leads with %q; want %s, whose text holds the word most among twenty issues of one title", mode, first, best.Key)
		}
	}
}

// Each kind a search asks for keeps its own best contracts.SearchKindDepth matches
// (searchBM25ReadSQL), however many better matches another kind holds. More comments hold the
// word, and hold it more often, than the read takes of the two asked kinds together, and one ask
// holds it once: the ask is still a hit, the one below the comments' best, and the pages reach it.
// One read of every asked kind's best matches together took comments alone, and no page held the
// ask, though the same search asking for asks alone found it.
func TestEachKindKeepsItsBestMatchesBesideAnotherKindsBetterOnes(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "RDEPTH", "Depth survey", "")
	for i := range 2*contracts.SearchKindDepth + 10 {
		searchComment(t, handler, issue.Key, "alice", fmt.Sprintf("orrery orrery orrery %d", i))
	}
	ask := createSearchAsk(t, handler, issue.Key, "Where is the manual for the orrery that the calibration team keeps?")
	query := url.Values{"q": {"orrery"}, "kind": {"comment", "ask"}, "keywords_only": {"true"}, "limit": {strconv.Itoa(searchMaxLimit)}}
	place, reachable := -1, 0
	for offset := 0; offset <= contracts.SearchKindDepth && place < 0; offset += searchMaxLimit {
		query.Set("offset", strconv.Itoa(offset))
		body := searchResponse(t, handler, query.Encode())
		reachable = body.Reachable
		if at := slices.IndexFunc(body.Results, func(r model.SearchResult) bool { return r.Kind == "ask" && r.ID == ask }); at >= 0 {
			place = offset + at
		}
	}
	if place != contracts.SearchKindDepth || reachable != contracts.SearchKindDepth+1 {
		t.Fatalf("the ask stands at %d of %d reachable hits; want it at %d of %d, below the best %d comments, each kind keeping its best",
			place, reachable, contracts.SearchKindDepth, contracts.SearchKindDepth+1, contracts.SearchKindDepth)
	}
}

// A fill with no record leaves whether search_items holds every item unknown, so a search of the
// present refuses as it does for a fill still running, 503 SEARCH_ITEMS_NOT_FILLED, on both
// versions (searchItemsReady), where the store's missing row read as a missing resource, 404.
func TestASearchOfThePresentRefusesWhenTheFillHasNoRecord(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createInteractionIssue(t, handler, "RGONE", "Orrery calibration", "")
	if _, err := database.Pool.Exec(context.Background(), "delete from search_items_fill"); err != nil {
		t.Fatal(err)
	}
	query := url.Values{"q": {"orrery"}, "project": {"RGONE"}, "keywords_only": {"true"}}.Encode()
	for _, path := range []string{"/api/v1/search", "/api/v2/search-results"} {
		response := searchRequestOn(t, handler, path, query)
		if code, _ := refusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "SEARCH_ITEMS_NOT_FILLED" {
			t.Errorf("GET %s?%s with no fill record answered %d %s; want 503 SEARCH_ITEMS_NOT_FILLED", path, query, response.Code, response.Body)
		}
	}
}

// Postgres's tsquery parser holds each dash before a word as a NOT on a stack of 32 operators and
// refuses a query past it, so search answers 400 INVALID_QUERY exactly where Postgres refuses the
// query, which a 500 answered before (searchQueryTooComplex): for each spelling and each count of
// dashes from 28 to 34, the route answers 200 where websearch_to_tsquery reads the query and 400
// where it refuses it, and both happen in every spelling.
func TestSearchRefusesAQueryPostgresCannotParse(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	spellings := []func(dashes string) string{
		func(d string) string { return "x or y z " + d + "w" },
		func(d string) string { return d + "w" },
		func(d string) string { return "x or " + d + `"w v"` },
	}
	for _, spelling := range spellings {
		accepted, refused := 0, 0
		for n := 28; n <= 34; n++ {
			q := spelling(strings.Repeat("-", n))
			_, parseErr := database.Pool.Exec(t.Context(), "select websearch_to_tsquery('english', $1)", q)
			if parseErr == nil {
				accepted++
			} else {
				refused++
			}
			for _, path := range []string{"/api/v1/search", "/api/v2/search-results"} {
				response := searchRequestOn(t, handler, path, url.Values{"q": {q}, "keywords_only": {"true"}}.Encode())
				code, _ := refusalOf(t, response)
				switch {
				case parseErr == nil && response.Code != http.StatusOK:
					t.Errorf("GET %s q=%q, which Postgres parses, answered %d %s; want 200", path, q, response.Code, response.Body)
				case parseErr != nil && (response.Code != http.StatusBadRequest || code != "INVALID_QUERY"):
					t.Errorf("GET %s q=%q, which Postgres refuses (%v), answered %d %s; want 400 INVALID_QUERY", path, q, parseErr, response.Code, response.Body)
				}
			}
		}
		if accepted == 0 || refused == 0 {
			t.Errorf("spelling %q: Postgres accepted %d and refused %d of the counts, so the case tests one side only", spelling("---"), accepted, refused)
		}
	}
}

// A search of the present reads search_items, which the server fills in the background on a
// database whose items were written before the table existed. Until that fill has finished, the
// table holds part of the corpus, so a search refuses with 503 SEARCH_ITEMS_NOT_FILLED instead of
// answering, and counting, that part as the whole (searchItemsReady). The fill's own row says so:
// this test marks it unfinished and takes the issue's item out, as the state the fill leaves part
// way through. Once the fill has finished, the same search answers the issue.
func TestASearchOfThePresentWaitsForTheSearchItemsFill(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "RFILL", "Orrery calibration", "")
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, "update search_items_fill set kind = '', id = '', done = false, completed_at = null"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, "delete from search_items where kind = 'issue' and id = $1", issue.Key); err != nil {
		t.Fatal(err)
	}
	query := url.Values{"q": {"orrery"}, "project": {"RFILL"}, "keywords_only": {"true"}}.Encode()
	for _, path := range []string{"/api/v1/search", "/api/v2/search-results"} {
		response := searchRequestOn(t, handler, path, query)
		if code, _ := refusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "SEARCH_ITEMS_NOT_FILLED" {
			t.Fatalf("GET %s?%s with the fill unfinished answered %d %s; want 503 SEARCH_ITEMS_NOT_FILLED", path, query, response.Code, response.Body)
		}
	}
	for {
		if _, err := database.FillSearchItems(ctx); err != nil {
			t.Fatal(err)
		}
		done, err := database.SearchItemsFillDone(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if done {
			break
		}
	}
	body := searchResponse(t, handler, query)
	if len(body.Results) != 1 || body.Results[0].ID != issue.Key || body.Total != 1 {
		t.Fatalf("after the fill finished, q=orrery answered %+v (total %d); want the issue %s alone, total 1", body.Results, body.Total, issue.Key)
	}
}

// pg_textsearch 1.5.1 cannot read a compressed posting block that starts within 898 bytes of the
// end of its segment (timescale/pg_textsearch#584, fixed in 1.6.0): the reader reads a fixed 898
// bytes from the block's start, past the segment's last page, and every search that reads the
// block fails with XX000 "Invalid logical page" until REINDEX. So every server Dispatch runs on
// sets pg_textsearch.compress_segments off, as production's Cloud SQL flag does, and an
// uncompressed segment holds no such block. One comment of seven 1,030-letter words and zymurgy,
// spilled from the comment index's memtable, makes a one-page segment whose last posting block,
// zymurgy's, starts that near the page's end (lengths of 980 to 1,080 letters do). Under the
// server's own setting the search for zymurgy answers the comment after the spill as before it.
// The control spills in a transaction that turns the compression on: the same search answers
// 500 and the bm25 read itself fails with XX000, so the fixture reaches the bug, and a test
// server that compresses fails the first case.
func TestASearchReadsTheSegmentAPostingBlockNearItsEndIsSpilledTo(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, spill string
		want        int
	}{
		{"the server's setting", "select bm25_spill_index('search_items_bm25_comment')", http.StatusOK},
		{"compression on in the spilling transaction",
			"set local pg_textsearch.compress_segments = on; select bm25_spill_index('search_items_bm25_comment')",
			http.StatusInternalServerError},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			handler, database := newTestHandlerWithStore(t)
			issue := createInteractionIssue(t, handler, "RSPILL", "Spill survey", "")
			words := make([]string, 0, 8)
			for _, letter := range "abcdfgh" {
				words = append(words, strings.Repeat(string(letter), 1030))
			}
			comment := searchComment(t, handler, issue.Key, "alice", strings.Join(append(words, "zymurgy"), " "))
			query := url.Values{"q": {"zymurgy"}, "kind": {"comment"}, "keywords_only": {"true"}}.Encode()
			answered := func(when string) *httptest.ResponseRecorder {
				response := searchRequestOn(t, handler, "/api/v1/search/results", query)
				if response.Code == http.StatusOK {
					var body model.SearchResponse
					if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
						t.Fatal(err)
					}
					if len(body.Results) != 1 || body.Results[0].ID != comment {
						t.Fatalf("%s: q=zymurgy answered %+v; want the comment %s alone", when, body.Results, comment)
					}
				}
				return response
			}
			if response := answered("before the spill"); response.Code != http.StatusOK {
				t.Fatalf("before the spill: q=zymurgy answered %d %s; want 200", response.Code, response.Body)
			}
			ctx := context.Background()
			if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, c.spill)
				return err
			}); err != nil {
				t.Fatalf("spill the comment index: %v", err)
			}
			if response := answered("after the spill"); response.Code != c.want {
				t.Fatalf("after the spill: q=zymurgy answered %d %s; want %d (a test server must run with pg_textsearch.compress_segments off)",
					response.Code, response.Body, c.want)
			}
			if c.want == http.StatusOK {
				return
			}
			err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, searchBM25ReadPlanSettings); err != nil {
					return err
				}
				rows, err := tx.Query(ctx, "select id from search_items where kind = 'comment' "+
					"order by text <@> to_bm25query('zymurgy', 'search_items_bm25_comment') limit 1")
				if err != nil {
					return err
				}
				rows.Close()
				return rows.Err()
			})
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "XX000" || !strings.Contains(pgErr.Message, "Invalid logical page") {
				t.Fatalf("the bm25 read after a compressed spill failed with %v; want XX000 Invalid logical page", err)
			}
		})
	}
}

// A bare number names the issue of that number in the project searched, and that issue is a hit
// whether or not its own text holds the number as a word: its vector holds the key whole
// ('rcond-1'), not the number. The answer's total counts it, as every hit the page holds is counted
// (searchBM25Totals), for a keyword search and a meaning search alike. A total that counted the
// vector's matches alone answered total 0 beside the one hit.
func TestSearchCountsAnIssueTheQueryNamesByKeyAlone(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "RCOND", "Condition survey", "Readings of the old pump house.")
	number := strings.TrimPrefix(issue.Key, "RCOND-")
	for _, mode := range []string{"true", "false"} {
		body := searchResponse(t, handler, url.Values{"q": {number}, "project": {"RCOND"}, "keywords_only": {mode}}.Encode())
		found := slices.ContainsFunc(body.Results, func(result model.SearchResult) bool { return result.ID == issue.Key })
		if !found || body.Total < len(body.Results) || body.Total < 1 {
			t.Fatalf("keywords_only=%s: q=%s answered %d results (the issue %s among them: %t), total %d, reachable %d; want the issue, and a total that counts every result",
				mode, number, len(body.Results), issue.Key, found, body.Total, body.Reachable)
		}
	}
}

// A dash inside a quoted phrase is the phrase's own, as websearch_to_tsquery reads it: `"red -ferry"`
// is the phrase red ferry, which the comment holds (scanSearchQuery). A build that read the dash as
// an excluded word answered no result for the comment that holds the phrase.
func TestSearchReadsADashInsideAPhraseAsThePhrasesOwn(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "RPHR", "Independent parent", "")
	id := searchComment(t, handler, issue.Key, "alice", "red ferry sentinel")
	const query = `"red -ferry"`
	var phraseMatches bool
	if err := database.Pool.QueryRow(t.Context(), "select search @@ websearch_to_tsquery('english', $2) from comments where id = $1::uuid", id, query).Scan(&phraseMatches); err != nil {
		t.Fatalf("read whether Postgres's own reading of %s matches the comment: %v", query, err)
	}
	if !phraseMatches {
		t.Fatalf("websearch_to_tsquery(%s) does not match the comment, so the case decides nothing", query)
	}
	body := searchResponse(t, handler, url.Values{"q": {query}, "kind": {"comment"}, "keywords_only": {"true"}}.Encode())
	if len(body.Results) != 1 || body.Results[0].ID != id || body.Total != 1 {
		t.Fatalf("q=%s answered %d results, total %d; want the comment %s, which holds the phrase", query, len(body.Results), body.Total, id)
	}
}

// `"red ferry"` and `"red -ferry"` are one query to websearch_to_tsquery, the phrase red ferry, so
// search answers them alike, hit for hit and score for score. The issue's spec holds the phrase and
// its title holds red alone, so a reading that took the dash inside the quotes as an exclusion
// ranked by red alone, and the title list, which holds a title that holds every word ranked by,
// gave the issue a place the first query does not (readSearchQuery).
func TestSearchAnswersAPhraseWithADashInsideItAsThePhrase(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "RDASH", "red pump", "the red ferry leaves at dawn")
	answers := map[string]model.SearchResponse{}
	for _, q := range []string{`"red ferry"`, `"red -ferry"`} {
		answers[q] = searchResponse(t, handler, url.Values{"q": {q}, "kind": {"issue"}, "keywords_only": {"true"}}.Encode())
	}
	plain, dashed := answers[`"red ferry"`], answers[`"red -ferry"`]
	if len(plain.Results) != 1 || plain.Results[0].ID != issue.Key {
		t.Fatalf(`q="red ferry" answered %+v; want the issue %s, whose spec holds the phrase, so the comparison decides something`, plain.Results, issue.Key)
	}
	if len(dashed.Results) != len(plain.Results) || dashed.Total != plain.Total {
		t.Fatalf(`q="red -ferry" answered %d results, total %d; want what q="red ferry" answered, %d results, total %d`,
			len(dashed.Results), dashed.Total, len(plain.Results), plain.Total)
	}
	for i := range plain.Results {
		if dashed.Results[i].ID != plain.Results[i].ID || dashed.Results[i].Rank != plain.Results[i].Rank {
			t.Fatalf(`result %d: q="red -ferry" answered %s at %v; want %s at %v, as q="red ferry" answered`,
				i, dashed.Results[i].ID, dashed.Results[i].Rank, plain.Results[i].ID, plain.Results[i].Rank)
		}
	}
}

// A search reads a query's operators as Postgres reads them (readSearchEngine): each case's
// ranked words, conditions and operator forms are the reading searchEngineReadingSQL gives. A
// query of plain words ranks by its own text and asks for no condition; one that writes an
// operator or a double quote has its websearch_to_tsquery as its conditions and ranks by its own
// words whose lexeme is one of its positive part's. Ranking by the words rather than the lexemes is
// what `university -spec` holds: the English stemmer reads univers as univ, so a lexeme stemmed
// again asks for a word no item holds.
func TestSearchReadsAQueryAsPostgresReadsIt(t *testing.T) {
	t.Parallel()
	_, database := newTestHandlerWithStore(t)
	cases := []struct {
		q, ranked, conditions string
		operators             []string
	}{
		{`spec legion`, `spec legion`, ``, []string{}},
		// A double quote is websearch_to_tsquery's phrase mark, so a quoted query reads as Postgres
		// reads it, which requires each of its words.
		{`"The Spec" for Legion`, `Spec Legion`, `'spec' & 'legion'`, []string{}},
		{`"search_items"`, `search items`, `'search' <-> 'item'`, []string{"phrase"}},
		{`"well-known"`, `well-known well known`, `'well-known' <-> 'well' <-> 'known'`, []string{"phrase"}},
		{`spec -the`, `spec -the`, ``, []string{}},
		{`legion -spec`, `legion`, `'legion' & !'spec'`, []string{"exclude"}},
		{`signal -"segmentation fault"`, `signal`, `'signal' & !( 'segment' <-> 'fault' )`, []string{"phrase", "exclude"}},
		{`"sad cat" or "fat rat"`, `sad cat fat rat`, `'sad' <-> 'cat' | 'fat' <-> 'rat'`, []string{"phrase", "or"}},
		{`"red -ferry"`, `red ferry`, `'red' <-> 'ferri'`, []string{"phrase"}},
		{`the -ferry`, ``, `!'ferri'`, []string{"exclude"}},
		{`university -spec`, `university`, `'univers' & !'spec'`, []string{"exclude"}},
		{`Legion legion -spec`, `Legion`, `'legion' & 'legion' & !'spec'`, []string{"exclude"}},
		{`"state of the art"`, `state art`, `'state' <3> 'art'`, []string{"phrase"}},
		// The 3 of the phrase's distance `<3>` is no lexeme of the tsquery, so an excluded 3 ranks
		// nothing.
		{`"state of the art" - 3`, `state art`, `'state' <3> 'art' & !'3'`, []string{"phrase", "exclude"}},
		{`release -beta`, `release`, `'releas' & !'beta'`, []string{"exclude"}},
		{`search_items fill`, `search_items fill`, ``, []string{}},
		{`INFRA-8556 bm25`, `INFRA-8556 bm25`, ``, []string{}},
		{`well-known fact`, `well-known fact`, ``, []string{}},
		{`search.go or bm25`, `search.go bm25`, `'search.go' | 'bm25'`, []string{"or"}},
		// A full-width space, which a Japanese input method types, is inside a word to
		// websearch_to_tsquery, as an em space is: a plain word, not a phrase.
		{"日本語\u3000テスト", "日本語\u3000テスト", ``, []string{}},
		{"alpha\u2003beta", "alpha\u2003beta", ``, []string{}},
	}
	for _, c := range cases {
		engine, err := readSearchEngine(t.Context(), database.Pool, c.q)
		if err != nil {
			t.Fatalf("read %q: %v", c.q, err)
		}
		if engine.ranked != c.ranked || engine.conditions != c.conditions || !slices.Equal(engine.operators(), c.operators) {
			t.Errorf("q=%q: ranks by %q, conditions %q, operators %q; want %q, %q, %q",
				c.q, engine.ranked, engine.conditions, engine.operators(), c.ranked, c.conditions, c.operators)
		}
	}
}

// Each query the review of the conditions found refusing what it matches finds, through the route,
// the comment its own websearch_to_tsquery matches, and a negated phrase keeps out the comment that
// holds it.
func TestSearchFindsWhatAQuerysOperatorsAdmit(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "ROPS", "Operator survey", "")
	comments := map[string]string{}
	for _, body := range []string{"signal lost overnight", "signal segmentation fault report", "the fat rat sleeps", "spec review notes", "how to deploy the relay", "the university archive", "the agreed university spec", "the release is cut", "the beta release slipped", "the database restarted", "the node.js runtime", "pin 1.5.1 everywhere", "edit search.go first", "search_items fill finished", "the search ran", "a well-known fact", "well enough"} {
		comments[body] = searchComment(t, handler, issue.Key, "alice", body)
	}
	cases := []struct {
		q       string
		want    []string
		refused []string
	}{
		{`signal -"segmentation fault"`, []string{"signal lost overnight"}, []string{"signal segmentation fault report"}},
		{`"sad cat" or "fat rat"`, []string{"the fat rat sleeps"}, nil},
		{`spec -the`, []string{"spec review notes"}, nil},
		{`"how to" deploy`, []string{"how to deploy the relay"}, nil},
		{`university -spec`, []string{"the university archive"}, []string{"the agreed university spec"}},
		{`agreed -archive`, []string{"the agreed university spec"}, []string{"the university archive"}},
		{`release -beta`, []string{"the release is cut"}, []string{"the beta release slipped"}},
		{`database or postgres`, []string{"the database restarted"}, nil},
		{`node.js or deno`, []string{"the node.js runtime"}, nil},
		{`1.5.1 or ferry`, []string{"pin 1.5.1 everywhere"}, nil},
		{`search.go or bm25`, []string{"edit search.go first"}, nil},
		// Quoted, a compound word is the phrase Postgres reads it as, not a plain word whose parts
		// any item may hold.
		{`"search_items"`, []string{"search_items fill finished"}, []string{"the search ran"}},
		{`"well-known"`, []string{"a well-known fact"}, []string{"well enough"}},
	}
	for _, c := range cases {
		for _, body := range c.want {
			var matches bool
			if err := database.Pool.QueryRow(t.Context(), "select search @@ websearch_to_tsquery('english', $2) from comments where id = $1::uuid", comments[body], c.q).Scan(&matches); err != nil {
				t.Fatal(err)
			}
			if !matches {
				t.Fatalf("websearch_to_tsquery(%q) does not match %q, so the case decides nothing", c.q, body)
			}
		}
		answer := searchResponse(t, handler, url.Values{"q": {c.q}, "kind": {"comment"}, "keywords_only": {"true"}}.Encode())
		ids := make([]string, 0, len(answer.Results))
		for _, result := range answer.Results {
			ids = append(ids, result.ID)
		}
		for _, body := range c.want {
			if !slices.Contains(ids, comments[body]) {
				t.Errorf("q=%q answered %v; want the comment %q, which the query's own tsquery matches", c.q, ids, body)
			}
		}
		for _, body := range c.refused {
			if slices.Contains(ids, comments[body]) {
				t.Errorf("q=%q answered the comment %q, which holds the phrase the query negates", c.q, body)
			}
		}
	}
}

// The title list reads the query as a name is written: the ranked words put through
// store.SearchNameWords, the function that writes every name, so a query that writes a key, a
// hyphenated or a dotted word, or two words apart at a space other than ASCII's, finds the name
// that holds it (searchBM25ReadArguments).
func TestTheTitleListReadsTheQueryAsANameIsWritten(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	wellKnown := createInteractionIssue(t, handler, "RNAME", "Well-known controller", "")
	nodeJS := createInteractionIssue(t, handler, "RNAMEB", "Node.js runtime notes", "")
	stateOfTheArt := createInteractionIssue(t, handler, "RNAMEC", "State of the Art", "")
	alphaBeta := createInteractionIssue(t, handler, "RNAMED", "Alpha Beta controller", "")
	ctx := t.Context()
	drainSearchItems(t, ctx, database)
	for _, c := range []struct{ q, key string }{
		{"well-known controller", wellKnown.Key},
		{wellKnown.Key + " controller", wellKnown.Key},
		{"node.js runtime", nodeJS.Key},
		// A distance digit that read as a ranked word asked the name for a 3 it does not hold.
		{`"state of the art" - 3`, stateOfTheArt.Key},
		// An em space and an ideographic space, which store.SearchNameWords reads as spaces. Only on
		// a database whose ctype is C do these rows hold the title list to that reading: Postgres's
		// parser there reads a character past ASCII as part of a word, so `Alpha<U+2003>Beta` is one
		// lexeme, where on a database of another ctype it splits at either space as SearchNameWords
		// does. A database of ctype C can still be encoded in UTF8, since its encoding is not its
		// locale, as an issue pod's test database is.
		{"Alpha\u2003Beta controller", alphaBeta.Key},
		{"Alpha\u3000Beta controller", alphaBeta.Key},
	} {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		read, err := readBM25(ctx, tx, searchParameters{text: c.q, limit: searchDefaultLimit, who: model.Actor{Kind: "user", ID: "alice"}}, time.Minute)
		_ = tx.Rollback(ctx)
		if err != nil {
			t.Fatalf("read %q: %v", c.q, err)
		}
		var titled []string
		for i := range read.ids {
			if read.lists[i] == searchListTitle {
				titled = append(titled, read.kinds[i]+"/"+read.ids[i])
			}
		}
		if !slices.Contains(titled, "issue/"+c.key) {
			t.Errorf("q=%q: the title list holds %v; want the issue %s, whose name holds every word", c.q, titled, c.key)
		}
	}
}

// A word Postgres reads as a phrase of its parts - a snake_case name, a hyphenated word, an issue
// key - is a plain word, not an operator (searchEngineReadingSQL), so a query of such words matches
// an item holding any of them, as a query of plain words does, and the answer names no operator.
// Read as websearch_to_tsquery's phrase, `search_items fill` required both words and answered
// nothing for an item that held only fill.
func TestSearchReadsAnIdentifierAsAPlainWord(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "RIDENT", "Identifier survey", "")
	both := searchComment(t, handler, issue.Key, "alice", "search_items fill finished")
	one := searchComment(t, handler, issue.Key, "alice", "the fill stalled")
	for _, q := range []string{"search_items fill", "well-known fill"} {
		body := searchResponse(t, handler, url.Values{"q": {q}, "kind": {"comment"}, "keywords_only": {"true"}}.Encode())
		if len(body.Query.Operators) != 0 {
			t.Errorf("q=%q names the operators %q; want none", q, body.Query.Operators)
		}
		if q == "search_items fill" && searchResultOf(body, "comment", both) == nil {
			t.Errorf("q=%q answered %+v; want the comment %s, which holds every word", q, body.Results, both)
		}
		if searchResultOf(body, "comment", one) == nil {
			t.Errorf("q=%q answered %+v; want the comment %s, which holds fill", q, body.Results, one)
		}
	}
}

// An issue stands above a matching document of its own (searchBM25FusedSQL):
// the issue's text holds its spec's, so both match, and BM25 alone ranks the shorter spec document
// above the issue. The comment, which holds the word in four words, keeps its place above both.
func TestSearchPlacesAnIssueAboveItsOwnMatchingDocument(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "RISSUE", "Navigation instruments",
		"# Instruments\n\nThe astrolabe measures altitude. Every astrolabe is brass.\n")
	other := createInteractionIssue(t, handler, "RISSUEB", "Other work", "")
	comment := searchComment(t, handler, other.Key, "alice", "Move the astrolabe diagram.")
	for _, mode := range []string{"true", "false"} {
		body := searchResponse(t, handler, url.Values{"q": {"astrolabe"}, "keywords_only": {mode}}.Encode())
		place := func(match func(model.SearchResult) bool) int { return slices.IndexFunc(body.Results, match) }
		issuePlace := place(func(r model.SearchResult) bool { return r.Kind == "issue" && r.ID == issue.Key })
		documentPlace := place(func(r model.SearchResult) bool { return r.Kind == "document" && r.Owner.Key == issue.Key })
		commentPlace := place(func(r model.SearchResult) bool { return r.Kind == "comment" && r.ID == comment })
		if issuePlace < 0 || documentPlace < 0 || commentPlace < 0 {
			t.Fatalf("keywords_only=%s: results %+v; want the issue %s, its spec document and the comment %s", mode, body.Results, issue.Key, comment)
		}
		if issuePlace > documentPlace {
			t.Errorf("keywords_only=%s: the issue %s stands at %d, below its own spec document at %d; want it above", mode, issue.Key, issuePlace, documentPlace)
		}
		if commentPlace > issuePlace {
			t.Errorf("keywords_only=%s: the comment stands at %d, below the issue at %d; the lift moves an issue past its own documents alone", mode, commentPlace, issuePlace)
		}
	}
}

// A meaning hit meets the conditions the query writes, as a keyword hit does: the issue the meaning
// list finds for each query holds the phrase's words apart, or holds the word the query excludes,
// so no search answers it, by keywords or by meaning (searchBM25MeaningPage). The control finds the
// issue by a word it holds, so the empty answers come from the conditions.
func TestAMeaningSearchHoldsItsHitsToTheQuerysConditions(t *testing.T) {
	t.Parallel()
	const title = "Red fast ferry sentinel"
	queries := []string{`"red ferry"`, `sentinel -red`, `-red`}
	vectors := map[string][]float32{issueEmbeddingText(title, "ordinary notes"): angledVector(0.9, 2)}
	for _, q := range queries {
		vectors[q] = queryVector()
	}
	embedder := &fakeEmbedder{vectors: vectors}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "RMEAN", title, "ordinary notes")
	processAllPending(t, database, embedder)
	control := searchResponse(t, handler, url.Values{"q": {"sentinel"}, "keywords_only": {"true"}, "kind": {"issue"}}.Encode())
	if len(control.Results) != 1 || control.Results[0].ID != issue.Key {
		t.Fatalf("q=sentinel answered %+v; want the issue %s, so the cases below decide something", control.Results, issue.Key)
	}
	for _, q := range queries {
		for _, mode := range []string{"true", "false"} {
			body := searchResponse(t, handler, url.Values{"q": {q}, "keywords_only": {mode}, "kind": {"issue"}}.Encode())
			if len(body.Results) != 0 || body.Total != 0 {
				t.Errorf("q=%s keywords_only=%s answered %+v, total %d; want none: the issue fails the query's condition", q, mode, body.Results, body.Total)
			}
		}
	}
}

// searchConditionsReadBound is how many times as many rows as a bm25 read of a query of conditions
// alone answers that read may read of search_items, and how many times as often it may test the
// reader's visibility (refs.VisibleEnd's read of graph_nodes), which
// TestAQueryOfConditionsAloneReadsEachKindsNewestMatchesAndStops holds it to.
const searchConditionsReadBound = 2

// searchItemsKindWrittenAtIndex is the btree index of each kind's items newest first that the body
// list of a query of conditions alone reads (searchBM25NewestSQL, store's searchIndexes).
const searchItemsKindWrittenAtIndex = "search_items_kind_written_at"

// A query of conditions alone, whose words hold no lexeme BM25 could rank by (`the -ferry` is
// !'ferri'), takes as its body list each asked kind's newest contracts.SearchKindDepth items that
// meet its conditions, newest first and then by id (searchBM25NewestSQL), and reads search_items
// only as far as it takes to find them: at most searchConditionsReadBound times the rows it
// answers, and it tests the reader's visibility as often at most, though ten times the depth of
// comments meet the conditions. The control is the read as 283c73e6 wrote it
// (bm25ReadSQLAt283c73e6), which numbered every item of every asked kind that met the conditions
// and kept each kind's first ones, over the indexes 283c73e6 built, without
// search_items_kind_written_at: it reads every comment, and the check fails it. On production's
// shape that read kept 399,689 of 701,617 rows and tested the visibility of each, 5.4 to 6.1 s
// warm, where this one tests 500 in 12 to 14 ms. (With the index, 283c73e6's read of one kind
// stops at its depth too, as Postgres drops a window's partition by a kind the scan holds constant
// and ends the scan at the window's run condition; of two kinds or more it still numbers every
// item.) Its answer is the read's answer here, row for row, for each search below, and both are the
// order the rule names: the three newest comments hold the excluded word and are left out, the two
// newest of the rest come first, and the others, of one written time and more of them than the
// depth, are told apart by their ids.
func TestAQueryOfConditionsAloneReadsEachKindsNewestMatchesAndStops(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := t.Context()
	issue := createInteractionIssue(t, handler, "RNEWEST", "Ledger survey", "")
	matching := 10 * contracts.SearchKindDepth
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (issue_key, author, body, created_at)
		select $1, '{"kind":"user","id":"alice"}',
		       case when n <= 3 then 'The ferry left at ' || n when n <= 5 then 'A late remark ' || n else 'A routine remark ' || n end,
		       case when n <= 3 then now() + interval '2 hours' when n <= 5 then now() + n * interval '1 minute' else now() end
		  from generate_series(1, $2::int + 3) n`, issue.Key, matching); err != nil {
		t.Fatalf("write the comments: %v", err)
	}
	drainSearchItems(t, ctx, database)
	var newestComments []string
	if err := database.Pool.QueryRow(ctx, `
		select array_agg(id order by at, id)
		  from (select id::text, 0 as at from comments where body = 'A late remark 5'
		        union all select id::text, 1 from comments where body = 'A late remark 4'
		        union all (select id::text, 2 from comments where body like 'A routine remark %'
		                    order by id::text limit $1)) newest`, contracts.SearchKindDepth-2).Scan(&newestComments); err != nil {
		t.Fatalf("read the comments the rule names: %v", err)
	}

	comments, _ := parseSearchKinds([]string{"comment"})
	issuesAndComments, _ := parseSearchKinds([]string{"issue", "comment"})
	for _, parameters := range []searchParameters{
		{text: "the -ferry", limit: searchDefaultLimit},
		{text: "-ferry", kinds: comments, limit: searchDefaultLimit},
		{text: "the -ferry", project: "RNEWEST", kinds: issuesAndComments, limit: searchDefaultLimit},
	} {
		asked := "every kind"
		if ranked := parameters.kinds.ranked(); ranked != nil {
			asked = strings.Join(ranked, " and ")
		}
		name := fmt.Sprintf("q=%q of %s in project %q", parameters.text, asked, parameters.project)
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("%s: begin the read's transaction: %v", name, err)
		}
		read, err := readBM25(ctx, tx, parameters, SearchStatementBound)
		_ = tx.Rollback(context.WithoutCancel(ctx))
		if err != nil {
			t.Fatalf("%s: run the bm25 read: %v", name, err)
		}
		var gotComments []string
		for at, kind := range read.kinds {
			if kind == "comment" {
				gotComments = append(gotComments, read.ids[at])
			}
		}
		if !slices.Equal(gotComments, newestComments) {
			t.Errorf("%s answered the comments %v; want %v, the newest that meet the conditions, then by id", name, gotComments, newestComments)
		}
		old := bm25ReadAnswerOf(t, ctx, database, bm25ReadSQLAt283c73e6(parameters), parameters)
		if !slices.Equal(read.lists, old.lists) || !slices.Equal(read.kinds, old.kinds) || !slices.Equal(read.ids, old.ids) ||
			!slices.EqualFunc(read.written, old.written, time.Time.Equal) {
			t.Errorf("%s answered %v %v %v; want 283c73e6's answer %v %v %v", name, read.lists, read.kinds, read.ids, old.lists, old.kinds, old.ids)
		}

		const analyzed = "explain (analyze, buffers, format json) "
		plan := explainBM25Read(t, ctx, database, analyzed, bm25ReadOf(parameters), parameters)
		requireConditionsReadBounded(t, name, plan, len(read.ids))
		control := explainBM25Read(t, ctx, database, analyzed, bm25ReadSQLAt283c73e6(parameters), parameters,
			"drop index "+searchItemsKindWrittenAtIndex)
		explaintest.RequireControlFails(t, name+" at 283c73e6", "the control",
			"a read that stops at each kind's depth from one that reads every item that meets the conditions", control,
			func(tb testing.TB) { requireConditionsReadBounded(tb, name+" at 283c73e6", control, len(read.ids)) })
	}
}

// requireConditionsReadBounded fails tb where plan, an analyzed bm25 read of a query of conditions
// alone that answered answered rows, read more than searchConditionsReadBound times as many rows of
// search_items, or tested the reader's visibility (refs.VisibleEnd's read of graph_nodes) more than
// that many times; and where it answered nothing, or read or tested fewer than it answered, since a
// plan that read nothing would be within any bound and say nothing of the read. It logs the rows,
// the tests and the shared buffers the read hit and read.
func requireConditionsReadBounded(tb testing.TB, name string, plan json.RawMessage, answered int) {
	tb.Helper()
	var items, tests float64
	for _, read := range explaintest.ScanReads(tb, plan) {
		switch read.Relation {
		case "search_items":
			items += read.RowsRead
		case "graph_nodes":
			tests += read.Node.Loops
		}
	}
	root := explaintest.Nodes(tb, plan)[0]
	tb.Logf("%s answered %d rows, read %.0f rows of search_items, tested visibility %.0f times, %.0f shared buffers",
		name, answered, items, tests, root.SharedHitBlocks+root.SharedReadBlocks)
	bound := float64(searchConditionsReadBound * answered)
	switch {
	case answered == 0 || items < float64(answered) || tests < float64(answered):
		tb.Errorf("%s answered %d rows, read %.0f rows of search_items and tested visibility %.0f times, so the plan is no read of its answer:\n%s",
			name, answered, items, tests, explaintest.Outline(tb, plan))
	case items > bound || tests > bound:
		tb.Errorf("%s read %.0f rows of search_items and tested the reader's visibility %.0f times for the %d rows it answered; want at most %.0f of each:\n%s",
			name, items, tests, answered, bound, explaintest.Outline(tb, plan))
	}
}

// bm25ReadAnswerOf is the answer of read, the text of a bm25 read for parameters, run as readBM25
// runs its own (explainBM25Read) in a transaction of its own, rolled back after it.
func bm25ReadAnswerOf(t testing.TB, ctx context.Context, database *store.Store, read string, parameters searchParameters) searchBM25Read {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the bm25 read's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	engine, err := readSearchEngine(ctx, tx, parameters.text)
	if err != nil {
		t.Fatalf("read %q: %v", parameters.text, err)
	}
	if _, err := tx.Exec(ctx, searchBM25ReadPlanSettings); err != nil {
		t.Fatalf("%s: %v", searchBM25ReadPlanSettings, err)
	}
	rows, err := tx.Query(ctx, read, searchBM25ReadArguments(parameters, engine)...)
	if err != nil {
		t.Fatalf("run the bm25 read for %q: %v", parameters.text, err)
	}
	defer rows.Close()
	answer := searchBM25Read{engine: engine}
	for rows.Next() {
		var list, kind, id string
		var written time.Time
		if err := rows.Scan(&list, &kind, &id, &written); err != nil {
			t.Fatalf("read the bm25 read's row: %v", err)
		}
		answer.lists, answer.kinds, answer.ids = append(answer.lists, list), append(answer.kinds, kind), append(answer.ids, id)
		answer.written = append(answer.written, written)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("run the bm25 read for %q: %v", parameters.text, err)
	}
	return answer
}

// bm25ReadSQLAt283c73e6 is the bm25 read 283c73e6 ran for a search of parameters (bm25ReadOf), the
// control of TestAQueryOfConditionsAloneReadsEachKindsNewestMatchesAndStops: searchBM25ReadSQL as it
// stood there, whose body list for a query of conditions alone numbered every item of every asked
// kind that met the conditions, by kind and newest first, and kept each kind's first
// contracts.SearchKindDepth.
func bm25ReadSQLAt283c73e6(parameters searchParameters) string {
	window := searchSince
	if parameters.until != nil {
		window = searchUntil
	}
	projects, kinds := parameters.projectScope(), parameters.kinds.candidateKinds()
	p := searchBM25ReadParams(window)
	filters := searchBM25Filters(projects, kinds, p)
	anyWord := `numnode(plainto_tsquery('english', $1)) > 0 and s.search @@ ` + searchBM25AnyWord("$1")
	var scans []string
	for index, kind := range searchIndexedKinds {
		if kinds&(1<<index) != 0 {
			continue
		}
		scans = append(scans, fmt.Sprintf(`(select s.kind, s.id, s.written_at, s.text, s.name, true as body
   from search_items s
  where s.kind = %[1]s and %[2]s%[3]s
  order by s.text <@> to_bm25query($1, %[4]s)
  limit %[5]d)`, store.QuoteLiteral(kind), anyWord, filters, store.QuoteLiteral(searchBM25KindIndex(kind)), contracts.SearchKindDepth))
		if searchBM25Named(kind) {
			scans = append(scans, fmt.Sprintf(`(select s.kind, s.id, s.written_at, s.text, s.name, false
   from search_items s
  where s.kind = %[1]s and %[2]s and s.name <> ''
    and to_tsvector('english', s.name) @@ plainto_tsquery('english', %[6]s)%[3]s
  order by s.name <@> to_bm25query(%[6]s, %[4]s)
  limit %[5]d)`, store.QuoteLiteral(kind), anyWord, filters, store.QuoteLiteral(searchBM25KindNameIndex(kind)), contracts.SearchKindDepth, searchBM25NameQuery(p)))
		}
	}
	return fmt.Sprintf(`select list, kind, id, written_at
  from (select v.list, c.kind, c.id, c.written_at, v.first, v.second
          from (select kind, id, any_value(written_at) as written_at, any_value(text) as text, any_value(name) as name, bool_or(body) as body
                  from (%[1]s) found
                 group by kind, id) c
         cross join lateral (select bm25_text_bm25query_score(c.text, to_bm25query($1, %[2]s)) as score) b
         cross join lateral (select %[4]s as list, b.score as first, null::float8 as second
                              where c.body
                             union all
                             select %[5]s, bm25_text_bm25query_score(c.name, to_bm25query(%[8]s, %[3]s)), b.score
                              where c.name <> '' and to_tsvector('english', c.name) @@ plainto_tsquery('english', %[8]s)) v
        union all
        (select list, kind, id, written_at, null::float8, null::float8
           from (select %[4]s as list, s.kind, s.id, s.written_at,
                        row_number() over (partition by s.kind order by s.written_at desc, s.id) as at
                   from search_items s
                  where numnode(plainto_tsquery('english', $1)) = 0 and $3 <> ''%[6]s) newest
          where at <= %[7]d)) lists
 order by list, first, second, written_at desc, kind, id`,
		strings.Join(scans, "\nunion all\n"), store.QuoteLiteral(searchBM25Index), store.QuoteLiteral(searchBM25NameIndex),
		store.QuoteLiteral(searchListKeyword), store.QuoteLiteral(searchListTitle), filters, contracts.SearchKindDepth, searchBM25NameQuery(p))
}

// The bm25 read and the statement that ranks the page from its answer read one snapshot
// (beginSearchScan's REPEATABLE READ): an issue whose status a write changes between them is
// answered as the read saw it, with the status it had, and counted. The control runs the same two
// statements in a READ COMMITTED transaction, where the page sees the write the read did not: the
// issue comes back done from a search for triage issues, the answer the snapshot rules out.
func TestASearchOfThePresentReadsOneSnapshot(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	ctx := t.Context()
	server := &server{deps: deps}
	parameters := searchParameters{text: "sentineltoken", status: "triage", limit: searchDefaultLimit}
	answer := func(t *testing.T, tx pgx.Tx, key string) model.SearchResponse {
		t.Helper()
		read, err := readBM25(ctx, tx, parameters, time.Minute)
		if err != nil {
			t.Fatalf("read the bm25 candidates: %v", err)
		}
		if !slices.Contains(read.ids, key) {
			t.Fatalf("the read answered %v; want the issue %s", read.ids, key)
		}
		if _, err := database.Pool.Exec(ctx, "update issues set status = 'done' where key = $1", key); err != nil {
			t.Fatalf("change the issue's status on another connection: %v", err)
		}
		rows, err := tx.Query(ctx, parameters.kinds.statements().keyword, searchBM25StatementArguments(searchQueryArguments(parameters), read)...)
		if err != nil {
			t.Fatalf("run the page statement: %v", err)
		}
		defer rows.Close()
		body, err := scanSearchRows(rows, parameters.text, parameters.limit, parameters.offset, false)
		if err != nil {
			t.Fatalf("read the page: %v", err)
		}
		return body
	}

	snapshot := createInteractionIssue(t, handler, "RSNAP", "sentineltoken survey", "")
	drainSearchItems(t, ctx, database)
	tx, err := server.beginKeywordScan(ctx, time.Minute)
	if err != nil {
		t.Fatalf("begin the search's transaction: %v", err)
	}
	body := answer(t, tx, snapshot.Key)
	_ = tx.Rollback(context.Background())
	if len(body.Results) != 1 || body.Results[0].ID != snapshot.Key || body.Results[0].Owner.Status != "triage" || body.Total != 1 {
		t.Fatalf("the search's transaction answered %+v, total %d; want the issue %s as triage, as the read saw it, and counted", body.Results, body.Total, snapshot.Key)
	}

	committed := createInteractionIssue(t, handler, "RSNAPC", "sentineltoken census", "")
	drainSearchItems(t, ctx, database)
	control, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the control's transaction: %v", err)
	}
	body = answer(t, control, committed.Key)
	_ = control.Rollback(context.Background())
	if !slices.ContainsFunc(body.Results, func(result model.SearchResult) bool {
		return result.ID == committed.Key && result.Owner.Status == "done"
	}) {
		t.Fatalf("control: a READ COMMITTED transaction answered %+v; want the issue %s as done, the write the page sees and the read did not", body.Results, committed.Key)
	}
}

// drainSearchItems drains search_items_queue into search_items, a batch at a time until a batch
// comes back short, as a test server's search does before it reads (drainSearchItemsBeforeSearch):
// a statement a test runs on its own then reads every item written before it.
func drainSearchItems(t testing.TB, ctx context.Context, database *store.Store) {
	t.Helper()
	for {
		taken, err := database.DrainSearchItemsQueue(ctx)
		if err != nil {
			t.Fatalf("drain the search items queue: %v", err)
		}
		if taken < store.SearchItemsQueueBatch {
			return
		}
	}
}

// presentSearchArguments is the whole argument list a statement of the present for parameters
// binds: arguments, the statement's own (searchQueryArguments, or searchMeaningQueryArguments for
// a meaning statement), then the words, the conditions and the bm25 read's answer
// (searchBM25StatementArguments). The read runs once search_items_queue is drained
// (drainSearchItems), as bm25ReadAnswered runs it.
func presentSearchArguments(t testing.TB, ctx context.Context, database *store.Store, parameters searchParameters, arguments []any) []any {
	t.Helper()
	drainSearchItems(t, ctx, database)
	return bm25ReadAnswered(t, ctx, database, parameters, arguments)
}

// bm25ReadAnswered is arguments with the words, the conditions and the answer of the bm25 read
// of parameters after them (searchBM25StatementArguments). The read runs as readBM25 runs it, in a
// transaction of its own here, rolled back after it, over search_items as it stands: it drains
// nothing, so a measurement database is read and not written.
func bm25ReadAnswered(t testing.TB, ctx context.Context, database *store.Store, parameters searchParameters, arguments []any) []any {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the bm25 read's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	read, err := readBM25(ctx, tx, parameters, SearchStatementBound)
	if err != nil {
		t.Fatalf("run the bm25 read for %q: %v", parameters.text, err)
	}
	return searchBM25StatementArguments(arguments, read)
}

// presentKeywordArguments is presentSearchArguments for the keyword statement of the present.
func presentKeywordArguments(t testing.TB, ctx context.Context, database *store.Store, parameters searchParameters) []any {
	t.Helper()
	return presentSearchArguments(t, ctx, database, parameters, searchQueryArguments(parameters))
}

// presentMeaningArguments is presentSearchArguments for a meaning statement of the present, the
// query embedded to vector by the embedder identity names.
func presentMeaningArguments(t testing.TB, ctx context.Context, database *store.Store, parameters searchParameters, vector []float32, identity string) []any {
	t.Helper()
	return presentSearchArguments(t, ctx, database, parameters,
		searchMeaningQueryArguments(parameters, vector, identity))
}

// mainAt4975Arguments is what main's statements at 497581c7 (search_oracle_test.go) bind for the
// search this build binds arguments for (searchQueryArguments, or searchMeaningQueryArguments for
// a meaning statement): main's q opened with the broadened run's two values, its words and the
// words it excludes, before the four this build's opener binds, and both are empty for the query
// as typed, which is every search's first run. So main's list is this build's with two empty
// texts after the statement's own eight, or its eleven for a meaning statement.
func mainAt4975Arguments(arguments []any, meaning bool) []any {
	opener := 8
	if meaning {
		opener = 11
	}
	return slices.Concat(arguments[:opener], []any{"", ""}, arguments[opener:])
}

// requirePresentAnswer holds got, a statement of the present's answer for parameters, to want,
// main's answer at 497581c7 for the same search, as far as a search of the present still answers
// what main's did: it ranks by BM25 and reciprocal rank fusion where main
// weighed ts_rank_cd and the cosine onto one scale, so the order and the score of its rows are its
// own and are not compared, and it counts at most searchTotalCap matches. What is held:
//
//   - every hit got answers is of a kind the search asks for, and matches the query: the item's
//     search vector holds a lexeme of one of the words it ranks by, or, for a query of conditions
//     alone, meets the conditions, and meets every condition the query writes (readSearchEngine);
//   - the total is main's, where main's is within the cap, and the cap where main's is past it: the
//     same filters and kinds narrow the matches both count;
//   - where both answers end on this page, the page holds main's hits, as a set.
func requirePresentAnswer(t *testing.T, ctx context.Context, database *store.Store, parameters searchParameters, got, want statementAnswer) {
	t.Helper()
	for _, item := range got.items {
		kind, _, _ := strings.Cut(item, "/")
		at := slices.Index(searchIndexedKinds[:], kind)
		if at < 0 || parameters.kinds&(1<<at) != 0 {
			t.Errorf("the page holds %s, of a kind the search leaves out (kinds %d)", item, parameters.kinds)
		}
	}
	engine, err := readSearchEngine(ctx, database.Pool, parameters.text)
	if err != nil {
		t.Fatalf("read the query: %v", err)
	}
	var unmatched []string
	if err := database.Pool.QueryRow(ctx, `
		select coalesce(array_agg(x.item order by x.item), '{}')
		  from unnest($1::text[]) as x(item)
		 where not exists (
		       select from search_items s
		        where s.kind || '/' || s.id = x.item
		          and (numnode(plainto_tsquery('english', $2)) > 0 and s.search @@ `+searchBM25AnyWord("$2")+`
		               or numnode(plainto_tsquery('english', $2)) = 0 and $3 <> '')
		          and ($3 = '' or s.search @@ $3::tsquery))`,
		got.items, engine.ranked, engine.conditions).Scan(&unmatched); err != nil {
		t.Fatalf("read which hits of the page match the query: %v", err)
	}
	if len(unmatched) > 0 {
		t.Errorf("the page holds %v, which match no word of %q nor its conditions", unmatched, parameters.text)
	}
	switch {
	case want.total <= searchTotalCap && got.total != want.total:
		t.Errorf("total = %d, want main's %d: the same filters and kinds narrow the matches both count", got.total, want.total)
	case want.total > searchTotalCap && (got.total < searchTotalCap || got.total > want.total):
		t.Errorf("total = %d, want the cap of %d matches and at most main's %d", got.total, searchTotalCap, want.total)
	}
	end := int64(parameters.offset + parameters.limit)
	if got.reachable <= end && want.reachable <= end {
		gotItems, wantItems := slices.Sorted(slices.Values(got.items)), slices.Sorted(slices.Values(want.items))
		if !slices.Equal(gotItems, wantItems) {
			t.Errorf("the page holds %v, want main's hits %v: both answers end on it", gotItems, wantItems)
		}
	}
}

// bm25ReadOf is the bm25 read a search of parameters runs before its statement, as readBM25
// chooses it among the set's four forms.
func bm25ReadOf(parameters searchParameters) string {
	statements := parameters.kinds.statements()
	switch several, until := parameters.projectScope() == searchSeveralProjects, parameters.until != nil; {
	case several && until:
		return statements.bm25ReadSeveralUntil
	case several:
		return statements.bm25ReadSeveral
	case until:
		return statements.bm25ReadUntil
	}
	return statements.bm25Read
}

// bm25ReadPlan is the plan Postgres builds for the bm25 read of parameters (bm25ReadOf), sent as
// readBM25 sends it (explainBM25Read).
func bm25ReadPlan(t testing.TB, ctx context.Context, database *store.Store, parameters searchParameters, settings ...string) json.RawMessage {
	t.Helper()
	return explainBM25Read(t, ctx, database, "explain (format json) ", bm25ReadOf(parameters), parameters, settings...)
}

// explainBM25Read is the plan of read, the text of a bm25 read for parameters, under explain
// (`explain (format json) `, or with analyze and buffers), sent as readBM25 sends its read: under
// searchBM25ReadPlanSettings, which it rolls back after the read (searchBM25ReadPlanReset), and
// over pgx's simple protocol with its values written into its text (searchBM25ReadArguments), so
// the plan is the one a search's read takes. It is read under settings as well, set before the
// read's own, in a transaction of its own, after search_items_queue is drained (drainSearchItems).
func explainBM25Read(t testing.TB, ctx context.Context, database *store.Store, explain, read string, parameters searchParameters,
	settings ...string) json.RawMessage {
	t.Helper()
	drainSearchItems(t, ctx, database)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the bm25 read's plan transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	engine, err := readSearchEngine(ctx, tx, parameters.text)
	if err != nil {
		t.Fatalf("read %q: %v", parameters.text, err)
	}
	for _, setting := range append(slices.Clone(settings), searchBM25ReadPlanSettings) {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	var raw []byte
	if err := tx.QueryRow(ctx, explain+read, searchBM25ReadArguments(parameters, engine)...).Scan(&raw); err != nil {
		t.Fatalf("explain the bm25 read for %q: %v", parameters.text, err)
	}
	if _, err := tx.Exec(ctx, searchBM25ReadPlanReset); err != nil {
		t.Fatalf("%s: %v", searchBM25ReadPlanReset, err)
	}
	return explaintest.OnePlan(t, raw)
}

// searchItemsPlanNode is what the bm25 plan assertions read of one plan node: the relation it
// reads, the index it reads it through and under which condition, and the ordering an ordered
// index scan carries.
type searchItemsPlanNode struct {
	NodeType  string                `json:"Node Type"`
	Relation  string                `json:"Relation Name"`
	Index     string                `json:"Index Name"`
	IndexCond string                `json:"Index Cond"`
	OrderBy   string                `json:"Order By"`
	Plans     []searchItemsPlanNode `json:"Plans"`
}

// searchItemsReads is every node of plan that reads search_items, each with the index it reads
// it through: a scan of the table names its own index, and a bitmap heap scan the indexes its
// bitmap index scans read (empty for a scan that reads the table through none).
func searchItemsReads(t testing.TB, plan json.RawMessage) []searchItemsPlanNode {
	t.Helper()
	var root searchItemsPlanNode
	if err := json.Unmarshal(plan, &root); err != nil {
		t.Fatalf("decode the plan tree: %v", err)
	}
	var reads []searchItemsPlanNode
	var walk func(node searchItemsPlanNode)
	walk = func(node searchItemsPlanNode) {
		if node.Relation == "search_items" {
			read := node
			if node.NodeType == "Bitmap Heap Scan" {
				var indexes []string
				var bitmaps func(searchItemsPlanNode)
				bitmaps = func(below searchItemsPlanNode) {
					if below.NodeType == "Bitmap Index Scan" {
						indexes = append(indexes, below.Index)
					}
					for _, child := range below.Plans {
						bitmaps(child)
					}
				}
				bitmaps(node)
				read.Index = strings.Join(indexes, ", ")
				// A bitmap that holds only rows search_items_search answered is a read through it,
				// whatever other index it is ANDed with (the kinds' search_items_pkey). The heap
				// scan's bitmap is its one child of a bitmap node; the others are the subplans of
				// its filter.
				for _, child := range node.Plans {
					switch child.NodeType {
					case "Bitmap Index Scan", "BitmapAnd", "BitmapOr":
						if throughSearchItemsSearch(child) {
							read.Index = searchItemsSearchIndex
						}
					}
				}
			}
			reads = append(reads, read)
		}
		for _, child := range node.Plans {
			walk(child)
		}
	}
	walk(root)
	return reads
}

// throughSearchItemsSearch says whether a bitmap holds only rows searchItemsSearchIndex answered:
// a Bitmap Index Scan of it does, a BitmapAnd does where any of its inputs does, and a BitmapOr
// where every one of its inputs does.
func throughSearchItemsSearch(bitmap searchItemsPlanNode) bool {
	switch bitmap.NodeType {
	case "Bitmap Index Scan":
		return bitmap.Index == searchItemsSearchIndex
	case "BitmapAnd":
		return slices.ContainsFunc(bitmap.Plans, throughSearchItemsSearch)
	case "BitmapOr":
		return len(bitmap.Plans) > 0 && !slices.ContainsFunc(bitmap.Plans, func(input searchItemsPlanNode) bool {
			return !throughSearchItemsSearch(input)
		})
	}
	return false
}

// requireBM25ReadThroughItsIndexes holds the plan of a bm25 read of a query with words
// (bm25ReadPlan) to the reads of search_items that rank by BM25, one for each kind and list the
// read takes (searchBM25ReadSQL): for each kind of kinds, the candidate kinds the search reads, an
// index scan of that kind's index for the body list and, for a kind with a name, one of that kind's
// name index for the title list, each carrying the ordering it answers its matches in, which is the
// ranked top-k scan the read is a statement of its own for, and no other read of the table: the
// newest items a query of conditions alone reads are no read of a query with words, and the
// indexes over every kind lend their statistics to the read's order and are scanned by none.
func requireBM25ReadThroughItsIndexes(t testing.TB, name string, plan json.RawMessage, kinds searchKinds) {
	t.Helper()
	var want []string
	for index, kind := range searchIndexedKinds {
		if kinds&(1<<index) != 0 {
			continue
		}
		want = append(want, searchBM25KindIndex(kind))
		if searchBM25Named(kind) {
			want = append(want, searchBM25KindNameIndex(kind))
		}
	}
	slices.Sort(want)
	reads := searchItemsReads(t, plan)
	var got []string
	for _, read := range reads {
		got = append(got, read.Index)
		if read.NodeType != "Index Scan" || !strings.Contains(read.OrderBy, "<@>") {
			t.Errorf("%s's bm25 read reads search_items by a %s of %q ordered by %q, want an Index Scan ordered by its BM25 score:\n%s",
				name, read.NodeType, read.Index, read.OrderBy, explaintest.Outline(t, plan))
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("%s's bm25 read reads search_items through %q, want %q, one ordered scan for each list:\n%s",
			name, got, want, explaintest.Outline(t, plan))
	}
}

// requireSearchItemsReadThroughTheCount holds the plan of a statement of the present to reading
// search_items through search_items_search, which is the capped count's index
// (searchBM25Totals), and through search_items_pkey by a hit's kind and id alone besides: the
// statement takes its keyword candidates from the bm25 read's answer, so no other read of the table
// belongs in it. The keyed read is the count's test of each fused hit the words do not match (an
// issue named by key alone, a meaning hit), and in a meaning statement the test of a meaning
// candidate against the query's conditions (searchBM25MeaningPage), one row each. It answers how
// many reads of the table the plan holds.
func requireSearchItemsReadThroughTheCount(t testing.TB, name string, plan json.RawMessage) int {
	t.Helper()
	reads := searchItemsReads(t, plan)
	for _, read := range reads {
		keyed := read.Index == "search_items_pkey" &&
			(read.NodeType == "Index Scan" || read.NodeType == "Index Only Scan") &&
			strings.Contains(read.IndexCond, "kind =") && strings.Contains(read.IndexCond, "id =")
		if read.Index != searchItemsSearchIndex && !keyed {
			t.Errorf("%s reads search_items by a %s of %q under %q, want it read through %s, the count's index, "+
				"or through search_items_pkey by a hit's kind and id:\n%s",
				name, read.NodeType, read.Index, read.IndexCond, searchItemsSearchIndex, explaintest.Outline(t, plan))
		}
	}
	return len(reads)
}

// searchItemsSearchIndex is the GIN index over search_items.search that the capped count reads
// (store's searchIndexes).
const searchItemsSearchIndex = "search_items_search"

// requirePresentSearchReads holds a search of the present for parameters to its reads of
// search_items: its bm25 read, explained under settings, to an ordered scan of each bm25 index it
// ranks by (requireBM25ReadThroughItsIndexes), and plan, its statement's, to reading the table
// through the count and keyed lookups alone (requireSearchItemsReadThroughTheCount). name says
// which search the plans are of, in a failure.
func requirePresentSearchReads(t testing.TB, ctx context.Context, database *store.Store, name string, parameters searchParameters,
	plan json.RawMessage, settings ...string) {
	t.Helper()
	requireBM25ReadThroughItsIndexes(t, name, bm25ReadPlan(t, ctx, database, parameters, settings...),
		parameters.kinds.candidateKinds()) // searchNoKind reads every kind's candidates
	if requireSearchItemsReadThroughTheCount(t, name, plan) == 0 {
		t.Errorf("%s reads search_items nowhere, so its count reads no match:\n%s", name, explaintest.Outline(t, plan))
	}
}
