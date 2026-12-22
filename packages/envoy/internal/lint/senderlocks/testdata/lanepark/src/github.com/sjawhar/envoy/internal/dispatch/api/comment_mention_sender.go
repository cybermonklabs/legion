// Package api holds a mention sender whose every lock site the census names, park a lane's.
package api

import "sync"

type mentionSender struct {
	mu sync.Locker
}

func (m *mentionSender) next() {
	m.mu.Lock() // allowed: a listed method
	m.mu.Unlock()
}

func (m *mentionSender) park() {
	m.mu.Lock() // allowed: park, listed as a lane's
	m.mu.Unlock()
}
