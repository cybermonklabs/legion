//go:build testhooks

package documents_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestTheReadsOfADocumentKeepTheirIndexesUnderRowPolicies(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "KEEP", "Keep the indexes", "Introduction.\n\nTarget passage.\n")
	for path, input := range map[string]map[string]any{
		"comments": {"body": "Please clarify this."}, "asks": {"question": "Is this complete?"},
	} {
		input["anchor"] = map[string]string{"artifact": "spec", "quote": "Target passage"}
		if made := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/"+path, input, "alice"); made.Code != http.StatusCreated {
			t.Fatalf("anchor one of the %s: %d %s", path, made.Code, made.Body)
		}
	}
	apitest.SeedExec(t, database, "name whom the project's asks wait on", `update projects set default_assignee = 'alice' where key = 'KEEP'`)
	apitest.RequireIndexesUnderRowPolicies(t, database, "alice", []string{"KEEP"}, map[string]apitest.RoleRead{
		"the comments and asks on each block": func(ctx context.Context, q *store.Pool) (any, error) {
			rows, err := q.Query(ctx, documentkit.BlockReferencesStatementForTest, issue.PrimaryArtifactID)
			if err != nil {
				return nil, err
			}
			counted, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
				var block string
				var comments, asked int
				err := row.Scan(&block, &comments, &asked)
				return fmt.Sprintf("%s: %d comments, %d asks", block, comments, asked), err
			})
			return strings.Join(counted, "\n"), err
		},
		"the documents of an approval request": func(ctx context.Context, q *store.Pool) (any, error) {
			return documents.MovedApprovalArtifactsForTest(ctx, q, []model.AskApprovalDocument{{ArtifactID: issue.PrimaryArtifactID}})
		},
		"whom an ask waits on": func(ctx context.Context, q *store.Pool) (any, error) {
			return asks.WaitsOn(ctx, q, asks.Ask{IssueKey: &issue.Key})
		},
	})
}
