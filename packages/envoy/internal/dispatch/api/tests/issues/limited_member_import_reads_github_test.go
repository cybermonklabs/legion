//go:build testhooks

package issues_test

import (
	"fmt"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestALimitedMembersImportReadsGitHubForADefaultRepositoryAlone imports GitHub issues, and counts what the server asks
// GitHub about each repository. For a limited member it asks about the default repository of their project. Of another one
// that a full member gave the parent, they can import, but the server asks nothing and the issue keeps the reference without
// its kind. An import of any other repository is refused before the server asks. A full member's import is read, and so is
// their repeat of one that the limited member made.
func TestALimitedMembersImportReadsGitHubForADefaultRepositoryAlone(t *testing.T) {
	t.Parallel()
	const full, inside = "alice", "acme/widgets"
	rig := testserver.NewTaskWorkflowRig(t)
	project := core.LegionProjectOfForTest(rig.Issue.Key)
	rig.ServeRepositoryRead(inside)
	testserver.SetDefaultRepository(t, rig.Handler, project, inside)
	testserver.SeedMember(t, rig.Database, *api.ServerDepsForTest(rig.Served), limitedCreator, "restricted", project)

	countReadsOf := func(repository string) *atomic.Int64 {
		reads := new(atomic.Int64)
		rig.Github.AnswerRepository(repository, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reads.Add(1)
			if strings.HasSuffix(r.URL.Path, "/installation") {
				core.WriteJSON(w, http.StatusOK, map[string]any{"id": apitest.TourInstallation, "app_slug": "dispatch-tour", "permissions": map[string]string{"issues": "read", "metadata": "read"}})
				return
			}
			number, _ := strconv.Atoi(path.Base(r.URL.Path))
			core.WriteJSON(w, http.StatusOK, map[string]any{"number": number, "repository_url": "https://api.github.com/repos/" + repository})
		}))
		return reads
	}
	for at, version := range []string{"v1", "v2"} {
		outside, parent := "elsewhere/"+version, ""
		readsOf := map[string]*atomic.Int64{inside: countReadsOf(inside), outside: countReadsOf(outside)}
		for _, step := range []struct {
			what, as, repository string
			number, status       int
			read                 bool
		}{
			{"an import from the default repository", limitedCreator, inside, 70 + at, http.StatusCreated, true},
			{"an import from another repository", limitedCreator, outside, 1, http.StatusBadRequest, false},
			{"a full member's issue that names the repository", full, outside, 0, http.StatusCreated, false},
			{"an import below it from the repository", limitedCreator, outside, 1, http.StatusCreated, false},
			{"the same import again", limitedCreator, outside, 1, http.StatusOK, false},
			{"a full member's import from it", full, outside, 3, http.StatusCreated, true},
			{"a full member's repeat of the limited member's import", full, outside, 1, http.StatusOK, true},
		} {
			body := map[string]any{"project": project, "title": version + ": " + step.what, "repo": step.repository, "force": true}
			if step.number != 0 {
				body["external"] = fmt.Sprintf("%s#%d", step.repository, step.number)
			}
			if parent != "" {
				body["parent"] = parent
			}
			before := readsOf[step.repository].Load()
			answer := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/"+version+"/issues", body, step.as)
			apitest.WantStatus(t, version+": "+step.what, answer, step.status)
			if step.status == http.StatusBadRequest {
				if asked := readsOf[step.repository].Load() - before; asked != 0 {
					t.Errorf("%s: the refusal of %s asked GitHub %d times", version, step.what, asked)
				}
				continue
			}
			issue := apitest.DecodeBody[model.Issue](t, answer)
			if read := readsOf[step.repository].Load() - before; (read > 0) != step.read {
				t.Errorf("%s: %s made %d reads of GitHub about %s, want some: %t", version, step.what, read, step.repository, step.read)
			}
			if step.number == 0 {
				parent = issue.Key
				continue
			}
			kind := ""
			if step.read {
				kind = "issue"
			}
			workflow := apitest.DecodeBody[struct {
				Opening struct {
					Repository string `json:"repository"`
					Number     int    `json:"number"`
					Kind       string `json:"kind"`
				} `json:"opening_github_reference"`
			}](t, apitest.WantStatus(t, "read the workflow of "+issue.Key, apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/issues/"+issue.Key+"/workflow", nil, full), http.StatusOK))
			if opening := workflow.Opening; opening.Repository != step.repository || opening.Number != step.number || opening.Kind != kind {
				t.Errorf("%s: %s keeps the reference %+v, want %s#%d of the kind %q", version, step.what, opening, step.repository, step.number, kind)
			}
		}
	}
}
