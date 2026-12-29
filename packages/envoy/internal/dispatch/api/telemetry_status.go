package api

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry"
)

const (
	telemetryConfigured    = "configured"
	telemetryNotConfigured = "not_configured"
	telemetryFailed        = "failed"
)

const telemetryNotConfiguredNote = "telemetry not configured"

type telemetryStatus struct {
	State string  `json:"state" enum:"configured,not_configured,failed"`
	Note  *string `json:"note"`
}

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
