package goingplan

import (
	"context"
	"encoding/json"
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
