package testnats

// FORCED 4343: INFRA-8446's control of rows-md 126's product bound (pull request #4343), a file
// this overlay adds to the tree. In the one test forced4343Test, the route relays of that test's
// cluster drop each routed append entry of a stream's Raft group (subject $NRG.AE.S-<group>,
// server/raft.go's raftAppendSubj for a group groupNameForStream names), from the first one they
// carry until forced4343Hold has passed since it. Every route between the members runs through
// these relays (StartClusterConfig). In forced4343Test the one stream group is the one the raise
// of the bucket's one-copy stream to three copies makes: a one-copy stream has no Raft group, and
// the raised group starts on the member that held the one copy alone, which elects itself without
// a vote crossing a route and then sends the two copies the raise added their entries over the
// routes. With those entries dropped, the two new copies get nothing from the leader and report
// not current until the hold ends; after it, the leader's next entries pass and the copies catch
// up as they would without it. Vote requests, the replies to entries ($NRG.R.<id>), the meta
// group's entries ($NRG.AE._meta_), a consumer group's ($NRG.AE.C-...) and every other routed
// message pass unchanged, and the cluster of every other test gets its route listeners unwrapped.

import (
	"bytes"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	// forced4343Test is the one test whose cluster holds its stream's new copies.
	forced4343Test = "TestARaisedBucketServesItsKeysAtOnce"
	// forced4343Hold is how long, from the first append entry of a stream's group, the relays drop
	// those entries: 10 s past the 10 s a start's raise waits for the raised copies before #4343
	// (bus.awaitReplicasCurrent, bucketAppliedDeadline), and 16 s inside the 36 s hang guard a
	// start's raise waits for them after it (bus.startHangGuard).
	forced4343Hold = 20 * time.Second
	// forced4343Append starts the subject of each append entry of a stream's Raft group.
	forced4343Append = "$NRG.AE.S-"
)

// forced4343 is one cluster's hold: when it began, at the first append entry the relays carried,
// and how many entries it dropped.
type forced4343 struct {
	mu      sync.Mutex
	began   time.Time
	dropped int
	ended   bool
}

// forced4343For is the hold of t's cluster: one in forced4343Test, and nil in every other test.
func forced4343For(t testing.TB) *forced4343 {
	if t.Name() != forced4343Test {
		return nil
	}
	return &forced4343{}
}

// forced4343Routes is listener as a route relay serves it: unchanged with no hold, and with one,
// each connection it accepts filtered both ways (forced4343Conn).
func forced4343Routes(listener net.Listener, hold *forced4343) net.Listener {
	if hold == nil {
		return listener
	}
	return forced4343Listener{Listener: listener, hold: hold}
}

// drop reports whether the append entry on subject, seen now, is to be dropped. The first one
// begins the hold and prints the guard line, once.
func (h *forced4343) drop(subject []byte) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	if h.began.IsZero() {
		h.began = now
		fmt.Println("FORCED 4343")
	}
	held := now.Sub(h.began)
	if held >= forced4343Hold {
		if !h.ended {
			h.ended = true
			fmt.Printf("forced 4343: the hold ended %s after the first append entry, %d dropped; %s passes\n", held.Round(time.Millisecond), h.dropped, subject)
		}
		return false
	}
	h.dropped++
	fmt.Printf("forced 4343: dropped %s, %s into the hold\n", subject, held.Round(time.Millisecond))
	return true
}

type forced4343Listener struct {
	net.Listener
	hold *forced4343
}

func (l forced4343Listener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &forced4343Conn{Conn: conn, hold: l.hold}, nil
}

// forced4343Conn is a route connection a member dialed, as its peer's relay accepted it: Read
// carries what the dialing member sends its peer, and Write what the peer sends it, each direction
// through a filter of its own. The relay reads it on one goroutine and writes it on another, so the
// two directions share nothing but the hold.
type forced4343Conn struct {
	net.Conn
	hold *forced4343

	sent    forced4343Stream
	readBuf []byte
	pending []byte
	readErr error

	received forced4343Stream
	writeBuf []byte
}

func (c *forced4343Conn) Read(p []byte) (int, error) {
	for len(c.pending) == 0 {
		if c.readErr != nil {
			return 0, c.readErr
		}
		read, err := c.Conn.Read(p)
		c.readBuf = c.sent.filter(c.hold, c.readBuf[:0], p[:read])
		c.pending = c.readBuf
		c.readErr = err
	}
	n := copy(p, c.pending)
	c.pending = c.pending[n:]
	return n, nil
}

func (c *forced4343Conn) Write(p []byte) (int, error) {
	c.writeBuf = c.received.filter(c.hold, c.writeBuf[:0], p)
	if len(c.writeBuf) > 0 {
		if _, err := c.Conn.Write(c.writeBuf); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

// forced4343Stream reads one direction of a route connection as nats-server's parser reads a route
// (server/parser.go, server/route.go): a control line ends at its LF, and a routed message's line
// (RMSG, HMSG or LMSG) is followed by as many bytes as its last field says and a CRLF. The account
// comes before the subject unless the route is pinned to one account, so the subject is the first
// or the second argument. Routes between the members are not compressed: each member's default
// compression mode is "accept", and two members that both accept use none
// (server/server.go, selectCompressionMode).
type forced4343Stream struct {
	line     []byte
	payload  int
	dropping bool
	broken   bool
}

// filter appends to dst what of piece, the direction's next bytes, the receiving member is to get:
// all of it but each held append entry, line and payload. A control line is passed on once it is
// whole. Once the stream cannot be read, everything is passed on as it comes.
func (s *forced4343Stream) filter(hold *forced4343, dst, piece []byte) []byte {
	for len(piece) > 0 {
		if s.broken {
			return append(dst, piece...)
		}
		if s.payload > 0 {
			taken := min(s.payload, len(piece))
			if !s.dropping {
				dst = append(dst, piece[:taken]...)
			}
			s.payload -= taken
			piece = piece[taken:]
			continue
		}
		end := bytes.IndexByte(piece, '\n')
		if end < 0 {
			s.line = append(s.line, piece...)
			if len(s.line) > maxControlLine {
				fmt.Printf("forced 4343: a route control line runs past %d bytes, so the filter passes the rest of the connection unread\n", maxControlLine)
				s.broken = true
				dst = append(dst, s.line...)
				s.line = nil
			}
			return dst
		}
		s.line = append(s.line, piece[:end+1]...)
		piece = piece[end+1:]
		s.payload, s.dropping, s.broken = s.message(hold)
		if !s.dropping {
			dst = append(dst, s.line...)
		}
		s.line = s.line[:0]
	}
	return dst
}

// message reads the whole control line s.line: how many bytes follow it, whether the hold drops it
// and them, and whether the stream stopped reading as a route.
func (s *forced4343Stream) message(hold *forced4343) (payload int, dropping, broken bool) {
	fields := bytes.Fields(s.line)
	if len(fields) < 3 {
		return 0, false, false
	}
	switch strings.ToUpper(string(fields[0])) {
	case "RMSG", "HMSG", "LMSG":
	default:
		return 0, false, false
	}
	size, err := strconv.Atoi(string(fields[len(fields)-1]))
	if err != nil || size < 0 {
		fmt.Printf("forced 4343: a routed message's size is not a count of bytes, so the filter passes the rest of the connection unread: %q\n", s.line)
		return 0, false, true
	}
	for _, subject := range fields[1:3] {
		if bytes.HasPrefix(subject, []byte(forced4343Append)) {
			return size + len("\r\n"), hold.drop(subject), false
		}
	}
	return size + len("\r\n"), false, false
}
