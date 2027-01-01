package model

import "time"

// CheckInChanged and CheckInReminded are the event types of an issue's check-in.
const (
	CheckInChanged  = "check_in.changed"
	CheckInReminded = "check_in.reminded"
)

// The states of a check-in. A removed check-in keeps its row, so its reminders stay in its thread; a
// move to another thread removes the check-in of the old thread.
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
// paused, and Since is the time the mark counts from. Since is set exactly when Kind is silent or
// not_reminded (checkins.MarkOf).
type CheckInMark struct {
	Kind  string     `json:"kind" enum:",silent,not_reminded,paused" description:"Empty for no mark; silent while a reminder to the check-in's session has no later post of that session in the thread; not_reminded once a due time passed more than 10 minutes ago with no reminder; paused while the check-in is paused."`
	Since *time.Time `json:"since" description:"For silent, the recorded_at of the first reminder with no later post; for not_reminded, the due time that passed. Null for no mark and for paused."`
}

// The changes a check_in.changed event names.
const (
	CheckInChangeCreated       = "created"
	CheckInChangeMoved         = "moved"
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
// check-in names now, and PreviousSessionID the one it named before, where the change moved it to
// another session. A move to another thread names the new check-in and the thread it left,
// PreviousThreadID. Change is one of created, moved, agent, paused, resumed, removed, settings,
// claim_takeover or reopened.
type CheckInChangedPayload struct {
	CheckInID         string `json:"check_in_id"`
	ThreadID          string `json:"thread_id"`
	PreviousThreadID  string `json:"previous_thread_id,omitempty"`
	SessionID         string `json:"session_id"`
	PreviousSessionID string `json:"previous_session_id,omitempty"`
	State             string `json:"state"`
	Change            string `json:"change"`
}

// CheckInRemindedPayload is one reminder that Dispatch recorded: the issue of the check-in, the due
// time it is for, the time Dispatch recorded it, and the check-in's prompt at that time. InsertedAt
// is the database time after the row lock, in fixed-width UTC for the index on the payload. The event is a
// record of the issue that no issue owns, as step.recorded is, so Issue names the issue under the
// member that the records use.
type CheckInRemindedPayload struct {
	Issue      string    `json:"issue"`
	CheckInID  string    `json:"check_in_id"`
	ThreadID   string    `json:"thread_id"`
	SessionID  string    `json:"session_id"`
	DueAt      time.Time `json:"due_at"`
	RecordedAt time.Time `json:"recorded_at"`
	InsertedAt string    `json:"inserted_at"`
	Text       string    `json:"text"`
}
