//go:build testhooks

package humadoc

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type PageOfNotes struct {
	Limit  int                      `query:"limit" minimum:"1" maximum:"100" default:"20" doc:"How many notes."`
	Issue  routing.Optional[string] `query:"issue" allowEmptyValue:"true"`
	Labels []string                 `query:"labels"`
	Names  []string                 `query:"name,explode"`
	Color  string                   `query:"color" closedset:"humadoc-colors"`
}

// TestTheHumaPartStatesAnOperationThatHumaReads states one operation for Huma's reader and for the
// decoder: both give a key its type, its bounds and its values, and where the decoder reads, the document
// says no more than it did of the route before.
func TestTheHumaPartStatesAnOperationThatHumaReads(t *testing.T) {
	routing.ClosedSets["humadoc-colors"] = []string{"red", "blue"}
	t.Cleanup(func() { delete(routing.ClosedSets, "humadoc-colors") })
	set := routing.NewSet("pages", routing.Policy{List: routing.ListBounds{Default: 20, Max: 100}})
	routing.Declare(set, routing.Operation[struct {
		routing.Chain
		ID string `path:"id"`
		PageOfNotes
		IfMatch routing.Optional[string] `header:"If-Match"`
		Body    newNote
	}, noteOutput]{Huma: huma.Operation{Method: http.MethodPost, Path: "/pages/{id}", Description: "Page notes."}})
	for name, version := range map[string]int{"Huma": 2, "the decoder": 1} {
		inputs := testInputs(version)
		inputs.Operations = []Operation{{Facts: set.Operations()[0], Version: version, Responses: []routing.ResponseEntry{{Status: http.StatusNoContent}}}}
		part, err := Build(version, inputs)
		if err != nil {
			t.Fatal(err)
		}
		var stated struct {
			Parameters []json.RawMessage `json:"parameters"`
			Body       json.RawMessage   `json:"requestBody"`
		}
		if err := json.Unmarshal(part.Paths[fmt.Sprintf("/api/v%d/pages/{id}", version)]["post"], &stated); err != nil {
			t.Fatal(err)
		}
		want := map[string]string{
			"id":       `{"name":"id","in":"path","required":true,"schema":{"type":"string"}}`,
			"limit":    `{"name":"limit","in":"query","description":"How many notes.","schema":{"type":"integer","minimum":1,"maximum":100,"default":20}}`,
			"issue":    `{"name":"issue","in":"query","allowEmptyValue":true,"schema":{"type":"string"}}`,
			"labels":   `{"name":"labels","in":"query","explode":false,"x-comma-list":true,"schema":{"type":"array","items":{"type":"string"}}}`,
			"name":     `{"name":"name","in":"query","schema":{"type":"array","items":{"type":"string"}}}`,
			"color":    `{"name":"color","in":"query","schema":{"type":"string","enum":["red","blue"]}}`,
			"If-Match": `{"name":"If-Match","in":"header","schema":{"type":"string"}}`,
			"session":  sessionParameter,
		}
		if version == 1 {
			want["issue"] = `{"name":"issue","in":"query","schema":{"type":"string"}}`
			want["labels"] = `{"name":"labels","in":"query","x-comma-list":true,"schema":{"type":"array","items":{"type":"string"}}}`
			delete(want, "If-Match")
		}
		for _, parameter := range stated.Parameters {
			var read struct{ Name string }
			if err := json.Unmarshal(parameter, &read); err != nil {
				t.Fatal(err)
			}
			if want[read.Name] == "" {
				t.Errorf("%s: the operation states %s, which it does not take or states twice", name, parameter)
				continue
			}
			requireJSON(t, name+" parameter "+read.Name, parameter, want[read.Name])
			delete(want, read.Name)
		}
		if len(want) != 0 {
			t.Errorf("%s: the operation states no %v", name, slices.Sorted(maps.Keys(want)))
		}
		requireJSON(t, name+" body", stated.Body, `{"required":true,"content":{"application/json":{"schema":{"$ref":"#/components/schemas/NewNote"}}}}`)
	}
}

// TestTheHumaPartStatesAnAnswerOfJSONOrEvents: the JSON has the schema of the type that the output names,
// and the event stream beside it has none.
func TestTheHumaPartStatesAnAnswerOfJSONOrEvents(t *testing.T) {
	set := routing.NewSet("drafts", routing.Policy{NoSession: true})
	routing.Declare(set, routing.Operation[struct{}, routing.JSONOrEvents[note]]{
		Huma:    huma.Operation{Method: http.MethodGet, Path: "/drafts", Description: "Read a draft."},
		Answers: routing.AnswerForm{Opaque: "the events of a draft", OpaqueContentTypes: []string{routing.EventStreamType}},
	})
	facts := set.Operations()[0]
	for reader, version := range map[string]int{"Huma": 2, "the decoder": 1} {
		inputs := testInputs(version)
		inputs.Operations = []Operation{{Facts: facts, Version: version, Responses: []routing.ResponseEntry{
			{Status: facts.Answers.Status, Bodies: []routing.StatusBody{{Body: facts.Answers.Response}}, ContentTypes: facts.Answers.OpaqueContentTypes},
		}}}
		part, err := Build(version, inputs)
		if err != nil {
			t.Fatal(err)
		}
		var read struct {
			Responses json.RawMessage `json:"responses"`
		}
		if err := json.Unmarshal(part.Paths[fmt.Sprintf("/api/v%d/drafts", version)]["get"], &read); err != nil {
			t.Fatal(err)
		}
		requireJSON(t, "the operation that "+reader+" reads", read.Responses, `{"200":{"description":"OK",`+namesCaller+`"content":{
			"application/json":{"schema":{"$ref":"#/components/schemas/Note"}},"text/event-stream":{}}},"default":`+defaultRefusal+`}`)
	}
}
