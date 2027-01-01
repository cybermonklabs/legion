//go:build testhooks

package search_test

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/searchorigin"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// The filter keeps the answerer, people and agent sessions, and leaves out every other caller,
// over one window of 24 hours of searches, each a full search and a keyword-only one: the
// answerer's; a person's at the browser; a personal token's and the shared token's with
// Bun/1.3.0, the client Bun's own fetch sends, which agents on an earlier release of the dispatch
// command send; a personal token's with the dispatch command's client (dispatchCommandUserAgent
// in packages/envoy-client/src/dispatch-cli.ts) and the shared token's with the client the command
// sends from its source; the shared token's with each plugin's own client (pi-envoy, claude-envoy
// and codex-envoy); and the shared token's with dispatch-client/1.4.0 (DISPATCH_CLIENT_USER_AGENT
// in packages/envoy-client/src/dispatch-http.ts), the search quality probe's
// dispatch-search-quality/1 and the Go and Python defaults. The day read with the filter lists the
// answerer's, the person's and the seven agent clients' searches and no other, each real_caller
// true and each with the status, the fallback reason, the time less the wait for its query
// embedding (its embed_wait step, or its embed_us where it has none) and that embedding's time its
// record holds; read without it, the day lists every search, the last four
// clients' real_caller false.
//
// The answerer's full search is a question's (goingSearch), asked by alice with Go's client, and
// its keyword-only search is runSearch's under the origin of an answer run whose question names no
// caller and was sent with Python's client: either is kept by its source alone.
// If this test fails because it is brittle, delete it.
func TestTheRealCallerFilterKeepsPeopleAgentSessionsAndTheAnswerer(t *testing.T) {
	t.Parallel()
	const question = "when is the lighthouse lit?"
	answerer := &testserver.ScriptedAnswerer{Searches: map[string][]string{question: {"lighthouse keeper"}}}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Embedder: &apitest.FakeEmbedder{}, Answerer: answerer})
	apitest.CreateInteractionIssue(t, handler, "CALLERS", "Lighthouse keeper roster", "The keeper lights the lamp at dusk.")
	testserver.AwaitBackgroundWrites(t, served)
	personal := testserver.PersonalTokenHolding(t, database)
	from := time.Now().UTC().Truncate(time.Second)

	person := func(target string) *http.Request { return apitest.SearchAs(target, "alice", "") }
	bearer := func(token string) func(string) *http.Request {
		return func(target string) *http.Request {
			request := httptest.NewRequest(http.MethodGet, target, nil)
			request.Header.Set("Authorization", "Bearer "+token)
			return request
		}
	}
	personalToken, sharedToken := bearer(personal), bearer("agent-token")
	type expected struct {
		kind, client string
		keywordsOnly bool
		kept         bool
	}
	want := map[string]expected{}
	for _, caller := range []struct {
		kind, client string
		send         func(string) *http.Request
		kept         bool
	}{
		{accesslog.KindUser, "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36", person, true},
		{accesslog.KindToken, "Bun/1.3.0", personalToken, true},
		{accesslog.KindSharedToken, "Bun/1.3.0", sharedToken, true},
		{accesslog.KindToken, "dispatch/1.4.0 (example-plugin)", personalToken, true},
		{accesslog.KindSharedToken, "dispatch/0.0.0-dev (source)", sharedToken, true},
		{accesslog.KindSharedToken, "pi-envoy/1.4.0", sharedToken, true},
		{accesslog.KindSharedToken, "claude-envoy/1.4.0", sharedToken, true},
		{accesslog.KindSharedToken, "codex-envoy/1.4.0", sharedToken, true},
		{accesslog.KindSharedToken, "dispatch-client/1.4.0", sharedToken, false},
		{accesslog.KindSharedToken, "dispatch-search-quality/1", sharedToken, false},
		{accesslog.KindSharedToken, "Go-http-client/1.1", sharedToken, false},
		{accesslog.KindSharedToken, "Python-urllib/3.12", sharedToken, false},
	} {
		for _, keywordsOnly := range []bool{false, true} {
			target := "/api/v1/search?" + url.Values{"q": {"lighthouse keeper"}}.Encode()
			if keywordsOnly {
				target += "&keywords_only=true"
			}
			request := caller.send(target)
			request.Header.Set("User-Agent", caller.client)
			id := apitest.SearchIDOf(t, caller.kind+" "+caller.client+" at "+target, apitest.ServeSearch(handler, request))
			want[id] = expected{caller.kind, caller.client, keywordsOnly, caller.kept}
		}
	}
	askAs(t, handler, "/api/v2/going-requests", "alice", "Go-http-client/1.1", map[string]any{"words": question, "project": "CALLERS"})
	asking := httptest.NewRequest(http.MethodPost, "/api/v2/going-requests", nil)
	asking.Header.Set("User-Agent", "Python-urllib/3.12")
	if _, err := api.ServerRunSearchForTest(served, core.WithHeldViewerForTest(context.Background(), apitest.EveryProjectViewer), searchorigin.ForAnswerRun(asking), *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{
		Text: "lighthouse keeper", Project: "CALLERS", Limit: searchkit.SearchDefaultLimitForTest, KeywordsOnly: true, Who: model.Actor{Kind: "user", ID: "alice"},
		Viewer: apitest.EveryProjectViewer,
	})); err != nil {
		t.Fatalf("the answerer's keyword-only search: %v", err)
	}
	api.ServerDetachedForTest(served).Wait()
	full := oneSearchRecord(t, database, "source = $1 and not keywords_only", searchorigin.AnswererSource)
	keyword := oneSearchRecord(t, database, "source = $1 and keywords_only", searchorigin.AnswererSource)
	want[full.ID] = expected{accesslog.KindUser, "Go-http-client/1.1", false, true}
	want[keyword.ID] = expected{accesslog.KindAnonymous, "Python-urllib/3.12", true, true}

	to := from.Add(search.SearchRecordsWindowMaxForTest)
	read := func(t *testing.T, realCallers bool) map[string]searchRecordAnswer {
		t.Helper()
		query := url.Values{"from": {from.Format(time.RFC3339)}, "to": {to.Format(time.RFC3339)}, "limit": {"500"}}
		if realCallers {
			query.Set("real_callers", "true")
		}
		answer := readSearchRecords(t, handler, "/api/v1/search-records?"+query.Encode(), "bob")
		items := map[string]searchRecordAnswer{}
		for _, item := range answer.Items {
			items[item.ID] = item
		}
		if answer.Total == nil || *answer.Total != len(items) {
			t.Errorf("real_callers=%t answered %d records and total %v, want the total to count them", realCallers, len(items), answer.Total)
		}
		return items
	}

	t.Run("real_callers=true", func(t *testing.T) {
		items := read(t, true)
		var kept []string
		for id, expectation := range want {
			if expectation.kept {
				kept = append(kept, id)
			}
		}
		if got := slices.Sorted(maps.Keys(items)); !slices.Equal(got, slices.Sorted(slices.Values(kept))) {
			t.Fatalf("the day with real_callers=true lists %d records, want the %d searches of the answerer, the person and the seven agent clients", len(got), len(kept))
		}
		for id, item := range items {
			expectation := want[id]
			stored := oneSearchRecord(t, database, "id = $1::uuid", id)
			lessEmbed := stored.TotalUS
			if wait := slices.IndexFunc(stored.Steps, func(step searchkit.SearchStepForTest) bool { return step.Name == searchkit.SearchStepEmbedWaitForTest }); wait >= 0 {
				lessEmbed -= stored.Steps[wait].US
			} else if stored.EmbedUS != nil {
				lessEmbed -= *stored.EmbedUS
			}
			switch {
			case item.CallerKind != expectation.kind || item.Client != expectation.client || item.KeywordsOnly != expectation.keywordsOnly:
				t.Errorf("%s is listed as %s %q, keywords_only %t; want %s %q, %t", id, item.CallerKind, item.Client, item.KeywordsOnly,
					expectation.kind, expectation.client, expectation.keywordsOnly)
			case !item.RealCaller:
				t.Errorf("%s (%s %q) is kept by real_callers=true and names real_caller false", id, item.CallerKind, item.Client)
			case item.Status != stored.Status || !apitest.SameLegionValue(item.FallbackReason, stored.FallbackReason) ||
				!apitest.SameLegionValue(item.EmbedUS, stored.EmbedUS) || item.LessEmbedUS != lessEmbed || item.TotalUS != stored.TotalUS:
				t.Errorf("%s (%s %q) is listed with status %s, fallback %v, embed_us %v, less_embed_us %d of total_us %d; its record holds %s, %v, %v, %d of %d",
					id, item.CallerKind, item.Client, item.Status, core.DerefForTest(item.FallbackReason), item.EmbedUS, item.LessEmbedUS, item.TotalUS,
					stored.Status, core.DerefForTest(stored.FallbackReason), stored.EmbedUS, lessEmbed, stored.TotalUS)
			case !expectation.keywordsOnly && (item.EmbedUS == nil || item.FallbackReason != nil):
				t.Errorf("%s (%s %q), a full search on a server with an embedder, names embed_us %v and fallback %v, want the embedding's time and none",
					id, item.CallerKind, item.Client, item.EmbedUS, core.DerefForTest(item.FallbackReason))
			case expectation.keywordsOnly && item.EmbedUS != nil:
				t.Errorf("%s (%s %q), a keyword-only search, names embed_us %d, want none", id, item.CallerKind, item.Client, *item.EmbedUS)
			}
		}
	})

	t.Run("every caller", func(t *testing.T) {
		items := read(t, false)
		if len(items) != len(want) {
			t.Fatalf("the day lists %d records, want every one of the test's %d searches", len(items), len(want))
		}
		for id, expectation := range want {
			if item, listed := items[id]; !listed || item.RealCaller != expectation.kept {
				t.Errorf("%s (%s %q, keywords_only %t) is listed %t with real_caller %t, want listed with real_caller %t",
					id, expectation.kind, expectation.client, expectation.keywordsOnly, listed, item.RealCaller, expectation.kept)
			}
		}
	})
}

type searchingAnswerer struct{}

func (searchingAnswerer) Run(ctx context.Context, request going.Request, emit func(going.Event) error) error {
	if _, err := request.Search(ctx, request.Words); err != nil {
		return err
	}
	return emit(going.End(1, 1))
}

// A private project's own daemon searches for the project and not for the person on its token, so neither
// the person nor another member who doesn't see the project reads what it searched for, and its readers do.
func TestASearchOfAPrivateProjectsDaemonIsNotShownToItsPerson(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{Answerer: searchingAnswerer{}})
	const word, daemon, another = "fennelgate", "the private project's daemon", "dave@example.com"
	answer := testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.PrivateTestProject)
	answer.Person = apitest.UnlistedPerson
	rig.Broker.Says(daemon, answer)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Fennelgate vault", nil)

	searches := map[string]string{"/api/v1/search?q=": "", "/api/v1/search/results?q=": "", "/api/v2/search-results?q=": "",
		"/api/v2/search-results?project=" + apitest.PrivateTestProject + "&q=": ""}
	for path := range searches {
		answered := rig.Send(t, daemon, http.MethodGet, path+word, nil)
		if answered.Code != http.StatusOK || !strings.Contains(answered.Body.String(), hidden) {
			t.Fatalf("the daemon searches %s: %d %s, want %s", path, answered.Code, answered.Body, hidden)
		}
		searches[path] = apitest.SearchIDOf(t, "the daemon's search at "+path, answered)
	}
	const ofAnother = "/api/v2/search-results?project=" + apitest.BrokerTestProject + "&q="
	searches[ofAnother] = apitest.SearchIDOf(t, "the daemon's search of a public project", rig.Send(t, daemon, http.MethodGet, ofAnother+word, nil))
	asked := rig.Send(t, daemon, http.MethodPost, "/api/v2/going-requests", map[string]any{"words": word})
	apitest.RequireTaken(t, "the daemon asks the command bar", asked, http.StatusCreated)
	ofThePerson := apitest.SearchIDOf(t, "the person's own search",
		apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/search-results?q="+word, nil, apitest.UnlistedPerson))
	searches["the question"] = testwait.Until(t, "the record of the question's search", func() (string, bool) {
		var ids []string
		if err := rig.Database.Pool.QueryRow(t.Context(),
			`select coalesce(array_agg(id::text), '{}') from search_records where source = $1`, searchorigin.AnswererSource).Scan(&ids); err != nil {
			t.Fatal(err)
		}
		return strings.Join(ids, " "), len(ids) == 1
	})
	api.ServerDetachedForTest(rig.Served).Wait()
	minted := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/me/agent-tokens",
		map[string]any{"name": "the person's agent", "scopes": []string{model.ScopePerson}}, apitest.UnlistedPerson)
	apitest.RequireTaken(t, "the person mints a token", minted, http.StatusCreated)
	personal := apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token

	now := time.Now().UTC()
	window := "?" + url.Values{"from": {now.Add(-time.Hour).Format(time.RFC3339Nano)}, "to": {now.Add(time.Hour).Format(time.RFC3339Nano)}}.Encode()
	for _, version := range []string{"/api/v1", "/api/v2"} {
		records := version + "/search-records" + window
		if read := readSearchRecords(t, rig.Handler, records, apitest.UnlistedPerson); !slices.Equal(searchRecordIDs(read), []string{ofThePerson}) ||
			read.Total == nil || *read.Total != 1 {
			t.Errorf("on %s the daemon's person reads %v and a total of %s, want only their own search %s and a total of 1",
				version, searchRecordIDs(read), searchRecordsTotal(read), ofThePerson)
		}
		if read := readSearchRecords(t, rig.Handler, records, another); len(read.Items) != 0 || read.Total == nil || *read.Total != 0 {
			t.Errorf("on %s another member reads %v and a total of %s, want nothing", version, searchRecordIDs(read), searchRecordsTotal(read))
		}
		for _, named := range []string{"", "&session=" + url.QueryEscape(answer.Session)} {
			read := apitest.AgentRequest(t, rig.Handler, http.MethodGet, records+named, nil, personal)
			apitest.RequireTaken(t, "the person's token reads the search records on "+version+" with "+named, read, http.StatusOK)
			for path, id := range searches {
				if strings.Contains(read.Body.String(), id) {
					t.Errorf("on %s the person's token reads the daemon's search at %s with %q", version, path, named)
				}
			}
		}
		answered := rig.Send(t, daemon, http.MethodGet, records, nil)
		apitest.RequireTaken(t, "the daemon reads the search records on "+version, answered, http.StatusOK)
		for reader, read := range map[string]searchRecordsAnswer{
			"a member of the project": readSearchRecords(t, rig.Handler, records, apitest.ListedPerson),
			daemon:                    apitest.DecodeBody[searchRecordsAnswer](t, answered),
		} {
			for path, id := range searches {
				if !slices.Contains(searchRecordIDs(read), id) {
					t.Errorf("on %s %s reads %v, without the daemon's search at %s, %s", version, reader, searchRecordIDs(read), path, id)
				}
			}
		}
	}

	hit := map[string]any{"rank": 1, "kind": "issue", "id": hidden}
	opened := rig.Send(t, daemon, http.MethodPost, "/api/v2/search-records/"+searches["/api/v2/search-results?q="]+"/opened-hits", hit)
	apitest.RequireTaken(t, "the daemon opens a hit of its own search", opened, http.StatusCreated)
}
