package model

import (
	"time"

	"github.com/google/uuid"
)

// GroupRecordedEventType is the type of the event of one group of pull requests the merge bot judged.
const GroupRecordedEventType = "merge_bot.group_recorded"

// GroupRecordedPayload is `merge_bot.group_recorded`: the pull requests of one judged pass, and those
// that wait for a pull request below them.
type GroupRecordedPayload struct {
	Repo      string                `json:"repo"`
	Group     uuid.UUID             `json:"group"`
	Judgement int64                 `json:"judgement"`
	PassAt    time.Time             `json:"pass_at"`
	Mode      string                `json:"mode"`
	Members   []GroupRecordedMember `json:"members"`
	Waits     []GroupRecordedWait   `json:"waits"`
}

// GroupRecordedMember is a pull request of the group. Lower is the one it is stacked on, or 0.
type GroupRecordedMember struct {
	Number int `json:"number"`
	Lower  int `json:"lower"`
}

// GroupRecordedWait is a pull request left out of the group behind the one below it.
type GroupRecordedWait struct {
	Number int `json:"number"`
	Behind int `json:"behind"`
}

// GroupRecorded binds merge_bot.group_recorded writers and readers to its payload type.
var GroupRecorded = declareEventPayload[GroupRecordedPayload](GroupRecordedEventType)

// StackLendingChangedEventType is the type of the event of a repository whose stack lending moved.
const StackLendingChangedEventType = "merge_window.stack_lending_changed"

// StackLendingChangedPayload is `merge_window.stack_lending_changed`: every lending of a repository
// after the pass that moved one.
type StackLendingChangedPayload struct {
	Repo    string             `json:"repo"`
	Pass    int64              `json:"pass"`
	PassAt  time.Time          `json:"pass_at"`
	Lending []StackLendingEdge `json:"lending"`
}

// StackLendingEdge is one pull request that ranks by the issue of a pull request above it in its stack.
type StackLendingEdge struct {
	Lower  int    `json:"lower"`
	Lender int    `json:"lender"`
	Stack  int    `json:"stack"`
	Trunk  string `json:"trunk"`
}

// StackLendingChanged binds merge_window.stack_lending_changed writers and readers to its payload type.
var StackLendingChanged = declareEventPayload[StackLendingChangedPayload](StackLendingChangedEventType)
