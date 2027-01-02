package programcalls

import (
	"context"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
)

type reachedKey struct{}

// RecordRefusals writes the line of a send or a publish that next answers before it reaches a Front, such as
// one with a bad sign-in, so that whoever looks for a lost message finds it where each other one is.
func RecordRefusals(logger *logging.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route := r.URL.Path
		if route != sendRoute && route != publishRoute || strings.Count(r.URL.EscapedPath(), "/") != strings.Count(route, "/") {
			next.ServeHTTP(w, r)
			return
		}
		reached, answer := false, &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(answer, r.WithContext(context.WithValue(r.Context(), reachedKey{}, &reached)))
		if reached {
			return
		}
		rec := recordOn(route)
		rec.logger, rec.requestID, rec.peer, rec.credential = logger, id.New(), r.RemoteAddr, "none"
		rec.write(answer.status, refusedOutcome(answer.status))
	})
}

func refusedOutcome(status int) requestOutcome {
	switch status {
	case http.StatusBadRequest, http.StatusUnsupportedMediaType, http.StatusMisdirectedRequest:
		return outcomeInvalidRequest
	case http.StatusUnauthorized, http.StatusForbidden:
		return outcomeAuthRefused
	case http.StatusServiceUnavailable:
		return outcomeAuthUnavailable
	case http.StatusTooManyRequests:
		return outcomeAuthRateLimited
	}
	return outcomePreHandlerResponse
}

type statusRecorder struct {
	http.ResponseWriter
	status  int
	written bool
}

func (w *statusRecorder) WriteHeader(status int) {
	if !w.written && status >= http.StatusOK {
		w.status, w.written = status, true
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusRecorder) Unwrap() http.ResponseWriter { return w.ResponseWriter }
