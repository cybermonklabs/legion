package advisorystore

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
)

type writeClock struct {
	r         io.Reader
	w         io.Writer
	base      time.Time
	first     atomic.Int64
	read      atomic.Bool
	transport atomic.Uint32
	owner     atomic.Uint64
	next      uint64
}

type transport uint32

const (
	frontendWrites transport = iota
	plainWrites
	legacyTLSRecords
	tls13Records
	unknownTLSRecords
)

const (
	recordTypeApplicationData = 23
	tls13ControlRecordMax     = 27
)

func (t transport) carries(b []byte) bool {
	switch t {
	case plainWrites:
		return true
	case legacyTLSRecords:
		return len(b) > 0 && b[0] == recordTypeApplicationData
	case tls13Records:
		return len(b) > tls13ControlRecordMax
	}
	return false
}

func tlsTransport(version uint16) transport {
	switch {
	case version == tls.VersionTLS13:
		return tls13Records
	case version >= tls.VersionTLS10 && version <= tls.VersionTLS12:
		return legacyTLSRecords
	}
	return unknownTLSRecords
}

func transportOf(conn *pgx.Conn) transport {
	if conn.Config().DefaultQueryExecMode != pgx.QueryExecModeExec {
		return frontendWrites
	}
	if t, ok := conn.PgConn().Conn().(*tls.Conn); ok {
		return tlsTransport(t.ConnectionState().Version)
	}
	return plainWrites
}

func newWriteClock(r io.Reader, w io.Writer) *writeClock {
	c := &writeClock{r: r, w: w, base: time.Now()}
	c.first.Store(-1)
	return c
}

func (c *writeClock) armFor(conn *pgx.Conn) uint64 {
	if c.next == 0 {
		c.transport.Store(uint32(transportOf(conn)))
	}
	return c.arm()
}

func (c *writeClock) armShared(conn *pgx.Conn) uint64 {
	if part := c.owner.Load(); part != 0 && c.first.Load() < 0 {
		return part
	}
	return c.armFor(conn)
}

func (c *writeClock) arm() uint64 {
	c.owner.Store(0)
	c.first.Store(-1)
	c.read.Store(true)
	c.next++
	c.owner.Store(c.next)
	return c.next
}

func (c *writeClock) Read(b []byte) (int, error) {
	n, err := c.r.Read(b)
	if n > 0 && transport(c.transport.Load()) == frontendWrites {
		c.read.Store(true)
	}
	return n, err
}

func (c *writeClock) Write(b []byte) (int, error) {
	c.start()
	return c.w.Write(b)
}

func (c *writeClock) start() {
	if c.owner.Load() != 0 && c.read.Swap(false) {
		c.first.Store(int64(time.Since(c.base)))
	}
}

func (c *writeClock) firstWrite(part uint64) time.Time {
	if part == 0 || c.owner.Load() != part {
		return time.Time{}
	}
	first := c.first.Load()
	if first < 0 {
		return time.Time{}
	}
	return c.base.Add(time.Duration(first))
}

type clockConn struct {
	net.Conn
	clock *writeClock
}

func (c *clockConn) Write(b []byte) (int, error) {
	if c.clock != nil && transport(c.clock.transport.Load()).carries(b) {
		c.clock.start()
	}
	return c.Conn.Write(b)
}

// NetConn is the conn the clock wraps, as tls.Conn's NetConn is, so a caller that unwraps a
// connection to its socket (store's rawHealthConn, a test's link) reaches past the clock.
func (c *clockConn) NetConn() net.Conn { return c.Conn }

func installWriteClock(config *pgx.ConnConfig) {
	dial := config.DialFunc
	config.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := dial(ctx, network, addr)
		if err != nil {
			return conn, err
		}
		return &clockConn{Conn: conn}, nil
	}
	after := config.AfterNetConnect
	config.AfterNetConnect = func(ctx context.Context, c *pgconn.Config, conn net.Conn) (net.Conn, error) {
		if after != nil {
			var err error
			if conn, err = after(ctx, c, conn); err != nil {
				return conn, err
			}
		}
		if _, secured := conn.(*tls.Conn); secured || clockConnOf(conn) != nil {
			return conn, nil
		}
		return &clockConn{Conn: conn}, nil
	}
	build := config.BuildFrontend
	config.BuildFrontend = func(r io.Reader, w io.Writer) *pgproto3.Frontend {
		conn, _ := w.(net.Conn)
		carrier := clockConnOf(conn)
		if carrier == nil {
			return build(r, w)
		}
		carrier.clock = newWriteClock(r, w)
		return build(carrier.clock, carrier.clock)
	}
}

func clockConnOf(conn net.Conn) *clockConn {
	for conn != nil {
		if c, ok := conn.(*clockConn); ok {
			return c
		}
		wrapper, ok := conn.(interface{ NetConn() net.Conn })
		if !ok {
			return nil
		}
		conn = wrapper.NetConn()
	}
	return nil
}

func writeClockOf(conn net.Conn) *writeClock {
	if c := clockConnOf(conn); c != nil {
		return c.clock
	}
	return nil
}
