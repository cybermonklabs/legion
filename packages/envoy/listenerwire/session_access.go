package listenerwire

// SessionCredential is the credential facts a session receives under.
type SessionCredential struct {
	Person   string   `json:"person"`
	Projects []string `json:"projects"`
	Broker   bool     `json:"broker"`
	HeldTo   string   `json:"held_to,omitempty"`
}
