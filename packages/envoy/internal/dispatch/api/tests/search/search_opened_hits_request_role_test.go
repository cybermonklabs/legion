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
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apisearch "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const openedHitRoute = "POST /api/v2/search-records/{id}/opened-hits"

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

func openedHitsOnRequests(t *testing.T, database *store.Store, served *api.ServerForTest, more ...string) (http.Handler, *atomic.Pointer[storetest.RequestRoles]) {
	t.Helper()
	roles := &atomic.Pointer[storetest.RequestRoles]{}
	roles.Store(&storetest.RequestRoles{})
	return testserver.WatchedRoutesOnRequests(t, database, served, roles, append([]string{openedHitRoute}, more...)...), roles
}

func requireRequestRole(t *testing.T, roles *atomic.Pointer[storetest.RequestRoles], when string) {
	t.Helper()
	roles.Swap(&storetest.RequestRoles{}).Require(t, when, store.RequestRole)
}

// TestASearchRecordHiddenFromItsSenderTakesNoOpenedHitAndAnswersAsAMissingOne: alice, bob and dave each make
// searches of SEEN, and alice one of HIDDEN and one of every project. With every project public, the maker of
// each search stores a hit of it and everybody else is refused as another caller, on the owner's pool and on
// the request pool alike. Once HIDDEN is private to alice and dave is a restricted member of SEEN, a sender
// who may not read a search's record gets the answer to a search that nobody made and stores no hit, on the
// request pool as on the owner's pool, whose handler reads the record only where its sender may read it.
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

	type asked struct{ reader, search string }
	missing := func(on http.Handler, reader string) openedHitAnswer {
		id := uuid.NewString()
		response := openHit(t, on, id, reader, uuid.NewString(), map[string]any{"kind": "issue", "id": seen, "rank": 1})
		requireOpenedHitRefused(t, reader+"'s hit of a search that nobody made", response, apicode.SearchRecordNotFound)
		return openedHitAnswerOf(t, response, id)
	}
	stored := make([]int, len(records))
	answers := func(phase string, on http.Handler) map[asked]openedHitAnswer {
		got := map[asked]openedHitAnswer{}
		for _, reader := range readers {
			for record, search := range searches {
				response := openHit(t, on, records[record], reader, uuid.NewString(), map[string]any{"kind": "issue", "id": search.hit, "rank": 1})
				if response.Code == http.StatusCreated {
					stored[record]++
				}
				if count := len(openedHitsOf(t, database, records[record])); count != stored[record] {
					t.Fatalf("%s: %s opens a hit of %s: %d %s, and the search holds %d opened hits, want %d",
						phase, reader, search.name, response.Code, response.Body.String(), count, stored[record])
				}
				got[asked{reader, search.name}] = openedHitAnswerOf(t, response, records[record])
			}
		}
		return got
	}
	requireAnswers := func(phase string, got, want map[asked]openedHitAnswer) {
		t.Helper()
		for key, answer := range got {
			if answer != want[key] {
				t.Errorf("%s: %s opens a hit of %s and gets %+v, want what they got with every project public and the policies off, %+v",
					phase, key.reader, key.search, answer, want[key])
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
			t.Errorf("%s: %s opens a hit of %s and gets %d %s, want 201 for the maker and %s for everybody else",
				off, key.reader, key.search, answer.Status, answer.Body, refused.Name())
		}
	}
	requests, roles := openedHitsOnRequests(t, database, served)
	requireAnswers("every project public, the policies on, on the owner's pool", answers("the policies on, on the owner's pool", handler), policiesOff)
	requireAnswers("every project public, the policies on, on the request pool",
		answers("the policies on, on the request pool", requests), policiesOff)
	requireRequestRole(t, roles, "every project public")

	testserver.MakeProjectPrivate(t, database, deps, "HIDDEN")
	testserver.SeedMember(t, database, deps, dave, "restricted", "SEEN")
	shown := map[string][]bool{
		"alice": {true, true, true, true, true},
		"bob":   {false, false, true, true, true},
		dave:    {false, false, false, false, true},
	}
	private := answers("HIDDEN private, on the request pool", requests)
	requireRequestRole(t, roles, "HIDDEN private")
	owned := answers("HIDDEN private, on the owner's pool", handler)
	for key, answer := range owned {
		if answer != private[key] {
			t.Errorf("HIDDEN private: %s opens a hit of %s and gets %+v on the owner's pool and %+v as %s, want one answer",
				key.reader, key.search, answer, private[key], store.RequestRole)
		}
	}
	for _, reader := range readers {
		none := missing(requests, reader)
		for record, search := range searches {
			key := asked{reader, search.name}
			got := private[key]
			if !shown[reader][record] {
				if got != none {
					t.Errorf("HIDDEN private, as %s: %s opens a hit of %s, which they may not read, and gets %+v, want the answer to a search that nobody made, %+v",
						store.RequestRole, reader, search.name, got, none)
				}
				if policiesOff[key] == none {
					t.Errorf("control: %s got for %s while every project was public the answer to a search that nobody made, so the check could not tell a hidden record from a missing one", reader, search.name)
				}
				continue
			}
			if got != policiesOff[key] {
				t.Errorf("HIDDEN private, as %s: %s opens a hit of %s, which they may read, and gets %+v, want what they got while every project was public, %+v",
					store.RequestRole, reader, search.name, got, policiesOff[key])
			}
			if got == none {
				t.Errorf("control: %s gets for %s, which they may read, the answer to a search that nobody made", reader, search.name)
			}
		}
	}
}

// TestAnOpenedHitKeepsTheNumberOfItsHitForItsMaker: bob's search answered a first SEEN issue, a HIDDEN
// issue and a second SEEN issue. bob opens hits of it on the owner's pool and on the request pool, before and
// after HIDDEN is private to alice. Each hit is stored at the rank that bob sent, a hit at another item's rank
// and alice's hit are refused, and bob reads his search's results and opened hits at their numbers each time.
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
	field := func(items []map[string]json.RawMessage, name string) []any {
		found := []any{}
		for _, item := range items {
			var value any
			if raw, held := item[name]; held {
				if err := json.Unmarshal(raw, &value); err != nil {
					t.Fatalf("decode the %s of %v: %v", name, item, err)
				}
			}
			found = append(found, value)
		}
		return found
	}
	var opened []storedOpenedHit
	open := func(phase string, on http.Handler, rank int, id string) {
		t.Helper()
		response := openHit(t, on, search, "bob", uuid.NewString(), map[string]any{"kind": "issue", "id": id, "rank": rank})
		if response.Code != http.StatusCreated {
			t.Fatalf("%s: bob opens %s at rank %d: %d %s, want 201", phase, id, rank, response.Code, response.Body.String())
		}
		if answer := apitest.DecodeBody[storedOpenedHit](t, response); answer.Rank != rank {
			t.Errorf("%s: bob's hit of %s is answered at rank %d, want %d, its place in the search", phase, id, answer.Rank, rank)
		}
		opened = append(opened, storedOpenedHit{Rank: rank, Kind: "issue", ItemID: id})
		requireOpenedHits(t, database, fmt.Sprintf("%s: bob's hit of %s at rank %d", phase, id, rank), search, opened...)
	}
	refuse := func(phase string, on http.Handler) {
		t.Helper()
		requireOpenedHitRefused(t, phase+": bob's second seen issue at the rank of the hidden one",
			openHit(t, on, search, "bob", uuid.NewString(), map[string]any{"kind": "issue", "id": second, "rank": 2}), apicode.OpenedHitNotAtRank)
		requireOpenedHitRefused(t, phase+": alice's hit of bob's search",
			openHit(t, on, search, "alice", uuid.NewString(), map[string]any{"kind": "issue", "id": first, "rank": 1}), apicode.SearchRecordNotYours)
		requireOpenedHits(t, database, phase+": after the refused hits", search, opened...)
	}
	read := func(phase string, wholeIDs bool) {
		t.Helper()
		ranks := func(hits []storedOpenedHit) []any {
			found := []any{}
			for _, hit := range hits {
				found = append(found, float64(hit.Rank))
			}
			return found
		}
		answer := readSearchRecords(t, handler, "/api/v2/search-records?"+window, "bob")
		at := slices.IndexFunc(answer.Items, func(item searchRecordAnswer) bool { return item.ID == search })
		if at < 0 {
			t.Fatalf("%s: bob reads no record of his search among %v", phase, searchRecordIDs(answer))
		}
		record := answer.Items[at]
		if got := field(record.Results, "rank"); !slices.Equal(got, []any{1.0, 2.0, 3.0}) {
			t.Errorf("%s: bob reads the results of his search at the ranks %v, want 1, 2 and 3", phase, got)
		}
		if got := field(record.OpenedHits, "rank"); !slices.Equal(got, ranks(opened)) {
			t.Errorf("%s: bob reads the opened hits of his search at the ranks %v, want %v, the number of each hit", phase, got, ranks(opened))
		}
		ids := []any{}
		for _, hit := range opened {
			ids = append(ids, hit.ItemID)
		}
		if got := field(record.OpenedHits, "id"); wholeIDs && !slices.Equal(got, ids) {
			t.Errorf("%s: bob reads the opened hits of his search as %v, want %v", phase, got, ids)
		}
	}

	const off = "the policies off, on the owner's pool"
	open(off, handler, 2, hidden)
	open(off, handler, 3, second)
	refuse(off, handler)
	read(off, true)
	requests, roles := openedHitsOnRequests(t, database, served)
	read("the policies on", true)
	for _, step := range []struct {
		phase         string
		rank, ownRank int
		id, ownID     string
		wholeIDs      bool
		before        func()
	}{
		{"every project public", 1, 2, first, hidden, true, func() {}},
		{"HIDDEN private", 3, 1, second, first, false, func() { testserver.MakeProjectPrivate(t, database, deps, "HIDDEN") }},
	} {
		step.before()
		onRequests := step.phase + ", on the request pool"
		open(onRequests, requests, step.rank, step.id)
		refuse(onRequests, requests)
		requireRequestRole(t, roles, onRequests)
		open(step.phase+", on the owner's pool", handler, step.ownRank, step.ownID)
		refuse(step.phase+", on the owner's pool", handler)
		read(step.phase, step.wholeIDs)
	}
}

// TestEachFullCallerOpensAHitOfItsOwnSearch: with every project public, a caller whose credential names no
// person stores its hit on the request pool as a person does, and so does each caller of a search that was stored
// before its record had keys. Every other caller is refused as another caller and stores nothing.
func TestEachFullCallerOpensAHitOfItsOwnSearch(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	rig.Issue(t, apitest.BrokerTestProject, "Lanternwick harbour wall", nil)
	const jobToken, accountToken = "a-job-token-held-to-one-project", "an-account-token-without-a-project"
	rig.Broker.Says(jobToken, apitest.LiveJobNamedToken(rig.Caller.Jkt))
	rig.Broker.Says(accountToken, apitest.PersonlessAccountToken(rig.Caller.Jkt))
	requests, roles := openedHitsOnRequests(t, rig.Database, rig.Served)
	type send func(t *testing.T, on http.Handler, method, path string, body map[string]any) *httptest.ResponseRecorder
	under := func(token string) send {
		return func(t *testing.T, on http.Handler, method, path string, body map[string]any) *httptest.ResponseRecorder {
			response := httptest.NewRecorder()
			on.ServeHTTP(response, rig.Caller.Presenting(t, method, path, token, body))
			return response
		}
	}
	callers := []struct {
		name, maker string
		send        send
	}{
		{"alice", "alice", func(t *testing.T, on http.Handler, method, path string, body map[string]any) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, on, method, path, body, "alice")
		}},
		{"the shared token", "the shared token", func(t *testing.T, on http.Handler, method, path string, body map[string]any) *httptest.ResponseRecorder {
			return apitest.BearerRequest(t, on, method, path, body)
		}},
		{"the shared token naming a session", "the shared token", func(t *testing.T, on http.Handler, method, path string, body map[string]any) *httptest.ResponseRecorder {
			named := maps.Clone(body)
			if named != nil {
				named["actor"] = map[string]any{"kind": "session", "id": "session-that-a-shared-token-names"}
			}
			return apitest.BearerRequest(t, on, method, path, named)
		}},
		{"a job's token held to one project", "the job", under(jobToken)},
		{"the token of a service's account", "the account", under(accountToken)},
	}
	for _, caller := range callers {
		for _, keys := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s keys=%t", caller.name, keys), func(t *testing.T) {
				found := caller.send(t, rig.Handler, http.MethodGet, "/api/v1/search?q=lanternwick", nil)
				search := apitest.SearchIDOf(t, "the search of "+caller.name, found)
				hits := apitest.DecodeBody[displaymodel.SearchResponse](t, found).Results
				if len(hits) == 0 {
					t.Fatalf("%s finds nothing: %s", caller.name, found.Body)
				}
				api.ServerDetachedForTest(rig.Served).Wait()
				if !keys {
					takeSearchRecordKeys(t, rig.Database, search)
				}
				path, body := "/api/v2/search-records/"+search+"/opened-hits", openedHitOf(hits[0], 1)
				for _, other := range callers {
					if other.maker != caller.maker {
						requireOpenedHitRefused(t, other.name+" opens a hit of "+caller.name, other.send(t, requests, http.MethodPost, path, body), apicode.SearchRecordNotYours)
					}
				}
				requireOpenedHits(t, rig.Database, "after the refused hits", search)
				apitest.RequireTaken(t, caller.name+" opens a hit of its own search", caller.send(t, requests, http.MethodPost, path, body), http.StatusCreated)
				requireOpenedHits(t, rig.Database, caller.name+"'s own hit", search, storedOpenedHit{Rank: 1, Kind: hits[0].Kind, ItemID: hits[0].ID})
				requireRequestRole(t, roles, caller.name)
			})
		}
	}
}

// TestTheMakerOfAKeySearchOpensAHitOfItAndListsItOnTheRequestPool: with HIDDEN private to alice, bob searches SEEN-1, a
// direct read of a key of a project that he sees. On the request pool he stores a hit of his search, and reads his search
// with the hit in his list of search records, as on the owner's pool.
func TestTheMakerOfAKeySearchOpensAHitOfItAndListsItOnTheRequestPool(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	seen := apitest.CreateInteractionIssue(t, handler, "SEEN", "Seen work", "").Key
	apitest.CreateInteractionIssue(t, handler, "HIDDEN", "Hidden work", "")
	for _, person := range []string{"alice", "bob"} {
		testserver.SeedMember(t, database, deps, person, "full", "")
	}
	testserver.MakeProjectPrivate(t, database, deps, "HIDDEN")
	found := apitest.ServeSearch(handler, apitest.SearchAs("/api/v2/search-results?"+url.Values{"q": {seen}, "kind": {"issue"}}.Encode(), "bob", ""))
	search := apitest.SearchIDOf(t, "bob's search for "+seen, found)
	hits := apitest.DecodeBody[apisearch.SearchResultsV2ForTest](t, found).Items
	if len(hits) == 0 || hits[0].ID != seen {
		t.Fatalf("bob's search for %s found %+v, want it first", seen, hits)
	}
	api.ServerDetachedForTest(served).Wait()
	if record := oneSearchRecord(t, database, "id = $1::uuid", search); record.Shape != searchkit.SearchShapeIssueKey {
		t.Fatalf("bob's search for %s has the shape %s, want %s", seen, record.Shape, searchkit.SearchShapeIssueKey)
	}
	requests, roles := openedHitsOnRequests(t, database, served, "GET /api/v2/search-records")
	apitest.RequireTaken(t, "bob opens a hit of his search on the request pool",
		openHit(t, requests, search, "bob", uuid.NewString(), openedHitOf(hits[0], 1)), http.StatusCreated)
	requireRequestRole(t, roles, "bob opens a hit of his search")
	opened := []storedOpenedHit{{Rank: 1, Kind: hits[0].Kind, ItemID: hits[0].ID}}
	requireOpenedHits(t, database, "bob's hit of his search", search, opened...)
	now := time.Now().UTC()
	window := "/api/v2/search-records?" + url.Values{
		"from": {now.Add(-time.Hour).Format(time.RFC3339Nano)}, "to": {now.Add(time.Hour).Format(time.RFC3339Nano)}}.Encode()
	for _, pool := range []struct {
		name    string
		on      http.Handler
		watched bool
	}{{"the request pool", requests, true}, {"the owner's pool", handler, false}} {
		answer := readSearchRecords(t, pool.on, window, "bob")
		if pool.watched {
			requireRequestRole(t, roles, "bob lists his search records")
		}
		at := slices.IndexFunc(answer.Items, func(item searchRecordAnswer) bool { return item.ID == search })
		if at < 0 {
			t.Errorf("on %s bob lists %v, want his search for %s among them", pool.name, searchRecordIDs(answer), seen)
			continue
		}
		if got := len(answer.Items[at].OpenedHits); got != len(opened) {
			t.Errorf("on %s bob lists his search for %s with %d opened hits, want %d", pool.name, seen, got, len(opened))
		}
	}
}

func takeSearchRecordKeys(t *testing.T, database *store.Store, search string) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		taken, err := tx.Exec(ctx, `update search_records set filter_project_keys = null, filter_projects_truncated = null,
			names_project = null, maker_key = null, maker_project_key = null where id = $1::uuid and maker_key is not null`, search)
		if err == nil && taken.RowsAffected() != 1 {
			err = fmt.Errorf("%d records had a maker key, want 1", taken.RowsAffected())
		}
		return err
	}); err != nil {
		t.Fatalf("take the keys out of the search record %s: %v", search, err)
	}
}
