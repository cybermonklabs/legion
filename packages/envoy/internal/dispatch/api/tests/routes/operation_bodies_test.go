//go:build testhooks

package routes_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type paintNote struct {
	Session string `json:"session"`
}

func (body *paintNote) SessionsAddressed(*http.Request) []string { return []string{body.Session} }

type namedPaint struct {
	Colour string `json:"colour"`
	Code   string `json:"code"`
}

func (body *namedPaint) ValidateJSONBody([]byte) error {
	if body.Colour != "" && body.Code != "" {
		return core.Errorf(apicode.InvalidJSON, "give colour or code, not both")
	}
	return nil
}

// newlyNamedPaint is namedPaint at an address that refuses each value of its input with one code.
type newlyNamedPaint struct {
	Colour string `json:"colour"`
	Code   string `json:"code"`
}

func (body *newlyNamedPaint) ValidateJSONBody([]byte) error {
	if body.Colour != "" && body.Code != "" {
		return core.Errorf(apicode.InvalidInput, "give colour or code, not both")
	}
	return nil
}

type layeredPaint struct {
	Layers json.RawMessage `json:"layers"`
	Coats  int             `json:"coats"`
}

func (body *layeredPaint) FirstJSONFault(_ []byte, decodeErr error) error {
	var layers []string
	if err := json.Unmarshal(body.Layers, &layers); err != nil {
		return fmt.Errorf("the layers: %w", err)
	}
	return decodeErr
}

type writtenInput[B any] struct {
	Key  string `path:"key"`
	Body B
}

func writing[B any](noun string) routing.Binding {
	return routing.Bind(testserver.PaintOperationOf(func(operation *routing.Operation[writtenInput[B], testserver.PaintOutput]) {
		operation.Huma.Path, operation.Policy.Versions = "/projects/{key}/"+noun, routing.OnlyV2
	}), testserver.Paints, routing.Hooks{Project: func(context.Context, routing.PathValues) (string, bool, error) { return "BRK", false, nil }})
}

// TestTheServerAsksAModulesBodyForItsChecks: a body declared outside package api is held to the
// sessions it names and to its own refusals, whoever reads the request. The server's decoder refuses
// it for the fault it names first, as it does a body of package api.
func TestTheServerAsksAModulesBodyForItsChecks(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOperationRig(t)
	server := served(t, rig.Deps(),
		writing[paintNote]("notes").AtServedAddress(), writing[namedPaint]("named").AtServedAddress(), writing[layeredPaint]("layered").AtServedAddress(),
		writing[paintNote]("new-notes"), writing[newlyNamedPaint]("new-named"))
	for _, sent := range []struct {
		why, noun, body string
		status          int
		holds           string
	}{
		{"a write into another session", "notes", `{"session":"ses_of_somebody_else"}`, http.StatusForbidden, `"SESSION_SCOPE"`},
		{"a write into the caller's own session", "notes", `{"session":"` + apitest.BrokerTestSession + `"}`, http.StatusOK, ""},
		{"a body that its own check refuses", "named", `{"colour":"red","code":"F00"}`, http.StatusBadRequest, "give colour or code, not both"},
		{"a body that its own check admits", "named", `{"colour":"red"}`, http.StatusOK, ""},
		{"a write into another session that Huma reads", "new-notes", `{"session":"ses_of_somebody_else"}`, http.StatusForbidden, `"SESSION_SCOPE"`},
		{"a body that Huma reads and its own check refuses", "new-named", `{"colour":"red","code":"F00"}`, http.StatusBadRequest, "give colour or code, not both"},
		{"a body that Huma reads and its own check admits", "new-named", `{"colour":"red"}`, http.StatusOK, ""},
		{"a body that names an earlier fault than its decode", "layered", `{"layers":5,"coats":"two"}`, http.StatusBadRequest, "invalid JSON body: the layers: "},
		{"a body that knows of no earlier fault", "layered", `{"layers":["red"],"coats":"two"}`, http.StatusBadRequest, "coats takes a whole number, not a string"},
	} {
		response := httptest.NewRecorder()
		server.ServeHTTP(response, rig.Request(t, http.MethodPost, "/api/v2/projects/BRK/"+sent.noun, json.RawMessage(sent.body)))
		if response.Code != sent.status || !strings.Contains(response.Body.String(), sent.holds) {
			t.Errorf("%s, %s: answered %d %s, want %d holding %q", sent.why, sent.body, response.Code, response.Body.String(), sent.status, sent.holds)
		}
	}
}

// TestAnOperationListsTheCodesOfARequestThatItsReaderRefuses: the server's decoder refuses a body that is
// no JSON as INVALID_JSON and a query that does not decode as INVALID_QUERY, and Huma refuses both as
// INVALID_INPUT. The document of an operation lists the codes of its own reader, and not the other's,
// though the operation states none of them.
func TestAnOperationListsTheCodesOfARequestThatItsReaderRefuses(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOperationRig(t)
	mux := http.NewServeMux()
	composed := app.Build(append(app.Modules(), apptest.Serving("scratch", writing[namedPaint]("named").AtServedAddress(), writing[newlyNamedPaint]("new-named"))), rig.Deps())
	server := composed.MountForTest(mux, t.Context())
	testcleanup.Add(t, api.ServerBackgroundForTest(server).Wait)
	invalidInput, invalidJSON, invalidQuery := apicode.InvalidInput.Name(), apicode.InvalidJSON.Name(), apicode.InvalidQuery.Name()
	for noun, codes := range map[string]struct {
		body, query string
		unlisted    []string
	}{
		"named":     {invalidJSON, invalidQuery, []string{invalidInput}},
		"new-named": {invalidInput, invalidInput, []string{invalidJSON, invalidQuery}},
	} {
		routes := api.ServerRoutesForTest(server)
		at := slices.IndexFunc(routes, func(route core.ApiRouteForTest) bool {
			return route.Method == http.MethodPost && route.Pattern == "/api/v2/projects/{key}/"+noun
		})
		if at < 0 {
			t.Fatalf("the server holds no write of %s", noun)
		}
		listed := api.RefusalCodes(api.MountedPolicyForTest(routes[at]), api.RouteFactsOfForTest(routes[at]))
		for _, unreadable := range []struct{ what, query, body, answered string }{
			{"a body cut short", "", `{"colour":`, codes.body},
			{"a query that does not decode", "?colour=%zz", `{"colour":"red"}`, codes.query},
		} {
			request := rig.Request(t, http.MethodPost, "/api/v2/projects/BRK/"+noun+unreadable.query, nil)
			request.Body = io.NopCloser(strings.NewReader(unreadable.body))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			mux.ServeHTTP(response, request)
			if code, said := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != unreadable.answered {
				t.Errorf("%s at %s answered %d %s %q, want 400 %s", unreadable.what, noun, response.Code, code, said, unreadable.answered)
			}
			if listed[unreadable.answered] != http.StatusBadRequest {
				t.Errorf("%s lists %v for %s, want 400", noun, listed[unreadable.answered], unreadable.answered)
			}
		}
		for _, code := range codes.unlisted {
			if status, named := listed[code]; named {
				t.Errorf("%s lists %s at %v, which its reader never answers", noun, code, status)
			}
		}
	}
}
