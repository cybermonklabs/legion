//go:build testhooks

package sight_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestANoticeIsReadWholeByWhoSeesEveryProject has the server post its notice about a role of the hidden project on a visible
// issue, and serves the routes from handlers that work in the request's role. Who sees every project reads the notice and its
// blocks, and answers it with its words.
func TestANoticeIsReadWholeByWhoSeesEveryProject(t *testing.T) {
	t.Parallel()
	f := testserver.NewSightFixture(t)
	notice, err := api.ServerBackgroundForTest(f.Rig.Served).PostSystemMessage(t.Context(), model.Actor{Kind: "system", ID: "dispatch-outbox"}, model.SystemMessage{
		ID: "6d3f4b2e-9a0c-5e1f-8b7a-2c4d6e8f0a11", IssueKey: f.Seen.Issue, Body: "Dispatch did not deliver 1 event to role `" + roleOfHidden + "`.",
	})
	if err != nil {
		t.Fatalf("post the notice: %v", err)
	}
	if _, err := f.Rig.Deps.Docs.(*docs.Service).ReconcileBlockIndex(t.Context(), docs.BlockIndexCursors{}, nil); err != nil {
		t.Fatalf("index the notice: %v", err)
	}
	handler := testserver.RoutesOnRequests(t, f.Rig.Database, f.Rig.Served,
		"GET /api/v1/messages/{id}", "GET /api/v1/messages/{id}/blocks", "POST /api/v1/issues/{key}/messages")
	read := func(reader eventReader, path string) *httptest.ResponseRecorder {
		t.Helper()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, reader.request(path))
		return response
	}

	control := personReader(t, apitest.SightControl)
	if whole := read(control, "/api/v1/messages/"+notice); whole.Code != http.StatusOK || !strings.Contains(whole.Body.String(), roleOfHidden) {
		t.Errorf("a member who sees every project reads the notice as %d %s", whole.Code, whole.Body)
	}
	blocks := read(control, "/api/v1/messages/"+notice+"/blocks")
	apitest.RequireTaken(t, "the notice's blocks", blocks, http.StatusOK)
	if held := apitest.DecodeBody[displaymodel.ItemBlocks](t, blocks); !held.Indexed || len(held.Blocks) != 1 {
		t.Errorf("a member who sees every project reads %d blocks of the notice, indexed %t, want its one", len(held.Blocks), held.Indexed)
	}
	path := "/api/v1/issues/" + f.Seen.Issue + "/messages"
	for name, input := range map[string]map[string]any{
		"control: a message that quotes nothing": {"body": "A word."},
		"the answer that quotes the notice":      {"body": "Seen.", "in_reply_to": notice, "in_reply_to_block": "b1"},
	} {
		if sent := apitest.DispatchRequest(t, handler, http.MethodPost, path, input, apitest.SightControl); sent.Code != http.StatusCreated {
			t.Errorf("%s: %d %s, want it stored", name, sent.Code, sent.Body)
		}
	}
}
