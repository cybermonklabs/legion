//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var pathValue = regexp.MustCompile(`\{[^}]+\}`)

func TestEachRouteThatReadsItsCallerInItsSnapshotAnswersByItsTag(t *testing.T) {
	t.Parallel()
	for name, limited := range map[string]bool{"a reader of every project": false, "a reader of some projects": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
			apitest.SeedSnapshotReader(t, rig.Database)
			if limited {
				apitest.RequireTaken(t, "create a project", rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": "SEALED", "name": "SEALED"}), http.StatusCreated)
				apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, "SEALED")
			}
			issue := rig.Issue(t, apitest.BrokerTestProject, "Read by its tag", nil)
			document := twoVersions(t, rig.Handler, issue)
			rows := map[core.ProjectPath]string{
				core.ProjectPathIssueForAPI:    issue,
				core.ProjectPathAskForAPI:      rig.OpenAsk(t, issue),
				core.ProjectPathArtifactForAPI: document,
			}
			below := map[string]string{"{number}": "1", "{block_id}": testserver.BlockIDsByText(t, rig.Handler, document)[secondPassage]}
			queries := map[string]string{"/api/v2/artifacts/{id}/changes": "?version_from=1&version_to=2"}
			testserver.AwaitBackgroundWrites(t, rig.Served)
			read := 0
			for _, route := range api.ServerRoutesForTest(rig.Served) {
				if !route.SightInSnapshot {
					continue
				}
				read++
				named, whole := false, true
				path := pathValue.ReplaceAllStringFunc(route.Pattern, func(part string) string {
					value := below[part]
					if !named {
						named, value = true, rows[route.ProjectOf]
					}
					whole = whole && value != ""
					return value
				}) + queries[route.Pattern]
				if !whole {
					t.Errorf("GET %s: this test has no value for each part of its path", route.Pattern)
					continue
				}
				send := func(tag string) *httptest.ResponseRecorder {
					request := apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""), apitest.SnapshotReader)
					if tag != "" {
						request.Header.Set("If-None-Match", tag)
					}
					return rig.Serve(request)
				}
				first := send("")
				tag := first.Header().Get("ETag")
				if first.Code != http.StatusOK || (tag != "") != route.TagsItsAnswers() {
					t.Errorf("GET %s: %d %q %s, want 200 with a tag %t", route.Pattern, first.Code, tag, first.Body, route.TagsItsAnswers())
					continue
				}
				if tag == "" {
					continue
				}
				if same := send(tag); same.Code != http.StatusNotModified || same.Body.Len() != 0 {
					t.Errorf("GET %s by its tag: %d %s, want 304", route.Pattern, same.Code, same.Body)
				}
			}
			if read == 0 {
				t.Error("no route reads its caller in its snapshot")
			}
		})
	}
}

func TestEverySignedInPersonReadsAnAskWhereNoProjectIsPrivate(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.BrokerTestProject, "Asked in a public project", nil)
	ask := rig.OpenAsk(t, issue)
	token := testserver.PersonalTokenOwnedBy(t, rig.Database, "stranger@example.com", model.ScopePerson)
	for _, path := range []string{"/api/v2/issues/" + issue + "/asks", "/api/v2/asks/" + ask, "/api/v2/asks/" + ask[:8], "/api/v1/asks/" + ask} {
		answer := apitest.BearerTokenRequest(t, rig.Handler, http.MethodGet, path, token, nil)
		if answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), ask) {
			t.Errorf("GET %s answers %d %s, want 200 with the ask", path, answer.Code, answer.Body)
		}
	}
}
