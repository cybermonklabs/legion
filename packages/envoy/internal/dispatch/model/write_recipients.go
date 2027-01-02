package model

import "github.com/sjawhar/envoy/listenerwire/native"

type WriteRecipients struct {
	Known    bool             `json:"known"`
	Items    []WriteRecipient `json:"items"`
	EventIDs []int64          `json:"event_ids"`
}

type WriteRecipient struct {
	Kind      string                  `json:"kind"`
	ID        string                  `json:"id"`
	State     string                  `json:"state"`
	SessionID *string                 `json:"session_id,omitempty"`
	Attempts  []WriteRecipientAttempt `json:"attempts,omitempty" nullable:"false"`
}

type WriteRecipientAttempt struct {
	ItemID    string  `json:"item_id"`
	Target    string  `json:"target"`
	SessionID *string `json:"session_id,omitempty"`
	State     string  `json:"state"`
	Kept      bool    `json:"kept"`
	Attempt   int     `json:"attempt"`
	Delivery  string  `json:"delivery"`
	OfMessage bool    `json:"-" dispatch:"private"`
	// RefusedBy is the session that the reason of a failed attempt at a role names as the role's holder.
	RefusedBy string `json:"-" dispatch:"private"`
}

type WriteEventDestinations struct {
	Event    Event
	Subjects []string
	Items    []WriteRecipient
	// Login is the event's access.ProtectedProjects.LoginEntry.
	Login native.LoginEntry
	// MissedProject is the event's project while some person may not see it (access.SomebodyMissesSQL), and
	// empty while everybody does.
	MissedProject string
}
