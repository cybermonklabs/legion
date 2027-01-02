package routing

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
)

type claimedRefusal struct {
	Code    string `json:"code"`
	Error   string `json:"error"`
	Claimer string `json:"claimer"`
}

type plainRefusal struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

func TestAProblemIsWrittenAsTheRefusalItHolds(t *testing.T) {
	t.Parallel()
	refilling := NewProblem(http.StatusServiceUnavailable, "ENVOY_REFILLING", "refilling & busy",
		plainRefusal{Code: "ENVOY_REFILLING", Error: "refilling & busy"},
		http.Header{"Retry-After": {"7"}})
	claimed := NewProblem(http.StatusConflict, "ISSUE_CLAIMED", "claimed",
		claimedRefusal{Code: "ISSUE_CLAIMED", Error: "claimed", Claimer: "<someone>"},
		http.Header{
			"Www-Authenticate":      {`Bearer error="insufficient_scope", scope="write"`},
			"Cache-Control":         {"no-store"},
			"Dispatch-Text-Refusal": {"lone-cr"},
		})
	cases := []struct {
		name    string
		err     error
		status  int
		body    string
		headers http.Header
	}{
		{
			name:    "the plain body with Retry-After",
			err:     refilling,
			status:  http.StatusServiceUnavailable,
			body:    `{"code":"ENVOY_REFILLING","error":"refilling \u0026 busy"}` + "\n",
			headers: http.Header{"Retry-After": {"7"}},
		},
		{
			name:   "a route's fuller body with its headers",
			err:    claimed,
			status: http.StatusConflict,
			body:   `{"code":"ISSUE_CLAIMED","error":"claimed","claimer":"\u003csomeone\u003e"}` + "\n",
			headers: http.Header{
				"Www-Authenticate":      {`Bearer error="insufficient_scope", scope="write"`},
				"Cache-Control":         {"no-store"},
				"Dispatch-Text-Refusal": {"lone-cr"},
			},
		},
		{
			name:    "a wrapped problem",
			err:     fmt.Errorf("claim the issue: %w", refilling),
			status:  http.StatusServiceUnavailable,
			body:    `{"code":"ENVOY_REFILLING","error":"refilling \u0026 busy"}` + "\n",
			headers: http.Header{"Retry-After": {"7"}},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			mux := http.NewServeMux()
			api := humago.New(mux, huma.Config{
				OpenAPI: &huma.OpenAPI{Info: &huma.Info{Title: "problems", Version: "1"}},
				Formats: map[string]huma.Format{"application/json": {
					Marshal:   func(w io.Writer, v any) error { return json.NewEncoder(w).Encode(v) },
					Unmarshal: json.Unmarshal,
				}},
			})
			huma.Register(api, huma.Operation{OperationID: "refuse", Method: http.MethodGet, Path: "/refuse"},
				func(context.Context, *struct{}) (*struct{}, error) { return nil, c.err })

			for _, accept := range []string{"", "application/json", "application/problem+json"} {
				request := httptest.NewRequest(http.MethodGet, "/refuse", nil)
				if accept != "" {
					request.Header.Set("Accept", accept)
				}
				answer := httptest.NewRecorder()
				mux.ServeHTTP(answer, request)

				if answer.Code != c.status {
					t.Errorf("Accept %q: status %d, want %d", accept, answer.Code, c.status)
				}
				if got := answer.Header().Get("Content-Type"); got != "application/json" {
					t.Errorf("Accept %q: Content-Type %q, want application/json", accept, got)
				}
				for name, values := range c.headers {
					if got := answer.Header().Values(name); fmt.Sprint(got) != fmt.Sprint(values) {
						t.Errorf("Accept %q: %s %q, want %q", accept, name, got, values)
					}
				}
				if got := answer.Body.String(); got != c.body {
					t.Errorf("Accept %q: body %q, want %q", accept, got, c.body)
				}
			}
		})
	}
}

func TestAProblemCarriesItsCodeAndMessage(t *testing.T) {
	t.Parallel()
	problem := NewProblem(http.StatusNotFound, "NOT_FOUND", "not found", plainRefusal{Code: "NOT_FOUND", Error: "not found"}, nil)
	if problem.Error() != "not found" || problem.Code() != "NOT_FOUND" || problem.GetStatus() != http.StatusNotFound {
		t.Fatalf("problem = %q, %q, %d; want not found, NOT_FOUND, 404", problem.Error(), problem.Code(), problem.GetStatus())
	}
	if problem.GetHeaders() == nil {
		t.Fatal("a problem with no headers answers nil headers; want an empty set a writer can range over and add to")
	}
	if got, ok := problem.Body().(plainRefusal); !ok || got.Code != "NOT_FOUND" {
		t.Fatalf("problem body = %#v, want the plain refusal", problem.Body())
	}
}
