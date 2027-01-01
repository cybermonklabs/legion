//go:build testhooks

package documents_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// An approval request reads the document's approval twice inside its own transaction, once
// before and once after it opens or renews the ask, each a batch on that transaction
// (QueueApprovals). Run in two concurrent waves, one on documents of their own
// and one on a single document, every request finishes, none fails, each document is left
// awaiting its one open request, and the transactions give every connection back. What one
// request answers in sequence - 201 for the first, 200 for a repeat - is reviews_test.go's
// (TestApprovalRequestOpensAnAskWhoseAnswerPinsAReviewToTheDocumentVersion).
func TestApprovalRequestsSentAtOnceReadTheirApprovalInTheirTransaction(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewInteractionServer(t, func(database *store.Store) docs.API {
		documents := docs.New(docs.Deps{Store: database, Settle: time.Hour})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documents) })
		return documents
	})
	first := apitest.CreateInteractionIssue(t, handler, "APPR", "Approve the first", "A spec")
	documents := []string{first.PrimaryArtifactID}
	for range 7 {
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "APPR", "title": "Approve another", "spec": "A spec", "force": true,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create issue: status=%d body=%s", response.Code, response.Body.String())
		}
		documents = append(documents, apitest.DecodeBody[struct {
			PrimaryArtifactID string `json:"primary_artifact_id"`
		}](t, response).PrimaryArtifactID)
	}
	request := func(artifactID string) int {
		return apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+artifactID+"/approval-requests",
			map[string]any{"actor": apitest.SessionActor()}).Code
	}
	atOnce := func(targets []string) []int {
		t.Helper()
		statuses := make([]int, len(targets))
		var started, finished sync.WaitGroup
		started.Add(1)
		for index, artifactID := range targets {
			finished.Add(1)
			go func() {
				defer finished.Done()
				started.Wait()
				statuses[index] = request(artifactID)
			}()
		}
		done := make(chan struct{})
		go func() { finished.Wait(); close(done) }()
		started.Done()
		testwait.Receive(t, "every approval request sent at once to answer", done)
		return statuses
	}

	for index, code := range atOnce(documents) {
		if code != http.StatusCreated {
			t.Fatalf("request %d on its own document: status=%d, want 201", index, code)
		}
	}
	same := make([]string, 16)
	for index := range same {
		same[index] = documents[1]
	}
	for index, code := range atOnce(same) {
		if code != http.StatusOK {
			t.Fatalf("request %d on one document: status=%d, want 200", index, code)
		}
	}
	for _, artifactID := range documents {
		if got := apitest.ReadApproval(t, handler, artifactID); got.Approval == nil || got.Approval.State != "awaiting" || got.Approval.AskID == nil {
			t.Fatalf("document %s approval = %#v, want awaiting its open request", artifactID, got.Approval)
		}
	}
	testwait.Returns(t, "the display-tree stores that the answers detached to end", api.ServerDetachedForTest(served).Wait)
	if use := database.Pool.Use(); use.InUse != 0 {
		t.Fatalf("connections still in use after every request answered: %d", use.InUse)
	}
}

func countedApprovalRequest(t *testing.T, handler http.Handler, mount, artifactID string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]any{"actor": apitest.SessionActor()})
	if err != nil {
		t.Fatalf("encode the approval request: %v", err)
	}
	ctx := context.WithValue(context.Background(), apitest.CountedRead{}, true)
	request := httptest.NewRequestWithContext(ctx, http.MethodPost,
		mount+"/artifacts/"+artifactID+"/approval-requests", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer agent-token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// TestApprovalRequestsCostAtMostTwentyFourRoundTrips counts a batch as one trip, regardless of its
// statements, and excludes the sight gate's viewer resolution and the sign-in lookup. The count
// includes detached display-tree stores, so it waits for them before reading the counter.
func TestApprovalRequestsCostAtMostTwentyFourRoundTrips(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			approvalRequestsCostAtMostTwentyFourRoundTrips(t, "/api/"+version)
		})
	}
}

func approvalRequestsCostAtMostTwentyFourRoundTrips(t *testing.T, mount string) {
	t.Helper()
	database := storetest.Open(t)
	counter := &testserver.RoundTrips{}
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store:    traced,
		Identity: apitest.HeaderIdentity(database),
		Settle:   time.Hour,
	})
	first := apitest.CreateInteractionIssue(t, handler, "APPRC", "Warm the session record", "A spec")
	another := func(title string) model.Issue {
		t.Helper()
		created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
			"project": "APPRC", "title": title, "spec": "A spec",
		}, "alice")
		apitest.RequireTaken(t, "create the issue "+title, created, http.StatusCreated)
		return apitest.DecodeBody[model.Issue](t, created)
	}
	second, third := another("Count the request"), another("Repeat the request")
	if err := store.EnsureTextTreePartition(context.Background(), traced.Pool, pmdoc.DisplayTreeVersionNow()); err != nil {
		t.Fatalf("make the partition of display-tree version %d: %v", pmdoc.DisplayTreeVersionNow(), err)
	}
	measure := func(label, artifactID string) []string {
		t.Helper()
		counter.Take()
		response := countedApprovalRequest(t, handler, mount, artifactID)
		api.ServerDetachedForTest(served).Wait()
		counted := apitest.WithoutViewerResolve(t, counter.Take())
		if response.Code != http.StatusCreated {
			t.Fatalf("%s request approval: status=%d body=%s", label, response.Code, response.Body.String())
		}
		return counted
	}

	firstTrips := measure("first", first.PrimaryArtifactID)
	secondTrips := measure("second", second.PrimaryArtifactID)
	thirdTrips := measure("third", third.PrimaryArtifactID)
	const ceiling, firstUseBound = 24, 7
	if len(secondTrips) > ceiling {
		t.Fatalf("the second approval request made %d round trips, want at most %d:\n%s",
			len(secondTrips), ceiling, strings.Join(apitest.RoundTripLines(secondTrips), "\n"))
	}
	if extra := len(firstTrips) - len(secondTrips); extra > firstUseBound {
		t.Fatalf("the session's first approval request made %d round trips (%d more than the second's %d), want at most %d more:\n%s",
			len(firstTrips), extra, len(secondTrips), firstUseBound, strings.Join(apitest.RoundTripLines(firstTrips), "\n"))
	}
	if len(thirdTrips) != len(secondTrips) {
		t.Fatalf("the third approval request made %d round trips and the second %d; want the same once the session is remembered:\n%s",
			len(thirdTrips), len(secondTrips), strings.Join(apitest.RoundTripLines(thirdTrips), "\n"))
	}
}
