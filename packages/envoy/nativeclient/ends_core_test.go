package nativeclient

import "time"

// thinEnds and thinLetsEnd are for a core that finds by itself when the end of the list may go.
func thinEnds(c *mailCore, until time.Time, pause time.Duration) { c.ends(until, pause) }

func thinLetsEnd(*mailCore, time.Time, time.Duration) {}
