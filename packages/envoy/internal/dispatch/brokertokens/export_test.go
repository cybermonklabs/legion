package brokertokens

import "time"

// ErrNoGrant is HTTPClient's refusal of a call made under no grant.
var ErrNoGrant = errNoGrant

type PolicyProxyTransport = policyProxyTransport

// ForgetGrants drops every grant the client holds, so a test's next Grant asks the broker again
// without waiting out grantReuse.
func (c *Client) ForgetGrants() {
	c.held <- struct{}{}
	defer func() { <-c.held }()
	clear(c.grants)
}

// SetClock makes now the time the client reads when it decides whether a held grant answers again.
func (c *Client) SetClock(now func() time.Time) {
	c.held <- struct{}{}
	defer func() { <-c.held }()
	c.now = now
}
