package session

func stampClaim(sessionID string, cur SessionEntry, found bool, next SessionEntry, now int64) SessionEntry {
	ended := next.NarrowedUntil
	next.UpdatedAt, next.CredentialAt, next.NarrowedUntil = now, now, 0
	if found && cur.SessionID == sessionID && cur.MachineID != "" {
		next.unknown = cur.unknown
		if cur.NarrowedUntil != ended {
			next.NarrowedUntil = cur.NarrowedUntil
		}
	}
	return next
}
