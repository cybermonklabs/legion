package session

func stampClaim(sessionID string, cur SessionEntry, found bool, next SessionEntry, now int64) SessionEntry {
	next.UpdatedAt, next.CredentialAt = now, now
	if next.uncredentialed {
		next.CredentialAt, next.uncredentialed = 0, false
	}
	if found && cur.SessionID == sessionID && cur.MachineID != "" {
		next.unknown = cur.unknown
	}
	return next
}
