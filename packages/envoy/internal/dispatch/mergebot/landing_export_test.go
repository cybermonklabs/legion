package mergebot

// RestartForTest makes b as a process that just started: it has swept no repository, read no
// head and warned of no App.
func RestartForTest(b *Bot) { b.swept, b.sweep, b.otherApp = nil, nil, nil }
