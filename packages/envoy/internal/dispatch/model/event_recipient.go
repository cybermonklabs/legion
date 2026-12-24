package model

import "github.com/sjawhar/envoy/internal/contracts"

// The kinds of addressee a row of event_recipients (migration 20261223090100_event_recipients)
// names in its addressee_kind column: a session, whose id is the addressee, or a role, whose name
// is.
const (
	RecipientKindSession = "session"
	RecipientKindRole    = "role"
)

// MaxRoleAddresseeBytes bounds a role that a row of event_recipients names, and a role the outbox
// sends a copy to. A role's copy writes the role's subject into events.published_destinations,
// whose GIN index events_person_words_destinations holds a person's events; an entry whose subject
// does not compress holds at most personWordsDestinationMaxBytes, and a refused entry fails the
// outbox's record of its batch on every try, which holds back every later event of the owner. No
// API bounds a role's name, so each writer leaves a longer role out, as it leaves a session longer
// than store.MaxSessionAddresseeBytes out.
const MaxRoleAddresseeBytes = personWordsDestinationMaxBytes - roleSubjectPrefixMaxBytes - roleSubjectMarginBytes

const (
	// personWordsDestinationMaxBytes is the longest subject, incompressible, that an entry of
	// events_person_words_destinations takes on PostgreSQL 18 with 8 KiB pages: a GIN entry of a
	// two-column index holds 16 bytes beside its key, of the 2,712 a GIN entry holds, so a
	// 2,697-byte subject is refused (index row size 2720 exceeds maximum 2712).
	personWordsDestinationMaxBytes = 2696
	// roleSubjectPrefixMaxBytes is what the longest form of a role's subject holds before the
	// role: contracts.RoleSubject's project-scoped form under the longest project key
	// (contracts.ProjectKeyPattern, 10 bytes), longer than the legacy contracts.RoleTopicPrefix
	// form the outbox records.
	roleSubjectPrefixMaxBytes = len(contracts.RoleTopicPrefix) + 10 + len(".")
	// roleSubjectMarginBytes keeps the longest role subject that far from the refusal, so that a
	// role this build records stays recordable under a later, longer form of a role's subject or a
	// later layout of a GIN entry.
	roleSubjectMarginBytes = 128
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
