//go:build testhooks

package documents_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apptest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

// The types below are declared outside package api, as a module's are: an ask by an unexported
// method passes each of them over.

type sessionNote struct {
	Session string `json:"session"`
}

func (body *sessionNote) SessionsAddressed(*http.Request) []string { return []string{body.Session} }

type colourOrCode struct {
	Colour string `json:"colour"`
	Code   string `json:"code"`
}

func (body *colourOrCode) ValidateJSONBody([]byte) error {
	if body.Colour != "" && body.Code != "" {
		return Errorf(apicode.InvalidJSON, "give colour or code, not both")
	}
	return nil
}

type layersFirst struct {
	Layers json.RawMessage `json:"layers"`
	Coats  int             `json:"coats"`
}

func (body *layersFirst) FirstJSONFault(_ []byte, decodeErr error) error {
	var layers []string
	if err := json.Unmarshal(body.Layers, &layers); err != nil {
		return fmt.Errorf("the layers: %w", err)
	}
	return decodeErr
}

type answeringWriter struct {
	http.ResponseWriter
	status int
	body   any
}

func (w *answeringWriter) WriteJSON(status int, body any) { w.status, w.body = status, body }

// TestTheServerAsksAModulesBodyForItsChecks: a body declared outside package api is held to the
// sessions it names and to its own refusals, and is refused for the fault it names first.
func TestTheServerAsksAModulesBodyForItsChecks(t *testing.T) {
	t.Parallel()
	send := MadeUpWrites(t, map[string]any{"notes": sessionNote{}, "colours": colourOrCode{}, "layers": layersFirst{}})
	for _, sent := range []struct {
		why, name, body string
		status          int
		holds           string
	}{
		{"a write into another session", "notes", `{"session":"ses_of_somebody_else"}`, http.StatusForbidden, `"SESSION_SCOPE"`},
		{"a write into the caller's own session", "notes", `{"session":"` + MadeUpWritesSession + `"}`, http.StatusOK, ""},
		{"a body that its own check refuses", "colours", `{"colour":"red","code":"F00"}`, http.StatusBadRequest, "give colour or code, not both"},
		{"a body that its own check admits", "colours", `{"colour":"red"}`, http.StatusOK, ""},
		{"a body that names an earlier fault than its decode", "layers", `{"layers":5,"coats":"two"}`, http.StatusBadRequest, `"invalid JSON body: the layers: the value takes a list, not a number"`},
		{"a body that knows of no earlier fault", "layers", `{"layers":["red"],"coats":"two"}`, http.StatusBadRequest, `"invalid JSON body: coats takes a whole number, not a string"`},
	} {
		if got := send(sent.name, sent.body); got.Code != sent.status || !strings.Contains(got.Body.String(), sent.holds) {
			t.Errorf("%s, %s: answered %d %s, want %d holding %q", sent.why, sent.body, got.Code, got.Body.String(), sent.status, sent.holds)
		}
	}
}

// TestWriteJSONLeavesTheAnswerToAWriterThatWritesIt: a writer declared outside package api is given
// the answer, and nothing else is written.
func TestWriteJSONLeavesTheAnswerToAWriterThatWritesIt(t *testing.T) {
	t.Parallel()
	under := httptest.NewRecorder()
	writer := &answeringWriter{ResponseWriter: under}
	core.WriteJSON(writer, http.StatusCreated, "made")
	if writer.status != http.StatusCreated || writer.body != "made" || under.Body.Len() > 0 {
		t.Errorf("the writer was given %d %v and %q was written past it, want 201 made and nothing", writer.status, writer.body, under.Body.String())
	}
}

// TestEachBodyThatHasACheckIsAskedForIt lists the /api/v2 routes whose body the server finds each
// check on. A body whose method is renamed, unexported or left behind when the route moves still
// compiles and is no longer asked; here its route goes missing by name. A route whose new body has
// a check is added to its list.
func TestEachBodyThatHasACheckIsAskedForIt(t *testing.T) {
	t.Parallel()
	composed := apptest.New(t).Composed
	for _, check := range []struct {
		asked reflect.Type
		want  []string
	}{
		{reflect.TypeFor[routing.SessionAddressing](), []string{
			"PATCH /api/v2/me/marks",
			"PATCH /api/v2/me/marks/{kind}/{id}",
		}},
		{reflect.TypeFor[routing.JSONBodyValidator](), []string{
			"PATCH /api/v2/issues/{key}",
			"POST /api/v2/issues",
			"POST /api/v2/issues/{key}/notice-comments",
			"POST /api/v2/issues/{key}/parent-approvals",
		}},
		{reflect.TypeFor[routing.JSONFaultNamer](), []string{
			"PATCH /api/v2/issues/{key}",
			"POST /api/v2/issues",
		}},
	} {
		var got []string
		for _, route := range composed {
			if strings.HasPrefix(route.Pattern(), "/api/v2/") && slices.ContainsFunc(BodyTypes(route.Route), func(body reflect.Type) bool {
				return reflect.PointerTo(body).Implements(check.asked)
			}) {
				got = append(got, route.Key())
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, check.want) {
			t.Errorf("the server asks the body of %q for %s, want %q", got, check.asked, check.want)
		}
	}
}
