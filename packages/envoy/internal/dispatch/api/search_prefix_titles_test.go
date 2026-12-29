package api

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A caller who has typed only the start of a word gets the issues whose titles start it
// (dispatch://INFRA-4896): no item holds the word "comman", so the last word is read as the start
// of a word in issue titles, for a person and an agent alike. The title that fits best leads:
// "command" is a shorter word than "commander", so the older issue leads the newer one.
func TestAnUnfinishedLastWordFindsTheTitlesItStarts(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	createTestProject(t, handler, "PREFIX")
	bar := createSearchIssue(t, handler, "PREFIX", "The command bar", "Where a person types.")
	commander := createSearchIssue(t, handler, "PREFIX", "Commander of the night watch", "Nothing of note.")
	createSearchIssue(t, handler, "PREFIX", "Harbour logbook", "Nothing of note.")
	for _, mode := range []string{"true", "false"} {
		body := searchResponse(t, handler, url.Values{"q": {"comman"}, "keywords_only": {mode}}.Encode())
		hits := kindAndIDOf(body.Results)
		if want := []string{"issue/" + bar, "issue/" + commander}; len(hits) < 2 || !slices.Equal(hits[:2], want) {
			t.Fatalf("keywords_only=%s: the page for comman is %v; want %v first", mode, hits, want)
		}
		if snippet := body.Results[0].Snippet; snippet != "The command bar" {
			t.Errorf("keywords_only=%s: the snippet of %s is %q; want its plain title", mode, bar, snippet)
		}
		if mode == "true" && (len(hits) != 2 || body.Total != 2) {
			t.Errorf("keywords_only=true: the page for comman is %v with total %d; want the two issues and a total of 2", hits, body.Total)
		}
		for offset := range len(hits) {
			one := searchHits(t, handler, url.Values{"q": {"comman"}, "keywords_only": {mode}, "limit": {"1"}, "offset": {strconv.Itoa(offset)}})
			if !slices.Equal(one, hits[offset:offset+1]) {
				t.Errorf("keywords_only=%s: the page of one hit at offset %d is %v; want %s, the whole page's hit there", mode, offset, one, hits[offset])
			}
		}
	}
	if hits := searchHits(t, handler, url.Values{"q": {"command ba"}, "keywords_only": {"true"}}); !slices.Contains(hits, "issue/"+bar) {
		t.Errorf("the page for command ba is %v; want %s on it, whose title holds command", hits, bar)
	}
	for query, want := range map[string][]string{
		"bar comman": {"issue/" + bar},
		"the comman": {"issue/" + bar, "issue/" + commander},
	} {
		if hits := searchHits(t, handler, url.Values{"q": {query}, "keywords_only": {"true"}}); !slices.Equal(hits, want) {
			t.Errorf("the page for %q is %v; want %v: a title must hold each earlier word that is not a common word", query, hits, want)
		}
	}
	agent := sessionRequest(t, handler, http.MethodGet, "/api/v1/search?"+url.Values{"q": {"comman"}, "keywords_only": {"true"}}.Encode(), nil)
	if agent.Code != http.StatusOK {
		t.Fatalf("an agent's search answered %d: %s", agent.Code, agent.Body.String())
	}
	if hits := kindAndIDOf(decodeBody[displaymodel.SearchResponse](t, agent).Results); !slices.Equal(hits, []string{"issue/" + bar, "issue/" + commander}) {
		t.Errorf("an agent's page for comman is %v; want %s and then %s, as a person's", hits, bar, commander)
	}
	older := createSearchIssue(t, handler, "PREFIX", "Lanyard splice", "Nothing of note.")
	newer := createSearchIssue(t, handler, "PREFIX", "Lanyard splice", "Nothing of note.")
	if hits := searchHits(t, handler, url.Values{"q": {"lanya"}, "keywords_only": {"true"}}); !slices.Equal(hits, []string{"issue/" + newer, "issue/" + older}) {
		t.Errorf("the page for lanya is %v; want the newer of two equal titles first: %s, then %s", hits, newer, older)
	}
	runner := createSearchIssue(t, handler, "PREFIX", "Runner rota", "Nothing of note.")
	queryable := createSearchIssue(t, handler, "PREFIX", "Queryable ledger", "Nothing of note.")
	for query, want := range map[string]string{"runs": runner, "query": queryable} {
		if hits := searchHits(t, handler, url.Values{"q": {query}, "keywords_only": {"true"}}); !slices.Equal(hits, []string{"issue/" + want}) {
			t.Errorf("the page for %s is %v; want %s: runner starts with run, the stem of runs, and queryable with query, whose stem is queri", query, hits, want)
		}
	}
}

// A last word that an item holds, a common word, a word of fewer than three characters or with a
// character that is neither a letter nor a digit, and an operator each read the query as before:
// none of them adds an issue by the start of a word. "dirigible gangwa" raises the gangway, whose
// title starts gangwa, above the newer hangar; "dirigible OR gangwa" and the phrase, which no item
// holds, leave the newer first, as no title list raises the gangway. An item the search leaves out
// holds no word: bob's comment is no hit of a search of alice's records, so hawsep starts the
// ledger's title there. "moved" is a word of the text that hides an issue in a status comment, so
// the whole test is made, and no item holds it. A document's name is no item's text, yet a name
// that holds every word makes a title hit, and that holds the last word too: "mooring bollar"
// gives the bollards issue the rank that "mooring bollarz", which no name holds, gives it.
func TestALastWordThatAnItemHoldsOrAnOperatorStartsNoTitle(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	createTestProject(t, handler, "HOLDS")
	ledger := createSearchIssue(t, handler, "HOLDS", "The hawsepipe ledger", "Nothing of note.")
	host := createSearchIssue(t, handler, "HOLDS", "Weekly crew log", "Nothing of note.")
	comment := searchComment(t, handler, host, "bob", "Check the hawsep tally.")
	bollards := createSearchIssue(t, handler, "HOLDS", "Mooring bollards", "Nothing of note.")
	createProjectDocument(t, handler, "HOLDS", "Mooring bollar plan", "The mooring diagram.")
	gangway := createSearchIssue(t, handler, "HOLDS", "Dirigible gangway", "Nothing of note.")
	hangar := createSearchIssue(t, handler, "HOLDS", "Dirigible hangar", "Nothing of note.")
	movement := createSearchIssue(t, handler, "HOLDS", "Movement log", "Nothing of note.")
	cases := []struct {
		query string
		want  []string
	}{
		{"hawsepi", []string{"issue/" + ledger}},
		{"moved", []string{"issue/" + movement}},
		{"haw", []string{"issue/" + ledger}},
		{"hawsep", []string{"comment/" + comment}},
		{"ha", nil},
		{"the", nil},
		{"we-ha", nil},
		{`"hawsepi"`, nil},
		{"haw -zeppelin", nil},
		{"dirigible gangwa", []string{"issue/" + gangway, "issue/" + hangar}},
		{"dirigible OR gangwa", []string{"issue/" + hangar, "issue/" + gangway}},
		{`"dirigible gangwa"`, []string{"issue/" + hangar, "issue/" + gangway}},
		{`"hawsep hawsepi"`, []string{"comment/" + comment}},
	}
	for _, row := range cases {
		if hits := searchHits(t, handler, url.Values{"q": {row.query}, "keywords_only": {"true"}}); !slices.Equal(hits, row.want) {
			t.Errorf("the page for %s is %v; want %v", row.query, hits, row.want)
		}
	}
	authored := url.Values{"q": {"hawsep"}, "author": {"alice"}, "keywords_only": {"true"}}
	if hits := searchHits(t, handler, authored); !slices.Equal(hits, []string{"issue/" + ledger}) {
		t.Errorf("the page for hawsep by alice is %v; want %s: only bob's comment holds hawsep, and the search leaves it out", hits, ledger)
	}
	rankOf := func(query string) float64 {
		t.Helper()
		body := searchResponse(t, handler, url.Values{"q": {query}, "keywords_only": {"true"}}.Encode())
		result := searchResultOf(body, "issue", bollards)
		if result == nil {
			t.Fatalf("the page for %s is %v; want %s on it, whose title holds mooring", query, kindAndIDOf(body.Results), bollards)
		}
		return result.Rank
	}
	if named, unnamed := rankOf("mooring bollar"), rankOf("mooring bollarz"); named != unnamed {
		t.Errorf("%s ranks %g for mooring bollar and %g for mooring bollarz; want one rank, since a document's name holds bollar", bollards, named, unnamed)
	}
}

// The issues a last word's start finds obey every condition an ordinary issue hit obeys, and an
// item the reader may not read neither appears nor decides whether the start is read: bob may not
// read HUSH, so its comment that holds "comman" leaves his search reading the word as a start,
// while alice, who reads that comment, finds the comment and no title. "moved", a word of the text
// that hides an issue in a status comment, takes the whole test, and the comment leaves it alone
// too.
func TestAnUnfinishedLastWordKeepsTheSearchsFilters(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	createTestProject(t, handler, "OPENS", "HUSH")
	open := createSearchIssue(t, handler, "OPENS", "The command bar", "Where a person types.")
	movement := createSearchIssue(t, handler, "OPENS", "Movement log", "Nothing of note.")
	hidden := createSearchIssue(t, handler, "HUSH", "The command bar", "Where a person types.")
	comment := searchComment(t, handler, hidden, "alice", "Check the comman tally, which moved.")
	by := model.Actor{Kind: "user", ID: "alice"}
	accessWrite(t, database, "make HUSH private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, deps.Events, "HUSH", by.ID, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, deps.Events, "HUSH", model.ProjectPrivate, by)
		return err
	})
	search := func(login string, values url.Values) displaymodel.SearchResponse {
		t.Helper()
		values.Set("keywords_only", "true")
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/search?"+values.Encode(), nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("%s's search %s answered %d: %s", login, values.Encode(), response.Code, response.Body.String())
		}
		return decodeBody[displaymodel.SearchResponse](t, response)
	}
	bobs := search("bob", url.Values{"q": {"comman"}})
	if hits := kindAndIDOf(bobs.Results); !slices.Equal(hits, []string{"issue/" + open}) || bobs.Total != 1 {
		t.Fatalf("bob's page for comman is %v with total %d; want only %s, never %s of HUSH", hits, bobs.Total, open, hidden)
	}
	if hits := kindAndIDOf(search("alice", url.Values{"q": {"comman"}}).Results); !slices.Equal(hits, []string{"comment/" + comment}) {
		t.Errorf("alice's page for comman is %v; want only the comment that holds the word", hits)
	}
	if hits := kindAndIDOf(search("bob", url.Values{"q": {"moved"}}).Results); !slices.Equal(hits, []string{"issue/" + movement}) {
		t.Errorf("bob's page for moved is %v; want only %s, as HUSH's comment, which holds moved, is not his to read", hits, movement)
	}
	if hits := kindAndIDOf(search("alice", url.Values{"q": {"moved"}}).Results); !slices.Equal(hits, []string{"comment/" + comment}) {
		t.Errorf("alice's page for moved is %v; want only the comment that holds the word", hits)
	}
	if hits := kindAndIDOf(search("alice", url.Values{"q": {"comman"}, "kind": {"issue"}}).Results); !slices.Equal(hits, []string{"issue/" + hidden, "issue/" + open}) {
		t.Errorf("alice's page for comman of issues is %v; want %s and then %s: no issue holds comman, and the search leaves the comment out", hits, hidden, open)
	}
	status := bobs.Results[0].Owner.Status
	cases := []struct {
		values url.Values
		want   []string
	}{
		{url.Values{"status": {status}}, []string{"issue/" + open}},
		{url.Values{"status": {"done"}}, nil},
		{url.Values{"author": {"alice"}}, []string{"issue/" + open}},
		{url.Values{"author": {"bob"}}, nil},
		{url.Values{"project": {"OPENS"}}, []string{"issue/" + open}},
		{url.Values{"project": {"HUSH"}}, nil},
		{url.Values{"kind": {"issue"}}, []string{"issue/" + open}},
		{url.Values{"kind": {"comment"}}, nil},
		{url.Values{"updated_since": {"2999-01-01T00:00:00Z"}}, nil},
	}
	for _, row := range cases {
		row.values.Set("q", "comman")
		if hits := kindAndIDOf(search("bob", row.values).Results); !slices.Equal(hits, row.want) {
			t.Errorf("bob's page for %s is %v; want %v", row.values.Encode(), hits, row.want)
		}
	}
}
