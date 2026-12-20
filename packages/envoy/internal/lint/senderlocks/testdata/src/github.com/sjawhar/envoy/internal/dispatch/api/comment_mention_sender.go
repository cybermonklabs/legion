// Package api holds the mention sender, each listed lock site, and each fault the rule names.
package api

import (
	"slices"
	"sync"
)

type laneKey string

// mentionSender sends mentions under its lock.
type mentionSender struct {
	mu    sync.Locker
	lanes map[laneKey]int
}

// other has a mu that is not the sender's.
type other struct{ mu sync.Mutex }

func (m *mentionSender) next() {
	m.mu.Lock() // allowed: a listed method locks the sender's mutex
	defer m.mu.Unlock()
}

func (m *mentionSender) claimKnownRenamed() {
	m.mu.Lock() // want `^senderlocks: "claimKnownRenamed" takes the sender's lock and mentionSenderLockSites does not name it: the claim model reads the lock's caller by its frame's name \(cmCaller\) and panics on a name it does not know, so add it with the goroutine that calls it$`
	m.mu.Unlock()
}

func (m *mentionSender) scheduleRetry(lane laneKey) {
	mu := m.mu // allowed: a local variable that holds the mutex
	held := mu
	held.Lock() // allowed: a copy of the alias, followed to its Lock in a listed method
	held.Unlock()
}

func (m *mentionSender) retryLane(lane laneKey) {
	var mu = m.mu // allowed: a declaration of a local variable that holds the mutex
	mu.Lock()
	mu.Unlock()
	func() {
		m.mu.Lock() // want `^senderlocks: a function literal in retryLane takes the sender's lock: the claim model reads its frame as func1 \(cmCaller\), which names no function, and panics; take the lock in a named function$`
		m.mu.Unlock()
	}()
	func() {
		func() {
			(m.mu).Lock() // want `^senderlocks: a function literal in retryLane takes the sender's lock: the claim model reads its frame as 1 \(cmCaller\)`
		}()
	}()
	for range m.lanes {
		m.mu.Lock() // allowed: a range over a map runs its body in retryLane's own frame
		m.mu.Unlock()
	}
	_ = m.mu             // allowed: a blank assignment
	m.mu = &sync.Mutex{} // allowed: a write of the field
}

func refreshHeldClaims(m *mentionSender) {
	m.mu.Lock() // allowed: a listed plain function
	m.mu.Unlock()
}

func (o *other) lock() {
	o.mu.Lock() // allowed: another type's mu
	o.mu.Unlock()
}

func (m *mentionSender) plantedAlias() {
	mu := m.mu
	mu.Lock() // want `^senderlocks: "plantedAlias" takes the sender's lock and mentionSenderLockSites does not name it`
	mu.Unlock()
}

func plantedFunction(m *mentionSender) {
	m.mu.Lock() // want `^senderlocks: "plantedFunction" takes the sender's lock and mentionSenderLockSites does not name it`
	m.mu.Unlock()
}

func (m *mentionSender) plantedHelper() {
	lockIt(m.mu) // want `^senderlocks: the sender's lock is used where the rule cannot follow it, so a Lock through it would take the lock under a frame the claim model does not know of: lock mentionSender\.mu itself, or through a local variable that holds it$`
}

func lockIt(l sync.Locker) {
	l.Lock()
	l.Unlock()
}

func (m *mentionSender) plantedMethodValue() func() {
	return m.mu.Lock // want `^senderlocks: the sender's lock is used where the rule cannot follow it`
}

func (m *mentionSender) plantedRange(each func(func() bool)) {
	for range each {
		m.mu.Lock() // want `^senderlocks: a range over a function in plantedRange takes the sender's lock in its body, which runs as a function of its own \(plantedRange-rangeN\); take the lock in a named function$`
		m.mu.Unlock()
	}
}

func plantedUnread(senders []*mentionSender) {
	for m := range slices.Values(senders) {
		m.mu.Lock() // want `^senderlocks: a range over a function in plantedUnread takes the sender's lock in its body`
	}
}

func (m *mentionSender) plantedDefer() {
	defer m.mu.Lock() // want `^senderlocks: a deferred Lock in plantedDefer runs in the compiler's wrapper frame \(deferwrapN\), which the claim model reads as no function's and panics on; lock in a statement of its own$`
}

func (m *mentionSender) plantedGo() {
	go m.mu.Lock() // want `^senderlocks: a Lock started on a goroutine in plantedGo runs in the compiler's wrapper frame \(gowrapN\)`
}

func plantedGeneric[T any](m *mentionSender, _ T) {
	m.mu.Lock() // want `^senderlocks: a generic function, plantedGeneric, takes the sender's lock: its frame is named plantedGeneric\[\.\.\.\], which the claim model reads as \] \(cmCaller\), names no function, and panics; take the lock in a function that is not generic$`
	m.mu.Unlock()
}
