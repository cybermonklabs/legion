package mergebot

// RestartForTest makes b as a process that just started: it has swept no repository and read no
// head.
func RestartForTest(b *Bot) { b.swept, b.sweep = nil, nil }
