package store

// OwnerRecordsSessionUse records a verified or writer-named credential's use before content is
// written. A caller must update the session's cumulative use even when it cannot read that session.
const OwnerRecordsSessionUse OwnerRule = "record a credential's use of a session before content"

// OwnerManagesSessionMoves reserves the verified live session's own move, or reads and changes
// assignments for a configured session-watch credential after its capability checks.
const OwnerManagesSessionMoves OwnerRule = "manage a verified session's Sandbox move"

// OwnerReadsPodMetrics reads the server's cached figures and records demand only for sessions
// the route has already filtered for the viewer. Request SQL cannot read the cache directly.
const OwnerReadsPodMetrics OwnerRule = "read and demand pod metrics for visible sessions"
