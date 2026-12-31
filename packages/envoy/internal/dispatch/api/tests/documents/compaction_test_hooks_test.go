//go:build testhooks

package documents_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	apiMoveDocuments "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
)

func TestTheCompactionHooksAreMountedOnlyUnderTestHooks(t *testing.T) {
	t.Parallel()
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("enabled=%t", enabled), func(t *testing.T) {
			t.Parallel()
			handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{TestHooks: enabled, DocumentTestHooks: docs.TestHooks(enabled)})
			issue := apitest.CreateArtifactIssue(t, handler)
			document := testserver.CreateIssueDocument(t, handler, issue.Key, "compaction.md", "One stored document.\n")
			for _, version := range []string{"v1", "v2"} {
				base := "/api/v1/artifacts/" + document.ID + "/_test/"
				if version == "v2" {
					base = core.TestHookV2PatternForTest(base)
				}
				for _, request := range []struct {
					method, suffix string
					body           any
				}{
					{http.MethodPut, "compaction-pauses/after-fold", nil},
					{http.MethodGet, "compaction-pauses/after-fold?wait=1ms", nil},
					{http.MethodDelete, "compaction-pauses/after-fold", nil},
					{http.MethodPost, "compactions", map[string]any{}},
				} {
					login, want := "alice", http.StatusNotFound
					if enabled {
						login, want = "", http.StatusUnauthorized
					}
					answer := apitest.DispatchRequest(t, handler, request.method, base+request.suffix, request.body, login)
					if answer.Code != want {
						t.Fatalf("%s %s: status=%d body=%s, want %d", request.method, base+request.suffix, answer.Code, answer.Body.String(), want)
					}
				}
				if !enabled {
					continue
				}
				pause := base + "compaction-pauses/after-fold"
				if answer := apitest.DispatchRequest(t, handler, http.MethodPut, pause, nil, "alice"); answer.Code != http.StatusNoContent {
					t.Fatalf("arm compaction: %d %s", answer.Code, answer.Body.String())
				}
				for _, hold := range []int{-1, 60001} {
					answer := apitest.DispatchRequest(t, handler, http.MethodPost, base+"compactions", map[string]any{"hold_ms": hold}, "alice")
					if code, _ := testserver.RefusalOf(t, answer); answer.Code != http.StatusBadRequest || code != "DURATION_INPUT" {
						t.Fatalf("hold_ms=%d: status=%d body=%s, want 400 DURATION_INPUT", hold, answer.Code, answer.Body.String())
					}
				}
				if answer := apitest.DispatchRequest(t, handler, http.MethodGet, pause+"?wait=1ms", nil, "alice"); answer.Code != http.StatusOK || apitest.DecodeBody[apiMoveDocuments.WritePauseStateForTest](t, answer).Parked {
					t.Fatalf("an invalid hold changed the armed pause: %d %s", answer.Code, answer.Body.String())
				}
				if answer := apitest.DispatchRequest(t, handler, http.MethodDelete, pause, nil, "alice"); answer.Code != http.StatusOK {
					t.Fatalf("release compaction: %d %s", answer.Code, answer.Body.String())
				}
				if answer := apitest.DispatchRequest(t, handler, http.MethodPut, base+"compaction-pauses/misspelled", nil, "alice"); answer.Code != http.StatusBadRequest {
					t.Fatalf("an unknown pause point was accepted: %d %s", answer.Code, answer.Body.String())
				}
			}
		})
	}
}
