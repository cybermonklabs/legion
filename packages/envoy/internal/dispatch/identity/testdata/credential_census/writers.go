// Package credentialcensus holds the writes the control of the credential census scans
// (TestTheCredentialCensusNamesAnUnlistedWriterByItsFunction in the identity package): one that
// revokes every personal token and is on no census, and one that writes a token's last use alone,
// which is no credential write. It sits under testdata, so no build compiles it; the census's scan
// parses it and nothing else reads it.
package credentialcensus

// execer is the one method of a pool the writes below call.
type execer interface {
	Exec(statement string, arguments ...any) error
}

// revokeEveryAgentToken revokes every personal token that may write, at once. No census entry
// names it, so the control requires the scan to name it.
func revokeEveryAgentToken(pool execer) error {
	return pool.Exec(`update agent_tokens set revoked_at = now()`)
}

// recordAgentTokenUse writes a read-only token's last use and no other column. That ends no
// credential and makes none, so the control requires the scan to pass it over.
func recordAgentTokenUse(pool execer, hash []byte) error {
	return pool.Exec(`update agent_read_tokens set last_used_at = now() where token_hash = $1`, hash)
}
