package routing

import (
	"context"
	"mime"
	"net/http"
	"regexp"
	"strconv"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
)

// EventStreamType is the content type of an event stream.
const EventStreamType = "text/event-stream"

const eventsAnswerText = "A request accepting text/event-stream gets the answer as event:/data: frames and not one JSON body."

// JSONOrEvents is the output of a read that answers a T as JSON, and an event stream in its place
// to a request that asks for one (Chain.AsksEvents). A handler gives Body, or what Events makes.
type JSONOrEvents[T any] struct {
	Body   T
	events func(w http.ResponseWriter, r *http.Request)
}

// Events is the answer that stream writes, its headers and its status included. A refusal is the
// handler's error, before it returns this: once stream runs, the request has its answer.
func Events[T any](stream func(w http.ResponseWriter, r *http.Request)) *JSONOrEvents[T] {
	return &JSONOrEvents[T]{events: stream}
}

func (answer *JSONOrEvents[T]) write(ctx huma.Context) {
	r, w := humago.Unwrap(ctx)
	if answer.events != nil {
		answer.events(w, r)
		return
	}
	WriteJSON(w, http.StatusOK, answer.Body)
}

type eventsAnswer interface{ write(ctx huma.Context) }

func answersEvents[O any]() bool {
	_, events := any((*O)(nil)).(eventsAnswer)
	return events
}

// AsksEvents says whether the request asks for an event stream, as AcceptsEvents reads it.
func (chain *Chain) AsksEvents() bool { return AcceptsEvents(chain.request.Headers) }

var acceptMember = regexp.MustCompile(`(?:[^,"]|"(?:[^"\\]|\\.)*"?)+`)

// AcceptsEvents says whether a request with these headers asks for an event stream: one of its
// Accept lines names the type, and with no weight of 0. A wildcard does not name it.
func AcceptsEvents(headers http.Header) bool {
	for _, line := range headers.Values("Accept") {
		for _, member := range acceptMember.FindAllString(line, -1) {
			named, parameters, _ := mime.ParseMediaType(member)
			weight, err := strconv.ParseFloat(parameters["q"], 64)
			if refused := err == nil && weight == 0; named == EventStreamType && !refused {
				return true
			}
		}
	}
	return false
}

// registerTyped registers answer on api. Huma writes its output, but for one that can be events:
// that one writes itself, and each answer to a request that reached its handler says that it varies
// by Accept.
func registerTyped[I, O any](api huma.API, registered huma.Operation, answer func(context.Context, *I) (*O, error)) {
	if !answersEvents[O]() {
		huma.Register(api, registered, answer)
		return
	}
	huma.Register(api, registered, func(ctx context.Context, input *I) (*Stream, error) {
		if request, ok := RequestOf(ctx); ok {
			request.writer.Header().Add("Vary", "Accept")
		}
		output, err := answer(ctx, input)
		if err != nil {
			return nil, err
		}
		return &Stream{Body: any(output).(eventsAnswer).write}, nil
	})
}
