//go:build testhooks

package checks_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestTheResultsReadCarriesEachResultsObservedTree(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "OBST", "Observed trees", "A spec\n")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)
	const observed = "Ran `go test`: **pass**."
	recorded := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit,
		map[string]any{"surface": "cli", "observed": observed}))
	if recorded.Code != http.StatusCreated {
		t.Fatalf("record a result: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	if _, held := testserver.StoredTreeOf(t, database, observed); !held {
		t.Errorf("the result's write stored no display tree of %q", observed)
	}

	for _, read := range []struct{ target, path string }{
		{"/api/v1/issues/" + issue.Key + "/results", "checks.0.results.0.observed_tree"},
		{"/api/v2/issues/" + issue.Key + "/checks", "items.0.results.0.observed_tree"},
	} {
		tree := apitest.TreeAt(t, handler, read.target, read.path)
		if got, want := apitest.TreeText(t, tree), "Ran go test: pass."; got != want {
			t.Errorf("GET %s: %s reads %q, want the observed text's words without its marks, %q",
				read.target, read.path, got, want)
		}
		for _, markup := range []string{"**", "`"} {
			if strings.Contains(string(tree), markup) {
				t.Errorf("GET %s: %s holds the markup %q:\n\t%s", read.target, read.path, markup, tree)
			}
		}
		apitest.RequireAnsweredTree(t, apitest.TreesRequest(t, handler, read.target, true), read.path, observed)
	}
}
