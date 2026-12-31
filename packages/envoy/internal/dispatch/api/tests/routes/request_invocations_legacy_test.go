//go:build testhooks

package routes_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestV1KeepsPlainKeysWhenInvocationHeadersArePresent(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := testserver.CreateTestIssue(t, handler, "INVLEG", "Legacy key semantics")
	target := "/api/v1/issues/" + issue + "/comments"
	body := map[string]any{"body": "A v1 plain keyed comment."}
	first := apitest.InvocationRequest(t, handler, http.MethodPost, target, body, "alice", "first-call", strings.Repeat("a", 64), "note")
	if first.Code != http.StatusCreated || apitest.Replayed(first) {
		t.Fatalf("first v1 write: %d %s", first.Code, first.Body)
	}
	again := apitest.InvocationRequest(t, handler, http.MethodPost, target, body, "alice", "other-call", "not-an-invocation-digest", "note")
	original, repeated := apitest.DecodeBody[model.Comment](t, first), apitest.DecodeBody[model.Comment](t, again)
	if again.Code != first.Code || !apitest.Replayed(again) || repeated.ID != original.ID ||
		repeated.Body != original.Body || !repeated.Author.SameAs(original.Author) {
		t.Fatalf("v1 stopped addressing its plain key: %d %s, want the original comment replay", again.Code, again.Body)
	}
	if apitest.CountRows(t, database, `select count(*) from comments where issue_key = $1`, issue) != 1 {
		t.Fatal("v1 invocation headers changed plain-key identity")
	}
	if apitest.CountRows(t, database, `select count(*) from request_invocations`) != 0 {
		t.Fatal("v1 unexpectedly bound invocation metadata")
	}
}
