package api

import (
	"context"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

func searchStatementCount(statements []string, sql string) int {
	count := 0
	for _, statement := range statements {
		if statement == sql {
			count++
		}
	}
	return count
}

func searchPlaceOf(body displaymodel.SearchResponse, kind, id string) int {
	for place, result := range body.Results {
		if result.Kind == kind && result.ID == id {
			return place
		}
	}
	return -1
}

// A search of the present ranks its keyword half by BM25: any word of the
// query may match, and an item that holds every word ranks above items that hold some of them.
// So the page holds each decoy, which holds one of the query's words, below the comment holding
// all of them, and it still does when the query adds a word no item holds, in one statement each
// time: no second search over fewer words. A build that ANDs the words answers the first query
// with the comment alone and the second with nothing; one that broadens runs a second statement;
// one that weighs a match by nothing but its kind or its time can put a decoy first.
func TestSearchRanksTheItemHoldingEveryWordAboveItemsHoldingSome(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	recorder := &storetest.StatementRecorder{}
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, recorder, nil)}
	handler, _, _ := newTestServer(t, testServerOptions{store: traced, identity: headerIdentity(database)})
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
	keyword := searchKinds(0).statements().keyword

	const held = "lighthouse keeper logs the tide at dawn"
	for _, q := range []string{held, held + " zzzabsent"} {
		mark := len(recorder.Statements())
		page := searchResponse(t, handler, url.Values{"q": {q}, "keywords_only": {"true"}}.Encode())
		statements := searchStatementsSince(recorder, mark)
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
		if searched := searchStatementCount(statements, keyword); searched != 1 {
			t.Fatalf("q=%q ran the keyword statement %d times of the %d statements the request made, want once", q, searched, len(statements))
		}
	}
}
