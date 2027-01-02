package routing

import (
	"context"
	"mime"
	"net/http"
	"regexp"
	"slices"
	"strconv"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
)

// EventStreamType is the content type of an event stream.
const EventStreamType = "text/event-stream"

// JSONOrEvents is an answer that is JSON or an event stream by request: AsJSON holds a T, which is
// written as every JSON answer is, and AsEvents a stream, for a request that asks for one (AsksEvents).
// A refusal is the handler's error in place of it: once Body runs, the request has its answer. Only a GET
// that answers 200 can have it. The type states both to the API's document, so an operation names no
// content type, and can give its own words for the stream (AnswerForm.Opaque).
type JSONOrEvents[T any] struct {
	JSONOf[T]
	Body func(huma.Context)

	value T
}

// AsJSON answers value.
func AsJSON[T any](value T) *JSONOrEvents[T] {
	return &JSONOrEvents[T]{value: value, Body: func(ctx huma.Context) {
		_, w := humago.Unwrap(ctx)
		WriteJSON(w, http.StatusOK, value)
	}}
}

// AsEvents answers what stream writes, its headers and its status included.
func AsEvents[T any](stream func(w http.ResponseWriter, r *http.Request)) *JSONOrEvents[T] {
	return &JSONOrEvents[T]{Body: func(ctx huma.Context) {
		r, w := humago.Unwrap(ctx)
		stream(w, r)
	}}
}

// Value is the JSON that a client read (Operation.Decode).
func (answer *JSONOrEvents[T]) Value() T { return answer.value }

func (answer *JSONOrEvents[T]) json() any { return &answer.value }

type jsonOrEvents interface{ json() any }

// AsksEvents says whether the request of ctx asks for an event stream (AcceptsEvents), and tells a
// cache that the answer varies by it, a refusal too. Huma reads another Accept than the client sent.
func AsksEvents(ctx context.Context) bool {
	request, ok := RequestOf(ctx)
	if !ok {
		return false
	}
	if answer := request.writer.Header(); !slices.Contains(answer.Values("Vary"), "Accept") {
		answer.Add("Vary", "Accept")
	}
	return AcceptsEvents(request.Headers)
}

var acceptMember = regexp.MustCompile(`(?:[^,"]|"(?:[^"\\]|\\.)*"?)+`)

// AcceptsEvents says whether one of the Accept lines of headers names an event stream, with no weight
// of 0. A wildcard does not name it.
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
