package routing

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"testing"

	"github.com/danielgtaylor/huma/v2"
)

type eventsRead struct {
	Number string `json:"number"`
}

// TestAnOrdinaryHumaOperationAnswersJSONOrEvents registers the operation with huma.Register alone, with
// its two content types stated as Huma has them: the output type needs no declaration of this package
// to answer either, and the document holds what the operation states.
func TestAnOrdinaryHumaOperationAnswersJSONOrEvents(t *testing.T) {
	var registry huma.Registry
	var document *huma.OpenAPI
	ordinary := Binding{
		typed: true, handled: true,
		facts: OperationFacts{Ref: OperationRef{http.MethodGet, "/versions/{number}"}, Huma: huma.Operation{Method: http.MethodGet, Path: "/versions/{number}"}},
		register: func(api huma.API, operation huma.Operation) {
			document = api.OpenAPI()
			registry = document.Components.Schemas
			operation.Responses = map[string]*huma.Response{"200": {Description: "the version, or its events", Content: map[string]*huma.MediaType{
				"application/json": {Schema: registry.Schema(reflect.TypeFor[eventsRead](), true, "")}, EventStreamType: {},
			}}}
			huma.Register(api, operation, func(ctx context.Context, in *struct {
				Number string `path:"number"`
			}) (*JSONOrEvents[eventsRead], error) {
				if !AsksEvents(ctx) {
					return AsJSON(eventsRead{in.Number}), nil
				}
				return AsEvents[eventsRead](func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", EventStreamType)
					_, _ = io.WriteString(w, "event: end\ndata: {}\n\n")
				}), nil
			})
		},
	}
	server := serve(t, nil, func(r *http.Request) *Request { return &Request{PathValue: r.PathValue, Headers: r.Header} }, ordinary)
	for accept, want := range map[string]string{
		"*/*":           `application/json {"number":"3"}` + "\n",
		EventStreamType: EventStreamType + " event: end\ndata: {}\n\n",
	} {
		status, header, body := send(t, http.MethodGet, server.URL+"/api/v2/versions/3", http.Header{"Accept": {accept}})
		if got := header.Get("Content-Type") + " " + string(body); status != http.StatusOK || got != want || header.Get("Vary") != "Accept" {
			t.Errorf("accepting %s, the operation answers %d %q, which varies by %q, want %q by Accept", accept, status, got, header.Get("Vary"), want)
		}
	}
	stated, err := json.Marshal(document.Paths["/api/v2/versions/{number}"].Get.Responses["200"].Content)
	if want := `{"application/json":{"schema":{"$ref":"#/components/schemas/EventsRead"}},"text/event-stream":{}}`; err != nil || string(stated) != want {
		t.Errorf("the document states %s, %v, want %s", stated, err, want)
	}
}
