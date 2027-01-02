package routing

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
)

type draftedWords struct {
	Issue string `json:"issue"`
	Words string `json:"words"`
}

type readDraftInput struct {
	Issue string `path:"issue"`
}

type draftedOutput struct{ Body draftedWords }

const firstFrame, lastFrame = "event: draft\ndata: \"Ship\"\n\n", "event: end\ndata: {}\n\n"

func draftOf(issue string) (draftedWords, error) {
	if issue == "GONE-1" {
		return draftedWords{}, NewProblem(http.StatusNotFound, "NOT_FOUND", "no such draft", map[string]any{"code": "NOT_FOUND"}, nil)
	}
	return draftedWords{Issue: issue, Words: "red & <blue>"}, nil
}

func readDraft(ctx context.Context, in *readDraftInput) (*JSONOrEvents[draftedWords], error) {
	events := AsksEvents(ctx)
	read, err := draftOf(in.Issue)
	if err != nil {
		return nil, err
	}
	if events {
		return AsEvents[draftedWords](func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", EventStreamType)
			_, _ = io.WriteString(w, firstFrame+lastFrame)
		}), nil
	}
	return AsJSON(read), nil
}

func eventsOperation() Operation[readDraftInput, JSONOrEvents[draftedWords]] {
	return Operation[readDraftInput, JSONOrEvents[draftedWords]]{
		Huma:   huma.Operation{Method: http.MethodGet, Path: "/issues/{issue}/draft"},
		Policy: Policy{Versions: OnlyV2},
	}
}

func requestAsSent(r *http.Request) *Request {
	return &Request{PathValue: r.PathValue, Headers: r.Header, Version: 2}
}

// TestAReadAnswersJSONOrEventsByAccept: whoever reads the request, the handler chooses by what the client
// accepts, a refusal comes before the first frame in the form of every refusal, and the JSON is, to the
// byte, what WriteJSON writes.
func TestAReadAnswersJSONOrEventsByAccept(t *testing.T) {
	bindings := []Binding{
		Bind(eventsOperation(), readDraft, Hooks{}),
		Bind(Operation[readDraftInput, draftedOutput]{Huma: huma.Operation{Method: http.MethodGet, Path: "/issues/{issue}/alone"}, Policy: Policy{Versions: OnlyV2}},
			func(_ context.Context, in *readDraftInput) (*draftedOutput, error) {
				read, err := draftOf(in.Issue)
				return &draftedOutput{read}, err
			}, Hooks{}),
	}
	for reader, handler := range map[string]http.Handler{"Huma": serveRead(t, false, bindings...), "the decoder": compose(t, nil, requestAsSent, bindings...)} {
		answer := func(path string, accept []string) (string, []string) {
			request := httptest.NewRequest(http.MethodGet, "/api/v2/issues/"+path, nil)
			request.Header["Accept"] = accept
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			return fmt.Sprintf("%d %s %s", recorder.Code, recorder.Header().Get("Content-Type"), recorder.Body), recorder.Header().Values("Vary")
		}
		written := httptest.NewRecorder()
		WriteJSON(written, http.StatusOK, draftedWords{Issue: "A-1", Words: "red & <blue>"})
		asJSON := fmt.Sprintf("%d %s %s", written.Code, written.Header().Get("Content-Type"), written.Body)
		asEvents := "200 text/event-stream " + firstFrame + lastFrame
		refused, _ := answer("GONE-1/alone", nil)
		for _, test := range []struct {
			issue  string
			accept []string
			want   string
		}{
			{"A-1", nil, asJSON},
			{"A-1", []string{"*/*"}, asJSON},
			{"A-1", []string{"text/*"}, asJSON},
			{"A-1", []string{"text/event-stream;q=0"}, asJSON},
			{"A-1", []string{`application/json;profile="a,text/event-stream,b"`}, asJSON},
			{"A-1", []string{"text/event-stream"}, asEvents},
			{"A-1", []string{"application/json, TEXT/Event-Stream;q=0.5"}, asEvents},
			{"A-1", []string{"application/json", "text/event-stream"}, asEvents},
			{"GONE-1", nil, refused},
			{"GONE-1", []string{"text/event-stream"}, refused},
		} {
			got, varies := answer(test.issue+"/draft", test.accept)
			if got != test.want || !slices.Equal(varies, []string{"Accept"}) {
				t.Errorf("where %s reads the request, %s accepting %q answers %q, which varies by %q, want %q by Accept", reader, test.issue, test.accept, got, varies, test.want)
			}
		}
	}
}

// TestEventsLeaveOneByOne: the client has the first frame while the stream still runs, and the stream
// hears that the client went.
func TestEventsLeaveOneByOne(t *testing.T) {
	left := make(chan struct{})
	server := serve(t, nil, requestAsSent, Bind(eventsOperation(), func(context.Context, *readDraftInput) (*JSONOrEvents[draftedWords], error) {
		return AsEvents[draftedWords](func(w http.ResponseWriter, r *http.Request) {
			defer close(left)
			w.Header().Set("Content-Type", EventStreamType)
			_, _ = io.WriteString(w, firstFrame)
			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Error(err)
			}
			<-r.Context().Done()
		}), nil
	}, Hooks{}))
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/api/v2/issues/A-1/draft", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if line, err := bufio.NewReader(response.Body).ReadString('\n'); err != nil || line != "event: draft\n" {
		t.Errorf("the client reads %q, %v of a stream that still runs, want its first frame", line, err)
	}
	leave()
	<-left
}

// TestAnAnswerOfJSONOrEventsDecodesByItsContentType: a client reads the value of the one and the frames
// of the other, and a stream where the operation declares none is no value.
func TestAnAnswerOfJSONOrEventsDecodesByItsContentType(t *testing.T) {
	op := eventsOperation()
	events := http.Header{"Content-Type": {"text/event-stream; charset=utf-8"}}
	value, err := op.Decode(http.StatusOK, http.Header{"Content-Type": {"application/json"}}, []byte(`{"issue":"A-1","words":"Ship"}`))
	if err != nil || value.Output.Value() != (draftedWords{"A-1", "Ship"}) || value.Frames != nil {
		t.Errorf("the JSON decodes into %+v and the frames %q, %v", value.Output, value.Frames, err)
	}
	frames, err := op.Decode(http.StatusOK, events, []byte(firstFrame+lastFrame))
	if want := fmt.Sprintf("%q", []string{firstFrame, lastFrame}); err != nil || fmt.Sprintf("%q", frames.Frames) != want {
		t.Errorf("the events decode into the frames %q, %v, want %s", frames.Frames, err, want)
	}
	if _, err := (Operation[readDraftInput, draftedOutput]{}).Decode(http.StatusOK, events, []byte(firstFrame)); err == nil {
		t.Error("an operation of JSON alone decoded a stream")
	}
}

// TestAnOperationOfJSONOrEventsStatesBoth from its output alone: the type of the JSON and the event stream,
// with the operation's own words for the stream where it gives some.
func TestAnOperationOfJSONOrEventsStatesBoth(t *testing.T) {
	silent, worded := eventsOperation(), eventsOperation()
	worded.Answers.Opaque = "the draft's events"
	for want, operation := range map[string]Operation[readDraftInput, JSONOrEvents[draftedWords]]{
		"a request accepting text/event-stream gets event:/data: frames and not one JSON body": silent,
		"the draft's events": worded,
	} {
		stated := operation.Facts().Answers
		if stated.Response != (draftedWords{}) || stated.Status != http.StatusOK || stated.Opaque != want || !slices.Equal(stated.OpaqueContentTypes, []string{EventStreamType}) {
			t.Errorf("the operation states %+v, want 200 with its JSON type and the event stream as %q", stated, want)
		}
	}
}

// TestOnlyAReadThatAnswers200AnswersJSONOrEvents: a write holds its answer until it is complete, and AsJSON
// writes 200.
func TestOnlyAReadThatAnswers200AnswersJSONOrEvents(t *testing.T) {
	for _, form := range []struct {
		method string
		status int
	}{{http.MethodPost, 0}, {http.MethodPut, http.StatusOK}, {http.MethodGet, http.StatusAccepted}} {
		t.Run(fmt.Sprintf("%s %d", form.method, form.status), func(t *testing.T) {
			operation := eventsOperation()
			operation.Huma.Method, operation.Huma.DefaultStatus = form.method, form.status
			defer func() {
				if refusal := fmt.Sprint(recover()); !strings.Contains(refusal, "only a GET that answers 200 can") {
					t.Errorf("the operation is refused with %q, want the rule for JSON or events", refusal)
				}
			}()
			operation.Facts()
		})
	}
}
