package mergebot

func RestartForTest(b *Bot) { b.swept, b.sweep = nil, nil }

func LandMessageForTest(s Staging, m Member, urgent bool) string { return landMessage(s, m, urgent) }
