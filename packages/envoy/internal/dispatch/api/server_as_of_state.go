package api

import "github.com/sjawhar/envoy/internal/metrics"

// serverAsOfState holds what the reads at a past time keep for the server's life.
type serverAsOfState struct {
	// asOfClientRefusals counts the reads at a cut refused to a client that reads a document's
	// unknown kind wrong (refuseOldClientAtCut); nil, which counts nothing, where Deps.Metrics is
	// nil.
	asOfClientRefusals *metrics.Counter
}
