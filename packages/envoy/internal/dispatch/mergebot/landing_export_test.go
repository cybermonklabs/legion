package mergebot

func RestartForTest(b *Bot) { b.swept, b.sweep = nil, nil }
