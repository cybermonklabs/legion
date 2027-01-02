//go:build testhooks

package app_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/dispatchops/routeindex"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheIndexAndTheDocumentAreReadWithTheirOwnTypes calls the two reads on a composed server, each
// with the input and the output that its operation declares.
func TestTheIndexAndTheDocumentAreReadWithTheirOwnTypes(t *testing.T) {
	t.Parallel()
	client, address := calledAs(t, "alice", apptest.New(t, apptest.WithDatabase(storetest.Open(t))).Mux)
	whole, err := apptest.Call(t.Context(), routeindex.List, client, address, routeindex.ListInput{})
	if err != nil || whole.Status != http.StatusOK {
		t.Fatalf("the index answered %d, %v, want 200", whole.Status, err)
	}
	index := whole.Output.Body
	if index.Docs != routeindex.Docs || index.Total == 0 || len(index.Items) != index.Total || index.Limit != index.Total {
		t.Errorf("the index answers %d routes of %d at the limit %d and the guide %q, want each route on one page", len(index.Items), index.Total, index.Limit, index.Docs)
	}
	page, err := apptest.Call(t.Context(), routeindex.List, client, address, routeindex.ListInput{Limit: 2, Offset: 1})
	if err != nil || len(page.Output.Body.Items) != 2 || page.Output.Body.Items[0].Path != index.Items[1].Path || page.Output.Body.Total != index.Total {
		t.Errorf("the index at the limit 2 and the offset 1 answers %+v, %v, want the second route and the third", page.Output.Body, err)
	}
	document, err := apptest.Call(t.Context(), routeindex.Document, client, address, struct{}{})
	if err != nil || document.Status != http.StatusOK || !json.Valid(document.Output.Body) || document.Header.Get("ETag") == "" {
		t.Errorf("the document answers %d with the tag %q, %v, want 200, a JSON body and a tag", document.Status, document.Header.Get("ETag"), err)
	}
}
