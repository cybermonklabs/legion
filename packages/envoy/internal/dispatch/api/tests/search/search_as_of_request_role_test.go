//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const searchAtCutRoleWord = "zqpastrole"

func searchAtCutAnswer(t *testing.T, handler http.Handler, ctx context.Context, cut asof.Cut, login string) map[string]json.RawMessage {
	t.Helper()
	target := testserver.WithAsOf(t, "/api/v1/search/results?"+url.Values{"q": {searchAtCutRoleWord}, "keywords_only": {"true"}}.Encode(), cut)
	response := apitest.ServeSearch(handler, apitest.SearchAs(target, login, "").WithContext(ctx))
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

// TestASearchAtAPastTimeKeepsItsIndexesUnderTheRequestRole: alice comments the word on an issue of SEEN and on one of
// HIDDEN before a cut, and once more on SEEN after it. A keyword search at the cut answers the same on the owner's pool
// and on the request pool, for alice and for bob, with every project public and with HIDDEN private to alice: the two
// comments before the cut, and for bob once HIDDEN is private the comment of SEEN alone. On the request pool the search
// finds the words of the keyword versions through dispatch_text_version_search_keys, and on PostgreSQL 18.7 and later
// the request role then keeps every index of search_text_versions, document_search and artifact_versions that the owner
// uses in the search's statements. An older server keeps the indexes of leaky conditions too, so the test logs that the
// index check is not applicable there.
func TestASearchAtAPastTimeKeepsItsIndexesUnderTheRequestRole(t *testing.T) {
	t.Parallel()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{searchAtCutRoleWord: apitest.QueryVector()}}
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Embedder: embedder})
	database.TextVersionsReachMargin = apitest.AsOfReachMargin
	seenIssue := apitest.CreateInteractionIssue(t, handler, "SEEN", "Seen work", "").Key
	hiddenIssue := apitest.CreateInteractionIssue(t, handler, "HIDDEN", "Hidden work", "").Key
	for _, person := range []string{"alice", "bob"} {
		testserver.SeedMember(t, database, deps, person, "full", "")
	}
	comment := func(issue, body string) string {
		t.Helper()
		return apitest.DecodeBody[model.Comment](t, apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
			map[string]any{"body": body}, "alice")).ID
	}
	seenComment := comment(seenIssue, "The "+searchAtCutRoleWord+" plan holds")
	hiddenComment := comment(hiddenIssue, "The "+searchAtCutRoleWord+" "+searchAtCutRoleWord+" plan is hidden")
	testserver.AwaitBackgroundWrites(t, served)
	testserver.SafeHorizon(t, served)
	cut := apitest.DatabaseCut(t, database)
	laterComment := comment(seenIssue, "A later "+searchAtCutRoleWord+" note")
	testserver.AwaitBackgroundWrites(t, served)
	testserver.SafeHorizon(t, served)
	apitest.FillTextVersionsPast(t, database, cut)

	public := map[string]map[string]json.RawMessage{}
	for _, login := range []string{"alice", "bob"} {
		public[login] = searchAtCutAnswer(t, handler, t.Context(), cut, login)
		found := originHitIDs(t, public[login])
		if !slices.Contains(found, seenComment) || !slices.Contains(found, hiddenComment) || slices.Contains(found, laterComment) {
			t.Fatalf("every project public, the policies off: %s finds %v at the cut, want the comments %s and %s and not %s, written after it",
				login, found, seenComment, hiddenComment, laterComment)
		}
	}

	roles := &atomic.Pointer[storetest.RequestRoles]{}
	roles.Store(&storetest.RequestRoles{})
	requests := testserver.WatchedRoutesOnRequests(t, database, served, roles, "GET /api/v1/search/results")
	requireRole := func(when string) {
		t.Helper()
		roles.Swap(&storetest.RequestRoles{}).Require(t, when, store.RequestRole)
	}
	judged, statements := storetest.WithOwnRequestStatements(t.Context())
	pools := []struct {
		name string
		on   http.Handler
	}{{"the owner's pool", handler}, {"the request pool", requests}}
	for _, pool := range pools {
		for _, login := range []string{"alice", "bob"} {
			if got, want := encodedJSON(t, searchAtCutAnswer(t, pool.on, judged, cut, login)), encodedJSON(t, public[login]); got != want {
				t.Errorf("every project public, on %s: %s's search at the cut answers %s, want %s", pool.name, login, got, want)
			}
		}
	}
	requireRole("every project public")

	testserver.MakeProjectPrivate(t, database, deps, "HIDDEN")
	private := map[string]string{}
	for _, pool := range pools {
		for _, login := range []string{"alice", "bob"} {
			answer := searchAtCutAnswer(t, pool.on, judged, cut, login)
			found := originHitIDs(t, answer)
			switch login {
			case "alice":
				if got, want := encodedJSON(t, answer), encodedJSON(t, public["alice"]); got != want {
					t.Errorf("HIDDEN private, on %s: alice, who sees every project, answers %s at the cut, want what she answered while every project was public, %s",
						pool.name, got, want)
				}
			case "bob":
				if !slices.Contains(found, seenComment) || slices.Contains(found, hiddenComment) {
					t.Errorf("HIDDEN private, on %s: bob finds %v at the cut, want the comment %s of SEEN and not the comment %s of HIDDEN",
						pool.name, found, seenComment, hiddenComment)
				}
			}
			if earlier, ok := private[login]; ok && earlier != encodedJSON(t, answer) {
				t.Errorf("HIDDEN private: %s's search at the cut answers %s on %s and %s on the owner's pool, want one answer",
					login, encodedJSON(t, answer), pool.name, earlier)
			}
			private[login] = encodedJSON(t, answer)
		}
	}
	requireRole("HIDDEN private")

	texts := statements.Texts()
	if !slices.ContainsFunc(texts, func(text string) bool { return strings.Contains(text, "public.dispatch_text_version_search_keys(") }) {
		t.Errorf("the searches at the cut sent no statement as %s that finds the words through dispatch_text_version_search_keys: %d statements",
			store.RequestRole, len(texts))
	}
	server, loses := storetest.ServerLosesLeakyIndexConditions(t, database.Pool)
	if !loses {
		t.Logf("the index check of the searches at the cut is not applicable here: PostgreSQL %s keeps the index conditions that leaky forms lose on PostgreSQL 18.7 and later", server)
		return
	}
	watched := []string{"search_text_versions", "document_search", "artifact_versions"}
	for _, fault := range statements.LostIndexes(t) {
		t.Logf("index fault in a search at the cut: %s", fault)
		if !strings.Contains(fault.SQL, "text_versions as not materialized") || !slices.Contains(watched, fault.Table) || fault.Check || fault.Refused != nil {
			continue
		}
		t.Errorf("a search at the cut as %s loses an index of %s (PostgreSQL %s): %s", store.RequestRole, fault.Table, server, fault)
	}
}
