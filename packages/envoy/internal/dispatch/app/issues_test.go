//go:build testhooks

package app_test

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchops/issues"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheChangeOfAnIssueIsCalledWithItsOwnTypes calls the one write of an issue on a composed server with the
// input and the output that its operation declares.
func TestTheChangeOfAnIssueIsCalledWithItsOwnTypes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee, visibility) values ('ACME', 'Acme', 'bob', 'public')`); err != nil {
		t.Fatalf("seed the project: %v", err)
	}
	client, address := calledAs(t, "alice", apptest.New(t, apptest.WithDatabase(database)).Mux)
	created, err := client.Post(address+"/api/v2/issues", "application/json", strings.NewReader(`{"project":"ACME","title":"Ship it","force":true}`))
	if err != nil {
		t.Fatalf("file the issue: %v", err)
	}
	defer created.Body.Close()
	if created.StatusCode != http.StatusCreated {
		t.Fatalf("file the issue: %s", created.Status)
	}
	refusedWith := func(err error) string {
		if problem := (*routing.Problem)(nil); errors.As(err, &problem) {
			return problem.Code()
		}
		return ""
	}

	state, reason, title := "in_progress", "Work starts.", "Ship it now"
	change := issues.ChangeInput{Key: "ACME-1", Body: issues.PatchIssueV2Input{State: &state, Reason: &reason}}
	changed, err := apptest.Call(t.Context(), issues.Change, client, address, change)
	if err != nil {
		t.Fatalf("set the state: %v", err)
	}
	answer, ok := changed.Output.Body.(issues.IssuePatchAnswer)
	if !ok || changed.Status != http.StatusOK || answer.Issue.Key != "ACME-1" || answer.Issue.Status != state ||
		answer.Changed == nil || len(*answer.Changed) != 0 || answer.Close != nil {
		t.Errorf("the state answered %d %+v, want 200, the issue in progress, no other issue and no close", changed.Status, changed.Output)
	}
	change.Body.Title = &title
	if _, err := apptest.Call(t.Context(), issues.Change, client, address, change); refusedWith(err) != "INVALID_INPUT" {
		t.Errorf("a state beside a title answered %v, want INVALID_INPUT", err)
	}
	if _, err := apptest.Call(t.Context(), issues.Change, client, address, issues.ChangeInput{Key: "no key", Body: issues.PatchIssueV2Input{State: &state}}); refusedWith(err) != "ISSUE_NOT_FOUND" {
		t.Errorf("a state of a malformed key answered %v, want ISSUE_NOT_FOUND", err)
	}
}
