//go:build testhooks

package documents_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestLostEditOnlyNamesVisibleParticipantsToLimitedEditors(t *testing.T) {
	t.Parallel()
	f := testserver.NewNamedPersonFixture(t)
	created := f.Send(t, http.MethodPost, "/api/v2/issues/"+f.Issue+"/artifacts",
		map[string]string{"name": "draft.md", "content": "# Draft"}, apitest.AccessOwner)
	apitest.NamedPersonStatus(t, "create readable draft", created, http.StatusCreated)
	id := apitest.DecodeBody[documents.ArtifactUploadResponseForTest](t, created).Artifact.ID
	silent := apitest.NamedPersonSilent
	refusal := &docs.ErrEditLost{ArtifactID: id, Ops: []int{0}, Participants: []model.Actor{
		{Kind: "user", ID: apitest.NamedPersonAuthor},
		{Kind: "user", ID: apitest.NamedPersonSilent},
		{Kind: "session", ID: "silent-session", Owner: &silent},
	}}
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
		api.ServerWriteHandlerErrorForTest((api.NewServerForTest(core.ServerFieldsForTest{Deps: f.Deps})), response, r, refusal)
		apitest.NamedPersonStatus(t, "concurrent edit refusal", response, http.StatusConflict)
		body := apitest.DecodeBody[core.EditLostErrorForTest](t, response)
		if len(body.Participants) != row.count || !strings.Contains(body.Error, apitest.NamedPersonAuthor) ||
			strings.Contains(body.Error, apitest.NamedPersonSilent) != row.viewer.Open ||
			strings.Contains(body.Error, "silent-session") != row.viewer.Open {
			t.Errorf("participants as %s: %s", row.viewer.Person, response.Body.String())
		}
	}
	if len(refusal.Participants) != 3 {
		t.Fatal("the limited response mutated the shared error")
	}
}
