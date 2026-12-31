package goingplan

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

func TestACallRowNamesTheRecordItsPathNamesAsAPersonSeesIt(t *testing.T) {
	t.Parallel()
	edit := goingapi.Operation{
		Name: "POST /api/v2/artifacts/{id}/edits", Method: http.MethodPost, Pattern: "/api/v2/artifacts/{id}/edits", Group: "artifacts",
		Row: "Edit", Words: map[string]string{"ops": "change"}, Edits: goingapi.EditOps,
		Body: json.RawMessage(`{"type":"object","properties":{"ops":{"type":"array","items":{"type":"object"}}}}`),
	}
	reads := []goingapi.Operation{
		{Name: "GET /api/v2/artifacts/{id}", Method: http.MethodGet, Pattern: "/api/v2/artifacts/{id}", Group: "artifacts"},
		{Name: "GET /api/v2/issues/{key}/artifacts", Method: http.MethodGet, Pattern: "/api/v2/issues/{key}/artifacts", Group: "issues",
			Of: "/api/v2/artifacts/{id}", Noun: "document", Label: "name"},
	}
	catalogue, err := goingapi.New(append([]goingapi.Operation{edit}, reads...), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	world := &callWorld{catalogue: catalogue, records: map[string]string{
		"/api/v2/artifacts/a-spec": `{"id":"a-spec","issue_key":"DEMO-7","project":"DEMO","slug":"spec","name":"spec.md","kind":"doc"}`,
	}}
	const sentence = "Column order is saved for each person."
	row := callRow(t, 0, `{"method":"POST","path":"/api/v2/artifacts/a-spec/edits","body":{"ops":[{"op":"insert","after":"end","markdown":"`+sentence+`"}]}}`)
	shown, err := Observe(context.Background(), world.lookups(), row)
	if err != nil {
		t.Fatalf("observe the row: %v", err)
	}
	if want := "Edit: document the spec of DEMO-7; change at the end: “" + sentence + "”"; shown.Says != want {
		t.Errorf("the row says %q, want %q", shown.Says, want)
	}
	if len(shown.Values) == 0 || shown.Values[0].Shown != "the spec of DEMO-7" {
		t.Errorf("the row shows %+v; want the document as the spec of DEMO-7", shown.Values)
	}
}

func TestAMessageRowNamesItsReaderAndItsDeliveryInItsHead(t *testing.T) {
	t.Parallel()
	message := goingapi.Operation{
		Name: "POST /api/v2/issues/{key}/messages", Method: http.MethodPost, Pattern: "/api/v2/issues/{key}/messages", Group: "issues",
		Row: "Post a message on", Heading: "Message to {target} on {key} · as {delivery}", Count: "Send message",
		Words:   map[string]string{"body": "message", "target": "recipient", "delivery": "delivery"},
		Records: map[string]string{"target": "GET /api/v2/agents"}, Prefix: map[string]string{"target": "session:"},
		Choices: map[string]goingapi.Choice{"delivery": {Values: map[string]string{"steer": "a steer", "btw": "a BTW", "aside": "an aside"}, Default: "steer"}},
		Body:    json.RawMessage(`{"type":"object","properties":{"body":{"type":"string"},"delivery":{"type":["null","string"]},"target":{"type":["null","string"]}}}`),
	}
	reads := []goingapi.Operation{
		{Name: "GET /api/v2/issues/{key}", Method: http.MethodGet, Pattern: "/api/v2/issues/{key}", Group: "issues"},
		{Name: "GET /api/v2/agents/{session_id}", Method: http.MethodGet, Pattern: "/api/v2/agents/{session_id}", Group: "agents"},
		{Name: "GET /api/v2/agents", Method: http.MethodGet, Pattern: "/api/v2/agents", Group: "agents",
			Of: "/api/v2/agents/{session_id}", Noun: "agent session", Label: "title"},
	}
	catalogue, err := goingapi.New(append([]goingapi.Operation{message}, reads...), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	world := &callWorld{catalogue: catalogue, records: map[string]string{
		"/api/v2/issues/DEMO-18":           `{"key":"DEMO-18","project":"DEMO","title":"Page breaks"}`,
		"/api/v2/agents/session-tester-01": `{"session_id":"session-tester-01","title":"Tester of DEMO-18","roles":["tester"]}`,
	}}
	for delivery, words := range map[string]string{"steer": "a steer", "btw": "a BTW"} {
		row := callRow(t, 0, `{"method":"POST","path":"/api/v2/issues/DEMO-18/messages","body":{"body":"Please rerun.","delivery":"`+delivery+`","target":"session:session-tester-01"}}`)
		shown, err := Observe(context.Background(), world.lookups(), row)
		if err != nil {
			t.Fatalf("observe the row: %v", err)
		}
		if want := "Message to “Tester of DEMO-18” on DEMO-18 · as " + words + ": message Please rerun."; shown.Says != want {
			t.Errorf("a %s message says %q, want %q", delivery, shown.Says, want)
		}
		headed := map[string]bool{}
		for _, value := range shown.Values {
			headed[value.Name] = value.Head
		}
		if want := map[string]bool{"key": true, "body": false, "delivery": true, "target": true}; !maps.Equal(headed, want) {
			t.Errorf("a %s message heads its values %v, want %v", delivery, headed, want)
		}
	}
}
