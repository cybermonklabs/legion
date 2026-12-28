package routing

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/danielgtaylor/huma/v2"
)

type versionQuery struct {
	Format string `query:"format"`
}

type versionJSON struct {
	Number int    `json:"number"`
	Text   string `json:"text"`
}

type versionInput = In[versionQuery, struct{}]

func TestAnAnswerOfJSONOrBytesByRequestIsWrittenAndDecodedBothWays(t *testing.T) {
	op := Operation[versionInput, RawOrJSON]{
		Huma:    huma.Operation{Method: http.MethodGet, Path: "/versions/{number}"},
		Query:   versionQuery{},
		Answers: AnswerSet{Response: versionJSON{}},
	}
	binding := Bind(op, func(_ context.Context, in *versionInput) (*RawOrJSON, error) {
		if in.Query().Format == "raw" {
			return &RawOrJSON{Status: http.StatusOK, ContentType: "text/plain; charset=utf-8", Body: []byte("v" + in.Path("number") + " & text\n")}, nil
		}
		return &RawOrJSON{Status: http.StatusOK, ContentType: "application/json", Body: versionJSON{Number: 3, Text: "v3 & text"}}, nil
	}, Hooks{})
	server := serve(t, 2, nil, func(r *http.Request) *Request {
		return &Request{Query: versionQuery{Format: r.URL.Query().Get("format")}, PathValues: map[string]string{"number": r.PathValue("number")}, Version: 2}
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

	raw, err := op.Call(context.Background(), server.Client(), server.URL, []string{"3"}, versionQuery{Format: "raw"}, nil)
	if got, _ := raw.Output.Body.([]byte); err != nil || string(got) != "v3 & text\n" || raw.Output.ContentType != "text/plain; charset=utf-8" {
		t.Errorf("the called bytes answer is %+v, %v, want its bytes and content type", raw.Output, err)
	}
	asJSON, err := op.Call(context.Background(), server.Client(), server.URL, []string{"3"}, versionQuery{Format: "json"}, nil)
	if err != nil || asJSON.Output.Body != (versionJSON{Number: 3, Text: "v3 & text"}) || asJSON.Output.ContentType != "application/json" {
		t.Errorf("the called JSON answer is %+v, %v, want the operation's JSON type decoded", asJSON.Output, err)
	}
	if _, err := op.Decode(http.StatusOK, http.Header{"Content-Type": {"application/json"}}, []byte(`{"number":3,"extra":1}`)); err == nil {
		t.Error("a JSON answer with a member the operation's JSON type lacks decoded")
	}
}

// signalingBody tells the test each time a read of the answer returned bytes, so the server writes
// its next frame only after the client read the last one, and each flush is read on its own.
type signalingBody struct {
	io.ReadCloser
	read chan<- struct{}
}

func (body signalingBody) Read(b []byte) (int, error) {
	n, err := body.ReadCloser.Read(b)
	if n > 0 {
		body.read <- struct{}{}
	}
	return n, err
}

type signalingTransport struct {
	read chan<- struct{}
}

func (transport signalingTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := http.DefaultTransport.RoundTrip(request)
	if err == nil {
		response.Body = signalingBody{ReadCloser: response.Body, read: transport.read}
	}
	return response, err
}

func TestACalledStreamKeepsItsFramesAndItsFlushes(t *testing.T) {
	op := Operation[rawOperationInput, Stream]{Huma: huma.Operation{Method: http.MethodGet, Path: "/stream"}}
	frames := []string{"id: 1\ndata: one\n\n", "id: 2\ndata: two & more\n\n", "data: last"}
	read := make(chan struct{}, len(frames))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		for index, frame := range frames {
			if index > 0 {
				<-read
			}
			io.WriteString(w, frame)
			w.(http.Flusher).Flush()
		}
	}))
	t.Cleanup(server.Close)

	client := &http.Client{Transport: signalingTransport{read: read}}
	answer, err := op.Call(context.Background(), client, server.URL, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("%q", frames); fmt.Sprintf("%q", answer.Frames) != want {
		t.Errorf("the called stream's frames are %q, want %s", answer.Frames, want)
	}
	var want []int
	for _, frame := range frames {
		want = append(want, len(frame)+lastOffset(want))
	}
	if fmt.Sprint(answer.Flushes) != fmt.Sprint(want) {
		t.Errorf("the called stream's flushes end at %v, want after each frame: %v", answer.Flushes, want)
	}
	decoded, err := op.Decode(http.StatusOK, http.Header{"Content-Type": {"text/event-stream"}}, []byte(frames[0]+frames[1]))
	if err != nil || len(decoded.Frames) != 2 || string(decoded.Frames[1]) != frames[1] || decoded.Flushes != nil {
		t.Errorf("Decode of a stream on its own gave frames %q and flushes %v (%v), want its two frames and no flushes", decoded.Frames, decoded.Flushes, err)
	}
}

// lastOffset is the last of offsets, which run up from 0.
func lastOffset(offsets []int) int {
	if len(offsets) == 0 {
		return 0
	}
	return offsets[len(offsets)-1]
}
