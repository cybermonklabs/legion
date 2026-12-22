// Package credentialcensus holds writes for the credential census to parse: unlisted credential
// writes and a token last-use update that is not a credential write.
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

func dropPasskey(pool execer) error {
	return pool.Exec(`delete from passkeys where email = $1`, "person@example.test")
}

func spendPasskeyLink(pool execer) error {
	return pool.Exec(`update passkey_links set used_at = now()`)
}

func unconfirmPasskeyAccount(pool execer) error {
	return pool.Exec(`update passkey_accounts set confirmed_at = null`)
}
