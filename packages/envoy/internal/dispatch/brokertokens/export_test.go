package brokertokens

// ErrNoGrant is HTTPClient's refusal of a call made under no grant.
var ErrNoGrant = errNoGrant

// ForgetGrants drops every grant the client holds, so a test's next Grant asks the broker again
// without waiting out grantReuse.
func (c *Client) ForgetGrants() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.grants)
}
