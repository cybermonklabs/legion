package pglisten

// WaitingForFirstChannelForTest answers a channel that h's Run closes as it starts to wait for the
// hub's first channel, the wait in which a hub with no channel opens no connection. Run neither
// logs nor signals that wait, so a test outside this package waits on this channel to tell a hub
// that dials nothing from one whose dial has not landed yet. A Run that finds a channel registered
// never closes it. It is called before Run, and by tests alone.
func (h *Hub) WaitingForFirstChannelForTest() <-chan struct{} {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.waitingForFirstChannel == nil {
		h.waitingForFirstChannel = make(chan struct{})
	}
	return h.waitingForFirstChannel
}
