package mergebot

// RestartForTest makes b as a process that just started: it has swept no repository and read no
// head.
func RestartForTest(b *Bot) { b.swept, b.sweep = nil, nil }

// LandMessageForTest is landMessage: the message of the squash commit that lands member m of s.
func LandMessageForTest(s Staging, m Member) string { return landMessage(s, m) }
