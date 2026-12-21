package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// Both the ranked read and its count must use the conversation file's owner,
// including for asks, rather than treating a null project as public.
func TestBM25CountsOnlyConversationFilesTheViewerMayRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newBrokerTokenRigOn(t, testServerOptions{})
	createInteractionIssue(t, rig.handler, "HOME", "Home notes", "")
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	comment := seedConversationFileComment(t, rig.database)
	var ask string
	if err := rig.database.Pool.QueryRow(ctx, `
		insert into asks (artifact_id, author, question)
		select id, '{"kind":"user","id":"alice"}', 'Zebraquill question here.'
		from artifacts where session_id = $1 returning id::text`, conversationSession).Scan(&ask); err != nil {
		t.Fatal(err)
	}
	accessWrite(t, rig.database, "make HOME private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(ctx, tx, rig.deps.Events, "HOME", model.ProjectPrivate, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	caller := newBrokerCaller(t)
	const token = "bm25-owner-session-token"
	credential := liveNamedToken(caller.jkt)
	credential.Person, credential.Session = "alice", conversationSession
	rig.broker.Says(token, credential)
	target := "/api/v1/search?q=zebraquill&keywords_only=true"
	for _, tc := range []struct {
		name string
		want int
	}{
		{"session", 2},
		{"bob", 0},
	} {
		var response *httptest.ResponseRecorder
		if tc.name == "session" {
			response = httptest.NewRecorder()
			rig.handler.ServeHTTP(response, caller.presenting(t, http.MethodGet, target, token, nil))
		} else {
			response = dispatchRequest(t, rig.handler, http.MethodGet, target, nil, tc.name)
		}
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status %d: %s", tc.name, response.Code, response.Body.String())
		}
		got := decodeBody[displaymodel.SearchResponse](t, response)
		if got.Total != tc.want || len(got.Results) != tc.want {
			t.Errorf("%s: total %d, results %+v; want %d", tc.name, got.Total, got.Results, tc.want)
		}
		if tc.want != 0 {
			for _, id := range []string{comment, ask} {
				if !slices.ContainsFunc(got.Results, func(result displaymodel.SearchResult) bool { return result.ID == id }) {
					t.Errorf("%s: missing owned item %s from %+v", tc.name, id, got.Results)
				}
			}
		}
	}
}

// A stale search_items project label must not expose or count the private
// owner, even before the worker updates the indexed row.
func TestBM25UsesCurrentOwnerWhenIndexedProjectIsStale(t *testing.T) {
	t.Parallel()
	f := seedProjectAccess(t, true)
	target := "/api/v1/search?q=" + url.QueryEscape(projectAccessWord) + "&keywords_only=true"
	before := f.search(t, target, "bob")
	owner := f.search(t, target, "alice")
	if owner.total <= before.total {
		t.Fatalf("positive control: owner total %d, bob total %d", owner.total, before.total)
	}
	tag, err := f.database.Pool.Exec(context.Background(),
		`update search_items set project_key = 'OPEN' where project_key = 'VAULT'`)
	if err != nil || tag.RowsAffected() == 0 {
		t.Fatalf("make VAULT labels stale: updated %d rows, error %v", tag.RowsAffected(), err)
	}
	after := f.search(t, target, "bob")
	if after.total != before.total || after.reachable != before.reachable || !slices.Equal(after.hits, before.hits) {
		t.Errorf("stale labels changed bob's answer: before %+v, after %+v", before, after)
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
		if at := slices.IndexFunc(body.Results, func(r displaymodel.SearchResult) bool { return r.Kind == "ask" && r.ID == ask }); at >= 0 {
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
// query as search gives it (searchWebsearchText), which a 500 answered before
// (searchQueryTooComplex): for each spelling and each count of dashes from 28 to 34, the route
// answers 200 where websearch_to_tsquery reads the query and 400 where it refuses it, and both
// happen in every spelling. An OR in capitals is an operator on that stack too.
func TestSearchRefusesAQueryPostgresCannotParse(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	spellings := []func(dashes string) string{
		func(d string) string { return "x OR y z " + d + "w" },
		func(d string) string { return d + "w" },
		func(d string) string { return "x OR " + d + `"w v"` },
	}
	for _, spelling := range spellings {
		accepted, refused := 0, 0
		for n := 28; n <= 34; n++ {
			q := spelling(strings.Repeat("-", n))
			_, parseErr := database.Pool.Exec(t.Context(), "select websearch_to_tsquery('english', "+searchWebsearchText+")", q)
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
// zymurgy's, starts that near the page's end (lengths of 980 to 1,080 letters do). The search names
// its author, so it reads narrow (searchBM25PathFor) and reads the comment index that was spilled; a
// search of every project with no filter reads wide, through searchBM25Index, which the spill does
// not touch. Under the server's own setting the search for zymurgy answers the comment after the
// spill as before it. The control spills in a transaction that turns the compression on: the same
// search answers 500 and the bm25 read itself fails with XX000, so the fixture reaches the bug, and
// a test server that compresses fails the first case.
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
			query := url.Values{"q": {"zymurgy"}, "kind": {"comment"}, "author": {"alice"}, "keywords_only": {"true"}}.Encode()
			answered := func(when string) *httptest.ResponseRecorder {
				response := searchRequestOn(t, handler, "/api/v1/search/results", query)
				if response.Code == http.StatusOK {
					var body displaymodel.SearchResponse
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
			if s := store.ReadSQLState(err); !s.Is(pgerrcode.InternalError) || !strings.Contains(s.PgError().Message, "Invalid logical page") {
				t.Fatalf("the bm25 read after a compressed spill failed with %v; want %s Invalid logical page", err, pgerrcode.InternalError)
			}
		})
	}
}

// A bare number names the issue of that number in the project searched, and that issue is a hit
// whether or not its own text holds the number as a word: its vector holds the key whole
// ('rcond-1'), not the number. The answer's total counts it, as every hit the page holds is counted
// (searchBM25Totals), for a keyword search and a meaning search alike. A total that counted the
// vector's matches alone answered total 0 beside the one hit. The server has an embedder: without
// one, the search that does not ask for keywords only falls back to the keyword statement and the
// test would not reach the meaning statement, so it requires that answer not to be marked degraded.
func TestSearchCountsAnIssueTheQueryNamesByKeyAlone(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{embedder: &fakeEmbedder{}})
	issue := createInteractionIssue(t, handler, "RCOND", "Condition survey", "Readings of the old pump house.")
	number := strings.TrimPrefix(issue.Key, "RCOND-")
	for _, mode := range []string{"true", "false"} {
		body := searchResponse(t, handler, url.Values{"q": {number}, "project": {"RCOND"}, "keywords_only": {mode}}.Encode())
		found := slices.ContainsFunc(body.Results, func(result displaymodel.SearchResult) bool { return result.ID == issue.Key })
		if !found || body.Total < len(body.Results) || body.Total < 1 {
			t.Fatalf("keywords_only=%s: q=%s answered %d results (the issue %s among them: %t), total %d, reachable %d; want the issue, and a total that counts every result",
				mode, number, len(body.Results), issue.Key, found, body.Total, body.Reachable)
		}
		if body.Degraded != "" {
			t.Fatalf("keywords_only=%s: q=%s answered degraded %q; want the %s statement, not its fallback", mode, number, body.Degraded,
				map[string]string{"true": "keyword", "false": "meaning"}[mode])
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
	answers := map[string]displaymodel.SearchResponse{}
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
		{`"sad cat" OR "fat rat"`, `sad cat fat rat`, `'sad' <-> 'cat' | 'fat' <-> 'rat'`, []string{"phrase", "or"}},
		// Only OR in capitals is the operator (searchWebsearchText). An or in any other case is a
		// word, which the english configuration drops as a stop word, so the query beside it reads
		// as it would without it: plain words, or the phrases side by side that it requires.
		{`"sad cat" or "fat rat"`, `sad cat fat rat`, `'sad' <-> 'cat' & 'fat' <-> 'rat'`, []string{"phrase"}},
		{`in a day or two`, `in a day or two`, ``, []string{}},
		// Paragraph-length prompts whose prose or, read as OR, made a condition of 35 to 63 nodes no
		// row met, so the narrow read walked each kind's ordered scan to the statement bound: plain words.
		{`check the deploy logs or something`, `check the deploy logs or something`, ``, []string{}},
		{`ask Parth or other GCP folks`, `ask Parth or other GCP folks`, ``, []string{}},
		{`The rollout failed again, so check the deploy logs or something and ask Parth or other GCP folks whether the quota moves in a day or two`,
			`The rollout failed again, so check the deploy logs or something and ask Parth or other GCP folks whether the quota moves in a day or two`, ``, []string{}},
		{`alpha OR beta`, `alpha beta`, `'alpha' | 'beta'`, []string{"or"}},
		{`alpha Or beta`, `alpha Or beta`, ``, []string{}},
		{`alpha oR beta`, `alpha oR beta`, ``, []string{}},
		{`alpha (or) beta`, `alpha (or) beta`, ``, []string{}},
		{`alpha or, beta`, `alpha or, beta`, ``, []string{}},
		{`alpha or -beta`, `alpha`, `'alpha' & !'beta'`, []string{"exclude"}},
		{`alpha or OR beta`, `alpha beta`, `'alpha' | 'beta'`, []string{"or"}},
		// Inside double quotes an or is the phrase's own word, as it always was.
		{`"x or y"`, `x y`, `'x' <2> 'y'`, []string{"phrase"}},
		{`-or`, `-or`, ``, []string{}},
		{`or`, `or`, ``, []string{}},
		// An or inside a word is no or of the query's: a URL or path that holds /or/ stays whole,
		// one plain word, and the or after it is a word too.
		{`example.com/or/x or y`, `example.com/or/x or y`, ``, []string{}},
		// A word that begins with or and goes on past a mark that is not a letter, a digit, a dash
		// or an underscore is one word too: the rewrite quotes the whole word, not its or, so a
		// path, an address or a host that begins with or reads as Postgres reads it unquoted.
		{`or/x or y`, `or/x or y`, ``, []string{}},
		{`or/x foo`, `or/x foo`, ``, []string{}},
		{`or@theorem.dev`, `or@theorem.dev`, ``, []string{}},
		{`or.example.com`, `or.example.com`, ``, []string{}},
		{`foo OR or.example.com`, `foo or.example.com`, `'foo' | 'or.example.com'`, []string{"or"}},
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
		{`search.go OR bm25`, `search.go bm25`, `'search.go' | 'bm25'`, []string{"or"}},
		{`search.go or bm25`, `search.go or bm25`, ``, []string{}},
		// A full-width space, which a Japanese input method types, is inside a word to
		// websearch_to_tsquery, as an em space is: a plain word, not a phrase.
		{"日本語\u3000テスト", "日本語\u3000テスト", ``, []string{}},
		{"alpha\u2003beta", "alpha\u2003beta", ``, []string{}},
		// websearch_to_tsquery splits a word at its marks ( ) ! & | <, and reads the parts as words
		// side by side, where phraseto_tsquery reads them as a phrase: a word that holds one is a
		// plain word, as `v72(b)` in a rule's name or a call such as `f(x)`. Each mark has a row.
		{`rule v72(b) frozen object keeps address and bytes`, `rule v72(b) frozen object keeps address and bytes`, ``, []string{}},
		{`f(x)`, `f(x)`, ``, []string{}},
		{`foo.bar(baz)`, `foo.bar(baz)`, ``, []string{}},
		{`x!y`, `x!y`, ``, []string{}},
		{`x&y`, `x&y`, ``, []string{}},
		{`x|y`, `x|y`, ``, []string{}},
		{`x<y`, `x<y`, ``, []string{}},
		{`<div>`, `<div>`, ``, []string{}},
		// Controls: a mark Postgres does not split a word at stays inside the word, which both read
		// as a phrase of its parts, so the word is plain without any split.
		{`a/b`, `a/b`, ``, []string{}},
		{`x[1]`, `x[1]`, ``, []string{}},
		// An exclusion or an OR next to such a mark is still Postgres's operator.
		{`f(-x)`, `f`, `'f' & !'x'`, []string{"exclude"}},
		{`x(OR)y`, `x y`, `'x' | 'y'`, []string{"or"}},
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
// the comment its own websearch_to_tsquery matches, and keeps out each comment that tsquery does
// not match: one that holds a word or a phrase the query excludes, or that holds only part of a
// quoted phrase. Each refused comment holds a word the query ranks by, so the bm25 read takes it as
// a candidate, which the test checks first by a search of those words alone: only the query's
// conditions keep it out. A refused comment that holds none of those words is kept out whatever
// the conditions do.
func TestSearchFindsWhatAQuerysOperatorsAdmit(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "ROPS", "Operator survey", "")
	comments := map[string]string{}
	for _, body := range []string{"signal lost overnight", "signal segmentation fault report", "the fat rat sleeps", "spec review notes", "how to deploy the relay", "the university archive", "the agreed university spec", "the agreed archive plan", "the release is cut", "the beta release slipped", "the database restarted", "the node.js runtime", "pin 1.5.1 everywhere", "edit search.go first", "search_items fill finished", "the search ran", "a well-known fact", "well enough"} {
		comments[body] = searchComment(t, handler, issue.Key, "alice", body)
	}
	cases := []struct {
		q       string
		want    []string
		refused []string
	}{
		{`signal -"segmentation fault"`, []string{"signal lost overnight"}, []string{"signal segmentation fault report"}},
		{`"sad cat" OR "fat rat"`, []string{"the fat rat sleeps"}, nil},
		{`spec -the`, []string{"spec review notes"}, nil},
		{`"how to" deploy`, []string{"how to deploy the relay"}, nil},
		{`university -spec`, []string{"the university archive"}, []string{"the agreed university spec"}},
		{`agreed -archive`, []string{"the agreed university spec"}, []string{"the agreed archive plan"}},
		{`release -beta`, []string{"the release is cut"}, []string{"the beta release slipped"}},
		{`database OR postgres`, []string{"the database restarted"}, nil},
		{`node.js OR deno`, []string{"the node.js runtime"}, nil},
		{`1.5.1 OR ferry`, []string{"pin 1.5.1 everywhere"}, nil},
		{`search.go OR bm25`, []string{"edit search.go first"}, nil},
		// Quoted, a compound word is the phrase Postgres reads it as, not a plain word whose parts
		// any item may hold.
		{`"search_items"`, []string{"search_items fill finished"}, []string{"the search ran"}},
		{`"well-known"`, []string{"a well-known fact"}, []string{"well enough"}},
	}
	matches := func(q, body string) bool {
		t.Helper()
		var matches bool
		if err := database.Pool.QueryRow(t.Context(), "select search @@ websearch_to_tsquery('english', $2) from comments where id = $1::uuid", comments[body], q).Scan(&matches); err != nil {
			t.Fatal(err)
		}
		return matches
	}
	answered := func(q string) []string {
		t.Helper()
		answer := searchResponse(t, handler, url.Values{"q": {q}, "kind": {"comment"}, "keywords_only": {"true"}}.Encode())
		ids := make([]string, 0, len(answer.Results))
		for _, result := range answer.Results {
			ids = append(ids, result.ID)
		}
		return ids
	}
	for _, c := range cases {
		for _, body := range c.want {
			if !matches(c.q, body) {
				t.Fatalf("websearch_to_tsquery(%q) does not match %q, so the case decides nothing", c.q, body)
			}
		}
		if len(c.refused) > 0 {
			engine, err := readSearchEngine(t.Context(), database.Pool, c.q)
			if err != nil {
				t.Fatalf("read %q: %v", c.q, err)
			}
			candidates := answered(engine.ranked)
			for _, body := range c.refused {
				if matches(c.q, body) {
					t.Fatalf("websearch_to_tsquery(%q) matches %q, so its refusal decides nothing", c.q, body)
				}
				if !slices.Contains(candidates, comments[body]) {
					t.Fatalf("q=%q, the words %q ranks by, answered %v without the comment %q, so no condition of that query is what keeps it out",
						engine.ranked, c.q, candidates, body)
				}
			}
		}
		ids := answered(c.q)
		for _, body := range c.want {
			if !slices.Contains(ids, comments[body]) {
				t.Errorf("q=%q answered %v; want the comment %q, which the query's own tsquery matches", c.q, ids, body)
			}
		}
		for _, body := range c.refused {
			if slices.Contains(ids, comments[body]) {
				t.Errorf("q=%q answered the comment %q, which the query's own tsquery does not match", c.q, body)
			}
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

// Only OR in capitals is an operator (searchWebsearchText): an or in any other case is a word, as
// in a sentence. websearch_to_tsquery reads an or in any case between two words as OR, so
// `lantern or harbor ferry` asked for lantern, or harbor and ferry together, which the comment
// that holds harbor alone does not hold; read as plain words it holds one of them, and the answer
// names no operator. `lantern OR harbor ferry` keeps that reading. A query of or alone, or of
// -or, holds no lexeme, so it answers no hit. A word that begins with or - an address, a host or
// a path - is a word of its own, so a search of it finds the comment that holds it.
func TestSearchReadsALowercaseOrAsAWord(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "RPLAINOR", "Plain or survey", "")
	harbor := searchComment(t, handler, issue.Key, "alice", "the harbor froze")
	lantern := searchComment(t, handler, issue.Key, "alice", "the lantern lit")
	address := searchComment(t, handler, issue.Key, "alice", "write to or@theorem.dev")
	path := searchComment(t, handler, issue.Key, "alice", "lives at or/x")
	host := searchComment(t, handler, issue.Key, "alice", "or.example.com is down")
	for _, c := range []struct {
		q         string
		operators []string
		found     []string
		missing   []string
	}{
		{"lantern or harbor ferry", []string{}, []string{lantern, harbor}, nil},
		{"lantern Or harbor ferry", []string{}, []string{lantern, harbor}, nil},
		{"lantern OR harbor ferry", []string{"or"}, []string{lantern}, []string{harbor}},
		{"the harbor froze in a day or two", []string{}, []string{harbor}, nil},
		{"or", []string{}, nil, []string{lantern, harbor}},
		{"-or", []string{}, nil, []string{lantern, harbor}},
		{"or@theorem.dev", []string{}, []string{address}, nil},
		{"or/x", []string{}, []string{path}, nil},
		{"or.example.com", []string{}, []string{host}, nil},
		{"lantern OR or.example.com", []string{"or"}, []string{lantern, host}, []string{harbor}},
	} {
		body := searchResponse(t, handler, url.Values{"q": {c.q}, "kind": {"comment"}, "keywords_only": {"true"}}.Encode())
		if !slices.Equal(body.Query.Operators, c.operators) {
			t.Errorf("q=%q names the operators %q; want %q", c.q, body.Query.Operators, c.operators)
		}
		for _, id := range c.found {
			if searchResultOf(body, "comment", id) == nil {
				t.Errorf("q=%q answered %+v; want the comment %s", c.q, body.Results, id)
			}
		}
		for _, id := range c.missing {
			if searchResultOf(body, "comment", id) != nil {
				t.Errorf("q=%q answered the comment %s; want it left out", c.q, id)
			}
		}
	}
}

// At a past time a lowercase or is a word too. The keyword legs at a cut read the query's tsquery
// (searchQOpenerIn), which there requires each plain word, so `lantern or harbor` finds the
// comment that held both words at the cut and not the one that held lantern alone; read as OR, it
// found both. A query of or alone holds no word, so it answers no hit: runSearch's no-word check
// at a cut (nodesSQL) finds none. That check answers alike with or without the rewrite, since an
// or gives no lexeme either way, so the test reads the check's statement itself, which must read
// the query as search gives it to Postgres (searchWebsearchText): a merge that took the raw text
// back into it would read an or as OR there alone.
func TestASearchAtACutReadsALowercaseOrAsAWord(t *testing.T) {
	t.Parallel()
	counter := &roundTrips{}
	w := newSearchAtCutWorldWith(t, testServerOptions{tracer: counter}, "CUTOR", "Plain or at a cut", "The keeper's list.")
	both := w.comment(t, "The lantern by the harbor wall.")
	alone := w.comment(t, "The lantern on the hill.")
	cut := w.cut(t)
	w.fill(t, cut)

	answer := w.searchAt(t, keywords("lantern or harbor"), cut)
	if answer.hit("comment", both) == nil {
		t.Errorf("at the cut, q=%q answered %+v; want the comment %s, which held both words", "lantern or harbor", answer.Results, both)
	}
	if answer.hit("comment", alone) != nil {
		t.Errorf("at the cut, q=%q answered the comment %s, which held lantern alone; want it left out", "lantern or harbor", alone)
	}

	counter.take()
	response := countedGet(t, w.handler, withAsOf(t, "/api/v1/search/results?"+keywords("or").Encode(), cut))
	if response.Code != http.StatusOK {
		t.Fatalf("at the cut, q=or: status=%d body=%s", response.Code, response.Body.String())
	}
	if body := decodeBody[displaymodel.SearchResponse](t, response); len(body.Results) != 0 || body.Total != 0 {
		t.Errorf("at the cut, q=or answered %d results and total %d; want none, as a query of no word", len(body.Results), body.Total)
	}
	want := "select numnode(websearch_to_tsquery('english', " + searchWebsearchText + "))"
	checks := 0
	for _, statement := range counter.take() {
		if !strings.HasPrefix(strings.TrimSpace(statement), "select numnode(") {
			continue
		}
		checks++
		if !strings.HasPrefix(statement, want) {
			t.Errorf("at the cut, q=or's no-word check sent %q; want it to begin %q", statement, want)
		}
	}
	if checks != 1 {
		t.Fatalf("at the cut, q=or sent %d no-word checks; want 1", checks)
	}
}

// An issue stands above a matching document of its own (searchBM25Fused):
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
		place := func(match func(displaymodel.SearchResult) bool) int { return slices.IndexFunc(body.Results, match) }
		issuePlace := place(func(r displaymodel.SearchResult) bool { return r.Kind == "issue" && r.ID == issue.Key })
		documentPlace := place(func(r displaymodel.SearchResult) bool { return r.Kind == "document" && r.Owner.Key == issue.Key })
		commentPlace := place(func(r displaymodel.SearchResult) bool { return r.Kind == "comment" && r.ID == comment })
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

// The bm25 read, the capped count and the statement that ranks the page from their answers read
// one snapshot (beginSearchScan's REPEATABLE READ): an issue whose status a write changes after the
// count is answered as the read saw it, with the status it had, and counted. The control runs the
// same statements in a READ COMMITTED transaction, where the page sees the write the read did not:
// the issue comes back done from a search for triage issues, the answer the snapshot rules out.
func TestASearchOfThePresentReadsOneSnapshot(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	ctx := t.Context()
	server := &server{deps: deps}
	parameters := searchParameters{text: "sentineltoken", status: "triage", limit: searchDefaultLimit, viewer: everyProjectViewer}
	answer := func(t *testing.T, tx pgx.Tx, key string) displaymodel.SearchResponse {
		t.Helper()
		read, err := readBM25(ctx, tx, parameters, time.Minute)
		if err != nil {
			t.Fatalf("read the bm25 candidates: %v", err)
		}
		if !slices.Contains(read.ids, key) {
			t.Fatalf("the read answered %v; want the issue %s", read.ids, key)
		}
		if read, err = countBM25(ctx, tx, parameters, read); err != nil {
			t.Fatalf("run the capped count: %v", err)
		}
		if _, err := database.Pool.Exec(ctx, "update issues set status = 'done' where key = $1", key); err != nil {
			t.Fatalf("change the issue's status on another connection: %v", err)
		}
		rows, err := tx.Query(ctx, parameters.kinds.statements().keyword, searchBM25StatementArguments(searchQueryArguments(ctx, parameters), read)...)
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
	tx, err := server.beginKeywordRead(ctx, searchParameters{limit: searchDefaultLimit, viewer: everyProjectViewer}, time.Minute)
	if err != nil {
		t.Fatalf("begin the search's transaction: %v", err)
	}
	// Rolled back however the test ends: a transaction a failed check leaves open holds its
	// connection, and the pool's close waits for it until the binary's deadline.
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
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
	defer func() { _ = control.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := control.Exec(ctx, searchBM25ReadPlanSettings); err != nil {
		t.Fatalf("set the control's BM25 plan settings: %v", err)
	}
	body = answer(t, control, committed.Key)
	_ = control.Rollback(context.Background())
	if !slices.ContainsFunc(body.Results, func(result displaymodel.SearchResult) bool {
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

// drainThenAnalyze drains search_items_queue (drainSearchItems) and then runs analyze, the
// statement `analyze` or `vacuum analyze`, for a fixture whose plan checks read the planner's
// statistics. A fixture analyzes so that every plan is priced on its own rows, and search_items
// takes its rows only from that queue, which no worker drains on a test server. Autovacuum is off
// on search_items in each clone of storetest.Open's template and of its Filled and Built copies
// (storetest's searchItemsStatistics), and in such a clone the last analyze is the statistics every
// later plan reads: an analyze before the drain leaves search_items priced as the table it was
// before the fixture's writes, for the rest of the test.
func drainThenAnalyze(t testing.TB, ctx context.Context, database *store.Store, analyze string) {
	t.Helper()
	drainSearchItems(t, ctx, database)
	if _, err := database.Pool.Exec(ctx, analyze); err != nil {
		t.Fatalf("%s the fixture: %v", analyze, err)
	}
}

// presentSearchArguments is the whole argument list a statement of the present for parameters
// binds: arguments, the statement's own (searchQueryArguments, or searchMeaningQueryArguments for
// a meaning statement), then the words, the conditions, the bm25 read's answer and the capped
// count's (searchBM25StatementArguments). The read runs once search_items_queue is drained
// (drainSearchItems), as bm25ReadAnswered runs it.
func presentSearchArguments(t testing.TB, ctx context.Context, database *store.Store, parameters searchParameters, arguments []any) []any {
	t.Helper()
	drainSearchItems(t, ctx, database)
	return bm25ReadAnswered(t, ctx, database, parameters, arguments)
}

// bm25ReadAnswered is arguments with the words, the conditions, the answer of the bm25 read of
// parameters and the capped count's after them (searchBM25StatementArguments). The read and the
// count run as readBM25 and countBM25 run them, in a transaction of its own here, rolled back
// after them, over search_items as it stands: it drains nothing, so a measurement database is read
// and not written.
func bm25ReadAnswered(t testing.TB, ctx context.Context, database *store.Store, parameters searchParameters, arguments []any) []any {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the bm25 read's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	read, err := readBM25ForTest(ctx, tx, parameters, SearchStatementBound)
	if err != nil {
		t.Fatalf("run the bm25 read for %q: %v", parameters.text, err)
	}
	if read, err = countBM25(ctx, tx, parameters, read); err != nil {
		t.Fatalf("run the capped count for %q: %v", parameters.text, err)
	}
	return searchBM25StatementArguments(arguments, read)
}

// presentKeywordArguments is presentSearchArguments for the keyword statement of the present.
func presentKeywordArguments(t testing.TB, ctx context.Context, database *store.Store, parameters searchParameters) []any {
	t.Helper()
	return presentSearchArguments(t, ctx, database, parameters, searchQueryArguments(ctx, parameters))
}

// presentMeaningArguments is presentSearchArguments for a meaning statement of the present, the
// query embedded to vector by the embedder identity names.
func presentMeaningArguments(t testing.TB, ctx context.Context, database *store.Store, parameters searchParameters, vector []float32, identity string) []any {
	t.Helper()
	return presentSearchArguments(t, ctx, database, parameters,
		searchMeaningQueryArguments(ctx, parameters, vector, identity))
}

// mainAt4975Arguments is what main's statements at 497581c7 (search_oracle_test.go) bind for the
// search this build binds arguments for (searchQueryArguments, or searchMeaningQueryArguments for
// a meaning statement): main's q opened with the broadened run's two values, its words and the
// words it excludes, before the four this build's opener binds, and both are empty for the query
// as typed, which is every search's first run. Main's list has two empty texts
// after the statement's own eight, or its eleven for a meaning statement, and
// predates the viewer and the two snippet-origin arguments at the end.
func mainAt4975Arguments(arguments []any, meaning bool) []any {
	arguments = searchArgumentsWithoutOrigins(arguments)
	opener := 8
	if meaning {
		opener = 11
	}
	return slices.Concat(arguments[:opener], []any{"", ""}, arguments[opener:len(arguments)-1])
}

// requirePresentAnswer holds got, a statement of the present's answer for parameters, to want,
// main's answer at 497581c7 for the same search, as far as a search of the present still answers
// what main's did: it ranks by BM25 and reciprocal rank fusion where main
// weighed ts_rank_cd and the cosine onto one scale, so the order and the score of its rows are its
// own and are not compared, and it counts at most searchTotalCap matches. added is the issues RE9
// adds above their own documents in got's whole reachable set (re9AddedIssues). What is held:
//
//   - every hit got answers is of a kind the search asks for, and matches the query, and no item
//     repeats: the item's search vector holds a lexeme of one of the words it ranks by, or, for a
//     query of conditions alone, meets the conditions, and meets every condition the query writes
//     (readSearchEngine). An issue RE9 adds above its own document
//     (dispatch://INFRA-5540/spec#b-re9-placement) is the one exception, since it is added for its
//     document's match and not its own;
//   - the total is main's within the cap, and the cap where main's is past it: RE9 adds no item to
//     the count, only to reachable (searchBM25Totals), so an added issue counts in reachable as an
//     issue named by key does, and total keeps its meaning;
//   - reachable is main's plus the issues RE9 adds, where reachableComparable says it is main's to
//     compare (the keyword statement); a meaning statement of the present finds fewer by its
//     own-window legs than main's full arms, so its reachable is its own, as before RE9;
//   - where both answers end on this page, the page less the issues RE9 adds holds main's hits, as
//     a set, and each added issue on the page sits directly above one of its own documents, unless
//     that document is the first row of the next page.
func requirePresentAnswer(t *testing.T, ctx context.Context, database *store.Store, parameters searchParameters, got, want statementAnswer, added []string, reachableComparable bool) {
	t.Helper()
	for _, item := range got.items {
		kind, _, _ := strings.Cut(item, "/")
		at := slices.Index(searchIndexedKinds[:], kind)
		if at < 0 || parameters.kinds&(1<<at) != 0 {
			t.Errorf("the page holds %s, of a kind the search leaves out (kinds %d)", item, parameters.kinds)
		}
	}
	requireNoItemTwice(t, "the page", got.items)
	engine, err := readSearchEngine(ctx, database.Pool, parameters.text)
	if err != nil {
		t.Fatalf("read the query: %v", err)
	}
	// added binds as an array, never NULL: `<> all(NULL)` holds for no item, and would leave every
	// unmatched hit of a search that adds none unreported.
	added = append([]string{}, added...)
	isAdded := make(map[string]bool, len(added))
	for _, item := range added {
		isAdded[item] = true
	}
	var unmatched []string
	if err := database.Pool.QueryRow(ctx, `
		with items as (select unnest($1::text[]) as item)
		select coalesce(array_agg(i.item order by i.item), '{}')
		  from items i
		 where i.item <> all($4::text[])
		   and not exists (
		       select from search_items s
		        where s.kind || '/' || s.id = i.item
		          and `+searchPresentMatches("s", "$2", "$3")+`)`,
		got.items, engine.ranked, engine.conditions, added).Scan(&unmatched); err != nil {
		t.Fatalf("read which hits of the page match the query: %v", err)
	}
	if len(unmatched) > 0 {
		t.Errorf("the page holds %v, which match no word of %q nor its conditions and are no issue RE9 adds", unmatched, parameters.text)
	}
	switch {
	case want.total <= searchTotalCap && got.total != want.total:
		t.Errorf("total = %d, want main's %d: RE9 adds no item to the count, only to reachable", got.total, want.total)
	case want.total > searchTotalCap && (got.total < searchTotalCap || got.total > want.total):
		t.Errorf("total = %d, want the cap of %d matches and at most main's %d; RE9 adds no item to the count", got.total, searchTotalCap, want.total)
	}
	// reachable grows by exactly the issues RE9 adds, where it is main's to compare: the keyword
	// statement counts the same hits main does. A meaning statement of the present finds comments
	// and documents by their own windows where main's read every window of the kind
	// (searchOwnWindowLegs), so its reachable is its own and no count of main's, as it was before
	// RE9; reachableComparable is false for it, and the added issues are still held by the keyword
	// statement of the same search and by the adjacency and page checks below.
	if reachableComparable && got.reachable != want.reachable+int64(len(added)) {
		t.Errorf("reachable = %d, want main's %d plus the %d issues RE9 adds above their own documents", got.reachable, want.reachable, len(added))
	}
	end := int64(parameters.offset + parameters.limit)
	if got.reachable-int64(len(added)) <= end && want.reachable <= end {
		gotItems := make([]string, 0, len(got.items))
		for _, item := range got.items {
			if !isAdded[item] {
				gotItems = append(gotItems, item)
			}
		}
		slices.Sort(gotItems)
		wantItems := slices.Sorted(slices.Values(want.items))
		if !slices.Equal(gotItems, wantItems) {
			t.Errorf("the page less its RE9 additions holds %v, want main's hits %v: both answers end on it", gotItems, wantItems)
		}
	}
	// Each issue RE9 adds that is not the page's last row sits directly above one of its own
	// documents (re9DocumentOwners reads which issue each page document belongs to).
	owners := re9DocumentOwners(t, ctx, database, got.items)
	for index, item := range got.items {
		if !isAdded[item] || index == len(got.items)-1 {
			continue
		}
		next := got.items[index+1]
		key := strings.TrimPrefix(item, "issue/")
		if kind, id, _ := strings.Cut(next, "/"); kind != "document" || owners[id] != key {
			t.Errorf("RE9 added %s at %d, but the row below it is %s, not one of the issue's own documents:\n%s", item, index, next, strings.Join(got.rows, "\n"))
		}
	}
}

// searchPresentMatches is the predicate that a search_items row alias matches the words a search of
// the present ranks by (words, as searchBM25Matches tests it), or, for a query whose words hold no
// lexeme, the conditions it writes (must). It is the test requirePresentAnswer and re9AddedIssues
// read a hit by, so both read a hit as the statement itself does.
func searchPresentMatches(alias, words, must string) string {
	return `(numnode(plainto_tsquery('english', ` + words + `)) > 0 and ` + alias + `.search @@ ` + searchBM25AnyWord(words) + `
          or numnode(plainto_tsquery('english', ` + words + `)) = 0 and ` + must + ` <> '') and (` + must + ` = '' or ` + alias + `.search @@ ` + must + `::tsquery)`
}

// re9AddedIssues is the issue items of reachable, a search of the present's whole reachable set,
// that RE9 adds above their own documents (dispatch://INFRA-5540/spec#b-re9-placement): an issue
// that owns a document matching the query, is not itself a match, and is none of main's rows
// (mainItems, main's whole answer to the same search). An issue found by meaning alone is in
// main's rows too, so it counts as the hit it is, not as an addition; reading the match by the
// statement's own test (searchPresentMatches) makes a bogus issue row no document owns count for
// nothing, so a wrong set still fails the checks it feeds (requirePresentAnswer).
func re9AddedIssues(t *testing.T, ctx context.Context, database *store.Store, reachable, mainItems []string, queryText string) []string {
	t.Helper()
	engine, err := readSearchEngine(ctx, database.Pool, queryText)
	if err != nil {
		t.Fatalf("read the query: %v", err)
	}
	// mainItems binds as an array, never NULL, for the reason requirePresentAnswer binds added so.
	mainItems = append([]string{}, mainItems...)
	var added []string
	if err := database.Pool.QueryRow(ctx, `
		with items as (select unnest($1::text[]) as item)
		select coalesce(array_agg(i.item order by i.item), '{}')
		  from items i
		 where i.item like 'issue/%'
		   and i.item <> all($4::text[])
		   and exists (select 1 from artifacts a
		                join search_items s on s.kind = 'document' and s.id = a.id::text
		               where a.kind = 'doc' and a.issue_key is not null
		                 and 'issue/' || a.issue_key = i.item
		                 and `+searchPresentMatches("s", "$2", "$3")+`)
		   and not exists (select from search_items s
		                    where s.kind || '/' || s.id = i.item
		                      and `+searchPresentMatches("s", "$2", "$3")+`)`,
		reachable, engine.ranked, engine.conditions, mainItems).Scan(&added); err != nil {
		t.Fatalf("read which issues of %v RE9 adds: %v", reachable, err)
	}
	return added
}

// re9DocumentOwners maps each document item of items ("document/<artifact id>") to its issue's
// key, for the adjacency check (requirePresentAnswer); a project document, which no issue owns, is
// left out.
func re9DocumentOwners(t *testing.T, ctx context.Context, database *store.Store, items []string) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `
		select a.id::text, a.issue_key
		  from artifacts a
		  join unnest($1::text[]) as x(item) on x.item = 'document/' || a.id::text
		 where a.kind = 'doc' and a.issue_key is not null`, items)
	if err != nil {
		t.Fatalf("read the owners of the page's documents: %v", err)
	}
	defer rows.Close()
	owners := map[string]string{}
	for rows.Next() {
		var id, key string
		if err := rows.Scan(&id, &key); err != nil {
			t.Fatalf("scan a document owner: %v", err)
		}
		owners[id] = key
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the document owners: %v", err)
	}
	return owners
}

// requireWholeAnswer holds a statement's whole answer, every row from offset 0, to its own
// reachable: as many rows as reachable counts, and no item twice. The pages of a search reach
// exactly the rows reachable says they do.
func requireWholeAnswer(t *testing.T, whole statementAnswer) {
	t.Helper()
	if int64(len(whole.items)) != whole.reachable {
		t.Errorf("the whole answer holds %d rows, but its reachable says %d", len(whole.items), whole.reachable)
	}
	requireNoItemTwice(t, "the whole answer", whole.items)
}

// requireNoItemTwice fails for each item that items holds more than once; what names the answer in
// the message.
func requireNoItemTwice(t *testing.T, what string, items []string) {
	t.Helper()
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		if seen[item] {
			t.Errorf("%s holds %s twice", what, item)
		}
		seen[item] = true
	}
}

// bm25ReadOf is the bm25 read a search of parameters runs before its statement on database, and
// its path: the path searchBM25PathFor chooses in a transaction of its own there (searchPathOf),
// as readBM25 chooses it, so a plan a test checks is the plan of the read the search runs, whatever
// statistics the test's search_items has. A test database's search_items has none until a test
// analyzes it (its template leaves autovacuum off on the table), so a search of a project reads
// narrow there unless the test ran ANALYZE.
func bm25ReadOf(t testing.TB, database *store.Store, parameters searchParameters) (string, searchBM25Path) {
	t.Helper()
	path := searchPathOf(t, database, parameters)
	return bm25ReadOn(parameters, path), path
}

// bm25ReadOn is the text of the bm25 read a search of parameters runs on path
// (searchParameters.bm25Read).
func bm25ReadOn(parameters searchParameters, path searchBM25Path) string {
	read, _ := parameters.bm25Read(path)
	return read
}

// searchPathOf is the path the bm25 read of parameters takes in a transaction of its own on
// database, with the query's own reading (searchBM25PathFor, readSearchEngine).
func searchPathOf(t testing.TB, database *store.Store, parameters searchParameters) searchBM25Path {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	engine, err := readSearchEngine(ctx, tx, parameters.text)
	if err != nil {
		t.Fatalf("read %q: %v", parameters.text, err)
	}
	path, err := searchBM25PathFor(ctx, tx, parameters, engine)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

// bm25ReadPlan is the plan Postgres builds for the bm25 read of parameters on database
// (bm25ReadOf), sent as readBM25 sends it (explainBM25Read), and the path that read takes.
func bm25ReadPlan(t testing.TB, ctx context.Context, database *store.Store, parameters searchParameters, settings ...string) (json.RawMessage, searchBM25Path) {
	t.Helper()
	read, path := bm25ReadOf(t, database, parameters)
	return explainBM25Read(t, ctx, database, "explain (format json) ", read, path, parameters, settings...), path
}

// explainBM25Read is the plan of read, the text of a bm25 read for parameters on path, under
// explain (`explain (format json) `, or with analyze and buffers), sent as readBM25 sends its read:
// under searchBM25ReadPlanSettings, restored after the read by searchBM25ReadPlanReset, and over
// pgx's simple protocol with its values written into its text, the name query among them where the
// path's reads bind it (searchBM25ReadArguments, searchStatements.bm25ReadNames), so the plan is the
// one a search's read takes. It is read under settings as well, set after the read's own, in a
// transaction of its own, after search_items_queue is drained (drainSearchItems).
func explainBM25Read(t testing.TB, ctx context.Context, database *store.Store, explain, read string, path searchBM25Path,
	parameters searchParameters, settings ...string) json.RawMessage {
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
	for _, setting := range append([]string{searchBM25ReadPlanSettings}, settings...) {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	_, names := parameters.bm25Read(path)
	var raw []byte
	if err := tx.QueryRow(ctx, explain+read, searchBM25ReadArguments(parameters, engine, names)...).Scan(&raw); err != nil {
		t.Fatalf("explain the bm25 read for %q: %v", parameters.text, err)
	}
	if _, err := tx.Exec(ctx, searchBM25ReadPlanReset); err != nil {
		t.Fatalf("%s: %v", searchBM25ReadPlanReset, err)
	}
	return explaintest.OnePlan(t, raw)
}

// readBM25ForTest prepares a bare test transaction as the search transaction is prepared.
func readBM25ForTest(ctx context.Context, tx pgx.Tx, parameters searchParameters, bound time.Duration) (searchBM25Read, error) {
	if _, err := tx.Exec(ctx, searchBM25ReadPlanSettings); err != nil {
		return searchBM25Read{}, err
	}
	return readBM25(ctx, tx, parameters, bound)
}

// searchItemsPlanNode is what the bm25 plan assertions read of one plan node: the relation it
// reads and the name the statement gives it, the index it reads it through and under which
// condition, the ordering an ordered index scan carries, the filter it tests each row by, the name
// of the subplan it begins (a CTE's plan is `CTE <name>`), and, set by searchItemsReads, the CTE it
// runs in.
type searchItemsPlanNode struct {
	NodeType    string                `json:"Node Type"`
	Relation    string                `json:"Relation Name"`
	Alias       string                `json:"Alias"`
	Index       string                `json:"Index Name"`
	IndexCond   string                `json:"Index Cond"`
	OrderBy     string                `json:"Order By"`
	Filter      string                `json:"Filter"`
	SubplanName string                `json:"Subplan Name"`
	Plans       []searchItemsPlanNode `json:"Plans"`
	cte         string
}

// searchItemsReads is every node of plan that reads search_items, each with the index it reads
// it through: a scan of the table names its own index, and a bitmap heap scan the indexes its
// bitmap index scans read (empty for a scan that reads the table through none). Each carries the
// name of the CTE it runs in (`CTE condition_comment`), empty outside every CTE.
func searchItemsReads(t testing.TB, plan json.RawMessage) []searchItemsPlanNode {
	t.Helper()
	var root searchItemsPlanNode
	if err := json.Unmarshal(plan, &root); err != nil {
		t.Fatalf("decode the plan tree: %v", err)
	}
	var reads []searchItemsPlanNode
	var walk func(node searchItemsPlanNode, cte string)
	walk = func(node searchItemsPlanNode, cte string) {
		if strings.HasPrefix(node.SubplanName, "CTE ") {
			cte = node.SubplanName
		}
		if node.Relation == "search_items" {
			read := node
			read.cte = cte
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
			walk(child, cte)
		}
	}
	walk(root, "")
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

// requireBM25ReadThroughItsIndexes holds the plan of a bm25 read of a query with words on path
// (bm25ReadPlan) to the reads of search_items that rank by BM25, one for each kind and list the
// read takes (searchBM25ReadSQL): for each kind of kinds, the candidate kinds the search reads, an
// index scan for the body list, of the index over every kind on the wide path and of that kind's
// own index on the narrow path (searchBM25BodyScan), and, for a kind with a name, one of that
// kind's name index for the title list on either path, each carrying the ordering it answers its
// matches in, which is the ranked top-k scan the read is a statement of its own for. Where the
// search asks for a kind with a name, the title list's other reads are held too: the Boolean scans
// of the name index over every kind that find the few names holding every word
// (searchBM25EveryWordNames), each through its index condition, and the one read of those rows by
// ctid (searchBM25FewTitlesScan). Beside them is one read of a candidate's text by its ctid (aliased
// candidate_text), which a candidate no wide body scan scored is scored from. On the narrow path a
// query that writes a condition reads the rows that hold the condition's words through the words
// function (searchConditionWordsFunction), which no node of the read's own plan reads search_items
// for, and each kind its own of them by ctid, at most one Tid Scan in that kind's CTE
// (searchBM25ConditionFirst); a query that writes none plans those CTEs as reading nothing. There is
// no other read of the table: on the narrow path the index over every kind's text lends its
// statistics to the read's order and is scanned by none, and the newest items a query of conditions
// alone reads are no read of a query with words.
func requireBM25ReadThroughItsIndexes(t testing.TB, name string, plan json.RawMessage, kinds searchKinds, path searchBM25Path) {
	t.Helper()
	conditionFirst := map[string]int{}
	var want []string
	named := false
	for index, kind := range searchIndexedKinds {
		if kinds&(1<<index) != 0 {
			continue
		}
		if path == searchBM25Narrow {
			conditionFirst[kind] = 0
		}
		body := searchBM25KindIndex(kind)
		if path == searchBM25Wide {
			body = searchBM25Index
		}
		want = append(want, body)
		if searchBM25Named(kind) {
			named = true
			want = append(want, searchBM25KindNameIndex(kind))
		}
	}
	slices.Sort(want)
	var got []string
	everyWord, byCtid, texts := 0, 0, 0
	for _, read := range searchItemsReads(t, plan) {
		kind, inCondition := strings.CutPrefix(read.cte, "CTE condition_")
		_, asked := conditionFirst[kind]
		switch {
		case inCondition && asked && read.NodeType == "Tid Scan":
			conditionFirst[kind]++
		case read.NodeType == "Index Scan" && strings.Contains(read.OrderBy, "<@>"):
			got = append(got, read.Index)
		case named && read.NodeType == "Index Scan" && read.Index == searchBM25NameIndex && strings.Contains(read.IndexCond, "@@"):
			everyWord++
		case read.NodeType == "Tid Scan" && read.Alias == "candidate_text":
			texts++
		case named && read.NodeType == "Tid Scan":
			byCtid++
		default:
			t.Errorf("%s's bm25 read reads search_items by a %s of %q under %q ordered by %q in %q, want an Index Scan ordered by its BM25 score, "+
				"for the title list a Boolean scan of %s or a read by ctid, a read of a candidate's text by ctid, or on the narrow path a "+
				"kind's condition-first rows by ctid:\n%s",
				name, read.NodeType, read.Index, read.IndexCond, read.OrderBy, read.cte, searchBM25NameIndex, explaintest.Outline(t, plan))
		}
	}
	for kind, reads := range conditionFirst {
		if reads > 1 {
			t.Errorf("%s's bm25 read reads the condition-first rows of %s %d times, want at most once:\n%s", name, kind, reads, explaintest.Outline(t, plan))
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("%s's bm25 read on path %s reads search_items through %q, want %q, one ordered scan for each list:\n%s",
			name, path, got, want, explaintest.Outline(t, plan))
	}
	if named && (everyWord == 0 || byCtid != 1) {
		t.Errorf("%s's bm25 read holds %d Boolean scans of %s and %d reads by ctid, want the title list's few names read through "+
			"at least one such scan and read once by ctid:\n%s", name, everyWord, searchBM25NameIndex, byCtid, explaintest.Outline(t, plan))
	}
	if texts != 1 {
		t.Errorf("%s's bm25 read holds %d reads of a candidate's text by ctid, want one, which its score is computed from:\n%s",
			name, texts, explaintest.Outline(t, plan))
	}
}

// requireSearchItemsReadByKeyOrWord holds the plan of a page statement of the present to reading
// search_items through search_items_pkey by a hit's kind and id, or through search_items_search,
// the GIN index of the words: the statement takes its keyword candidates from the bm25 read's
// answer and its count from the count statement's (searchBM25Totals), so it reads the table only to
// test the fused hits it already holds: the totals' test of each fused hit the words do not match
// (an issue named by key alone, a meaning hit), the count of the fused hits while the count's GIN
// index is missing, and in a meaning statement the test of a meaning candidate against the query's
// conditions (searchBM25MeaningPage). The planner may test such a hit's words through the GIN index
// rather than its key; neither reads the table whole. It answers how many reads of the table the
// plan holds.
func requireSearchItemsReadByKeyOrWord(t testing.TB, name string, plan json.RawMessage) int {
	t.Helper()
	reads := searchItemsReads(t, plan)
	for _, read := range reads {
		keyed := read.Index == "search_items_pkey" &&
			(read.NodeType == "Index Scan" || read.NodeType == "Index Only Scan") &&
			strings.Contains(read.IndexCond, "kind =") && strings.Contains(read.IndexCond, "id =")
		if read.Index != searchItemsSearchIndex && !keyed {
			t.Errorf("%s reads search_items by a %s of %q under %q, want it read through search_items_pkey by a hit's kind and id, or through %s:\n%s",
				name, read.NodeType, read.Index, read.IndexCond, searchItemsSearchIndex, explaintest.Outline(t, plan))
		}
	}
	return len(reads)
}

// searchItemsSearchIndex is the GIN index over search_items.search that the capped count reads
// (store's searchIndexes).
const searchItemsSearchIndex = "search_items_search"

// countPlan is the plan Postgres builds for the capped count of parameters, the count statement
// countBM25 runs (searchParameters.bm25Count), under settings and the count's own
// (searchParameters.countScan), in a transaction of its own, after search_items_queue is drained.
func countPlan(t testing.TB, ctx context.Context, database *store.Store, parameters searchParameters, settings ...string) json.RawMessage {
	t.Helper()
	count := parameters.bm25Count()
	if count == "" {
		t.Fatalf("a search of %+v has no count statement to explain", parameters)
	}
	drainSearchItems(t, ctx, database)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the count's plan transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	engine, err := readSearchEngine(ctx, tx, parameters.text)
	if err != nil {
		t.Fatalf("read %q: %v", parameters.text, err)
	}
	settings = append(slices.Clone(settings), parameters.countScan()...)
	for _, setting := range settings {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (format json) "+count, searchBM25CountArguments(parameters, engine)...).Scan(&raw); err != nil {
		t.Fatalf("explain the capped count for %q: %v", parameters.text, err)
	}
	return explaintest.OnePlan(t, raw)
}

// requirePresentSearchReads holds a search of the present for parameters to its reads of
// search_items: its bm25 read, explained under settings on the path the search takes, to an ordered
// scan of each bm25 index it ranks by on that path (requireBM25ReadThroughItsIndexes); its capped
// count, explained under settings (countPlan), to reading the table through search_items_search
// alone; and plan, its page statement's, to tests of the fused hits it holds
// (requireSearchItemsReadByKeyOrWord). name says which search the plans are of, in a failure.
func requirePresentSearchReads(t testing.TB, ctx context.Context, database *store.Store, name string, parameters searchParameters,
	plan json.RawMessage, settings ...string) {
	t.Helper()
	read, path := bm25ReadPlan(t, ctx, database, parameters, settings...)
	requireBM25ReadThroughItsIndexes(t, name, read, parameters.kinds.candidateKinds(), path) // searchNoKind reads every kind's candidates
	requireCountReadsTheGINIndex(t, name, countPlan(t, ctx, database, parameters, settings...))
	if requireSearchItemsReadByKeyOrWord(t, name, plan) == 0 {
		t.Errorf("%s reads search_items nowhere, so its totals test no fused hit:\n%s", name, explaintest.Outline(t, plan))
	}
}

// requireCountReadsTheGINIndex holds plan, the plan of a search's count statement (countPlan), to
// reading search_items, and through search_items_search alone.
func requireCountReadsTheGINIndex(t testing.TB, name string, plan json.RawMessage) {
	t.Helper()
	reads := searchItemsReads(t, plan)
	if len(reads) == 0 {
		t.Errorf("%s's count reads search_items nowhere, so it counts no match:\n%s", name, explaintest.Outline(t, plan))
	}
	for _, read := range reads {
		if read.Index != searchItemsSearchIndex {
			t.Errorf("%s's count reads search_items by a %s of %q under %q, want it read through %s:\n%s",
				name, read.NodeType, read.Index, read.IndexCond, searchItemsSearchIndex, explaintest.Outline(t, plan))
		}
	}
}

// Every read, on each path, and every count statement uses each argument it binds, for every kinds
// set and every set of missing indexes: each prefix of the build order (store.SearchIndexes), and
// each set that misses one index alone. The second holds the sets no build passes through, since the
// store builds the index over every kind's text last: a kind's own text index missing while that
// one is built, where the wide read still scans the kind and the narrow read does not. Controls add
// a placeholder or argument, or leave a placeholder unused.
func TestBM25ReadArgumentsMatchEveryBuildStep(t *testing.T) {
	t.Parallel()
	placeholder := regexp.MustCompile(`\$([0-9]+)`)
	matches := func(sql string, count int) bool {
		maximum := 0
		used := make(map[int]struct{})
		for _, match := range placeholder.FindAllStringSubmatch(sql, -1) {
			number, err := strconv.Atoi(match[1])
			if err != nil || number == 0 {
				return false
			}
			used[number] = struct{}{}
			maximum = max(maximum, number)
		}
		return len(used) == count && maximum == count
	}
	if !matches("select $1", 1) || matches("select $1, $2", 1) || matches("select $1", 2) || matches("select $2", 2) {
		t.Fatal("placeholder count control failed")
	}
	indexes := store.SearchIndexes()
	var sets []store.SearchIndexSet
	missing := store.SearchIndexSet(1<<len(indexes) - 1)
	for step := range len(indexes) + 1 {
		sets = append(sets, missing)
		if step < len(indexes) {
			missing &^= store.SearchIndexSet(1) << step
		}
	}
	for index := range indexes {
		sets = append(sets, store.SearchIndexSet(1)<<index)
	}
	checked, counts := 0, 0
	for _, missing := range sets {
		for kinds := searchKinds(0); kinds <= searchNoKind; kinds++ {
			statements := kinds.statementsAround(missing)
			for _, variant := range []struct {
				name    string
				several bool
				until   bool
			}{
				{"one", false, false},
				{"several", true, false},
				{"until", false, true},
				{"several-until", true, true},
			} {
				parameters := searchParameters{kinds: kinds, missingIndexes: missing, viewer: everyProjectViewer}
				if variant.several {
					parameters.projects = []string{"ONE", "TWO"}
				}
				if variant.until {
					until := time.Unix(1, 0)
					parameters.until = &until
				}
				if count := parameters.bm25Count(); count != "" {
					if arguments := searchBM25CountArguments(parameters, searchEngine{ranked: "orrery"}); !matches(count, len(arguments)) {
						t.Errorf("missing %b, kinds %d, %s: %d bound arguments do not match the count's placeholders",
							missing, kinds, variant.name, len(arguments))
					}
					counts++
				}
				for path := range searchBM25Paths {
					read := bm25ReadOn(parameters, path)
					if read == "" {
						continue
					}
					arguments := searchBM25ReadArguments(parameters, searchEngine{ranked: "orrery"}, statements.bm25ReadNames[path])
					if !matches(read, len(arguments)-1) {
						t.Errorf("missing %b, kinds %d, %s, path %d: %d bound arguments do not match the read's placeholders",
							missing, kinds, variant.name, path, len(arguments)-1)
					}
					checked++
				}
			}
		}
	}
	if checked == 0 || counts == 0 {
		t.Fatalf("checked %d BM25 reads and %d count statements, want some of each", checked, counts)
	}
}
