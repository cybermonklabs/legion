//go:build testhooks

package routes_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func writeRequest(t *testing.T, thing string, body []byte, login, key string, undeclared bool) *http.Request {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, "/test/"+thing+"/writes", bytes.NewReader(body))
	if undeclared {
		request.ContentLength = -1
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", login)
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	return request
}

type lookupRig struct {
	*testserver.KeyedRig
	flaky  *testserver.FlakyIdentity
	stored atomic.Int32
}

func newLookupRig(t *testing.T) *lookupRig {
	t.Helper()
	rig := &lookupRig{}
	rig.KeyedRig = testserver.NewKeyedRig(t, rig.Write)
	rig.flaky = &testserver.FlakyIdentity{Inner: api.ServerDepsForTest(rig.Server).Identity}
	api.ServerDepsForTest(rig.Server).Identity = rig.flaky
	return rig
}

func (rig *lookupRig) Write(_ int32, w http.ResponseWriter, r *http.Request) {
	if _, _, err := api.ServerOptionalActorForTest(rig.Server, r); err != nil {
		api.ServerWriteHandlerErrorForTest(rig.Server, w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusCreated, map[string]int32{"stored": rig.stored.Add(1)})
}

func TestAKeyedWriteNeverRunsUnkeyed(t *testing.T) {
	t.Parallel()
	t.Run("the caller lookup fails for a passing reason", func(t *testing.T) {
		t.Run("control", func(t *testing.T) {
			rig := newLookupRig(t)
			body, err := json.Marshal(map[string]any{"n": 2})
			if err != nil {
				t.Fatal(err)
			}
			request := writeRequest(t, "b", body, "alice", "", false)
			rig.flaky.Failures.Store(1)
			if _, _, err := api.ServerOptionalActorForTest(rig.Server, request); err == nil {
				t.Fatal("the layer's lookup should have failed")
			}
			response := httptest.NewRecorder()
			rig.Write(0, response, request)
			if response.Code != http.StatusCreated || rig.stored.Load() != 1 {
				t.Fatalf("status=%d stored=%d, want the unkeyed run to store", response.Code, rig.stored.Load())
			}
		})

		rig := newLookupRig(t)
		rig.flaky.Failures.Store(1)
		first := rig.Send(t, "a", map[string]any{"n": 1}, "alice", "lookup-1")
		if first.Code != http.StatusServiceUnavailable || rig.stored.Load() != 0 {
			t.Fatalf("first: status=%d stored=%d body=%s, want 503 and nothing stored", first.Code, rig.stored.Load(), first.Body.String())
		}
		resend := rig.Send(t, "a", map[string]any{"n": 1}, "alice", "lookup-1")
		if resend.Code != http.StatusCreated || apitest.Replayed(resend) || rig.stored.Load() != 1 {
			t.Fatalf("resend: status=%d replayed=%v stored=%d body=%s, want 201 run once", resend.Code, apitest.Replayed(resend), rig.stored.Load(), resend.Body.String())
		}
		again := rig.Send(t, "a", map[string]any{"n": 1}, "alice", "lookup-1")
		if again.Code != http.StatusCreated || !apitest.Replayed(again) || rig.stored.Load() != 1 {
			t.Fatalf("again: status=%d replayed=%v stored=%d, want the stored answer replayed", again.Code, apitest.Replayed(again), rig.stored.Load())
		}
	})

	for _, undeclared := range []bool{false, true} {
		name := "the declared body is past the route's limit"
		if undeclared {
			name = "a body that declared no length runs past the route's limit"
		}
		t.Run(name, func(t *testing.T) {
			body, err := json.Marshal(strings.Repeat("x", int(core.MaxJSONRequestBytesForTest)+1))
			if err != nil {
				t.Fatal(err)
			}
			t.Run("control", func(t *testing.T) {
				rig := testserver.NewKeyedRig(t, testserver.AnswerRun)
				response := httptest.NewRecorder()
				rig.Handler.ServeHTTP(response, writeRequest(t, "a", body, "alice", "", undeclared))
				if rig.Runs.Load() != 1 {
					t.Fatalf("handler runs=%d status=%d, want the unkeyed write to run", rig.Runs.Load(), response.Code)
				}
			})

			rig := testserver.NewKeyedRig(t, testserver.AnswerRun)
			response := httptest.NewRecorder()
			rig.Handler.ServeHTTP(response, writeRequest(t, "a", body, "alice", "big-1", undeclared))
			if response.Code != http.StatusRequestEntityTooLarge || rig.Runs.Load() != 0 {
				t.Fatalf("keyed: status=%d handler runs=%d body=%s, want 413 and no run", response.Code, rig.Runs.Load(), response.Body.String())
			}
		})
	}
}
