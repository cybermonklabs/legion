//go:build unix

package wirerecord

import (
	"encoding/json"
	"slices"
	"strings"
)

// independentClockSubjects are the subjects of the two envelopes the listener mints for one refused
// role publish: the role wake and the refusal exception. Each reads the clock on its own, so the two
// can agree to the millisecond in one run and not in the next.
var independentClockSubjects = []string{"notifications.legion.wake", "notifications.envoy.exceptions.notifications.role.wire-unheld"}

// independentClockStep ends the name of the fixture step that refuses the role publish.
const independentClockStep = " role_lane_refused"

// learnClockOrigins establishes the two clock origins of programs and the times they share.
//
// An origin is the event_id of the one envelope envoy-listener published on one of
// independentClockSubjects in the refused-role step. A subject with no such envelope, an envelope
// with no event_id, or two event ids on one subject establishes none, and then every time keeps one
// placeholder.
//
// A shared time is one that both origins' envelopes hold and no other operation does. Only
// normalization says which digits are a time, so this reads the two envelopes as Normalize writes
// them and, where they hold one time, every operation of the capture.
func (n *normalizer) learnClockOrigins(names []string, programs map[string][]Operation) {
	bySubject := map[string]string{}
	var minted []Operation
	for _, operation := range programs["envoy-listener"] {
		if operation.Direction != "client" || operation.Verb != "PUB" && operation.Verb != "HPUB" ||
			!strings.HasSuffix(operation.Step, independentClockStep) || !slices.Contains(independentClockSubjects, operation.Subject) {
			continue
		}
		eventID := envelopeEventID(operation)
		if prior, seen := bySubject[operation.Subject]; eventID == "" || seen && prior != eventID {
			return
		}
		bySubject[operation.Subject] = eventID
		minted = append(minted, operation)
	}
	origins := map[string]bool{}
	for _, eventID := range bySubject {
		origins[eventID] = true
	}
	if len(bySubject) != len(independentClockSubjects) || len(origins) != len(independentClockSubjects) {
		return
	}
	n.origins, n.clockOrigins = origins, map[string]map[string]bool{}
	for _, operation := range minted {
		n.operation(operation)
	}
	if n.sharedTimes() {
		for _, name := range names {
			for _, operation := range programs[name] {
				n.operation(operation)
			}
		}
		n.sharedTimes()
	}
	if len(n.sharedClocks) == 0 {
		n.origins = nil
	}
	n.clockOrigins, n.placeholders, n.numbers = nil, map[string]string{}, map[string]int{}
}

// sharedTimes sets n.sharedClocks to the times that both origins and no other operation hold,
// among those n.clockOrigins has read, and reports whether there is one.
func (n *normalizer) sharedTimes() bool {
	n.sharedClocks = map[string]bool{}
	for time, holders := range n.clockOrigins {
		if len(holders) == len(n.origins) && !holders[""] {
			n.sharedClocks[time] = true
		}
	}
	return len(n.sharedClocks) != 0
}

// envelopeEventID is the event id of the envelope operation carries: its payload, or the stored
// message a stream message get answers with.
func envelopeEventID(operation Operation) string {
	data := operation.payload()
	if message, ok := readMessage(data); ok {
		data = message.Data
	}
	var envelope struct {
		EventID string `json:"event_id"`
	}
	if json.Unmarshal(data, &envelope) != nil {
		return ""
	}
	return envelope.EventID
}

// originOf is the clock origin whose envelope operation carries, or "".
func (n *normalizer) originOf(operation Operation) string {
	if n.origins == nil {
		return ""
	}
	if eventID := envelopeEventID(operation); n.origins[eventID] {
		return eventID
	}
	return ""
}

// clockKey is the key of time's placeholder: time itself, or, for a time the two clock origins
// share, time within the origin whose envelope the normalizer is writing, so each origin keeps one
// clock of its own across every copy of its envelope.
func (n *normalizer) clockKey(time string) string {
	switch {
	case n.clockOrigins != nil:
		if n.clockOrigins[time] == nil {
			n.clockOrigins[time] = map[string]bool{}
		}
		n.clockOrigins[time][n.origin] = true
	case n.origin != "" && n.sharedClocks[time]:
		return n.origin + "\x00" + time
	}
	return time
}
