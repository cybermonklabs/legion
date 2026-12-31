//go:build testhooks

package conversations_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
)

//nolint:paralleltest // it installs a process-wide block schema.
func TestADirectMessageAnInstallOvertakesIsValidatedAgainBeforeItStoresAnything(t *testing.T) {
	waiting := pmdoctest.BothWaitingSchema("poll")
	pmdoctest.UseBlockSchema(t, pmdoctest.WaitingCopySchema("poll"))
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	issue := apitest.CreateInteractionIssue(t, handler, "SCHEMA", "Direct message schema", "Plain spec.")
	var before int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from events`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	apitest.InstallAtDirectCommit(t, waiting)
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": ":::ask{#question}\nShould this be allowed?\n:::\n",
	}, "alice")
	if response.Code < 400 || response.Code >= 500 {
		t.Fatalf("message response=%d %s, want the installed schema's body refusal", response.Code, response.Body.String())
	}
	var messages, after int
	if err := database.Pool.QueryRow(context.Background(), `select (select count(*) from messages where issue_key = $1), (select count(*) from events)`, issue.Key).Scan(&messages, &after); err != nil {
		t.Fatal(err)
	}
	if messages != 0 || after != before {
		t.Fatalf("refused message stored %d messages and %d events, want 0 and %d", messages, after, before)
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestADirectMessageTwoInstallsOvertakeStoresNoRowsOrEvents(t *testing.T) {
	apitest.UseServedBlockSchema(t)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	issue := apitest.CreateInteractionIssue(t, handler, "SCHEMA", "Direct message retry", "Plain spec.")
	var before int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from events`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	apitest.InstallAtDirectCommit(t, pmdoctest.CalloutKindCreatableSince(t, 2), pmdoctest.CalloutKindCreatableSince(t, 3))
	input := map[string]any{"body": "A message whose first two attempts are rolled back."}
	path := "/api/v1/issues/" + issue.Key + "/messages"
	response := apitest.DispatchRequest(t, handler, http.MethodPost, path, input, "alice")
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("message response=%d %s, want retryable 503", response.Code, response.Body.String())
	}
	var messages, after int
	if err := database.Pool.QueryRow(context.Background(), `select (select count(*) from messages where issue_key = $1), (select count(*) from events)`, issue.Key).Scan(&messages, &after); err != nil {
		t.Fatal(err)
	}
	if messages != 0 || after != before {
		t.Fatalf("two installs stored %d messages and %d events, want 0 and %d", messages, after, before)
	}
	response = apitest.DispatchRequest(t, handler, http.MethodPost, path, input, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("same message sent again=%d %s, want 201", response.Code, response.Body.String())
	}
}
