//go:build testhooks

package search_test

import (
	"context"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func searchRowsOf(body displaymodel.SearchResponse) []string {
	rows := make([]string, 0, len(body.Results))
	for _, result := range body.Results {
		rows = append(rows, result.Kind+" "+result.ID)
	}
	return rows
}

func searchStatementsSince(recorder *storetest.StatementRecorder, mark int) []string {
	return recorder.Statements()[mark:]
}

func searchPlaceOf(body displaymodel.SearchResponse, kind, id string) int {
	for place, result := range body.Results {
		if result.Kind == kind && result.ID == id {
			return place
		}
	}
	return -1
}

func TestSearchRanksTheItemHoldingEveryWordAboveItemsHoldingSome(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database, Identity: apitest.HeaderIdentity(database)})
	ctx := context.Background()

	issue := apitest.CreateInteractionIssue(t, handler, "SRCH", "Harbour pilot roster", "")
	answer := apitest.SearchComment(t, handler, issue.Key, "alice", "The lighthouse keeper logs the tide at dawn.")
	decoys := map[string]string{
		"lighthouse": apitest.SearchComment(t, handler, issue.Key, "alice", "The lighthouse glazing was replaced."),
		"keeper":     apitest.SearchComment(t, handler, issue.Key, "alice", "A keeper signed for the paraffin."),
		"tide":       apitest.SearchComment(t, handler, issue.Key, "alice", "Spring tide floods the slipway."),
		"dawn":       apitest.SearchComment(t, handler, issue.Key, "alice", "Fog cleared well before dawn."),
	}
	api.RefreshEverySearchTermStats(ctx, database.Pool)

	const held = "lighthouse keeper logs the tide at dawn"
	for _, q := range []string{held, held + " zzzabsent"} {
		page := apitest.SearchResponse(t, handler, url.Values{"q": {q}, "keywords_only": {"true"}}.Encode())
		lead := searchPlaceOf(page, "comment", answer)
		if lead < 0 {
			t.Fatalf("q=%q: results = %v, want the comment %s, which holds every word but one the query adds", q, searchRowsOf(page), answer)
		}
		for word, decoy := range decoys {
			place := searchPlaceOf(page, "comment", decoy)
			if place < 0 {
				t.Fatalf("q=%q: results = %v, want the comment %s, which holds %q, on the page: any word of the query may match",
					q, searchRowsOf(page), decoy, word)
			}
			if place < lead {
				t.Fatalf("q=%q: the comment %s, which holds %q alone, stands at %d, above the comment %s at %d that holds every word. results = %v",
					q, decoy, word, place, answer, lead, searchRowsOf(page))
			}
		}
	}
}
