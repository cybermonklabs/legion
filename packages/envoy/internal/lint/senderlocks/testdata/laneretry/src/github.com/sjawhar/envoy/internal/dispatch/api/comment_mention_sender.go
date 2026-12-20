// Package api holds a mention sender whose every lock site the census names, scheduleRetry a lane's.
package api

import "sync"

type mentionSender struct {
	mu sync.Locker
}

func (m *mentionSender) next() {
	m.mu.Lock() // allowed: a listed method
	m.mu.Unlock()
}

func (m *mentionSender) scheduleRetry() {
	m.mu.Lock() // allowed: scheduleRetry, listed as a lane's
	m.mu.Unlock()
}
