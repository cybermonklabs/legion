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
		method, rest string
		body         any
	}{
		{http.MethodGet, "/spec-form", nil},
		{http.MethodGet, "/spec-form?version=1", nil},
		{http.MethodGet, "/spec-form?version=one", nil},
		{http.MethodGet, "/spec-form?version=0", nil},
		{http.MethodGet, "/spec-form?number=1", nil},
		{http.MethodPatch, "", map[string]any{"name": "Renamed notes"}},
		{http.MethodPatch, "", map[string]any{"name": 1}},
		{http.MethodPatch, "?number=1", map[string]any{"name": "Renamed notes"}},
		{http.MethodDelete, "", nil},
		{http.MethodDelete, "", map[string]any{"actor": 1}},
		{http.MethodDelete, "?number=1", nil},
		{http.MethodGet, "/changes?version_from=1&version_to=2", nil},
		{http.MethodGet, "/changes?version_from=x&version_to=2", nil},
		{http.MethodGet, "/changes?version_from=1", nil},
		{http.MethodGet, "/changes?number=1", nil},
		{http.MethodGet, "/blocks/nothing", nil},
		{http.MethodGet, "/blocks/cd34ab12", nil},
		{http.MethodGet, "/blocks/nothing?number=1", nil},
		{http.MethodGet, "/blocks/nothing?%zz", nil},
		{http.MethodPost, "/rebuilds", map[string]any{}},
		{http.MethodPost, "/rebuilds", map[string]any{"markdown": "Rebuilt.\n"}},
		{http.MethodPost, "/rebuilds", map[string]any{"markdown": 1}},
		{http.MethodPost, "/rebuilds?number=1", map[string]any{}},
	} {
		send := func(id, login string) *httptest.ResponseRecorder {
			return f.Send(t, request.method, "/api/v2/artifacts/"+id+request.rest, request.body, login)
		}
		for _, length := range []int{len(none), 8} {
			hidden, absent := document[:length], none[:length]
			for _, login := range []string{apitest.AccessRestricted, apitest.AccessFull} {
				held, missing := send(hidden, login), send(absent, login)
				if held.Code != http.StatusNotFound || missing.Code != http.StatusNotFound ||
					strings.ReplaceAll(held.Body.String(), hidden, absent) != missing.Body.String() || !maps.EqualFunc(held.Header(), missing.Header(), slices.Equal) {
					t.Errorf("%s %s%s with the body %v as %s: %d %v %s, want the 404 of no document: %d %v %s", request.method, hidden, request.rest, request.body, login,
						held.Code, held.Header(), held.Body.String(), missing.Code, missing.Header(), missing.Body.String())
				}
			}
			if owned := send(hidden, apitest.AccessOwner); strings.Contains(owned.Body.String(), "ARTIFACT_NOT_FOUND") {
				t.Errorf("%s %s%s with the body %v as the project's owner: %d %s, want an answer of the document", request.method, hidden, request.rest, request.body,
					owned.Code, owned.Body.String())
			}
		}
	}
}
