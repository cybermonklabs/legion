//go:build testhooks

package app_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type proposalsInput struct {
	routing.Chain
	Code routing.Optional[string] `header:"Scratch-Code"`
}

type proposals struct {
	Found string `json:"found"`
}

type proposalsOutput struct{ Body proposals }

// TestARequestThatSendsAHeaderHasRulesOfItsOwn serves a read that lists what waits on a person, and that finds
// one thing by the code in a header for a person who may approve it. An approve-only token finds and does
// not list, and a box sign-in with approve lists and does not find. A header with no value is there.
func TestARequestThatSendsAHeaderHasRulesOfItsOwn(t *testing.T) {
	t.Parallel()
	code := routing.AuthorityWhere{In: routing.PartHeader, Name: "Scratch-Code"}
	set := routing.NewSet("proposals", routing.Policy{Resource: "scratch-proposals", Versions: routing.OnlyV2})
	operation := routing.Declare(set, routing.Operation[proposalsInput, proposalsOutput]{
		Huma: huma.Operation{Method: http.MethodGet, Path: "/scratch-proposals", Description: "List the proposals, or find the one of a code."},
		Policy: routing.Policy{
			Kind: routing.KindReport, Caller: routing.Caller{Kind: routing.CallerPerson}, Sight: routing.SightOwn, ApproveOnly: true,
			Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
			Authorities: []routing.AuthorityRule{
				{Where: code, Scopes: routing.Scopes{model.ScopePerson, model.ScopeApprove}, CreatesCredential: true},
				{Where: code, Absent: true, Scopes: routing.Scopes{model.ScopePerson}, RefusesApproveOnly: true},
			},
			Refusals: []apicode.Refusal{{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown}},
		},
	})
	var runs atomic.Int32
	read := func(_ context.Context, in *proposalsInput) (*proposalsOutput, error) {
		runs.Add(1)
		if !in.Code.Set {
			return &proposalsOutput{Body: proposals{Found: "all"}}, nil
		}
		return &proposalsOutput{Body: proposals{Found: "the one of " + in.Code.Value}}, nil
	}
	forms := newScratchForms(t, apptest.WithModule(apptest.Serving("proposals", routing.Bind(operation, read, routing.Hooks{}))), apptest.WithSet(set))
	send := func(t *testing.T, sent scratchRequest) *httptest.ResponseRecorder {
		t.Helper()
		answer := httptest.NewRecorder()
		forms.operations.ServeHTTP(answer, forms.build(t, sent))
		return answer
	}

	for _, caller := range []struct {
		name          string
		sent          scratchRequest
		lists, finds  int
		listed, found string
	}{
		{"a person in the browser", scratchRequest{person: "alice"}, http.StatusOK, http.StatusOK, "", ""},
		{"a person's session", scratchRequest{token: ofEveryProject}, http.StatusOK, http.StatusForbidden, "", "OAUTH_SCOPE_REQUIRED"},
		{"an approve-only token", scratchRequest{token: approveOnly}, http.StatusForbidden, http.StatusOK, "APPROVE_ONLY_TOKEN", ""},
		{"a box sign-in with approve", scratchRequest{token: boxSignIn}, http.StatusOK, http.StatusForbidden, "", "BROWSER_SIGN_IN_REQUIRED"},
		{"a session of one project", scratchRequest{token: ofACME}, http.StatusForbidden, http.StatusForbidden, "OAUTH_SCOPE_REQUIRED", "OAUTH_SCOPE_REQUIRED"},
	} {
		for _, asked := range []struct {
			name    string
			headers []string
			status  int
			code    string
			body    string
		}{
			{"with no header", nil, caller.lists, caller.listed, "all"},
			{"with the header", []string{"Scratch-Code", "AB12"}, caller.finds, caller.found, "the one of AB12"},
			{"with the header in small letters", []string{"scratch-code", "AB12"}, caller.finds, caller.found, "the one of AB12"},
			{"with the header and no value", []string{"Scratch-Code", ""}, caller.finds, caller.found, "the one of "},
		} {
			t.Run(caller.name+" "+asked.name, func(t *testing.T) {
				sent := caller.sent
				sent.method, sent.path, sent.headers = http.MethodGet, "/api/v2/scratch-proposals", asked.headers
				before := runs.Load()
				answer := send(t, sent)
				var said struct{ Code, Found string }
				if err := json.Unmarshal(answer.Body.Bytes(), &said); err != nil || answer.Code != asked.status || said.Code != asked.code {
					t.Fatalf("it answered %d %s, %v, want %d %s", answer.Code, answer.Body, err, asked.status, asked.code)
				}
				if asked.status == http.StatusOK && said.Found != asked.body {
					t.Errorf("it found %q, want %q", said.Found, asked.body)
				}
				if after := runs.Load(); asked.status != http.StatusOK && after != before {
					t.Errorf("the handler ran %d times for a refused request", after-before)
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
	if err := json.Unmarshal(served.Body.Bytes(), &document); err != nil {
		t.Fatalf("read the served document: %v", err)
	}
	want := []map[string]any{
		{"in": "header", "name": "Scratch-Code", "scopes": []any{"person", "approve"}, "creates_credential": true},
		{"in": "header", "name": "Scratch-Code", "absent": true, "scopes": []any{"person"}, "refuses_approve_only": true},
	}
	if stated := document.Paths["/api/v2/scratch-proposals"]["get"].Authorities; !reflect.DeepEqual(stated, want) {
		t.Errorf("the served document states the authorities %v of the read, want %v", stated, want)
	}
}
