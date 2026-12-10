package api

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// searchComment writes one comment on an issue as login and answers its id: the corpus of every
// filter test below is comments, since a comment carries an author of its own and an issue of
// its own, which is what the filters read.
func searchComment(t *testing.T, handler http.Handler, issueKey, login, body string) string {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/comments",
		map[string]any{"body": body}, login)
	if response.Code != http.StatusCreated {
		t.Fatalf("create %s's comment: status=%d body=%s", login, response.Code, response.Body.String())
	}
	return decodeBody[model.Comment](t, response).ID
}

// searchIssueMessage writes one issue message as login and answers its id: a message carries an
// author and an issue of its own as a comment does, and, since this change, an edit of its own.
func searchIssueMessage(t *testing.T, handler http.Handler, issueKey, login, body string) string {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/messages",
		map[string]any{"body": body}, login)
	if response.Code != http.StatusCreated {
		t.Fatalf("create %s's message: status=%d body=%s", login, response.Code, response.Body.String())
	}
	return decodeBody[model.Message](t, response).ID
}

// A person writes an issue key the way they remember it, and every one of those ways must put
// that issue first: the key, the key in any case, the key with a space where the hyphen is, and
// the number alone. Only the first two match the issue's own search vector, which holds the key
// as one hyphenated lexeme ('srch' <-> '-1042'); the other forms match no vector at all and
// answer the issue only through the keys the statement is given (searchOwnIssueKeys). With no
// project in the query the number alone names one issue of every project, and all of them head
// the list, in project order, before any other row.
func TestSearchLeadsWithTheIssueTheQueryNamesInEveryForm(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := context.Background()
	for _, project := range []string{"SRCH", "OTHER"} {
		if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
			"key": project, "name": project + " project",
		}, "alice"); response.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", project, response.Code, response.Body.String())
		}
	}
	// Both projects are moved to the same four-digit number: an issue's number is its project's
	// next, and a one-digit query is below the route's own two-character minimum.
	if _, err := database.Pool.Exec(ctx,
		"update projects set next_number = 1042 where key in ('SRCH', 'OTHER')"); err != nil {
		t.Fatalf("move both projects to number 1042: %v", err)
	}
	named := createSearchIssue(t, handler, "SRCH", "Navigation instruments", "")
	twin := createSearchIssue(t, handler, "OTHER", "Harbour logbook", "")
	if named != "SRCH-1042" || twin != "OTHER-1042" {
		t.Fatalf("seeded issues are %q and %q, want SRCH-1042 and OTHER-1042", named, twin)
	}
	// An issue citing the key, which ts_rank_cd scores no lower than the issue's own key, and a
	// comment naming the number as a word of its own, which is the only other row a bare number
	// matches: both must sit behind the issues the query names.
	citing := createSearchIssue(t, handler, "SRCH", named+" follow-up", "")
	comment := searchComment(t, handler, citing, "alice", "Budget line 1042 is closed.")

	for _, form := range []string{named, strings.ToLower(named), "SRCH 1042", "srch 1042"} {
		t.Run(form, func(t *testing.T) {
			body := searchResponse(t, handler, url.Values{"q": {form}}.Encode())
			if len(body.Results) == 0 || body.Results[0].ID != named {
				t.Fatalf("results = %#v, want %s first", body.Results, named)
			}
		})
	}

	t.Run("the number alone within a project", func(t *testing.T) {
		body := searchResponse(t, handler, url.Values{"q": {"1042"}, "project": {"SRCH"}}.Encode())
		if len(body.Results) == 0 || body.Results[0].ID != named {
			t.Fatalf("results = %#v, want %s first", body.Results, named)
		}
		if searchResultOf(body, "issue", twin) != nil {
			t.Fatalf("results = %#v, want nothing of %s, which another project holds", body.Results, twin)
		}
	})

	t.Run("the number alone across every project", func(t *testing.T) {
		body := searchResponse(t, handler, url.Values{"q": {"1042"}}.Encode())
		if len(body.Results) < 3 {
			t.Fatalf("results = %#v, want both issues of number 1042 and the comment naming it", body.Results)
		}
		if body.Results[0].ID != twin || body.Results[1].ID != named {
			t.Fatalf("results = %s then %s, want %s then %s: every matching issue heads the list, in project order",
				body.Results[0].ID, body.Results[1].ID, twin, named)
		}
		if body.Results[2].Kind != "comment" || body.Results[2].ID != comment {
			t.Fatalf("results[2] = %#v, want the comment %s, which both issues outrank", body.Results[2], comment)
		}
	})
}

// The issue arm is two arms - the issues q.tsq finds and the issues the query names by key
// (searchKeywordLegs) - and an issue both arms would answer is listed once, not twice. Typing a
// key is exactly that case: the key is a lexeme of the issue's own vector, so the query matches
// it by words as well as naming it, and a union that did not make its two arms disjoint would
// put the issue on the page twice and count it twice in the total.
//
// The issue citing that key in its title is the other row: it matches by words alone, ranks
// behind the issue the query names, and makes the total two rather than one, so a duplicate
// would read as three.
func TestSearchListsAnIssueItsKeyAndItsWordsBothMatchOnce(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := context.Background()
	named := createInteractionIssue(t, handler, "SRCH", "Navigation instruments", "").Key
	citing := createSearchIssue(t, handler, "SRCH", named+" follow-up", "")

	// Both arms really do answer this issue: without the vector match the union has nothing to
	// list twice and the test decides nothing.
	var matchesItsOwnKey bool
	if err := database.Pool.QueryRow(ctx,
		`select search @@ websearch_to_tsquery('english', $2) from issues where key = $1`,
		named, named).Scan(&matchesItsOwnKey); err != nil {
		t.Fatalf("read whether %s's vector matches its own key: %v", named, err)
	}
	if !matchesItsOwnKey {
		t.Fatalf("%s's vector does not match its own key, so this query names the issue one way only", named)
	}

	body := searchResponse(t, handler, url.Values{"q": {named}}.Encode())
	listed := 0
	for _, result := range body.Results {
		if result.Kind == "issue" && result.ID == named {
			listed++
		}
	}
	if listed != 1 {
		t.Fatalf("%s is on the page %d times, want once: the two arms of the issue leg are disjoint:\n%#v",
			named, listed, body.Results)
	}
	if len(body.Results) != 2 || body.Results[0].ID != named || body.Results[1].ID != citing {
		t.Fatalf("results = %#v, want %s then %s and nothing else", body.Results, named, citing)
	}
	if body.Total != 2 {
		t.Fatalf("total = %d, want 2: the issue the query names and the issue citing it, each counted once",
			body.Total)
	}
}

// An issue the query names by key is answered by the key arm alone, with no word of the query
// matching its vector: that is what the key arm is for. The key with a space where the hyphen is
// matches nothing, because a key is indexed with its project ('srch' <-> '-1042') and the number
// on its own is a lexeme no vector holds, and the issue still leads the page.
func TestSearchAnswersTheIssueAKeyNamesWhenItsWordsMatchNothing(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := context.Background()
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "SRCH", "name": "SRCH project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project SRCH: status=%d body=%s", response.Code, response.Body.String())
	}
	// A four-digit number, as the key-forms test above seeds one: the issue's number is its
	// project's next, and the space form of a one-digit key matches the key's own parts.
	if _, err := database.Pool.Exec(ctx,
		"update projects set next_number = 1042 where key = 'SRCH'"); err != nil {
		t.Fatalf("move SRCH to number 1042: %v", err)
	}
	named := createSearchIssue(t, handler, "SRCH", "Navigation instruments", "")
	if named != "SRCH-1042" {
		t.Fatalf("seeded issue is %q, want SRCH-1042", named)
	}

	const spaced = "SRCH 1042"
	var matchesTheWords bool
	if err := database.Pool.QueryRow(ctx,
		`select search @@ websearch_to_tsquery('english', $2) from issues where key = $1`,
		named, spaced).Scan(&matchesTheWords); err != nil {
		t.Fatalf("read whether %s's vector matches %q: %v", named, spaced, err)
	}
	if matchesTheWords {
		t.Fatalf("%s's vector matches %q, so the key arm is not what would answer it", named, spaced)
	}

	body := searchResponse(t, handler, url.Values{"q": {spaced}}.Encode())
	if len(body.Results) != 1 || body.Results[0].Kind != "issue" || body.Results[0].ID != named {
		t.Fatalf("results = %#v, want %s alone", body.Results, named)
	}
	if body.Total != 1 {
		t.Fatalf("total = %d, want 1", body.Total)
	}
}

// The page a person searches from names a project, and that project is what a bare issue number
// means there - but searching from a project page searches everything, as searching from
// anywhere does. number_project carries that page's project as the context the number is read
// in, and narrows nothing: the project filter beside it is what narrows. A request naming both
// reads the number in the project it filters by, since a row that filter leaves out could not be
// on the page whatever the context says.
func TestSearchReadsABareNumberInThePageProjectWithoutNarrowingToIt(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := context.Background()
	for _, project := range []string{"SRCH", "OTHER"} {
		if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
			"key": project, "name": project + " project",
		}, "alice"); response.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", project, response.Code, response.Body.String())
		}
	}
	// Both projects are moved to the same four-digit number, as the key-forms row above moves
	// them: an issue's number is its project's next, and a one-digit query is below the route's
	// own two-character minimum.
	if _, err := database.Pool.Exec(ctx,
		"update projects set next_number = 1042 where key in ('SRCH', 'OTHER')"); err != nil {
		t.Fatalf("move both projects to number 1042: %v", err)
	}
	named := createSearchIssue(t, handler, "SRCH", "Navigation instruments", "")
	twin := createSearchIssue(t, handler, "OTHER", "Harbour logbook", "")
	if named != "SRCH-1042" || twin != "OTHER-1042" {
		t.Fatalf("seeded issues are %q and %q, want SRCH-1042 and OTHER-1042", named, twin)
	}
	// A row of the other project that the number matches by its words alone: it is on the page
	// of a search that narrows by nothing, and off the page of one narrowed to SRCH, which is
	// the whole difference between the context and the filter.
	elsewhere := createSearchIssue(t, handler, "OTHER", "Dock inventory", "")
	comment := searchComment(t, handler, elsewhere, "alice", "Budget line 1042 is closed.")

	t.Run("the context leads with its project's issue and keeps every other project's rows", func(t *testing.T) {
		body := searchResponse(t, handler, url.Values{"q": {"1042"}, "number_project": {"SRCH"}}.Encode())
		if len(body.Results) == 0 || body.Results[0].ID != named {
			t.Fatalf("results = %#v, want %s first: the page's project is what the number names", body.Results, named)
		}
		if searchResultOf(body, "comment", comment) == nil {
			t.Fatalf("results = %#v, want %s's comment %s too: the context narrows nothing", body.Results, elsewhere, comment)
		}
		if body.Filters != (model.SearchFilters{}) {
			t.Fatalf("filters = %#v, want none: the context is no narrowing to tell a person about", body.Filters)
		}
	})

	t.Run("the project filter beside it is what leaves the other project out", func(t *testing.T) {
		body := searchResponse(t, handler, url.Values{"q": {"1042"}, "project": {"SRCH"}}.Encode())
		if len(body.Results) == 0 || body.Results[0].ID != named {
			t.Fatalf("results = %#v, want %s first", body.Results, named)
		}
		if searchResultOf(body, "comment", comment) != nil {
			t.Fatalf("results = %#v, want nothing of %s, which another project holds", body.Results, elsewhere)
		}
	})

	t.Run("naming both reads the number in the project the search is narrowed to", func(t *testing.T) {
		body := searchResponse(t, handler, url.Values{
			"q": {"1042"}, "project": {"OTHER"}, "number_project": {"SRCH"},
		}.Encode())
		if len(body.Results) == 0 || body.Results[0].ID != twin {
			t.Fatalf("results = %#v, want %s first: the filter decides which issue the number names", body.Results, twin)
		}
		if searchResultOf(body, "issue", named) != nil {
			t.Fatalf("results = %#v, want nothing of %s, which the filter leaves out", body.Results, named)
		}
	})

	t.Run("a context that is no project key is refused as the project is", func(t *testing.T) {
		response := searchRequest(t, handler, url.Values{"q": {"1042"}, "number_project": {"not a key"}}.Encode())
		if response.Code != http.StatusBadRequest {
			t.Fatalf("search with an unreadable context: status=%d body=%s", response.Code, response.Body.String())
		}
		body := decodeBody[struct {
			Code string `json:"code"`
		}](t, response)
		if body.Code != "INVALID_NUMBER_PROJECT" {
			t.Fatalf("code = %q, want INVALID_NUMBER_PROJECT", body.Code)
		}
	})
}

// An ask searched for by its own words is the answer to that search, whatever else the corpus
// says about those words and however many of them there are. Broadening every long query ORed an
// ask's own thirty words, which every neighbouring ask holding most of them matched and outranked
// it on, and with each leg read only contracts.SearchKindDepth deep the ask a person asked for
// left the page altogether (the measurement behind this change: 3,424 asks, 36,059 comments and
// 3,710 issues matched for a query whose AND matched one ask). The query as typed is the AND of
// those words, and one ask holds them all.
func TestSearchFindsAnAskByItsOwnWordsPastWhatBroadeningWouldBury(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "SRCH", "Ferry schedule", "")

	const question = "The harbour chronometer drifts whenever the pilot boat leaves its mooring before dawn, " +
		"so the ferry timetable needs a second reading taken from the lighthouse clock."
	// Every word of the question but the one naming the instrument, written twice: an ask the AND
	// of the question never matches, and one the OR of those words matches with twice the
	// occurrences of all but one of them, which is the higher ts_rank_cd of the two. Twenty-four
	// of them is more than a page, so under the OR the ask asked for is not on the page at all.
	decoy := strings.Repeat(strings.Replace(question, "chronometer ", "", 1)+" ", 2)
	for range 24 {
		createSearchAsk(t, handler, issue.Key, decoy)
	}
	ask := createSearchAsk(t, handler, issue.Key, question)

	body := searchResponse(t, handler, url.Values{"q": {question}}.Encode())
	if len(body.Results) != 1 || body.Results[0].Kind != "ask" || body.Results[0].ID != ask {
		t.Fatalf("results = %#v, want the one ask %s whose own words the question is", body.Results, ask)
	}
	if body.Query.Broadened {
		t.Fatalf("query reading = %#v, want the query as typed: its own words match an ask", body.Query)
	}
}

// A query whose words match something is answered from the query as typed and nothing else,
// however many words it holds: what a question is about is what every one of its words holds
// together, and a row holding some of them is not an answer while a row holding all of them
// exists. Length decides nothing now (searchBroadenWords bounds the fallback's own words, not
// the queries that reach it).
func TestSearchAnswersAQueryThatMatchesFromTheQueryAsTyped(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "SRCH", "Controller restarts deploy", "")
	comment := searchComment(t, handler, issue.Key, "alice", "The agent pool is drained first.")

	// Six words, every one of them the comment's: the AND answers the comment, and the issue,
	// which holds none of them, is no part of the answer.
	body := searchResponse(t, handler, url.Values{"q": {"the agent pool is drained first"}}.Encode())
	if body.Query.Broadened {
		t.Fatalf("query reading = %#v, want the query as typed: one comment holds every word", body.Query)
	}
	if len(body.Results) != 1 || searchResultOf(body, "comment", comment) == nil {
		t.Fatalf("results = %#v, want the comment %s alone", body.Results, comment)
	}

	// Three words of the issue's title, which is the AND it has always been.
	found := searchResponse(t, handler, url.Values{"q": {"controller restarts deploy"}}.Encode())
	if found.Query.Broadened {
		t.Fatalf("query reading = %#v, want the query as typed: the title holds every word", found.Query)
	}
	if searchResultOf(found, "issue", issue.Key) == nil {
		t.Fatalf("results = %#v, want the issue %s, whose title holds every word", found.Results, issue.Key)
	}
}

// A query only the fallback can answer - the AND of its words matches nothing at all - is
// broadened, whatever its length, and the words the question excludes are ANDed onto the
// fallback's own, so a -word still leaves its rows out.
func TestSearchBroadensAQuestionThatAnswersNothing(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "SRCH", "Controller restarts deploy", "")
	comment := searchComment(t, handler, issue.Key, "alice", "The agent pool is drained first.")

	// Six words, one of them ("zebraquill") in nothing: the issue holds three of them and the
	// comment two, and the AND of all six holds nowhere.
	body := searchResponse(t, handler,
		url.Values{"q": {"controller restarts deploy agent pool zebraquill"}}.Encode())
	if !body.Query.Broadened {
		t.Fatalf("query reading = %#v, want the fallback for a question nothing answers", body.Query)
	}
	if len(body.Results) == 0 || body.Results[0].Kind != "issue" || body.Results[0].ID != issue.Key {
		t.Fatalf("results = %#v, want the issue first: it holds three of the six words where the comment holds two",
			body.Results)
	}
	if searchResultOf(body, "comment", comment) == nil {
		t.Fatalf("results = %#v, want the comment %s, which holds two of the words", body.Results, comment)
	}

	// The same question, less what it excludes: the comment holds "drained" and goes, the issue
	// stays. Without the exclusion ANDed onto the fallback's words, ORing them back in would
	// return the comment the question refused.
	less := searchResponse(t, handler,
		url.Values{"q": {"controller restarts deploy agent pool zebraquill -drained"}}.Encode())
	if !less.Query.Broadened || !slices.Equal(less.Query.Operators, []string{contracts.SearchOperatorExclude}) {
		t.Fatalf("query reading = %#v, want a broadened query read as excluding a word", less.Query)
	}
	if searchResultOf(less, "comment", comment) != nil {
		t.Fatalf("results = %#v, want nothing of the comment %s, which holds the excluded word",
			less.Results, comment)
	}
	if searchResultOf(less, "issue", issue.Key) == nil {
		t.Fatalf("results = %#v, want the issue %s, which holds none of the excluded word", less.Results, issue.Key)
	}

	// A short question is broadened on the same terms: five words, one of them in nothing, is the
	// fallback's as much as a sentence is.
	brief := searchResponse(t, handler, url.Values{"q": {"controller restarts deploy agent zebraquill"}}.Encode())
	if !brief.Query.Broadened {
		t.Fatalf("query reading = %#v, want the fallback: no item holds all five words", brief.Query)
	}
	if len(brief.Results) == 0 || brief.Results[0].ID != issue.Key {
		t.Fatalf("results = %#v, want the issue first: it holds three of the five words", brief.Results)
	}
}

// The fallback searches for the query's rarest words, not its own first ones: rarity is the
// document frequency the project's term statistics already hold (search_term_stats, the counts
// relatedCoordinationRank weighs its terms by), and the fallback keeps searchBroadenWords of
// them. Here the two commonest words of the question lead it, and the five rare ones that name
// what the question is about are what the fallback searches for, so the dozen comments holding a
// common word are no part of the answer.
func TestSearchBroadensToTheRarestWordsNotTheFirstOnes(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := context.Background()
	issue := createInteractionIssue(t, handler, "SRCH", "Instrument notes", "")
	for i := range 12 {
		searchComment(t, handler, issue.Key, "alice", "The mooring at the harbour is clear, "+strconv.Itoa(i)+".")
	}
	ask := createSearchAsk(t, handler, issue.Key, "Chronometer alidade quadrant astrolabe sextant?")
	RefreshEverySearchTermStats(ctx, database.Pool)

	// Eight words: the two the corpus holds a dozen times, the five one ask holds once each, and
	// one no item holds at all, which is what leaves the AND with nothing.
	body := searchResponse(t, handler, url.Values{
		"q": {"mooring harbour chronometer alidade quadrant astrolabe sextant zzzabsent"},
	}.Encode())
	if !body.Query.Broadened {
		t.Fatalf("query reading = %#v, want the fallback: no item holds every word", body.Query)
	}
	if len(body.Results) != 1 || body.Results[0].Kind != "ask" || body.Results[0].ID != ask {
		t.Fatalf("results = %#v, want the ask %s alone: the fallback drops the two common words",
			body.Results, ask)
	}
}

// The three filters the bar shows as chips, each narrowing the search rather than the page: a
// status is the status of the issue a row belongs to, so a row with no issue - a project
// document, and a comment or ask on one - matches no status at all; an author is who wrote the
// item the row names, a document's being whoever created it; and updated_since is when that item
// was itself last written, not when anything on its issue moved.
func TestSearchNarrowsEveryLegByStatusAuthorAndDate(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := context.Background()
	survey := createInteractionIssue(t, handler, "SRCH", "Astrolabe survey", "")
	if patch := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+survey.Key,
		map[string]any{"status": "todo"}, "alice"); patch.Code != http.StatusOK {
		t.Fatalf("move the survey to todo: status=%d body=%s", patch.Code, patch.Body.String())
	}
	early := searchComment(t, handler, survey.Key, "alice", "The astrolabe needs a rete.")
	document := createProjectDocument(t, handler, "SRCH", "Astrolabe chart", "# Chart\n\nThe astrolabe on its own page.\n")

	// The watermark is the database's own clock, the clock every row's time is written by.
	var cut time.Time
	if err := database.Pool.QueryRow(ctx, "select now()").Scan(&cut); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	atlas := createSearchIssue(t, handler, "SRCH", "Astrolabe atlas", "")
	late := searchComment(t, handler, atlas, "bob", "An astrolabe reading from the atlas.")

	unfiltered := searchResponse(t, handler, "q=astrolabe")
	for _, want := range []struct{ kind, id string }{
		{"issue", survey.Key}, {"issue", atlas}, {"comment", early}, {"comment", late}, {"document", document.ID},
	} {
		if searchResultOf(unfiltered, want.kind, want.id) == nil {
			t.Fatalf("unfiltered results = %#v, want the %s %s, or the filters below decide nothing",
				unfiltered.Results, want.kind, want.id)
		}
	}

	t.Run("status", func(t *testing.T) {
		body := searchResponse(t, handler, url.Values{"q": {"astrolabe"}, "status": {"todo"}}.Encode())
		if len(body.Results) == 0 {
			t.Fatalf("results = %#v, want the todo issue and its comment", body.Results)
		}
		for _, result := range body.Results {
			if result.Owner.Kind != "issue" || result.Owner.Key != survey.Key {
				t.Fatalf("result = %#v, want only rows of %s, the one issue in todo", result, survey.Key)
			}
		}
		if searchResultOf(body, "issue", survey.Key) == nil || searchResultOf(body, "comment", early) == nil {
			t.Fatalf("results = %#v, want the issue %s and its comment %s", body.Results, survey.Key, early)
		}
		if searchResultOf(body, "document", document.ID) != nil {
			t.Fatalf("results = %#v, want nothing of the project document %s, which belongs to no issue",
				body.Results, document.ID)
		}
	})

	t.Run("author", func(t *testing.T) {
		mine := searchResponse(t, handler, url.Values{"q": {"astrolabe"}, "author": {"bob"}}.Encode())
		if len(mine.Results) != 1 || mine.Results[0].Kind != "comment" || mine.Results[0].ID != late {
			t.Fatalf("results = %#v, want bob's one comment %s alone", mine.Results, late)
		}
		if mine.Total != 1 {
			t.Fatalf("total = %d, want 1: the filter narrows the search, so it counts what the search matched", mine.Total)
		}
		// A document's author is whoever created it, the one actor its row names.
		hers := searchResponse(t, handler, url.Values{"q": {"astrolabe"}, "author": {"alice"}}.Encode())
		if searchResultOf(hers, "document", document.ID) == nil || searchResultOf(hers, "comment", early) == nil {
			t.Fatalf("results = %#v, want alice's document %s and comment %s", hers.Results, document.ID, early)
		}
		if searchResultOf(hers, "comment", late) != nil {
			t.Fatalf("results = %#v, want nothing of bob's comment %s", hers.Results, late)
		}
	})

	t.Run("updated_since", func(t *testing.T) {
		body := searchResponse(t, handler, url.Values{
			"q": {"astrolabe"}, "updated_since": {cut.Format(time.RFC3339Nano)},
		}.Encode())
		if searchResultOf(body, "issue", atlas) == nil || searchResultOf(body, "comment", late) == nil {
			t.Fatalf("results = %#v, want the issue %s and the comment %s, both written after the watermark",
				body.Results, atlas, late)
		}
		for _, gone := range []struct{ kind, id string }{
			{"comment", early}, {"document", document.ID},
		} {
			if searchResultOf(body, gone.kind, gone.id) != nil {
				t.Fatalf("results = %#v, want nothing of the %s %s, written before the watermark",
					body.Results, gone.kind, gone.id)
			}
		}
	})
}

// updated_since reads when the item's text was last written, not when it was first written: an
// edit rewrites the row's search vector, so the search finds the new text, and dropping the row
// for the date the text it replaced was written would hide every corrected post from a narrowed
// search. Both posts an author corrects - a comment (PATCH /api/v1/comments/{id}) and an issue
// message (PATCH /api/v1/messages/{id}) - are written before the watermark and edited after it,
// beside one of each written before it and never edited, which the filter must still drop.
func TestSearchKeepsAPostEditedAfterTheDateItNarrowsBy(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := context.Background()
	issue := createInteractionIssue(t, handler, "SRCH", "Instrument survey", "")
	editedComment := searchComment(t, handler, issue.Key, "alice", "A quadrant, to be reworded.")
	keptComment := searchComment(t, handler, issue.Key, "alice", "An astrolabe nobody rewords.")
	editedMessage := searchIssueMessage(t, handler, issue.Key, "alice", "A sextant, to be reworded.")
	keptMessage := searchIssueMessage(t, handler, issue.Key, "alice", "An astrolabe message nobody rewords.")

	// The watermark is the database's own clock, the clock every row's time is written by.
	var cut time.Time
	if err := database.Pool.QueryRow(ctx, "select now()").Scan(&cut); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	requireEdit(t, "reword the comment", editCommentAs(t, handler, editedComment,
		"The astrolabe of the comment, reworded.", nil, nil))
	requireEdit(t, "reword the message", dispatchRequest(t, handler, http.MethodPatch,
		"/api/v1/messages/"+editedMessage,
		map[string]any{"body": "The astrolabe of the message, reworded."}, "alice"))

	// The control: the two edits put the word in the two edited posts, so all four match.
	unfiltered := searchResponse(t, handler, "q=astrolabe")
	for _, want := range []struct{ kind, id string }{
		{"comment", editedComment}, {"comment", keptComment},
		{"message", editedMessage}, {"message", keptMessage},
	} {
		if searchResultOf(unfiltered, want.kind, want.id) == nil {
			t.Fatalf("unfiltered results = %#v, want the %s %s, or the filter below decides nothing",
				unfiltered.Results, want.kind, want.id)
		}
	}

	body := searchResponse(t, handler, url.Values{
		"q": {"astrolabe"}, "updated_since": {cut.Format(time.RFC3339Nano)},
	}.Encode())
	for _, want := range []struct{ kind, id string }{
		{"comment", editedComment}, {"message", editedMessage},
	} {
		if searchResultOf(body, want.kind, want.id) == nil {
			t.Fatalf("results = %#v, want the %s %s, whose text was written by an edit after the watermark",
				body.Results, want.kind, want.id)
		}
	}
	for _, gone := range []struct{ kind, id string }{
		{"comment", keptComment}, {"message", keptMessage},
	} {
		if searchResultOf(body, gone.kind, gone.id) != nil {
			t.Fatalf("results = %#v, want nothing of the %s %s, written before the watermark and never edited",
				body.Results, gone.kind, gone.id)
		}
	}
}

// A hit of a comment or a message its author edited carries the time of the edit, so the page
// printing its snippet can say the post was corrected, and a hit of one never edited carries
// none: on a request for keywords only and on one that asks for no such thing, each of which
// runSearch answers through the one stamp of the page (stampSearchPostMarks).
func TestSearchCarriesTheEditTimeOfAnEditedPost(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := context.Background()
	issue := createInteractionIssue(t, handler, "SRCH", "Instrument survey", "")
	editedComment := searchComment(t, handler, issue.Key, "alice", "A quadrant, to be reworded.")
	keptComment := searchComment(t, handler, issue.Key, "alice", "An astrolabe nobody rewords.")
	editedMessage := searchIssueMessage(t, handler, issue.Key, "alice", "A sextant, to be reworded.")
	keptMessage := searchIssueMessage(t, handler, issue.Key, "alice", "An astrolabe message nobody rewords.")
	requireEdit(t, "reword the comment", editCommentAs(t, handler, editedComment,
		"The astrolabe of the comment, reworded.", nil, nil))
	requireEdit(t, "reword the message", dispatchRequest(t, handler, http.MethodPatch,
		"/api/v1/messages/"+editedMessage,
		map[string]any{"body": "The astrolabe of the message, reworded."}, "alice"))
	editedAt := func(table, id string) time.Time {
		t.Helper()
		var at time.Time
		if err := database.Pool.QueryRow(ctx, `select edited_at from `+table+` where id = $1`, id).Scan(&at); err != nil {
			t.Fatalf("read the edit of %s %s: %v", table, id, err)
		}
		return at
	}
	want := map[[2]string]*time.Time{
		{"comment", editedComment}: new(editedAt("comments", editedComment)),
		{"comment", keptComment}:   nil,
		{"message", editedMessage}: new(editedAt("messages", editedMessage)),
		{"message", keptMessage}:   nil,
	}
	for _, query := range []string{"q=astrolabe&keywords_only=true", "q=astrolabe"} {
		page := searchResponse(t, handler, query)
		for key, at := range want {
			hit := searchResultOf(page, key[0], key[1])
			if hit == nil {
				t.Fatalf("%s: results = %#v, want the %s %s", query, page.Results, key[0], key[1])
			}
			switch {
			case at == nil && hit.EditedAt != nil:
				t.Fatalf("%s: the %s %s edited_at = %v on a post never edited", query, key[0], key[1], hit.EditedAt)
			case at != nil && (hit.EditedAt == nil || !hit.EditedAt.Equal(*at)):
				t.Fatalf("%s: the %s %s edited_at = %v, want the edit's time %v", query, key[0], key[1], hit.EditedAt, *at)
			}
		}
	}
}

// A delete clears a post's body, so the keyword arm drops the post at once, and it drops the
// post's windows in the same transaction (TestDeleteDropsThePostsWindowsBeforeAnyTick). A
// hit of a deleted post is what the mark is the backstop for: the hit carries the post's delete
// mark so its reader can say the post is deleted, and a hit of a post that stands carries none
// (stampSearchPostMarks).
//
// The messages are meaning hits. Their windows are written and embedded as the package's meaning
// rows seed them; after the delete the deleted message's windows are written back as they stood
// and the message is marked owed its windows, which is what a delete that dropped no window would
// leave (refs.recordItemIndexed), and the tick is not run between that and the search, which
// returns the deleted message with the empty snippet its cleared body gives. The comments are
// keyword hits, since the present's meaning statement reads no comment window
// (searchMeaningUnindexedKinds), and the keyword arm drops a deleted comment with its body: so
// the comments' page is the one a search answered before the delete, which a reader still holds
// when the delete commits, and stampSearchPostMarks stamps that page after it. The deleted
// comment's windows are written back too, and the tick then drops both posts' windows.
func TestSearchMeaningHitOfADeletedPostCarriesItsDeleteMark(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{vectors: map[string][]float32{"wibbleflorp": queryVector()}}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "SRCH", "Instrument survey", "Body text.")
	deletedComment := searchComment(t, handler, issue.Key, "alice", "A remark about the quadrant, to withdraw.")
	keptComment := searchComment(t, handler, issue.Key, "alice", "A remark about the astrolabe that stands.")
	deletedMessage := searchIssueMessage(t, handler, issue.Key, "alice", "A message about the sextant, to withdraw.")
	keptMessage := searchIssueMessage(t, handler, issue.Key, "alice", "A message about the compass that stands.")
	// A distinct axis each, as angledVector requires of vectors answering one query.
	embedWindowsAs(t, database, embedder, "comment_block", "comment/"+deletedComment, angledVector(0.9, 2))
	embedWindowsAs(t, database, embedder, "comment_block", "comment/"+keptComment, angledVector(0.9, 3))
	embedWindowsAs(t, database, embedder, "message_block", "message/"+deletedMessage, angledVector(0.9, 4))
	embedWindowsAs(t, database, embedder, "message_block", "message/"+keptMessage, angledVector(0.9, 5))
	processAllPending(t, database, embedder)
	left := map[string]string{}
	for _, ownerKey := range []string{"comment/" + deletedComment, "message/" + deletedMessage} {
		left[ownerKey] = postWindowRows(t, database, ownerKey)
	}
	// Both comments hold the word, so the page answered before the delete holds both, neither
	// marked.
	const commentQuery = "q=remark&keywords_only=true"
	commentPage := searchResponse(t, handler, commentQuery)
	for _, id := range []string{deletedComment, keptComment} {
		if hit := searchHit(t, commentPage, "comment", id); hit.DeletedAt != nil || hit.DeletedBy != nil {
			t.Fatalf("before the delete, the comment %s carries the delete mark %v by %#v", id, hit.DeletedAt, hit.DeletedBy)
		}
	}

	comment := deleteThreadComment(t, handler, deletedComment, "alice")
	message := deleteIssueMessage(t, handler, deletedMessage, "alice")
	if comment.DeletedAt == nil || message.DeletedAt == nil {
		t.Fatalf("the deletes answered no mark: comment %#v, message %#v", comment.DeletedAt, message.DeletedAt)
	}
	// The keyword arm finds the comment that stands and not the one whose delete cleared its body,
	// so a search run now gives no hit of the deleted comment to stamp.
	if cleared := searchResponse(t, handler, commentQuery); searchResultOf(cleared, "comment", deletedComment) != nil ||
		searchResultOf(cleared, "comment", keptComment) == nil {
		t.Fatalf("after the delete, results = %#v, want the comment %s that stands and not the deleted %s",
			cleared.Results, keptComment, deletedComment)
	}
	writeBackPostWindows(t, database, "comment_block_state", "comment_id", deletedComment, left["comment/"+deletedComment])
	writeBackPostWindows(t, database, "message_block_state", "message_id", deletedMessage, left["message/"+deletedMessage])
	for ownerKey := range left {
		if windows := postEmbeddingWindows(t, database, ownerKey); windows == 0 {
			t.Fatalf("%s holds no window after its windows were written back, so the tick below drops nothing", ownerKey)
		}
	}
	if err := served.stampSearchPostMarks(context.Background(), commentPage.Results); err != nil {
		t.Fatalf("stamp the page answered before the delete: %v", err)
	}

	// The keyword leg alone finds none of the four posts for the messages' query, so each message
	// hit below, the standing one's among them, is the meaning leg's: a search that fell back to
	// keywords alone, the one that answers Degraded, would find neither.
	requireNoKeywordHit(t, handler, "q=wibbleflorp")
	messagePage := searchResponse(t, handler, "q=wibbleflorp")
	for _, want := range []struct {
		kind, id string
		page     displaymodel.SearchResponse
		at       *time.Time
		// cleared is whether the hit was read after the delete, and so carries the empty snippet
		// the cleared body gives.
		cleared bool
	}{
		{"comment", deletedComment, commentPage, comment.DeletedAt, false},
		{"comment", keptComment, commentPage, nil, false},
		{"message", deletedMessage, messagePage, message.DeletedAt, true},
		{"message", keptMessage, messagePage, nil, true},
	} {
		hit := searchHit(t, want.page, want.kind, want.id)
		if want.at == nil {
			if hit.DeletedAt != nil || hit.DeletedBy != nil {
				t.Fatalf("the %s %s, which stands, carries the delete mark %v by %#v", want.kind, want.id, hit.DeletedAt, hit.DeletedBy)
			}
			continue
		}
		if want.cleared && hit.Snippet != "" {
			t.Fatalf("the deleted %s %s's snippet = %q, want the empty one its cleared body gives", want.kind, want.id, hit.Snippet)
		}
		if hit.DeletedAt == nil || !hit.DeletedAt.Equal(*want.at) {
			t.Fatalf("the deleted %s %s's deleted_at = %v, want the delete's time %v", want.kind, want.id, hit.DeletedAt, *want.at)
		}
		if hit.DeletedBy == nil || hit.DeletedBy.Kind != "user" || hit.DeletedBy.ID != "alice" {
			t.Fatalf("the deleted %s %s's deleted_by = %#v, want the user alice, who deleted it", want.kind, want.id, hit.DeletedBy)
		}
	}

	// The tick then drops the windows left behind, and the meaning arm no longer finds the message.
	windowOwedItems(t, database)
	for ownerKey := range left {
		if windows := postEmbeddingWindows(t, database, ownerKey); windows != 0 {
			t.Fatalf("%s keeps %d windows after the tick", ownerKey, windows)
		}
	}
	if after := searchResponse(t, handler, "q=wibbleflorp"); searchResultOf(after, "message", deletedMessage) != nil {
		t.Fatalf("after the tick, results = %#v still hold the deleted message %s", after.Results, deletedMessage)
	}
}

// postWindowRows is every embeddings row of the post whose owner key is ownerKey, each whole, as
// one JSON array: what writeBackPostWindows writes back.
func postWindowRows(t *testing.T, database *store.Store, ownerKey string) string {
	t.Helper()
	var rows string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(jsonb_agg(to_jsonb(e)), '[]')::text from embeddings e where split_part(e.id, '#', 1) = $1
	`, ownerKey).Scan(&rows); err != nil {
		t.Fatalf("read the embedding windows of %s: %v", ownerKey, err)
	}
	return rows
}

// writeBackPostWindows writes rows, which postWindowRows read, back into embeddings as they
// stood, keeping any of them still there, and marks the post owed its windows on its state row
// (state, keyed by column): what a delete that dropped no window would leave, its windows
// standing and the post listed for the block-index tick's window arm (refs.recordItemIndexed).
func writeBackPostWindows(t *testing.T, database *store.Store, state, column, id, rows string) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into embeddings select * from jsonb_populate_recordset(null::embeddings, $1::jsonb)
		on conflict (kind, id) do nothing
	`, rows); err != nil {
		t.Fatalf("write back the embedding windows of %s: %v", id, err)
	}
	if tag, err := database.Pool.Exec(ctx,
		`update `+state+` set windows_owed_at = now() where `+column+` = $1`, id); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("mark %s owed its windows: %v", id, err)
	}
}

// A delete drops the post's embedding windows in its own transaction (clearDeletedPostBody,
// refs.TombstoneItem), so the moment the delete answers, with no block-index tick run since,
// a deleted comment and a deleted message hold no window, and the meaning arm of search returns
// no deleted message. The windows are written and embedded as the package's meaning rows seed
// them, and the same query finds both messages before the delete, so the arm reached the one it
// then loses; a comment and a message that stand are the control after it, each keeping its
// windows and the message found as before. A comment is held by its windows alone: the present's
// meaning statement reads no comment window (searchMeaningUnindexedKinds).
func TestDeleteDropsThePostsWindowsBeforeAnyTick(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{vectors: map[string][]float32{"wibbleflorp": queryVector()}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "SRCH", "Instrument survey", "Body text.")
	deletedComment := searchComment(t, handler, issue.Key, "alice", "A remark about the quadrant, to withdraw.")
	keptComment := searchComment(t, handler, issue.Key, "alice", "A remark about the astrolabe that stands.")
	deletedMessage := searchIssueMessage(t, handler, issue.Key, "alice", "A message about the sextant, to withdraw.")
	keptMessage := searchIssueMessage(t, handler, issue.Key, "alice", "A message about the compass that stands.")
	// A distinct axis each, as angledVector requires of vectors answering one query.
	embedWindowsAs(t, database, embedder, "comment_block", "comment/"+deletedComment, angledVector(0.9, 2))
	embedWindowsAs(t, database, embedder, "comment_block", "comment/"+keptComment, angledVector(0.9, 3))
	embedWindowsAs(t, database, embedder, "message_block", "message/"+deletedMessage, angledVector(0.9, 4))
	embedWindowsAs(t, database, embedder, "message_block", "message/"+keptMessage, angledVector(0.9, 5))
	processAllPending(t, database, embedder)

	deleted := []string{"comment/" + deletedComment, "message/" + deletedMessage}
	kept := []string{"comment/" + keptComment, "message/" + keptMessage}
	requireNoKeywordHit(t, handler, "q=wibbleflorp")
	before := searchResponse(t, handler, "q=wibbleflorp")
	for _, ownerKey := range deleted {
		if windows := postEmbeddingWindows(t, database, ownerKey); windows == 0 {
			t.Fatalf("%s holds no window before its delete, so dropping them proves nothing", ownerKey)
		}
	}
	searchHit(t, before, "message", deletedMessage)
	searchHit(t, before, "message", keptMessage)

	deleteThreadComment(t, handler, deletedComment, "alice")
	deleteIssueMessage(t, handler, deletedMessage, "alice")

	for _, ownerKey := range deleted {
		if windows := postEmbeddingWindows(t, database, ownerKey); windows != 0 {
			t.Fatalf("%s keeps %d windows after its delete answered: a meaning search reaches it until a tick drops them",
				ownerKey, windows)
		}
	}
	for _, ownerKey := range kept {
		if windows := postEmbeddingWindows(t, database, ownerKey); windows == 0 {
			t.Fatalf("%s, which stands, holds no window after the other posts' deletes", ownerKey)
		}
	}
	// The keyword leg alone finds none of the four posts (requireNoKeywordHit above), so the
	// standing message found here is the meaning leg's: this search reached that leg, where a
	// search that fell back to keywords alone, the one that answers Degraded, would miss the
	// deleted message whatever became of its windows.
	after := searchResponse(t, handler, "q=wibbleflorp")
	searchHit(t, after, "message", keptMessage)
	if hit := searchResultOf(after, "message", deletedMessage); hit != nil {
		t.Fatalf("the meaning arm still returns the deleted message %s after its delete: %#v", deletedMessage, hit)
	}
}

// A filter narrows every leg of the search, not the page it is cut to: bob's comment is the
// weakest match of its kind, behind every one of the contracts.SearchKindDepth comments the kind
// is read to, so a filter applied to the rows the search had already chosen could never reach it.
func TestSearchFiltersNarrowEachLegRatherThanThePage(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "SRCH", "Astrolabe survey", "")
	weakest := searchComment(t, handler, issue.Key, "bob", "A quiet astrolabe.")
	for range contracts.SearchKindDepth {
		searchComment(t, handler, issue.Key, "alice", "The astrolabe astrolabe astrolabe.")
	}

	// The control: unfiltered, bob's comment is past the depth its kind is read to, so no page
	// of the answer holds it.
	for offset := 0; offset <= contracts.SearchKindDepth; offset += searchMaxLimit {
		page := searchResponse(t, handler, url.Values{
			"q": {"astrolabe"}, "limit": {"50"}, "offset": {strconv.Itoa(offset)},
		}.Encode())
		if page.Reachable != contracts.SearchKindDepth+1 {
			t.Fatalf("reachable = %d, want %d: one comment must be past the depth its kind is read to",
				page.Reachable, contracts.SearchKindDepth+1)
		}
		if searchResultOf(page, "comment", weakest) != nil {
			t.Fatalf("unfiltered page at offset %d holds bob's comment %s, so the filter below proves nothing",
				offset, weakest)
		}
	}

	filtered := searchResponse(t, handler, url.Values{"q": {"astrolabe"}, "author": {"bob"}}.Encode())
	if len(filtered.Results) != 1 || filtered.Results[0].ID != weakest {
		t.Fatalf("results = %#v, want bob's one comment %s, which the filtered leg reads", filtered.Results, weakest)
	}
}

// A blank or unreadable filter answers 400 under its own code. A repeat is refused first by the
// route layer in the same wording as every repeated one-value key.
func TestSearchRefusesAFilterItCannotRead(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	cases := map[string]string{
		"q=astrolabe&status=":                                          "INVALID_STATUS",
		"q=astrolabe&status=almost":                                    "INVALID_STATUS",
		"q=astrolabe&author=":                                          "INVALID_AUTHOR",
		"q=astrolabe&author=two+people":                                "INVALID_AUTHOR",
		"q=astrolabe&author=" + strings.Repeat("a", searchAuthorMax+1): "INVALID_AUTHOR",
		"q=astrolabe&updated_since=":                                   "INVALID_UPDATED_SINCE",
		"q=astrolabe&updated_since=yesterday":                          "INVALID_UPDATED_SINCE",
	}
	for query, code := range cases {
		t.Run(query, func(t *testing.T) {
			response := searchRequest(t, handler, query)
			if response.Code != http.StatusBadRequest {
				t.Fatalf("search %q: status=%d body=%s", query, response.Code, response.Body.String())
			}
			body := decodeBody[struct {
				Code string `json:"code"`
			}](t, response)
			if body.Code != code {
				t.Fatalf("search %q code=%q, want %q", query, body.Code, code)
			}
		})
	}
	for query, key := range map[string]string{
		"q=astrolabe&status=todo&status=done":                                               "status",
		"q=astrolabe&author=alice&author=bob":                                               "author",
		"q=astrolabe&updated_since=2026-01-01T00:00:00Z&updated_since=2026-02-01T00:00:00Z": "updated_since",
	} {
		t.Run(query, func(t *testing.T) {
			if why := notTheRepeatRefusal(searchRequest(t, handler, query), key); why != "" {
				t.Fatalf("search %q %s", query, why)
			}
		})
	}
	// A value every filter accepts is no refusal at all.
	whole := searchRequest(t, handler, url.Values{
		"q": {"astrolabe"}, "status": {"triage"}, "author": {"alice"},
		"updated_since": {"2026-01-01T00:00:00Z"},
	}.Encode())
	if whole.Code != http.StatusOK {
		t.Fatalf("every filter at a value it accepts: status=%d body=%s", whole.Code, whole.Body.String())
	}
}

// The answer says what search made of the words and what it narrowed by, so a caller can show a
// person what was done with their question instead of parsing it again itself.
func TestSearchAnswersHowItReadTheWordsAndWhatItNarrowed(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	createInteractionIssue(t, handler, "SRCH", "Astrolabe survey", "")

	read := searchResponse(t, handler, url.Values{"q": {`"navigation instruments" OR astrolabe -sextant`}}.Encode())
	want := []string{contracts.SearchOperatorPhrase, contracts.SearchOperatorOr, contracts.SearchOperatorExclude}
	if !slices.Equal(read.Query.Operators, want) {
		t.Fatalf("query operators = %v, want %v", read.Query.Operators, want)
	}
	if read.Query.Broadened {
		t.Fatalf("query reading = %#v, want no fallback: the words as typed match an issue", read.Query)
	}

	plain := searchResponse(t, handler, "q=astrolabe")
	if len(plain.Query.Operators) != 0 || plain.Query.Broadened {
		t.Fatalf("query reading = %#v, want no operator and no fallback", plain.Query)
	}
	if plain.Filters != (model.SearchFilters{}) {
		t.Fatalf("filters = %#v, want none: the request named none", plain.Filters)
	}

	const since = "2026-01-01T00:00:00Z"
	narrowed := searchResponse(t, handler, url.Values{
		"q": {"astrolabe"}, "project": {"SRCH"}, "status": {"triage"}, "author": {"alice"}, "updated_since": {since},
	}.Encode())
	wantFilters := model.SearchFilters{Project: "SRCH", Status: "triage", Author: "alice", UpdatedSince: since}
	if narrowed.Filters != wantFilters {
		t.Fatalf("filters = %#v, want %#v", narrowed.Filters, wantFilters)
	}
}
