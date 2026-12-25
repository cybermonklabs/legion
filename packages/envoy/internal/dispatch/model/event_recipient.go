package model

// The kinds of addressee a row of event_recipients (migration 20261223090100_event_recipients)
// names in its addressee_kind column: a session, whose id is the addressee, or a role, whose name
// is.
const (
	RecipientKindSession = "session"
	RecipientKindRole    = "role"
)

// MaxRoleSubjectBytes caps the subject the outbox appends to events.published_destinations for a
// copy to a role, contracts.RoleTopicPrefix and the role. That column's GIN index,
// events_person_words_destinations, takes an entry of at most 2,712 bytes, Postgres's GIN item
// limit at 8 KB pages, and an entry holds 16 bytes beside a subject that does not compress, so a
// 2,697-byte subject is refused (index row size 2720 exceeds maximum 2712). A refused entry fails
// the outbox's record of its batch on every try, which holds back every later event of the owner,
// and no API bounds a role's name, so each writer records a role, its row and its copy, for an
// event that index holds (PersonWordsEvent) only while that subject is at most this cap. The index
// holds no other event, so this cap holds no other event's role back.
const MaxRoleSubjectBytes = 2696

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
