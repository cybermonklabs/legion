//go:build testhooks

package routes_test

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

func testCommandSignInReplays(t *testing.T) {
	for _, tc := range []struct {
		name, pattern string
		ended         bool
		// emptyIsNone is a route that reads an empty body as no body. The old reversal refuses each reader that is sent.
		emptyIsNone bool
	}{
		{"plan-review", "/going-runs/{id}/plan-review", false, false},
		{"reversal", "/going-runs/{id}/reversal", true, false},
		{"plan-review at its own address", "/assistant-runs/{id}/plan-review", false, true},
		{"reversal at its own address", "/assistant-runs/{id}/reversal", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, tokenFirst := range []bool{true, false} {
				order := "signed-in-first"
				if tokenFirst {
					order = "token-first"
				}
				t.Run(order, func(t *testing.T) {
					tour, signed := testserver.CommandTourRun(tc.ended)(t, apptest.RegisterModules)
					route := tour.RequireMounted(t, http.MethodPut, tc.pattern)
					token := refusalCommandPersonalToken(t, tour, signed)
					key := uuid.NewString()
					refuseToken := func() {
						t.Helper()
						response := tour.Send(t, route, token, key)
						if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusForbidden ||
							code != apicode.OAuthScopeRequired.Name() || apitest.Replayed(response) {
							t.Fatalf("personal token: status=%d body=%s replayed=%v, want a fresh 403 %s",
								response.Code, response.Body.String(), apitest.Replayed(response), apicode.OAuthScopeRequired.Name())
						}
					}
					if tokenFirst {
						refuseToken()
						var claimed bool
						if err := tour.Database.Pool.QueryRow(t.Context(), `select exists (
							select 1 from request_keys where idempotency_key = $1
						)`, key).Scan(&claimed); err != nil || claimed {
							t.Fatalf("a token refusal must leave the key unclaimed: claimed=%v, err=%v", claimed, err)
						}
					}
					first := tour.Send(t, route, signed, key)
					if first.Code != http.StatusOK || apitest.Replayed(first) {
						t.Fatalf("signed-in write: status=%d body=%s replayed=%v, want a fresh 200",
							first.Code, first.Body.String(), apitest.Replayed(first))
					}
					events := tour.EventCount(t, "", "")
					if !tokenFirst {
						refuseToken()
					}
					if tc.ended && !tokenFirst {
						sending := tour.Request(t, route, signed, key)
						sending.Body = io.NopCloser(strings.NewReader(""))
						bad := tour.Serve(sending)
						if tc.emptyIsNone {
							if bad.Code != http.StatusOK || !apitest.Replayed(bad) {
								t.Fatalf("reversal with an empty supplied reader: status=%d body=%s replayed=%v, want the kept 200",
									bad.Code, bad.Body.String(), apitest.Replayed(bad))
							}
						} else if code, _ := testserver.RefusalOf(t, bad); bad.Code != http.StatusBadRequest ||
							code != apicode.GoingPlanReviewInput.Name() || apitest.Replayed(bad) {
							t.Fatalf("reversal with an empty supplied reader: status=%d body=%s replayed=%v, want a fresh 400 %s",
								bad.Code, bad.Body.String(), apitest.Replayed(bad), apicode.GoingPlanReviewInput.Name())
						}
					}
					again := tour.Send(t, route, signed, key)
					if again.Code != first.Code || !apitest.Replayed(again) || again.Body.String() != first.Body.String() {
						t.Fatalf("signed-in replay: status=%d body=%s replayed=%v, want first 200 body %s replayed",
							again.Code, again.Body.String(), apitest.Replayed(again), first.Body.String())
					}
					if after := tour.EventCount(t, "", ""); after != events {
						t.Fatalf("refusals and signed-in replay appended %d events, want none", after-events)
					}
				})
			}
		})
	}
}
