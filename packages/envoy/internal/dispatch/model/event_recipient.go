package model

// MaxAddressBytes bounds an address that a btree key holds: an addressee of event_recipients,
// whose primary key (event_id, addressee_kind, addressee) and event_recipients_session (addressee,
// event_at) key it, and an address of the graph store (graphstore.MaxAddressBytes), whose
// graph_tuples_once keys two of them at once. A btree entry holds about 2,704 bytes on an 8 KiB
// page, and neither a route nor a session id carries a length bound of its own, so each writer
// leaves an address past this bound out rather than fail the write it is part of.
const MaxAddressBytes = 1024

// The kinds of addressee a row of event_recipients (migration 20261223090100_event_recipients)
// names in its addressee_kind column: a session, whose id is the addressee, or a role, whose name
// is.
const (
	RecipientKindSession = "session"
	RecipientKindRole    = "role"
)

// Why an event goes to a recipient (event_recipients.reason): the route of the event's issue; the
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
