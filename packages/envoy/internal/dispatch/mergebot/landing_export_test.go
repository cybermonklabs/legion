package mergebot

func RestartForTest(b *Bot) { b.swept, b.sweep = nil, nil }

func LandMessageForTest(s Staging, m Member) string { return landMessage(s, m) }
