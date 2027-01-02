//go:build testhooks

package routing

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
)

// TestAnOrdinaryHumaOperationAnswersJSONOrEvents registers the operation with huma.Register alone, with
// its two content types stated as Huma has them: the output type needs no declaration of this package
// to answer either, only the request value in the context.
func TestAnOrdinaryHumaOperationAnswersJSONOrEvents(t *testing.T) {
	config := huma.DefaultConfig("ordinary", "1")
	config.OpenAPIPath, config.DocsPath, config.SchemasPath, config.CreateHooks = "", "", "", nil
	mux := http.NewServeMux()
	api := humago.New(mux, config)
	schema := api.OpenAPI().Components.Schemas.Schema(reflect.TypeFor[draftedWords](), true, "")
	huma.Register(api, huma.Operation{Method: http.MethodGet, Path: "/drafts/{issue}", Responses: map[string]*huma.Response{
		"200": {Description: "the draft, or its events", Content: map[string]*huma.MediaType{"application/json": {Schema: schema}, EventStreamType: {}}},
	}}, func(ctx context.Context, in *readDraftInput) (*JSONOrEvents[draftedWords], error) {
		if !AsksEvents(ctx) {
			return AsJSON(draftedWords{Issue: in.Issue, Words: "Ship"}), nil
		}
		return AsEvents[draftedWords](func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", EventStreamType)
			_, _ = io.WriteString(w, lastFrame)
		}), nil
	})
	for accept, want := range map[string]string{
		"*/*":           `application/json {"issue":"A-1","words":"Ship"}` + "\n",
		EventStreamType: EventStreamType + " " + lastFrame,
	} {
		request, answer := httptest.NewRequest(http.MethodGet, "/drafts/A-1", nil), httptest.NewRecorder()
		request.Header.Set("Accept", accept)
		mux.ServeHTTP(answer, request.WithContext(WithRequest(request.Context(), &Request{Headers: request.Header, writer: answer})))
		if got := answer.Header().Get("Content-Type") + " " + answer.Body.String(); answer.Code != http.StatusOK || got != want || answer.Header().Get("Vary") != "Accept" {
			t.Errorf("accepting %s, the operation answers %d %q, which varies by %q, want %q by Accept", accept, answer.Code, got, answer.Header().Get("Vary"), want)
		}
	}
	stated, err := json.Marshal(api.OpenAPI().Paths["/drafts/{issue}"].Get.Responses["200"].Content)
	if want := `{"application/json":{"schema":{"$ref":"#/components/schemas/DraftedWords"}},"text/event-stream":{}}`; err != nil || string(stated) != want {
		t.Errorf("the document states %s, %v, want %s", stated, err, want)
	}
}
