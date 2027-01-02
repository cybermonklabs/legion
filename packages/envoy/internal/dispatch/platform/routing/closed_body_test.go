package routing

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
)

type closedRequest struct {
	_     struct{}            `json:"-" additionalProperties:"false"`
	Title string              `json:"title" required:"true"`
	Owner *closedRequestOwner `json:"owner"`
	Notes []openRequestNote   `json:"notes"`
}

type closedRequestOwner struct {
	_    struct{} `json:"-" additionalProperties:"false"`
	Name string   `json:"name"`
}

type openRequestNote struct {
	Text string `json:"text"`
}

func TestAClosedBodyRefusesEachMemberThatItDoesNotDeclare(t *testing.T) {
	type input struct {
		Chain
		Body closedRequest
	}
	var heard []string
	handler := serveRead(t, false, Bind(Operation[input, struct{}]{Huma: huma.Operation{Method: http.MethodPost, Path: "/closed"}, Policy: Policy{Versions: OnlyV2}},
		func(_ context.Context, in *input) (*struct{}, error) {
			heard = append(heard, in.Body.Title)
			return &struct{}{}, nil
		}, Hooks{}))
	for _, test := range []struct{ name, body, refused string }{
		{"each member that it declares", `{"title":"t","owner":{"name":"n"},"notes":[{"text":"t"}]}`, ""},
		{"a member of another name", `{"title":"t","color":"red"}`, "color"},
		{"a member in another letter case", `{"title":"t","Owner":{"name":"n"}}`, "Owner"},
		{"a member of another name in a closed object inside it", `{"title":"t","owner":{"name":"n","shade":"red"}}`, "owner.shade"},
		{"a member of another name in an object inside it that is open", `{"title":"t","notes":[{"text":"t","color":"red"}]}`, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			heard = nil
			answer := sendRead(handler, "/api/v2/closed", test.body, nil)
			if test.refused == "" {
				if answer.Code >= http.StatusBadRequest || len(heard) != 1 {
					t.Errorf("answered %d %s and the handler ran %d times, want it taken", answer.Code, answer.Body, len(heard))
				}
				return
			}
			var refusal struct{ Code, Error string }
			if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil {
				t.Fatalf("answered %d %s: %v", answer.Code, answer.Body, err)
			}
			if answer.Code != http.StatusBadRequest || refusal.Code != "INVALID_INPUT" || !strings.Contains(refusal.Error, test.refused) {
				t.Errorf("answered %d %+v, want 400 INVALID_INPUT that names %s", answer.Code, refusal, test.refused)
			}
			if len(heard) != 0 {
				t.Errorf("the handler ran with the title %q, want the request refused before it", heard)
			}
		})
	}
}

func TestTheDocumentClosesARequestBodyThatStatesItAlone(t *testing.T) {
	t.Parallel()
	requests := []reflect.Type{reflect.TypeFor[closedRequest](), reflect.TypeFor[closedRequestOwner](), reflect.TypeFor[openRequestNote]()}
	for _, version := range []int{1, 2} {
		registry := NewRegistry(nil)
		registry.Schema(requests[0], true, "")
		FinishSchemas(registry, version, SchemaSets{Requests: requests})
		for name, want := range map[string]any{"ClosedRequest": false, "ClosedRequestOwner": false, "OpenRequestNote": nil} {
			if got := component(t, registry, name)["additionalProperties"]; got != want {
				t.Errorf("the /api/v%d document states additionalProperties %v for the request body %s, want %v", version, got, name, want)
			}
		}
	}
}
