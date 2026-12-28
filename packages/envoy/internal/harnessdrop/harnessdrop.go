// Package harnessdrop is the rule that the load harness and the listener build of its
// drop_after_storage fault share: which deliveries the fault counts and may drop.
package harnessdrop

import (
	"bytes"
	"strings"
)

// ControlMarker is in the bytes of every message the harness sends for control: its recovery
// probes, and the messages of its events, its other planted faults and its drives. It is plain
// ASCII, so no JSON encoding of a text that holds it changes it.
const ControlMarker = "envoyload-control"

// SessionPrefix begins the id of every session of the harness's schedule.
const SessionPrefix = "load-session-"

// Control reports whether data is a message that the harness sent for control.
func Control(data []byte) bool {
	return bytes.Contains(data, []byte(ControlMarker))
}

// Droppable reports whether the fault counts a delivery to sessionID of a message that is control
// or not: every delivery to a session of the harness's schedule, but one of a control message.
func Droppable(sessionID string, control bool) bool {
	return !control && strings.HasPrefix(sessionID, SessionPrefix)
}
