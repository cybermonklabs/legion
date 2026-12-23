package native

import (
	"strings"
	"time"
)

const SessionMarksBucket = "envoy_session_marks"
const SessionMarkKeyPrefix = "mark."

// SessionMarkState is the part of a mark that can decide whether a session is suspended.
type SessionMarkState struct {
	Standing *struct{} `json:"standing"`
	Removing *struct{} `json:"removing"`
	Ended    *struct{} `json:"ended"`
	MarkedAt string    `json:"marked_at"`
}

func (record SessionMarkState) StandingTime() string {
	if record.Standing == nil || record.Ended != nil || record.Removing != nil {
		return ""
	}
	at, err := time.Parse(time.RFC3339Nano, record.MarkedAt)
	if err != nil || at.IsZero() || !strings.HasSuffix(record.MarkedAt, "Z") || strings.Contains(record.MarkedAt, ",") {
		return ""
	}
	return record.MarkedAt
}
