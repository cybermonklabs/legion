//go:build testhooks

package issues_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
)

const batchedIssueParts = "approval_gate,blocks,children,comment_count,conversation_nodes,design_gates,plan_needs,progress,pull_request,referenced_by_count"

func countedIssueRead(t *testing.T, handler http.Handler, key, parts string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.CountedGet(t, handler, "/api/v2/issues/"+key+"?include="+parts)
}

// If this test fails because it is brittle, delete it.
func TestIssueReadCostsTwoRoundTrips(t *testing.T) {
	t.Parallel()
	counter := &testserver.RoundTrips{}
	options, database := testserver.TracedIssueReadOptions(t, counter)
	handler, _, deps := testserver.NewTestServer(t, options)
	fixture := testserver.BuildFullIssueRead(t, handler)

	response := countedIssueRead(t, handler, fixture.Key, batchedIssueParts)
	trips, batched := counter.TakeBatched()
	trips = apitest.WithoutViewerResolve(t, trips)
	if response.Code != http.StatusOK {
		t.Fatalf("read the issue: status=%d body=%s", response.Code, response.Body.String())
	}
	if len(trips) != 2 {
		t.Fatalf("the read made %d round trips, want 2: %v", len(trips), trips)
	}
	steps, heads := slices.Index(batched, issues.IssueGatedStepsStatementForTest), slices.Index(batched, documentkit.ArtifactHeadsStatementForTest)
	if steps < 0 || heads < 0 || steps >= heads {
		t.Errorf("the project steps must be batched before the artifact details: %v", issueReadStatementNames(batched))
	}

	asked := countedIssueRead(t, handler, fixture.Key, batchedIssueParts+",open_asks")
	askedTrips := apitest.WithoutViewerResolve(t, counter.Take())
	if asked.Code != http.StatusOK {
		t.Fatalf("read the issue with its open asks: status=%d body=%s", asked.Code, asked.Body.String())
	}
	if len(askedTrips) != 4 {
		t.Fatalf("the read with its open asks made %d round trips, want 4: %v", len(askedTrips), askedTrips)
	}

	bareKey := testserver.BareIssue(t, handler, database, deps)
	bareRead := countedIssueRead(t, handler, bareKey, batchedIssueParts)
	bareTrips := apitest.WithoutViewerResolve(t, counter.Take())
	if bareRead.Code != http.StatusOK {
		t.Fatalf("read the bare issue: status=%d body=%s", bareRead.Code, bareRead.Body.String())
	}
	if len(bareTrips) != 1 {
		t.Fatalf("the bare issue's read made %d round trips, want 1: %v", len(bareTrips), bareTrips)
	}

	bareAsked := countedIssueRead(t, handler, bareKey, batchedIssueParts+",open_asks")
	bareAskedTrips := apitest.WithoutViewerResolve(t, counter.Take())
	if bareAsked.Code != http.StatusOK {
		t.Fatalf("read the bare issue with its open asks: status=%d body=%s", bareAsked.Code, bareAsked.Body.String())
	}
	if len(bareAskedTrips) != 3 {
		t.Fatalf("the bare issue's read with its open asks made %d round trips, want 3: %v", len(bareAskedTrips), bareAskedTrips)
	}
}

func TestTheIssueReadWithoutExcludeKeepsItsArtifacts(t *testing.T) {
	t.Parallel()
	counter := &testserver.RoundTrips{}
	options, database := testserver.TracedIssueReadOptions(t, counter)
	handler, _, deps := testserver.NewTestServer(t, options)
	fixture := testserver.BuildFullIssueRead(t, handler)
	target := "/api/v2/issues/" + fixture.Key

	response := apitest.CountedGet(t, handler, target)
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	listed := apitest.DispatchRequest(t, handler, http.MethodGet, target+"/artifacts", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("list the artifacts of %s: status=%d body=%s", fixture.Key, listed.Code, listed.Body.String())
	}
	read := apitest.DecodeBody[struct {
		Artifacts []json.RawMessage `json:"artifacts"`
	}](t, response)
	page := apitest.DecodeBody[struct {
		Items json.RawMessage `json:"items"`
	}](t, listed)
	if len(read.Artifacts) != 4 {
		t.Fatalf("read %s answered %d artifacts, want the spec, two documents and the file: %s", target, len(read.Artifacts), response.Body.String())
	}
	if artifacts, err := json.Marshal(read.Artifacts); err != nil || !apitest.JsonEqual(t, artifacts, string(page.Items)) {
		t.Errorf("read %s answered the artifacts %s (%v), want the items its artifact list answers, %s", target, artifacts, err, page.Items)
	}

	bareKey := testserver.BareIssue(t, handler, database, deps)
	bare := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+bareKey, nil, "alice")
	if bare.Code != http.StatusOK {
		t.Fatalf("read the bare issue %s: status=%d body=%s", bareKey, bare.Code, bare.Body.String())
	}
	if artifacts, held := apitest.DecodeBody[map[string]json.RawMessage](t, bare)["artifacts"]; !held || string(artifacts) != "[]" {
		t.Errorf("the read of %s, which holds no artifact, answered artifacts %s (held %t), want []", bareKey, artifacts, held)
	}
}
