package routing

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

type spelledOwner struct {
	Name   string            `json:"name"`
	Labels map[string]string `json:"labels"`
}

type spelledStep struct {
	Title string        `json:"title"`
	Owner *spelledOwner `json:"owner"`
	Steps []spelledStep `json:"steps"`
}

type SpelledScopes struct {
	Scopes []string `json:"scopes"`
}

type spelledBody struct {
	SpelledScopes
	Name     string                  `json:"name"`
	Owner    *spelledOwner           `json:"owner"`
	Steps    []spelledStep           `json:"steps"`
	ByKey    map[string]spelledOwner `json:"by_key"`
	Verbatim json.RawMessage         `json:"verbatim"`
	Anything any                     `json:"anything"`
}

func TestAMemberInAnotherLetterCaseIsRefusedByName(t *testing.T) {
	for sent, want := range map[string][2]string{
		`{"name":"reader","Scopes":["read"]}`:                   {"Scopes", "body.Scopes: the member is named scopes, "},
		`{"scopes":["read"],"Scopes":["write"]}`:                {"Scopes", "body.Scopes: the member is named scopes, "},
		`{"Scopes":["write"],"scopes":["read"]}`:                {"Scopes", "body.Scopes: the member is named scopes, "},
		`{"unstated":1,"NAME":"a","Scopes":["read"]}`:           {"NAME", "body.NAME: the member is named name, "},
		`{"Scopes":null}`:                                       {"Scopes", "body.Scopes: the member is named scopes, "},
		`{"owner":{"Name":"a"}}`:                                {"owner", "body.owner.Name: the member is named name, "},
		`{"steps":[{"title":"a"},{"Title":"b"}]}`:               {"steps", "body.steps[1].Title: the member is named title, "},
		`{"steps":[{"steps":[{},{"owner":{"Labels":{}}}]}]}`:    {"steps", "body.steps[0].steps[1].owner.Labels: the member is named labels, "},
		`{"by_key":{"Name":{"name":"a"},"name":{"Name":"b"}}}`:  {"by_key", "body.by_key.name.Name: the member is named name, "},
		`{"verbatim":{"Name":"a"},"By_Key":{"a":{"name":"b"}}}`: {"By_Key", "body.By_Key: the member is named by_key, "},
	} {
		err := ReadJSON([]byte(sent), new(spelledBody))
		if err == nil {
			t.Errorf("%s is read, want it refused", sent)
			continue
		}
		refused, ok := errors.AsType[*apicode.Refused](RefuseBody(err))
		if !ok || refused.Code != apicode.InvalidInput || refused.Input != want[0] || !strings.HasPrefix(refused.Message, want[1]) {
			t.Errorf("%s is refused as %+v, want INVALID_INPUT for %q that says %q", sent, refused, want[0], want[1])
		}
	}
}

func TestAnyOtherMemberThatIsNotDeclaredIsPassedOver(t *testing.T) {
	for _, sent := range []string{
		`null`, `{}`, `{"name":"a","unstated":1}`, `{"owner":null,"steps":null,"by_key":null}`, `{"steps":[null,{"owner":null}]}`,
		`{"unstated":{"Name":"a"}}`, `{"owner":{"name":"a","unstated":{"Name":"b"}}}`,
		`{"owner":{"labels":{"Name":"a","name":"b","Labels":"c"}}}`,
		`{"verbatim":{"Name":"a","name":"b"}}`, `{"anything":{"Name":"a","name":"b"}}`,
		`{"by-key":1,"bykey":2}`,
	} {
		if err := ReadJSON([]byte(sent), new(spelledBody)); err != nil {
			t.Errorf("%s is refused: %v", sent, err)
		}
	}
}

func TestANameNearTwoDeclaredOnes(t *testing.T) {
	type body struct {
		Lower string `json:"shade"`
		Upper string `json:"Shade"`
	}
	var into body
	if err := ReadJSON([]byte(`{"shade":"a","Shade":"b"}`), &into); err != nil || into != (body{Lower: "a", Upper: "b"}) {
		t.Errorf("the two declared names are read as %+v, %v", into, err)
	}
	if err := ReadJSON([]byte(`{"SHADE":"c"}`), &into); err == nil || !strings.Contains(err.Error(), "the member is named Shade, ") {
		t.Errorf("SHADE is refused as %v, want the first name in order", err)
	}
}

// TestTheNamesThatAreNearAreThoseThatEncodingJSONTakes: a client of an address that changes its reader is
// refused for each name that the server's decoder took, and for no other.
func TestTheNamesThatAreNearAreThoseThatEncodingJSONTakes(t *testing.T) {
	type body struct {
		Task string `json:"task_key"`
	}
	taken := 0
	for _, name := range []string{"task_key", "Task_Key", "TASK_KEY", "ta\u017fk_key", "tas\u212a_key", "taskKey", "task-key", "task_keys", "t\u00e4sk_key"} {
		sent, err := json.Marshal(map[string]string{name: "a"})
		if err != nil {
			t.Fatal(err)
		}
		var decoded body
		if err := json.Unmarshal(sent, &decoded); err != nil {
			t.Fatal(err)
		}
		if decoded.Task != "" {
			taken++
		}
		if refused := ReadJSON(sent, new(body)) != nil; refused != (decoded.Task != "" && name != "task_key") {
			t.Errorf("%q is refused: %t, and encoding/json takes it for task_key: %t", name, refused, decoded.Task != "")
		}
	}
	if taken != 5 {
		t.Errorf("encoding/json takes %d of the names for task_key, want 5", taken)
	}
}

type spelledChoice struct{}

func (spelledChoice) Schema(registry huma.Registry) *huma.Schema {
	return &huma.Schema{OneOf: []*huma.Schema{
		registry.Schema(reflect.TypeFor[spelledOwner](), true, ""),
		{Type: huma.TypeObject, Properties: map[string]*huma.Schema{
			"step": {AnyOf: []*huma.Schema{registry.Schema(reflect.TypeFor[spelledStep](), true, ""), {Type: huma.TypeNull}}},
		}},
	}}
}

func TestEachArmOfAStatedChoiceDeclaresItsMembers(t *testing.T) {
	for sent, want := range map[string]string{
		`{"Name":"a"}`:           "body.Name: the member is named name, ",
		`{"Step":null}`:          "body.Step: the member is named step, ",
		`{"step":{"Title":"a"}}`: "body.step.Title: the member is named title, ",
		`{"name":"a","step":{"title":"b","Labels":{}},"unstated":1}`: "",
		`{"step":null}`: "",
		`{"step":`:      "",
	} {
		said := ""
		if err := CheckLetterCase(reflect.TypeFor[spelledChoice](), []byte(sent)); err != nil {
			said = RefuseBody(err).Error()
		}
		if said != want && (want == "" || !strings.HasPrefix(said, want)) {
			t.Errorf("%s is refused as %q, want %q", sent, said, want)
		}
	}
}
