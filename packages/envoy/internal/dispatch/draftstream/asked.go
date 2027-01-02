package draftstream

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// MediaType is the type of an event stream.
const MediaType = routing.EventStreamType

// Asked says whether r's Accept names an event stream, for a route that answers the draft's stream
// to such a request and JSON to every other, a wildcard included. It tells a cache that the answer
// at w varies by it.
func Asked(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Add("Vary", "Accept")
	return routing.Accepts(r.Header, MediaType)
}
