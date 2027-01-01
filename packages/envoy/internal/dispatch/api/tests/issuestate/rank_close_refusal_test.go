//go:build testhooks

package issuestate_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func TestAnEqualMoveRefusedBesideAnEarlierReleaseSettlesNothingOfAClose(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour, BrowserPeers: true})
	documentService := deps.Docs.(*docs.Service)
	r := &apitest.CrossRankRig{T: t, H: handler, Db: database, Projects: map[string]bool{}}
	a, b := r.Issue("AA", "M", 1), r.Issue("BB", "M", 2)
	issue := apitest.CreateInteractionIssue(t, handler, "RCL", "A close refused with its move", apitest.RunCloseSpec)
	apitest.SeedExec(t, database, "the closed issue outside the run", `update issues set rank = 'z' where key = $1`, issue.Key)
	spec := apitest.ReadDecisionDocument(t, database, issue.Key, "spec")
	apitest.SettleIssue(t, documentService, issue.Key)
	testserver.AwaitSettled(t, database, spec.Id)

	const reworded = "Context, reworded in the browser"
	peer := apitest.ConnectBrowserPeer(t, documentService, spec.Id)
	testcleanup.Add(t, peer.Close)
	stored := apitest.StoredUpdateCount(t, database, spec.Id)
	peer.Edit(t, apitest.ReplaceFirstParagraph("Context", reworded))
	peer.Barrier(t)
	apitest.AwaitStoredUpdates(t, database, spec.Id, stored+1)
	apitest.AwaitOwedSettlement(t, database, spec.Id)

	if _, err := database.Pool.Exec(context.Background(), `insert into server_processes
		(instance, commit, dashboard_build, signing_keys, owner_lock_protocol, heartbeat_at)
		values (gen_random_uuid(), 'earlier-build', '', '{}', $1, now() + interval '1 hour')`, store.OwnerLockProtocol); err != nil {
		t.Fatal(err)
	}
	refused := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key,
		map[string]any{"status": "done", "rank": map[string]string{"after": a, "before": b}}, "alice")
	if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusConflict || code != "RANK_CONTENDED" {
		t.Fatalf("close with an equal move beside an earlier release: %d %s, want 409 RANK_CONTENDED", refused.Code, refused.Body)
	}
	if _, version := testserver.DocumentTexts(t, handler, spec.Id); strings.Contains(version, reworded) {
		t.Fatalf("the refused close saved the browser's update:\n%s", version)
	}
	apitest.AwaitOwedSettlement(t, database, spec.Id)
	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key, nil, "alice")
	if status := apitest.DecodeBody[model.Issue](t, read).Status; status == "done" {
		t.Fatalf("the refused close left %s done", issue.Key)
	}
}
