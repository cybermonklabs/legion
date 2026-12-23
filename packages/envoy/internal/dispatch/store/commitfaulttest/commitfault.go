// Package commitfaulttest sits on the wire between a test's Postgres pool and Postgres and acts on
// the first commit a connection sends once armed: the way a commit's answer, or the commit itself,
// is lost in the network. A commit is a transaction's COMMIT, which pgx sends as the simple query
// "commit", or, under a marker, a marked statement sent outside a transaction block, which Postgres
// commits at the Sync that ends it.
package commitfaulttest

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Mode is what an armed Fault does to the commit it acts on.
type Mode string

const (
	// LostAnswer forwards the commit, waits for Postgres's answer and drops it, and the connection.
	LostAnswer Mode = "lost-answer"
	// Unsent drops the commit and the connection, so Postgres ends the transaction unanswered.
	Unsent Mode = "unsent"
	// Held keeps the commit from Postgres, tells the client the connection broke, and hands the
	// connection to Fault.Held, whose Release sends it.
	Held Mode = "held"
	// Cut is LostAnswer, after which the database cannot be reached: each read and write of every
	// connection of the pool fails, and so does each dial.
	Cut Mode = "cut"
)

// Fault is the fault a pool's connections meet. Configure the pool's configuration with it, or wrap
// its dial into that configuration (pgx.ConnConfig.DialFunc), before the pool opens.
type Fault struct {
	mu     sync.Mutex
	mode   Mode
	marker string
	armed  bool
	cut    bool
	// AfterCommit runs once Postgres answered a forwarded commit, before the client is told of the
	// lost answer: a write another connection makes after the commit.
	AfterCommit func()
	// Held receives the connection whose commit a Held fault keeps.
	Held chan *Conn
}

// New is a Fault no commit meets until Arm.
func New() *Fault { return &Fault{Held: make(chan *Conn, 1)} }

// Arm makes the next commit meet mode. With a marker, only the commit of a transaction whose
// statements carried marker's bytes does, so the other work of a server on the same pool, which
// commits too, passes through. A statement's text goes on the wire only where pgx does not run it
// from its statement cache, so a pool whose marked statements must be seen is one Configure set up.
func (f *Fault) Arm(mode Mode, marker string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mode, f.marker, f.armed = mode, marker, true
}

// Configure puts each connection of a pool built from config on f's wire, and makes the pool send
// each statement with its text (pgx.QueryExecModeDescribeExec), so a marker meets the statement it
// is armed for however often a connection ran that statement before.
func (f *Fault) Configure(config *pgxpool.Config) {
	config.ConnConfig.DialFunc = f.Wrap(config.ConnConfig.DialFunc)
	config.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeDescribeExec
}

// take is the mode a commit of a transaction that sent marked meets, which disarms the fault.
func (f *Fault) take(marked bool) Mode {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.armed || f.marker != "" && !marked {
		return ""
	}
	f.armed = false
	return f.mode
}

func (f *Fault) isCut() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cut
}

func (f *Fault) markerOf() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.marker
}

// Wrap is dial with each connection it makes on the fault's wire; a nil dial dials as net.Dialer.
func (f *Fault) Wrap(dial func(ctx context.Context, network, addr string) (net.Conn, error)) func(ctx context.Context, network, addr string) (net.Conn, error) {
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if f.isCut() {
			return nil, net.ErrClosed
		}
		conn, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return &Conn{Conn: conn, fault: f}, nil
	}
}

// Conn is one connection on a Fault's wire.
//
// pgx writes on the caller's goroutine and, once a write takes longer than a few milliseconds,
// reads on a background one (pgconn's bgreader), so Write returns at once and Read alone reads the
// socket: a commit whose answer is lost is forwarded by Write, and Read takes in the answer up to
// Postgres's ReadyForQuery, so the transaction has ended, and hands none of it on. dropping, keep
// and broken are atomic, since Write sets them and Read reads them; mode is set before dropping;
// started, marked, inBlock and pending are Write's alone, and answer is Read's, as pgx hands
// reading from one goroutine to the other only under the background reader's lock.
type Conn struct {
	net.Conn
	fault    *Fault
	started  bool
	marked   bool
	inBlock  bool
	mode     Mode
	pending  []byte
	answer   []byte
	dropping atomic.Bool
	broken   atomic.Bool
	keep     atomic.Bool
}

// scan reads p, whole frontend messages: commit is whether it holds the simple query COMMIT, opens
// and ends whether it holds a simple query that opens or ends a transaction block, and executes
// whether a Sync in it ends a statement it runs, a simple query or an Execute.
func scan(p []byte) (commit, opens, ends, executes bool) {
	var execute bool
	for len(p) >= 5 {
		size := int(binary.BigEndian.Uint32(p[1:5]))
		if size < 4 || len(p) < 1+size {
			break
		}
		switch p[0] {
		case 'Q':
			query := strings.ToLower(strings.TrimSpace(strings.TrimRight(string(p[5:1+size]), "\x00; ")))
			switch {
			case query == "commit":
				commit, ends = true, true
			case query == "end", query == "abort", strings.HasPrefix(query, "rollback"):
				ends = true
			case strings.HasPrefix(query, "begin"), strings.HasPrefix(query, "start transaction"):
				opens = true
			default:
				executes = true
			}
		case 'E':
			execute = true
		case 'S':
			executes = executes || execute
		}
		p = p[1+size:]
	}
	return commit, opens, ends, executes
}

// hasReady is whether p, Postgres's answers from a message's start, holds a whole ReadyForQuery.
func hasReady(p []byte) bool {
	for len(p) >= 5 {
		size := int(binary.BigEndian.Uint32(p[1:5]))
		if size < 4 || len(p) < 1+size {
			return false
		}
		if p[0] == 'Z' {
			return true
		}
		p = p[1+size:]
	}
	return false
}

// readUntilReady reads Postgres's answers on conn up to its ReadyForQuery.
func readUntilReady(conn net.Conn) error {
	header := make([]byte, 5)
	for {
		if _, err := io.ReadFull(conn, header); err != nil {
			return err
		}
		body := make([]byte, int(binary.BigEndian.Uint32(header[1:5]))-4)
		if _, err := io.ReadFull(conn, body); err != nil {
			return err
		}
		if header[0] == 'Z' {
			return nil
		}
	}
}

func (c *Conn) Write(p []byte) (int, error) {
	if c.broken.Load() || c.fault.isCut() {
		return 0, net.ErrClosed
	}
	if !c.started {
		c.started = true
		return c.Conn.Write(p)
	}
	if marker := c.fault.markerOf(); marker != "" && strings.Contains(string(p), marker) {
		c.marked = true
	}
	commit, opens, ends, executes := scan(p)
	// A marked statement outside a transaction block commits at its Sync, with no COMMIT.
	autocommit := c.marked && !c.inBlock && !opens && executes
	c.inBlock = (c.inBlock || opens) && !ends
	if !commit && !autocommit {
		return c.Conn.Write(p)
	}
	marked := c.marked
	c.marked = false
	switch mode := c.fault.take(marked); mode {
	case LostAnswer, Cut:
		c.mode = mode
		c.dropping.Store(true)
		return c.Conn.Write(p)
	case Unsent:
		c.broken.Store(true)
		_ = c.Conn.Close()
		return len(p), nil
	case Held:
		c.pending = slices.Clone(p)
		c.keep.Store(true)
		c.broken.Store(true)
		c.fault.Held <- c
		return len(p), nil
	}
	return c.Conn.Write(p)
}

func (c *Conn) Read(p []byte) (int, error) {
	if !c.dropping.Load() {
		if c.broken.Load() || c.fault.isCut() {
			return 0, io.ErrUnexpectedEOF
		}
		n, err := c.Conn.Read(p)
		if c.broken.Load() {
			return 0, io.ErrUnexpectedEOF
		}
		// A read begun before the commit went can be the one its answer arrives on.
		if n == 0 || !c.dropping.Load() {
			return n, err
		}
		c.answer = append(c.answer, p[:n]...)
	}
	if !c.broken.Load() {
		c.drop()
	}
	return 0, io.ErrUnexpectedEOF
}

// drop takes in the rest of the commit's answer, up to its ReadyForQuery, then loses it: the cut,
// the write AfterCommit makes, and the end of the connection all come after Postgres committed.
func (c *Conn) drop() {
	buffer := make([]byte, 4096)
	for !hasReady(c.answer) {
		n, err := c.Conn.Read(buffer)
		c.answer = append(c.answer, buffer[:n]...)
		if err != nil {
			break
		}
	}
	if c.mode == Cut {
		c.fault.mu.Lock()
		c.fault.cut = true
		c.fault.mu.Unlock()
	}
	if c.fault.AfterCommit != nil {
		c.fault.AfterCommit()
	}
	c.broken.Store(true)
	_ = c.Conn.Close()
}

func (c *Conn) Close() error {
	if c.keep.Load() {
		return nil
	}
	return c.Conn.Close()
}

// Release sends the held commit to Postgres, waits for its answer and closes the connection.
func (c *Conn) Release() error {
	defer c.Conn.Close()
	if _, err := c.Conn.Write(c.pending); err != nil {
		return err
	}
	return readUntilReady(c.Conn)
}
