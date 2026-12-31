//go:build testhooks

package search_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/searchcuttest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnAskHitAtACutLinksItsBlockAsTheGraphStoodThen(t *testing.T) {
	t.Parallel()
	w := searchcuttest.NewWorld(t, "ASAL", "Ask block links", "Context paragraph.")
	if written := apitest.SessionRequest(t, w.Handler, http.MethodPost, "/api/v1/artifacts/"+w.Spec+"/edits", map[string]any{
		"actor": apitest.SessionActor(),
		"ops": []map[string]string{{"op": "insert", "after": "end",
			"markdown": ":::ask{#kept urgency=\"med\" multiple=\"false\"}\nShip the astrolabe?\n:::\n"}},
	}); written.Code != http.StatusOK {
		t.Fatalf("write the ask block: status=%d body=%.400s", written.Code, written.Body.String())
	}
	testserver.SettlePendingDocuments(t, w.Database, w.Served)
	kept := apitest.BlockAskID(t, w.Handler, w.Issue, "kept")
	if ask := testserver.ReadBlockAsk(t, w.Handler, kept); ask.Question != "Ship the astrolabe?" ||
		ask.State != "open" || ask.BlockArtifact == nil || ask.BlockArtifact.ID != w.Spec {
		t.Fatalf("indexed ask = %#v", ask)
	}
	testwait.Until(t, `alice's inbox to list ask block "kept" on `+w.Spec+` (the inbox's ask blocks)`, func() ([]string, bool) {
		inbox := apitest.DispatchRequest(t, w.Handler, http.MethodGet, "/api/v1/inbox", nil, "alice")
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
			if ask.Question != "Ship the astrolabe?" || ask.State != "open" || ask.BlockArtifact == nil || ask.BlockArtifact.ID != w.Spec {
				t.Fatalf("indexed ask = %#v", ask)
			}
			return listed, true
		}
		return listed, false
	})
	blockHref := "/issues/" + w.Issue + "/spec#b-" + text.EncodeBlockID("kept")
	cut := w.Cut(t)
	thenHit := (searchcuttest.Answer{SearchResponse: w.SearchNow(t, apitest.Keywords("astrolabe"))}).Hit("ask", kept)
	if thenHit == nil || thenHit.Href != blockHref {
		t.Fatalf("the search read at the cut gives the ask %+v, want it linked to its block %s", thenHit, blockHref)
	}
	apitest.AwaitDatabasePast(t, w.Database, cut.Time())

	if resolved := apitest.SessionRequest(t, w.Handler, http.MethodPost, "/api/v1/asks/"+kept+"/resolve", map[string]any{
		"kind": "retracted", "reason": "asked elsewhere", "actor": apitest.SessionActor(),
	}); resolved.Code != http.StatusOK {
		t.Fatalf("retract the ask: status=%d body=%s", resolved.Code, resolved.Body.String())
	}
	if deleted := apitest.DispatchRequest(t, w.Handler, http.MethodPost, "/api/v1/artifacts/"+w.Spec+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "delete", "block": "kept"}},
	}, "alice"); deleted.Code != http.StatusOK {
		t.Fatalf("delete the ask's block: status=%d body=%s", deleted.Code, deleted.Body.String())
	}
	testserver.SettlePendingDocuments(t, w.Database, w.Served)
	if now := (searchcuttest.Answer{SearchResponse: w.SearchNow(t, apitest.Keywords("astrolabe"))}).Hit("ask", kept); now == nil || now.Href == blockHref {
		t.Fatalf("the present search gives the ask %+v, want it linked to the ask, its block no node now", now)
	}
	w.Fill(t, cut)

	at := w.SearchAt(t, apitest.Keywords("astrolabe"), cut)
	index := slices.IndexFunc(at.Results, func(result displaymodel.SearchResult) bool { return result.Kind == "ask" && result.ID == kept })
	if index < 0 {
		t.Fatalf("the search at the cut misses the ask: %+v", at.Results)
	}
	results, _ := at.Raw["results"].([]any)
	href, given := results[index].(map[string]any)["href"]
	switch {
	case given && href != blockHref:
		t.Errorf("the ask's href at the cut is %v, want %s, the link the search at the cut gave, or no href", href, blockHref)
	case !given && !slices.Contains(at.Absent, "/results/*/href"):
		t.Errorf("the ask's href at the cut is left out, and the answer names %v absent, not /results/*/href", at.Absent)
	}
}
