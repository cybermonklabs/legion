package api

import (
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	makeSearchProjectPrivate(t, database, deps, "HUSH")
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

// A last word that an item the reader may read holds starts no title when the read's hits miss
// that item, and a last word that only an item the reader may not read holds starts titles just
// as if that item did not exist (dispatch://INFRA-4896, dispatch://INFRA-7302). The read keeps
// contracts.SearchKindDepth hits of each kind, and 110 short comments that hold "zephyr" beat the
// long comment that holds "hawsepi" and "hawsepz" once each, so no hit holds either word.
// "zephyr hawsep", which no item holds, raises the hawsepipe issue to the top; "zephyr hawsepi"
// must answer as "zephyr hawsepz", which no title starts, does. bob may not read HUSH, so its
// comment that holds "lanyar" leaves his answer for "quill lanyar" as it was before the comment:
// the lanyards issue, whose title starts the word, leads the comment that holds quill thrice.
// alice, who reads HUSH's comment, finds it. The answers compared hold no two rows that score
// alike, as a write may reorder those.
func TestALastWordThatTheReadsHitsMissOrTheReaderMayNotReadIsReadAsBefore(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	createTestProject(t, handler, "MISSES", "HUSH")
	hawsepipe := createSearchIssue(t, handler, "MISSES", "Zephyr hawsepipe", "Nothing of note.")
	lanyards := createSearchIssue(t, handler, "MISSES", "Quill lanyards", "Nothing of note.")
	host := createSearchIssue(t, handler, "MISSES", "Weekly crew log", "Nothing of note.")
	long := searchComment(t, handler, host, "alice", "Hawsepi hawsepz "+strings.Repeat("filler ", 2000))
	quill := searchComment(t, handler, host, "alice", "Quill quill quill.")
	for i := range contracts.SearchKindDepth + 10 {
		searchComment(t, handler, host, "alice", fmt.Sprintf("Zephyr zephyr zephyr %d.", i))
	}
	for i := range 60 {
		searchComment(t, handler, host, "alice", fmt.Sprintf("Crew rota %d.", i))
	}
	sealed := createSearchIssue(t, handler, "HUSH", "Sealed crew log", "Nothing of note.")
	makeSearchProjectPrivate(t, database, deps, "HUSH")
	search := func(login, query string) displaymodel.SearchResponse {
		t.Helper()
		values := url.Values{"q": {query}, "keywords_only": {"true"}}
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/search?"+values.Encode(), nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("%s's search for %s answered %d: %s", login, query, response.Code, response.Body.String())
		}
		body := decodeBody[displaymodel.SearchResponse](t, response)
		body.TookMS, body.SearchID = 0, ""
		return body
	}

	viewer, err := access.Resolve(t.Context(), database.Pool, model.BrowserActor("alice"))
	if err != nil {
		t.Fatalf("resolve alice: %v", err)
	}
	parameters := searchParameters{text: "zephyr hawsepi", who: model.Actor{Kind: "user", ID: "alice"}, viewer: viewer}
	for path := range searchBM25Paths {
		read := bm25ReadAnswerOf(t, t.Context(), database, searchKinds(0).statements().bm25Read[path], path, parameters)
		comments := 0
		for i, id := range read.ids {
			if read.kinds[i] == "comment" {
				comments++
			}
			if id == long {
				t.Fatalf("the %s read for zephyr hawsepi holds the long comment %s; want it missed, below %d better comments", path, long, contracts.SearchKindDepth)
			}
		}
		if comments < contracts.SearchKindDepth {
			t.Fatalf("the %s read for zephyr hawsepi holds %d comments; want %d, so that it misses the long comment", path, comments, contracts.SearchKindDepth)
		}
	}
	if hits := kindAndIDOf(search("alice", "zephyr hawsep").Results); len(hits) == 0 || hits[0] != "issue/"+hawsepipe {
		t.Fatalf("the answer for zephyr hawsep is %v; want %s first, whose title starts hawsep, which no item holds", hits, hawsepipe)
	}
	if change := searchAnswerChange(search("alice", "zephyr hawsepi"), search("alice", "zephyr hawsepz")); change != "" {
		t.Errorf("the answer for zephyr hawsepi differs from the answer for zephyr hawsepz, which no title starts: %s; want them alike, as the long comment holds both words", change)
	}

	before := search("bob", "quill lanyar")
	if hits := kindAndIDOf(before.Results); !slices.Equal(hits, []string{"issue/" + lanyards, "comment/" + quill}) {
		t.Fatalf("bob's answer for quill lanyar is %v; want %s, whose title starts lanyar, and then %s", hits, lanyards, quill)
	}
	comment := searchComment(t, handler, sealed, "alice", "Check the lanyar tally.")
	if change := searchAnswerChange(search("bob", "quill lanyar"), before); change != "" {
		t.Errorf("bob's answer for quill lanyar changed once HUSH's comment holds lanyar: %s; want it as it was, as he may not read HUSH", change)
	}
	if hits := kindAndIDOf(search("alice", "quill lanyar").Results); !slices.Contains(hits, "comment/"+comment) {
		t.Errorf("alice's answer for quill lanyar is %v; want HUSH's comment %s on it, which holds lanyar", hits, comment)
	}
}

// searchAnswerChange names the first part in which got differs from want, or is "" when they are
// alike in full.
func searchAnswerChange(got, want displaymodel.SearchResponse) string {
	if len(got.Results) != len(want.Results) {
		return fmt.Sprintf("its results are %v, not %v", kindAndIDOf(got.Results), kindAndIDOf(want.Results))
	}
	for i := range got.Results {
		if !reflect.DeepEqual(got.Results[i], want.Results[i]) {
			return fmt.Sprintf("result %d is %+v, not %+v", i, got.Results[i], want.Results[i])
		}
	}
	got.Results, want.Results = nil, nil
	if !reflect.DeepEqual(got, want) {
		return fmt.Sprintf("it is %+v, not %+v", got, want)
	}
	return ""
}

func makeSearchProjectPrivate(t *testing.T, database *store.Store, deps Deps, project string) {
	t.Helper()
	by := model.Actor{Kind: "user", ID: "alice"}
	accessWrite(t, database, "make "+project+" private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, deps.Events, project, by.ID, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, deps.Events, project, model.ProjectPrivate, by)
		return err
	})
}
