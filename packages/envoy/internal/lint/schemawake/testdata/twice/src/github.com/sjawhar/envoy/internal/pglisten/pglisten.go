// Package pglisten is the process's shared listener.
package pglisten

// Hub registers channels.
type Hub struct{}

// Wake answers a wake signalled on channel.
func (*Hub) Wake(channel string) <-chan struct{} { return make(chan struct{}, 1) }

// Handle runs handler on the hub's goroutine for each notification on channel.
func (*Hub) Handle(channel string, handler func(string)) {}

// RegisterHandle is Handle under another name.
func (h *Hub) RegisterHandle(channel string, handler func(string)) { h.Handle(channel, handler) }
