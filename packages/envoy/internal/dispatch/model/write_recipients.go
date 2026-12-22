package model

// WriteRecipients is a write-time routing snapshot, not a delivery receipt. An absent field
// establishes no audience, including older servers and unnegotiated legacy answers.
type WriteRecipients struct {
	Known    bool             `json:"known"`
	Items    []WriteRecipient `json:"items"`
	EventIDs []int64          `json:"event_ids"`
}

// WriteRecipient names a person, session or addressed role. Attempts retain the delivery
// records separately from the routing snapshot.
type WriteRecipient struct {
	Kind      string                  `json:"kind"`
	ID        string                  `json:"id"`
	State     string                  `json:"state"`
	SessionID *string                 `json:"session_id,omitempty"`
	Attempts  []WriteRecipientAttempt `json:"attempts,omitempty"`
	// An architect can hold a role in an ancestor outside the event's own project.
	// Read access to that project is required to disclose the recipient, not to deliver the copy.
	VisibilityProject string `json:"-"`
}

type WriteRecipientAttempt struct {
	ItemID    string  `json:"item_id"`
	Target    string  `json:"target"`
	SessionID *string `json:"session_id,omitempty"`
	State     string  `json:"state"`
	Kept      bool    `json:"kept"`
	Attempt   int     `json:"attempt"`
	Delivery  string  `json:"delivery"`
}

// WriteEventDestinations is the non-publishing selector's answer. Subjects are event subjects
// whose receiving subscribers the API resolves. They are never themselves recipients.
type WriteEventDestinations struct {
	Event    Event
	Subjects []string
	Items    []WriteRecipient
}
