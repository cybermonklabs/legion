package draftstream

import (
	"mime"
	"net/http"
	"strconv"
	"strings"
)

// MediaType is the type of an event stream.
const MediaType = "text/event-stream"

// Asked says whether r's Accept names an event stream, for a route that answers the draft's stream
// to such a request and JSON to every other, a wildcard included. It tells a cache that the answer
// at w varies by it.
func Asked(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Add("Vary", "Accept")
	for _, line := range r.Header.Values("Accept") {
		for member := range strings.SplitSeq(line, ",") {
			named, parameters, _ := mime.ParseMediaType(member)
			weight, err := strconv.ParseFloat(parameters["q"], 64)
			if refused := err == nil && weight == 0; named == MediaType && !refused {
				return true
			}
		}
	}
	return false
}
