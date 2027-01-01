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

	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Mode string

const (
	LostAnswer Mode = "lost-answer"
	Unsent     Mode = "unsent"
	Held       Mode = "held"
	Cut        Mode = "cut"
	// ErrorAfter passes PostgreSQL's answer to the COMMIT on, and after its tag Fault.Then: an ERROR
	// before ReadyForQuery, a FATAL before the connection's end, or, where Then is nil, that end alone.
	ErrorAfter Mode = "error-after"
)

type Fault struct {
	mu     sync.Mutex
	mode   Mode
	marker string
	armed  bool
	cut    bool
	// AfterCommit runs once PostgreSQL has answered the COMMIT and before pgx reads the answer.
	AfterCommit func()
	Then        *pgproto3.ErrorResponse
	Held        chan *Conn
}

func New() *Fault { return &Fault{Held: make(chan *Conn, 1)} }

func (f *Fault) Arm(mode Mode, marker string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mode, f.marker, f.armed = mode, marker, true
}

// Configure puts the fault under each connection that config opens. Each keeps one prepared statement,
// so a statement sent after another carries its text again, where Arm's marker is looked for.
func (f *Fault) Configure(config *pgxpool.Config) {
	config.ConnConfig.DialFunc = f.Wrap(config.ConnConfig.DialFunc)
	config.ConnConfig.StatementCacheCapacity = 1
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
	added    []byte
	ends     bool
	adding   atomic.Bool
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
			case query == "end", query == "abort", strings.HasPrefix(query, "rollback") && !strings.HasPrefix(query, "rollback to "):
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
	case ErrorAfter:
		c.adding.Store(true)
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
	if len(c.added) > 0 || c.ends {
		return c.giveAdded(p)
	}
	if !c.dropping.Load() {
		if c.broken.Load() || c.fault.isCut() {
			return 0, io.ErrUnexpectedEOF
		}
		n, err := c.Conn.Read(p)
		if c.broken.Load() {
			return 0, io.ErrUnexpectedEOF
		}
		if n > 0 && c.adding.CompareAndSwap(true, false) {
			c.answer = append(c.answer, p[:n]...)
			c.addAfterTag()
			return c.giveAdded(p)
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

func (c *Conn) giveAdded(p []byte) (int, error) {
	if len(c.added) == 0 {
		c.broken.Store(true)
		_ = c.Conn.Close()
		return 0, io.ErrUnexpectedEOF
	}
	n := copy(p, c.added)
	c.added = c.added[n:]
	return n, nil
}

const readyForQueryLen = 6

func (c *Conn) addAfterTag() {
	c.readAnswer()
	if c.fault.AfterCommit != nil {
		c.fault.AfterCommit()
	}
	if !hasReady(c.answer) {
		c.added, c.answer, c.ends = c.answer, nil, true
		return
	}
	ready := len(c.answer) - readyForQueryLen
	c.added = slices.Clone(c.answer[:ready])
	then := c.fault.Then
	if then != nil {
		c.added, _ = then.Encode(c.added)
	}
	if then != nil && then.Severity == "ERROR" {
		c.added = append(c.added, c.answer[ready:]...)
	} else {
		c.ends = true
	}
	c.answer = nil
}

func (c *Conn) readAnswer() {
	buffer := make([]byte, 4096)
	for !hasReady(c.answer) {
		n, err := c.Conn.Read(buffer)
		c.answer = append(c.answer, buffer[:n]...)
		if err != nil {
			break
		}
	}
}

func (c *Conn) drop() {
	c.readAnswer()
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
