//go:build testhooks

package asks_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/facts"
)

func secondDocument(t *testing.T, handler http.Handler, issueKey string) (string, string) {
	t.Helper()
	upload := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/artifacts", map[string]any{
		"content": "Block document.\n", "name": "blocks.md",
	}, "alice")
	if upload.Code != http.StatusCreated {
		t.Fatalf("create the block document: status=%d body=%s", upload.Code, upload.Body.String())
	}
	artifact := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, upload).Artifact
	return artifact.ID, artifact.Slug
}

func storeAnchorArtifactID(t *testing.T, database *store.Store, askID, blockDocument, rawJSON string) {
	t.Helper()
	facts.ExecItems(t, database.Pool, `
		update asks
		set anchor = jsonb_set(anchor, '{artifact_id}', $3::jsonb), block_artifact_id = $2
		where id = $1
	`, askID, blockDocument, rawJSON)
}

func anchorDocument(t *testing.T, database *store.Store, artifactID string) model.AskAnchorArtifact {
	t.Helper()
	var document model.AskAnchorArtifact
	if err := database.Pool.QueryRow(context.Background(), `
		select project_key, slug, name, is_primary from artifacts where id = $1
	`, artifactID).Scan(&document.Project, &document.Slug, &document.Name, &document.Primary); err != nil {
		t.Fatalf("read document %q: %v", artifactID, err)
	}
	return document
}

func issueAsks(t *testing.T, handler http.Handler, issueKey string) map[string]model.Ask {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issueKey+"/asks?limit=200", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list the issue's asks: status=%d body=%s", response.Code, response.Body.String())
	}
	asks := map[string]model.Ask{}
	for _, ask := range apitest.DecodeBody[core.PageForTest[model.Ask]](t, response).Items {
		asks[ask.ID] = ask
	}
	return asks
}

func singleAsk(t *testing.T, handler http.Handler, askID string) model.Ask {
	t.Helper()
	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/asks/"+askID, nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read ask %s: status=%d body=%s", askID, read.Code, read.Body.String())
	}
	return apitest.DecodeBody[model.Ask](t, read)
}

func openedAskAnchors(t *testing.T, handler http.Handler, issueKey string) map[string]*model.AskAnchorArtifact {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issueKey+"/events", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the issue's events: status=%d body=%s", response.Code, response.Body.String())
	}
	type askEvent struct {
		Type    string `json:"type"`
		Payload struct {
			ID             string                   `json:"id"`
			AnchorArtifact *model.AskAnchorArtifact `json:"anchor_artifact"`
		} `json:"payload"`
	}
	opened := map[string]*model.AskAnchorArtifact{}
	for _, event := range apitest.DecodeBody[[]askEvent](t, response) {
		if event.Type == "ask.opened" {
			opened[event.Payload.ID] = event.Payload.AnchorArtifact
		}
	}
	return opened
}
