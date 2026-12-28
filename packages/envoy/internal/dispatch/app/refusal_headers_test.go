package app_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type (
	refusalInput  = routing.In[struct{}, struct{}]
	refusalOutput struct{ Body struct{} }
)

// refusingModule serves one typed read, which fails with the error of refusals that its path names.
func refusingModule(refusals map[string]error) app.Module {
	read := routing.Declare(routing.NewSet("refusing", routing.Policy{Resource: "refusals"}), routing.Operation[refusalInput, refusalOutput]{
		Huma: huma.Operation{Method: http.MethodGet, Path: "/scratch/refusals/{name}", Description: "Fail as the path says."},
		Policy: routing.Policy{
			Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightDeployment, Kind: routing.KindItem, Key: "{name}",
			Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		},
		Answers: routing.AnswerSet{Status: http.StatusOK, Response: struct{}{}},
	})
	return app.Module{Name: "refusing", Build: func(api.Deps) app.Built {
		return app.Built{Operations: []routing.Binding{routing.Bind(read, func(_ context.Context, in *refusalInput) (*refusalOutput, error) {
			return nil, refusals[in.Path("name")]
		}, routing.Hooks{})}}
	}}
}

// TestAHandlersHeadersReachTheAnswerOfItsError sends requests that a typed handler fails with
// huma.ErrorWithHeaders around its error: the refusal is the one the error alone gets, a coded one
// or a fault's 500, with the handler's headers beside the refusal's own, and with the handler's in
// place of the refusal's where both give one.
func TestAHandlersHeadersReachTheAnswerOfItsError(t *testing.T) {
	t.Parallel()
	noStore := http.Header{"Cache-Control": {"no-store"}}
	unavailable := &routing.CodeError{Code: apicode.EnvoyUnavailable, Message: "busy", RetryAfter: 9}
	fault := fmt.Errorf("read the paint: %w", &pgconn.PgError{Code: "57P01", Message: "terminating connection"})
	server := apptest.New(t, apptest.WithModule(refusingModule(map[string]error{
		"coded":   huma.ErrorWithHeaders(routing.Errorf(apicode.InvalidQuery, "no such shade"), noStore),
		"fault":   huma.ErrorWithHeaders(fault, noStore),
		"own":     huma.ErrorWithHeaders(unavailable, noStore),
		"instead": huma.ErrorWithHeaders(unavailable, http.Header{"Retry-After": {"3"}}),
	})))
	for _, sent := range []struct {
		name   string
		status int
		body   string
		header http.Header
	}{
		{"coded", http.StatusBadRequest, `{"code":"INVALID_QUERY","error":"no such shade"}`, http.Header{"Cache-Control": {"no-store"}, "Retry-After": nil}},
		{"fault", http.StatusInternalServerError, `{"code":"INTERNAL","error":"internal server error"}`, http.Header{"Cache-Control": {"no-store"}, "Retry-After": nil}},
		{"own", http.StatusServiceUnavailable, `{"code":"ENVOY_UNAVAILABLE","error":"busy"}`, http.Header{"Cache-Control": {"no-store"}, "Retry-After": {"9"}}},
		{"instead", http.StatusServiceUnavailable, `{"code":"ENVOY_UNAVAILABLE","error":"busy"}`, http.Header{"Cache-Control": nil, "Retry-After": {"3"}}},
	} {
		for _, version := range []int{1, 2} {
			request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, fmt.Sprintf("/api/v%d/scratch/refusals/%s", version, sent.name), nil)
			request.Header.Set(identity.UserHeader, "alice")
			answer := httptest.NewRecorder()
			server.Mux.ServeHTTP(answer, request)
			if answer.Code != sent.status || answer.Body.String() != sent.body+"\n" {
				t.Errorf("%s at /api/v%d answered %d %s, want %d %s", sent.name, version, answer.Code, answer.Body, sent.status, sent.body)
			}
			for name, want := range sent.header {
				if got := answer.Header().Values(name); !slices.Equal(got, want) {
					t.Errorf("%s at /api/v%d answered %s %q, want %q", sent.name, version, name, got, want)
				}
			}
		}
	}
}
