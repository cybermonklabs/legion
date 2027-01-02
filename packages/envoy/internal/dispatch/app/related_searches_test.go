//go:build testhooks

package app_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/dispatchops/relatedsearches"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheRelatedSearchRunsWithItsOwnTypes calls the check for related items on a composed server with
// the input and the output that its operation declares.
func TestTheRelatedSearchRunsWithItsOwnTypes(t *testing.T) {
	t.Parallel()
	served := apptest.New(t, apptest.WithDatabase(storetest.Open(t))).Mux
	apitest.CreateSuggestionProject(t, served, "RTYPE")
	target := apitest.CreateSearchIssue(t, served, "RTYPE", "Dashboard ledger for zymurgy batches", "")
	client, address := calledAs(t, "alice", served)
	check := relatedsearches.RunInput{Project: "RTYPE", Body: relatedsearches.RelatedCheckInput{Title: "Zymurgy ledger totals", KeywordsOnly: true}}

	answer, err := apptest.Call(t.Context(), relatedsearches.Run, client, address, check)
	if err != nil {
		t.Fatal(err)
	}
	if found := answer.Output.Body; answer.Status != http.StatusOK || found.Outcome != "found" || len(found.Related) != 1 || found.Related[0].Owner.Key != target {
		t.Errorf("the check answered %d %+v, want 200 and %s alone", answer.Status, found, target)
	}

	check.Project = "GONE"
	_, err = apptest.Call(t.Context(), relatedsearches.Run, client, address, check)
	if problem, refused := errors.AsType[*routing.Problem](err); !refused || problem.Code() != "PROJECT_NOT_FOUND" {
		t.Errorf("the check in a project that does not exist answered %v, want PROJECT_NOT_FOUND", err)
	}
}
