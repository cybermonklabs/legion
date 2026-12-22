package session

// stampClaim is the registration a claim writes for sessionID: next, stamped with the moment of
// the write, so StateOf judges the latest heartbeat on the registry's live/gone windows, whose
// defaults are LiveWindow and GoneHorizon, and with that moment as its credential's
// (SessionEntry.CredentialAt), since next's Projects and BrokerToken are the registering token's.
// It keeps the fields of the stored registration cur, if
// there is one (found), that this build does not know (SessionEntry.unknown), and only where cur
// is bound to sessionID: it names sessionID as its key and a machine, which DecodeEntry checks of
// every record naming a key. A newer build's field is the session's, not the claiming process's,
// and survives its heartbeat, since every build that writes such a field names the key in its
// record. A record naming no key - an earlier build's, or a RePublish of another stream whose body
// names none, which the cache and a direct get read as a registration - carries none of its
// unknown keys into the write: nothing says they are this session's.
func stampClaim(sessionID string, cur SessionEntry, found bool, next SessionEntry, now int64) SessionEntry {
	next.UpdatedAt, next.CredentialAt = now, now
	if found && cur.SessionID == sessionID && cur.MachineID != "" {
		next.unknown = cur.unknown
	}
	return next
}
