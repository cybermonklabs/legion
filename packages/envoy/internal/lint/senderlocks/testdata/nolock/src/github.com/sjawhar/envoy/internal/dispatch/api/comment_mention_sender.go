package api

import "sync"

type mentionSender struct {
	mu sync.Locker // want `^senderlocks: the rule finds no Lock of mentionSender\.mu, so mentionSenderLockSites names the lock sites of no lock it reads$`
}

func (m *mentionSender) next() {
	m.mu.Unlock() // allowed: an Unlock is no lock site
}
