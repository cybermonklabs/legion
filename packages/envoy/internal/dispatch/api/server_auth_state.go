package api

import "github.com/sjawhar/envoy/internal/metrics"

type serverAuthState struct {
	authSeconds *metrics.Histogram
}
