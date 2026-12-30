package nativeclient

import "time"

// thinConnects is for a core that is told with the connection that its rights are signed anew.
func thinConnects(c *mailCore, context string, projects []string, isRenewed bool, now time.Time) {
	c.connect(context, projects, isRenewed, now)
}
