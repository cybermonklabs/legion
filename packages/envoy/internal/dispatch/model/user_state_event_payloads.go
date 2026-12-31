package model

// UserIssueState is one person's marks on one issue: whether they pinned it, how far they read its
// event log, and the Inbox rows they dismissed.
type UserIssueState struct {
	Pinned      bool     `json:"pinned"`
	LastReadSeq int      `json:"last_read_seq"`
	Dismissed   []string `json:"dismissed"`
	Seq         int64    `json:"seq"`
}

// UserStateEventPayload is `user_state.updated`: the marks a person's write moved. A snooze of an ask
// names what changed and carries no State, since it writes none of an issue's marks.
type UserStateEventPayload struct {
	Login   string          `json:"login"`
	State   *UserIssueState `json:"state,omitempty"`
	Changed []string        `json:"changed"`
}

// UserStateUpdatedEventType is the type of the event of a person's marks on an issue.
const UserStateUpdatedEventType = "user_state.updated"

// UserStateUpdated binds user_state.updated writers and readers to its payload type.
var UserStateUpdated = declareEventPayload[UserStateEventPayload](UserStateUpdatedEventType)

// UserThreadStateUpdatedEventType is the type of the event of a person's reads of the Inbox's threads.
const UserThreadStateUpdatedEventType = "user_thread_state.updated"

// UserThreadStateUpdated binds user_thread_state.updated writers and readers to its payload type.
var UserThreadStateUpdated = declareEventPayload[UserThreadStateEventPayload](UserThreadStateUpdatedEventType)

// UserAgentStateUpdatedEventType is the type of the event of a person's mark on an agent.
const UserAgentStateUpdatedEventType = "user_agent_state.updated"

// UserAgentStateUpdated binds user_agent_state.updated writers and readers to its payload type.
var UserAgentStateUpdated = declareEventPayload[UserAgentStateEventPayload](UserAgentStateUpdatedEventType)
