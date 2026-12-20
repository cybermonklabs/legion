package model

import "time"

// EventRecipient is one row of event_recipients (migration 20261220225447_event_recipients): one
// addressee of one event, a session or a role, and why the event goes to it. A row records the
// decision and no send state. The outbox reads an event's rows as one jsonb_agg, so each field's
// JSON name is its column's.
type EventRecipient struct {
	EventID int64 `json:"event_id"`
	// Kind is RecipientKindSession or RecipientKindRole, and Addressee the session's id or the
	// role's name.
	Kind      string `json:"addressee_kind"`
	Addressee string `json:"addressee"`
	// Reason is one of EventRecipientReasons.
	Reason string `json:"reason"`
	// Place is the row's place among the event's destinations, in the order the outbox sends them.
	Place int `json:"place"`
	// PersonWords says the event is a person's, of the types of PersonWordsEventTypesSQL.
	PersonWords bool `json:"person_words"`
	// AtCommit says the write wrote the row in the event's own commit; it is false for a row of
	// the outbox's lookup path or of the catch-up pass.
	AtCommit bool `json:"at_commit"`
	// EventAt is the event's created_at.
	EventAt time.Time `json:"event_at"`
}

// The kinds of addressee an event recipient names (EventRecipient.Kind).
const (
	RecipientKindSession = "session"
	RecipientKindRole    = "role"
)

// Why an event goes to a recipient (EventRecipient.Reason): the route of the event's issue; the
// issue's session claimant; a credit of a document; the author of the thread, message or follow
// the event answers; a follower of the event's ask; a party an answer names; the claimant before
// a claim or a release; and an addressee the catch-up pass read from published_destinations,
// which names no route.
const (
	RecipientReasonRoute            = "route"
	RecipientReasonClaimant         = "claimant"
	RecipientReasonCredit           = "credit"
	RecipientReasonAuthor           = "author"
	RecipientReasonFollower         = "follower"
	RecipientReasonAnswerParty      = "answer-party"
	RecipientReasonPreviousClaimant = "previous-claimant"
	RecipientReasonPublished        = "published"
)

// EventRecipientKinds and EventRecipientReasons are every value the addressee_kind and reason
// checks of event_recipients allow, which store's TestEveryEnumerationCheckMatchesItsGoSet holds
// to these sets.
var (
	EventRecipientKinds   = []string{RecipientKindSession, RecipientKindRole}
	EventRecipientReasons = []string{
		RecipientReasonRoute, RecipientReasonClaimant, RecipientReasonCredit, RecipientReasonAuthor,
		RecipientReasonFollower, RecipientReasonAnswerParty, RecipientReasonPreviousClaimant, RecipientReasonPublished,
	}
)
