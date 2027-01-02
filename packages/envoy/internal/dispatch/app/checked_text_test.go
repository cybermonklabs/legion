//go:build testhooks

package app_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type textToCheck struct {
	Text string `json:"text"`
}

type textToCheckInput struct{ Body textToCheck }

type textToCheckOutput struct{ Body textToCheck }

const refusedText = "text"

type textServer struct {
	forms   map[string]routing.BodyForm
	handled map[string]int
	send    func(path, body string) *httptest.ResponseRecorder
}

// serveTexts serves operations that answer the text they are sent, whose requests Huma reads. The chain
// reads such a body before Huma does, and leaves one that no log may hold to Huma alone, so that a test
// that asks each of them holds both reads.
func serveTexts(t *testing.T) textServer {
	t.Helper()
	handled := map[string]int{}
	forms := map[string]routing.BodyForm{
		"/scratch-texts":                   {},
		"/scratch-sensitive-texts":         {Sensitive: true},
		"/scratch-checked-texts":           {TextChecked: true},
		"/scratch-checked-sensitive-texts": {TextChecked: true, Sensitive: true},
	}
	set := routing.NewSet("scratch", routing.Policy{})
	var bindings []routing.Binding
	for path, body := range forms {
		bindings = append(bindings, routing.Bind(routing.Declare(set, routing.Operation[textToCheckInput, textToCheckOutput]{
			Huma: huma.Operation{Method: http.MethodPost, Path: path, Description: "Check a text."},
			Policy: routing.Policy{
				Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightDeployment, Kind: routing.KindComputation,
				Scope: routing.ScopeNoWrite, Versions: routing.OnlyV2,
			},
			Body: body,
		}), func(_ context.Context, in *textToCheckInput) (*textToCheckOutput, error) {
			handled[path]++
			if strings.ContainsRune(in.Body.Text, 0) {
				return nil, huma.ErrorWithHeaders(apicode.Refuse(apicode.NULCharacter, "the text holds U+0000"),
					http.Header{contracts.TextRefusalHeader: {refusedText}})
			}
			return &textToCheckOutput{Body: in.Body}, nil
		}, scratchHooks))
	}
	server := apptest.New(t, apptest.WithDatabase(storetest.Open(t)), apptest.WithModule(apptest.Serving("scratch", bindings...)))
	send := func(path, body string) *httptest.ResponseRecorder {
		request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v2"+path, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set(identity.UserHeader, "alice")
		response := httptest.NewRecorder()
		server.Mux.ServeHTTP(response, request)
		return response
	}
	return textServer{forms, handled, send}
}

func TestANULReachesOnlyTheHandlerThatChecksItsText(t *testing.T) {
	t.Parallel()
	server := serveTexts(t)
	send, handled := server.send, server.handled
	for path, body := range server.forms {
		if answer := send(path, `{"text":"plain"}`); answer.Code != http.StatusOK || handled[path] != 1 {
			t.Errorf("%s answered a plain text %d %s from %d runs of its handler, want 200 from one", path, answer.Code, answer.Body, handled[path])
		}
		code, mark, runs := apicode.InvalidInput, "", 1
		if body.TextChecked {
			code, mark, runs = apicode.NULCharacter, refusedText, 2
		}
		answer := send(path, `{"text":"a\u0000b"}`)
		if answer.Code != http.StatusBadRequest || !strings.Contains(answer.Body.String(), codeOf(code.Name())) ||
			answer.Header().Get(contracts.TextRefusalHeader) != mark || handled[path] != runs {
			t.Errorf("%s answered U+0000 with %d %s, %s: %q, after %d runs of its handler, want 400 %s, %q, after %d", path,
				answer.Code, answer.Body, contracts.TextRefusalHeader, answer.Header().Get(contracts.TextRefusalHeader), handled[path], code.Name(), mark, runs)
		}
	}
}

func TestAHandlerGetsTextThatIsNotUTF8WithItsReplacement(t *testing.T) {
	t.Parallel()
	server := serveTexts(t)
	for name, sent := range map[string]string{
		"half of a surrogate pair": `{"text":"a\ud800b"}`, "a byte that is not UTF-8": "{\"text\":\"a\xffb\"}",
	} {
		for path := range server.forms {
			answer := server.send(path, sent)
			var got textToCheck
			if err := json.Unmarshal(answer.Body.Bytes(), &got); err != nil || answer.Code != http.StatusOK || got.Text != "a\ufffdb" {
				t.Errorf("%s answered %s with %d %s, want 200 and the handler's text with U+FFFD", path, name, answer.Code, answer.Body)
			}
		}
	}
}
