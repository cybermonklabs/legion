//go:build testhooks

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestANewAttemptWaitsAtMostTenMilliseconds(t *testing.T) {
	t.Parallel()
	for _, delay := range []time.Duration{0, 7 * time.Millisecond, 10 * time.Millisecond, time.Second} {
		t.Run(delay.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := server{hooks: serverHooks{writeAttemptDelay: func() time.Duration { return delay }}}
				var firstReturned time.Time
				runs := 0
				handler := testAttempt(&s, func(w http.ResponseWriter, r *http.Request) {
					runs++
					if runs == 1 {
						defer func() { firstReturned = time.Now() }()
						s.writeHandlerError(w, r, serializationFailure(r))
						return
					}
					if got, want := time.Since(firstReturned), min(delay, 10*time.Millisecond); got != want {
						t.Errorf("wait from return to retry = %v, want %v", got, want)
					}
					w.WriteHeader(204)
				})
				response := httptest.NewRecorder()
				handler(response, httptest.NewRequest(http.MethodPost, "/writes", nil))
				if runs != 2 || response.Code != 204 {
					t.Fatalf("ran %d times and answered %d", runs, response.Code)
				}
			})
		})
	}
}

func TestTheConflictHooksAreTestHooks(t *testing.T) {
	t.Parallel()
	hooks := []string{
		"POST /api/v1/writes/_test/conflicts",
		"DELETE /api/v1/writes/_test/conflicts/{id}",
		"GET /api/v1/writes/_test/attempts",
		"POST /api/v1/artifacts/_test/recovery-holds",
	}
	for _, enabled := range []bool{false, true} {
		mux := http.NewServeMux()
		lifetime, cancel := context.WithCancel(t.Context())
		s := register(mux, lifetime, Deps{TestHooks: TestHooks{Enabled: enabled}, Identity: identity.HeaderIdentity{People: unrecordedPeople{}}})
		testcleanup.Add(t, func() { cancel(); s.waitBackground() })
		for _, version := range []apiVersion{apiV1, apiV2} {
			index := versionPrefix(version)
			response := httptest.NewRecorder()
			mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, index, nil))
			if response.Code != http.StatusOK {
				t.Fatalf("index %s: %d %s", index, response.Code, response.Body.String())
			}
			var body struct {
				Routes []routeIndexEntry `json:"routes"`
				Items  []routeIndexEntry `json:"items"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			entries := body.Routes
			if version == apiV2 {
				entries = body.Items
			}
			listed := make(map[string]bool, len(entries))
			for _, entry := range entries {
				listed[entry.Method+" "+entry.Path] = true
			}
			for _, name := range hooks {
				method, path, _ := strings.Cut(name, " ")
				if version == apiV2 {
					path = testHookV2Pattern(path)
				}
				if listed[method+" "+path] != enabled {
					t.Errorf("index %s lists %s %s=%t with hooks enabled=%t",
						index, method, path, listed[method+" "+path], enabled)
				}
				requestPath := strings.ReplaceAll(path, "{id}", "example")
				refused := httptest.NewRecorder()
				mux.ServeHTTP(refused, httptest.NewRequest(method, requestPath, nil))
				want := http.StatusNotFound
				if enabled {
					want = http.StatusUnauthorized
				}
				if refused.Code != want {
					t.Errorf("%s %s with hooks enabled=%t: %d %s, want %d",
						method, requestPath, enabled, refused.Code, refused.Body.String(), want)
				}
			}
		}
	}
}
