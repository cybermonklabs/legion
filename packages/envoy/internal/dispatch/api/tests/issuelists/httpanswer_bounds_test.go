//go:build testhooks

package issuelists_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
)

// TestAStreamedListingWithNoBoundSetEndsAtTheDefault130Seconds holds the production bound of the
// streamed issue listing beside the answer boundary's own (httpanswer's TestProductionAnswerBounds):
// a server whose Deps.IssueStreamBound is zero ends each listing 130 s after its start.
func TestAStreamedListingWithNoBoundSetEndsAtTheDefault130Seconds(t *testing.T) {
	t.Parallel()
	if issues.DefaultIssueStreamBound != 130*time.Second {
		t.Fatalf("DefaultIssueStreamBound = %s, want 130s", issues.DefaultIssueStreamBound)
	}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	if served.Deps.IssueStreamBound != 0 {
		t.Fatalf("the test server sets IssueStreamBound %s, want it unset", served.Deps.IssueStreamBound)
	}
	seedSmallStreamIssues(t, database, "BND", 1)
	deadlines := make(chan time.Time, 1)
	setIssueStreamBeforeFetch(served, func(ctx context.Context, _ int, _ pgx.Tx) error {
		deadline, _ := ctx.Deadline()
		select {
		case deadlines <- deadline:
		default:
		}
		return errors.New("the listing's bound is read")
	})
	request := httptest.NewRequest(http.MethodGet, "/api/v1/issues?project=BND", nil)
	request.Header.Set("X-Dispatch-User", "alice")
	before := time.Now()
	handler.ServeHTTP(httptest.NewRecorder(), request)
	after := time.Now()
	select {
	case deadline := <-deadlines:
		if deadline.Before(before.Add(130*time.Second)) || deadline.After(after.Add(130*time.Second)) {
			t.Fatalf("the listing ends at %s, %s after its request was sent, want 130 s", deadline, deadline.Sub(before))
		}
	default:
		t.Fatal("the listing reached no fetch, so its bound was not read")
	}
}
