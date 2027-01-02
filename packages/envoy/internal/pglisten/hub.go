package pglisten

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
)

type Hub struct {
	Dial  func(ctx context.Context) (*pgx.Conn, error)
	Owner string
	Clock clock.Clock

	mu        sync.Mutex
	started   bool
	channels  []string
	signalled []string
	handlers  map[string][]func(payload string)
	payloads  map[string]map[string][]func()
	wakes     map[string][]chan struct{}
	connected []func()
	testHooks hubTestHooks

	listenIdle, pingTimeout time.Duration
	backoff                 func(attempt int) time.Duration
}

func (h *Hub) Handle(channel string, onNotify func(payload string)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.register("Handle", channel)
	if h.handlers == nil {
		h.handlers = map[string][]func(string){}
	}
	h.handlers[channel] = append(h.handlers[channel], onNotify)
}

func (h *Hub) Wake(channel string) <-chan struct{} {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.register("Wake", channel)
	if h.wakes == nil {
		h.wakes = map[string][]chan struct{}{}
	}
	wake := make(chan struct{}, 1)
	h.wakes[channel] = append(h.wakes[channel], wake)
	return wake
}

// SignalOnly has no notification wake what is registered on channel, for a channel whose changes the
// process finds itself: Run sends no LISTEN for it unless OnPayload names it. Signal wakes it, and so
// does each new connection of Run. Call it before Run, before or after the registrations.
func (h *Hub) SignalOnly(channel string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.refuseStarted("SignalOnly")
	h.signalled = append(h.signalled, channel)
}

// OnPayload runs on for each notification on channel whose payload is payload, also where channel is
// SignalOnly: Run then listens on channel, and no other notification on it reaches anyone. Neither
// Signal nor a new connection of Run runs on. Call it before Run.
func (h *Hub) OnPayload(channel, payload string, on func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.register("OnPayload", channel)
	if h.payloads == nil {
		h.payloads = map[string]map[string][]func(){}
	}
	if h.payloads[channel] == nil {
		h.payloads[channel] = map[string][]func(){}
	}
	h.payloads[channel][payload] = append(h.payloads[channel][payload], on)
}

func (h *Hub) OnConnected(callback func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.refuseStarted("OnConnected")
	h.connected = append(h.connected, callback)
}

func (h *Hub) register(method, channel string) {
	h.refuseStarted(method)
	if slices.Contains(h.channels, channel) {
		return
	}
	h.channels = append(h.channels, channel)
}

func (h *Hub) refuseStarted(method string) {
	if h.started {
		panic("pglisten: Hub." + method + " called after Run started; register before Run")
	}
}

func (h *Hub) Run(ctx context.Context) {
	h.mu.Lock()
	if h.started {
		h.mu.Unlock()
		panic("pglisten: Hub.Run called twice")
	}
	h.started = true
	h.mu.Unlock()
	channels := slices.DeleteFunc(slices.Clone(h.channels), func(channel string) bool {
		return slices.Contains(h.signalled, channel) && len(h.payloads[channel]) == 0
	})
	if len(channels) == 0 {
		<-ctx.Done()
		return
	}

	listener := &Listener{
		Owner:       h.Owner,
		Dial:        h.Dial,
		Channels:    channels,
		ListenIdle:  h.listenIdle,
		PingTimeout: h.pingTimeout,
		Clock:       h.Clock,
		OnConnected: h.onConnected,
		OnNotify:    h.notified,
		Backoff: func(attempt int) time.Duration {
			h.testHooks.lost()
			if h.backoff != nil {
				return h.backoff(attempt)
			}
			return RedialBackoff(attempt)
		},
	}
	listener.Run(ctx)
	h.testHooks.lost()
}

func (h *Hub) onConnected() {
	h.testHooks.connected()
	for _, callback := range h.connected {
		callback()
	}
	for _, wakes := range h.wakes {
		for _, wake := range wakes {
			signal(wake)
		}
	}
}

// Signal runs every handler and signals every wake registered on channel, as a notification on it
// with an empty payload does, whether or not the hub has a connection. It may be called at any time
// and from any goroutine, so a handler of a channel it is called for runs beside the hub's own.
func (h *Hub) Signal(channel string) { h.onNotify(channel, "") }

func (h *Hub) notified(channel, payload string) {
	h.mu.Lock()
	passed, signalled := h.payloads[channel][payload], slices.Contains(h.signalled, channel)
	h.mu.Unlock()
	for _, on := range passed {
		on()
	}
	if !signalled {
		h.onNotify(channel, payload)
	}
}

func (h *Hub) onNotify(channel, payload string) {
	h.mu.Lock()
	handlers, wakes := h.handlers[channel], h.wakes[channel]
	h.mu.Unlock()
	for _, handler := range handlers {
		handler(payload)
	}
	for _, wake := range wakes {
		signal(wake)
	}
}

func signal(wake chan struct{}) {
	select {
	case wake <- struct{}{}:
	default:
	}
}
