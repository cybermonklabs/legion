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

type comparisonJSON struct {
	Outcome string `json:"outcome"`
}

type versionOrComparison struct {
	JSONOf[versionJSON]
	Status int
	Body   any
}

func TestAnAnswerDecodesIntoTheFormThatItsStatusStates(t *testing.T) {
	op := Operation[versionInput, versionOrComparison]{
		Huma:    huma.Operation{Method: http.MethodPost, Path: "/versions/{number}", DefaultStatus: http.StatusCreated},
		Answers: AnswerForm{Also: []StatusBody{{Status: http.StatusOK, Body: comparisonJSON{}}}},
	}
	binding := Bind(op, func(_ context.Context, in *versionInput) (*versionOrComparison, error) {
		if in.Format == "compared" {
			return &versionOrComparison{Status: http.StatusOK, Body: comparisonJSON{Outcome: "passed"}}, nil
		}
		return &versionOrComparison{Status: http.StatusCreated, Body: versionJSON{Number: 3, Text: "v3 & text"}}, nil
	}, Hooks{})
	server := serve(t, nil, func(r *http.Request) *Request {
		return &Request{Query: decodedQuery(t, op.Facts(), r), PathValue: r.PathValue, Version: 2}
	}, binding)

	for _, test := range []struct {
		format string
		status int
		body   any
		own    string
		others string
	}{
		{"created", http.StatusCreated, versionJSON{Number: 3, Text: "v3 & text"}, `{"number":3,"text":"v3 & text"}`, `{"outcome":"passed"}`},
		{"compared", http.StatusOK, comparisonJSON{Outcome: "passed"}, `{"outcome":"passed"}`, `{"number":3,"text":"v3 & text"}`},
	} {
		answer, err := op.Call(t.Context(), server.Client(), server.URL, versionInput{Number: "3", Format: test.format})
		if err != nil || answer.Status != test.status || answer.Output.Body != test.body {
			t.Errorf("the %s answer is %+v, %v, want %d with %+v", test.format, answer, err, test.status, test.body)
		}
		if own, err := op.Decode(test.status, http.Header{"Content-Type": {"application/json"}}, []byte(test.own)); err != nil || own.Output.Body != test.body {
			t.Errorf("the strict decode of the answer %d %s gave %+v, %v, want %+v", test.status, test.own, own.Output, err, test.body)
		}
		if _, err := op.Decode(test.status, http.Header{"Content-Type": {"application/json"}}, []byte(test.others)); err == nil {
			t.Errorf("the strict decode took %s as the answer %d, which states another form", test.others, test.status)
		}
	}
}

type withdrawnJSON struct {
	Reason string `json:"reason"`
}

func TestTwoFormsAtOneStatus(t *testing.T) {
	both := Operation[versionInput, versionOrComparison]{
		Huma:    huma.Operation{Method: http.MethodGet, Path: "/versions/{number}"},
		Answers: AnswerForm{Also: []StatusBody{{Status: http.StatusOK, Body: comparisonJSON{}}}},
	}
	stated := both
	stated.Huma.DefaultStatus = http.StatusOK
	others := both
	others.Huma.DefaultStatus = http.StatusCreated
	others.Answers.Also = []StatusBody{{Status: http.StatusOK, Body: comparisonJSON{}}, {Status: http.StatusOK, Body: withdrawnJSON{}}}
	header := http.Header{"Content-Type": {"application/json"}}
	for _, test := range []struct {
		name   string
		op     Operation[versionInput, versionOrComparison]
		answer string
		want   any
	}{
		{"its own form at 200", stated, `{"number":3,"text":"v3"}`, versionJSON{Number: 3, Text: "v3"}},
		{"the other form at 200", stated, `{"outcome":"passed"}`, comparisonJSON{Outcome: "passed"}},
		{"its own form at the 200 that it leaves out", both, `{"number":3,"text":"v3"}`, versionJSON{Number: 3, Text: "v3"}},
		{"an empty answer", stated, `{}`, versionJSON{}},
		{"the first of two others", others, `{"outcome":"passed"}`, comparisonJSON{Outcome: "passed"}},
		{"the second of two others", others, `{"reason":"late"}`, withdrawnJSON{Reason: "late"}},
	} {
		for _, strict := range []bool{true, false} {
			answer, err := test.op.decode(http.StatusOK, header, []byte(test.answer), strict)
			if err != nil || answer.Output.Body != test.want {
				t.Errorf("%s, strict %t: %s gave %+v, %v, want %+v", test.name, strict, test.answer, answer.Output, err, test.want)
			}
		}
	}

	for _, test := range []struct {
		unstated string
		want     any
	}{
		{`{"number":3,"added":1}`, versionJSON{Number: 3}},
		{`{"outcome":"passed","added":1}`, comparisonJSON{Outcome: "passed"}},
		{`{"number":3,"text":"v3","outcome":"passed"}`, versionJSON{Number: 3, Text: "v3"}},
		{`{"added":1}`, versionJSON{}},
	} {
		if _, err := stated.Decode(http.StatusOK, header, []byte(test.unstated)); err == nil {
			t.Errorf("the strict decode took %s, which neither form at 200 states", test.unstated)
		}
		answer, err := stated.decode(http.StatusOK, header, []byte(test.unstated), false)
		if err != nil || answer.Output.Body != test.want {
			t.Errorf("a shipped client's read of %s gave %+v, %v, want %+v", test.unstated, answer.Output, err, test.want)
		}
	}
	for _, wrong := range []string{`{"number":"bad"}`, `{"outcome":5}`} {
		if answer, err := stated.decode(http.StatusOK, header, []byte(wrong), false); err == nil {
			t.Errorf("a shipped client's read of %s gave %+v, want the error of the form that has the member", wrong, answer.Output)
		}
	}

	bare := stated
	bare.Answers.Also = []StatusBody{{Status: http.StatusAccepted}}
	answer, err := bare.Decode(http.StatusAccepted, header, []byte(`{"number":3}`))
	if err != nil || answer.Output.Body != (versionJSON{Number: 3}) {
		t.Errorf("an answer at a status that states no body gave %+v, %v, want the operation's own form", answer.Output, err)
	}
}

func TestAStreamDecodesIntoItsFrames(t *testing.T) {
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
