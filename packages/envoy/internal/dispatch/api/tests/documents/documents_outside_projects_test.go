//go:build testhooks

package documents_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestADocumentOutsideTheCallersProjectsAnswersAsNone(t *testing.T) {
	t.Parallel()
	f := testserver.NewAccessFixture(t, testserver.TestServerOptions{})
	issue := f.Project(t, "HUSH")
	f.MakePrivate(t, "HUSH")
	var document string
	if err := f.Database.Pool.QueryRow(t.Context(), `select id::text from artifacts where issue_key = $1 and is_primary`, issue).Scan(&document); err != nil {
		t.Fatalf("read the document of %s: %v", issue, err)
	}
	const none = "00000000-0000-4000-8000-00000000c0de"
	for _, request := range []struct {
		status       int
		method, rest string
		body         any
	}{
		{http.StatusNotFound, http.MethodGet, "/spec-form", nil},
		{http.StatusNotFound, http.MethodGet, "/spec-form?version=1", nil},
		{http.StatusNotFound, http.MethodGet, "/spec-form?version=one", nil},
		{http.StatusNotFound, http.MethodGet, "/spec-form?version=0", nil},
		{http.StatusNotFound, http.MethodGet, "/spec-form?number=1", nil},
		{http.StatusBadRequest, http.MethodGet, "/spec-form?session=%FF", nil},
		{http.StatusBadRequest, http.MethodGet, "/spec-form?version=%00", nil},
		{http.StatusNotFound, http.MethodPatch, "", map[string]any{"name": "Renamed notes"}},
		{http.StatusNotFound, http.MethodPatch, "", map[string]any{"name": 1}},
		{http.StatusNotFound, http.MethodPatch, "?number=1", map[string]any{"name": "Renamed notes"}},
		{http.StatusNotFound, http.MethodPatch, "?session=%00;bad", map[string]any{"name": "Renamed notes"}},
		{http.StatusBadRequest, http.MethodPatch, "?session=%FF", map[string]any{"name": "Renamed notes"}},
		{http.StatusBadRequest, http.MethodPatch, "?session=%00", map[string]any{"name": "Renamed notes"}},
		{http.StatusNotFound, http.MethodDelete, "", nil},
		{http.StatusNotFound, http.MethodDelete, "", map[string]any{"actor": 1}},
		{http.StatusNotFound, http.MethodDelete, "?number=1", nil},
		{http.StatusNotFound, http.MethodDelete, "?session=%00;bad", nil},
		{http.StatusBadRequest, http.MethodDelete, "?session=%FF", nil},
		{http.StatusBadRequest, http.MethodDelete, "?session=%00", nil},
		{http.StatusNotFound, http.MethodGet, "/changes?version_from=1&version_to=2", nil},
		{http.StatusNotFound, http.MethodGet, "/changes?version_from=x&version_to=2", nil},
		{http.StatusNotFound, http.MethodGet, "/changes?version_from=1", nil},
		{http.StatusNotFound, http.MethodGet, "/changes?number=1", nil},
		{http.StatusBadRequest, http.MethodGet, "/changes?session=%FF", nil},
		{http.StatusBadRequest, http.MethodGet, "/changes?version_from=%00&version_to=2", nil},
		{http.StatusNotFound, http.MethodGet, "/blocks/nothing", nil},
		{http.StatusNotFound, http.MethodGet, "/blocks/cd34ab12", nil},
		{http.StatusNotFound, http.MethodGet, "/blocks/nothing?number=1", nil},
		{http.StatusNotFound, http.MethodGet, "/blocks/nothing?%zz", nil},
		{http.StatusBadRequest, http.MethodGet, "/blocks/nothing?session=%FF", nil},
		{http.StatusBadRequest, http.MethodGet, "/blocks/nothing?session=%00", nil},
		{http.StatusNotFound, http.MethodPost, "/rebuilds", map[string]any{}},
		{http.StatusNotFound, http.MethodPost, "/rebuilds", map[string]any{"markdown": "Rebuilt.\n"}},
		{http.StatusNotFound, http.MethodPost, "/rebuilds", map[string]any{"markdown": 1}},
		{http.StatusNotFound, http.MethodPost, "/rebuilds?number=1", map[string]any{}},
	} {
		send := func(id, login string) *httptest.ResponseRecorder {
			return f.Send(t, request.method, "/api/v2/artifacts/"+id+request.rest, request.body, login)
		}
		for _, length := range []int{len(none), 8} {
			hidden, absent := document[:length], none[:length]
			for _, login := range []string{apitest.AccessRestricted, apitest.AccessFull} {
				held, missing := send(hidden, login), send(absent, login)
				if held.Code != request.status || missing.Code != request.status ||
					strings.ReplaceAll(held.Body.String(), hidden, absent) != missing.Body.String() || !maps.EqualFunc(held.Header(), missing.Header(), slices.Equal) {
					t.Errorf("%s %s%s with the body %v as %s: %d %v %s, want %d as for no document: %d %v %s", request.method, hidden, request.rest, request.body, login,
						held.Code, held.Header(), held.Body.String(), request.status, missing.Code, missing.Header(), missing.Body.String())
				}
			}
			if owned := send(hidden, apitest.AccessOwner); strings.Contains(owned.Body.String(), "ARTIFACT_NOT_FOUND") {
				t.Errorf("%s %s%s with the body %v as the project's owner: %d %s, want an answer of the document", request.method, hidden, request.rest, request.body,
					owned.Code, owned.Body.String())
			}
		}
	}
}
