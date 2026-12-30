//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestBM25CountsOnlyConversationFilesTheViewerMayRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{})
	apitest.CreateInteractionIssue(t, rig.Handler, "HOME", "Home notes", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
	comment := apitest.SeedConversationFileComment(t, rig.Database)
	var ask string
	if err := rig.Database.Pool.QueryRow(ctx, `
		insert into asks (artifact_id, author, question)
		select id, '{"kind":"user","id":"alice"}', 'Zebraquill question here.'
		from artifacts where session_id = $1 returning id::text`, apitest.ConversationSession).Scan(&ask); err != nil {
		t.Fatal(err)
	}
	apitest.AccessWrite(t, rig.Database, "make HOME private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(ctx, tx, rig.Deps.Events, "HOME", model.ProjectPrivate, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	caller := testserver.NewBrokerCaller(t)
	const token = "bm25-owner-session-token"
	credential := apitest.LiveNamedToken(caller.Jkt)
	credential.Person, credential.Session = "alice", apitest.ConversationSession
	rig.Broker.Says(token, credential)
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
			rig.Handler.ServeHTTP(response, caller.Presenting(t, http.MethodGet, target, token, nil))
		} else {
			response = apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, tc.name)
		}
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status %d: %s", tc.name, response.Code, response.Body.String())
		}
		got := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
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

func TestBM25UsesCurrentOwnerWhenIndexedProjectIsStale(t *testing.T) {
	t.Parallel()
	f := testserver.SeedProjectAccess(t, true)
	target := "/api/v1/search?q=" + url.QueryEscape(apitest.ProjectAccessWord) + "&keywords_only=true"
	before := f.Search(t, target, "bob")
	owner := f.Search(t, target, "alice")
	if owner.Total <= before.Total {
		t.Fatalf("positive control: owner total %d, bob total %d", owner.Total, before.Total)
	}
	tag, err := f.Database.Pool.Exec(context.Background(),
		`update search_items set project_key = 'OPEN' where project_key = 'VAULT'`)
	if err != nil || tag.RowsAffected() == 0 {
		t.Fatalf("make VAULT labels stale: updated %d rows, error %v", tag.RowsAffected(), err)
	}
	after := f.Search(t, target, "bob")
	if after.Total != before.Total || after.Reachable != before.Reachable || !slices.Equal(after.Hits, before.Hits) {
		t.Errorf("stale labels changed bob's answer: before %+v, after %+v", before, after)
	}
}

func TestEachKindKeepsItsBestMatchesBesideAnotherKindsBetterOnes(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "RDEPTH", "Depth survey", "")
	for i := range 2*contracts.SearchKindDepth + 10 {
		apitest.SearchComment(t, handler, issue.Key, "alice", fmt.Sprintf("orrery orrery orrery %d", i))
	}
	ask := apitest.CreateSearchAsk(t, handler, issue.Key, "Where is the manual for the orrery that the calibration team keeps?")
	query := url.Values{"q": {"orrery"}, "kind": {"comment", "ask"}, "keywords_only": {"true"}, "limit": {strconv.Itoa(api.SearchMaxLimitForTest)}}
	place, reachable := -1, 0
	for offset := 0; offset <= contracts.SearchKindDepth && place < 0; offset += api.SearchMaxLimitForTest {
		query.Set("offset", strconv.Itoa(offset))
		body := apitest.SearchResponse(t, handler, query.Encode())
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

func TestSearchRefusesAQueryPostgresCannotParse(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	spellings := []func(dashes string) string{
		func(d string) string { return "x OR y z " + d + "w" },
		func(d string) string { return d + "w" },
		func(d string) string { return "x OR " + d + `"w v"` },
	}
	for _, spelling := range spellings {
		accepted, refused := 0, 0
		for n := 28; n <= 34; n++ {
			q := spelling(strings.Repeat("- ", n))
			_, parseErr := database.Pool.Exec(t.Context(), "select websearch_to_tsquery('english', "+core.SearchWebsearchTextForTest+")", q)
			if parseErr == nil {
				accepted++
			} else {
				refused++
			}
			for _, path := range []string{"/api/v1/search", "/api/v2/search-results"} {
				response := apitest.SearchRequestOn(t, handler, path, url.Values{"q": {q}, "keywords_only": {"true"}}.Encode())
				code, _ := testserver.RefusalOf(t, response)
				switch {
				case parseErr == nil && response.Code != http.StatusOK:
					t.Errorf("GET %s q=%q, which Postgres parses, answered %d %s; want 200", path, q, response.Code, response.Body)
				case parseErr != nil && (response.Code != http.StatusBadRequest || code != "INVALID_QUERY"):
					t.Errorf("GET %s q=%q, which Postgres refuses (%v), answered %d %s; want 400 INVALID_QUERY", path, q, parseErr, response.Code, response.Body)
				}
			}
		}
		if accepted == 0 || refused == 0 {
			t.Errorf("spelling %q: Postgres accepted %d and refused %d of the counts, so the case tests one side only", spelling("- - - "), accepted, refused)
		}
	}
}

func TestSearchCountsAnIssueTheQueryNamesByKeyAlone(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: &apitest.FakeEmbedder{}})
	issue := apitest.CreateInteractionIssue(t, handler, "RCOND", "Condition survey", "Readings of the old pump house.")
	number := strings.TrimPrefix(issue.Key, "RCOND-")
	for _, mode := range []string{"true", "false"} {
		body := apitest.SearchResponse(t, handler, url.Values{"q": {number}, "project": {"RCOND"}, "keywords_only": {mode}}.Encode())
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

// TestANamedKeyMeetsAPhraseByItsRowOfSearchItems: an issue the query names by key, beside a
// phrase, is answered only where the phrase matches the issue's row of search_items, which the
// search items worker keeps after each write commits, and never by the issue's own search column,
// which a trigger keeps inside the write. Both issues are taken by the worker, and then each one's
// row is rewritten under it with no queue row left to take it back: the first's row holds the
// phrase, which its own column does not; the second's own column holds it, which its row no longer
// does. A query that names both answers the first alone. An arm that reads the issues' own columns
// answers the second alone.
func TestANamedKeyMeetsAPhraseByItsRowOfSearchItems(t *testing.T) {
	t.Parallel()
	const phrase = "lantern quorum"
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: &apitest.FakeEmbedder{}, SearchItemsWorkerRuns: true})
	indexed := apitest.CreateInteractionIssue(t, handler, "RNAMED", "Harbour rota", "").Key
	stale := apitest.CreateSearchIssue(t, handler, "RNAMED", "Lantern quorum survey", "")
	apitest.DrainSearchItems(t, t.Context(), database)
	apitest.SeedExec(t, database, "the first issue's row of search_items, holding the phrase its own column does not", `
		update search_items set text = $2, search = to_tsvector('english', $2)
		 where kind = 'issue' and id = $1`, indexed, "Lantern quorum survey")
	apitest.SeedExec(t, database, "the second issue's row of search_items, without the phrase its own column holds", `
		update search_items set text = $2, search = to_tsvector('english', $2)
		 where kind = 'issue' and id = $1`, stale, "Harbour rota")

	query := indexed + " " + stale + ` "` + phrase + `"`
	body := apitest.SearchResponse(t, handler, url.Values{"q": {query}, "keywords_only": {"true"}}.Encode())
	if apitest.SearchResultOf(body, "issue", indexed) == nil || apitest.SearchResultOf(body, "issue", stale) != nil {
		t.Fatalf("q=%s answered %+v; want %s alone: its row of search_items holds the phrase, and %s's own column alone holds it",
			query, body.Results, indexed, stale)
	}
}

func TestSearchReadsADashInsideAPhraseAsThePhrasesOwn(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "RPHR", "Independent parent", "")
	id := apitest.SearchComment(t, handler, issue.Key, "alice", "red ferry sentinel")
	const query = `"red -ferry"`
	var phraseMatches bool
	if err := database.Pool.QueryRow(t.Context(), "select search @@ websearch_to_tsquery('english', $2) from comments where id = $1::uuid", id, query).Scan(&phraseMatches); err != nil {
		t.Fatalf("read whether Postgres's own reading of %s matches the comment: %v", query, err)
	}
	if !phraseMatches {
		t.Fatalf("websearch_to_tsquery(%s) does not match the comment, so the case decides nothing", query)
	}
	body := apitest.SearchResponse(t, handler, url.Values{"q": {query}, "kind": {"comment"}, "keywords_only": {"true"}}.Encode())
	if len(body.Results) != 1 || body.Results[0].ID != id || body.Total != 1 {
		t.Fatalf("q=%s answered %d results, total %d; want the comment %s, which holds the phrase", query, len(body.Results), body.Total, id)
	}
}

// If this test fails because it is brittle, delete it.
func TestSearchAnswersAPhraseWithADashInsideItAsThePhrase(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "RDASH", "red pump", "the red ferry leaves at dawn")
	answers := map[string]displaymodel.SearchResponse{}
	for _, q := range []string{`"red ferry"`, `"red -ferry"`} {
		answers[q] = apitest.SearchResponse(t, handler, url.Values{"q": {q}, "kind": {"issue"}, "keywords_only": {"true"}}.Encode())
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

// If this test fails because it is brittle, delete it.
func TestSearchReadsAQueryAsPostgresReadsIt(t *testing.T) {
	t.Parallel()
	_, database := testserver.NewTestHandlerWithStore(t)
	cases := []struct {
		q, ranked, conditions string
		operators             []string
	}{
		{`spec legion`, `spec legion`, ``, []string{}},
		{`"The Spec" for Legion`, `Spec Legion`, `'spec' & 'legion'`, []string{}},
		{`"search_items"`, `search items`, `'search' <-> 'item'`, []string{"phrase"}},
		{`"well-known"`, `well-known well known`, `'well-known' <-> 'well' <-> 'known'`, []string{"phrase"}},
		{`spec -the`, `spec -the`, ``, []string{}},
		{`legion -spec`, `legion`, `'legion' & !'spec'`, []string{"exclude"}},
		{`signal -"segmentation fault"`, `signal`, `'signal' & !( 'segment' <-> 'fault' )`, []string{"phrase", "exclude"}},
		{`"sad cat" OR "fat rat"`, `sad cat fat rat`, `'sad' <-> 'cat' | 'fat' <-> 'rat'`, []string{"phrase", "or"}},
		{`"sad cat" or "fat rat"`, `sad cat fat rat`, `'sad' <-> 'cat' & 'fat' <-> 'rat'`, []string{"phrase"}},
		{`in a day or two`, `in a day or two`, ``, []string{}},
		{`check the deploy logs or something`, `check the deploy logs or something`, ``, []string{}},
		{`ask Morgan or other cloud operators`, `ask Morgan or other cloud operators`, ``, []string{}},
		{`The rollout failed again, so check the deploy logs or something and ask Morgan or other cloud operators whether the quota moves in a day or two`,
			`The rollout failed again, so check the deploy logs or something and ask Morgan or other cloud operators whether the quota moves in a day or two`, ``, []string{}},
		{`alpha OR beta`, `alpha beta`, `'alpha' | 'beta'`, []string{"or"}},
		{`alpha Or beta`, `alpha Or beta`, ``, []string{}},
		{`alpha oR beta`, `alpha oR beta`, ``, []string{}},
		{`alpha (or) beta`, `alpha (or) beta`, ``, []string{}},
		{`alpha or, beta`, `alpha or, beta`, ``, []string{}},
		{`alpha or -beta`, `alpha`, `'alpha' & !'beta'`, []string{"exclude"}},
		{`alpha or OR beta`, `alpha beta`, `'alpha' | 'beta'`, []string{"or"}},
		{`"x or y"`, `x y`, `'x' <2> 'y'`, []string{"phrase"}},
		{`-or`, `-or`, ``, []string{}},
		{`or`, `or`, ``, []string{}},
		{`example.com/or/x or y`, `example.com/or/x or y`, ``, []string{}},
		{`or/x or y`, `or/x or y`, ``, []string{}},
		{`or/x foo`, `or/x foo`, ``, []string{}},
		{`or@example.net`, `or@example.net`, ``, []string{}},
		{`or.example.com`, `or.example.com`, ``, []string{}},
		{`foo OR or.example.com`, `foo or.example.com`, `'foo' | 'or.example.com'`, []string{"or"}},
		{`"red -ferry"`, `red ferry`, `'red' <-> 'ferri'`, []string{"phrase"}},
		{`the -ferry`, ``, `!'ferri'`, []string{"exclude"}},
		{`university -spec`, `university`, `'univers' & !'spec'`, []string{"exclude"}},
		{`Legion legion -spec`, `Legion`, `'legion' & 'legion' & !'spec'`, []string{"exclude"}},
		{`"state of the art"`, `state art`, `'state' <3> 'art'`, []string{"phrase"}},
		{`"state of the art" - 3`, `state art`, `'state' <3> 'art' & !'3'`, []string{"phrase", "exclude"}},
		{`release -beta`, `release`, `'releas' & !'beta'`, []string{"exclude"}},
		{`search_items fill`, `search_items fill`, ``, []string{}},
		{`DEMO-417 bm25`, `DEMO-417 bm25`, ``, []string{}},
		{`well-known fact`, `well-known fact`, ``, []string{}},
		{`search.go OR bm25`, `search.go bm25`, `'search.go' | 'bm25'`, []string{"or"}},
		{`search.go or bm25`, `search.go or bm25`, ``, []string{}},
		{"日本語\u3000テスト", "日本語\u3000テスト", ``, []string{}},
		{"alpha\u2003beta", "alpha\u2003beta", ``, []string{}},
		{`rule v72(b) frozen object keeps address and bytes`, `rule v72(b) frozen object keeps address and bytes`, ``, []string{}},
		{`f(x)`, `f(x)`, ``, []string{}},
		{`foo.bar(baz)`, `foo.bar(baz)`, ``, []string{}},
		{`x!y`, `x!y`, ``, []string{}},
		{`x&y`, `x&y`, ``, []string{}},
		{`x|y`, `x|y`, ``, []string{}},
		{`x<y`, `x<y`, ``, []string{}},
		{`<div>`, `<div>`, ``, []string{}},
		{`a/b`, `a/b`, ``, []string{}},
		{`x[1]`, `x[1]`, ``, []string{}},
		{`f(-x)`, `f`, `'f' & !'x'`, []string{"exclude"}},
		{`x(OR)y`, `x y`, `'x' | 'y'`, []string{"or"}},
	}
	for _, c := range cases {
		engine, err := core.ReadSearchEngineForTest(t.Context(), database.Pool, c.q)
		if err != nil {
			t.Fatalf("read %q: %v", c.q, err)
		}
		if core.SearchEngineRankedForTest(&engine) != c.ranked || core.SearchEngineConditionsForTest(&engine) != c.conditions || !slices.Equal(core.SearchEngineOperatorsForTest(engine), c.operators) {
			t.Errorf("q=%q: ranks by %q, conditions %q, operators %q; want %q, %q, %q",
				c.q, core.SearchEngineRankedForTest(&engine), core.SearchEngineConditionsForTest(&engine), core.SearchEngineOperatorsForTest(engine), c.ranked, c.conditions, c.operators)
		}
	}
}

func TestSearchFindsWhatAQuerysOperatorsAdmit(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "ROPS", "Operator survey", "")
	comments := map[string]string{}
	for _, body := range []string{"signal lost overnight", "signal segmentation fault report", "the fat rat sleeps", "spec review notes", "how to deploy the relay", "the university archive", "the agreed university spec", "the agreed archive plan", "the release is cut", "the beta release slipped", "the database restarted", "the node.js runtime", "pin 1.5.1 everywhere", "edit search.go first", "search_items fill finished", "the search ran", "a well-known fact", "well enough"} {
		comments[body] = apitest.SearchComment(t, handler, issue.Key, "alice", body)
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
		answer := apitest.SearchResponse(t, handler, url.Values{"q": {q}, "kind": {"comment"}, "keywords_only": {"true"}}.Encode())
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
			engine, err := core.ReadSearchEngineForTest(t.Context(), database.Pool, c.q)
			if err != nil {
				t.Fatalf("read %q: %v", c.q, err)
			}
			candidates := answered(core.SearchEngineRankedForTest(&engine))
			for _, body := range c.refused {
				if matches(c.q, body) {
					t.Fatalf("websearch_to_tsquery(%q) matches %q, so its refusal decides nothing", c.q, body)
				}
				if !slices.Contains(candidates, comments[body]) {
					t.Fatalf("q=%q, the words %q ranks by, answered %v without the comment %q, so no condition of that query is what keeps it out",
						core.SearchEngineRankedForTest(&engine), c.q, candidates, body)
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

func TestSearchReadsAnIdentifierAsAPlainWord(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "RIDENT", "Identifier survey", "")
	both := apitest.SearchComment(t, handler, issue.Key, "alice", "search_items fill finished")
	one := apitest.SearchComment(t, handler, issue.Key, "alice", "the fill stalled")
	for _, q := range []string{"search_items fill", "well-known fill"} {
		body := apitest.SearchResponse(t, handler, url.Values{"q": {q}, "kind": {"comment"}, "keywords_only": {"true"}}.Encode())
		if len(body.Query.Operators) != 0 {
			t.Errorf("q=%q names the operators %q; want none", q, body.Query.Operators)
		}
		if q == "search_items fill" && apitest.SearchResultOf(body, "comment", both) == nil {
			t.Errorf("q=%q answered %+v; want the comment %s, which holds every word", q, body.Results, both)
		}
		if apitest.SearchResultOf(body, "comment", one) == nil {
			t.Errorf("q=%q answered %+v; want the comment %s, which holds fill", q, body.Results, one)
		}
	}
}

func TestSearchReadsALowercaseOrAsAWord(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "RPLAINOR", "Plain or survey", "")
	harbor := apitest.SearchComment(t, handler, issue.Key, "alice", "the harbor froze")
	lantern := apitest.SearchComment(t, handler, issue.Key, "alice", "the lantern lit")
	address := apitest.SearchComment(t, handler, issue.Key, "alice", "write to or@example.net")
	path := apitest.SearchComment(t, handler, issue.Key, "alice", "lives at or/x")
	host := apitest.SearchComment(t, handler, issue.Key, "alice", "or.example.com is down")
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
		{"or@example.net", []string{}, []string{address}, nil},
		{"or/x", []string{}, []string{path}, nil},
		{"or.example.com", []string{}, []string{host}, nil},
		{"lantern OR or.example.com", []string{"or"}, []string{lantern, host}, []string{harbor}},
	} {
		body := apitest.SearchResponse(t, handler, url.Values{"q": {c.q}, "kind": {"comment"}, "keywords_only": {"true"}}.Encode())
		if !slices.Equal(body.Query.Operators, c.operators) {
			t.Errorf("q=%q names the operators %q; want %q", c.q, body.Query.Operators, c.operators)
		}
		for _, id := range c.found {
			if apitest.SearchResultOf(body, "comment", id) == nil {
				t.Errorf("q=%q answered %+v; want the comment %s", c.q, body.Results, id)
			}
		}
		for _, id := range c.missing {
			if apitest.SearchResultOf(body, "comment", id) != nil {
				t.Errorf("q=%q answered the comment %s; want it left out", c.q, id)
			}
		}
	}
}

func TestASearchAtACutReadsALowercaseOrAsAWord(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "CUTOR", "Plain or at a cut", "The keeper's list.")
	both := w.Comment(t, "The lantern by the harbor wall.")
	alone := w.Comment(t, "The lantern on the hill.")
	cut := w.Cut(t)
	w.Fill(t, cut)

	answer := w.searchAt(t, apitest.Keywords("lantern or harbor"), cut)
	if answer.hit("comment", both) == nil {
		t.Errorf("at the cut, q=%q answered %+v; want the comment %s, which held both words", "lantern or harbor", answer.Results, both)
	}
	if answer.hit("comment", alone) != nil {
		t.Errorf("at the cut, q=%q answered the comment %s, which held lantern alone; want it left out", "lantern or harbor", alone)
	}

	response := apitest.CountedGet(t, w.handler, testserver.WithAsOf(t, "/api/v1/search/results?"+apitest.Keywords("or").Encode(), cut))
	if response.Code != http.StatusOK {
		t.Fatalf("at the cut, q=or: status=%d body=%s", response.Code, response.Body.String())
	}
	if body := apitest.DecodeBody[displaymodel.SearchResponse](t, response); len(body.Results) != 0 || body.Total != 0 {
		t.Errorf("at the cut, q=or answered %d results and total %d; want none, as a query of no word", len(body.Results), body.Total)
	}
}

func TestSearchPlacesAnIssueAboveItsOwnMatchingDocument(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "RISSUE", "Navigation instruments",
		"# Instruments\n\nThe astrolabe measures altitude. Every astrolabe is brass.\n")
	other := apitest.CreateInteractionIssue(t, handler, "RISSUEB", "Other work", "")
	comment := apitest.SearchComment(t, handler, other.Key, "alice", "Move the astrolabe diagram.")
	for _, mode := range []string{"true", "false"} {
		body := apitest.SearchResponse(t, handler, url.Values{"q": {"astrolabe"}, "keywords_only": {mode}}.Encode())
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

func TestAMeaningSearchHoldsItsHitsToTheQuerysConditions(t *testing.T) {
	t.Parallel()
	const title = "Red fast ferry sentinel"
	queries := []string{`"red ferry"`, `sentinel -red`, `-red`}
	vectors := map[string][]float32{apitest.IssueEmbeddingText(title, "ordinary notes"): apitest.AngledVector(0.9, 2)}
	for _, q := range queries {
		vectors[q] = apitest.QueryVector()
	}
	embedder := &apitest.FakeEmbedder{Vectors: vectors}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: embedder})
	issue := apitest.CreateInteractionIssue(t, handler, "RMEAN", title, "ordinary notes")
	timetable := apitest.CreateSearchIssue(t, handler, "RMEAN", "Red ferry timetable", "ordinary notes")
	logbook := apitest.CreateSearchIssue(t, handler, "RMEAN", "Sentinel logbook", "ordinary notes")
	apitest.ProcessAllPending(t, database, embedder)
	control := apitest.SearchResponse(t, handler, url.Values{"q": {"sentinel"}, "keywords_only": {"true"}, "kind": {"issue"}}.Encode())
	if apitest.SearchResultOf(control, "issue", issue.Key) == nil {
		t.Fatalf("q=sentinel answered %+v; want the issue %s, so the cases below decide something", control.Results, issue.Key)
	}
	meets := map[string]string{`"red ferry"`: timetable, `sentinel -red`: logbook, `-red`: logbook}
	for _, q := range queries {
		for _, mode := range []string{"true", "false"} {
			body := apitest.SearchResponse(t, handler, url.Values{"q": {q}, "keywords_only": {mode}, "kind": {"issue"}}.Encode())
			if apitest.SearchResultOf(body, "issue", issue.Key) != nil {
				t.Errorf("q=%s keywords_only=%s answered %+v; want nothing of the issue %s, which fails the query's condition", q, mode, body.Results, issue.Key)
			}
			if apitest.SearchResultOf(body, "issue", meets[q]) == nil || body.Total != 1 || body.Query.Broadened {
				t.Errorf("q=%s keywords_only=%s answered %+v, total %d, query %+v; want the issue %s, which meets the condition, alone, total 1, not broadened",
					q, mode, body.Results, body.Total, body.Query, meets[q])
			}
		}
	}
}

func TestASearchOfThePresentReadsOneSnapshot(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	ctx := t.Context()
	server := api.NewServerForTest(core.ServerFieldsForTest{Deps: deps})
	parameters := *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Text: "sentineltoken", Status: "triage", Limit: core.SearchDefaultLimitForTest, Viewer: apitest.EveryProjectViewer})
	answer := func(t *testing.T, tx pgx.Tx, key string) displaymodel.SearchResponse {
		t.Helper()
		read, err := core.ReadBM25ForTest(ctx, tx, parameters, time.Minute)
		if err != nil {
			t.Fatalf("read the bm25 candidates: %v", err)
		}
		if !slices.Contains(core.SearchBM25ReadIdsForTest(&read), key) {
			t.Fatalf("the read answered %v; want the issue %s", core.SearchBM25ReadIdsForTest(&read), key)
		}
		if read, err = core.CountBM25ForTest(ctx, tx, parameters, read); err != nil {
			t.Fatalf("run the capped count: %v", err)
		}
		if _, err := database.Pool.Exec(ctx, "update issues set status = 'done' where key = $1", key); err != nil {
			t.Fatalf("change the issue's status on another connection: %v", err)
		}
		rows, err := tx.Query(ctx, core.SearchStatementsKeywordForTest(core.SearchKindsStatementsForTest((*core.SearchParametersKindsForTest(&parameters)))), core.SearchBM25StatementArgumentsForTest(core.SearchQueryArgumentsForTest(ctx, parameters), read, true)...)
		if err != nil {
			t.Fatalf("run the page statement: %v", err)
		}
		defer rows.Close()
		body, err := core.ScanSearchRowsForTest(rows, (*core.SearchParametersTextForTest(&parameters)), (*core.SearchParametersLimitForTest(&parameters)), (*core.SearchParametersOffsetForTest(&parameters)), false)
		if err != nil {
			t.Fatalf("read the page: %v", err)
		}
		return body
	}

	snapshot := apitest.CreateInteractionIssue(t, handler, "RSNAP", "sentineltoken survey", "")
	apitest.DrainSearchItems(t, ctx, database)
	tx, err := api.ServerBeginKeywordReadForTest(server, ctx, *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Limit: core.SearchDefaultLimitForTest, Viewer: apitest.EveryProjectViewer}), time.Minute)
	if err != nil {
		t.Fatalf("begin the search's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	body := answer(t, tx, snapshot.Key)
	_ = tx.Rollback(context.Background())
	if len(body.Results) != 1 || body.Results[0].ID != snapshot.Key || body.Results[0].Owner.Status != "triage" || body.Total != 1 {
		t.Fatalf("the search's transaction answered %+v, total %d; want the issue %s as triage, as the read saw it, and counted", body.Results, body.Total, snapshot.Key)
	}

	committed := apitest.CreateInteractionIssue(t, handler, "RSNAPC", "sentineltoken census", "")
	apitest.DrainSearchItems(t, ctx, database)
	control, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the control's transaction: %v", err)
	}
	defer func() { _ = control.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := control.Exec(ctx, core.SearchBM25ReadPlanSettingsForTest); err != nil {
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

func re9AddedIssues(t *testing.T, ctx context.Context, database *store.Store, reachable, mainItems []string, queryText string) []string {
	t.Helper()
	engine, err := core.ReadSearchEngineForTest(ctx, database.Pool, queryText)
	if err != nil {
		t.Fatalf("read the query: %v", err)
	}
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
		                 and `+testserver.SearchPresentMatches("s", "$2", "$3")+`)
		   and not exists (select from search_items s
		                    where s.kind || '/' || s.id = i.item
		                      and `+testserver.SearchPresentMatches("s", "$2", "$3")+`)`,
		reachable, core.SearchEngineRankedForTest(&engine), core.SearchEngineConditionsForTest(&engine), mainItems).Scan(&added); err != nil {
		t.Fatalf("read which issues of %v RE9 adds: %v", reachable, err)
	}
	return added
}

func requireWholeAnswer(t *testing.T, whole apitest.StatementAnswer) {
	t.Helper()
	if int64(len(whole.Items)) != whole.Reachable {
		t.Errorf("the whole answer holds %d rows, but its reachable says %d", len(whole.Items), whole.Reachable)
	}
	apitest.RequireNoItemTwice(t, "the whole answer", whole.Items)
}

func TestTheRankedReadsTextIsWhatPgxWritesForItsArguments(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	sent := new(storetest.SentStatements)
	connection, err := storetest.SentStore(t, storetest.Open(t), sent).Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Release()
	until := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	who, viewer := model.Actor{Kind: "user", ID: "o'hara"}, model.Viewer{Person: "o'hara@d.example", Open: true}
	engine := *core.NewSearchEngineForTest(core.SearchEngineFieldsForTest{Ranked: `'it''s' & 'a\b' & '$1'`, Conditions: `'"plain"' & 'wörd'`})
	for name, parameters := range map[string]core.SearchParametersForTest{
		"every project":              *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Who: who, Viewer: viewer}),
		"one project, filtered":      *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Project: "OPEN", Status: "todo", Author: "o'hara", Who: who, Viewer: viewer}),
		"several projects, an until": *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Projects: []string{"OPEN", `a"b\c`}, Until: &until, Who: who, Viewer: viewer}),
	} {
		for path := range core.SearchStatementsBm25ReadForTest(core.SearchParametersStatementsForTest(parameters)) {
			read, names := core.SearchParametersBm25ReadForTest(parameters, core.SearchBM25PathForTest(path))
			before := len(sent.Statements())
			rows, err := connection.Query(ctx, read, append([]any{pgx.QueryExecModeSimpleProtocol}, core.SearchBM25ReadArgumentsForTest(parameters, engine, names)...)...)
			if err == nil {
				rows.Close()
			}
			wrote := sent.Statements()[before:]
			if text := testserver.Bm25ReadText(t, read, parameters, engine, names); len(wrote) != 1 || wrote[0].SQL != text {
				t.Errorf("%s, path %d: pgx sent %d statements (%v), want this one text:\n%s\nit sent:\n%v", name, path, len(wrote), err, text, wrote)
			}
		}
	}
}

func TestASearchSendsItsRankedReadWithoutAPrepare(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	sent := new(storetest.SentStatements)
	tx, err := storetest.SentStore(t, storetest.Open(t), sent).Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	const viewer = `o''hara@d.example`
	parameters := *core.NewSearchParametersForTest(core.SearchParametersFieldsForTest{Who: model.Actor{Kind: "user", ID: "o'hara"}, Viewer: model.Viewer{Person: "o'hara@d.example", Open: true}})
	engine := *core.NewSearchEngineForTest(core.SearchEngineFieldsForTest{Ranked: `'plain'`, Conditions: `'plain'`})
	before := sent.RoundTripCount()
	_, ran, err := core.ReadBM25AsForTest(ctx, tx, parameters, engine)
	reads := 0
	for _, trip := range sent.RoundTripsSince(before) {
		for _, text := range trip.Prepared {
			if strings.Contains(text, viewer) {
				t.Errorf("the search prepared a text that no other search sends: %.200s", text)
			}
		}
		for _, statement := range trip.Statements {
			if strings.Contains(statement.SQL, viewer) {
				reads++
			}
		}
	}
	if !ran || reads != 1 {
		t.Errorf("the search sent its ranked read %d times (ran %t, %v), want once", reads, ran, err)
	}
}
