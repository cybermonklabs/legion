package pglisten

import (
	"context"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
)

// Hub is a process's one shared LISTEN connection: a subsystem that learns of another process's
// work through a NOTIFY channel registers that channel here, and one Listener carries every
// channel registered. In envoy-dispatch the document rooms' room sync registers on it
// (internal/dispatch/docs, RegisterRoomSync), and the change-driven background loops take their
// wakes from it: through the store's pool (store.Pool.Wake), in the loop's own package, or as
// cmd/dispatch's configureWakes registers them. The delivery hub, the event stream relay
// (internal/dispatch/api) and the events outbox (internal/dispatch/outbox) still hold a Listener of
// their own each, since each starts and stops that listener with its own run loop.
// Every subsystem given a Listener of its own holds one more connection for the life of the
// process, one fewer for everything else on the database; and the hub's connection is also what
// other processes read to learn which processes are listening (the caller names it through Dial),
// which only one connection per process can answer.
//
// Postgres does not replay a notification sent while nothing listened, so every Wake is signalled
// and every OnConnected callback runs after each new connection's LISTEN succeeds, the first one
// included: a subscriber catches up there what it missed while the hub had no connection (the
// redial backoff, RedialBackoff). A subscriber therefore needs no timer of its own for an outage,
// and must not gate its own start on the hub - a loop runs its boot pass whether or not the hub has
// connected yet, and the signal after the first LISTEN costs it one more pass at most.
//
// A registration - Handle, Wake, OnConnected, OnDisconnected - may come before Run or while it
// runs, so a loop started late, such as one that starts once the process has joined the server
// registry, registers its own wake in its own package. A channel registered while a connection
// stands is LISTENed on that connection, in place: Run's goroutine stops waiting for a
// notification, sends the LISTEN and waits again, so the backend, and with it the process's
// membership, stays the same. A wake or an OnConnected callback registered while a connection
// stands is signalled or run once, when the LISTENs of every channel registered before it stand on
// that connection: what a new connection gives the registrations it found. An in-place LISTEN
// signals no wake and runs no callback registered before it, since that connection lost no
// notification of theirs; so a Handle registered late that must catch up registers its
// OnConnected after it. A registration made while the hub has no connection is taken up by the
// next one's LISTEN. A hub with no channel opens no connection: Run waits for the first channel
// registered.
//
// Every handler and callback runs on Run's goroutine, the one that reads the connection and
// pings it, and must not block: a handler that waits delays every notification behind it on
// every channel of the process, and a long enough wait holds off the ping that finds a half-open
// connection. A handler with slow work queues it for a goroutine of its own.
type Hub struct {
	// Dial opens the connection the hub listens on. The caller names it - the connection is the
	// process's membership, read by the other processes on the database - and owns its pool.
	Dial func(ctx context.Context) (*pgx.Conn, error)
	// Owner names the process's subsystem in the listener's one log line (Listener.Owner); empty
	// is "dispatch".
	Owner string
	// Clock is the Listener's Clock, the clock each of its waits runs on, the backoff before a
	// redial among them. Nil, as every serving process leaves it, is clock.Real(). It is set
	// before Run.
	Clock clock.Clock

	mu      sync.Mutex
	started bool
	// channels, wakes and connected are every channel, wake and OnConnected callback registered,
	// in the order they were: each only grows, so a connection keeps how far into each it has
	// listened, signalled and run (listened, signalled, ran), and a registration made since lies
	// past that mark.
	channels     []string
	wakes        []chan struct{}
	connected    []func()
	disconnected []func()
	// routes is what each notification reaches, read on Run's goroutine with no lock: a
	// registration replaces it whole.
	routes atomic.Pointer[hubRoutes]
	// listenable closes at the first channel registered, which a Run started with none waits for.
	listenable chan struct{}
	// interrupt ends the current connection's wait for a notification so that it takes up a
	// registration made since (catchUp); nil while no connection stands.
	interrupt func()

	// Only Run's goroutine touches these. established is whether a LISTEN stands on the current
	// connection; listened, signalled and ran are how far into channels, wakes and connected that
	// connection has gone, and dialed the same marks as the dial read them (dialing), which its
	// first LISTEN covers.
	established              bool
	listened, signalled, ran int
	dialed                   hubMarks

	// listenIdle, pingTimeout and backoff are the Listener's; zero or nil is its default. A test
	// of this package sets them before Run.
	listenIdle, pingTimeout time.Duration
	backoff                 func(attempt int) time.Duration

	// waitingForFirstChannel is nil unless a test asked for it (WaitingForFirstChannelForTest).
	waitingForFirstChannel chan struct{}
}

// hubRoutes is the handlers and the wakes of each channel.
type hubRoutes struct {
	handlers map[string][]func(payload string)
	wakes    map[string][]chan struct{}
}

// hubMarks is how far into the hub's channels, wakes and connected callbacks a read reached.
type hubMarks struct{ channels, wakes, connected int }

// Handle registers onNotify for channel: the hub LISTENs on channel and calls onNotify with the
// payload of each notification on it, in arrival order, on Run's goroutine (it must not block).
// Several handlers may register for one channel; each is called, in registration order. channel
// is spliced into the LISTEN statement as written (Listener.Channels): a package constant, never
// a value read from a request.
func (h *Hub) Handle(channel string, onNotify func(payload string)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.register(channel)
	routes := h.copyRoutes()
	routes.handlers[channel] = append(slices.Clip(routes.handlers[channel]), onNotify)
	h.routes.Store(routes)
	h.registered()
}

// Wake registers channel, as Handle does, and returns a channel of its own with a buffer of one.
// It is signalled, without blocking, after each notification on channel and after each new
// connection's LISTEN succeeds, so a caller that reads its state again on each wake catches up on
// what the connection missed while it had none; one registered while a connection stands is
// signalled once its channel's LISTEN stands on it. A signal while one is already buffered is
// folded into it: a wake says "look again", never how many times. Each call returns a new channel.
func (h *Hub) Wake(channel string) <-chan struct{} {
	wake := make(chan struct{}, 1)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.register(channel)
	routes := h.copyRoutes()
	routes.wakes[channel] = append(slices.Clip(routes.wakes[channel]), wake)
	h.routes.Store(routes)
	h.wakes = append(h.wakes, wake)
	h.registered()
	return wake
}

// OnConnected registers callback to run after each LISTEN succeeds on a new connection, the
// first included: where a caller catches up on the notifications sent while the hub had no
// connection, which reached nobody. One registered while a connection stands also runs once the
// channels registered before it are LISTENed on that connection. It runs on Run's goroutine and
// must not block.
func (h *Hub) OnConnected(callback func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.connected = append(h.connected, callback)
	h.registered()
}

// OnDisconnected registers callback to run when a connection whose LISTEN succeeded is lost -
// after the hub has closed it and before it redials - and when Run returns having held one. It
// runs on Run's goroutine and must not block.
func (h *Hub) OnDisconnected(callback func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.disconnected = append(h.disconnected, callback)
}

// register adds channel to the channels the hub LISTENs on, once; h.mu is held.
func (h *Hub) register(channel string) {
	if slices.Contains(h.channels, channel) {
		return
	}
	h.channels = append(h.channels, channel)
	if len(h.channels) == 1 && h.listenable != nil {
		close(h.listenable)
	}
}

// copyRoutes is a copy of the routes a registration changes and then stores; h.mu is held.
func (h *Hub) copyRoutes() *hubRoutes {
	routes := h.routes.Load()
	if routes == nil {
		return &hubRoutes{handlers: map[string][]func(string){}, wakes: map[string][]chan struct{}{}}
	}
	return &hubRoutes{handlers: maps.Clone(routes.handlers), wakes: maps.Clone(routes.wakes)}
}

// registered ends the current connection's wait, if one stands, so it takes the registration up
// (catchUp); h.mu is held.
func (h *Hub) registered() {
	if h.interrupt != nil {
		h.interrupt()
	}
}

// Run listens on every registered channel until ctx ends, redialing on any failure as Listener
// does, and returns once its connection is closed. A hub nobody has registered a channel on yet
// opens no connection until one is registered, and only waits. It panics if called twice.
func (h *Hub) Run(ctx context.Context) {
	h.mu.Lock()
	if h.started {
		h.mu.Unlock()
		panic("pglisten: Hub.Run called twice")
	}
	h.started = true
	var listenable chan struct{}
	if len(h.channels) == 0 {
		h.listenable = make(chan struct{})
		listenable = h.listenable
	}
	waitingForFirstChannel := h.waitingForFirstChannel
	h.mu.Unlock()
	if listenable != nil {
		if waitingForFirstChannel != nil {
			close(waitingForFirstChannel)
		}
		select {
		case <-ctx.Done():
			return
		case <-listenable:
		}
	}

	listener := &Listener{
		Owner:       h.Owner,
		Dial:        h.Dial,
		ListenIdle:  h.listenIdle,
		PingTimeout: h.pingTimeout,
		Clock:       h.Clock,
		OnConnected: h.onConnected,
		OnNotify:    h.onNotify,
		// Listener asks for the backoff once per failure, on this goroutine, right after it has
		// closed the connection that failed and before it waits to redial - which is the moment
		// an established connection is lost.
		Backoff: func(attempt int) time.Duration {
			h.lost()
			if h.backoff != nil {
				return h.backoff(attempt)
			}
			return RedialBackoff(attempt)
		},
		hub: h,
	}
	listener.Run(ctx)
	h.lost()
}

// dialing is what a new connection listens on: every channel registered so far. It keeps how far
// into the registrations that read reached (dialed), which onConnected takes up once the
// connection's LISTEN stands, and arms interrupt, which a registration made after it calls.
func (h *Hub) dialing(interrupt func()) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.interrupt = interrupt
	h.dialed = hubMarks{channels: len(h.channels), wakes: len(h.wakes), connected: len(h.connected)}
	return slices.Clip(h.channels)
}

// channelNames is every channel registered so far, for the listener's log line.
func (h *Hub) channelNames() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.channels)
}

// onConnected runs, once a new connection's LISTEN stands, the OnConnected callbacks and then
// signals the wakes registered when it dialed, which that LISTEN covers; catchUp takes up any
// registered since.
func (h *Hub) onConnected() {
	h.established = true
	h.mu.Lock()
	connected := slices.Clip(h.connected[:h.dialed.connected])
	wakes := slices.Clip(h.wakes[:h.dialed.wakes])
	h.mu.Unlock()
	h.listened, h.signalled, h.ran = h.dialed.channels, h.dialed.wakes, h.dialed.connected
	for _, callback := range connected {
		callback()
	}
	for _, wake := range wakes {
		signal(wake)
	}
}

// catchUp takes up, on the connection that stands, every registration made since that connection
// last read them: it LISTENs, through listen, on each channel registered since, then runs each
// OnConnected callback and signals each wake registered since, so none is told before its
// channel's LISTEN stands. It arms interrupt for the registrations after this read. A failed
// LISTEN is the connection's failure, and the next connection's LISTEN takes the channels up.
func (h *Hub) catchUp(interrupt func(), listen func(channels []string) error) error {
	h.mu.Lock()
	h.interrupt = interrupt
	channels := slices.Clip(h.channels[h.listened:])
	wakes := slices.Clip(h.wakes[h.signalled:])
	connected := slices.Clip(h.connected[h.ran:])
	h.mu.Unlock()
	if len(channels) > 0 {
		if err := listen(channels); err != nil {
			return err
		}
	}
	h.listened += len(channels)
	h.signalled += len(wakes)
	h.ran += len(connected)
	for _, callback := range connected {
		callback()
	}
	for _, wake := range wakes {
		signal(wake)
	}
	return nil
}

// disarm forgets the current connection's interrupt, once that connection is gone: the next
// dial's LISTEN takes up whatever is registered meanwhile.
func (h *Hub) disarm() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.interrupt = nil
}

func (h *Hub) onNotify(channel, payload string) {
	routes := h.routes.Load()
	for _, handler := range routes.handlers[channel] {
		handler(payload)
	}
	for _, wake := range routes.wakes[channel] {
		signal(wake)
	}
}

// lost runs the OnDisconnected callbacks if a LISTEN stood on the connection just closed.
func (h *Hub) lost() {
	if !h.established {
		return
	}
	h.established = false
	h.mu.Lock()
	disconnected := slices.Clip(h.disconnected)
	h.mu.Unlock()
	for _, callback := range disconnected {
		callback()
	}
}

func signal(wake chan struct{}) {
	select {
	case wake <- struct{}{}:
	default:
	}
}
