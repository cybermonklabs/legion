package publish

import (
	"context"
	"errors"
	"maps"
	"sync"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
)

var connections = struct {
	sync.Mutex
	calls map[*nats.Conn]*coordinator
}{calls: make(map[*nats.Conn]*coordinator)}

type coordinator struct {
	conn     *nats.Conn
	previous nats.ErrHandler
	mu       sync.Mutex
	subjects map[string]*subjectCalls
	active   map[string]*refusalWait
}

type subjectCalls struct {
	turn  chan struct{}
	users int
	dirty bool
}

func coordinate(conn *nats.Conn) *coordinator {
	connections.Lock()
	defer connections.Unlock()
	if calls := connections.calls[conn]; calls != nil {
		return calls
	}
	calls := &coordinator{
		conn: conn, previous: conn.ErrorHandler(),
		subjects: make(map[string]*subjectCalls), active: make(map[string]*refusalWait),
	}
	calls.install()
	atClose(conn, func() {
		connections.Lock()
		if connections.calls[conn] == calls {
			delete(connections.calls, conn)
		}
		connections.Unlock()
	})
	// The release waits for this lock, so the release of a close before this check finds nothing
	// to delete: a connection closed by now is not stored.
	if !conn.IsClosed() {
		connections.calls[conn] = calls
	}
	return calls
}

// The status events tell of a close that the owner's closed handler can miss: the owner can replace
// that handler, and NoCallbacksAfterClientClose skips it on the owner's own Close.
func atClose(conn *nats.Conn, closed func()) {
	events := conn.StatusChanged(nats.CLOSED)
	go func() {
		<-events
		conn.RemoveStatusListener(events)
		closed()
	}()
	if conn.IsClosed() {
		// nats.go sends a close that came before the listener to no listener. Removing the listener
		// closes events, which ends the wait above.
		conn.RemoveStatusListener(events)
	}
}

func (c *coordinator) begin(ctx context.Context, subject string, cancel context.CancelFunc) (*refusalWait, error) {
	c.mu.Lock()
	state := c.subjects[subject]
	if state == nil {
		state = &subjectCalls{turn: make(chan struct{}, 1), dirty: true}
		c.subjects[subject] = state
	}
	state.users++
	c.mu.Unlock()
	select {
	case state.turn <- struct{}{}:
	case <-ctx.Done():
		c.release(subject, state, false)
		return nil, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		c.release(subject, state, true)
		return nil, err
	}
	if state.dirty {
		// PONG follows every earlier PUB's permission error through the parser. Those errors
		// captured the old handler already, even when its asynchronous callback is still queued.
		if err := c.conn.FlushWithContext(ctx); err != nil {
			c.release(subject, state, true)
			return nil, err
		}
	}
	wait := &refusalWait{cancel: cancel, ctx: ctx}
	c.mu.Lock()
	state.dirty = false
	c.active[subject] = wait
	c.install()
	c.mu.Unlock()
	return wait, nil
}

func (c *coordinator) end(subject string, wait *refusalWait, err error) error {
	wait.mu.Lock()
	wait.ended = true
	violation := wait.violation
	wait.mu.Unlock()
	var answered *jetstream.APIError
	uncertain := violation == nil && err != nil && !errors.As(err, &answered) &&
		!errors.Is(err, nats.ErrMaxPayload) && !errors.Is(err, jetstream.ErrNoStreamResponse)
	c.mu.Lock()
	state := c.subjects[subject]
	state.dirty = uncertain
	delete(c.active, subject)
	c.install()
	c.mu.Unlock()
	c.release(subject, state, true)
	return violation
}

func (c *coordinator) release(subject string, state *subjectCalls, owns bool) {
	c.mu.Lock()
	state.users--
	if owns {
		<-state.turn
	}
	if state.users == 0 && !state.dirty {
		delete(c.subjects, subject)
	}
	c.mu.Unlock()
}

func (c *coordinator) install() {
	snapshot := maps.Clone(c.active)
	previous := c.previous
	c.conn.SetErrorHandler(func(conn *nats.Conn, sub *nats.Subscription, err error) {
		if subject, ok := bus.RefusedPublishSubject(err); ok && errors.Is(err, nats.ErrPermissionViolation) {
			if wait := snapshot[subject]; wait != nil {
				wait.mu.Lock()
				if !wait.ended && wait.ctx.Err() == nil {
					wait.violation = err
					wait.cancel()
				}
				wait.mu.Unlock()
			}
		}
		if previous != nil {
			previous(conn, sub, err)
		}
	})
}
