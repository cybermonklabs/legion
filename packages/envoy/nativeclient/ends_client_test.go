package nativeclient

import "time"

// thinEnds and thinLetsEnd are for a core whose client says when the end of the list may go.
func thinEnds(c *mailCore, until time.Time, _ time.Duration) {
	c.stops()
	c.list.held = true
	c.list.end(until)
}

func thinLetsEnd(c *mailCore, now time.Time, pause time.Duration) { c.list.letsEnd(now, pause) }
