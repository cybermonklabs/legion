//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type openedHitAnswer struct {
	Status      int
	ContentType string
	Body        string
}

func openedHitAnswerOf(t *testing.T, response *httptest.ResponseRecorder, search string) openedHitAnswer {
	t.Helper()
	body := response.Body.String()
	if response.Code == http.StatusCreated {
		var hit map[string]json.RawMessage
		if err := json.Unmarshal(response.Body.Bytes(), &hit); err != nil {
			t.Fatalf("decode the stored hit %s: %v", body, err)
		}
		if len(hit["opened_at"]) == 0 {
			t.Fatalf("the stored hit %s has no opened_at", body)
		}
		delete(hit, "opened_at")
		encoded, err := json.Marshal(hit)
		if err != nil {
			t.Fatal(err)
		}
		body = string(encoded)
	}
	return openedHitAnswer{Status: response.Code, ContentType: response.Header().Get("Content-Type"), Body: strings.ReplaceAll(body, search, "{id}")}
}

func openedHitCount(t *testing.T, database *store.Store, search string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from search_opened_hits where search_id = $1::uuid`, search).Scan(&count); err != nil {
		t.Fatalf("count the opened hits of %s: %v", search, err)
	}
	return count
}

var openedHitRoutes = []string{"POST /api/v1/search-records/{id}/opened-hits", "POST /api/v2/search-records/{id}/opened-hits"}

type requestRoleRoutes struct {
	http.Handler
	store *store.Store
	mu    sync.Mutex
	roles *storetest.RequestRoles
}

func servedOnRequestRole(t *testing.T, database *store.Store, served *api.ServerForTest, names ...string) *requestRoleRoutes {
	t.Helper()
	deps := served.Deps
	deps.Store, deps.SearchItemsWorkerRuns = storetest.Request(t, database), true
	direct := testserver.DirectServer(deps)
	t.Cleanup(func() { testserver.AwaitBackgroundWrites(t, direct) })
	answers := map[string]http.HandlerFunc{}
	for _, route := range api.ServerRoutesForTest(direct) {
		answers[route.Method+" "+route.Pattern] = route.Handler
	}
	routes := &requestRoleRoutes{store: deps.Store, roles: &storetest.RequestRoles{}}
	mux := http.NewServeMux()
	var mounted []string
	for _, route := range api.ServerRoutesForTest(served) {
		name := route.Method + " " + route.Pattern
		answer := answers[name]
		if !slices.Contains(names, name) || answer == nil {
			continue
		}
		route.Handler = func(w http.ResponseWriter, r *http.Request) {
			viewer, err := served.CallerViewer(r)
			if err != nil {
				t.Errorf("read what the caller of %s sees: %v", name, err)
				return
			}
			routes.mu.Lock()
			roles := routes.roles
			routes.mu.Unlock()
			answer(w, r.WithContext(roles.Watch(store.WithViewer(r.Context(), store.Viewer{
				Sees: viewer.Sees, Person: viewer.Person, Session: viewer.Session, Open: viewer.Open,
			}), name)))
		}
		mux.HandleFunc(name, api.ServerRouteHandlerForTest(served, route))
		mounted = append(mounted, name)
	}
	if len(mounted) != len(names) {
		t.Fatalf("serve %v on the request pool, and the server has only %v of them", names, mounted)
	}
	routes.Handler = mux
	return routes
}

func (routes *requestRoleRoutes) require(t *testing.T, when, role string) {
	t.Helper()
	routes.mu.Lock()
	roles := routes.roles
	routes.roles = &storetest.RequestRoles{}
	routes.mu.Unlock()
	roles.Require(t, when, role)
}

func TestASearchRecordHiddenFromItsSenderTakesNoOpenedHitAndAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	seen := apitest.CreateInteractionIssue(t, handler, "SEEN", "Seen work", "").Key
	hidden := apitest.CreateInteractionIssue(t, handler, "HIDDEN", "Hidden work", "").Key
	const dave = "dave@example.com"
	readers := []string{"alice", "bob", dave}
	for _, person := range readers {
		testserver.SeedMember(t, database, deps, person, "full", "")
	}
	const inSeen, inHidden = `{"projects":["SEEN"],"project_count":1}`, `{"projects":["HIDDEN"],"project_count":1}`
	type searchOf struct{ name, maker, filters, hit string }
	searches := []searchOf{
		{"alice's search in HIDDEN", "alice", inHidden, hidden},
		{"alice's search of every project", "alice", "{}", seen},
		{"alice's search in SEEN", "alice", inSeen, seen},
		{"bob's search in SEEN", "bob", inSeen, seen},
		{"dave's search in SEEN", dave, inSeen, seen},
	}
	seeded := make([]apitest.SeededSearchRecord, len(searches))
	at := time.Now()
	for index, search := range searches {
		seeded[index] = apitest.SeededSearchRecord{At: at, CallerID: search.maker, Filters: search.filters, Kinds: []string{"issue"}, Ids: []string{search.hit}}
	}
	records := apitest.SeedSearchRecords(t, database, seeded...)
	versions := []string{"/api/v1", "/api/v2"}

	type asked struct{ version, reader, search string }
	missing := func(on http.Handler, version, reader string) openedHitAnswer {
		id := uuid.NewString()
		response := openHit(t, on, version, id, reader, uuid.NewString(), map[string]any{"kind": "issue", "id": seen, "rank": 1})
		requireOpenedHitRefused(t, reader+"'s hit of a search that nobody made", response, apicode.SearchRecordNotFound)
		return openedHitAnswerOf(t, response, id)
	}
	stored := make([]int, len(records))
	answers := func(phase string, on http.Handler) map[asked]openedHitAnswer {
		got := map[asked]openedHitAnswer{}
		for _, version := range versions {
			for _, reader := range readers {
				for record, search := range searches {
					response := openHit(t, on, version, records[record], reader, uuid.NewString(), map[string]any{"kind": "issue", "id": search.hit, "rank": 1})
					if response.Code == http.StatusCreated {
						stored[record]++
					}
					if count := openedHitCount(t, database, records[record]); count != stored[record] {
						t.Fatalf("%s: %s %s opens a hit of %s: %d %s, and the search holds %d opened hits, want %d",
							phase, version, reader, search.name, response.Code, response.Body.String(), count, stored[record])
					}
					got[asked{version, reader, search.name}] = openedHitAnswerOf(t, response, records[record])
				}
			}
		}
		return got
	}
	requireAnswers := func(phase string, got, want map[asked]openedHitAnswer) {
		t.Helper()
		for key, answer := range got {
			if answer != want[key] {
				t.Errorf("%s: %s %s opens a hit of %s and gets %+v, want what they got with every project public and the policies off, %+v",
					phase, key.version, key.reader, key.search, answer, want[key])
			}
		}
	}

	const off = "every project public, the policies off, on the owner's pool"
	policiesOff := answers(off, handler)
	makerOf := map[string]string{}
	for _, search := range searches {
		makerOf[search.name] = search.maker
	}
	for key, answer := range policiesOff {
		own, refused := makerOf[key.search] == key.reader, apicode.SearchRecordNotYours
		if own && answer.Status != http.StatusCreated || !own && (answer.Status != refused.Status() || !strings.Contains(answer.Body, refused.Name())) {
			t.Errorf("%s: %s %s opens a hit of %s and gets %d %s, want 201 for the maker and %s for everybody else",
				off, key.version, key.reader, key.search, answer.Status, answer.Body, refused.Name())
		}
	}
	requests := servedOnRequestRole(t, database, served, openedHitRoutes...)
	requireAnswers("every project public, the policies on, on the owner's pool", answers("the policies on, on the owner's pool", handler), policiesOff)
	requireAnswers("every project public, the policies on, on the request pool", answers("the policies on, on the request pool", requests), policiesOff)
	requests.require(t, "every project public", store.RequestRole)

	testserver.MakeProjectPrivate(t, database, deps, "HIDDEN")
	testserver.SeedMember(t, database, deps, dave, "restricted", "SEEN")
	shown := map[string][]bool{
		"alice": {true, true, true, true, true},
		"bob":   {false, false, true, true, true},
		dave:    {false, false, false, false, true},
	}
	private := answers("HIDDEN private, on the request pool", requests)
	requests.require(t, "HIDDEN private", store.RequestRole)
	owned := answers("HIDDEN private, on the owner's pool", handler)
	requireAnswers("HIDDEN private, on the owner's pool, which reads every project", owned, policiesOff)
	for _, version := range versions {
		for _, reader := range readers {
			none := missing(requests, version, reader)
			for record, search := range searches {
				key := asked{version, reader, search.name}
				got := private[key]
				if !shown[reader][record] {
					if got != none {
						t.Errorf("HIDDEN private, as %s: %s %s opens a hit of %s, which they may not read, and gets %+v, want the answer to a search that nobody made, %+v",
							store.RequestRole, version, reader, search.name, got, none)
					}
					if owned[key] == none {
						t.Errorf("control: %s %s gets for %s on the owner's pool the answer to a search that nobody made, so the check could not tell a hidden record from a shown one", version, reader, search.name)
					}
					continue
				}
				if got != policiesOff[key] {
					t.Errorf("HIDDEN private, as %s: %s %s opens a hit of %s, which they may read, and gets %+v, want what they got while every project was public, %+v",
						store.RequestRole, version, reader, search.name, got, policiesOff[key])
				}
				if got == none {
					t.Errorf("control: %s %s gets for %s, which they may read, the answer to a search that nobody made", version, reader, search.name)
				}
			}
		}
	}
}

func TestAnOpenedHitKeepsTheNumberOfItsHitForItsMaker(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	first := apitest.CreateInteractionIssue(t, handler, "SEEN", "First seen", "").Key
	second := apitest.CreatedIssue(t, "the second seen issue", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "SEEN", "title": "Second seen", "spec": "Second seen."}, "alice")).Key
	hidden := apitest.CreateInteractionIssue(t, handler, "HIDDEN", "Hidden", "").Key
	for _, person := range []string{"alice", "bob"} {
		testserver.SeedMember(t, database, deps, person, "full", "")
	}
	at := time.Now()
	search := apitest.SeedSearchRecords(t, database, apitest.SeededSearchRecord{
		At: at, CallerID: "bob", Filters: "{}", Kinds: []string{"issue", "issue", "issue"}, Ids: []string{first, hidden, second},
	})[0]
	window := url.Values{"from": {at.UTC().Add(-time.Hour).Format(time.RFC3339Nano)}, "to": {at.UTC().Add(time.Hour).Format(time.RFC3339Nano)}}.Encode()
	ranks := func(items []map[string]json.RawMessage) []int {
		found := []int{}
		for _, item := range items {
			var rank int
			if err := json.Unmarshal(item["rank"], &rank); err != nil {
				t.Fatalf("decode the rank of %v: %v", item, err)
			}
			found = append(found, rank)
		}
		return found
	}
	ids := func(items []map[string]json.RawMessage) []string {
		found := []string{}
		for _, item := range items {
			var id string
			if raw, held := item["id"]; held {
				if err := json.Unmarshal(raw, &id); err != nil {
					t.Fatalf("decode the id of %v: %v", item, err)
				}
			}
			found = append(found, id)
		}
		return found
	}
	var openedRanks []int
	var openedIDs []string
	version := 0
	open := func(phase string, on http.Handler, rank int, id string) {
		t.Helper()
		path := []string{"/api/v1", "/api/v2"}[version%2]
		version++
		response := openHit(t, on, path, search, "bob", uuid.NewString(), map[string]any{"kind": "issue", "id": id, "rank": rank})
		if response.Code != http.StatusCreated {
			t.Fatalf("%s: bob opens %s at rank %d: %d %s, want 201", phase, id, rank, response.Code, response.Body.String())
		}
		if answer := apitest.DecodeBody[storedOpenedHit](t, response); answer.Rank != rank {
			t.Errorf("%s: bob's hit of %s is answered at rank %d, want %d, its place in the search", phase, id, answer.Rank, rank)
		}
		openedRanks, openedIDs = append(openedRanks, rank), append(openedIDs, id)
		want := make([]storedOpenedHit, len(openedRanks))
		for index := range openedRanks {
			want[index] = storedOpenedHit{Rank: openedRanks[index], Kind: "issue", ItemID: openedIDs[index]}
		}
		requireOpenedHits(t, database, phase+": bob's hit of "+id+" at rank "+fmt.Sprint(rank), search, want...)
	}
	refuse := func(phase string, on http.Handler) {
		t.Helper()
		requireOpenedHitRefused(t, phase+": bob's second seen issue at the rank of the hidden one",
			openHit(t, on, "/api/v2", search, "bob", uuid.NewString(), map[string]any{"kind": "issue", "id": second, "rank": 2}), apicode.OpenedHitNotAtRank)
		requireOpenedHitRefused(t, phase+": alice's hit of bob's search",
			openHit(t, on, "/api/v2", search, "alice", uuid.NewString(), map[string]any{"kind": "issue", "id": first, "rank": 1}), apicode.SearchRecordNotYours)
		if count := openedHitCount(t, database, search); count != len(openedRanks) {
			t.Fatalf("%s: the refused hits left %d opened hits, want %d", phase, count, len(openedRanks))
		}
	}
	read := func(phase string, wholeIDs bool) {
		t.Helper()
		for _, path := range []string{"/api/v1", "/api/v2"} {
			answer := readSearchRecords(t, handler, path+"/search-records?"+window, "bob")
			at := slices.IndexFunc(answer.Items, func(item searchRecordAnswer) bool { return item.ID == search })
			if at < 0 {
				t.Fatalf("%s: %s bob reads no record of his search among %v", phase, path, searchRecordIDs(answer))
			}
			record := answer.Items[at]
			if got := ranks(record.Results); !slices.Equal(got, []int{1, 2, 3}) {
				t.Errorf("%s: %s bob reads the results of his search at the ranks %v, want 1, 2 and 3", phase, path, got)
			}
			if got := ranks(record.OpenedHits); !slices.Equal(got, openedRanks) {
				t.Errorf("%s: %s bob reads the opened hits of his search at the ranks %v, want %v, the number of each hit", phase, path, got, openedRanks)
			}
			if got := ids(record.OpenedHits); wholeIDs && !slices.Equal(got, openedIDs) {
				t.Errorf("%s: %s bob reads the opened hits of his search as %v, want %v", phase, path, got, openedIDs)
			}
		}
	}

	const off = "the policies off, on the owner's pool"
	open(off, handler, 2, hidden)
	open(off, handler, 3, second)
	refuse(off, handler)
	read(off, true)
	requests := servedOnRequestRole(t, database, served, openedHitRoutes...)
	read("the policies on", true)
	open("every project public, the policies on, on the request pool", requests, 1, first)
	refuse("every project public, the policies on, on the request pool", requests)
	requests.require(t, "every project public", store.RequestRole)
	open("every project public, the policies on, on the owner's pool", handler, 2, hidden)
	refuse("every project public, the policies on, on the owner's pool", handler)
	read("the policies on", true)
	testserver.MakeProjectPrivate(t, database, deps, "HIDDEN")
	open("HIDDEN private, on the request pool", requests, 3, second)
	refuse("HIDDEN private, on the request pool", requests)
	requests.require(t, "HIDDEN private", store.RequestRole)
	open("HIDDEN private, on the owner's pool", handler, 1, first)
	refuse("HIDDEN private, on the owner's pool", handler)
	read("HIDDEN private", false)
}

const (
	searchOriginAskQuestion       = "- [ ] <!-- -->\n\n# zqorigin follows the question task"
	searchOriginHiddenAskQuestion = "- [ ] <!-- -->\n\n# zqorigin zqorigin follows the question task"
)

func searchAnswerOf(t *testing.T, handler http.Handler, ctx context.Context, login string) map[string]json.RawMessage {
	t.Helper()
	target := "/api/v1/search/results?" + url.Values{"q": {"zqorigin"}, "keywords_only": {"true"}}.Encode()
	request := apitest.SearchAs(target, login, "").WithContext(ctx)
	request.Header.Set("Dispatch-Trees", "1")
	response := apitest.ServeSearch(handler, request)
	if response.Code != http.StatusOK {
		t.Fatalf("%s searches %s: %d %s", login, target, response.Code, response.Body.String())
	}
	var answer map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode %s's search: %v", login, err)
	}
	delete(answer, "took_ms")
	delete(answer, "search_id")
	return answer
}

func searchHitsOf(t *testing.T, answer map[string]json.RawMessage) []map[string]json.RawMessage {
	t.Helper()
	var hits []map[string]json.RawMessage
	if err := json.Unmarshal(answer["results"], &hits); err != nil {
		t.Fatalf("decode the results %s: %v", answer["results"], err)
	}
	return hits
}

func searchHitID(t *testing.T, hit map[string]json.RawMessage) string {
	t.Helper()
	var id string
	if err := json.Unmarshal(hit["id"], &id); err != nil {
		t.Fatalf("decode the id of %v: %v", hit, err)
	}
	return id
}

func searchHitIDs(t *testing.T, answer map[string]json.RawMessage) []string {
	t.Helper()
	ids := []string{}
	for _, hit := range searchHitsOf(t, answer) {
		ids = append(ids, searchHitID(t, hit))
	}
	return ids
}

func encodedJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func searchOriginControls(t *testing.T) (built, fenced, leaky string) {
	t.Helper()
	lateral := core.SearchOriginLateralForTest(0)
	const hitEnd, lookupStart, lookupEnd = "origin_hit on true\n", "(select origin_ask.found_pieces from ", " end as pieces"
	hit := strings.Index(lateral, hitEnd)
	start := strings.Index(lateral, lookupStart)
	end := strings.Index(lateral, lookupEnd)
	if hit < 0 || start < hit || end < start {
		t.Fatalf("the origin lateral holds no hit, ask lookup and pieces in that order: %s", lateral)
	}
	built = `with q as (select $1::jsonb as viewer, $2::boolean as sources, $3::timestamptz as cut),
r as materialized (select 'ask'::text as kind, $4::text as id)
select origin_lookup.pieces::text from q cross join r
` + lateral[:hit+len(hitEnd)] + `  left join lateral (select ` + lateral[start:end] + ` as pieces) origin_lookup on true
`
	fenced, leaky = built, built
	for _, form := range []struct{ fenced, leaky string }{
		{`(select r.id as id, case when r.kind = 'ask' then r.id::uuid end as ask_id offset 0) origin_hit`, `(select r.id as id) origin_hit`},
		{`origin_ask.id = origin_hit.ask_id`, `origin_ask.id = (case when r.kind = 'ask' then r.id::uuid end)`},
	} {
		if held := strings.Count(built, form.fenced) + strings.Count(built, form.leaky); held != 1 {
			t.Fatalf("the origin lookup holds %q or %q %d times, want once: %s", form.fenced, form.leaky, held, built)
		}
		fenced = strings.Replace(fenced, form.leaky, form.fenced, 1)
		leaky = strings.Replace(leaky, form.fenced, form.leaky, 1)
	}
	return built, fenced, leaky
}

func TestAnAskHitsSnippetOriginKeepsItsIndexUnderTheRequestRole(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	seenIssue := apitest.CreateInteractionIssue(t, handler, "SEEN", "Seen work", "").Key
	hiddenIssue := apitest.CreateInteractionIssue(t, handler, "HIDDEN", "Hidden work", "").Key
	for _, person := range []string{"alice", "bob"} {
		testserver.SeedMember(t, database, deps, person, "full", "")
	}
	ask := func(issue, question string) string {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
			"question": question, "options": []map[string]any{{"label": "Keep"}, {"label": "Drop"}},
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("ask on %s: %d %s", issue, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[model.Ask](t, response).ID
	}
	seenAsk, hiddenAsk, laterAsk := ask(seenIssue, searchOriginAskQuestion), ask(hiddenIssue, searchOriginHiddenAskQuestion), ask(seenIssue, searchOriginAskQuestion)

	public := map[string]map[string]json.RawMessage{}
	for _, login := range []string{"alice", "bob"} {
		public[login] = searchAnswerOf(t, handler, t.Context(), login)
		hits := searchHitsOf(t, public[login])
		found := searchHitIDs(t, public[login])
		sorted, want := slices.Sorted(slices.Values(found)), []string{seenAsk, hiddenAsk, laterAsk}
		slices.Sort(want)
		if !slices.Equal(sorted, want) || found[0] != hiddenAsk {
			t.Fatalf("every project public, the policies off: %s finds %v, want the three asks %v, the ask of HIDDEN first, since it holds the word twice", login, found, want)
		}
		for _, hit := range hits {
			if len(hit["snippet_tree"]) == 0 || string(hit["snippet_tree"]) == "null" {
				t.Fatalf("every project public, the policies off: %s finds the ask %s without its snippet tree: %v", login, searchHitID(t, hit), hit)
			}
		}
	}
	requests := servedOnRequestRole(t, database, served, "GET /api/v1/search/results")
	searchesJudgedByTheSearchTests, searchStatements := storetest.WithOwnRequestStatements(t.Context())
	pools := []struct {
		name string
		on   http.Handler
	}{{"the owner's pool", handler}, {"the request pool", requests}}
	for _, pool := range pools {
		for _, login := range []string{"alice", "bob"} {
			if got, want := encodedJSON(t, searchAnswerOf(t, pool.on, searchesJudgedByTheSearchTests, login)), encodedJSON(t, public[login]); got != want {
				t.Errorf("every project public, the policies on, on %s: %s's search answers %s, want what it answered with them off, %s", pool.name, login, got, want)
			}
		}
	}
	requests.require(t, "every project public", store.RequestRole)
	testserver.MakeProjectPrivate(t, database, deps, "HIDDEN")
	for _, pool := range pools {
		if got, want := encodedJSON(t, searchAnswerOf(t, pool.on, searchesJudgedByTheSearchTests, "alice")), encodedJSON(t, public["alice"]); got != want {
			t.Errorf("HIDDEN private, on %s: alice, who sees every project, answers %s, want what she answered while every project was public, %s", pool.name, got, want)
		}
	}

	withoutRank := func(hit map[string]json.RawMessage) string {
		kept := maps.Clone(hit)
		delete(kept, "rank")
		return encodedJSON(t, kept)
	}
	visible := slices.DeleteFunc(searchHitIDs(t, public["bob"]), func(id string) bool { return id == hiddenAsk })
	var wantHits []string
	for _, hit := range searchHitsOf(t, public["bob"]) {
		if searchHitID(t, hit) != hiddenAsk {
			wantHits = append(wantHits, withoutRank(hit))
		}
	}
	bobs := map[string]map[string]json.RawMessage{}
	for _, pool := range pools {
		bobs[pool.name] = searchAnswerOf(t, pool.on, searchesJudgedByTheSearchTests, "bob")
		var gotHits []string
		for _, hit := range searchHitsOf(t, bobs[pool.name]) {
			gotHits = append(gotHits, withoutRank(hit))
		}
		if !slices.Equal(gotHits, wantHits) {
			t.Errorf("HIDDEN private, on %s: bob finds %v, want the asks of SEEN, in their order and with the snippets he found while every project was public: %v", pool.name, gotHits, wantHits)
		}
	}
	requests.require(t, "HIDDEN private", store.RequestRole)

	apitest.SeedExec(t, database, "remove the ask of HIDDEN", `delete from asks where id = $1::uuid`, hiddenAsk)
	apitest.DrainSearchItems(t, t.Context(), database)
	for _, pool := range pools {
		if found := searchHitIDs(t, searchAnswerOf(t, pool.on, searchesJudgedByTheSearchTests, "alice")); !slices.Equal(found, visible) {
			t.Errorf("the ask of HIDDEN removed, on %s: alice, who sees every project, finds %v, want the asks of SEEN alone, %v", pool.name, found, visible)
		}
		gone := searchAnswerOf(t, pool.on, searchesJudgedByTheSearchTests, "bob")
		if found := searchHitIDs(t, gone); !slices.Equal(found, visible) {
			t.Errorf("the ask of HIDDEN removed, on %s: bob finds %v, want the asks of SEEN, %v", pool.name, found, visible)
		}
		for _, count := range []string{"total", "reachable"} {
			if got, want := string(gone[count]), fmt.Sprint(len(visible)); got != want {
				t.Errorf("the ask of HIDDEN removed, on %s: bob's search counts %s %s, want %s", pool.name, count, got, want)
			}
		}
		if got, want := encodedJSON(t, bobs[pool.name]), encodedJSON(t, gone); got != want {
			t.Errorf("HIDDEN private, on %s: bob's search answers %s, want the hits, ranks, order, total and reachable it answers once the ask of HIDDEN is removed, %s", pool.name, got, want)
		}
	}
	requests.require(t, "the ask of HIDDEN removed", store.RequestRole)

	built, fenced, leaky := searchOriginControls(t)
	parameters := *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Trees: true, Viewer: apitest.EveryProjectViewer})
	arguments := append(core.SearchQueryArgumentsForTest(t.Context(), parameters)[core.SearchSeenParamForTest:], seenAsk)
	judged, lookupStatements := storetest.WithOwnRequestStatements(t.Context())
	bob := store.WithViewer(judged, store.Viewer{Sees: []string{"SEEN"}, Person: "bob", Open: true})
	lookups := map[string]string{"as the search builds it": built, "fenced": fenced, "leaky": leaky}
	origins := map[string]string{}
	for name, statement := range lookups {
		var pieces, ownerPieces *string
		if err := requests.store.Pool.QueryRow(bob, statement, arguments...).Scan(&pieces); err != nil {
			t.Fatalf("read the pieces of bob's ask through the %s origin lookup as %s: %v", name, store.RequestRole, err)
		}
		if err := database.Pool.QueryRow(t.Context(), statement, arguments...).Scan(&ownerPieces); err != nil {
			t.Fatalf("read the pieces of bob's ask through the %s origin lookup as the owner: %v", name, err)
		}
		if pieces == nil || ownerPieces == nil || *pieces != *ownerPieces {
			t.Fatalf("the %s origin lookup reads the pieces of bob's ask as %v as %s and as %v as the owner, want one answer", name, pieces, store.RequestRole, ownerPieces)
		}
		origins[name] = *pieces
	}
	for name, pieces := range origins {
		if pieces != origins["fenced"] {
			t.Errorf("the %s origin lookup reads the pieces of bob's ask as %s, and the fenced one as %s, want one answer", name, pieces, origins["fenced"])
		}
	}

	var server string
	if err := database.Pool.QueryRow(t.Context(), `select current_setting('server_version')`).Scan(&server); err != nil {
		t.Fatal(err)
	}
	onAsks := func(faults []storetest.IndexFault, sql string) []storetest.IndexFault {
		return slices.DeleteFunc(slices.Clone(faults), func(fault storetest.IndexFault) bool { return fault.SQL != sql || fault.Table != "asks" })
	}
	faults := lookupStatements.LostIndexes(t)
	if lost := onAsks(faults, leaky); !slices.ContainsFunc(lost, func(fault storetest.IndexFault) bool {
		return fault.Refused == nil && !fault.Check && !fault.Closed && (fault.Whole || slices.Contains(fault.Without, "id"))
	}) {
		t.Errorf("control: the check finds %v on asks in the leaky origin lookup, want a lost index (PostgreSQL %s)", lost, server)
	}
	if lost := onAsks(faults, fenced); len(lost) != 0 {
		t.Errorf("control: the check finds a lost index on asks in the fenced origin lookup (PostgreSQL %s): %v", server, lost)
	}
	if lost := onAsks(faults, built); len(lost) != 0 {
		t.Errorf("the origin lookup as the search builds it loses an index on asks (PostgreSQL %s): %v", server, lost)
	}

	if !slices.ContainsFunc(searchStatements.Texts(), func(text string) bool { return strings.Contains(text, "origin_hit") }) {
		t.Fatalf("the searches sent no statement with the snippet origins as %s: %d statements", store.RequestRole, len(searchStatements.Texts()))
	}
}
