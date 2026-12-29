package model

// The kinds of addressee a row of event_recipients (migration 20261223090100_event_recipients)
// names in its addressee_kind column: a session, whose id is the addressee, or a role, whose name
// is.
const (
	RecipientKindSession = "session"
	RecipientKindRole    = "role"
)

// MaxRoleSubjectBytes is the longest subject of a role, contracts.RoleTopicPrefix and the role, that
// published_destinations records for a person's event of the five types of PersonWordsEventTypesSQL
// (PersonWordsSQL, PersonWordsEvent). Compatibility writes also mirror that value into events,
// whose partial GIN index events_person_words_destinations keys the column.
// The index takes an entry of at most 2,712 bytes, Postgres's GIN item limit at 8 KB pages, and an
// entry holds 16 bytes beside a subject that does not compress, so a 2,697-byte subject is refused
// (index row size 2720 exceeds maximum 2712). A refused entry fails the outbox's record of its batch
// on every try, which holds
// back every later event of the owner, and no API bounds a role's name. So the outbox sends such a
// role its copy and leaves its subject alone out of the column (outbox.unrecordedRoles). Until the
// event is published, a retry of it cannot see that the role was reached: it sends the copy again,
// and the owner's later copies to that role wait for the retry. The stream drops the repeat to the
// same holder; a session that took the role since gets the copy too.
const MaxRoleSubjectBytes = 2696

// Why an event goes to a recipient (event_recipients.reason): the route of the event's issue; the
// issue's session claimant; a credit of a document; the author of the thread, message or follow
// the event answers; a follower of the event's ask; a party an answer names; the claimant before
// a claim or a release; the controller role of a controller feed's project; and an addressee the
// catch-up pass read from published_destinations, which names no route.
const (
	RecipientReasonRoute            = "route"
	RecipientReasonClaimant         = "claimant"
	RecipientReasonCredit           = "credit"
	RecipientReasonAuthor           = "author"
	RecipientReasonFollower         = "follower"
	RecipientReasonAnswerParty      = "answer-party"
	RecipientReasonPreviousClaimant = "previous-claimant"
	RecipientReasonController       = "controller"
	RecipientReasonPublished        = "published"
)

// EventRecipientKinds and EventRecipientReasons are every value the addressee_kind and reason
// checks of event_recipients allow, which store's TestEveryEnumerationCheckMatchesItsGoSet holds
// to these sets.
var (
	EventRecipientKinds   = []string{RecipientKindSession, RecipientKindRole}
	EventRecipientReasons = []string{
		RecipientReasonRoute, RecipientReasonClaimant, RecipientReasonCredit, RecipientReasonAuthor,
		RecipientReasonFollower, RecipientReasonAnswerParty, RecipientReasonPreviousClaimant,
		RecipientReasonController, RecipientReasonPublished,
	}
)
