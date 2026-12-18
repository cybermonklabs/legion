package mergebot

// RestartForTest makes b as a process that just started: it has swept no repository.
func RestartForTest(b *Bot) { b.swept = nil }
