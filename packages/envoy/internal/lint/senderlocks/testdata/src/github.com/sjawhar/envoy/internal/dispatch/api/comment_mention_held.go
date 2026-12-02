package api

// lockedCount is the plant: a lock of a function the census does not name.
func (m *mentionSender) lockedCount() int {
	m.mu.Lock() // want `^senderlocks: "lockedCount" takes the sender's lock and mentionSenderLockSites does not name it`
	defer m.mu.Unlock()
	return 0
}
