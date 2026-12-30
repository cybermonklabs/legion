//go:build testhooks

package checks_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestResultEventsConcealThePrivateRecordingIssue(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Visible issue with verification", nil)
	child := rig.Issue(t, apitest.PrivateTestProject, "Private recording issue", map[string]any{"parent": parent})
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+parent, "verification.md", apitest.SiblingChecks)
	record := func(issue string) string {
		t.Helper()
		body := apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)
		delete(body, "role")
		response := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/results", body)
		apitest.RequireTaken(t, "record a result against the visible issue's check", response, http.StatusCreated)
		id := apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID
		if id == "" {
			t.Fatalf("result has no ID: %s", response.Body)
		}
		return id
	}
	visibleResult, hiddenResult := record(parent), record(child)
	retract := rig.AsPerson(t, http.MethodPost, "/api/v1/results/"+hiddenResult+"/retract", map[string]any{"reason": "The reported result was mistaken."})
	apitest.RequireTaken(t, "retract the child's result", retract, http.StatusCreated)
	rig.MakePrivate(t)
	for _, authorized := range []bool{true, false} {
		read := func(path string) *httptest.ResponseRecorder {
			t.Helper()
			var response *httptest.ResponseRecorder
			if authorized {
				response = rig.AsPerson(t, http.MethodGet, path, nil)
			} else {
				response = rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil)
			}
			apitest.RequireTaken(t, path, response, http.StatusOK)
			return response
		}
		readEvents := read("/api/v1/issues/" + parent + "/events")
		seen := map[string]bool{}
		seenVisible := false
		for _, event := range apitest.DecodeBody[[]apitest.FeedEvent](t, readEvents) {
			if event.Type != "result.recorded" && event.Type != "result.retracted" {
				continue
			}
			var fields struct {
				Result     string  `json:"result_id"`
				Issue      *string `json:"issue"`
				CheckIssue string  `json:"check_issue"`
			}
			if err := json.Unmarshal(event.Payload, &fields); err != nil {
				t.Fatal(err)
			}
			if fields.Result == visibleResult {
				seenVisible = true
				if fields.Issue == nil || *fields.Issue != parent {
					t.Errorf("visible result's issue is missing: %s", event.Payload)
				}
			}
			if fields.Result == hiddenResult {
				seen[event.Type] = true
				if fields.CheckIssue != parent || authorized && (fields.Issue == nil || *fields.Issue != child) ||
					!authorized && (fields.Issue != nil || bytes.Contains(event.Payload, []byte(`"issue"`))) {
					t.Errorf("%s for authorized=%t: %s", event.Type, authorized, event.Payload)
				}
			}
		}
		if !seenVisible || !seen["result.recorded"] || !seen["result.retracted"] {
			t.Errorf("wrong result events for authorized=%t: %s", authorized, readEvents.Body)
		}
	}
}

func TestACloseCreditsALivePullRequestToOneIssueForEveryReader(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	repositoryID, pullID := apitest.TestPullIDs(repo, 81)
	var pulls atomic.Pointer[string]
	options, _ := testserver.ResultsGitHubCountedOptions(t, map[string]bool{repo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" },
		apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/commits/{sha}/pulls", Handler: func(w http.ResponseWriter, _ *http.Request) {
			if named := pulls.Load(); named != nil {
				fmt.Fprint(w, *named)
				return
			}
			fmt.Fprint(w, `[]`)
		}})
	rig := testserver.NewPrivateProjectRig(t, options)
	for _, project := range []string{apitest.BrokerTestProject, apitest.PrivateTestProject} {
		apitest.RequireTaken(t, "name the repository of "+project, rig.AsPerson(t, http.MethodPut, "/api/v1/projects/"+project+"/default-repository",
			map[string]any{"repo": repo}), http.StatusOK)
	}
	visible := rig.Issue(t, apitest.BrokerTestProject, "The work that waits for its check", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "The work of the branch", nil)
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+visible, "verification.md",
		":::check{#k1 when=\"before_merge\" surface=\"cli\" run=\"go test ./...\"}\nThe change passes at its head.\n:::\n")
	body := apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)
	delete(body, "role")
	apitest.RequireTaken(t, "record a pass at a commit GitHub names no pull request for",
		rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+visible+"/results", body), http.StatusCreated)
	rig.MakePrivate(t)

	read := func(who, branch string) []string {
		t.Helper()
		named := fmt.Sprintf(`[{"id":%d,"number":81,"title":%q,"body":"","html_url":"https://github.com/%[3]s/pull/81","state":"open","merged":false,
			"updated_at":"2026-11-05T07:15:08Z","head":{"ref":%[4]q,"sha":%[5]q,"repo":{"id":%[6]d,"full_name":%[3]q}},
			"base":{"ref":"main","repo":{"id":%[6]d,"full_name":%[3]q}}}]`, pullID, visible+": the change", repo, branch, apitest.HeadCommit, repositoryID)
		pulls.Store(&named)
		var response *httptest.ResponseRecorder
		if path := "/api/v2/issues/" + visible + "/close"; who == "a member of both projects" {
			response = rig.AsPerson(t, http.MethodGet, path, nil)
		} else {
			response = rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil)
		}
		apitest.RequireTaken(t, "read the close as "+who, response, http.StatusOK)
		if strings.Contains(response.Body.String(), hidden) {
			t.Errorf("the close that %s reads names %s: %s", who, hidden, response.Body)
		}
		var held []string
		for _, blocker := range apitest.DecodeBody[api.IssueCloseStateForTest](t, response).Blockers {
			if strings.HasPrefix(blocker.Rule, "CLOSE_CHECK_") {
				held = append(held, blocker.Keys...)
			}
		}
		return held
	}
	for _, who := range []string{"a member of both projects", "a reader of one project"} {
		if held := read(who, "legion/"+hidden); !reflect.DeepEqual(held, []string{"k1"}) {
			t.Errorf("while the branch names the hidden issue, %s reads the held checks %v, want k1: the pass is at another issue's head", who, held)
		}
		if held := read(who, "legion/"+visible); slices.Contains(held, "k1") {
			t.Errorf("while the branch names the visible issue, %s reads the held checks %v, want k1 to stand", who, held)
		}
	}
}
