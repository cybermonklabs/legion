package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// answerWriter is the answer's writer. Its begin, a walk stop, answers a body past the route's
// limit 413, as decodeBody refuses it, and refuses a closed issue too, which Census.Held does not
// pin; refuseClosed, beside it and run on the same route, is a rule its judge does not reach.
type answerWriter struct {
	http.ResponseWriter
	r     *http.Request
	limit int
}

func (w *answerWriter) begin(read int, closed bool) {
	if read > w.limit {
		writeError(w.ResponseWriter, w.r, apicode.RequestTooLarge, "the body runs past the route's limit")
		return
	}
	if closed {
		writeError(w.ResponseWriter, w.r, apicode.IssueClosed, "the issue is closed")
	}
}

func (w *answerWriter) refuseClosed(closed bool) {
	if closed {
		writeError(w.ResponseWriter, w.r, apicode.IssueClosed, "the issue is closed")
	}
}
