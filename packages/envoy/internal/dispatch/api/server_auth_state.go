package api

import "github.com/sjawhar/envoy/internal/metrics"

// serverAuthState holds the timing of each request's authentication (auth_series.go).
type serverAuthState struct {
	// authSeconds is each request's time on authentication (auth_series.go); nil, which times
	// nothing, where Deps.Metrics is nil.
	authSeconds *metrics.Histogram
}
