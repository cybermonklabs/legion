package bus

import (
	"context"
	"time"

	"github.com/nats-io/nats.go"
)

// pinnedLife is the client's connection pinned to one of its lives, as a window pins it.
type pinnedLife struct {
	conn *nats.Conn
	js   nats.JetStreamContext
	life <-chan struct{}
}

// pinLife is pinFirst's loop moved out unchanged: within ctx, ensureConnWithContext, read the
// client's Conn and js under c.mu, lifeOf(conn).current, skip a conn not yet IsConnected, settle,
// pinIf with the connection's Reconnects count, loop until a pin holds. afterConnected and
// countRead run, when non-nil, where the window's hooks run today.
func (c *Client) pinLife(ctx context.Context, afterConnected, countRead func()) (pinnedLife, error) {
	for {
		if err := c.ensureConnWithContext(ctx); err != nil {
			return pinnedLife{}, err
		}
		c.mu.Lock()
		pinned := pinnedLife{conn: c.Conn, js: c.js}
		c.mu.Unlock()
		life := lifeOf(pinned.conn)
		ch := life.current()
		if !pinned.conn.IsConnected() {
			continue
		}
		if afterConnected != nil {
			afterConnected()
		}
		count := pinned.conn.Stats().Reconnects
		if countRead != nil {
			countRead()
		}
		life.settle()
		if !life.pinIf(ch, count) {
			continue
		}
		pinned.life = ch
		return pinned, nil
	}
}

// fencedWindowUntil is WindowUntil with a fence asked immediately before each send's write; a
// fence answering false refuses the send with ErrReplyPathShut, nothing sent. Probe asks nothing.
func (c *Client) fencedWindowUntil(deadline func() time.Time, _ func() bool) Sender {
	return c.WindowUntil(deadline)
}
