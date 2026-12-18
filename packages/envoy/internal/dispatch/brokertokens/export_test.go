package brokertokens

import "time"

// ErrNoGrant is HTTPClient's refusal of a call made under no grant.
var ErrNoGrant = errNoGrant

// ForgetGrants drops every grant the client holds, so a test's next Grant asks the broker again
// without waiting out grantReuse.
func (c *Client) ForgetGrants() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.grants)
}

// SetClock makes now the time the client reads when it decides whether a held grant answers again.
func (c *Client) SetClock(now func() time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = now
}
