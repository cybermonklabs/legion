//go:build testhooks

package checks_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/results"
)

// A result names a check of its issue or of an issue above it. A move of the recording issue
// after the write has resolved the check, and before it holds the issue's lock, is read again
// under the lock: the write is refused as an unknown check and stores nothing, for a check node and
// for a block of a document.
func TestAResultOfAnIssueMovedWhileItsWriteWaitsIsRefused(t *testing.T) {
	t.Parallel()
	for _, check := range []struct {
		name, project string
		declare       func(rig checkNodeRig) string
	}{
		{"a check node", "CNMVN", func(rig checkNodeRig) string {
			return rig.check(rig.issue, afterMergeWords, rig.requirement(rig.issue), map[string]string{"when": "after_merge"}).Address
		}},
		{"a block of a document", "CNMVB", func(rig checkNodeRig) string {
			apitest.UploadDocument(rig.t, rig.handler, "/api/v1/issues/"+rig.issue, "verification.md", apitest.TwoChecks)
			return "k2"
		}},
	} {
		t.Run(check.name, func(t *testing.T) {
			t.Parallel()
			rig := newCheckNodeRig(t, check.project, testserver.TestServerOptions{})
			body := apitest.ResultBody(check.declare(rig), "pass", apitest.HeadCommit, nil)
			child := rig.childIssue(rig.issue, "Recording issue")
			other := rig.siblingIssue("New parent")
			rig.recorded(child, body)
			moves := 0
			move := func() {
				if moves++; moves > 1 {
					return
				}
				moved := apitest.DispatchRequest(t, rig.handler, http.MethodPatch, "/api/v2/issues/"+child, map[string]any{"parent": other}, "alice")
				if moved.Code != http.StatusOK {
					t.Fatalf("move %s under %s: status=%d body=%s", child, other, moved.Code, moved.Body.String())
				}
			}
			waiting := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				rig.handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), results.CheckResolvedHookForTest{}, move)))
			})
			response := apitest.DispatchRequest(t, waiting, http.MethodPost, "/api/v2/issues/"+child+"/results", body, "alice")
			if moves == 0 {
				t.Fatalf("the write never waited for its lock: status=%d body=%s", response.Code, response.Body.String())
			}
			if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != "UNKNOWN_CHECK" {
				t.Errorf("a result whose issue moved away from the check's issue while it waited: status=%d body=%s, want 400 UNKNOWN_CHECK",
					response.Code, response.Body.String())
			}
			if stored := apitest.CountRows(t, rig.database, `select count(*) from check_results where issue_key = $1`, child); stored != 1 {
				t.Errorf("%s holds %d results, want the one recorded before the move", child, stored)
			}
		})
	}
}
