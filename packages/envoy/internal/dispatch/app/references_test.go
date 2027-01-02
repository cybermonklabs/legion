//go:build testhooks

package app_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/dispatchops/references"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheReferencesAreReadWithTheirOwnTypes calls the read of the reference graph on a composed server
// with the input and the output that its operation declares.
func TestTheReferencesAreReadWithTheirOwnTypes(t *testing.T) {
	t.Parallel()
	served := apptest.New(t, apptest.WithDatabase(storetest.Open(t))).Mux
	apitest.CreateReferenceAPIProject(t, served, "CORE")
	cited, citing := apitest.CreateReferenceAPIIssue(t, served, "CORE"), apitest.CreateSearchIssue(t, served, "CORE", "The issue that cites", "")
	comment := apitest.CreateReferenceAPIComment(t, served, citing, "It cites dispatch://"+cited.Key+" here.")
	client, address := calledAs(t, "alice", served)

	read, err := apptest.Call(t.Context(), references.List, client, address, references.ListInput{
		To: "dispatch://" + cited.Key, Kind: []string{"mentions"}, After: routing.Optional[string]{Value: "0", Set: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	answer := read.Output.Body
	if read.Status != http.StatusOK || answer.Node.Ref != "dispatch://"+cited.Key || answer.Limit != 50 || answer.Total != 1 ||
		len(answer.Items) != 1 || answer.Items[0].Node.ID != "comment/"+comment.ID+"#b1" || answer.Items[0].SourceSeq == nil {
		t.Errorf("the read answered %d %+v, want 200 and the mention of the comment %s", read.Status, answer, comment.ID)
	}

	_, err = apptest.Call(t.Context(), references.List, client, address, references.ListInput{To: "dispatch://CORE-999"})
	if problem, refused := errors.AsType[*routing.Problem](err); !refused || problem.Code() != "NOT_FOUND" {
		t.Errorf("the read of an issue that nobody holds answered %v, want NOT_FOUND", err)
	}
}
