package routing

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
)

type wetPaint struct {
	State string `json:"state"`
	Name  string `json:"name" required:"true" maxLength:"5"`
}

type dryPaint struct {
	State string `json:"state"`
	Hours int    `json:"hours" minimum:"0"`
}

func TestHumaReadsTheArmThatTheRequestPicks(t *testing.T) {
	type stateInput struct {
		Chain
		Body any
	}
	type kindInput struct {
		Chain
		Kind string `path:"kind"`
		Body any
	}
	arms := map[string]reflect.Type{"wet": reflect.TypeFor[wetPaint](), "dry": reflect.TypeFor[dryPaint]()}
	var heard any
	byState := Bind(Operation[stateInput, struct{}]{
		Huma: huma.Operation{Method: http.MethodPost, Path: "/coats"}, Policy: Policy{Versions: OnlyV2}, Body: BodyForm{Kind: BodyStateUnion, Arms: arms},
	}, func(_ context.Context, in *stateInput) (*struct{}, error) { heard = in.Body; return nil, nil }, Hooks{})
	byKind := Bind(Operation[kindInput, struct{}]{
		Huma: huma.Operation{Method: http.MethodPost, Path: "/coats/{kind}"}, Policy: Policy{Versions: OnlyV2}, Body: BodyForm{Kind: BodyKindUnion, Arms: arms},
	}, func(_ context.Context, in *kindInput) (*struct{}, error) { heard = in.Body; return nil, nil }, Hooks{})
	server := serveRead(t, false, byState, byKind)
	for _, test := range []struct {
		name, target, body string
		want               any
		refused            []string
	}{
		{"one arm", "/api/v2/coats", `{"state":"wet","name":"red"}`, wetPaint{State: "wet", Name: "red"}, nil},
		{"the other arm", "/api/v2/coats", `{"state":"dry","hours":2}`, dryPaint{State: "dry", Hours: 2}, nil},
		{"an arm by the path", "/api/v2/coats/dry", `{"hours":3}`, dryPaint{Hours: 3}, nil},
		{"a member of the other arm in another letter case", "/api/v2/coats", `{"state":"dry","hours":2,"Name":"red"}`, dryPaint{State: "dry", Hours: 2}, nil},
		{"a member of the arm in another letter case", "/api/v2/coats", `{"state":"dry","Hours":2}`, nil, []string{"Hours", "the member is named hours"}},
		{"such a member of the arm that the path names", "/api/v2/coats/dry", `{"Hours":3}`, nil, []string{"Hours", "the member is named hours"}},
		{"a state in another letter case", "/api/v2/coats", `{"State":"dry","hours":2}`, nil, []string{"body.State: the member is named state"}},
		{"a state in both", "/api/v2/coats", `{"state":"dry","STATE":"wet","hours":2}`, nil, []string{"body.STATE: the member is named state"}},
		{"a value that the arm's schema refuses", "/api/v2/coats", `{"state":"dry","hours":-1}`, nil, []string{"hours"}},
		{"a member that the arm requires", "/api/v2/coats", `{"state":"wet"}`, nil, []string{"name"}},
		{"a value of the arm that the path names", "/api/v2/coats/wet", `{"name":"scarlet"}`, nil, []string{"name"}},
		{"a state that is no arm", "/api/v2/coats", `{"state":"damp"}`, nil, []string{"body.state", "dry, wet"}},
		{"no state", "/api/v2/coats", `{"name":"red"}`, nil, []string{"body.state", "dry, wet"}},
		{"a state that is no text", "/api/v2/coats", `{"state":1}`, nil, []string{"body.state", "dry, wet"}},
		{"a kind in the path that is no arm", "/api/v2/coats/damp", `{"hours":3}`, nil, []string{"path.kind", "dry, wet"}},
		{"a body that is no object", "/api/v2/coats", `[]`, nil, []string{"body"}},
	} {
		heard = nil
		answer := sendRead(server, test.target, test.body, http.Header{"Content-Type": {"application/json"}})
		if test.refused == nil {
			if answer.Code != http.StatusNoContent || !reflect.DeepEqual(heard, test.want) {
				t.Errorf("%s: the handler heard %#v and the answer is %d %s, want %#v", test.name, heard, answer.Code, answer.Body, test.want)
			}
			continue
		}
		if heard != nil || answer.Code != http.StatusBadRequest || answer.Header().Get(keyFreed) == "" {
			t.Errorf("%s: the handler heard %#v, the answer is %d %s, and its key is freed: %t, want a 400 before the handler that frees the key", test.name, heard, answer.Code, answer.Body, answer.Header().Get(keyFreed) != "")
		}
		for _, says := range test.refused {
			if !strings.Contains(answer.Body.String(), says) {
				t.Errorf("%s: the refusal is %s, want one that says %q", test.name, answer.Body, says)
			}
		}
	}
}
