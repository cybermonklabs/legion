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

// UserThreadStateEventPayload is `user_thread_state.updated`: one viewer's read of the Inbox's
// threads moved. It names the viewer so their other open tabs and devices drop the row, and the
// thread when one thread's read mark moved (PUT /api/v1/me/threads/{id}/read, or a thread mark's
// read_through under /api/v2). A mark-all (POST /api/v1/me/inbox/read, or PATCH /api/v2/me/marks
// by filter), and a dismissal or a restore (POST /api/v1/me/inbox/dismiss, or a thread mark's
// dismissed under /api/v2), name no thread, since one event stands for every thread it changed in
// that project. It is owned by the thread's project, like `user_state.updated`, and never
// notifies.
type UserThreadStateEventPayload struct {
	Login    string `json:"login"`
	ThreadID string `json:"thread_id,omitempty"`
}

// UserThreadStateUpdatedEventType is the type of the event of a person's reads of the Inbox's threads.
const UserThreadStateUpdatedEventType = "user_thread_state.updated"

// UserThreadStateUpdated binds user_thread_state.updated writers and readers to its payload type.
var UserThreadStateUpdated = declareEventPayload[UserThreadStateEventPayload](UserThreadStateUpdatedEventType)

// UserAgentStateEventPayload is `user_agent_state.updated`: one viewer's Clear or read mark on
// one session's conversation changed. It names the viewer so their other open tabs and devices
// refresh their unread badge; like the other issue-less conversation events it is owned by the
// session, so it is ordered with that session's messages.
type UserAgentStateEventPayload struct {
	Login     string `json:"login"`
	SessionID string `json:"session_id"`
}

// UserAgentStateUpdatedEventType is the type of the event of a person's mark on an agent.
const UserAgentStateUpdatedEventType = "user_agent_state.updated"

// UserAgentStateUpdated binds user_agent_state.updated writers and readers to its payload type.
var UserAgentStateUpdated = declareEventPayload[UserAgentStateEventPayload](UserAgentStateUpdatedEventType)
