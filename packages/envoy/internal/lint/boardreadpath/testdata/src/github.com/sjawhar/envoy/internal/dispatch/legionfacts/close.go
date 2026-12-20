package legionfacts

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion/metrics"
)

// Row is one issue's stored facts.
type Row struct {
	Facts metrics.IssueFacts
	Start time.Time
}

// At closes the row at the read's clock, through the close of legion/metrics, whose grow.go makes
// the length; this file makes none.
func (r Row) At(at time.Time) Row {
	r.Facts = r.Facts.Grown(r.Start, at) // allowed: the close, through metrics' method
	return r
}
