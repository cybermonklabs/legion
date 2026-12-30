//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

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

func TestASearchRecordHiddenFromItsSenderTakesNoOpenedHitAndAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	seen := apitest.CreateInteractionIssue(t, handler, "SEEN", "Seen work", "").Key
	hidden := apitest.CreateInteractionIssue(t, handler, "HIDDEN", "Hidden work", "").Key
	for _, person := range []string{"alice", "bob", "dave"} {
		testserver.SeedMember(t, database, deps, person, "full", "")
	}
	const inSeen, inHidden = `{"projects":["SEEN"],"project_count":1}`, `{"projects":["HIDDEN"],"project_count":1}`
	type searchOf struct{ name, maker, filters, hit string }
	searches := []searchOf{
		{"alice's search in HIDDEN", "alice", inHidden, hidden},
		{"alice's search of every project", "alice", "{}", seen},
		{"alice's search in SEEN", "alice", inSeen, seen},
		{"bob's search in SEEN", "bob", inSeen, seen},
		{"dave's search in SEEN", "dave", inSeen, seen},
	}
	seeded := make([]apitest.SeededSearchRecord, len(searches))
	at := time.Now()
	for index, search := range searches {
		seeded[index] = apitest.SeededSearchRecord{At: at, CallerID: search.maker, Filters: search.filters, Kinds: []string{"issue"}, Ids: []string{search.hit}}
	}
	records := apitest.SeedSearchRecords(t, database, seeded...)
	readers := []string{"alice", "bob", "dave"}
	versions := []string{"/api/v1", "/api/v2"}

	type asked struct{ version, reader, search string }
	open := func(version, reader string, record int) *httptest.ResponseRecorder {
		return openHit(t, handler, version, records[record], reader, uuid.NewString(), map[string]any{"kind": "issue", "id": searches[record].hit, "rank": 1})
	}
	missing := func(version, reader string) openedHitAnswer {
		id := uuid.NewString()
		response := openHit(t, handler, version, id, reader, uuid.NewString(), map[string]any{"kind": "issue", "id": seen, "rank": 1})
		requireOpenedHitRefused(t, reader+"'s hit of a search that nobody made", response, apicode.SearchRecordNotFound)
		return openedHitAnswerOf(t, response, id)
	}
	stored := make([]int, len(records))
	answers := func(phase string) map[asked]openedHitAnswer {
		got := map[asked]openedHitAnswer{}
		for _, version := range versions {
			for _, reader := range readers {
				for record, search := range searches {
					response := open(version, reader, record)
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
	requirePublic := func(phase string, got map[asked]openedHitAnswer) {
		t.Helper()
		for key, answer := range got {
			want := apicode.SearchRecordNotYours
			for _, search := range searches {
				if search.name == key.search && search.maker == key.reader {
					want = apicode.Code{}
				}
			}
			if want.IsZero() && answer.Status != http.StatusCreated || !want.IsZero() && (answer.Status != want.Status() || !strings.Contains(answer.Body, want.Name())) {
				t.Errorf("%s: %s %s opens a hit of %s and gets %d %s, want 201 for the maker and %s for everybody else",
					phase, key.version, key.reader, key.search, answer.Status, answer.Body, apicode.SearchRecordNotYours.Name())
			}
		}
	}

	policiesOff := answers("every project public, the policies off")
	requirePublic("every project public, the policies off", policiesOff)
	storetest.TurnRowSecurityOn(t, database)
	policiesOn := answers("every project public, the policies on")
	requirePublic("every project public, the policies on", policiesOn)
	for key, answer := range policiesOn {
		if answer != policiesOff[key] {
			t.Errorf("every project public: %s %s opens a hit of %s and gets %+v with the policies on and %+v with them off, want one answer",
				key.version, key.reader, key.search, answer, policiesOff[key])
		}
	}

	testserver.MakeProjectPrivate(t, database, deps, "HIDDEN")
	testserver.SeedMember(t, database, deps, "dave", "restricted", "SEEN")
	shown := map[string][]bool{
		"alice": {true, true, true, true, true},
		"bob":   {false, false, true, true, true},
		"dave":  {false, false, false, false, true},
	}
	private := answers("HIDDEN private")
	for _, version := range versions {
		for _, reader := range readers {
			none := missing(version, reader)
			for record, search := range searches {
				key := asked{version, reader, search.name}
				got := private[key]
				if !shown[reader][record] {
					if got != none {
						t.Errorf("HIDDEN private: %s %s opens a hit of %s, which they may not read, and gets %+v, want the answer to a search that nobody made, %+v",
							version, reader, search.name, got, none)
					}
					continue
				}
				if got != policiesOff[key] {
					t.Errorf("HIDDEN private: %s %s opens a hit of %s, which they may read, and gets %+v, want what they got while every project was public, %+v",
						version, reader, search.name, got, policiesOff[key])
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
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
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
	open := func(phase string, rank int, id string) {
		t.Helper()
		path := []string{"/api/v1", "/api/v2"}[version%2]
		version++
		response := openHit(t, handler, path, search, "bob", uuid.NewString(), map[string]any{"kind": "issue", "id": id, "rank": rank})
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
	refuse := func(phase string) {
		t.Helper()
		requireOpenedHitRefused(t, phase+": bob's second seen issue at the rank of the hidden one",
			openHit(t, handler, "/api/v2", search, "bob", uuid.NewString(), map[string]any{"kind": "issue", "id": second, "rank": 2}), apicode.OpenedHitNotAtRank)
		requireOpenedHitRefused(t, phase+": alice's hit of bob's search",
			openHit(t, handler, "/api/v2", search, "alice", uuid.NewString(), map[string]any{"kind": "issue", "id": first, "rank": 1}), apicode.SearchRecordNotYours)
		if count := openedHitCount(t, database, search); count != len(openedRanks) {
			t.Fatalf("%s: the refused hits left %d opened hits, want %d", phase, count, len(openedRanks))
		}
	}
	read := func(phase string, wholeIDs bool, logins ...string) {
		t.Helper()
		for _, path := range []string{"/api/v1", "/api/v2"} {
			for _, login := range logins {
				answer := readSearchRecords(t, handler, path+"/search-records?"+window, login)
				at := slices.IndexFunc(answer.Items, func(item searchRecordAnswer) bool { return item.ID == search })
				if at < 0 {
					t.Fatalf("%s: %s %s reads no record of bob's search among %v", phase, path, login, searchRecordIDs(answer))
				}
				record := answer.Items[at]
				if got := ranks(record.Results); !slices.Equal(got, []int{1, 2, 3}) {
					t.Errorf("%s: %s %s reads the results of bob's search at the ranks %v, want 1, 2 and 3", phase, path, login, got)
				}
				if got := ranks(record.OpenedHits); !slices.Equal(got, openedRanks) {
					t.Errorf("%s: %s %s reads the opened hits of bob's search at the ranks %v, want %v, the number of each hit", phase, path, login, got, openedRanks)
				}
				if got := ids(record.OpenedHits); wholeIDs && !slices.Equal(got, openedIDs) {
					t.Errorf("%s: %s %s reads the opened hits of bob's search as %v, want %v", phase, path, login, got, openedIDs)
				}
			}
		}
	}

	open("the policies off", 2, hidden)
	open("the policies off", 3, second)
	refuse("the policies off")
	read("the policies off", true, "bob", "alice")
	storetest.TurnRowSecurityOn(t, database)
	read("the policies on", true, "bob", "alice")
	open("the policies on", 1, first)
	refuse("the policies on")
	read("the policies on", true, "bob", "alice")
	testserver.MakeProjectPrivate(t, database, deps, "HIDDEN")
	open("HIDDEN private", 3, second)
	refuse("HIDDEN private")
	read("HIDDEN private", true, "alice")
	read("HIDDEN private", false, "bob")
}

const searchOriginAskQuestion = "- [ ] <!-- -->\n\n# zqorigin follows the question task"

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

func encodedJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func searchOriginControls(t *testing.T) (fenced, leaky string) {
	t.Helper()
	statement := `with q as (select $1::jsonb as viewer),
r as materialized (select 'ask'::text as kind, $4::text as id),
txt as (select '` + searchOriginAskQuestion + `'::text as text),
src as (select txt.text from txt)
select origin.text, origin.pieces::text from q cross join r cross join txt cross join src
` + core.SearchOriginLateralForTest(0)
	fenced, leaky = statement, statement
	for _, form := range []struct{ fenced, leaky string }{
		{`(select r.id as id, case when r.kind = 'ask' then r.id::uuid end as ask_id offset 0) origin_hit`, `(select r.id as id) origin_hit`},
		{`origin_ask.id = origin_hit.ask_id`, `origin_ask.id = (case when r.kind = 'ask' then r.id::uuid end)`},
	} {
		if held := strings.Count(statement, form.fenced) + strings.Count(statement, form.leaky); held != 1 {
			t.Fatalf("the origin lateral holds %q or %q %d times, want once: %s", form.fenced, form.leaky, held, statement)
		}
		fenced = strings.Replace(fenced, form.leaky, form.fenced, 1)
		leaky = strings.Replace(leaky, form.fenced, form.leaky, 1)
	}
	return fenced, leaky
}

func TestAnAskHitsSnippetOriginKeepsItsIndexUnderTheRequestRole(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	seenIssue := apitest.CreateInteractionIssue(t, handler, "SEEN", "Seen work", "").Key
	hiddenIssue := apitest.CreateInteractionIssue(t, handler, "HIDDEN", "Hidden work", "").Key
	for _, person := range []string{"alice", "bob"} {
		testserver.SeedMember(t, database, deps, person, "full", "")
	}
	ask := func(issue string) string {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
			"question": searchOriginAskQuestion, "options": []map[string]any{{"label": "Keep"}, {"label": "Drop"}},
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("ask on %s: %d %s", issue, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[model.Ask](t, response).ID
	}
	seenAsk, hiddenAsk := ask(seenIssue), ask(hiddenIssue)

	public := map[string]map[string]json.RawMessage{}
	for _, login := range []string{"alice", "bob"} {
		public[login] = searchAnswerOf(t, handler, t.Context(), login)
		hits := searchHitsOf(t, public[login])
		found := []string{}
		for _, hit := range hits {
			found = append(found, searchHitID(t, hit))
		}
		slices.Sort(found)
		want := []string{seenAsk, hiddenAsk}
		slices.Sort(want)
		if !slices.Equal(found, want) {
			t.Fatalf("every project public, the policies off: %s finds %v, want both asks %v", login, found, want)
		}
		for _, hit := range hits {
			if len(hit["snippet_tree"]) == 0 || string(hit["snippet_tree"]) == "null" {
				t.Fatalf("every project public, the policies off: %s finds the ask %s without its snippet tree: %v", login, searchHitID(t, hit), hit)
			}
		}
	}
	storetest.TurnRowSecurityOn(t, database)
	for _, login := range []string{"alice", "bob"} {
		if got, want := encodedJSON(t, searchAnswerOf(t, handler, t.Context(), login)), encodedJSON(t, public[login]); got != want {
			t.Errorf("every project public: %s's search with the policies on answers %s, want what it answered with them off, %s", login, got, want)
		}
	}
	testserver.MakeProjectPrivate(t, database, deps, "HIDDEN")
	if got, want := encodedJSON(t, searchAnswerOf(t, handler, t.Context(), "alice")), encodedJSON(t, public["alice"]); got != want {
		t.Errorf("HIDDEN private: alice, who sees every project, answers %s, want what she answered while every project was public, %s", got, want)
	}

	recorded, sent := storetest.WithOwnRequestStatements(t.Context())
	bobs := searchAnswerOf(t, handler, recorded, "bob")
	withoutRank := func(hit map[string]json.RawMessage) string {
		kept := map[string]json.RawMessage{}
		for name, value := range hit {
			if name != "rank" {
				kept[name] = value
			}
		}
		return encodedJSON(t, kept)
	}
	var wantHits []string
	for _, hit := range searchHitsOf(t, public["bob"]) {
		if searchHitID(t, hit) == seenAsk {
			wantHits = append(wantHits, withoutRank(hit))
		}
	}
	var gotHits []string
	for _, hit := range searchHitsOf(t, bobs) {
		gotHits = append(gotHits, withoutRank(hit))
	}
	if !slices.Equal(gotHits, wantHits) {
		t.Errorf("HIDDEN private: bob finds %v, want the ask of SEEN alone, as he found it while every project was public: %v", gotHits, wantHits)
	}
	for _, count := range []string{"total", "reachable"} {
		if string(bobs[count]) != "1" {
			t.Errorf("HIDDEN private: bob's search counts %s %s, want 1: the ask of HIDDEN is not counted", count, bobs[count])
		}
	}

	fenced, leaky := searchOriginControls(t)
	parameters := *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Trees: true, Viewer: apitest.EveryProjectViewer})
	arguments := append(core.SearchQueryArgumentsForTest(t.Context(), parameters)[core.SearchSeenParamForTest:], seenAsk)
	bob := store.WithViewer(recorded, store.Viewer{Sees: []string{"SEEN"}, Person: "bob", Open: true})
	origins := map[string]string{}
	for name, statement := range map[string]string{"fenced": fenced, "leaky": leaky} {
		var text, pieces *string
		if err := deps.Store.Pool.QueryRow(bob, statement, arguments...).Scan(&text, &pieces); err != nil {
			t.Fatalf("read the %s origin of bob's ask as %s: %v", name, store.RequestRole, err)
		}
		if text == nil || pieces == nil {
			t.Fatalf("the %s origin of bob's ask reads %v and pieces %v as %s, want both", name, text, pieces, store.RequestRole)
		}
		origins[name] = *text + "|" + *pieces
		var ownerText, ownerPieces *string
		if err := database.Pool.QueryRow(t.Context(), statement, arguments...).Scan(&ownerText, &ownerPieces); err != nil {
			t.Fatalf("read the %s origin of bob's ask as the owner: %v", name, err)
		}
		if ownerText == nil || ownerPieces == nil || *ownerText+"|"+*ownerPieces != origins[name] {
			t.Errorf("the %s origin of bob's ask reads %v and %v as the owner, want what it reads as %s, %s", name, ownerText, ownerPieces, store.RequestRole, origins[name])
		}
	}
	if origins["fenced"] != origins["leaky"] {
		t.Errorf("the origin of bob's ask reads %s, and %s in the leaky form, want one answer", origins["fenced"], origins["leaky"])
	}

	var searches []string
	for _, text := range sent.Texts() {
		if strings.Contains(text, "origin_hit") && text != fenced && text != leaky {
			searches = append(searches, text)
		}
	}
	if len(searches) == 0 {
		t.Fatalf("bob's search sent no statement with the snippet origins as %s, so there is none to judge: %d statements", store.RequestRole, len(sent.Texts()))
	}
	faults := sent.LostIndexes(t)
	var server string
	if err := database.Pool.QueryRow(t.Context(), `select current_setting('server_version')`).Scan(&server); err != nil {
		t.Fatal(err)
	}
	onAsks := func(sql string) []storetest.IndexFault {
		return slices.DeleteFunc(slices.Clone(faults), func(fault storetest.IndexFault) bool { return fault.SQL != sql || fault.Table != "asks" })
	}
	if lost := onAsks(leaky); !slices.ContainsFunc(lost, func(fault storetest.IndexFault) bool {
		return fault.Refused == nil && !fault.Check && !fault.Closed && (fault.Whole || slices.Contains(fault.Without, "id"))
	}) {
		t.Errorf("control: the check finds %v on asks in the leaky form of the origin, want a lost index (PostgreSQL %s)", lost, server)
	}
	if lost := onAsks(fenced); len(lost) != 0 {
		t.Errorf("control: the check finds a lost index on asks in the fenced form of the origin: %v", lost)
	}
	for _, search := range searches {
		if lost := onAsks(search); len(lost) != 0 {
			t.Errorf("bob's search loses an index on asks: %v", lost)
		}
	}
}
