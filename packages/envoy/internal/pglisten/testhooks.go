//go:build testhooks

package pglisten

import "time"

type hubTestHooks struct {
	disconnected []func()
	established  bool
}

// OnDisconnected registers callback, which runs each time the hub loses a connection it had listened on.
func (h *Hub) OnDisconnected(callback func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.refuseStarted("OnDisconnected")
	h.testHooks.disconnected = append(h.testHooks.disconnected, callback)
}

func (hooks *hubTestHooks) beforeRun(listener *Listener) {
	own := *listener
	listener.OnConnected = func() {
		hooks.established = true
		own.OnConnected()
	}
	listener.Backoff = func(attempt int) time.Duration {
		hooks.lost()
		return own.backoffFor(attempt)
	}
}

func (hooks *hubTestHooks) afterRun() { hooks.lost() }

func (hooks *hubTestHooks) lost() {
	if !hooks.established {
		return
	}
	hooks.established = false
	for _, callback := range hooks.disconnected {
		callback()
	}
}
