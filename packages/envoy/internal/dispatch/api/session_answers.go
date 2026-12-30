package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
)

func timedAnswersReads(latency *sessionanswers.Latency, handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		read := latency.Begin()
		defer read.End()
		handler(w, r)
	}
}
