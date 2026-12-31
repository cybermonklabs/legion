//go:build testhooks

package issues_test

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

func TestTheEventsOfADocumentUploadedDuringAClose(t *testing.T) {
	t.Parallel()
	for _, route := range []struct {
		name, method string
		path         func(issue string) string
		body         map[string]string
		// The upload comes right after this statement of the close ran for the given time.
		after string
		times int
		want  []string
	}{
		{
			"PATCH", http.MethodPatch, func(issue string) string { return "/api/v1/issues/" + issue }, map[string]string{"status": "done"},
			"select a.id::text from artifacts a where a.issue_key = $1 and a.kind = 'doc'", 1,
			[]string{"artifact.created", "issue.closed"},
		},
		{
			"the state route", http.MethodPut, apitest.IssueStatePath, map[string]string{"state": "done"},
			"begin isolation level read committed", 2,
			[]string{"artifact.created", "ask.opened", "ask.resolved", "issue.closed"},
		},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			hook := &apitest.StatementHook{Request: "the close", SQL: route.after}
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: apitest.PastTheRun, Tracer: hook})
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "An upload during a close", "Context\n")
			apitest.SettleNow(t, deps.Docs.(*docs.Service), database, issue.PrimaryArtifactID)
			before := apitest.IssueLastSeq(t, database, issue.Key)
			ran := 0
			hook.After = func() {
				if ran++; ran == route.times {
					testserver.UploadIssueDocument(t, handler, issue.Key, "late.md", apitest.CloseDecision)
				}
			}
			apitest.RequireTaken(t, "close the issue", apitest.DispatchRequest(t, hook.On(handler), route.method, route.path(issue.Key), route.body, "alice"), http.StatusOK)
			rows, err := database.Pool.Query(context.Background(), `select type from events where issue_key = $1 and seq > $2 order by seq`, issue.Key, before)
			if err != nil {
				t.Fatalf("read the events of the close: %v", err)
			}
			got, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatalf("read the events of the close: %v", err)
			}
			if !slices.Equal(got, route.want) {
				t.Errorf("the events from the upload to the close are %q, want %q", got, route.want)
			}
		})
	}
}
