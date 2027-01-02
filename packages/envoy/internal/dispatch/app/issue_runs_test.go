//go:build testhooks

package app_test

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchops/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheRunsOfAnIssueAreCalledWithTheirOwnTypes calls the read of an issue's runs on a composed server with the
// input and the output that its operation declares.
func TestTheRunsOfAnIssueAreCalledWithTheirOwnTypes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee, visibility) values ('LEG', 'Legion', 'bob', 'public')`); err != nil {
		t.Fatalf("seed the project: %v", err)
	}
	client, address := calledAs(t, "alice", apptest.New(t, apptest.WithDatabase(database)).Mux)
	created, err := client.Post(address+"/api/v2/issues", "application/json", strings.NewReader(`{"project":"LEG","title":"Ship it","force":true}`))
	if err != nil {
		t.Fatalf("file the issue: %v", err)
	}
	defer created.Body.Close()
	if created.StatusCode != http.StatusCreated {
		t.Fatalf("file the issue: %s", created.Status)
	}
	const run = "0b8f6f0e-6a0c-4d57-9a1f-3f6f5d2c7e11"
	apitest.SeedFinishedAttempt(t, database, "LEG-1", "5d0c2c1b-7b1e-4f0e-8a54-1c9b6a3e2f40", run, "build", "implementer", "step", "pass", "", 1, 4, nil, nil)

	read, err := apptest.Call(t.Context(), issues.Runs, client, address, issues.RunsInput{Key: "LEG-1", Include: []string{"conversation_sessions"}})
	if err != nil || read.Status != http.StatusOK {
		t.Fatalf("the read answered %d, %v, want 200", read.Status, err)
	}
	answer := read.Output.Body
	if answer.Issue != "LEG-1" || answer.HoldersRevision == nil ||
		answer.ConversationSessions == nil || !slices.Equal(*answer.ConversationSessions, []string{}) || answer.Next != nil {
		t.Errorf("the read answered %+v, want the issue, the revision of its holders and no conversation", answer)
	}
	if len(answer.Runs) != 1 || answer.Runs[0].ID != run || answer.Runs[0].Summary == nil || *answer.Runs[0].Summary != "Fixture result." {
		t.Errorf("the read answered the runs %+v, want %s alone with the text of its report", answer.Runs, run)
	}
	_, err = apptest.Call(t.Context(), issues.Runs, client, address, issues.RunsInput{Key: "LEG-2"})
	if problem := (*routing.Problem)(nil); !errors.As(err, &problem) || problem.Code() != "ISSUE_NOT_FOUND" {
		t.Errorf("the read of an issue that does not exist answered %v, want ISSUE_NOT_FOUND", err)
	}
}
