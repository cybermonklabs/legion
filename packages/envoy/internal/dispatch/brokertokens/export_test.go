package brokertokens

import "time"

// ErrNoGrant is HTTPClient's refusal of a call made under no grant.
var ErrNoGrant = errNoGrant

type PolicyProxyTransport = policyProxyTransport

func (c *Client) ForgetGrants() {
	c.held <- struct{}{}
	defer func() { <-c.held }()
	clear(c.grants)
}

func (c *Client) SetClock(now func() time.Time) {
	c.held <- struct{}{}
	defer func() { <-c.held }()
	c.now = now
}
