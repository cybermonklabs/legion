package listenerwire

import "slices"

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

// SessionAccessView is the view of GET /v1/registry/<session_id> that answers a
// SessionAccessRegistration to Dispatch alone.
const SessionAccessView = "session-access"

// SessionAccessRegistration is a session's receiving registration. A null credential is unknown.
type SessionAccessRegistration struct {
	SessionID    string             `json:"session_id"`
	Credential   *SessionCredential `json:"credential"`
	Registration string             `json:"registration"`
}
