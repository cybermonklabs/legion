package routing_test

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

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type draft struct {
	Issue string `json:"issue"`
	Words string `json:"words"`
}

type readDraftInput struct {
	routing.Chain
	Key string `path:"key"`
	At  string `query:"at"`
}

type draftOutput struct{ Body draft }

const firstFrame, lastFrame = "event: draft\ndata: \"Ship\"\n\n", "event: end\ndata: {}\n\n"

func draftOf(in *readDraftInput, events bool) (draft, error) {
	switch {
	case in.Key == "GONE-1":
		return draft{}, routing.NewProblem(http.StatusNotFound, "NOT_FOUND", "no such draft", map[string]any{"code": "NOT_FOUND"}, nil)
	case in.At != "" && !events:
		return draft{}, routing.NewProblem(http.StatusBadRequest, "INVALID_INPUT", "at is for the events", map[string]any{"code": "INVALID_INPUT"}, nil)
	}
	return draft{Issue: in.Key, Words: "red & <blue>"}, nil
}

func readDraft(_ context.Context, in *readDraftInput) (*routing.JSONOrEvents[draft], error) {
	read, err := draftOf(in, in.AsksEvents())
	if err != nil {
		return nil, err
	}
	if in.AsksEvents() {
		return routing.Events[draft](func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", routing.EventStreamType)
			_, _ = io.WriteString(w, firstFrame+lastFrame)
		}), nil
	}
	return &routing.JSONOrEvents[draft]{Body: read}, nil
}

func eventsOperation(name, method string) routing.Operation[readDraftInput, routing.JSONOrEvents[draft]] {
	return routing.DeclarePlain(routing.NewSet(name, routing.Policy{}), routing.Operation[readDraftInput, routing.JSONOrEvents[draft]]{
		Huma: huma.Operation{Method: method, Path: "/issues/{key}/" + name},
	})
}

func draftRequest(path string, accept ...string) *http.Request {
	request := httptest.NewRequest(http.MethodGet, path, nil)
	request.Header["Accept"] = accept
	return request
}

// TestAReadAnswersJSONOrEventsByAccept: both binds choose by what the client accepts, a refusal comes
// before the first frame in the operation's own form, and the JSON is, to the byte, what an operation
// of JSON alone answers.
func TestAReadAnswersJSONOrEventsByAccept(t *testing.T) {
	plain, filled := eventsOperation("plain-drafts", http.MethodGet), eventsOperation("filled-drafts", http.MethodGet)
	alone := routing.DeclarePlain(routing.NewSet("alone", routing.Policy{}), routing.Operation[readDraftInput, draftOutput]{
		Huma: huma.Operation{Method: http.MethodGet, Path: "/issues/{key}/alone"},
	})
	mux, _ := server(t,
		routing.BindPlain(plain, readDraft, routing.Hooks{}), routing.BindDecoded(filled, readDraft, routing.Hooks{}),
		routing.BindPlain(alone, func(_ context.Context, in *readDraftInput) (*draftOutput, error) {
			read, err := draftOf(in, false)
			return &draftOutput{read}, err
		}, routing.Hooks{}))
	answer := func(request *http.Request) (string, http.Header) {
		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, request)
		return fmt.Sprintf("%d %s %s", recorder.Code, recorder.Header().Get("Content-Type"), recorder.Body), recorder.Header()
	}
	asJSON, _ := answer(draftRequest("/api/v2/issues/A-1/alone"))
	asEvents := "200 text/event-stream " + firstFrame + lastFrame
	for _, name := range []string{"plain-drafts", "filled-drafts"} {
		for _, test := range []struct {
			path   string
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
			{"GONE-1", nil, `404 application/json {"code":"NOT_FOUND"}` + "\n"},
			{"GONE-1", []string{"text/event-stream"}, `404 application/json {"code":"NOT_FOUND"}` + "\n"},
		} {
			got, header := answer(draftRequest("/api/v2/issues/"+test.path+"/"+name, test.accept...))
			if got != test.want || !slices.Equal(header.Values("Vary"), []string{"Accept"}) {
				t.Errorf("%s of %s accepting %q answers %q, which varies by %q, want %q by Accept", name, test.path, test.accept, got, header.Values("Vary"), test.want)
			}
		}
	}
	if got, _ := answer(draftRequest("/api/v2/issues/A-1/plain-drafts?at=noon")); !strings.HasPrefix(got, `400 application/json {"code":"INVALID_INPUT"}`) {
		t.Errorf("at with no event stream asked for answers %q, want the handler's 400", got)
	}
}

// TestEventsLeaveOneByOne: the client has the first frame while the stream still runs, and the stream
// hears that the client went.
func TestEventsLeaveOneByOne(t *testing.T) {
	op := eventsOperation("slow-drafts", http.MethodGet)
	left := make(chan struct{})
	mux, _ := server(t, routing.BindPlain(op, func(context.Context, *readDraftInput) (*routing.JSONOrEvents[draft], error) {
		return routing.Events[draft](func(w http.ResponseWriter, r *http.Request) {
			defer close(left)
			w.Header().Set("Content-Type", routing.EventStreamType)
			_, _ = io.WriteString(w, firstFrame)
			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Error(err)
			}
			<-r.Context().Done()
		}), nil
	}, routing.Hooks{}))
	served := httptest.NewServer(mux)
	t.Cleanup(served.Close)
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, served.URL+"/api/v2/issues/A-1/slow-drafts", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := served.Client().Do(request)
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
	op := eventsOperation("read-drafts", http.MethodGet)
	events := http.Header{"Content-Type": {"text/event-stream; charset=utf-8"}}
	value, err := op.Decode(http.StatusOK, http.Header{"Content-Type": {"application/json"}}, []byte(`{"issue":"A-1","words":"Ship"}`))
	if err != nil || value.Output.Body != (draft{"A-1", "Ship"}) || value.Frames != nil {
		t.Errorf("the JSON decodes into %+v and the frames %q, %v", value.Output, value.Frames, err)
	}
	frames, err := op.Decode(http.StatusOK, events, []byte(firstFrame+lastFrame))
	if want := fmt.Sprintf("%q", []string{firstFrame, lastFrame}); err != nil || fmt.Sprintf("%q", frames.Frames) != want {
		t.Errorf("the events decode into the frames %q, %v, want %s", frames.Frames, err, want)
	}
	if _, err := (routing.Operation[readDraftInput, draftOutput]{}).Decode(http.StatusOK, events, []byte(firstFrame)); err == nil {
		t.Error("an operation of JSON alone decoded a stream")
	}
}

// TestAnOperationOfJSONOrEventsStatesBothContentTypes, and the server starts with none that is a write,
// whose answer the layer of its recipients holds.
func TestAnOperationOfJSONOrEventsStatesBothContentTypes(t *testing.T) {
	op := eventsOperation("stated-drafts", http.MethodGet)
	stated := op.Facts().Answers
	if stated.Response != (draft{}) || !slices.Equal(stated.OpaqueContentTypes, []string{routing.EventStreamType}) || stated.Opaque == "" {
		t.Errorf("the operation states %+v, want the JSON type, the event stream and a text", stated)
	}
	own := routing.DeclarePlain(routing.NewSet("own", routing.Policy{}), routing.Operation[readDraftInput, routing.JSONOrEvents[draft]]{
		Huma: huma.Operation{Method: http.MethodGet, Path: "/own"}, Answers: routing.AnswerSet{Opaque: "its own text"},
	})
	if got := own.Facts().Answers.Opaque; got != "its own text" {
		t.Errorf("an operation with a text of its own states %q", got)
	}
	write := eventsOperation("written-drafts", http.MethodPost)
	err := routing.Compose(nil, routing.Layer{}, []routing.Binding{routing.BindPlain(write, readDraft, routing.Hooks{})})
	if err == nil || !strings.Contains(err.Error(), "POST /issues/{key}/written-drafts") {
		t.Errorf("a write that can answer an event stream composes with %v, want a refusal that names it", err)
	}
}
