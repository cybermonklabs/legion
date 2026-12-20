package legionfacts // want `^boardreadpath: no line of internal/dispatch/legionfacts/close\.go or internal/dispatch/legion/metrics/grow\.go makes a length of time, so the close the board's read makes is not where the rule reads it$`

import "github.com/sjawhar/envoy/internal/dispatch/legion/metrics"

// Row is one issue's stored facts.
type Row struct {
	Facts metrics.IssueFacts
}

// At no longer closes anything at the read's clock.
func (r Row) At() Row {
	r.Facts = r.Facts.Grown()
	return r
}
