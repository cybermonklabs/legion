//go:build testhooks

package documents_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestLostEditOnlyNamesVisibleParticipantsToLimitedEditors(t *testing.T) {
	t.Parallel()
	f := testserver.NewNamedPersonFixture(t)
	created := f.Send(t, http.MethodPost, "/api/v2/issues/"+f.Issue+"/artifacts",
		map[string]string{"name": "draft.md", "content": "# Draft"}, apitest.AccessOwner)
	apitest.NamedPersonStatus(t, "create readable draft", created, http.StatusCreated)
	id := apitest.DecodeBody[core.ArtifactUploadResponseForTest](t, created).Artifact.ID
	silent := apitest.NamedPersonSilent
	refusal := &docs.ErrEditLost{ArtifactID: id, Ops: []int{0}, Participants: []model.Actor{
		{Kind: "user", ID: apitest.NamedPersonAuthor},
		{Kind: "user", ID: apitest.NamedPersonSilent},
		{Kind: "session", ID: "silent-session", Owner: &silent},
	}}
	route := testserver.TableRoute(t, "POST /api/v2/artifacts/{id}/edits")
	mount := core.NewMountForTest(core.MountFieldsForTest{Version: core.ApiV2ForTest, Route: &route})
	for _, row := range []struct {
		viewer model.Viewer
		count  int
	}{
		{model.Viewer{Person: apitest.AccessOwner, Open: true, Sees: []string{apitest.NamedPersonProject}}, 3},
		{model.Viewer{Person: apitest.AccessRestricted, Restricted: true, Sees: []string{apitest.NamedPersonProject}}, 1},
	} {
		r := httptest.NewRequest(http.MethodPost, "/api/v2/artifacts/"+id+"/edits", nil)
		r = r.WithContext(core.WithHeldViewerForTest(t.Context(), row.viewer))
		response := httptest.NewRecorder()
		api.WithMountForTest(mount, func(w http.ResponseWriter, r *http.Request) {
			api.ServerWriteHandlerErrorForTest((api.NewServerForTest(core.ServerFieldsForTest{Deps: f.Deps})), w, r, refusal)
		})(response, r)
		apitest.NamedPersonStatus(t, "concurrent edit refusal", response, http.StatusConflict)
		body := apitest.DecodeBody[struct {
			core.EditLostErrorForTest
			Detail string `json:"detail"`
		}](t, response)
		if len(body.Participants) != row.count || body.Detail != body.Error || !strings.Contains(body.Error, apitest.NamedPersonAuthor) ||
			strings.Contains(body.Error, apitest.NamedPersonSilent) != row.viewer.Open ||
			strings.Contains(body.Error, "silent-session") != row.viewer.Open {
			t.Errorf("participants as %s: %s", row.viewer.Person, response.Body.String())
		}
	}
	if len(refusal.Participants) != 3 {
		t.Fatal("the limited response mutated the shared error")
	}
}
