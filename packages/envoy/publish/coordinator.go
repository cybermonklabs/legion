package publish

import (
	"errors"
	"maps"
	"sync"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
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
	if !conn.IsClosed() {
		connections.calls[conn] = calls
	}
	return calls
}

func atClose(conn *nats.Conn, closed func()) {
	events := conn.StatusChanged(nats.CLOSED)
	go func() {
		<-events
		conn.RemoveStatusListener(events)
		closed()
	}()
	if conn.IsClosed() {
		conn.RemoveStatusListener(events)
	}
}

func (c *coordinator) begin(subject string, wait *refusalWait) error {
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
	case <-wait.ctx.Done():
		c.release(subject, state, false)
		return wait.ctx.Err()
	}
	if err := wait.ctx.Err(); err != nil {
		c.release(subject, state, true)
		return err
	}
	if state.dirty {
		if err := c.conn.FlushWithContext(wait.ctx); err != nil {
			c.release(subject, state, true)
			return err
		}
	}
	c.mu.Lock()
	state.dirty = false
	c.active[subject] = wait
	c.install()
	c.mu.Unlock()
	return nil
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
	if state.users == 0 {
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
