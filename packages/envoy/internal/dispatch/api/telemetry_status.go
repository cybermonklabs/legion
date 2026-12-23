package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

// The states of a read of the telemetry store's views, as telemetryStatus answers them.
const (
	// telemetryConfigured is a read the store answered.
	telemetryConfigured = "configured"
	// telemetryNotConfigured is a deployment with no telemetry reader (DISPATCH_CLICKHOUSE_URL
	// or the read login unset), which reads nothing and shows no flow number.
	telemetryNotConfigured = "not_configured"
	// telemetryFailed is a read the store refused or did not answer.
	telemetryFailed = "failed"
)

// telemetryNotConfiguredNote is what a page shows where the store's numbers would be in a
// deployment without a telemetry reader.
const telemetryNotConfiguredNote = "telemetry not configured"

// telemetryStatus is the `telemetry` member of each answer that shows the telemetry store's
// numbers (the Legion board, a project's Delivery and Pipeline reads): whether the numbers beside
// it were read, and the note a page shows in their place when they were not. Without a reader,
// or after a failed read, every number member beside it is null or empty.
type telemetryStatus struct {
	State string  `json:"state" enum:"configured,not_configured,failed"`
	Note  *string `json:"note"`
}

// telemetryStatusOf is the status of a read through reader that ended in err: not_configured
// with its note for a nil reader, failed with the error in its note for a read that failed, and
// configured with no note otherwise.
func telemetryStatusOf(reader *telemetry.Reader, err error) telemetryStatus {
	switch {
	case reader == nil:
		note := telemetryNotConfiguredNote
		return telemetryStatus{State: telemetryNotConfigured, Note: &note}
	case err != nil:
		note := "telemetry read failed: " + err.Error()
		return telemetryStatus{State: telemetryFailed, Note: &note}
	default:
		return telemetryStatus{State: telemetryConfigured}
	}
}
