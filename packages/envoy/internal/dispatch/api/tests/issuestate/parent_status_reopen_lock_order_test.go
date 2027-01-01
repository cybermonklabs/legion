//go:build testhooks

package issuestate_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAReopenBelowAnIssueAndAWriteThatLocksThatIssueEndWithoutADeadlock(t *testing.T) {
	t.Parallel()
	for _, peer := range []string{"rank move of X", "thread on X marked read"} {
		t.Run(peer, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig := newListedRuleRig(t)
			x := rig.FileIn(t, apitest.RuleProject, "X", "in_progress", "")
			c := rig.FileIn(t, apitest.RuleProject, "C", "done", x)
			var peerWrite func(handler http.Handler) *httptest.ResponseRecorder
			switch peer {
			case "rank move of X":
				y := rig.FileIn(t, apitest.RuleProject, "Y", "todo", "")
				peerWrite = func(handler http.Handler) *httptest.ResponseRecorder {
					return apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+x, map[string]any{
						"rank": map[string]string{"after": y},
					}, "alice")
				}
			default:
				root := apitest.CreateThreadComment(t, rig.Handler, x, map[string]any{"body": "Ready?"}, "alice")
				reply := apitest.SessionComment(t, rig.Handler, "/api/v1/issues/"+x+"/comments", map[string]any{"body": "Yes.", "reply_to": root.ID})
				peerWrite = func(handler http.Handler) *httptest.ResponseRecorder {
					return apitest.MarkThreadRead(t, handler, "alice", root.ID, reply.CreatedAt)
				}
			}
			reopen := func(handler http.Handler) *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+c, map[string]any{"status": "todo"}, "alice")
			}
			hold, err := rig.Database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the hold: %v", err)
			}
			defer hold.Rollback(ctx)
			if err := store.LockOwners(ctx, hold, store.IssueOwner(x)); err != nil {
				t.Fatalf("hold X's owner lock: %v", err)
			}
			start := func(name string, write func(http.Handler) *httptest.ResponseRecorder) <-chan *httptest.ResponseRecorder {
				handler, pid := testserver.OneConnectionHandler(t, rig.Deps)
				answered := make(chan *httptest.ResponseRecorder, 1)
				go func() { answered <- write(handler) }()
				t.Logf("waiting for %s (backend %d) to queue behind X's owner lock", name, pid())
				if response, early := storetest.WaitForQueuedBehind(t, hold, pid, answered); early {
					t.Fatalf("%s answered %d before it waited on the hold: %.300s", name, response.Code, response.Body.String())
				}
				return answered
			}
			reopenAnswer := start("the reopen", reopen)
			peerAnswer := start(peer, peerWrite)
			if err := hold.Commit(ctx); err != nil {
				t.Fatalf("commit the hold: %v", err)
			}
			for name, answered := range map[string]<-chan *httptest.ResponseRecorder{"the reopen": reopenAnswer, peer: peerAnswer} {
				response := testwait.Receive(t, name+" to answer", answered)
				if response.Code >= 500 {
					t.Errorf("%s answered %d: %.400s", name, response.Code, response.Body.String())
				}
			}
		})
	}
}
