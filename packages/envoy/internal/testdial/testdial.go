// Package testdial counts the connections that a client under test dials and holds open.
package testdial

import (
	"context"
	"net"
	"sync"
)

// Counts are the dials that made a connection, the most connections that were open at once, and
// those that are open now.
type Counts struct{ Dialled, Most, Open int }

// Counting dials with Dial and counts each connection it makes as open until its first Close.
type Counting struct {
	Dial func(ctx context.Context, network, address string) (net.Conn, error)

	mu     sync.Mutex
	counts Counts
}

// DialContext dials with d.Dial and counts the connection that it makes.
func (d *Counting) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	conn, err := d.Dial(ctx, network, address)
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.counts.Dialled++
	d.counts.Open++
	d.counts.Most = max(d.counts.Most, d.counts.Open)
	return &countedConn{Conn: conn, dialer: d}, nil
}

// Counts returns the counts of d at one moment.
func (d *Counting) Counts() Counts {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.counts
}

type countedConn struct {
	net.Conn
	dialer *Counting
	closed sync.Once
}

func (c *countedConn) Close() error {
	c.closed.Do(func() {
		c.dialer.mu.Lock()
		defer c.dialer.mu.Unlock()
		c.dialer.counts.Open--
	})
	return c.Conn.Close()
}
