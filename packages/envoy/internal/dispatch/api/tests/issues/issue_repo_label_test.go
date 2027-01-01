//go:build testhooks

package issues_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestAnIssuesOwnLongRepoLabelSurvivesALabelsReplacement(t *testing.T) {
	t.Parallel()
	repo := "o/" + strings.Repeat("r", 36)
	own := issuekit.RepoLabelPrefixForTest + repo
	others := make([]string, 0, 20)
	for index := 1; index <= 20; index++ {
		others = append(others, fmt.Sprintf("label-%02d", index))
	}
	tooLong := strings.Repeat("x", 41)
	longestRepoFilter := issuekit.RepoLabelPrefixForTest + strings.Repeat("o", 39) + "/" + strings.Repeat("r", 101)

	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			handler, database := testserver.NewTestHandlerWithStore(t)
			if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
				"key": "DEFAULT", "name": "Default project",
			}, "alice"); response.Code != http.StatusCreated {
				t.Fatalf("create the default project: status=%d body=%s", response.Code, response.Body.String())
			}
			created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": "DEFAULT", "title": "An issue an earlier import made", "force": true,
			}, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("create the issue: status=%d body=%s", created.Code, created.Body.String())
			}
			key := apitest.DecodeBody[model.Issue](t, created).Key
			if _, err := database.Pool.Exec(t.Context(), `update issues set labels = $2 where key = $1`,
				key, append(slices.Clone(others), own)); err != nil {
				t.Fatalf("store %s's labels: %v", key, err)
			}
			if _, err := database.Pool.Exec(t.Context(), `
				insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github_issue')
			`, key, "https://github.com/"+repo+"/issues/1"); err != nil {
				t.Fatalf("store %s's link: %v", key, err)
			}

			patch := func(labels []string) *httptest.ResponseRecorder {
				t.Helper()
				return apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/"+version+"/issues/"+key, map[string]any{"labels": labels}, "alice")
			}
			list := "/api/" + version + "/issues"
			listed := func(label string) *httptest.ResponseRecorder {
				t.Helper()
				return apitest.DispatchRequest(t, handler, http.MethodGet, list+"?label="+label, nil, "alice")
			}

			replaced := append(append([]string{}, others[1:]...), "typed", own)
			accepted := patch(replaced)
			if accepted.Code != http.StatusOK {
				t.Fatalf("PATCH %s sending the repo: label back with another label in place of one of the 20: status=%d body=%s, want 200",
					list+"/"+key, accepted.Code, accepted.Body.String())
			}
			if labels := apitest.DecodeBody[model.Issue](t, accepted).Labels; !slices.Equal(labels, replaced) {
				t.Fatalf("the accepted replacement left labels %q, want %q", labels, replaced)
			}

			refused := patch(append(append([]string{}, replaced...), tooLong))
			if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusBadRequest || code != "LABELS_INPUT" {
				t.Fatalf("PATCH %s that also sends a new label of 41 characters: status=%d body=%s, want 400 LABELS_INPUT",
					list+"/"+key, refused.Code, refused.Body.String())
			}

			found := listed(own)
			if found.Code != http.StatusOK {
				t.Fatalf("GET %s?label=%s: status=%d body=%s, want 200", list, own, found.Code, found.Body.String())
			}
			var summaries []displaymodel.IssueSummary
			if version == "v1" {
				summaries = apitest.DecodeBody[[]displaymodel.IssueSummary](t, found)
			} else {
				summaries = apitest.DecodeBody[core.PageForTest[displaymodel.IssueSummary]](t, found).Items
			}
			if len(summaries) != 1 || summaries[0].Key != key {
				t.Fatalf("GET %s?label=%s answered %s, want %s alone", list, own, found.Body.String(), key)
			}

			for _, filter := range []struct {
				what, value string
				length      int
			}{
				{"a repo: filter of 146 characters", longestRepoFilter, 146},
				{"a filter of 41 characters that names no repository", tooLong, 41},
			} {
				if len(filter.value) != filter.length {
					t.Fatalf("%s is %d characters, want %d", filter.what, len(filter.value), filter.length)
				}
				if response := listed(filter.value); response.Code != http.StatusBadRequest {
					t.Fatalf("GET %s with %s: status=%d body=%s, want 400", list, filter.what, response.Code, response.Body.String())
				}
			}
		})
	}
}
