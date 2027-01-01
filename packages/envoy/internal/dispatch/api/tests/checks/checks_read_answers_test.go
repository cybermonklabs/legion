//go:build testhooks

package checks_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/checks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestTheChecksReadNamesWhatLeftACheckNothingToCompareWith(t *testing.T) {
	t.Parallel()
	handler, _, _, _ := testserver.ReadThroughGitHub(t, "acme/widgets")
	inRepository := testserver.IssueInRepository(t, handler, "CMPR", "acme/widgets", "In a repository, no pull request")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+inRepository.Key, "verification.md", apitest.TwoChecks)
	inNone := apitest.CreateInteractionIssue(t, handler, "CMPN", "In no repository", "A spec\n")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+inNone.Key, "verification.md", apitest.TwoChecks)

	type check struct {
		BlockID         string `json:"block_id"`
		ComparedNothing string `json:"compared_nothing"`
	}
	v2Reason := func(t *testing.T, key, blockID string) string {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+key+"/checks", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET /api/v2/issues/%s/checks: %d %s", key, response.Code, response.Body.String())
		}
		for _, read := range apitest.DecodeBody[core.PageForTest[check]](t, response).Items {
			if read.BlockID == blockID {
				return read.ComparedNothing
			}
		}
		t.Fatalf("the /api/v2 checks of %s hold no %s: %s", key, blockID, response.Body.String())
		return ""
	}
	for _, row := range []struct {
		name, key, blockID, v2 string
	}{
		{"a before_merge check of an issue holding no pull request", inRepository.Key, "k1", checks.ReasonNoPullRequestForTest},
		{"a before_merge check of an issue in no repository", inNone.Key, "k1", checks.ReasonNoRepositoryForTest},
		{"an after_merge check of an issue in no repository", inNone.Key, "k2", checks.ReasonNoRepositoryForTest},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := v2Reason(t, row.key, row.blockID); got != row.v2 {
				t.Errorf("/api/v2 names compared_nothing %q, want %q", got, row.v2)
			}
			if got := apitest.CheckOf(t, apitest.ReadResults(t, handler, row.key), row.blockID).ComparedNothing; got != model.ReasonNoPullRequestOrBranch {
				t.Errorf("/api/v1 names compared_nothing %q, want %q", got, model.ReasonNoPullRequestOrBranch)
			}
		})
	}
}
