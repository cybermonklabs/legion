//go:build testhooks

package issues_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestANewTitleShowsNoSignOfItsOnlyHiddenReference(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	apitest.SeedIssueWriteProjects(t, database)
	apitest.SeedIssueWriteRow(t, database, "PRIV-1", "", "triage", "A", nil)
	apitest.SeedIssueWriteRow(t, database, "PUB-1", "PRIV-1", "triage", "B", nil)
	apitest.SeedIssueWriteRow(t, database, "PUB-2", "", "triage", "C", nil)
	apitest.SeedIssueWriteRow(t, database, "PUB-3", "", "triage", "D", nil)
	mounted := testserver.NewRLSServer(t, database, true, testserver.TestServerOptions{})
	apitest.RequireTaken(t, "block an issue", testserver.IssueWriteRequest(t, mounted, "alice", http.MethodPatch, "/api/v2/issues/PUB-2", map[string]any{"blocked_by": []string{"PRIV-1"}}), http.StatusOK)
	issues := map[string]string{"PUB-1": "a hidden parent", "PUB-2": "a hidden blocker", "PUB-3": "neither"}
	for key := range issues {
		apitest.RequireTaken(t, "retitle "+key, testserver.IssueWriteRequest(t, mounted, "alice", http.MethodPatch, "/api/v2/issues/"+key, map[string]any{"title": "A new title"}), http.StatusOK)
	}
	apitest.TakeProjectFromTheReader(t, database, api.ServerDepsForTest(mounted.Served).Events, "PRIV")
	for key, holds := range issues {
		for _, person := range []string{"alice", "bob"} {
			response := testserver.IssueWriteRequest(t, mounted, person, http.MethodGet, "/api/v1/issues/"+key+"/events", nil)
			apitest.RequireTaken(t, "read the events of "+key, response, http.StatusOK)
			events := apitest.DecodeBody[[]struct {
				Type    string                     `json:"type"`
				Payload map[string]json.RawMessage `json:"payload"`
			}](t, response)
			newest := events[len(events)-1]
			references, named := newest.Payload["references_changed"]
			if want := person == "alice" && key != "PUB-3"; newest.Type != "issue.updated" || named != want {
				t.Errorf("%s reads the %s of an issue with %s with references_changed %s, present %t, want %t", person, newest.Type, holds, references, named, want)
			}
		}
	}
}

//nolint:paralleltest // the document writer's staged schema setting is process-wide.
func TestTheEventsOfAPlanLeaveOutAHiddenIssueThatItNeeds(t *testing.T) {
	restore := pmdoc.CreateStagedForTest()
	t.Cleanup(restore)
	database := storetest.Open(t)
	apitest.SeedIssueWriteProjects(t, database)
	apitest.SeedIssueWriteRow(t, database, "PRIV-1", "", "triage", "A", nil)
	apitest.SeedIssueWriteRow(t, database, "PUB-1", "PRIV-1", "triage", "B", nil)
	mounted := testserver.NewRLSServer(t, database, true, testserver.TestServerOptions{})
	testserver.CreateIssueDocument(t, mounted.Handler, "PRIV-1", "plan.md", ":::plan_task{#first}\nBuild the parser.\n:::\n")
	testserver.CreateIssueDocument(t, mounted.Handler, "PUB-1", "plan.md",
		":::plan_task{#second needs=\"dispatch://PRIV-1/artifact/plan-md#b-first\"}\nUse the parser.\n:::\n")
	restore()
	apitest.TakeProjectFromTheReader(t, database, api.ServerDepsForTest(mounted.Served).Events, "PRIV")
	for _, path := range []string{"/api/v1/issues/PUB-1/events", "/api/v2/issues/PUB-1/events", "/api/v2/events"} {
		for person, sees := range map[string]bool{"alice": true, "bob": false} {
			response := testserver.IssueWriteRequest(t, mounted, person, http.MethodGet, path, nil)
			apitest.RequireTaken(t, "read "+path+" as "+person, response, http.StatusOK)
			body := response.Body.String()
			if path == "/api/v2/events" {
				body = eventsOfIssue(t, response, "PUB-1")
			}
			if !strings.Contains(body, "artifact.created") || strings.Contains(body, "PRIV-1") != sees {
				t.Errorf("%s reads at %s an event of the plan that names the hidden issue: %t, want %t: %s", person, path, !sees, sees, body)
			}
		}
	}
}

func eventsOfIssue(t *testing.T, page *httptest.ResponseRecorder, key string) string {
	t.Helper()
	var events strings.Builder
	for _, item := range apitest.DecodeBody[struct {
		Items []json.RawMessage `json:"items"`
	}](t, page).Items {
		var event struct {
			IssueKey string `json:"issue_key"`
		}
		if err := json.Unmarshal(item, &event); err != nil {
			t.Fatalf("decode an event: %v", err)
		}
		if event.IssueKey == key {
			events.Write(item)
		}
	}
	return events.String()
}

func TestTheCountOfReferencesLeavesOutAHiddenIssueThatWaits(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	apitest.SeedIssueWriteProjects(t, database)
	for key, rank := range map[string]string{"PRIV-1": "A", "PUB-1": "B", "PUB-2": "C"} {
		apitest.SeedIssueWriteRow(t, database, key, "", "triage", rank, nil)
	}
	mounted := testserver.NewRLSServer(t, database, true, testserver.TestServerOptions{})
	for _, key := range []string{"PRIV-1", "PUB-1"} {
		apitest.RequireTaken(t, "have "+key+" wait", testserver.IssueWriteRequest(t, mounted, "alice", http.MethodPatch, "/api/v2/issues/"+key, map[string]any{"blocked_by": []string{"PUB-2"}}), http.StatusOK)
	}
	requireCount := func(stage, person string, want int) {
		t.Helper()
		for _, path := range []string{"/api/v1/issues/PUB-2", "/api/v2/issues/PUB-2?include=referenced_by_count"} {
			response := testserver.IssueWriteRequest(t, mounted, person, http.MethodGet, path, nil)
			apitest.RequireTaken(t, path, response, http.StatusOK)
			if got := apitest.DecodeBody[struct {
				Count *int `json:"referenced_by_count"`
			}](t, response).Count; got == nil || *got != want {
				t.Errorf("%s, %s as %s counts %s references, want %d", stage, path, person, apitest.JsonOf(got), want)
			}
		}
	}
	requireCount("while public", "bob", 2)
	apitest.TakeProjectFromTheReader(t, database, api.ServerDepsForTest(mounted.Served).Events, "PRIV")
	requireCount("once private", "bob", 1)
	requireCount("once private", "alice", 2)
}

func TestAShortReferenceKeepsATargetItsWriterMayNotSee(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	apitest.SeedIssueWriteProjects(t, database)
	apitest.SeedIssueWriteRow(t, database, "PRIV-1", "", "triage", "A", nil)
	apitest.SeedIssueWriteRow(t, database, "PUB-1", "", "triage", "B", nil)
	mounted := testserver.NewRLSServer(t, database, true, testserver.TestServerOptions{})
	ask := apitest.CreateSessionAsk(t, mounted.Handler, "PRIV-1", "Which way?")
	apitest.TakeProjectFromTheReader(t, database, api.ServerDepsForTest(mounted.Served).Events, "PRIV")
	apitest.RequireTaken(t, "cite the hidden ask by its short id", testserver.IssueWriteRequest(t, mounted, "bob", http.MethodPost, "/api/v1/issues/PUB-1/comments",
		map[string]any{"body": "Decided in dispatch://PRIV-1/ask/" + ask[:8] + "."}), http.StatusCreated)
	read := testserver.IssueWriteRequest(t, mounted, "alice", http.MethodGet, "/api/v1/references?"+url.Values{"to": {"dispatch://PRIV-1/ask/" + ask}}.Encode(), nil)
	apitest.RequireTaken(t, "read what cites the ask as one who sees it", read, http.StatusOK)
	if edges := apitest.DecodeBody[model.GraphReferences](t, read).Edges; len(edges) != 1 {
		t.Errorf("the ask is cited by %d texts, want bob's comment: %s", len(edges), read.Body)
	}
}
