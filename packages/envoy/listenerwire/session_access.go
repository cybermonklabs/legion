package listenerwire

import "slices"

// SessionAccessView is the view of GET /v1/registry/<session_id> that answers a session's receiving
// registration, SessionAccessRegistration, to Dispatch alone.
const SessionAccessView = "session-access"

// SessionCredential is the credential facts a session receives under.
type SessionCredential struct {
	Person   string   `json:"person"`
	Projects []string `json:"projects"`
	Broker   bool     `json:"broker"`
	HeldTo   string   `json:"held_to,omitempty"`
}

// Equal reports whether both name the same credential facts.
func (c SessionCredential) Equal(other SessionCredential) bool {
	return c.Person == other.Person && c.Broker == other.Broker && c.HeldTo == other.HeldTo && slices.Equal(c.Projects, other.Projects)
}

// Clone answers a copy that shares no slice with c.
func (c SessionCredential) Clone() SessionCredential {
	c.Projects = slices.Clone(c.Projects)
	return c
}

// SessionAccessRegistration is a session's receiving registration. A null credential is unknown.
type SessionAccessRegistration struct {
	SessionID    string             `json:"session_id"`
	Credential   *SessionCredential `json:"credential"`
	Registration string             `json:"registration"`
}

// SessionAccessItem names an item that a question about a session's access does not hold: by the issue that its event is
// of, or by the ids and the topic that it was sent with. Role is the role that it was sent to, if any.
type SessionAccessItem struct {
	IssueKey      string `json:"issue_key,omitempty"`
	EventID       string `json:"event_id,omitempty"`
	SourceEventID string `json:"source_event_id,omitempty"`
	Topic         string `json:"topic,omitempty"`
	Role          string `json:"role,omitempty"`
}
