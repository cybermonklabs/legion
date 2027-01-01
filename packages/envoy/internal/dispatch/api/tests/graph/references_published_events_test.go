//go:build testhooks

package graph_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestOwnerEventListingsLeaveOutReferencesPublished(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Ownerless publication", "A spec")
	document := apitest.UploadDocument(t, handler, "/api/v1/projects/TEST", "publication.md", "A document.").Artifact
	var published int64
	if err := database.Pool.QueryRow(t.Context(), `
		insert into events (seq, type, actor, payload, notify)
		values (0, 'references.published', '{"kind":"system","id":"block-index"}',
		        jsonb_build_object('artifact_id', $1::text, 'version', 1, 'version_event_id', null), false)
		returning id
	`, document.ID).Scan(&published); err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"v1", "v2"} {
		for _, owner := range []string{"issues/" + issue.Key, "artifacts/" + document.ID} {
			path := "/api/" + version + "/" + owner + "/events"
			response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("%s: %d %s", path, response.Code, response.Body.String())
			}
			var listed []model.Event
			if version == "v1" {
				listed = apitest.DecodeBody[[]model.Event](t, response)
			} else {
				listed = apitest.DecodeBody[struct {
					Items []model.Event `json:"items"`
				}](t, response).Items
			}
			if len(listed) == 0 {
				t.Fatalf("%s listed no owner events; the exclusion has no control", path)
			}
			for _, event := range listed {
				if event.ID == published || event.Type == "references.published" {
					t.Fatalf("%s listed ownerless publication %+v", path, event)
				}
			}
		}
	}
}
