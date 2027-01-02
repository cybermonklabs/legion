package routing

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
)

type versionJSON struct {
	Number int    `json:"number"`
	Text   string `json:"text"`
}

type versionInput struct {
	Number string `path:"number"`
	Format string `query:"format"`
}

func TestAnAnswerOfJSONOrBytesByRequestIsWrittenAndDecodedBothWays(t *testing.T) {
	t.Parallel()
	op := Operation[versionInput, RawOrJSON[versionJSON]]{Huma: huma.Operation{Method: http.MethodGet, Path: "/versions/{number}"}}
	if stated := op.Facts().Answers; stated.Response != (versionJSON{}) || stated.Status != http.StatusOK {
		t.Errorf("the operation states the answer %+v, want 200 with the output's JSON type", stated)
	}
	binding := Bind(op, func(_ context.Context, in *versionInput) (*RawOrJSON[versionJSON], error) {
		if in.Format == "raw" {
			return &RawOrJSON[versionJSON]{Status: http.StatusOK, ContentType: "text/plain; charset=utf-8", Body: []byte("v" + in.Number + " & text\n")}, nil
		}
		return &RawOrJSON[versionJSON]{Status: http.StatusOK, ContentType: "application/json", Body: versionJSON{Number: 3, Text: "v3 & text"}}, nil
	}, Hooks{})
	server := serve(t, nil, func(r *http.Request) *Request {
		return &Request{Query: decodedQuery(t, op.Facts(), r), PathValue: r.PathValue, Version: 2}
	}, binding)

	status, header, body := send(t, http.MethodGet, server.URL+"/api/v2/versions/3?format=raw", nil)
	if status != http.StatusOK || header.Get("Content-Type") != "text/plain; charset=utf-8" || string(body) != "v3 & text\n" {
		t.Errorf("the bytes answer is %d %q: %q, want 200 text/plain with the handler's bytes", status, header.Get("Content-Type"), body)
	}
	status, header, body = send(t, http.MethodGet, server.URL+"/api/v2/versions/3?format=json", nil)
	var written versionJSON
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&written); status != http.StatusOK || header.Get("Content-Type") != "application/json" || err != nil ||
		written != (versionJSON{Number: 3, Text: "v3 & text"}) {
		t.Errorf("the JSON answer is %d %q: %s (%v), want 200 application/json holding the handler's value alone", status, header.Get("Content-Type"), body, err)
	}

	raw, err := op.Call(context.Background(), server.Client(), server.URL, versionInput{Number: "3", Format: "raw"})
	if got, _ := raw.Output.Body.([]byte); err != nil || string(got) != "v3 & text\n" || raw.Output.ContentType != "text/plain; charset=utf-8" {
		t.Errorf("the called bytes answer is %+v, %v, want its bytes and content type", raw.Output, err)
	}
	asJSON, err := op.Call(context.Background(), server.Client(), server.URL, versionInput{Number: "3", Format: "json"})
	if err != nil || asJSON.Output.Body != (versionJSON{Number: 3, Text: "v3 & text"}) || asJSON.Output.ContentType != "application/json" {
		t.Errorf("the called JSON answer is %+v, %v, want the operation's JSON type decoded", asJSON.Output, err)
	}
	if _, err := op.Decode(http.StatusOK, http.Header{"Content-Type": {"application/json"}}, []byte(`{"number":3,"extra":1}`)); err == nil {
		t.Error("a JSON answer with a member the operation's JSON type lacks decoded")
	}
}

func TestAStreamDecodesIntoItsFrames(t *testing.T) {
	t.Parallel()
	op := Operation[rawOperationInput, Stream]{Huma: huma.Operation{Method: http.MethodGet, Path: "/stream"}}
	frames := []string{"id: 1\ndata: one\n\n", "id: 2\ndata: two & more\n\n", "data: last"}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, strings.Join(frames, ""))
	}))
	t.Cleanup(server.Close)
	answer, err := op.Call(t.Context(), server.Client(), server.URL, rawOperationInput{})
	if want := fmt.Sprintf("%q", frames); err != nil || fmt.Sprintf("%q", answer.Frames) != want {
		t.Errorf("the called stream's frames are %q, %v, want %s", answer.Frames, err, want)
	}
}
