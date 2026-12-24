package telemetry

const (
	StatusConfigured    = "configured"
	StatusNotConfigured = "not_configured"
	StatusFailed        = "failed"
)

const telemetryNotConfiguredNote = "telemetry not configured"

type TelemetryStatus struct {
	State string  `json:"state" enum:"configured,not_configured,failed"`
	Note  *string `json:"note"`
}

func StatusOf(reader *Reader, err error) TelemetryStatus {
	switch {
	case reader == nil:
		note := telemetryNotConfiguredNote
		return TelemetryStatus{State: StatusNotConfigured, Note: &note}
	case err != nil:
		note := "telemetry read failed: " + err.Error()
		return TelemetryStatus{State: StatusFailed, Note: &note}
	default:
		return TelemetryStatus{State: StatusConfigured}
	}
}
