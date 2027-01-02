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

// OwnerReadsSessionAnswers reads what people wrote to a session that the server's own check lets the caller ask for, and where
// the event log stands for its cursor. Each statement passes only the items that the caller may read, but the check of the cursor
// counts every event after it.
const OwnerReadsSessionAnswers ownerrule.Rule = "read the answers that a session got"

// OwnerTalliesSeenAgents reads how many open asks the agents of a list have, when each last acted and what each holds back. The
// server's own check has picked those agents. The count holds the asks that the caller can open, and the time is that of the newest
// event that the caller may read and that names the agent to them.
const OwnerTalliesSeenAgents ownerrule.Rule = "tally the agents that a caller sees"

// OwnerFindsKnownSessions finds which of the sessions that a caller names left a record, whoever may read it, and the title that
// the Envoy listener gives each. The caller is told only of those that they see, and its reader has to blank the title of each
// one that the caller may not hear the listener's words of.
const OwnerFindsKnownSessions ownerrule.Rule = "find which sessions left a record"
