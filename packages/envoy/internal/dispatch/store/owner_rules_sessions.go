package store

import "github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"

// OwnerRecordsSessionUse records a verified or writer-named credential's use before content is
// written. A caller must update the session's cumulative use even when it cannot read that session.
const OwnerRecordsSessionUse ownerrule.Rule = "record a credential's use of a session before content"

// OwnerRecordsAgentMarkEvent appends the event of a person's own agent mark even when the named
// session is hidden or unplaced. The event keeps that session's protection for its readers.
const OwnerRecordsAgentMarkEvent ownerrule.Rule = "append the event of the caller's own agent mark"

// OwnerManagesSessionMoves reserves the verified live session's own move, or reads and changes
// assignments for a configured session-watch credential after its capability checks.
const OwnerManagesSessionMoves ownerrule.Rule = "manage a verified session's Sandbox move"

// OwnerReadsPodMetrics reads the server's cached figures and records demand only for sessions
// the route has already filtered for the viewer. Request SQL cannot read the cache directly.
const OwnerReadsPodMetrics ownerrule.Rule = "read and demand pod metrics for visible sessions"

// OwnerChecksAnswersCursor finds whether the event log still holds the event that a session answers
// cursor names. The cursor's holder may no longer read that event, and gets only its stale answer.
const OwnerChecksAnswersCursor ownerrule.Rule = "check that the log still holds an answers cursor's event"

// OwnerFindsUnsubscribeRequests finds the unsubscribe requests of one session and which of them are open. No index finds
// the events of a session for a request, and a hidden answer would leave its request open. The caller gets only the
// requests that they may see.
const OwnerFindsUnsubscribeRequests ownerrule.Rule = "find a session's open unsubscribe requests"
