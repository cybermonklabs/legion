package api

import (
	"context"
	"net/url"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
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
	handler, _, _ := newTestServer(t, testServerOptions{store: database, identity: headerIdentity(database)})
	ctx := context.Background()

	issue := createInteractionIssue(t, handler, "SRCH", "Harbour pilot roster", "")
	answer := searchComment(t, handler, issue.Key, "alice", "The lighthouse keeper logs the tide at dawn.")
	decoys := map[string]string{
		"lighthouse": searchComment(t, handler, issue.Key, "alice", "The lighthouse glazing was replaced."),
		"keeper":     searchComment(t, handler, issue.Key, "alice", "A keeper signed for the paraffin."),
		"tide":       searchComment(t, handler, issue.Key, "alice", "Spring tide floods the slipway."),
		"dawn":       searchComment(t, handler, issue.Key, "alice", "Fog cleared well before dawn."),
	}
	RefreshEverySearchTermStats(ctx, database.Pool)

	const held = "lighthouse keeper logs the tide at dawn"
	for _, q := range []string{held, held + " zzzabsent"} {
		page := searchResponse(t, handler, url.Values{"q": {q}, "keywords_only": {"true"}}.Encode())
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
