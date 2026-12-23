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

type Mode string

const (
	LostAnswer Mode = "lost-answer"
	Unsent     Mode = "unsent"
	Held       Mode = "held"
	Cut        Mode = "cut"
)

type Fault struct {
	mu          sync.Mutex
	mode        Mode
	marker      string
	armed       bool
	cut         bool
	AfterCommit func()
	Held        chan *Conn
}

func New() *Fault { return &Fault{Held: make(chan *Conn, 1)} }

func (f *Fault) Arm(mode Mode, marker string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mode, f.marker, f.armed = mode, marker, true
}

func (f *Fault) Configure(config *pgxpool.Config) {
	config.ConnConfig.DialFunc = f.Wrap(config.ConnConfig.DialFunc)
	config.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeDescribeExec
}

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

func (c *Conn) Release() error {
	defer c.Conn.Close()
	if _, err := c.Conn.Write(c.pending); err != nil {
		return err
	}
	return readUntilReady(c.Conn)
}
