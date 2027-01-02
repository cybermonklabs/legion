package programcalls

import (
	"context"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/listenerwire"
)

type refusalKey struct{}

type unreached struct {
	reached, starting bool
}

// RefuseWhileStarting answers a request that comes before the listener serves its calls.
func RefuseWhileStarting(w http.ResponseWriter, r *http.Request) {
	if request, ok := r.Context().Value(refusalKey{}).(*unreached); ok {
		request.starting = true
	}
	if r.Method == http.MethodGet && r.URL.Path == sessionsRoute {
		listsRefilling().write(w)
		return
	}
	writeJSON(w, http.StatusServiceUnavailable, listenerwire.APIError{Code: listenerwire.CodeServiceStarting, Error: listenerwire.ServiceStarting})
}

// RecordRefusals writes the line of a send or a publish that next answers before it reaches a Front, such as
// one with a bad sign-in, so that whoever looks for a lost message finds it where each other one is.
func RecordRefusals(logger *logging.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route := r.URL.Path
		if route != sendRoute && route != publishRoute || strings.Count(r.URL.EscapedPath(), "/") != strings.Count(route, "/") {
			next.ServeHTTP(w, r)
			return
		}
		request, answer := &unreached{}, &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(answer, r.WithContext(context.WithValue(r.Context(), refusalKey{}, request)))
		if request.reached {
			return
		}
		outcome := refusedOutcome(answer.status)
		if request.starting {
			outcome = outcomeStarting
		}
		rec := recordOn(route)
		rec.logger, rec.requestID, rec.peer, rec.credential = logger, id.New(), r.RemoteAddr, "none"
		rec.write(answer.status, outcome)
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
