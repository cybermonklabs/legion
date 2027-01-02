//go:build testhooks

package app_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/dispatchops/priorities"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestEachOperationOfThePrioritiesIsCalledWithItsOwnTypes calls the writes and the list of the priorities
// on a composed server, each with the input and the output that its operation declares.
func TestEachOperationOfThePrioritiesIsCalledWithItsOwnTypes(t *testing.T) {
	t.Parallel()
	client, address := calledAs(t, "alice", apptest.New(t, apptest.WithDatabase(storetest.Open(t))).Mux)
	refusedWith := func(err error) string {
		if problem := (*routing.Problem)(nil); errors.As(err, &problem) {
			return problem.Code()
		}
		return ""
	}

	created, err := apptest.Call(t.Context(), priorities.Create, client, address, priorities.CreateInput{
		Body: priorities.CreatePriorityInput{Title: "Ship it", Owner: "bob"},
	})
	if err != nil || created.Status != http.StatusCreated || created.Output.Body.ID != "ship-it" || created.Output.Body.Owner != "bob" {
		t.Fatalf("the create answered %d %+v, %v, want 201 and the priority ship-it of bob", created.Status, created.Output, err)
	}

	title, began := "Ship it now", priorities.ExpectedText(`["Ship it"]`)
	rename := priorities.ChangeInput{ID: "ship-it", Body: priorities.PatchPriorityInput{
		Title: &title, Expected: &priorities.PatchPriorityExpected{Title: &began},
	}}
	changed, err := apptest.Call(t.Context(), priorities.Change, client, address, rename)
	if err != nil || changed.Status != http.StatusOK || changed.Output.Body.Title != title || changed.Output.Body.Owner != "bob" {
		t.Errorf("the change answered %d %+v, %v, want 200 and the new title beside the owner it had", changed.Status, changed.Output, err)
	}
	if _, err := apptest.Call(t.Context(), priorities.Change, client, address, rename); refusedWith(err) != "PRIORITY_CHANGED" {
		t.Errorf("the change sent again answered %v, want PRIORITY_CHANGED, since the title it expects is gone", err)
	}

	listed, err := apptest.Call(t.Context(), priorities.List, client, address, priorities.ListInput{Include: []string{"fault_issues"}})
	if err != nil || listed.Status != http.StatusOK || len(listed.Output.Body.Items) != 1 || listed.Output.Body.Items[0].Title != title || listed.Output.Body.Limit != 50 {
		t.Errorf("the list answered %d %+v, %v, want 200 and a page of 50 with the one priority", listed.Status, listed.Output, err)
	}

	deleted, err := apptest.Call(t.Context(), priorities.Delete, client, address, priorities.DeleteInput{ID: "ship-it"})
	if err != nil || deleted.Status != http.StatusNoContent {
		t.Errorf("the delete answered %d, %v, want 204", deleted.Status, err)
	}
	if _, err := apptest.Call(t.Context(), priorities.Delete, client, address, priorities.DeleteInput{ID: "ship-it"}); refusedWith(err) != "PRIORITY_NOT_FOUND" {
		t.Errorf("the delete sent again answered %v, want PRIORITY_NOT_FOUND", err)
	}
}
