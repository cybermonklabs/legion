//go:build testhooks

package issues_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
)

func TestAStreamedListingOutlivesTheDefaultFromItsStart(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	const issues = 30
	seedSmallStreamIssues(t, database, "RDL", issues)
	setIssueStreamBlockSize(served, 10)
	setIssueStreamBound(served, 10*time.Second)
	setIssueStreamBeforeFetch(served, func(ctx context.Context, fetch int, _ pgx.Tx) error {
		if fetch > 2 {
			return nil
		}
		pause := time.NewTimer(apitest.ApiReadBound + apitest.ApiReadBound/2)
		defer pause.Stop()
		select {
		case <-pause.C:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	server, _ := apitest.AnswerSocketServer(t, handler, httpanswer.Options{Bounds: httpanswer.Bounds{Read: apitest.ApiReadBound, Whole: listingAnswerWhole}})
	answer := apitest.ReadThroughBoundary(t, server, http.MethodGet, "/api/v1/issues?project=RDL")
	var listed []displaymodel.IssueSummary
	if answer.Status != http.StatusOK || json.Unmarshal(answer.Body, &listed) != nil || len(listed) != issues {
		t.Fatalf("a listing whose first fetches outlive the default answered %d with %d bytes after %s, want all %d issues", answer.Status, len(answer.Body), answer.Took, issues)
	}
	if answer.Took < 3*apitest.ApiReadBound {
		t.Fatalf("the paced listing took %s, under three defaults, so it does not show the declaration", answer.Took)
	}
}

func TestTheStreamedListingDeclaresMoreThanItsBoundAndItsRollback(t *testing.T) {
	t.Parallel()
	for _, setting := range []time.Duration{0, 300 * time.Second} {
		served := testserver.DirectServer(core.Deps{IssueStreamBound: setting})
		own := api.ServerIssueStreamBoundForTest(served)
		if got := api.ServerIssueStreamReadBoundForTest(served); got <= own+api.IssueListRollbackBoundForTest {
			t.Errorf("with DISPATCH_ISSUE_STREAM_BOUND at %s, the listing declares %s, not more than its %s bound and its %s rollback", setting, got, own, api.IssueListRollbackBoundForTest)
		}
	}
}
