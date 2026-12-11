package advisorystore

import (
	"context"
	"crypto/tls"
	"net"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// writeClock is a connection's net.Conn as TraceConn wraps it: it keeps the client's clock at the
// start of the connection's latest write, from which a batched take's part reads its S
// (sentPart.readS). It keeps that time as its offset from base, the clock as the conn was wrapped,
// in one atomic integer: a write allocates nothing, a read of it beside a write on another
// goroutine is no race (a TLS conn can answer the server on the goroutine pgconn reads on), and
// the time read back keeps base's monotonic reading.
type writeClock struct {
	net.Conn
	base   time.Time
	latest atomic.Int64 // the start of the latest write, in nanoseconds after base
}

func newWriteClock(conn net.Conn) *writeClock {
	return &writeClock{Conn: conn, base: time.Now()}
}

func (c *writeClock) Write(b []byte) (int, error) {
	c.latest.Store(int64(time.Since(c.base)))
	return c.Conn.Write(b)
}

// lastWrite is the client's clock at the start of the connection's latest write.
func (c *writeClock) lastWrite() time.Time {
	return c.base.Add(time.Duration(c.latest.Load()))
}

// installWriteClock puts the write clock on every connection config opens (TraceConn). Its dial
// wraps the conn it dials, beneath any TLS; its AfterNetConnect, after the one config already had,
// wraps the final conn where that is neither the clock nor a TLS conn, as where a dial of the
// caller's wrapped the dialed clock. A TLS conn stays the final conn, since pgconn's SCRAM channel
// binding reads the server's certificate only off a *tls.Conn (pgconn/auth_scram.go): its clock is
// the conn beneath it, whose writes are the TLS records of the connection's writes.
func installWriteClock(config *pgx.ConnConfig) {
	dial := config.DialFunc
	config.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := dial(ctx, network, addr)
		if err != nil {
			return conn, err
		}
		return newWriteClock(conn), nil
	}
	after := config.AfterNetConnect
	config.AfterNetConnect = func(ctx context.Context, c *pgconn.Config, conn net.Conn) (net.Conn, error) {
		if after != nil {
			var err error
			if conn, err = after(ctx, c, conn); err != nil {
				return conn, err
			}
		}
		switch conn.(type) {
		case *writeClock, *tls.Conn:
			return conn, nil
		}
		return newWriteClock(conn), nil
	}
}

// writeClockOf is the write clock of conn, a connection's final net.Conn (pgconn.PgConn.Conn):
// conn itself, or the conn beneath a TLS conn; nil where neither is one.
func writeClockOf(conn net.Conn) *writeClock {
	if t, ok := conn.(*tls.Conn); ok {
		conn = t.NetConn()
	}
	c, _ := conn.(*writeClock)
	return c
}
