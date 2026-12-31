//go:build testhooks

package routes_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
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

func writing[B any](noun string) routing.Binding {
	var body B
	operation := routing.Declare(routing.NewSet("scratch", routing.Policy{}), routing.Operation[routing.In[struct{}, B], testserver.PaintOutput]{
		Huma: huma.Operation{Method: http.MethodPost, Path: "/projects/{key}/" + noun, Description: "Write one of the " + noun + "."},
		Policy: routing.Policy{
			Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightPath,
			Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathProject,
		},
		Body:    routing.RequestBody{Kind: routing.BodyJSON, Type: body},
		Answers: routing.AnswerSet{Status: http.StatusOK, Response: testserver.Paint{}},
	})
	return routing.Bind(operation, func(context.Context, *routing.In[struct{}, B]) (*testserver.PaintOutput, error) {
		return &testserver.PaintOutput{Status: http.StatusOK}, nil
	}, routing.Hooks{Project: func(context.Context, routing.PathValues) (string, bool, error) { return "BRK", false, nil }})
}

// TestTheServerAsksAModulesBodyForItsChecks: a body declared outside package api is held to the
// sessions it names and to its own refusals, and is refused for the fault it names first, as a body
// of package api is.
func TestTheServerAsksAModulesBodyForItsChecks(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOperationRig(t)
	server := served(t, rig.Deps(), writing[paintNote]("notes"), writing[namedPaint]("named"), writing[layeredPaint]("layered"))
	for _, sent := range []struct {
		why, noun, body string
		status          int
		holds           string
	}{
		{"a write into another session", "notes", `{"session":"ses_of_somebody_else"}`, http.StatusForbidden, `"SESSION_SCOPE"`},
		{"a write into the caller's own session", "notes", `{"session":"` + apitest.BrokerTestSession + `"}`, http.StatusOK, ""},
		{"a body that its own check refuses", "named", `{"colour":"red","code":"F00"}`, http.StatusBadRequest, "give colour or code, not both"},
		{"a body that its own check admits", "named", `{"colour":"red"}`, http.StatusOK, ""},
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
