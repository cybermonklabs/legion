package nativeclient

import "time"

// thinConnects is for a core whose client says after the connection that the rights it had asked for are there.
func thinConnects(c *mailCore, context string, projects []string, isRenewed bool, now time.Time) {
	c.connect(context, projects, now)
	if isRenewed && c.list.tokenAsked {
		c.list.renewed(context, now)
	}
}
