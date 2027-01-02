package sidebyside

// Kind names what a request of the record is sent to show.
type Kind string

// The kinds of a drive's own requests.
const (
	KindCaller Kind = "the valid request as each caller"
	KindStep   Kind = "a tour step"
	KindMix    Kind = "a request of the mix's plan"
)

// The kinds generate.Variants makes from a route's declaration and its valid request.
const (
	KindSession        Kind = "?session="
	KindUnknownKey     Kind = "an unknown query key"
	KindUnknownMember  Kind = "an unknown body member"
	KindMissingMember  Kind = "a required member missing"
	KindMissingRecord  Kind = "a missing record"
	KindPastLimit      Kind = "a body past its limit"
	KindKeyRepeated    Kind = "the same Idempotency-Key twice"
	KindKeyReused      Kind = "the same Idempotency-Key with another body"
	KindKeyInvalid     Kind = "an Idempotency-Key of no form a route takes"
	KindOptionalKey    Kind = "an optional query key absent, present or empty"
	KindSort           Kind = "a sort"
	KindRepeatedKey    Kind = "a repeated query key"
	KindUnstorable     Kind = "a query value no column stores"
	KindNoItem         Kind = "a read that matches no item"
	KindPastTime       Kind = "a past-time read"
	KindHeader         Kind = "a request header the handler reads"
	KindStale          Kind = "text read before its document was deleted"
	KindMalformedQuery Kind = "a malformed query"
	KindRefusedBody    Kind = "a refused body"
	KindTwoRefusals    Kind = "a request two layers refuse"
	KindOtherWriter    Kind = "a body that names another writer than its token's session"
	KindLongText       Kind = "a text past its cap"
	KindOddValue       Kind = "a body member's odd value"
	KindWrongValue     Kind = "a wrong value of a query key"
	KindPathForm       Kind = "another form of a path value"
)

// The kinds the recorder makes beside them.
const (
	KindCredential Kind = "a credential the caller record holds no answer to"
	KindRefusal    Kind = "a refusal the route declares"
)

// KindGuard is a route's valid request with a guard of it filled in: held with what the recorder has just
// read from its own server, and stale with the same value after another write changed what was read.
const KindGuard Kind = "a write guarded by what was just read"

// GuardHeld and GuardStale end a Detail of KindGuard, after the guard's name.
const (
	GuardHeld  = ", held"
	GuardStale = ", stale"
)

// The states of what a request names in which the recorder sends a route's valid request, each a
// Detail of KindRefusal.
const (
	StateDeletedDocument = "a deleted document"
	StateSharedPrefix    = "an id that two records begin with"
	StateDeletedPost     = "a deleted comment or message"
	StateClosedIssue     = "a closed issue"
	StateAnsweredAsk     = "an answered ask"
	StateFile            = "a file that is no document"
	StateUnloadable      = "a document whose history does not load"
	StateNewerContent    = "a document holding an element of a newer build"
	StateOutsideSchema   = "a document outside the schema"
)

// DeclaredKinds are the kinds generate.Variants makes for each route or names with the reason it cannot.
var DeclaredKinds = []Kind{KindSession, KindUnknownKey, KindUnknownMember, KindMissingMember, KindMissingRecord, KindPathForm, KindPastLimit,
	KindKeyRepeated, KindKeyReused, KindKeyInvalid, KindOptionalKey, KindWrongValue, KindSort, KindRepeatedKey, KindUnstorable, KindNoItem, KindPastTime, KindHeader, KindStale, KindMalformedQuery,
	KindRefusedBody, KindTwoRefusals, KindOtherWriter, KindLongText, KindOddValue}

// The callers a generated request is sent as in place of the one its route admits, as the recorder
// names them.
const (
	CallerNone         = "none"
	CallerSession      = "session-own"
	CallerElsewhere    = "session-elsewhere"
	CallerReadOnly     = "read-only"
	CallerOtherSession = "session-other"
	CallerOutsider     = "outsider"
)
