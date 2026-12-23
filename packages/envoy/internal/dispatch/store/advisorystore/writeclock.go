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

// writeClock times the write that carries a batched part's opening T0. The opening query's
// rewriter arms it for that part, after pgx has deallocated invalidated statements and before any
// preparation round trip (clockArm.RewriteQuery). Each frontend response read arms the next
// write, so preparation answers leave S at the first execution write, not the preparation write.
//
// The frontend writer records S above TLS. QueryExecModeExec bypasses that writer
// (pgconn.ExecBatch), so clockConn records S at the first transport write that can carry T0
// (transport.carries). Both use one first-write latch: later writes and TLS records before the
// part ends cannot move S. ExecBatch needs no preparation after arming, so its reading stays fixed
// until the part ends. Raw reads never arm it, since pgx's background reader can read while a
// large write is still sending.
//
// Offsets from base keep its monotonic reading without allocating on writes. The atomics permit
// pgconn's concurrent frontend reads and transport writes. owner identifies the armed part without
// retaining it; an unarmed clock, or one with no eligible write since it was armed, has no reading.
type writeClock struct {
	r         io.Reader
	w         io.Writer
	base      time.Time
	first     atomic.Int64  // nanoseconds after base; -1 before the armed part's first write
	read      atomic.Bool   // a frontend response read arms the next write
	transport atomic.Uint32 // which writes carry a part's T0 (transport), set at the first arm
	owner     atomic.Uint64
	next      uint64 // only the goroutine that owns the pgx connection arms a part
}

// transport is which writes of a connection carry a batched part's T0.
type transport uint32

const (
	// frontendWrites: pgx flushes each part through the frontend writer, which writeClock.Write
	// times above any TLS; no transport write is taken.
	frontendWrites transport = iota
	// plainWrites: pgconn.ExecBatch writes each part to a connection without TLS, every write of
	// which carries the part's bytes.
	plainWrites
	// legacyTLSRecords: ExecBatch writes beneath TLS 1.2 or earlier, whose record header names
	// each record's content type in the clear: only an application data record carries T0,
	// whatever its size. A handshake, alert or ChangeCipherSpec record never does.
	legacyTLSRecords
	// tls13Records: ExecBatch writes beneath TLS 1.3, where every record's outer type is
	// application data: a record of at most tls13ControlRecordMax bytes never carries T0.
	tls13Records
	// unknownTLSRecords: a TLS version none of the above covers. No transport write is taken, so
	// the part has no reading and logs its missing clock (sentPart.readS).
	unknownTLSRecords
)

// The records a transport write beneath Go's TLS client holds once its handshake is done, as
// crypto/tls in go1.27.3 writes them: each record goes out in a write of its own
// (Conn.writeRecordLocked), and a part is armed only after authentication, so after the handshake.
const (
	recordTypeApplicationData = 23
	// tls13ControlRecordMax is the size of the largest record other than application data that
	// Go's TLS 1.3 client writes after its handshake: the KeyUpdate that answers a server's
	// request, 27 bytes (a 5-byte record header, the 4-byte handshake header and 1-byte body of
	// the message, the 1-byte inner content type, no padding, and the 16-byte tag of each TLS 1.3
	// suite). Its only other post-handshake control is an alert, 24 bytes. The messages that
	// carry an opening T0 are at least 35 bytes, and Go permits at least 1151 payload bytes before
	// splitting a record, so the first record that carries T0 is at least 57 bytes.
	// TestADirectPartTakesNoGoTLSControlRecord pins these sizes on the running Go.
	tls13ControlRecordMax = 27
)

// carries reports whether b, one write to the connection's transport, can carry a part's T0.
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

// tlsTransport is the transport of ExecBatch's writes beneath a TLS connection of version.
func tlsTransport(version uint16) transport {
	switch {
	case version == tls.VersionTLS13:
		return tls13Records
	case version >= tls.VersionTLS10 && version <= tls.VersionTLS12:
		return legacyTLSRecords
	}
	return unknownTLSRecords
}

// transportOf is the transport of the parts conn sends: its frontend, unless its query mode
// sends batches through pgconn.ExecBatch, whose writes beneath a final TLS connection are records.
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

// armFor arms the clock for a part that conn sends (arm). Its first call sets, once for the
// connection, which writes carry a part's T0 (transportOf): conn's query mode never changes, and
// its TLS version is chosen before authentication, which comes before any part, while
// BuildFrontend can run before a lazy handshake has chosen one.
func (c *writeClock) armFor(conn *pgx.Conn) uint64 {
	if c.next == 0 {
		c.transport.Store(uint32(transportOf(conn)))
	}
	return c.arm()
}

// arm starts a new part's capture, discarding any preceding operation's reading. It records no
// time.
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

// firstWrite is the armed part's S, or zero if the part does not own the capture or no write has
// been observed. In particular, base is never a substitute for a missing write.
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

// clockConn carries the frontend's clock without wrapping the final TLS connection, which pgx's
// SCRAM channel binding needs to remain a *tls.Conn. A write to it starts a part only where the
// connection's transport says that write can carry T0 (transport.carries): an ExecBatch write,
// and beneath TLS only an eligible record. Frontend writes start their part above it.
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

// installWriteClock puts the write clock on every connection config opens (TraceConn). Its dial
// wraps the conn it dials in a clockConn, beneath any TLS; its AfterNetConnect, after the one
// config already had, wraps the final conn in one where that is neither a clockConn nor a TLS
// conn, as where a dial of the caller's wrapped the dialed clockConn. A TLS conn stays the final
// conn, since pgconn's SCRAM channel binding reads the server's certificate only off a *tls.Conn
// (pgconn/auth_scram.go): its clockConn is the conn beneath it. Its BuildFrontend, which pgconn
// calls with the connection's reader and its final conn, builds the frontend with config's own
// BuildFrontend over the clock, which reads and writes through them, and gives the clock to the
// final conn's clockConn. Where the final conn has none, the frontend is config's own, untimed, and
// the connection has no clock.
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
		switch conn.(type) {
		case *clockConn, *tls.Conn:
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

// clockConnOf is the clockConn of conn, a connection's final net.Conn (pgconn.PgConn.Conn): conn
// itself, or the conn beneath a TLS conn; nil where neither is one.
func clockConnOf(conn net.Conn) *clockConn {
	if t, ok := conn.(*tls.Conn); ok {
		conn = t.NetConn()
	}
	c, _ := conn.(*clockConn)
	return c
}

// writeClockOf is the clock reachable from pgconn's final connection, or nil when a wrapper hides
// the carrier or the frontend was built without the clock.
func writeClockOf(conn net.Conn) *writeClock {
	if c := clockConnOf(conn); c != nil {
		return c.clock
	}
	return nil
}
