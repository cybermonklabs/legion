//go:build testhooks

package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type scratchOrder struct {
	Kind string `json:"kind" required:"true" enum:"sketch,mural"`
}

type orderInput struct {
	routing.Chain
	Body scratchOrder
}

type takenOrder struct {
	Kind string `json:"kind" enum:"sketch,mural"`
}

type orderOutput struct{ Body takenOrder }

// TestAValueOfTheBodyHasACallerRuleOfItsOwn serves a write that each signed-in caller makes, and whose kind
// mural only a person's own sign-in or personal token makes, for the deployment. A session's mural is refused
// with that rule's code, and that of a session of one project with the code of the scope, before its handler
// runs and before its key is claimed. A body that names the kind twice is none of the two.
func TestAValueOfTheBodyHasACallerRuleOfItsOwn(t *testing.T) {
	t.Parallel()
	set := routing.NewSet("orders", routing.Policy{Resource: "scratch-orders", Key: "{id}", Versions: routing.OnlyV2})
	operation := routing.Declare(set, routing.Operation[orderInput, orderOutput]{
		Huma: huma.Operation{Method: http.MethodPost, Path: "/scratch-orders", Description: "Order a sketch or a mural.", DefaultStatus: http.StatusCreated},
		Policy: routing.Policy{
			Kind: routing.KindCollection, Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightOwn, Scope: routing.ScopeSession,
			Authorities: []routing.AuthorityRule{
				{Where: routing.AuthorityWhere{In: routing.PartBody, Name: "kind"}, Value: "mural",
					Caller: routing.Caller{Kind: routing.CallerPersonalCredential}, Scope: routing.ScopeDeployment},
			},
			Refusals: []apicode.Refusal{
				{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown},
				{Condition: apicode.RunCredentialNotPersonal, Code: apicode.RunNeedsPersonCredential},
				{Condition: apicode.RunStartWithoutPersonScope, Code: apicode.OAuthScopeRequired},
			},
		},
	})
	var runs atomic.Int32
	take := func(ctx context.Context, in *orderInput) (*orderOutput, error) {
		runs.Add(1)
		if _, granted := ctx.Value(core.RunGrantKey{}).(core.GoingGrant); granted != (in.Body.Kind == "mural") {
			return nil, errors.New("the handler of a mural has the grant of its caller's gate, and that of a sketch has none")
		}
		return &orderOutput{Body: takenOrder(in.Body)}, nil
	}
	forms := newScratchForms(t, apptest.WithModule(apptest.Serving("orders", routing.Bind(operation, take, routing.Hooks{}))), apptest.WithSet(set))
	send := func(t *testing.T, sent scratchRequest) *httptest.ResponseRecorder {
		t.Helper()
		answer := httptest.NewRecorder()
		forms.operations.ServeHTTP(answer, forms.build(t, sent))
		return answer
	}

	const sketch, mural = `{"kind":"sketch"}`, `{"kind":"mural"}`
	person, session, bound := scratchRequest{person: "alice"}, scratchRequest{token: ofEveryProject}, scratchRequest{token: ofACME}
	for _, order := range []struct {
		name   string
		caller scratchRequest
		body   string
		status int
		code   string
	}{
		{"a person's sketch", person, sketch, http.StatusCreated, ""},
		{"a person's mural", person, mural, http.StatusCreated, ""},
		{"a session's sketch", session, sketch, http.StatusCreated, ""},
		{"a session's mural", session, mural, http.StatusForbidden, "RUN_NEEDS_PERSON_CREDENTIAL"},
		{"a bound session's sketch", bound, sketch, http.StatusCreated, ""},
		{"a bound session's mural", bound, mural, http.StatusForbidden, "PROJECT_SCOPE_DEPLOYMENT"},
		{"a session's sketch and mural", session, `{"kind":"sketch","kind":"mural"}`, http.StatusBadRequest, "INVALID_INPUT"},
		{"a session's mural and sketch", session, `{"kind":"mural","kind":"sketch"}`, http.StatusBadRequest, "INVALID_INPUT"},
		{"a session's mural beside a member that differs in case", session, `{"kind":"mural","Kind":"sketch"}`, http.StatusForbidden, "RUN_NEEDS_PERSON_CREDENTIAL"},
	} {
		for _, key := range []string{"", strings.NewReplacer(" ", "-", "'", "").Replace(order.name)} {
			t.Run(map[bool]string{true: order.name, false: order.name + " under a key"}[key == ""], func(t *testing.T) {
				sent := order.caller
				sent.method, sent.path, sent.body = http.MethodPost, "/api/v2/scratch-orders", order.body
				if key != "" {
					sent.headers = []string{"Idempotency-Key", key}
				}
				before := runs.Load()
				answer := send(t, sent)
				var refusal struct{ Code string }
				if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil || answer.Code != order.status || refusal.Code != order.code {
					t.Fatalf("it answered %d %s, %v, want %d %s", answer.Code, answer.Body, err, order.status, order.code)
				}
				if order.status == http.StatusCreated {
					return
				}
				if after := runs.Load(); after != before {
					t.Errorf("the handler ran %d times for a refused order", after-before)
				}
				if key == "" {
					return
				}
				sent.body = sketch
				if again := send(t, sent); again.Code != http.StatusCreated || again.Header().Get("Idempotency-Replayed") != "" {
					t.Errorf("a sketch under the key of the refused order answered %d %v %s, want 201 of its own", again.Code, again.Header(), again.Body)
				}
			})
		}
	}

	served := send(t, scratchRequest{method: http.MethodGet, path: "/api/v2/openapi", person: "alice"})
	var document struct {
		Paths map[string]map[string]struct {
			Authorities []map[string]any `json:"x-authorities"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(served.Body.Bytes(), &document); err != nil || served.Code != http.StatusOK {
		t.Fatalf("the served document answers %d, %v", served.Code, err)
	}
	want := []map[string]any{{"in": "body", "name": "kind", "value": "mural", "scopes": []any{}, "caller": "callerPersonalCredential", "write_scope": "deployment"}}
	if stated := document.Paths["/api/v2/scratch-orders"]["post"].Authorities; !reflect.DeepEqual(stated, want) {
		t.Errorf("the served document states the authorities %v of the order, want %v", stated, want)
	}
}
