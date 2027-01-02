package answer

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/sjawhar/envoy/internal/bodybudget"
)

const bodyLimit = 4 << 20

var bodyTooLarge = bodybudget.BodyTooLarge(bodyLimit)

func readBody(w http.ResponseWriter, r *http.Request, into any) (status int, message string) {
	if r.ContentLength > bodyLimit {
		return http.StatusRequestEntityTooLarge, bodyTooLarge
	}
	body := http.MaxBytesReader(nativeWriter(w), r.Body, bodyLimit)
	decodeErr := json.NewDecoder(body).Decode(into)
	_, drainErr := io.Copy(io.Discard, body)
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(decodeErr, &tooLarge), errors.As(drainErr, &tooLarge):
		return http.StatusRequestEntityTooLarge, bodyTooLarge
	case decodeErr != nil, drainErr != nil:
		return http.StatusBadRequest, "invalid json"
	}
	return 0, ""
}

// Body decodes the request's JSON body, and answers the refusal itself where it reports false. It reads
// to the body's end, so that a body past the limit is refused even where its JSON ended before it.
func Body(w http.ResponseWriter, r *http.Request, into any) bool {
	status, message := readBody(w, r, into)
	if status != 0 {
		Error(w, status, message)
		return false
	}
	return true
}

func nativeWriter(w http.ResponseWriter) http.ResponseWriter {
	for {
		wrapped, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return w
		}
		next := wrapped.Unwrap()
		if next == nil {
			return w
		}
		w = next
	}
}
