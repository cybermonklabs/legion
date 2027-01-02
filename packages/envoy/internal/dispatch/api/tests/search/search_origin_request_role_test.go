//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	searchOriginAskQuestion       = "- [ ] <!-- -->\n\n# zqorigin follows the question task"
	searchOriginHiddenAskQuestion = "- [ ] <!-- -->\n\n# zqorigin zqorigin follows the question task"
)

func originSearchAnswer(t *testing.T, handler http.Handler, ctx context.Context, login string) map[string]json.RawMessage {
	t.Helper()
	return treeSearchAnswer(t, handler, ctx, "/api/v1/search/results?"+url.Values{"q": {"zqorigin"}, "keywords_only": {"true"}}.Encode(), login)
}

func treeSearchAnswer(t *testing.T, handler http.Handler, ctx context.Context, target, login string) map[string]json.RawMessage {
	t.Helper()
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

func originHitsOf(t *testing.T, answer map[string]json.RawMessage) []map[string]json.RawMessage {
	t.Helper()
	var hits []map[string]json.RawMessage
	if err := json.Unmarshal(answer["results"], &hits); err != nil {
		t.Fatalf("decode the results %s: %v", answer["results"], err)
	}
	return hits
}

func originHitID(t *testing.T, hit map[string]json.RawMessage) string {
	t.Helper()
	var id string
	if err := json.Unmarshal(hit["id"], &id); err != nil {
		t.Fatalf("decode the id of %v: %v", hit, err)
	}
	return id
}

func originHitIDs(t *testing.T, answer map[string]json.RawMessage) []string {
	t.Helper()
	ids := []string{}
	for _, hit := range originHitsOf(t, answer) {
		ids = append(ids, originHitID(t, hit))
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
	lateral := searchkit.SearchOriginLateralForTest(0)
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

// TestAnAskHitsSnippetOriginKeepsItsIndexUnderTheRequestRole: alice asks two questions on an issue of SEEN
// and one on an issue of HIDDEN, each with a snippet origin. alice and bob find the three asks with their
// snippets with every project public, on the owner's pool and on the request pool alike. Once HIDDEN is private
// to alice, bob finds the asks of SEEN with the snippets, order, total and reachable that he finds once the ask
// of HIDDEN is removed. The origin lookup of an ask reads asks by their id under the request role: on PostgreSQL
// 18.7 and later a fenced lookup keeps that index, and a leaky one, the control, loses it. An older server keeps
// the index in both, so the control cannot pass there, and the test logs that the index check is not applicable.
func TestAnAskHitsSnippetOriginKeepsItsIndexUnderTheRequestRole(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{SearchItemsWorkerRuns: true})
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
	apitest.DrainSearchItems(t, t.Context(), database)

	public := map[string]map[string]json.RawMessage{}
	for _, login := range []string{"alice", "bob"} {
		public[login] = originSearchAnswer(t, handler, t.Context(), login)
		hits := originHitsOf(t, public[login])
		found := originHitIDs(t, public[login])
		sorted, want := slices.Sorted(slices.Values(found)), []string{seenAsk, hiddenAsk, laterAsk}
		slices.Sort(want)
		if !slices.Equal(sorted, want) || found[0] != hiddenAsk {
			t.Fatalf("every project public, the policies off: %s finds %v, want the three asks %v, the ask of HIDDEN first, since it holds the word twice", login, found, want)
		}
		for _, hit := range hits {
			if len(hit["snippet_tree"]) == 0 || string(hit["snippet_tree"]) == "null" {
				t.Fatalf("every project public, the policies off: %s finds the ask %s without its snippet tree: %v", login, originHitID(t, hit), hit)
			}
		}
	}
	roles := &atomic.Pointer[storetest.RequestRoles]{}
	roles.Store(&storetest.RequestRoles{})
	requests := testserver.WatchedRoutesOnRequests(t, database, served, roles, "GET /api/v1/search/results")
	requireRole := func(when string) {
		t.Helper()
		roles.Swap(&storetest.RequestRoles{}).Require(t, when, store.RequestRole)
	}
	searchesJudgedByTheSearchTests, searchStatements := storetest.WithOwnRequestStatements(t.Context())
	pools := []struct {
		name string
		on   http.Handler
	}{{"the owner's pool", handler}, {"the request pool", requests}}
	for _, pool := range pools {
		for _, login := range []string{"alice", "bob"} {
			if got, want := encodedJSON(t, originSearchAnswer(t, pool.on, searchesJudgedByTheSearchTests, login)), encodedJSON(t, public[login]); got != want {
				t.Errorf("every project public, the policies on, on %s: %s's search answers %s, want what it answered with them off, %s", pool.name, login, got, want)
			}
		}
	}
	requireRole("every project public")
	testserver.MakeProjectPrivate(t, database, deps, "HIDDEN")
	for _, pool := range pools {
		if got, want := encodedJSON(t, originSearchAnswer(t, pool.on, searchesJudgedByTheSearchTests, "alice")), encodedJSON(t, public["alice"]); got != want {
			t.Errorf("HIDDEN private, on %s: alice, who sees every project, answers %s, want what she answered while every project was public, %s", pool.name, got, want)
		}
	}

	withoutRank := func(hit map[string]json.RawMessage) string {
		kept := maps.Clone(hit)
		delete(kept, "rank")
		return encodedJSON(t, kept)
	}
	visible := slices.DeleteFunc(originHitIDs(t, public["bob"]), func(id string) bool { return id == hiddenAsk })
	var wantHits []string
	for _, hit := range originHitsOf(t, public["bob"]) {
		if originHitID(t, hit) != hiddenAsk {
			wantHits = append(wantHits, withoutRank(hit))
		}
	}
	bobs := map[string]map[string]json.RawMessage{}
	for _, pool := range pools {
		bobs[pool.name] = originSearchAnswer(t, pool.on, searchesJudgedByTheSearchTests, "bob")
		var gotHits []string
		for _, hit := range originHitsOf(t, bobs[pool.name]) {
			gotHits = append(gotHits, withoutRank(hit))
		}
		if !slices.Equal(gotHits, wantHits) {
			t.Errorf("HIDDEN private, on %s: bob finds %v, want the asks of SEEN, in their order and with the snippets he found while every project was public: %v", pool.name, gotHits, wantHits)
		}
	}
	requireRole("HIDDEN private")

	apitest.SeedExec(t, database, "remove the ask of HIDDEN", `delete from asks where id = $1::uuid`, hiddenAsk)
	apitest.DrainSearchItems(t, t.Context(), database)
	for _, pool := range pools {
		if found := originHitIDs(t, originSearchAnswer(t, pool.on, searchesJudgedByTheSearchTests, "alice")); !slices.Equal(found, visible) {
			t.Errorf("the ask of HIDDEN removed, on %s: alice, who sees every project, finds %v, want the asks of SEEN alone, %v", pool.name, found, visible)
		}
		gone := originSearchAnswer(t, pool.on, searchesJudgedByTheSearchTests, "bob")
		if found := originHitIDs(t, gone); !slices.Equal(found, visible) {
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
	requireRole("the ask of HIDDEN removed")

	built, fenced, leaky := searchOriginControls(t)
	parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Trees: true, Viewer: apitest.EveryProjectViewer})
	arguments := append(searchkit.SearchQueryArgumentsForTest(t.Context(), parameters)[searchkit.SearchSeenParamForTest:], seenAsk)
	judged, lookupStatements := storetest.WithOwnRequestStatements(t.Context())
	bob := store.WithViewer(judged, store.Viewer{Sees: []string{"SEEN"}, Person: "bob", Open: true})
	requestStore := storetest.Request(t, database)
	lookups := map[string]string{"as the search builds it": built, "fenced": fenced, "leaky": leaky}
	origins := map[string]string{}
	for name, statement := range lookups {
		var pieces, ownerPieces *string
		if err := requestStore.Pool.QueryRow(bob, statement, arguments...).Scan(&pieces); err != nil {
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

	if !slices.ContainsFunc(searchStatements.Texts(), func(text string) bool { return strings.Contains(text, "origin_hit") }) {
		t.Fatalf("the searches sent no statement with the snippet origins as %s: %d statements", store.RequestRole, len(searchStatements.Texts()))
	}
	server, loses := storetest.ServerLosesLeakyIndexConditions(t, database.Pool)
	if !loses {
		t.Logf("the index check of the origin lookups is not applicable here: PostgreSQL %s keeps the index condition that the leaky lookup loses on PostgreSQL 18.7 and later", server)
		return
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
}
