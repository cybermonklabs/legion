package api

import "github.com/cybermonklabs/legion/packages/envoy/internal/metrics"

type serverAuthState struct {
	authSeconds *metrics.Histogram
}
