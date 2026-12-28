package mergebot

func RestartForTest(b *Bot) { b.swept, b.sweep = nil, nil }

// LandMessageForTest is landMessage: the message of the squash commit that lands member m of s.
func LandMessageForTest(s Staging, m Member) string { return landMessage(s, m) }

// HasLandTrailersForTest checks the trailer pair used to confirm a member's squash.
func HasLandTrailersForTest(message, run string, member Member) bool {
	return hasLandTrailers(message, run, member)
}
