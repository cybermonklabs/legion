package routing

import (
	"mime"
	"net/http"
	"regexp"
	"strconv"
)

// EventStreamType is the content type of an event stream.
const EventStreamType = "text/event-stream"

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
