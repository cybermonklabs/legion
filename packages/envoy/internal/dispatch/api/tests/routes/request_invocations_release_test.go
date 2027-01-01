//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestInvocationDigestRemainsBoundAfterAReleasedStep(t *testing.T) {
	t.Parallel()
	rig := testserver.NewKeyedRig(t, testserver.AnswerRun)
	mux := rig.V2Writes(func(w http.ResponseWriter, r *http.Request) {
		if rig.Runs.Add(1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusCreated)
	})
	send := func(digest string) *httptest.ResponseRecorder {
		return apitest.InvocationRequest(t, mux, http.MethodPost, "/api/v2/test/a/writes", nil, "alice", "released-call", digest, "step")
	}
	if first := send(strings.Repeat("a", 64)); first.Code != http.StatusInternalServerError {
		t.Fatalf("first step: %d %s, want 500", first.Code, first.Body)
	}
	if apitest.CountRows(t, rig.Database, `select count(*) from request_keys`) != 0 || apitest.CountRows(t, rig.Database, `select count(*) from request_invocation_steps`) != 0 {
		t.Fatal("an uncommitted failed step retained its request key or membership")
	}
	if other := send(strings.Repeat("b", 64)); other.Code != http.StatusUnprocessableEntity {
		t.Fatalf("released step lost the invocation digest binding: %d %s", other.Code, other.Body)
	}
	if again := send(strings.Repeat("a", 64)); again.Code != http.StatusCreated || apitest.Replayed(again) || rig.Runs.Load() != 2 {
		t.Fatalf("same-digest retry after release: %d %s runs=%d", again.Code, again.Body, rig.Runs.Load())
	}
}
