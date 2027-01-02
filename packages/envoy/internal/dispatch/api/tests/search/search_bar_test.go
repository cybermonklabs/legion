//go:build testhooks

package search_test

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
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func searchIssueMessage(t *testing.T, handler http.Handler, issueKey, login, body string) string {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/messages",
		map[string]any{"body": body}, login)
	if response.Code != http.StatusCreated {
		t.Fatalf("create %s's message: status=%d body=%s", login, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[model.Message](t, response).ID
}

func TestSearchLeadsWithTheIssueTheQueryNamesInEveryForm(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	ctx := context.Background()
	for _, project := range []string{"SRCH", "OTHER"} {
		if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
			"key": project, "name": project + " project",
		}, "alice"); response.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", project, response.Code, response.Body.String())
		}
	}
	if _, err := database.Pool.Exec(ctx,
		"update projects set next_number = 1042 where key in ('SRCH', 'OTHER')"); err != nil {
		t.Fatalf("move both projects to number 1042: %v", err)
	}
	named := apitest.CreateSearchIssue(t, handler, "SRCH", "Navigation instruments", "")
	twin := apitest.CreateSearchIssue(t, handler, "OTHER", "Harbour logbook", "")
	if named != "SRCH-1042" || twin != "OTHER-1042" {
		t.Fatalf("seeded issues are %q and %q, want SRCH-1042 and OTHER-1042", named, twin)
	}
	citing := apitest.CreateSearchIssue(t, handler, "SRCH", named+" follow-up", "")
	comment := apitest.SearchComment(t, handler, citing, "alice", "Budget line 1042 is closed.")

	for _, form := range []string{named, strings.ToLower(named), "SRCH 1042", "srch 1042"} {
		t.Run(form, func(t *testing.T) {
			body := apitest.SearchResponse(t, handler, url.Values{"q": {form}}.Encode())
			if len(body.Results) == 0 || body.Results[0].ID != named {
				t.Fatalf("results = %#v, want %s first", body.Results, named)
			}
		})
	}

	t.Run("the number alone within a project", func(t *testing.T) {
		body := apitest.SearchResponse(t, handler, url.Values{"q": {"1042"}, "project": {"SRCH"}}.Encode())
		if len(body.Results) == 0 || body.Results[0].ID != named {
			t.Fatalf("results = %#v, want %s first", body.Results, named)
		}
		if apitest.SearchResultOf(body, "issue", twin) != nil {
			t.Fatalf("results = %#v, want nothing of %s, which another project holds", body.Results, twin)
		}
	})

	t.Run("the number alone across every project", func(t *testing.T) {
		body := apitest.SearchResponse(t, handler, url.Values{"q": {"1042"}}.Encode())
		want := []string{"issue " + twin, "issue " + named, "issue " + citing, "comment " + comment}
		got := make([]string, 0, len(body.Results))
		for _, result := range body.Results {
			got = append(got, result.Kind+" "+result.ID)
		}
		if len(got) < len(want) || !slices.Equal(got[:len(want)], want) {
			t.Fatalf("results = %v, want %v first: every issue of number 1042 heads the list, in project order, "+
				"then the issue whose title names %s, then the comment that names 1042", got, want, named)
		}
	})
}

func TestSearchListsAnIssueItsKeyAndItsWordsBothMatchOnce(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	ctx := context.Background()
	named := apitest.CreateInteractionIssue(t, handler, "SRCH", "Navigation instruments", "").Key
	citing := apitest.CreateSearchIssue(t, handler, "SRCH", named+" follow-up", "")

	var matchesItsOwnKey bool
	if err := database.Pool.QueryRow(ctx,
		`select search @@ websearch_to_tsquery('english', $2) from issues where key = $1`,
		named, named).Scan(&matchesItsOwnKey); err != nil {
		t.Fatalf("read whether %s's vector matches its own key: %v", named, err)
	}
	if !matchesItsOwnKey {
		t.Fatalf("%s's vector does not match its own key, so this query names the issue one way only", named)
	}

	body := apitest.SearchResponse(t, handler, url.Values{"q": {named}}.Encode())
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

func TestSearchAnswersTheIssueAKeyNamesWhenItsWordsMatchNothing(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	ctx := context.Background()
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "SRCH", "name": "SRCH project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project SRCH: status=%d body=%s", response.Code, response.Body.String())
	}
	if _, err := database.Pool.Exec(ctx,
		"update projects set next_number = 1042 where key = 'SRCH'"); err != nil {
		t.Fatalf("move SRCH to number 1042: %v", err)
	}
	named := apitest.CreateSearchIssue(t, handler, "SRCH", "Navigation instruments", "")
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

	body := apitest.SearchResponse(t, handler, url.Values{"q": {spaced}}.Encode())
	if len(body.Results) != 1 || body.Results[0].Kind != "issue" || body.Results[0].ID != named {
		t.Fatalf("results = %#v, want %s alone", body.Results, named)
	}
	if body.Total != 1 {
		t.Fatalf("total = %d, want 1", body.Total)
	}
}

func TestSearchReadsABareNumberInThePageProjectWithoutNarrowingToIt(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	ctx := context.Background()
	for _, project := range []string{"SRCH", "OTHER"} {
		if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
			"key": project, "name": project + " project",
		}, "alice"); response.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", project, response.Code, response.Body.String())
		}
	}
	if _, err := database.Pool.Exec(ctx,
		"update projects set next_number = 1042 where key in ('SRCH', 'OTHER')"); err != nil {
		t.Fatalf("move both projects to number 1042: %v", err)
	}
	named := apitest.CreateSearchIssue(t, handler, "SRCH", "Navigation instruments", "")
	twin := apitest.CreateSearchIssue(t, handler, "OTHER", "Harbour logbook", "")
	if named != "SRCH-1042" || twin != "OTHER-1042" {
		t.Fatalf("seeded issues are %q and %q, want SRCH-1042 and OTHER-1042", named, twin)
	}
	elsewhere := apitest.CreateSearchIssue(t, handler, "OTHER", "Dock inventory", "")
	comment := apitest.SearchComment(t, handler, elsewhere, "alice", "Budget line 1042 is closed.")

	t.Run("the context leads with its project's issue and keeps every other project's rows", func(t *testing.T) {
		body := apitest.SearchResponse(t, handler, url.Values{"q": {"1042"}, "number_project": {"SRCH"}}.Encode())
		if len(body.Results) == 0 || body.Results[0].ID != named {
			t.Fatalf("results = %#v, want %s first: the page's project is what the number names", body.Results, named)
		}
		if apitest.SearchResultOf(body, "comment", comment) == nil {
			t.Fatalf("results = %#v, want %s's comment %s too: the context narrows nothing", body.Results, elsewhere, comment)
		}
		if body.Filters != (model.SearchFilters{}) {
			t.Fatalf("filters = %#v, want none: the context is no narrowing to tell a person about", body.Filters)
		}
	})

	t.Run("the project filter beside it is what leaves the other project out", func(t *testing.T) {
		body := apitest.SearchResponse(t, handler, url.Values{"q": {"1042"}, "project": {"SRCH"}}.Encode())
		if len(body.Results) == 0 || body.Results[0].ID != named {
			t.Fatalf("results = %#v, want %s first", body.Results, named)
		}
		if apitest.SearchResultOf(body, "comment", comment) != nil {
			t.Fatalf("results = %#v, want nothing of %s, which another project holds", body.Results, elsewhere)
		}
	})

	t.Run("naming both reads the number in the project the search is narrowed to", func(t *testing.T) {
		body := apitest.SearchResponse(t, handler, url.Values{
			"q": {"1042"}, "project": {"OTHER"}, "number_project": {"SRCH"},
		}.Encode())
		if len(body.Results) == 0 || body.Results[0].ID != twin {
			t.Fatalf("results = %#v, want %s first: the filter decides which issue the number names", body.Results, twin)
		}
		if apitest.SearchResultOf(body, "issue", named) != nil {
			t.Fatalf("results = %#v, want nothing of %s, which the filter leaves out", body.Results, named)
		}
	})

	t.Run("a context that is no project key is refused as the project is", func(t *testing.T) {
		response := apitest.SearchRequest(t, handler, url.Values{"q": {"1042"}, "number_project": {"not a key"}}.Encode())
		if response.Code != http.StatusBadRequest {
			t.Fatalf("search with an unreadable context: status=%d body=%s", response.Code, response.Body.String())
		}
		body := apitest.DecodeBody[struct {
			Code string `json:"code"`
		}](t, response)
		if body.Code != "INVALID_NUMBER_PROJECT" {
			t.Fatalf("code = %q, want INVALID_NUMBER_PROJECT", body.Code)
		}
	})
}

func TestSearchFindsAnAskByItsOwnWordsPastWhatBroadeningWouldBury(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "SRCH", "Ferry schedule", "")

	const question = "The harbour chronometer drifts whenever the pilot boat leaves its mooring before dawn, " +
		"so the ferry timetable needs a second reading taken from the lighthouse clock."
	decoy := strings.Repeat(strings.Replace(question, "chronometer ", "", 1)+" ", 2)
	for range 24 {
		apitest.CreateSearchAsk(t, handler, issue.Key, decoy)
	}
	ask := apitest.CreateSearchAsk(t, handler, issue.Key, question)

	body := apitest.SearchResponse(t, handler, url.Values{"q": {question}}.Encode())
	if len(body.Results) == 0 || body.Results[0].Kind != "ask" || body.Results[0].ID != ask {
		t.Fatalf("results = %#v, want the ask %s whose own words the question is first", body.Results, ask)
	}
}

func TestSearchAnswersAQuestionNoItemHoldsWholeByTheWordsItsItemsHold(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "SRCH", "Controller restarts deploy", "")
	comment := apitest.SearchComment(t, handler, issue.Key, "alice", "The agent pool is drained first.")

	body := apitest.SearchResponse(t, handler,
		url.Values{"q": {"controller restarts deploy agent pool zebraquill"}}.Encode())
	if len(body.Results) == 0 || body.Results[0].Kind != "issue" || body.Results[0].ID != issue.Key {
		t.Fatalf("results = %#v, want the issue first: it holds three of the six words where the comment holds two",
			body.Results)
	}
	if apitest.SearchResultOf(body, "comment", comment) == nil {
		t.Fatalf("results = %#v, want the comment %s, which holds two of the words", body.Results, comment)
	}

	brief := apitest.SearchResponse(t, handler, url.Values{"q": {"controller restarts deploy agent zebraquill"}}.Encode())
	if len(brief.Results) == 0 || brief.Results[0].ID != issue.Key {
		t.Fatalf("results = %#v, want the issue first: it holds three of the five words", brief.Results)
	}

	excluded := apitest.SearchComment(t, handler, issue.Key, "alice", "Controller restarts deploy once the pool is drained.")
	less := apitest.SearchResponse(t, handler,
		url.Values{"q": {"controller restarts deploy -drained"}}.Encode())
	if !slices.Equal(less.Query.Operators, []string{contracts.SearchOperatorExclude}) {
		t.Fatalf("query reading = %#v, want a query read as excluding a word", less.Query)
	}
	if apitest.SearchResultOf(less, "comment", excluded) != nil {
		t.Fatalf("results = %#v, want nothing of the comment %s, which holds the excluded word",
			less.Results, excluded)
	}
	if apitest.SearchResultOf(less, "issue", issue.Key) == nil {
		t.Fatalf("results = %#v, want the issue %s, which holds none of the excluded word", less.Results, issue.Key)
	}
}

// If this test fails because it is brittle, delete it.
func TestSearchNarrowsEveryLegByStatusAuthorAndDate(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	ctx := context.Background()
	survey := apitest.CreateInteractionIssue(t, handler, "SRCH", "Astrolabe survey", "")
	if patch := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+survey.Key,
		map[string]any{"status": "todo"}, "alice"); patch.Code != http.StatusOK {
		t.Fatalf("move the survey to todo: status=%d body=%s", patch.Code, patch.Body.String())
	}
	early := apitest.SearchComment(t, handler, survey.Key, "alice", "The astrolabe needs a rete.")
	document := testserver.CreateProjectDocument(t, handler, "SRCH", "Astrolabe chart", "# Chart\n\nThe astrolabe on its own page.\n")

	var cut time.Time
	if err := database.Pool.QueryRow(ctx, "select now()").Scan(&cut); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	atlas := apitest.CreateSearchIssue(t, handler, "SRCH", "Astrolabe atlas", "")
	late := apitest.SearchComment(t, handler, atlas, "bob", "An astrolabe reading from the atlas.")

	unfiltered := apitest.SearchResponse(t, handler, "q=astrolabe")
	for _, want := range []struct{ kind, id string }{
		{"issue", survey.Key}, {"issue", atlas}, {"comment", early}, {"comment", late}, {"document", document.ID},
	} {
		if apitest.SearchResultOf(unfiltered, want.kind, want.id) == nil {
			t.Fatalf("unfiltered results = %#v, want the %s %s, or the filters below decide nothing",
				unfiltered.Results, want.kind, want.id)
		}
	}

	t.Run("status", func(t *testing.T) {
		body := apitest.SearchResponse(t, handler, url.Values{"q": {"astrolabe"}, "status": {"todo"}}.Encode())
		if len(body.Results) == 0 {
			t.Fatalf("results = %#v, want the todo issue and its comment", body.Results)
		}
		for _, result := range body.Results {
			if result.Owner.Kind != "issue" || result.Owner.Key != survey.Key {
				t.Fatalf("result = %#v, want only rows of %s, the one issue in todo", result, survey.Key)
			}
		}
		if apitest.SearchResultOf(body, "issue", survey.Key) == nil || apitest.SearchResultOf(body, "comment", early) == nil {
			t.Fatalf("results = %#v, want the issue %s and its comment %s", body.Results, survey.Key, early)
		}
		if apitest.SearchResultOf(body, "document", document.ID) != nil {
			t.Fatalf("results = %#v, want nothing of the project document %s, which belongs to no issue",
				body.Results, document.ID)
		}
	})

	t.Run("author", func(t *testing.T) {
		mine := apitest.SearchResponse(t, handler, url.Values{"q": {"astrolabe"}, "author": {"bob"}}.Encode())
		if len(mine.Results) != 1 || mine.Results[0].Kind != "comment" || mine.Results[0].ID != late {
			t.Fatalf("results = %#v, want bob's one comment %s alone", mine.Results, late)
		}
		if mine.Total != 1 {
			t.Fatalf("total = %d, want 1: the filter narrows the search, so it counts what the search matched", mine.Total)
		}
		hers := apitest.SearchResponse(t, handler, url.Values{"q": {"astrolabe"}, "author": {"alice"}}.Encode())
		if apitest.SearchResultOf(hers, "document", document.ID) == nil || apitest.SearchResultOf(hers, "comment", early) == nil {
			t.Fatalf("results = %#v, want alice's document %s and comment %s", hers.Results, document.ID, early)
		}
		if apitest.SearchResultOf(hers, "comment", late) != nil {
			t.Fatalf("results = %#v, want nothing of bob's comment %s", hers.Results, late)
		}
	})

	t.Run("updated_since", func(t *testing.T) {
		body := apitest.SearchResponse(t, handler, url.Values{
			"q": {"astrolabe"}, "updated_since": {cut.Format(time.RFC3339Nano)},
		}.Encode())
		if apitest.SearchResultOf(body, "issue", atlas) == nil || apitest.SearchResultOf(body, "comment", late) == nil {
			t.Fatalf("results = %#v, want the issue %s and the comment %s, both written after the watermark",
				body.Results, atlas, late)
		}
		for _, gone := range []struct{ kind, id string }{
			{"comment", early}, {"document", document.ID},
		} {
			if apitest.SearchResultOf(body, gone.kind, gone.id) != nil {
				t.Fatalf("results = %#v, want nothing of the %s %s, written before the watermark",
					body.Results, gone.kind, gone.id)
			}
		}
	})
}

func TestSearchKeepsAPostEditedAfterTheDateItNarrowsBy(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	ctx := context.Background()
	issue := apitest.CreateInteractionIssue(t, handler, "SRCH", "Instrument survey", "")
	editedComment := apitest.SearchComment(t, handler, issue.Key, "alice", "A quadrant, to be reworded.")
	keptComment := apitest.SearchComment(t, handler, issue.Key, "alice", "An astrolabe nobody rewords.")
	editedMessage := searchIssueMessage(t, handler, issue.Key, "alice", "A sextant, to be reworded.")
	keptMessage := searchIssueMessage(t, handler, issue.Key, "alice", "An astrolabe message nobody rewords.")

	var cut time.Time
	if err := database.Pool.QueryRow(ctx, "select now()").Scan(&cut); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	apitest.RequireEdit(t, "reword the comment", apitest.EditCommentAs(t, handler, editedComment,
		"The astrolabe of the comment, reworded.", nil, nil))
	apitest.RequireEdit(t, "reword the message", apitest.DispatchRequest(t, handler, http.MethodPatch,
		"/api/v1/messages/"+editedMessage,
		map[string]any{"body": "The astrolabe of the message, reworded."}, "alice"))

	unfiltered := apitest.SearchResponse(t, handler, "q=astrolabe")
	for _, want := range []struct{ kind, id string }{
		{"comment", editedComment}, {"comment", keptComment},
		{"message", editedMessage}, {"message", keptMessage},
	} {
		if apitest.SearchResultOf(unfiltered, want.kind, want.id) == nil {
			t.Fatalf("unfiltered results = %#v, want the %s %s, or the filter below decides nothing",
				unfiltered.Results, want.kind, want.id)
		}
	}

	body := apitest.SearchResponse(t, handler, url.Values{
		"q": {"astrolabe"}, "updated_since": {cut.Format(time.RFC3339Nano)},
	}.Encode())
	for _, want := range []struct{ kind, id string }{
		{"comment", editedComment}, {"message", editedMessage},
	} {
		if apitest.SearchResultOf(body, want.kind, want.id) == nil {
			t.Fatalf("results = %#v, want the %s %s, whose text was written by an edit after the watermark",
				body.Results, want.kind, want.id)
		}
	}
	for _, gone := range []struct{ kind, id string }{
		{"comment", keptComment}, {"message", keptMessage},
	} {
		if apitest.SearchResultOf(body, gone.kind, gone.id) != nil {
			t.Fatalf("results = %#v, want nothing of the %s %s, written before the watermark and never edited",
				body.Results, gone.kind, gone.id)
		}
	}
}

func TestAnAuthorsSearchSinceADateTakesAnIssueByItsLastUpdateAndAPostByItsText(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	ctx := context.Background()
	moved := apitest.CreateInteractionIssue(t, handler, "SRCH", "Astrolabe survey", "")
	left := apitest.CreateSearchIssue(t, handler, "SRCH", "Astrolabe atlas", "")
	edited := apitest.SearchComment(t, handler, moved.Key, "alice", "An astrolabe, to be reworded.")
	early := apitest.SearchComment(t, handler, moved.Key, "alice", "An astrolabe nobody rewords.")
	apitest.DrainSearchItems(t, ctx, database)
	var cut time.Time
	if err := database.Pool.QueryRow(ctx, "select clock_timestamp()").Scan(&cut); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	apitest.RequireEdit(t, "reword the comment", apitest.EditCommentAs(t, handler, edited, "The astrolabe, reworded.", nil, nil))
	late := apitest.SearchComment(t, handler, moved.Key, "alice", "The astrolabe is back.")
	if patch := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+moved.Key, map[string]any{"status": "todo"}, "alice"); patch.Code != http.StatusOK {
		t.Fatalf("move the survey to todo: status=%d body=%s", patch.Code, patch.Body.String())
	}
	apitest.DrainSearchItems(t, ctx, database)
	if _, err := database.Pool.Exec(ctx, "update search_items set written_at = $1 where kind = 'issue'", cut.Add(-time.Hour)); err != nil {
		t.Fatalf("write the issues' items before the watermark: %v", err)
	}

	type item struct{ kind, id string }
	in, out := []item{{"issue", moved.Key}, {"comment", edited}, {"comment", late}}, []item{{"issue", left}, {"comment", early}}
	for _, words := range []string{"astrolabe", "-quadrant"} {
		for _, kind := range []string{"", "issue", "comment"} {
			query := url.Values{"q": {words}, "author": {"alice"}, "updated_since": {cut.Format(time.RFC3339Nano)}, "keywords_only": {"true"}, "limit": {"50"}}
			if kind != "" {
				query.Set("kind", kind)
			}
			body := apitest.SearchResponse(t, handler, query.Encode())
			held := 0
			for _, want := range in {
				asked := kind == "" || kind == want.kind
				if asked {
					held++
				}
				if found := apitest.SearchResultOf(body, want.kind, want.id) != nil; found != asked {
					t.Errorf("q=%s of kind %q holds the %s %s, updated after the watermark: %t, want %t", words, kind, want.kind, want.id, found, asked)
				}
			}
			for _, gone := range out {
				if apitest.SearchResultOf(body, gone.kind, gone.id) != nil {
					t.Errorf("q=%s of kind %q holds the %s %s, last written before the watermark", words, kind, gone.kind, gone.id)
				}
			}
			if words == "astrolabe" && body.Total != held {
				t.Errorf("q=%s of kind %q counts %d, want %d", words, kind, body.Total, held)
			}
		}
	}
}

func TestSearchCarriesTheEditTimeOfAnEditedPost(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	ctx := context.Background()
	issue := apitest.CreateInteractionIssue(t, handler, "SRCH", "Instrument survey", "")
	editedComment := apitest.SearchComment(t, handler, issue.Key, "alice", "A quadrant, to be reworded.")
	keptComment := apitest.SearchComment(t, handler, issue.Key, "alice", "An astrolabe nobody rewords.")
	editedMessage := searchIssueMessage(t, handler, issue.Key, "alice", "A sextant, to be reworded.")
	keptMessage := searchIssueMessage(t, handler, issue.Key, "alice", "An astrolabe message nobody rewords.")
	apitest.RequireEdit(t, "reword the comment", apitest.EditCommentAs(t, handler, editedComment,
		"The astrolabe of the comment, reworded.", nil, nil))
	apitest.RequireEdit(t, "reword the message", apitest.DispatchRequest(t, handler, http.MethodPatch,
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
		page := apitest.SearchResponse(t, handler, query)
		for key, at := range want {
			hit := apitest.SearchResultOf(page, key[0], key[1])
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

func TestSearchMeaningHitOfADeletedPostCarriesItsDeleteMark(t *testing.T) {
	t.Parallel()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{"wibbleflorp": apitest.QueryVector()}}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Embedder: embedder})
	issue := apitest.CreateInteractionIssue(t, handler, "SRCH", "Instrument survey", "Body text.")
	deletedComment := apitest.SearchComment(t, handler, issue.Key, "alice", "A remark about the quadrant, to withdraw.")
	keptComment := apitest.SearchComment(t, handler, issue.Key, "alice", "A remark about the astrolabe that stands.")
	deletedMessage := searchIssueMessage(t, handler, issue.Key, "alice", "A message about the sextant, to withdraw.")
	keptMessage := searchIssueMessage(t, handler, issue.Key, "alice", "A message about the compass that stands.")
	apitest.EmbedWindowsAs(t, database, embedder, "comment_block", "comment/"+deletedComment, apitest.AngledVector(0.9, 2))
	apitest.EmbedWindowsAs(t, database, embedder, "comment_block", "comment/"+keptComment, apitest.AngledVector(0.9, 3))
	apitest.EmbedWindowsAs(t, database, embedder, "message_block", "message/"+deletedMessage, apitest.AngledVector(0.9, 4))
	apitest.EmbedWindowsAs(t, database, embedder, "message_block", "message/"+keptMessage, apitest.AngledVector(0.9, 5))
	apitest.ProcessAllPending(t, database, embedder)
	left := map[string]string{}
	for _, ownerKey := range []string{"comment/" + deletedComment, "message/" + deletedMessage} {
		left[ownerKey] = postWindowRows(t, database, ownerKey)
	}
	const commentQuery = "q=remark&keywords_only=true"
	commentPage := apitest.SearchResponse(t, handler, commentQuery)
	for _, id := range []string{deletedComment, keptComment} {
		if hit := searchHit(t, commentPage, "comment", id); hit.DeletedAt != nil || hit.DeletedBy != nil {
			t.Fatalf("before the delete, the comment %s carries the delete mark %v by %#v", id, hit.DeletedAt, hit.DeletedBy)
		}
	}
	requireNoKeywordHit(t, handler, "q=wibbleflorp")
	messagePage := apitest.SearchResponse(t, handler, "q=wibbleflorp")
	for _, id := range []string{deletedMessage, keptMessage} {
		if hit := searchHit(t, messagePage, "message", id); hit.DeletedAt != nil || hit.DeletedBy != nil {
			t.Fatalf("before the delete, the message %s carries the delete mark %v by %#v", id, hit.DeletedAt, hit.DeletedBy)
		}
	}

	comment := apitest.DeleteThreadComment(t, handler, deletedComment, "alice")
	message := apitest.DeleteIssueMessage(t, handler, deletedMessage, "alice")
	if comment.DeletedAt == nil || message.DeletedAt == nil {
		t.Fatalf("the deletes answered no mark: comment %#v, message %#v", comment.DeletedAt, message.DeletedAt)
	}
	if cleared := apitest.SearchResponse(t, handler, commentQuery); apitest.SearchResultOf(cleared, "comment", deletedComment) != nil ||
		apitest.SearchResultOf(cleared, "comment", keptComment) == nil {
		t.Fatalf("after the delete, results = %#v, want the comment %s that stands and not the deleted %s",
			cleared.Results, keptComment, deletedComment)
	}
	writeBackPostWindows(t, database, "comment_block_state", "comment_id", deletedComment, left["comment/"+deletedComment])
	writeBackPostWindows(t, database, "message_block_state", "message_id", deletedMessage, left["message/"+deletedMessage])
	for ownerKey := range left {
		if windows := apitest.PostEmbeddingWindows(t, database, ownerKey); windows == 0 {
			t.Fatalf("%s holds no window after its windows were written back, so the tick below drops nothing", ownerKey)
		}
	}
	marks := searchkit.SearchParameters{Viewer: apitest.EveryProjectViewer}
	for _, page := range []displaymodel.SearchResponse{commentPage, messagePage} {
		if err := searchkit.ServerReadAfterPageForTest(served.Server, core.WithHeldViewerForTest(context.Background(), apitest.EveryProjectViewer), searchkit.SearchReadsAfterPageForTest(searchkit.Of(served.Server).SearchReads(marks)), marks, page.Results); err != nil {
			t.Fatalf("stamp the page answered before the delete: %v", err)
		}
	}
	if fresh := apitest.SearchResponse(t, handler, "q=wibbleflorp"); apitest.SearchResultOf(fresh, "message", deletedMessage) != nil ||
		apitest.SearchResultOf(fresh, "message", keptMessage) == nil {
		t.Fatalf("after the delete, with its windows written back, results = %#v, want the message %s that stands and not the deleted %s: a delete takes the copies of its post",
			fresh.Results, keptMessage, deletedMessage)
	}
	for _, want := range []struct {
		kind, id string
		page     displaymodel.SearchResponse
		at       *time.Time
	}{
		{"comment", deletedComment, commentPage, comment.DeletedAt},
		{"comment", keptComment, commentPage, nil},
		{"message", deletedMessage, messagePage, message.DeletedAt},
		{"message", keptMessage, messagePage, nil},
	} {
		hit := searchHit(t, want.page, want.kind, want.id)
		if want.at == nil {
			if hit.DeletedAt != nil || hit.DeletedBy != nil {
				t.Fatalf("the %s %s, which stands, carries the delete mark %v by %#v", want.kind, want.id, hit.DeletedAt, hit.DeletedBy)
			}
			continue
		}
		if hit.DeletedAt == nil || !hit.DeletedAt.Equal(*want.at) {
			t.Fatalf("the deleted %s %s's deleted_at = %v, want the delete's time %v", want.kind, want.id, hit.DeletedAt, *want.at)
		}
		if hit.DeletedBy == nil || hit.DeletedBy.Kind != "user" || hit.DeletedBy.ID != "alice" {
			t.Fatalf("the deleted %s %s's deleted_by = %#v, want the user alice, who deleted it", want.kind, want.id, hit.DeletedBy)
		}
	}

	apitest.WindowOwedItems(t, database)
	for ownerKey := range left {
		if windows := apitest.PostEmbeddingWindows(t, database, ownerKey); windows != 0 {
			t.Fatalf("%s keeps %d windows after the tick", ownerKey, windows)
		}
	}
	if after := apitest.SearchResponse(t, handler, "q=wibbleflorp"); apitest.SearchResultOf(after, "message", deletedMessage) != nil {
		t.Fatalf("after the tick, results = %#v still hold the deleted message %s", after.Results, deletedMessage)
	}
}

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

func TestDeleteDropsThePostsWindowsBeforeAnyTick(t *testing.T) {
	t.Parallel()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{"wibbleflorp": apitest.QueryVector()}}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: embedder})
	issue := apitest.CreateInteractionIssue(t, handler, "SRCH", "Instrument survey", "Body text.")
	deletedComment := apitest.SearchComment(t, handler, issue.Key, "alice", "A remark about the quadrant, to withdraw.")
	keptComment := apitest.SearchComment(t, handler, issue.Key, "alice", "A remark about the astrolabe that stands.")
	deletedMessage := searchIssueMessage(t, handler, issue.Key, "alice", "A message about the sextant, to withdraw.")
	keptMessage := searchIssueMessage(t, handler, issue.Key, "alice", "A message about the compass that stands.")
	apitest.EmbedWindowsAs(t, database, embedder, "comment_block", "comment/"+deletedComment, apitest.AngledVector(0.9, 2))
	apitest.EmbedWindowsAs(t, database, embedder, "comment_block", "comment/"+keptComment, apitest.AngledVector(0.9, 3))
	apitest.EmbedWindowsAs(t, database, embedder, "message_block", "message/"+deletedMessage, apitest.AngledVector(0.9, 4))
	apitest.EmbedWindowsAs(t, database, embedder, "message_block", "message/"+keptMessage, apitest.AngledVector(0.9, 5))
	apitest.ProcessAllPending(t, database, embedder)

	deleted := []string{"comment/" + deletedComment, "message/" + deletedMessage}
	kept := []string{"comment/" + keptComment, "message/" + keptMessage}
	requireNoKeywordHit(t, handler, "q=wibbleflorp")
	before := apitest.SearchResponse(t, handler, "q=wibbleflorp")
	for _, ownerKey := range deleted {
		if windows := apitest.PostEmbeddingWindows(t, database, ownerKey); windows == 0 {
			t.Fatalf("%s holds no window before its delete, so dropping them proves nothing", ownerKey)
		}
	}
	searchHit(t, before, "message", deletedMessage)
	searchHit(t, before, "message", keptMessage)

	apitest.DeleteThreadComment(t, handler, deletedComment, "alice")
	apitest.DeleteIssueMessage(t, handler, deletedMessage, "alice")

	for _, ownerKey := range deleted {
		if windows := apitest.PostEmbeddingWindows(t, database, ownerKey); windows != 0 {
			t.Fatalf("%s keeps %d windows after its delete answered: a meaning search reaches it until a tick drops them",
				ownerKey, windows)
		}
	}
	for _, ownerKey := range kept {
		if windows := apitest.PostEmbeddingWindows(t, database, ownerKey); windows == 0 {
			t.Fatalf("%s, which stands, holds no window after the other posts' deletes", ownerKey)
		}
	}
	after := apitest.SearchResponse(t, handler, "q=wibbleflorp")
	searchHit(t, after, "message", keptMessage)
	if hit := apitest.SearchResultOf(after, "message", deletedMessage); hit != nil {
		t.Fatalf("the meaning arm still returns the deleted message %s after its delete: %#v", deletedMessage, hit)
	}
}

func TestSearchFiltersNarrowEachLegRatherThanThePage(t *testing.T) {
	t.Parallel()
	searchFiltersNarrowEachLegRatherThanThePage(t, kindLists, contracts.SearchKindDepth)
}

// TestSearchFiltersNarrowEachLegRatherThanThePageOnTheOneKeywordList puts the filtered comment past the
// depth of the one list of DISPATCH_SEARCH_KEYWORD_LIST=one.
func TestSearchFiltersNarrowEachLegRatherThanThePageOnTheOneKeywordList(t *testing.T) {
	t.Parallel()
	searchFiltersNarrowEachLegRatherThanThePage(t, oneList, searchkit.SearchKeywordListRows)
}

func searchFiltersNarrowEachLegRatherThanThePage(t *testing.T, lists searchkit.SearchKeywordLists, depth int) {
	t.Helper()
	handler, _, _ := testserver.NewTestServer(t, serverOnLists(lists))
	issue := apitest.CreateInteractionIssue(t, handler, "SRCH", "Astrolabe survey", "")
	weakest := apitest.SearchComment(t, handler, issue.Key, "bob", "A quiet astrolabe.")
	for range depth {
		apitest.SearchComment(t, handler, issue.Key, "alice", "The astrolabe astrolabe astrolabe.")
	}

	for offset := 0; offset <= depth; offset += search.SearchMaxLimitForTest {
		page := apitest.SearchResponse(t, handler, url.Values{
			"q": {"astrolabe"}, "limit": {"50"}, "offset": {strconv.Itoa(offset)},
		}.Encode())
		if page.Reachable != depth+1 {
			t.Fatalf("reachable = %d, want %d: one comment must be past the depth its list is read to",
				page.Reachable, depth+1)
		}
		if apitest.SearchResultOf(page, "comment", weakest) != nil {
			t.Fatalf("unfiltered page at offset %d holds bob's comment %s, so the filter below proves nothing",
				offset, weakest)
		}
	}

	filtered := apitest.SearchResponse(t, handler, url.Values{"q": {"astrolabe"}, "author": {"bob"}}.Encode())
	if len(filtered.Results) != 1 || filtered.Results[0].ID != weakest {
		t.Fatalf("results = %#v, want bob's one comment %s, which the filtered leg reads", filtered.Results, weakest)
	}
}

func TestSearchRefusesAFilterItCannotRead(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	cases := map[string]string{
		"q=astrolabe&status=":                 "INVALID_STATUS",
		"q=astrolabe&status=almost":           "INVALID_STATUS",
		"q=astrolabe&status=todo&status=done": "INVALID_STATUS",
		"q=astrolabe&author=":                 "INVALID_AUTHOR",
		"q=astrolabe&author=alice&author=bob": "INVALID_AUTHOR",
		"q=astrolabe&author=two+people":       "INVALID_AUTHOR",
		"q=astrolabe&author=" + strings.Repeat("a", search.SearchAuthorMaxForTest+1): "INVALID_AUTHOR",
		"q=astrolabe&updated_since=":          "INVALID_UPDATED_SINCE",
		"q=astrolabe&updated_since=yesterday": "INVALID_UPDATED_SINCE",
		"q=astrolabe&updated_since=2026-01-01T00:00:00Z&updated_since=2026-02-01T00:00:00Z": "INVALID_UPDATED_SINCE",
	}
	for query, code := range cases {
		t.Run(query, func(t *testing.T) {
			response := apitest.SearchRequest(t, handler, query)
			if response.Code != http.StatusBadRequest {
				t.Fatalf("search %q: status=%d body=%s", query, response.Code, response.Body.String())
			}
			body := apitest.DecodeBody[struct {
				Code string `json:"code"`
			}](t, response)
			if body.Code != code {
				t.Fatalf("search %q code=%q, want %q", query, body.Code, code)
			}
		})
	}
	whole := apitest.SearchRequest(t, handler, url.Values{
		"q": {"astrolabe"}, "status": {"triage"}, "author": {"alice"},
		"updated_since": {"2026-01-01T00:00:00Z"},
	}.Encode())
	if whole.Code != http.StatusOK {
		t.Fatalf("every filter at a value it accepts: status=%d body=%s", whole.Code, whole.Body.String())
	}
}

func TestSearchAnswersHowItReadTheWordsAndWhatItNarrowed(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateInteractionIssue(t, handler, "SRCH", "Astrolabe survey", "")

	read := apitest.SearchResponse(t, handler, url.Values{"q": {`"navigation instruments" OR astrolabe -sextant`}}.Encode())
	want := []string{contracts.SearchOperatorPhrase, contracts.SearchOperatorOr, contracts.SearchOperatorExclude}
	if !slices.Equal(read.Query.Operators, want) {
		t.Fatalf("query operators = %v, want %v", read.Query.Operators, want)
	}

	plain := apitest.SearchResponse(t, handler, "q=astrolabe")
	if len(plain.Query.Operators) != 0 {
		t.Fatalf("query reading = %#v, want no operator", plain.Query)
	}
	if plain.Filters != (model.SearchFilters{}) {
		t.Fatalf("filters = %#v, want none: the request named none", plain.Filters)
	}

	const since = "2026-01-01T00:00:00Z"
	narrowed := apitest.SearchResponse(t, handler, url.Values{
		"q": {"astrolabe"}, "project": {"SRCH"}, "status": {"triage"}, "author": {"alice"}, "updated_since": {since},
	}.Encode())
	wantFilters := model.SearchFilters{Project: "SRCH", Status: "triage", Author: "alice", UpdatedSince: since}
	if narrowed.Filters != wantFilters {
		t.Fatalf("filters = %#v, want %#v", narrowed.Filters, wantFilters)
	}
}

func TestASearchPageHoldsAHitWithOneLongBlock(t *testing.T) {
	t.Parallel()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{"wibbleflorp": apitest.QueryVector()}}
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Embedder: embedder})
	caller := testserver.NewBrokerCaller(t)
	rig.Broker.Says("search-daemon", testserver.LiveDaemonTokenOf(caller.Jkt, "SRCH"))
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "SRCH", "Instrument survey", "Body text.")

	const consonants = "bcdfghjklmnpqrtv"
	const paragraphs, wordsEach, addressesEach, shortItems = 30, 3000, 140, 7600
	var list strings.Builder
	list.Grow(1 << 20)
	list.WriteString("- wibbleflorp\n\n")
	var word [8]byte
	for paragraph := range paragraphs {
		list.WriteString("- ")
		for at := range wordsEach {
			n := paragraph*wordsEach + at
			for pos := 7; pos >= 0; pos-- {
				word[pos] = consonants[n&15]
				n >>= 4
			}
			list.Write(word[:])
			list.WriteByte(' ')
		}
		list.WriteString("\n\n- " + strings.Repeat("<dispatch://role/a> ", addressesEach) + "\n\n")
	}
	list.WriteString(strings.Repeat("- a\n", shortItems))
	raw := list.String() + "\n```\ncode\n\n<!-- legion-outbox:7 -->"
	stored := strings.ReplaceAll(raw, "dispatch://", `dispatch\://`)
	if parts, whole := len(itemblocks.Split(raw)), len(itemblocks.Split(stored)); parts <= 2 || whole != 2 {
		t.Fatalf("the raw text has %d blocks and the stored one %d, want more than 2 and the list with its code", parts, whole)
	}
	posted := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v2/issues/"+issue.Key+"/notice-comments", "search-daemon", map[string]any{
		"body":  raw,
		"actor": model.Actor{Kind: "session", ID: "legion-daemon:SRCH"},
	}))
	if posted.Code != http.StatusCreated {
		t.Fatalf("post notice: status=%d body=%.300s", posted.Code, posted.Body.String())
	}
	notice := apitest.DecodeBody[model.Comment](t, posted)
	if notice.Body != stored {
		t.Fatalf("the notice is stored with %d bytes, want the %d expected ones", len(notice.Body), len(stored))
	}
	var block string
	if err := rig.Database.Pool.QueryRow(context.Background(),
		`select block_id from comment_block_texts where comment_id = $1 order by length(text) desc limit 1`, notice.ID).Scan(&block); err != nil {
		t.Fatalf("read long comment block id: %v", err)
	}
	if _, err := rig.Database.Pool.Exec(context.Background(),
		`select to_tsvector('english', search_text(text)) from comment_block_texts where comment_id = $1 and block_id = $2`, notice.ID, block); err == nil {
		t.Fatal("the uncut block fits in one tsvector, so this notice does not exercise the Postgres limit")
	}

	otherComment := apitest.SearchComment(t, rig.Handler, issue.Key, "alice", "A remark about the wibbleflorp that stands.")
	crowdOneItemsWindows(t, rig.Database, embedder, "comment", "comment/"+notice.ID, "SRCH", 1, apitest.AngledVector(0.9, 2), block)

	page := apitest.SearchResponse(t, rig.Handler, "q=wibbleflorp")
	if page.Degraded != "" {
		t.Fatalf("Degraded = %q, want empty", page.Degraded)
	}
	hit := searchHit(t, page, "comment", notice.ID)
	if hit.BlockID == nil || *hit.BlockID != block {
		t.Fatalf("notice hit block_id = %v, want %q", hit.BlockID, block)
	}
	searchHit(t, page, "comment", otherComment)
}
