//go:build testhooks

package search_test

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func keywordSearchOn(t *testing.T, handler http.Handler, ctx context.Context, q string) displaymodel.SearchResponse {
	t.Helper()
	target := "/api/v1/search/results?" + url.Values{"q": {q}, "keywords_only": {"true"}}.Encode()
	response := apitest.ServeSearch(handler, apitest.SearchAs(target, "alice", "").WithContext(ctx))
	if response.Code != http.StatusOK {
		t.Fatalf("alice searches %s: %d %s", target, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[displaymodel.SearchResponse](t, response)
}

// TestTheChecksOfNamedKeysAndNumbersRunInTheOwnerStep: a search that names two issues beside a phrase answers the
// issue whose words hold the phrase and not the other, and a search for a run id answers the comment that holds it,
// on the owner's pool and on the request pool alike. The check of which named issues meet the phrase and the check of
// which candidates hold the number run as the tables' owner: the request role sends neither statement. It sends the
// read of the number's sources, the control that the watch sees the statements of these searches.
func TestTheChecksOfNamedKeysAndNumbersRunInTheOwnerStep(t *testing.T) {
	t.Parallel()
	const phrase = "lantern quorum"
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{SearchItemsWorkerRuns: true})
	meets := apitest.CreateInteractionIssue(t, handler, "ROWNER", "Lantern quorum survey", "").Key
	misses := apitest.CreateIssue(t, handler, map[string]string{"project": "ROWNER", "title": "Harbour rota"}, "alice").Key
	literal := apitest.SearchComment(t, handler, misses, "alice", "Run "+searchedRunID+" passed.")
	testserver.SeedMember(t, database, deps, "alice", "full", "")
	apitest.DrainSearchItems(t, t.Context(), database)

	requests := testserver.RoutesOnRequests(t, database, served, "GET /api/v1/search/results")
	judged, statements := storetest.WithOwnRequestStatements(t.Context())
	named := meets + " " + misses + ` "` + phrase + `"`
	for _, pool := range []struct {
		name string
		on   http.Handler
	}{{"the owner's pool", handler}, {"the request pool", requests}} {
		answer := keywordSearchOn(t, pool.on, judged, named)
		if apitest.SearchResultOf(answer, "issue", meets) == nil || apitest.SearchResultOf(answer, "issue", misses) != nil {
			t.Errorf("on %s, q=%s answered %+v; want %s, whose words hold the phrase, and not %s", pool.name, named, answer.Results, meets, misses)
		}
		if answer := keywordSearchOn(t, pool.on, judged, searchedRunID); !answerHoldsHit(answer, "comment", literal) {
			t.Errorf("on %s, q=%s answered %+v; want the comment %s, which holds the number", pool.name, searchedRunID, answer.Results, literal)
		}
	}

	texts := statements.Texts()
	if !slices.Contains(texts, searchkit.SearchExactNumberSourcesSQLForTest()) {
		t.Fatalf("the request role sent no read of the number's sources among %d statements; the watch does not see these searches", len(texts))
	}
	for check, statement := range map[string]string{
		"which named issues meet the phrase": searchkit.SearchNamedMeetingSQLForTest,
		"which candidates hold the number":   searchkit.SearchExactNumberMeetingSQLForTest,
	} {
		if slices.Contains(texts, statement) {
			t.Errorf("the check of %s ran as %s; want it to run as the tables' owner", check, store.RequestRole)
		}
	}
}
