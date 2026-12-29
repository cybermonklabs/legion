package routing

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
)

type windowInput = In[struct{}, struct{}]

type windowOutput struct {
	Body struct {
		Window string `json:"window"`
	}
}

func windowOperation(path string, undecoded bool) Operation[windowInput, windowOutput] {
	return Operation[windowInput, windowOutput]{
		Huma:   huma.Operation{Method: http.MethodGet, Path: path},
		Policy: Policy{Undecoded: undecoded},
	}
}

func TestAnUndecodedOperationReadsItsInputThroughItsReader(t *testing.T) {
	reads := 0
	binding := Bind(windowOperation("/window", true), func(_ context.Context, in *windowInput) (*windowOutput, error) {
		read, err := in.ReadInput()
		if err != nil {
			return nil, NewProblem(http.StatusBadRequest, "INVALID_QUERY", err.Error(), map[string]string{"code": "INVALID_QUERY", "error": err.Error()}, nil)
		}
		output := &windowOutput{}
		output.Body.Window = read.(string)
		return output, nil
	}, Hooks{}).WithInputReader(func(r *http.Request) (any, error) {
		reads++
		window := r.URL.Query().Get("window")
		if strings.Contains(window, ".") {
			return nil, errors.New("window must be whole hours")
		}
		return window, nil
	})
	server := serve(t, 2, nil, func(*http.Request) *Request { return &Request{Version: 2} }, binding)
	if reads != 0 {
		t.Fatalf("composing read the input %d times, want none before a request", reads)
	}
	status, _, body := send(t, http.MethodGet, server.URL+"/api/v2/window?window=24&unknown=1", nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"window":"24"`) || reads != 1 {
		t.Errorf("the read answered %d: %s after %d reads, want 200 with the reader's value, read once", status, body, reads)
	}
	status, _, body = send(t, http.MethodGet, server.URL+"/api/v2/window?window=1.5", nil)
	if status != http.StatusBadRequest || !strings.Contains(string(body), "whole hours") {
		t.Errorf("a fractional window answered %d: %s, want the reader's refusal", status, body)
	}
}

func TestTheCompositionRefusesAReaderThatDoesNotMatchTheDecoder(t *testing.T) {
	handler := func(context.Context, *windowInput) (*windowOutput, error) { return &windowOutput{}, nil }
	reader := func(*http.Request) (any, error) { return nil, nil }
	cases := []struct {
		name    string
		binding Binding
		names   string
	}{
		{"an undecoded operation with no reader", Bind(windowOperation("/undecoded", true), handler, Hooks{}), "GET /undecoded"},
		{"a decoded operation with a reader", Bind(windowOperation("/decoded", false), handler, Hooks{}).WithInputReader(reader), "GET /decoded"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			config := huma.DefaultConfig("routing test", "1")
			config.OpenAPIPath, config.DocsPath, config.SchemasPath = "", "", ""
			served, err := Compose(humago.New(http.NewServeMux(), config), 2, testLayer(nil, func(*http.Request) *Request { return &Request{} }, nil), []Binding{c.binding})
			if err == nil || !strings.Contains(err.Error(), c.names) || served != nil {
				t.Errorf("the composition answered %v, %v, want a refusal naming %s before it serves anything", served, err, c.names)
			}
		})
	}
}
