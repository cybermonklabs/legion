package model

// The kinds of addressee a row of event_recipients (migration 20261223090100_event_recipients)
// names in its addressee_kind column: a session, whose id is the addressee, or a role, whose name
// is.
const (
	RecipientKindSession = "session"
	RecipientKindRole    = "role"
)

// MaxRecordedSubjectBytes is the longest subject of a role, the role's project included, that
// published_destinations records for a person's event of the five types of PersonWordsEventTypesSQL
// (PersonWordsSQL, PersonWordsEvent). A rollback copies that value into events (the store README,
// "Event delivery state"), whose partial GIN index events_person_words_destinations keys the
// column. The index takes an entry of at most 2,712 bytes, Postgres's GIN item limit at 8 KB pages,
// and an entry holds 16 bytes beside a subject that does not compress, so a 2,697-byte subject is
// refused (index row size 2720 exceeds maximum 2712), and a refused entry fails the copy. A claim
// takes no role's name of more than 255 bytes, but an issue's route and an older claim can hold a
// longer one. So the outbox leaves such a subject alone out of the column
// (outbox.unrecordedCopies), and sends its copy like any other. Until the event is published, a
// retry of it cannot see that the copy arrived: it sends the copy again, and the owner's later
// copies to that role wait for the retry. The stream drops the repeat to the same session; a
// session that took the role since gets the copy too. No session's subject comes near the bound:
// an event has a row only of a session within native.NativeSessionIDMaxBytes.
const MaxRecordedSubjectBytes = 2696

// Why an event goes to a recipient (event_recipients.reason): the route of the event's issue; the
// issue's session claimant; a credit of a document; the author of the thread, message or follow
// the event answers; a follower of the event's ask; a party an answer names; the claimant before
// a claim or a release; the controller role of a controller feed's project; a session named by
// a check-in change; and an addressee the catch-up pass read from published_destinations.
const (
	RecipientReasonRoute            = "route"
	RecipientReasonClaimant         = "claimant"
	RecipientReasonCredit           = "credit"
	RecipientReasonAuthor           = "author"
	RecipientReasonFollower         = "follower"
	RecipientReasonAnswerParty      = "answer-party"
	RecipientReasonPreviousClaimant = "previous-claimant"
	RecipientReasonController       = "controller"
	RecipientReasonCheckInChange    = "check-in-change"
	RecipientReasonPublished        = "published"
)
