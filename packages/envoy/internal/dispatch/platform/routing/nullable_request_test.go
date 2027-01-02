package routing

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
)

type nullableRequestPart struct {
	Branch string                `json:"branch" required:"true" maxLength:"5"`
	Depth  int                   `json:"depth" minimum:"0"`
	Later  *nullableRequestChild `json:"later" required:"true" ornull:"true"`
	Note   *string               `json:"note"`
}

type nullableRequestChild struct {
	Count int `json:"count" required:"true" minimum:"0"`
}

type nullableRequestInput struct {
	Chain
	Body struct {
		Optional *nullableRequestPart `json:"optional" required:"true" ornull:"true"`
		Required *nullableRequestPart `json:"required" required:"true"`
	}
}

func TestANullableRequestObjectKeepsItsNestedChecksAndOtherFields(t *testing.T) {
	handled := 0
	handler := serveRead(t, false, Bind(Operation[nullableRequestInput, struct{}]{
		Huma:   huma.Operation{Method: http.MethodPost, Path: "/nullable-object"},
		Policy: Policy{Versions: OnlyV2},
	}, func(_ context.Context, in *nullableRequestInput) (*struct{}, error) {
		handled++
		if in.Body.Required == nil {
			t.Error("the required object reached the handler as nil")
		}
		return &struct{}{}, nil
	}, Hooks{}))
	for _, test := range []struct {
		name, body, code, location string
		status                     int
	}{
		{"null", `{"optional":null,"required":{"branch":"main","later":null}}`, "", "", http.StatusNoContent},
		{"an object", `{"optional":{"branch":"main","depth":1,"later":null},"required":{"branch":"main","later":null}}`, "", "", http.StatusNoContent},
		{"nullable children", `{"optional":{"branch":"main","later":null,"note":null},"required":{"branch":"main","later":null}}`, "", "", http.StatusNoContent},
		{"a missing object", `{"required":{"branch":"main","later":null}}`, "INVALID_INPUT", "body", http.StatusBadRequest},
		{"a nested member missing", `{"optional":{"later":null},"required":{"branch":"main","later":null}}`, "INVALID_INPUT", "body.optional", http.StatusBadRequest},
		{"a nested value of another type", `{"optional":{"branch":2,"later":null},"required":{"branch":"main","later":null}}`, "INVALID_INPUT", "body.optional.branch", http.StatusBadRequest},
		{"a null required nested value", `{"optional":{"branch":null,"later":null},"required":{"branch":"main","later":null}}`, "INVALID_INPUT", "body.optional.branch", http.StatusBadRequest},
		{"a nested text over its limit", `{"optional":{"branch":"longer","later":null},"required":{"branch":"main","later":null}}`, "CAP_EXCEEDED", "body.optional.branch", http.StatusBadRequest},
		{"a nested number below its bound", `{"optional":{"branch":"main","depth":-1,"later":null},"required":{"branch":"main","later":null}}`, "INVALID_INPUT", "body.optional.depth", http.StatusBadRequest},
		{"a null required grandchild", `{"optional":{"branch":"main","later":{"count":null}},"required":{"branch":"main","later":null}}`, "INVALID_INPUT", "body.optional.later.count", http.StatusBadRequest},
		{"the same type in a non-nullable field", `{"optional":null,"required":null}`, "INVALID_INPUT", "body.required", http.StatusBadRequest},
		{"a null required child before a capped sibling", `{"optional":{"branch":null,"later":null},"required":{"branch":"longer","later":null}}`, "INVALID_INPUT", "body.optional.branch", http.StatusBadRequest},
	} {
		t.Run(test.name, func(t *testing.T) {
			before := handled
			answer := sendRead(handler, "/api/v2/nullable-object", test.body, nil)
			if answer.Code != test.status {
				t.Fatalf("answered %d %s, want %d", answer.Code, answer.Body, test.status)
			}
			if test.code == "" {
				if handled != before+1 {
					t.Error("the accepted request did not reach the handler once")
				}
				return
			}
			var refusal struct{ Code, Error string }
			if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil {
				t.Fatal(err)
			}
			if refusal.Code != test.code || !strings.HasPrefix(refusal.Error, test.location+":") || handled != before {
				t.Errorf("answered %+v and ran the handler %d times, want %s at %s and no handler", refusal, handled-before, test.code, test.location)
			}
		})
	}
}
