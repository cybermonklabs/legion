//go:build testhooks

package asks_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func hideProject(t *testing.T, database *store.Store, project string) {
	t.Helper()
	apitest.SeedExec(t, database, "make "+project+" private", `update projects set owner = 'alice', visibility = 'private' where key = $1`, project)
}

func requireFullQueueNamesNothing(
	t *testing.T, database *store.Store, busy store.Owner, hidden []string, write func() *httptest.ResponseRecorder,
) {
	t.Helper()
	ctx, leave := context.WithCancel(testwait.Context(t))
	lock := func(ctx context.Context) (pgx.Tx, error) {
		return database.Pool.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error { return store.LockOwner(ctx, tx, busy) })
	}
	held, err := lock(ctx)
	if err != nil {
		leave()
		t.Fatalf("hold %s: %v", busy.LockKey(), err)
	}
	requests := database.Pool.TurnLimits().Requests
	ended := make(chan struct{}, requests)
	testcleanup.Add(t, func() {
		leave()
		_ = held.Rollback(context.Background())
		for range requests {
			testwait.ReceiveInCleanup(t, "a request of the full queue to end", ended)
		}
	})
	for range requests {
		go func() {
			if tx, err := lock(store.WithTurnRequest(ctx)); err == nil {
				_ = tx.Rollback(context.Background())
			}
			ended <- struct{}{}
		}()
	}
	testwait.Until(t, fmt.Sprintf("%d requests to wait for %s", requests, busy.LockKey()), func() (int, bool) {
		waiting := database.Pool.WritersInMemoryForTest()
		return waiting, waiting == requests
	})

	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- write() }()
	response := testwait.Receive(t, "the write behind the full queue to answer", answered)
	answer, err := httputil.DumpResponse(response.Result(), true)
	if err != nil {
		t.Fatalf("read the whole answer: %v", err)
	}
	if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusTooManyRequests || code != "EDIT_QUEUE_FULL" {
		t.Fatalf("the write behind %d requests answers %s, want 429 EDIT_QUEUE_FULL", requests, answer)
	}
	for _, name := range hidden {
		if strings.Contains(string(answer), name) {
			t.Errorf("the refusal names %q, which its caller may not see:\n%s", name, answer)
		}
	}
}

func TestAFullQueueDoesNotNameTheHiddenIssueOfAPlansHolder(t *testing.T) {
	t.Parallel()
	const replaced = "The paragraph to replace."
	rig := newPlanHolderRig(t, replaced)
	suggestion := apitest.CreateThreadComment(t, rig.Handler, rig.Issue.Key, map[string]any{
		"body": "Use the revised phrase.", "anchor": map[string]string{"artifact": rig.plan.Slug, "quote": replaced},
		"suggestion": map[string]string{"replace_with": "The suggested paragraph."},
	}, "alice").ID
	project := rig.Project(t)
	elsewhere := rig
	elsewhere.Daemon = testserver.OutageByItsDaemon(t, rig.RouteTour, project, nil).As
	holder := elsewhere.activate(t, rig.IssueIn(t, project).Key)
	elsewhere.take(t, holder)
	hideProject(t, rig.Database, project)
	apitest.WantStatus(t, "bob does not see the issue of the plan's holder",
		apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/issues/"+holder.issue, nil, "bob"), http.StatusNotFound)

	requireFullQueueNamesNothing(t, rig.Database, store.IssueOwner(holder.issue), []string{project, "A second toured issue"}, func() *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/comments/"+suggestion+"/accept", nil, "bob")
	})
	if stored := apitest.StoredDocumentText(t, rig.Database, rig.plan.ID); !strings.Contains(stored, replaced) {
		t.Errorf("the plan after the refused accept = %q, want it to hold %q", stored, replaced)
	}
}

func TestAFullQueueDoesNotNameTheHiddenProjectOfAnIssueThatWaits(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	blocker, project := tour.Issue(t).Key, tour.Project(t)
	waits := tour.IssueIn(t, project).Key
	apitest.WantStatus(t, "make the issue of the other project wait", apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, "/api/v1/issues/"+waits,
		map[string]any{"blocked_by": []string{blocker}}, "alice"), http.StatusOK)
	hideProject(t, tour.Database, project)
	apitest.WantStatus(t, "bob does not see the issue that waits",
		apitest.DispatchRequest(t, tour.Handler, http.MethodGet, "/api/v1/issues/"+waits, nil, "bob"), http.StatusNotFound)
	before := apitest.ReadIssue(t, tour.Handler, blocker, "alice").Status

	requireFullQueueNamesNothing(t, tour.Database, store.ProjectOwner(project), []string{project, "A second toured issue"}, func() *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, "/api/v1/issues/"+blocker, map[string]any{"status": "in_progress"}, "bob")
	})
	if after := apitest.ReadIssue(t, tour.Handler, blocker, "alice").Status; after != before {
		t.Errorf("the refused write changed the status from %s to %s", before, after)
	}
}

func TestAFullQueueDoesNotNameTheHiddenDocumentOfAnUnsubscribeRequest(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{})
	testserver.SeedProject(t, rig, apitest.BrokerTestProject, "The project of the token")
	document := testserver.SeedProject(t, rig, apitest.PrivateTestProject, "Undisclosed").Document
	testserver.AwaitSettled(t, rig.Database, document)
	hideProject(t, rig.Database, apitest.PrivateTestProject)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-session-of-one-project"
	live := apitest.LiveNamedToken(caller.Jkt)
	live.Projects = []string{apitest.BrokerTestProject}
	rig.Broker.Says(token, live)
	alice := model.Actor{Kind: "user", ID: "alice"}
	request := testserver.SeedUnsubscribeEvent(t, rig.Database, core.DocumentOwnerForTest(document), "subscription.remove_requested", alice, map[string]any{
		"session_id": apitest.BrokerTestSession, "by": alice, "topics": []string{"notifications.dispatch.document.PRIV.notes.>"},
	}, time.Time{})
	apitest.WantStatus(t, "the session does not see the document",
		rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v1/artifacts/"+document, token, nil)), http.StatusNotFound)

	report := "/api/v2/agents/" + apitest.BrokerTestSession + "/unsubscribe-requests/" + events.EnvelopeEventID(request.ID) + "/report"
	requireFullQueueNamesNothing(t, rig.Database, store.ArtifactOwner(document), []string{apitest.PrivateTestProject, "notes", document}, func() *httptest.ResponseRecorder {
		return rig.Serve(caller.Presenting(t, http.MethodPut, report, token, nil))
	})
}
