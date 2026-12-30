package session

func stampClaim(sessionID string, cur SessionEntry, found bool, next SessionEntry, now int64) SessionEntry {
	next.UpdatedAt, next.CredentialAt = now, now
	next.stampReceiving()
	next.stampTranscriptSources()
	if found && cur.SessionID == sessionID && cur.MachineID != "" {
		next.unknown = cur.unknown
	}
	return next
}
