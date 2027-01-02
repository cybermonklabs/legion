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

func writing[B any](noun string, versions routing.Versions) routing.Binding {
	return routing.Bind(testserver.PaintOperationOf(func(operation *routing.Operation[writtenInput[B], testserver.PaintOutput]) {
		operation.Huma.Path, operation.Policy.Versions = "/projects/{key}/"+noun, versions
	}), testserver.Paints, routing.Hooks{Project: func(context.Context, routing.PathValues) (string, bool, error) { return "BRK", false, nil }})
}

// TestTheServerAsksAModulesBodyForItsChecks: a body declared outside package api is held to the
// sessions it names and to its own refusals, whoever reads the request. The server's decoder refuses
// it for the fault it names first, as it does a body of package api.
func TestTheServerAsksAModulesBodyForItsChecks(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOperationRig(t)
	server := served(t, rig.Deps(),
		writing[paintNote]("notes", 0), writing[namedPaint]("named", routing.OnlyV1), writing[layeredPaint]("layered", routing.OnlyV1),
		writing[newlyNamedPaint]("new-named", routing.OnlyV2))
	for _, sent := range []struct {
		why, path, body string
		status          int
		holds           string
	}{
		{"a write into another session", "/api/v1/projects/BRK/notes", `{"session":"ses_of_somebody_else"}`, http.StatusForbidden, `"SESSION_SCOPE"`},
		{"a write into the caller's own session", "/api/v1/projects/BRK/notes", `{"session":"` + apitest.BrokerTestSession + `"}`, http.StatusOK, ""},
		{"a body that its own check refuses", "/api/v1/projects/BRK/named", `{"colour":"red","code":"F00"}`, http.StatusBadRequest, "give colour or code, not both"},
		{"a body that its own check admits", "/api/v1/projects/BRK/named", `{"colour":"red"}`, http.StatusOK, ""},
		{"a write into another session that Huma reads", "/api/v2/projects/BRK/notes", `{"session":"ses_of_somebody_else"}`, http.StatusForbidden, `"SESSION_SCOPE"`},
		{"a body that Huma reads and its own check refuses", "/api/v2/projects/BRK/new-named", `{"colour":"red","code":"F00"}`, http.StatusBadRequest, "give colour or code, not both"},
		{"a body that Huma reads and its own check admits", "/api/v2/projects/BRK/new-named", `{"colour":"red"}`, http.StatusOK, ""},
		{"a body that names an earlier fault than its decode", "/api/v1/projects/BRK/layered", `{"layers":5,"coats":"two"}`, http.StatusBadRequest, "invalid JSON body: the layers: "},
		{"a body that knows of no earlier fault", "/api/v1/projects/BRK/layered", `{"layers":["red"],"coats":"two"}`, http.StatusBadRequest, "coats takes a whole number, not a string"},
	} {
		response := httptest.NewRecorder()
		server.ServeHTTP(response, rig.Request(t, http.MethodPost, sent.path, json.RawMessage(sent.body)))
		if response.Code != sent.status || !strings.Contains(response.Body.String(), sent.holds) {
			t.Errorf("%s, %s: answered %d %s, want %d holding %q", sent.why, sent.body, response.Code, response.Body.String(), sent.status, sent.holds)
		}
	}
}
