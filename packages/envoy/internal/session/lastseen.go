package session

import (
	"context"
	"time"
)

// SetKnownSessions gives the registry the known-session store (envoy_known_sessions) that LastSeen
// answers a lapsed session from. The listener opens that store after the registry and calls this
// once, with the store it opened or with nil where none was built. Until then, and with nil,
// LastSeen answers no lapsed session.
func (r *SessionRegistry) SetKnownSessions(known *KnownSessions) {
	r.mu.Lock()
	r.known = known
	r.mu.Unlock()
}

// LastSeen is sessionID's last registration write, in Unix milliseconds, or 0 when there is none to
// report, so callers can report why an otherwise durable reference stopped resolving: the UpdatedAt
// of LastSeenEntry.
func (r *SessionRegistry) LastSeen(ctx context.Context, sessionID string) int64 {
	return r.LastSeenEntry(ctx, sessionID).UpdatedAt
}

// LastSeenEntry is the registration whose write LastSeen reports, whose scope says which callers
// may see that time (cmd/listener's lastSeenOf), or the zero SessionEntry when there is none to
// report.
//
// It is the registration this process's cache holds, until that registration expires (one that
// Lookup reads gone included). Once the session lapsed (its registration expired or was deleted, or
// this pod's cache does not hold it), it is the entry that the session's known-session record gives
// (KnownSession.seenEntry): the record's last_seen as its UpdatedAt and the record's scope as its
// projects, until LastSeenWindow after that time. Every listener pod holds the same records, a pod
// started after the session lapsed included, so every pod answers alike. The record's last_seen is
// the session's last heartbeat where the interest reaper wrote it before it deleted the
// registration (recordLastHeartbeat), and otherwise the record's last refresh, at most
// KnownSessionRefreshAge older than that heartbeat. A record the store cannot serve (the store was
// not built, its copy is not readable, the record is damaged or names another session) is no
// answer, nor is anything of a registry with no TTL. It reads only the copies that this process
// holds, takes only the shared lock and changes nothing.
func (r *SessionRegistry) LastSeenEntry(_ context.Context, sessionID string) SessionEntry {
	now := r.now()
	r.mu.RLock()
	cs, cached := r.cache.Get(sessionID)
	ttl, retention, known := r.ttl, r.retention(), r.known
	r.mu.RUnlock()
	if cached && !cs.expired(now) {
		return cs.entry
	}
	if ttl <= 0 {
		return SessionEntry{}
	}
	record, held, err := known.Lookup(sessionID)
	if err != nil || !held || record.SessionID != sessionID || record.LastSeen <= 0 || !now.Before(seenUntil(record.LastSeen, ttl, retention)) {
		return SessionEntry{}
	}
	return record.seenEntry()
}

func seenUntil(at int64, ttl, retention time.Duration) time.Time {
	return time.UnixMilli(at).Add(ttl + retention)
}

// seenEntry is the entry LastSeenEntry answers from the record: its last_seen as UpdatedAt and,
// where the record holds a recorded scope, that scope's projects and credential, recorded at that
// time (CredentialAt), so the private-project rule judges the time by the projects the session
// last registered with, also where they are none. A record without a recorded scope gives an
// entry without one, which that rule shows only to a caller from whom it hides no project.
func (k KnownSession) seenEntry() SessionEntry {
	entry := SessionEntry{SessionID: k.SessionID, UpdatedAt: k.LastSeen}
	if !k.ScopeRecorded() {
		return entry
	}
	entry.Projects, entry.RefusedProjects = k.ScopeProjects(), k.ScopeRefusedProjects()
	entry.BrokerToken, _ = k.ScopeCredential()
	entry.CredentialAt = k.LastSeen
	return entry
}
