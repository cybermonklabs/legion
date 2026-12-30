package model

import "time"

// CheckInChanged and CheckInReminded are the event types of a check-in on a comment thread.
const (
	CheckInChanged  = "check_in.changed"
	CheckInReminded = "check_in.reminded"
)

// The states of a check-in. A removed check-in keeps its row, so its reminders stay in its thread.
const (
	CheckInStateActive  = "active"
	CheckInStatePaused  = "paused"
	CheckInStateRemoved = "removed"
)

// The kinds of CheckInMark.
const (
	CheckInMarkSilent      = "silent"
	CheckInMarkNotReminded = "not_reminded"
	CheckInMarkPaused      = "paused"
)

// CheckInMark is what a check-in shows beside its thread: Kind is empty, silent, not_reminded or
// paused, and Since is the time the mark counts from.
type CheckInMark struct {
	Kind  string     `json:"kind" enum:",silent,not_reminded,paused"`
	Since *time.Time `json:"since"`
}

// The changes a check_in.changed event names.
const (
	CheckInChangeCreated       = "created"
	CheckInChangeAgent         = "agent"
	CheckInChangePaused        = "paused"
	CheckInChangeResumed       = "resumed"
	CheckInChangeRemoved       = "removed"
	CheckInChangeSettings      = "settings"
	CheckInChangeClaimTakeover = "claim_takeover"
	CheckInChangeReopened      = "reopened"
)

// CheckInChangedEvent and CheckInRemindedEvent hold each writer and reader of the two event types to
// the payload types below.
var (
	CheckInChangedEvent  = declareEventPayload[CheckInChangedPayload](CheckInChanged)
	CheckInRemindedEvent = declareEventPayload[CheckInRemindedPayload](CheckInReminded)
)

// CheckInChangedPayload is one check-in after one change of it. SessionID is the agent session the
// check-in names now, and PreviousSessionID the one it named before, where the change moved it.
// Change is one of created, agent, paused, resumed, removed, settings, claim_takeover or reopened.
type CheckInChangedPayload struct {
	CheckInID         string `json:"check_in_id"`
	ThreadID          string `json:"thread_id"`
	SessionID         string `json:"session_id"`
	PreviousSessionID string `json:"previous_session_id,omitempty"`
	State             string `json:"state"`
	Change            string `json:"change"`
}

// CheckInRemindedPayload is one reminder that Dispatch recorded: the issue of the check-in, the due
// time it is for, the time Dispatch recorded it, and the issue's prompt at that time. The event is a
// record of the issue that no issue owns, as step.recorded is, so Issue names the issue under the
// member that the records use.
type CheckInRemindedPayload struct {
	Issue      string    `json:"issue"`
	CheckInID  string    `json:"check_in_id"`
	ThreadID   string    `json:"thread_id"`
	SessionID  string    `json:"session_id"`
	DueAt      time.Time `json:"due_at"`
	RecordedAt time.Time `json:"recorded_at"`
	Text       string    `json:"text"`
}
