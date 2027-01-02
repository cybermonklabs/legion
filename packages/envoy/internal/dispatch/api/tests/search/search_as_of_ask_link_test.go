//go:build testhooks

package search_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnAskHitAtACutLinksItsBlockAsTheGraphStoodThen(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "ASAL", "Ask block links", "Context paragraph.")
	if written := apitest.SessionRequest(t, w.handler, http.MethodPost, "/api/v2/artifacts/"+w.spec+"/edits", map[string]any{
		"actor": apitest.SessionActor(),
		"ops": []map[string]string{{"op": "insert", "after": "end",
			"markdown": ":::ask{#kept urgency=\"med\" multiple=\"false\"}\nShip the astrolabe?\n:::\n"}},
	}); written.Code != http.StatusOK {
		t.Fatalf("write the ask block: status=%d body=%.400s", written.Code, written.Body.String())
	}
	testserver.SettlePendingDocuments(t, w.database, w.served)
	kept := apitest.BlockAskID(t, w.handler, w.issue, "kept")
	if ask := testserver.ReadBlockAsk(t, w.handler, kept); ask.Question != "Ship the astrolabe?" ||
		ask.State != "open" || ask.BlockArtifact == nil || ask.BlockArtifact.ID != w.spec {
		t.Fatalf("indexed ask = %#v", ask)
	}
	testwait.Until(t, `alice's inbox to list ask block "kept" on `+w.spec+` (the inbox's ask blocks)`, func() ([]string, bool) {
		inbox := apitest.DispatchRequest(t, w.handler, http.MethodGet, "/api/v1/inbox", nil, "alice")
		if inbox.Code != http.StatusOK {
			t.Fatalf("read alice's inbox: status=%d body=%s", inbox.Code, inbox.Body.String())
		}
		var listed []string
		for _, ask := range apitest.DecodeBody[[]model.Ask](t, inbox) {
			if ask.BlockID == nil {
				continue
			}
			listed = append(listed, *ask.BlockID)
			if *ask.BlockID != "kept" {
				continue
			}
			if ask.Question != "Ship the astrolabe?" || ask.State != "open" || ask.BlockArtifact == nil || ask.BlockArtifact.ID != w.spec {
				t.Fatalf("indexed ask = %#v", ask)
			}
			return listed, true
		}
		return listed, false
	})
	blockHref := "/issues/" + w.issue + "/spec#b-" + text.EncodeBlockID("kept")
	cut := w.Cut(t)
	thenHit := (searchAnswer{SearchResponse: w.searchNow(t, apitest.Keywords("astrolabe"))}).hit("ask", kept)
	if thenHit == nil || thenHit.Href != blockHref {
		t.Fatalf("the search read at the cut gives the ask %+v, want it linked to its block %s", thenHit, blockHref)
	}
	apitest.AwaitDatabasePast(t, w.database, cut.Time())

	if resolved := apitest.SessionRequest(t, w.handler, http.MethodPost, "/api/v1/asks/"+kept+"/resolve", map[string]any{
		"kind": "retracted", "reason": "asked elsewhere", "actor": apitest.SessionActor(),
	}); resolved.Code != http.StatusOK {
		t.Fatalf("retract the ask: status=%d body=%s", resolved.Code, resolved.Body.String())
	}
	if deleted := apitest.DispatchRequest(t, w.handler, http.MethodPost, "/api/v2/artifacts/"+w.spec+"/edits", map[string]any{
		"ops":          []map[string]string{{"op": "delete", "block": "kept"}},
		"precondition": apitest.UploadBase(t, w.handler, w.spec),
	}, "alice"); deleted.Code != http.StatusOK {
		t.Fatalf("delete the ask's block: status=%d body=%s", deleted.Code, deleted.Body.String())
	}
	testserver.SettlePendingDocuments(t, w.database, w.served)
	if now := (searchAnswer{SearchResponse: w.searchNow(t, apitest.Keywords("astrolabe"))}).hit("ask", kept); now == nil || now.Href == blockHref {
		t.Fatalf("the present search gives the ask %+v, want it linked to the ask, its block no node now", now)
	}
	w.Fill(t, cut)

	at := w.searchAt(t, apitest.Keywords("astrolabe"), cut)
	index := slices.IndexFunc(at.Results, func(result displaymodel.SearchResult) bool { return result.Kind == "ask" && result.ID == kept })
	if index < 0 {
		t.Fatalf("the search at the cut misses the ask: %+v", at.Results)
	}
	results, _ := at.raw["results"].([]any)
	href, given := results[index].(map[string]any)["href"]
	switch {
	case given && href != blockHref:
		t.Errorf("the ask's href at the cut is %v, want %s, the link the search at the cut gave, or no href", href, blockHref)
	case !given && !slices.Contains(at.absent, "/results/*/href"):
		t.Errorf("the ask's href at the cut is left out, and the answer names %v absent, not /results/*/href", at.absent)
	}

	target := testserver.WithAsOf(t, searchListPath+"?"+apitest.Keywords("astrolabe").Encode(), cut)
	response := apitest.DispatchRequest(t, w.handler, http.MethodGet, target, nil, "alice")
	var page struct {
		Items []any `json:"items"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil || !reflect.DeepEqual(page.Items, results) {
		t.Errorf("GET %s: status=%d, and answers\n%v (%v)\nwhere /api/v1/search/results answers\n%v", target, response.Code, page.Items, err, results)
	}
	if absent := apitest.AbsentPointers(response.Header().Get(contracts.DispatchAsOfAbsentHeader)); !slices.Equal(absent, []string{"/items/*/href"}) {
		t.Errorf("GET %s names %v as left out, want the ask's /items/*/href", target, absent)
	}
}
