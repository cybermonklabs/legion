//go:build testhooks

package search_test

import (
	"cmp"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type keyAnswer struct {
	Results     []displaymodel.SearchResult `json:"results"`
	Items       []displaymodel.SearchResult `json:"items"`
	Total       int                         `json:"total"`
	Reachable   int                         `json:"reachable"`
	TotalCapped bool                        `json:"total_capped"`
	Degraded    string                      `json:"degraded"`
	SearchID    string                      `json:"search_id"`
	Query       map[string]any              `json:"query"`
}

func readKeyAnswer(t *testing.T, response *httptest.ResponseRecorder) keyAnswer {
	t.Helper()
	apitest.Succeeded(t, "search for a key", response)
	return apitest.DecodeBody[keyAnswer](t, response)
}

func searchForKey(t *testing.T, handler http.Handler, login, path string, query url.Values) keyAnswer {
	t.Helper()
	return readKeyAnswer(t, apitest.DispatchRequest(t, handler, http.MethodGet, path+"?"+query.Encode(), nil, login))
}

func (a keyAnswer) hits() []displaymodel.SearchResult { return slices.Concat(a.Results, a.Items) }

func (a keyAnswer) nodes() []string {
	nodes := []string{}
	for _, hit := range a.hits() {
		nodes = append(nodes, hit.Kind+" "+hit.ID)
	}
	return nodes
}

func (a keyAnswer) record(t *testing.T, database *store.Store, served *api.ServerForTest) testserver.StoredSearchRecord {
	t.Helper()
	testserver.AwaitBackgroundWrites(t, served)
	return oneSearchRecord(t, database, "id = $1::uuid", a.SearchID)
}

func (a keyAnswer) require(t *testing.T, want []string, total int, capped bool) {
	t.Helper()
	if got := a.nodes(); !slices.Equal(got, want) {
		t.Errorf("the search lists\n\t%q\nwant\n\t%q", got, want)
	}
	if a.Total != total || a.Reachable != total || a.TotalCapped != capped || a.Degraded != "" {
		t.Errorf("total %d, reachable %d, capped %t, degraded %q; want %d of each, capped %t, not degraded",
			a.Total, a.Reachable, a.TotalCapped, a.Degraded, total, capped)
	}
}

func TestASearchForOnlyAKeyListsTheIssueThenWhatReferencesItWithoutTheModel(t *testing.T) {
	t.Parallel()
	embedder := &apitest.FakeEmbedder{}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Settle: time.Hour, Embedder: embedder})
	cited := apitest.CreateInteractionIssue(t, handler, "SRCH", "Navigation instruments", "").Key
	apitest.SearchComment(t, handler, cited, "alice", "The issue's own comment cites "+cited+".")
	other := apitest.CreateSearchIssue(t, handler, "SRCH", cited+" follow-up", "")
	edited := apitest.SearchComment(t, handler, other, "alice", "It cites nothing yet.")
	document := apitest.UploadDocument(t, handler, "/api/v1/issues/"+other, "notes.md", "It rests on "+cited+".\n").Artifact.ID
	waiting := apitest.SearchComment(t, handler, other, "alice", "It waits for "+cited+".")
	apitest.SearchComment(t, handler, other, "alice", "It writes `"+cited+"` as code.")
	apitest.SearchComment(t, handler, other, "alice", "It holds the number 1 alone.")
	apitest.SearchComment(t, handler, other, "alice", "It holds SRCH alone.")
	apitest.Succeeded(t, "edit the oldest comment to cite the issue", apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+edited,
		map[string]any{"body": "It cites " + cited + " now."}, "alice"))
	asked := func() int {
		embedder.CallsMu.Lock()
		defer embedder.CallsMu.Unlock()
		return embedder.Calls
	}
	before := asked()

	searchForKey(t, handler, "alice", "/api/v1/search", url.Values{"q": {other}}).require(t, []string{"issue " + other}, 1, false)
	want := []string{"issue " + cited, "comment " + edited, "comment " + waiting, "document " + document}
	for _, text := range []string{cited, strings.ToLower(cited)} {
		for _, path := range []string{"/api/v1/search", "/api/v1/search/results", "/api/v2/search-results", searchListPath} {
			t.Run(path+" "+text, func(t *testing.T) {
				answer := searchForKey(t, handler, "alice", path, url.Values{"q": {text}})
				answer.require(t, want, len(want), false)
				if !slices.IsSortedFunc(answer.hits(), func(a, b displaymodel.SearchResult) int { return cmp.Compare(b.Rank, a.Rank) }) {
					t.Errorf("the ranks of %+v do not fall in the order of the list", answer.hits())
				}
				if operators, ok := answer.Query["operators"].([]any); !ok || len(operators) != 0 {
					t.Errorf("the answer's query is %v, want no text operator", answer.Query)
				}
				record := answer.record(t, database, served)
				if steps := searchStepNames(record.Steps); record.Shape != searchkit.SearchShapeReferences ||
					!slices.Equal(steps, []string{searchkit.SearchStepKeysForTest, searchkit.SearchStepReferencesForTest, searchkit.SearchStepPostMarksForTest, searchkit.SearchStepDisplayForTest}) {
					t.Errorf("the record's shape is %s with the steps %v, want a read of the key and of its references alone", record.Shape, steps)
				}
			})
		}
	}
	if calls := asked() - before; calls != 0 {
		t.Errorf("the searches for a key alone asked the embedding model %d times, want none", calls)
	}
	searchForKey(t, handler, "alice", "/api/v1/search", url.Values{"q": {cited + " follow-up"}})
	if asked() == before {
		t.Error("control: a search for a key and a word asked the embedding model nothing")
	}
}

func TestASearchForOnlyAKeyPagesToItsThousandthItem(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	cited := apitest.CreateInteractionIssue(t, handler, "KEYS", "Navigation", "").Key
	other := apitest.CreateSearchIssue(t, handler, "KEYS", "Calibration", "")
	ask := apitest.CreateReferenceAPIAsk(t, handler, cited, "Which way does it go?").ID
	const items = 1100
	var ids []string
	if err := database.Pool.QueryRow(t.Context(), `select array_agg(gen_random_uuid()::text) from generate_series(1, $1::int)`, items).Scan(&ids); err != nil {
		t.Fatalf("draw the ids of %d comments: %v", items, err)
	}
	apitest.SeedExec(t, database, "comments that cite the issue and its ask", `
		insert into comments (id, issue_key, author, body)
		select seeded.id::uuid, $2, $3::jsonb, 'It cites ' || $4 || ' and dispatch://' || $4 || '/ask/' || $5 || '.'
		from unnest($1::text[]) as seeded(id)`, ids, other, apitest.IdPrefixAuthor, cited, ask)
	apitest.SeedExec(t, database, "a newer and an older reference of each comment", `
		insert into refs (from_kind, from_id, to_kind, to_id, created_at)
		select 'comment', seeded.id, target.kind, target.id,
		       now() - make_interval(mins => seeded.n::int + case when (seeded.n % 2 = 0) = (target.kind = 'ask') then 0 else 10000 end)
		from unnest($1::text[]) with ordinality as seeded(id, n)
		cross join (values ('issue', $2), ('ask', $3)) as target(kind, id)`, ids, cited, ask)

	want := []string{"issue " + cited}
	for _, id := range ids[:999] {
		want = append(want, "comment "+id)
	}
	for offset := 0; offset <= 1000; offset += 50 {
		page := searchForKey(t, handler, "alice", "/api/v2/search-results", url.Values{"q": {cited}, "limit": {"50"}, "offset": {strconv.Itoa(offset)}})
		page.require(t, want[offset:min(offset+50, len(want))], 1000, true)
	}
}

func TestASearchForOnlyAKeyShowsNothingItsReaderMayNotRead(t *testing.T) {
	t.Parallel()
	if !testserver.InAProcessWhoseGateKeeps(t, 3*time.Minute, searchkit.SearchRowNodeKinds...) {
		return
	}
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	cited := apitest.CreateInteractionIssue(t, handler, "KEYS", "Navigation", "").Key
	other := apitest.CreateSearchIssue(t, handler, "KEYS", "Calibration", "")
	reserved := apitest.CreateSearchIssue(t, handler, "KEYS", "Soundings", "")
	vault := apitest.CreateInteractionIssue(t, handler, "VAULT", "Charts", "").Key
	ask := apitest.CreateReferenceAPIAsk(t, handler, cited, "Which way does it go?").ID
	testserver.SeedMember(t, database, deps, "bob", "full", "")
	testserver.MakeProjectPrivate(t, database, deps, "VAULT")
	apitest.ReserveForItsAuthor(t, database, "ask", ask)
	apitest.ReserveForItsAuthor(t, database, "issue", reserved)
	comment := func(issue, body string) string {
		t.Helper()
		return apitest.SearchComment(t, handler, issue, "alice", body)
	}
	search := func(login, text string) keyAnswer {
		t.Helper()
		return searchForKey(t, handler, login, "/api/v1/search", url.Values{"q": {text}})
	}
	issue, askRef := "issue "+cited, "dispatch://"+cited+"/ask/"+ask

	older := comment(other, "It cites "+cited+".")
	newer := comment(other, "It also cites "+cited+".")
	readable := []string{issue, "comment " + newer, "comment " + older}
	search("bob", cited).require(t, readable, 3, false)

	inVault := comment(vault, "It cites "+cited+".")
	private := comment(other, "It cites "+cited+" for its author.")
	apitest.ReserveForItsAuthor(t, database, "comment", private)
	throughAsk := comment(other, "It cites "+askRef+" alone.")
	apitest.Succeeded(t, "cite the author-only ask in the older comment", apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+older,
		map[string]any{"body": "It cites " + cited + " and " + askRef + "."}, "alice"))
	search("alice", cited).require(t, []string{issue, "comment " + older, "comment " + throughAsk, "comment " + private, "comment " + inVault, "comment " + newer}, 6, false)
	search("bob", cited).require(t, readable, 3, false)

	if response := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v1/comments/"+inVault, nil, "alice"); response.Code/100 != 2 {
		t.Fatalf("delete the private project's comment: status=%d body=%s", response.Code, response.Body.String())
	}
	search("alice", cited).require(t, []string{issue, "comment " + older, "comment " + throughAsk, "comment " + private, "comment " + newer}, 5, false)
	search("bob", cited).require(t, readable, 3, false)

	const missing = "KEYS-404"
	comment(other, "It cites "+missing+".")
	citesReserved := comment(other, "It cites "+reserved+".")
	search("alice", reserved).require(t, []string{"issue " + reserved, "comment " + citesReserved}, 2, false)
	for _, text := range []string{missing, reserved} {
		answer := search("bob", text)
		answer.require(t, []string{}, 0, false)
		record := answer.record(t, database, served)
		if steps := searchStepNames(record.Steps); record.Shape != searchkit.SearchShapeReferences || !slices.Equal(steps, []string{searchkit.SearchStepKeysForTest}) {
			t.Errorf("%s: the record's shape is %s with the steps %v, want the read of the key alone", text, record.Shape, steps)
		}
	}
}

func TestAKeyOfAProjectItsReaderMayNotReadSearchesAsOneOfNoProject(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Settle: time.Hour, Embedder: &apitest.FakeEmbedder{}})
	open := apitest.CreateInteractionIssue(t, handler, "KEYS", "Navigation", "").Key
	hidden := apitest.CreateInteractionIssue(t, handler, "VAULT", "Charts", "").Key
	const absent = "VALET-1"
	comment := apitest.SearchComment(t, handler, open, "alice", "It stands between "+hidden+" and "+absent+".")
	testserver.SeedMember(t, database, deps, "bob", "full", "")
	testserver.MakeProjectPrivate(t, database, deps, "VAULT")
	search := func(login, text string) (keyAnswer, testserver.StoredSearchRecord) {
		t.Helper()
		answer := searchForKey(t, handler, login, "/api/v1/search", url.Values{"q": {text}})
		return answer, answer.record(t, database, served)
	}

	owner, ownerRecord := search("alice", hidden)
	owner.require(t, []string{"issue " + hidden, "comment " + comment}, 2, false)
	if ownerRecord.Shape != searchkit.SearchShapeReferences {
		t.Errorf("the shape of the owner's search is %s, want %s", ownerRecord.Shape, searchkit.SearchShapeReferences)
	}
	got, gotRecord := search("bob", hidden)
	want, wantRecord := search("bob", absent)
	if !slices.Equal(got.nodes(), want.nodes()) || !slices.Contains(got.nodes(), "comment "+comment) ||
		got.Total != want.Total || got.Reachable != want.Reachable || got.TotalCapped != want.TotalCapped || got.Degraded != want.Degraded {
		t.Errorf("the key of a hidden project answers %q with %d of %d, and the key of no project %q with %d of %d; want the same, with the comment that holds both",
			got.nodes(), got.Reachable, got.Total, want.nodes(), want.Reachable, want.Total)
	}
	gotSteps, wantSteps := searchStepNames(gotRecord.Steps), searchStepNames(wantRecord.Steps)
	if gotRecord.Shape != wantRecord.Shape || !slices.Equal(gotSteps, wantSteps) || !slices.Contains(gotSteps, searchkit.SearchStepStatementForTest) {
		t.Errorf("the key of a hidden project runs %s %v, and the key of no project %s %v; want the same full search",
			gotRecord.Shape, gotSteps, wantRecord.Shape, wantSteps)
	}
}

func TestASearchForOnlyAKeyAppliesEachFilter(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	cited := apitest.CreateInteractionIssue(t, handler, "KEYS", "Navigation", "").Key
	other := apitest.CreateSearchIssue(t, handler, "KEYS", "Calibration", "")
	done := apitest.CreateSearchIssue(t, handler, "KEYS", "Soundings", "")
	elsewhere := apitest.CreateInteractionIssue(t, handler, "OTHR", "Charts", "").Key
	third := apitest.CreateInteractionIssue(t, handler, "THRD", "Tides", "").Key
	apitest.Succeeded(t, "close an issue", apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+done, map[string]string{"status": "done"}, "alice"))
	body := "It cites " + cited + "."
	issue := "issue " + cited
	early := "comment " + apitest.SearchComment(t, handler, other, "alice", body)
	between := apitest.DatabaseClock(t, database).Format(time.RFC3339Nano)
	ask := "ask " + apitest.CreateSearchAsk(t, handler, other, body, "Yes", "No")
	bobs := "comment " + apitest.SearchComment(t, handler, elsewhere, "bob", body)
	document := "document " + apitest.UploadDocument(t, handler, "/api/v1/issues/"+other, "notes.md", body+"\n").Artifact.ID
	closed := "comment " + apitest.SearchComment(t, handler, done, "alice", body)
	last := "comment " + apitest.SearchComment(t, handler, third, "alice", body)

	const v1, v2 = "/api/v1/search", "/api/v2/search-results"
	for _, tc := range []struct {
		filter url.Values
		paths  []string
		want   []string
	}{
		{url.Values{}, []string{v1, v2, searchListPath}, []string{issue, last, closed, document, bobs, ask, early}},
		{url.Values{"kind": {"comment", "ask"}}, []string{v1, v2, searchListPath}, []string{last, closed, bobs, ask, early}},
		{url.Values{"kind": {"issue", "document"}}, []string{v1, v2, searchListPath}, []string{issue, document}},
		{url.Values{"project": {"OTHR"}}, []string{v1, v2, searchListPath}, []string{bobs}},
		{url.Values{"project": {"KEYS", "OTHR"}}, []string{v2, searchListPath}, []string{issue, closed, document, bobs, ask, early}},
		{url.Values{"status": {"done"}}, []string{v1, v2, searchListPath}, []string{closed}},
		{url.Values{"author": {"bob"}}, []string{v1, v2, searchListPath}, []string{bobs}},
		{url.Values{"updated_since": {between}}, []string{v1}, []string{last, closed, document, bobs, ask}},
		{url.Values{"from": {between}}, []string{v2, searchListPath}, []string{last, closed, document, bobs, ask}},
		{url.Values{"to": {between}}, []string{v2, searchListPath}, []string{issue, early}},
	} {
		for _, path := range tc.paths {
			t.Run(fmt.Sprintf("%s %v", path, tc.filter), func(t *testing.T) {
				query := url.Values{"q": {cited}}
				for name, values := range tc.filter {
					query[name] = values
				}
				searchForKey(t, handler, "alice", path, query).require(t, tc.want, len(tc.want), false)
			})
		}
	}
}

func TestASearchForOnlyAKeyListsWhatItsReadersOwnConversationHolds(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{})
	cited := apitest.CreateInteractionIssue(t, rig.Handler, "KEYS", "Navigation", "").Key
	apitest.CreateInteractionIssue(t, rig.Handler, "HOME", "Home notes", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, "HOME")
	comment := apitest.SeedConversationFileComment(t, rig.Database)
	var ask string
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		insert into asks (artifact_id, author, question)
		select id, $2::jsonb, 'Does ' || $3 || ' hold here?' from artifacts where session_id = $1 returning id::text`,
		apitest.ConversationSession, apitest.IdPrefixAuthor, cited).Scan(&ask); err != nil {
		t.Fatalf("ask on the conversation's file: %v", err)
	}
	apitest.SeedExec(t, rig.Database, "a citation in the file's comment", `update comments set body = 'It cites ' || $2 || '.' where id = $1::uuid`, comment, cited)
	apitest.SeedExec(t, rig.Database, "the references of the conversation's items", `
		insert into refs (from_kind, from_id, to_kind, to_id, created_at)
		values ('comment', $1, 'issue', $3, now() - interval '1 hour'), ('ask', $2, 'issue', $3, now() - interval '2 hours')
		on conflict (from_kind, from_id, to_kind, to_id) do update set created_at = excluded.created_at`, comment, ask, cited)
	caller := testserver.NewBrokerCaller(t)
	const token = "key-search-owner-session-token"
	credential := apitest.LiveNamedToken(caller.Jkt)
	credential.Person, credential.Session = "alice", apitest.ConversationSession
	rig.Broker.Says(token, credential)

	target := "/api/v1/search?q=" + cited
	own := httptest.NewRecorder()
	rig.Handler.ServeHTTP(own, caller.Presenting(t, http.MethodGet, target, token, nil))
	readKeyAnswer(t, own).require(t, []string{"issue " + cited, "comment " + comment, "ask " + ask}, 3, false)
	readKeyAnswer(t, apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, "bob")).require(t, []string{"issue " + cited}, 1, false)
}

func TestASearchThatIsNotOnlyAKeyStaysASearchOfTexts(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "KEYS", "Navigation", "")
	comment := w.Comment(t, "It stands on "+w.issue+", also written KEYS1.")
	cut := w.Cut(t)
	w.Fill(t, cut)
	for _, query := range []url.Values{
		{"q": {"KEYS 1"}},
		{"q": {"KEYS1"}},
		{"q": {`"` + w.issue + `"`}},
		{"q": {w.issue + " stands"}},
		{"q": {"utf-8"}},
		{"q": {w.issue}, "keywords_only": {"true"}},
		{"q": {w.issue}, core.AsOfParameterForTest: {cut.String()}},
	} {
		t.Run(query.Encode(), func(t *testing.T) {
			answer := searchForKey(t, w.handler, "alice", "/api/v1/search/results", query)
			record := answer.record(t, w.database, w.served)
			if steps := searchStepNames(record.Steps); record.Shape == searchkit.SearchShapeReferences || !slices.Contains(steps, searchkit.SearchStepStatementForTest) {
				t.Errorf("the record's shape is %s with the steps %v, want a search of texts", record.Shape, steps)
			}
			if text := query.Get("q"); text == "KEYS 1" || text == "KEYS1" {
				answer.require(t, []string{"issue " + w.issue, "comment " + comment}, 2, false)
			}
		})
	}
	answer := searchForKey(t, w.handler, "alice", "/api/v1/search/results", url.Values{"q": {w.issue}, "kind": {"issue"}})
	if record := answer.record(t, w.database, w.served); record.Shape == searchkit.SearchShapeReferences {
		t.Errorf("a search of issues alone runs %s %v, want no read of references", record.Shape, searchStepNames(record.Steps))
	}
}
